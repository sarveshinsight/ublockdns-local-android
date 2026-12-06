package db

import (
	"database/sql"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"

	_ "modernc.org/sqlite"
)

var (
	DB      *sql.DB
	dbMu    sync.RWMutex
	WriteMu sync.Mutex
)

// GetDB returns the active SQLite handle safely under read lock.
func GetDB() *sql.DB {
	dbMu.RLock()
	defer dbMu.RUnlock()
	return DB
}

// InitDB opens or creates the SQLite database in dataDir, applies performance and
// concurrency PRAGMAs, and idempotently migrates legacy tables.
func InitDB(dataDir string) error {
	if dataDir == "" {
		return fmt.Errorf("data directory is required")
	}
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		return fmt.Errorf("failed to create data directory: %w", err)
	}

	// Ensure encryption keys for this dataDir are loaded before migrating legacy tables.
	if !hasEncryptionKeys() || currentKeyDir() != dataDir {
		if err := InitEncryption(dataDir); err != nil {
			return fmt.Errorf("failed to initialize encryption: %w", err)
		}
	}

	dbMu.Lock()
	defer dbMu.Unlock()

	if DB != nil {
		_ = DB.Close()
		DB = nil
	}

	dbPath := filepath.Join(dataDir, "ublockdns.db")
	dsn := dbPath + "?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=busy_timeout(5000)&_pragma=cache_size(-4000)&_pragma=foreign_keys(ON)"

	opened, err := sql.Open("sqlite", dsn)
	if err != nil {
		return fmt.Errorf("failed to open database: %w", err)
	}
	opened.SetMaxOpenConns(4)

	if _, err := opened.Exec(`
		PRAGMA journal_mode = WAL;
		PRAGMA synchronous = NORMAL;
		PRAGMA busy_timeout = 5000;
		PRAGMA cache_size = -4000;
		PRAGMA foreign_keys = ON;
	`); err != nil {
		_ = opened.Close()
		return fmt.Errorf("failed to apply SQLite PRAGMAs: %w", err)
	}

	schema := `
	CREATE TABLE IF NOT EXISTS query_logs (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		domain TEXT,
		type TEXT,
		action TEXT,
		speed TEXT,
		rule TEXT,
		list_id INTEGER DEFAULT 0,
		time DATETIME DEFAULT CURRENT_TIMESTAMP,
		timestamp_ms INTEGER DEFAULT 0,
		rcode TEXT DEFAULT '',
		latency_ms REAL DEFAULT 0,
		cached INTEGER DEFAULT 0,
		answer_count INTEGER DEFAULT 0
	);

	CREATE TABLE IF NOT EXISTS domain_history (
		domain_hash TEXT PRIMARY KEY,
		domain_enc TEXT NOT NULL DEFAULT '',
		count INTEGER DEFAULT 0,
		blocked_count INTEGER DEFAULT 0
	);

	CREATE TABLE IF NOT EXISTS time_history (
		bucket INTEGER PRIMARY KEY,
		queries INTEGER DEFAULT 0,
		blocked INTEGER DEFAULT 0
	);

	CREATE TABLE IF NOT EXISTS domain_time_history (
		domain_hash TEXT NOT NULL,
		bucket INTEGER NOT NULL,
		domain_enc TEXT NOT NULL DEFAULT '',
		queries INTEGER DEFAULT 0,
		blocked INTEGER DEFAULT 0,
		PRIMARY KEY(domain_hash, bucket)
	);

	CREATE TABLE IF NOT EXISTS blocklist_domains (
		domain TEXT PRIMARY KEY,
		list_id INTEGER DEFAULT 0
	);

	CREATE TABLE IF NOT EXISTS app_state (
		key TEXT PRIMARY KEY,
		value TEXT
	);
	`

	if _, err := opened.Exec(schema); err != nil {
		_ = opened.Close()
		return fmt.Errorf("failed to initialize schema: %w", err)
	}

	if err := migrateSchema(opened); err != nil {
		_ = opened.Close()
		return fmt.Errorf("failed to migrate schema: %w", err)
	}

	DB = opened
	log.Println("SQLite database initialized successfully.")
	return nil
}

// CloseDB closes the active SQLite database connection if open.
func CloseDB() error {
	dbMu.Lock()
	defer dbMu.Unlock()
	if DB == nil {
		return nil
	}
	err := DB.Close()
	DB = nil
	return err
}

func tableColumns(conn *sql.DB, table string) (map[string]bool, error) {
	rows, err := conn.Query(fmt.Sprintf("PRAGMA table_info(%s)", table))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	cols := make(map[string]bool)
	for rows.Next() {
		var cid int
		var name, colType string
		var notNull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			return nil, err
		}
		cols[strings.ToLower(name)] = true
	}
	return cols, rows.Err()
}

func migrateSchema(conn *sql.DB) error {
	if err := migrateQueryLogs(conn); err != nil {
		return err
	}
	if err := migrateBlocklistDomains(conn); err != nil {
		return err
	}
	if err := migrateDomainHistory(conn); err != nil {
		return err
	}
	if err := migrateDomainTimeHistory(conn); err != nil {
		return err
	}
	return nil
}

func migrateQueryLogs(conn *sql.DB) error {
	cols, err := tableColumns(conn, "query_logs")
	if err != nil {
		return err
	}
	addCols := []struct {
		name string
		ddl  string
	}{
		{"list_id", "ALTER TABLE query_logs ADD COLUMN list_id INTEGER DEFAULT 0"},
		{"timestamp_ms", "ALTER TABLE query_logs ADD COLUMN timestamp_ms INTEGER DEFAULT 0"},
		{"rcode", "ALTER TABLE query_logs ADD COLUMN rcode TEXT DEFAULT ''"},
		{"latency_ms", "ALTER TABLE query_logs ADD COLUMN latency_ms REAL DEFAULT 0"},
		{"cached", "ALTER TABLE query_logs ADD COLUMN cached INTEGER DEFAULT 0"},
		{"answer_count", "ALTER TABLE query_logs ADD COLUMN answer_count INTEGER DEFAULT 0"},
	}
	for _, c := range addCols {
		if !cols[c.name] {
			if _, err := conn.Exec(c.ddl); err != nil {
				return fmt.Errorf("query_logs add %s: %w", c.name, err)
			}
		}
	}
	if _, err := conn.Exec(`
		UPDATE query_logs
		SET timestamp_ms = CAST(strftime('%s', time) AS INTEGER) * 1000
		WHERE (timestamp_ms IS NULL OR timestamp_ms = 0) AND time IS NOT NULL
	`); err != nil {
		return fmt.Errorf("query_logs backfill timestamp_ms: %w", err)
	}
	_, err = conn.Exec("CREATE INDEX IF NOT EXISTS idx_query_logs_ts ON query_logs(timestamp_ms)")
	return err
}

func migrateBlocklistDomains(conn *sql.DB) error {
	cols, err := tableColumns(conn, "blocklist_domains")
	if err != nil {
		return err
	}
	if !cols["list_id"] {
		if _, err := conn.Exec("ALTER TABLE blocklist_domains ADD COLUMN list_id INTEGER DEFAULT 0"); err != nil {
			return fmt.Errorf("blocklist_domains add list_id: %w", err)
		}
	}
	return nil
}

func migrateDomainHistory(conn *sql.DB) error {
	cols, err := tableColumns(conn, "domain_history")
	if err != nil {
		return err
	}
	if cols["domain_hash"] && cols["domain_enc"] {
		return nil
	}

	tx, err := conn.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.Exec(`
		CREATE TABLE domain_history_new (
			domain_hash TEXT PRIMARY KEY,
			domain_enc TEXT NOT NULL DEFAULT '',
			count INTEGER DEFAULT 0,
			blocked_count INTEGER DEFAULT 0
		)
	`); err != nil {
		return err
	}

	if cols["domain"] {
		type rowData struct {
			raw     string
			count   int
			blocked int
		}
		rows, err := tx.Query("SELECT COALESCE(domain, ''), COALESCE(count, 0), COALESCE(blocked_count, 0) FROM domain_history")
		if err != nil {
			return err
		}
		var items []rowData
		for rows.Next() {
			var item rowData
			if err := rows.Scan(&item.raw, &item.count, &item.blocked); err != nil {
				_ = rows.Close()
				return err
			}
			items = append(items, item)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		_ = rows.Close()

		stmt, err := tx.Prepare(`
			INSERT INTO domain_history_new (domain_hash, domain_enc, count, blocked_count)
			VALUES (?, ?, ?, ?)
			ON CONFLICT(domain_hash) DO UPDATE SET
				count = domain_history_new.count + excluded.count,
				blocked_count = domain_history_new.blocked_count + excluded.blocked_count
		`)
		if err != nil {
			return err
		}
		for _, item := range items {
			plain := DecryptDomain(item.raw)
			dHash := HashDomain(plain)
			if dHash == "" {
				dHash = item.raw
			}
			dEnc := EncryptDomainRandom(plain)
			if _, err := stmt.Exec(dHash, dEnc, item.count, item.blocked); err != nil {
				_ = stmt.Close()
				return err
			}
		}
		_ = stmt.Close()
	}

	if _, err := tx.Exec("DROP TABLE domain_history"); err != nil {
		return err
	}
	if _, err := tx.Exec("ALTER TABLE domain_history_new RENAME TO domain_history"); err != nil {
		return err
	}
	return tx.Commit()
}

func migrateDomainTimeHistory(conn *sql.DB) error {
	cols, err := tableColumns(conn, "domain_time_history")
	if err != nil {
		return err
	}
	if cols["domain_hash"] && cols["domain_enc"] {
		return nil
	}

	tx, err := conn.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.Exec(`
		CREATE TABLE domain_time_history_new (
			domain_hash TEXT NOT NULL,
			bucket INTEGER NOT NULL,
			domain_enc TEXT NOT NULL DEFAULT '',
			queries INTEGER DEFAULT 0,
			blocked INTEGER DEFAULT 0,
			PRIMARY KEY(domain_hash, bucket)
		)
	`); err != nil {
		return err
	}

	if cols["domain"] {
		type rowData struct {
			raw     string
			bucket  int64
			queries int
			blocked int
		}
		rows, err := tx.Query("SELECT COALESCE(domain, ''), bucket, COALESCE(queries, 0), COALESCE(blocked, 0) FROM domain_time_history")
		if err != nil {
			return err
		}
		var items []rowData
		for rows.Next() {
			var item rowData
			if err := rows.Scan(&item.raw, &item.bucket, &item.queries, &item.blocked); err != nil {
				_ = rows.Close()
				return err
			}
			items = append(items, item)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		_ = rows.Close()

		stmt, err := tx.Prepare(`
			INSERT INTO domain_time_history_new (domain_hash, bucket, domain_enc, queries, blocked)
			VALUES (?, ?, ?, ?, ?)
			ON CONFLICT(domain_hash, bucket) DO UPDATE SET
				queries = domain_time_history_new.queries + excluded.queries,
				blocked = domain_time_history_new.blocked + excluded.blocked
		`)
		if err != nil {
			return err
		}
		for _, item := range items {
			plain := DecryptDomain(item.raw)
			dHash := HashDomain(plain)
			if dHash == "" {
				dHash = item.raw
			}
			dEnc := EncryptDomainRandom(plain)
			if _, err := stmt.Exec(dHash, item.bucket, dEnc, item.queries, item.blocked); err != nil {
				_ = stmt.Close()
				return err
			}
		}
		_ = stmt.Close()
	}

	if _, err := tx.Exec("DROP TABLE domain_time_history"); err != nil {
		return err
	}
	if _, err := tx.Exec("ALTER TABLE domain_time_history_new RENAME TO domain_time_history"); err != nil {
		return err
	}
	return tx.Commit()
}
