package filtering

import (
	"bufio"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"

	"github.com/AdguardTeam/urlfilter"
	"github.com/AdguardTeam/urlfilter/filterlist"
	"github.com/AdguardTeam/urlfilter/rules"
	bloom "github.com/bits-and-blooms/bloom/v3"
	lru "github.com/hashicorp/golang-lru/v2"
	"github.com/ugzv/ublockdnsclient/internal/config"
	"github.com/ugzv/ublockdnsclient/internal/db"
)

type cacheEntry struct {
	blocked bool
	rule    string
	listID  int
}

type Engine struct {
	customEngine *urlfilter.DNSEngine
	bloomFilter  *bloom.BloomFilter
	lruCache     *lru.Cache[string, cacheEntry]
}

// RouteActiveLists copies active lists from the master directory to the active directory,
// and copies disabled lists from master to disabled. It returns the paths to the active lists.
func RouteActiveLists(dataDir string, activeURLs []string, allURLs []string) ([]string, error) {
	masterDir := filepath.Join(dataDir, "master")
	activeDir := filepath.Join(dataDir, "active")
	disabledDir := filepath.Join(dataDir, "disabled")

	if err := os.MkdirAll(activeDir, 0o755); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(disabledDir, 0o755); err != nil {
		return nil, err
	}

	cleanDir(activeDir)
	cleanDir(disabledDir)

	activeMap := make(map[string]bool)
	for _, u := range activeURLs {
		activeMap[u] = true
	}

	seenURL := make(map[string]bool)
	var activePaths []string

	routeOne := func(u string, isActive bool) {
		if seenURL[u] {
			return
		}
		seenURL[u] = true
		hash := fmt.Sprintf("%x", sha256.Sum256([]byte(u)))
		fileName := fmt.Sprintf("list_%s.txt", hash[:16])
		masterPath := filepath.Join(masterDir, fileName)
		if _, err := os.Stat(masterPath); os.IsNotExist(err) {
			return
		}
		if isActive {
			activePath := filepath.Join(activeDir, fileName)
			if err := copyFile(masterPath, activePath); err == nil {
				activePaths = append(activePaths, activePath)
			}
		} else {
			disabledPath := filepath.Join(disabledDir, fileName)
			_ = copyFile(masterPath, disabledPath)
		}
	}

	for _, u := range allURLs {
		routeOne(u, activeMap[u])
	}
	for _, u := range activeURLs {
		routeOne(u, true)
	}

	return activePaths, nil
}

func cleanDir(dir string) {
	d, err := os.Open(dir)
	if err != nil {
		return
	}
	defer d.Close()
	names, err := d.Readdirnames(-1)
	if err != nil {
		return
	}
	for _, name := range names {
		_ = os.RemoveAll(filepath.Join(dir, name))
	}
}

func copyFile(src, dst string) error {
	if err := os.Link(src, dst); err == nil {
		return nil
	}
	source, err := os.Open(src)
	if err != nil {
		return err
	}
	defer source.Close()
	destination, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer destination.Close()
	_, err = io.Copy(destination, source)
	return err
}

func extractDomain(line string) string {
	line = strings.ToLower(strings.TrimSpace(line))
	if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "!") || strings.HasPrefix(line, "@@") {
		return ""
	}
	if idx := strings.IndexByte(line, '#'); idx != -1 {
		line = strings.TrimSpace(line[:idx])
		if line == "" {
			return ""
		}
	}
	// Hosts file format: "0.0.0.0 example.com" or "127.0.0.1 example.com"
	if strings.HasPrefix(line, "0.0.0.0 ") || strings.HasPrefix(line, "0.0.0.0\t") ||
		strings.HasPrefix(line, "127.0.0.1 ") || strings.HasPrefix(line, "127.0.0.1\t") ||
		strings.HasPrefix(line, ":: ") || strings.HasPrefix(line, "::\t") ||
		strings.HasPrefix(line, "::1 ") || strings.HasPrefix(line, "::1\t") {
		parts := strings.Fields(line)
		if len(parts) >= 2 {
			d := strings.TrimSuffix(parts[1], ".")
			if d == "localhost" || d == "0.0.0.0" || d == "127.0.0.1" || d == "::" || d == "::1" || d == "local" {
				return ""
			}
			return d
		}
		return ""
	}
	// Adblock format: "||example.com^" or "||example.com^$important"
	if strings.HasPrefix(line, "||") {
		line = strings.TrimPrefix(line, "||")
		if idx := strings.IndexByte(line, '^'); idx != -1 {
			line = line[:idx]
		}
		if idx := strings.IndexByte(line, '$'); idx != -1 {
			line = line[:idx]
		}
		line = strings.TrimSuffix(strings.TrimSpace(line), ".")
		if strings.ContainsAny(line, "/*? ") || line == "" {
			return ""
		}
		return line
	}
	if strings.ContainsAny(line, "/*? \t") {
		return ""
	}
	return strings.TrimSuffix(line, ".")
}

type listInput struct {
	path   string
	listID int
}

func resolveListInputs(listPaths []string) []listInput {
	catalogIDByFile := make(map[string]int, len(config.Catalog))
	for i, item := range config.Catalog {
		hash := fmt.Sprintf("%x", sha256.Sum256([]byte(item.URL)))
		catalogIDByFile[fmt.Sprintf("list_%s.txt", hash[:16])] = i + 1
	}

	hasCatalogMatch := false
	for _, p := range listPaths {
		if _, ok := catalogIDByFile[filepath.Base(p)]; ok {
			hasCatalogMatch = true
			break
		}
	}

	inputs := make([]listInput, 0, len(listPaths))
	nextCustomID := 1
	if hasCatalogMatch {
		nextCustomID = len(config.Catalog) + 1
	}
	for _, p := range listPaths {
		if catID, ok := catalogIDByFile[filepath.Base(p)]; ok {
			inputs = append(inputs, listInput{path: p, listID: catID})
		} else {
			inputs = append(inputs, listInput{path: p, listID: nextCustomID})
			nextCustomID++
		}
	}
	return inputs
}

func computeListsSignature(inputs []listInput) string {
	var b strings.Builder
	for _, in := range inputs {
		info, err := os.Stat(in.path)
		if err == nil {
			fmt.Fprintf(&b, "%s:%d:%d:%d;", in.path, in.listID, info.Size(), info.ModTime().UnixNano())
		} else {
			fmt.Fprintf(&b, "%s:%d:missing;", in.path, in.listID)
		}
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(b.String())))
}

var engineBuildMu sync.Mutex

const bloomMagicPrefix = "UBF1:"

func NewEngine(listPaths []string, customRules []string, dataDir string) (*Engine, error) {
	engineBuildMu.Lock()
	defer engineBuildMu.Unlock()

	conn := db.GetDB()
	if conn == nil {
		return nil, fmt.Errorf("database is not initialized")
	}

	var customEngine *urlfilter.DNSEngine
	if len(customRules) > 0 {
		text := strings.Join(customRules, "\n")
		fl := filterlist.NewString(&filterlist.StringConfig{
			ID:             rules.ListID(9999),
			RulesText:      text,
			IgnoreCosmetic: true,
		})
		storage, err := filterlist.NewRuleStorage([]filterlist.Interface{fl})
		if err != nil {
			return nil, fmt.Errorf("failed to parse custom rules: %w", err)
		}
		customEngine = urlfilter.NewDNSEngine(storage)
	}

	cache, _ := lru.New[string, cacheEntry](100000)
	bf := bloom.NewWithEstimates(5000000, 0.01)
	bloomPath := filepath.Join(dataDir, "bloom.bin")

	inputs := resolveListInputs(listPaths)
	pathsHash := computeListsSignature(inputs)

	_, _ = conn.Exec("CREATE TABLE IF NOT EXISTS app_state (key TEXT PRIMARY KEY, value TEXT)")

	var lastHash string
	_ = conn.QueryRow("SELECT value FROM app_state WHERE key = 'last_parsed_hash_v3'").Scan(&lastHash)

	if pathsHash == lastHash {
		f, err := os.Open(bloomPath)
		if err == nil {
			expectedHeader := bloomMagicPrefix + pathsHash + "\n"
			header := make([]byte, len(expectedHeader))
			_, hdrErr := io.ReadFull(f, header)
			if hdrErr == nil && string(header) == expectedHeader {
				if _, err = bf.ReadFrom(f); err == nil {
					_ = f.Close()
					log.Printf("Successfully loaded Bloom Filter from binary cache.")
					return &Engine{
						customEngine: customEngine,
						bloomFilter:  bf,
						lruCache:     cache,
					}, nil
				}
			}
			_ = f.Close()
		}
		log.Printf("Failed to load from binary cache, rebuilding from scratch...")
	}

	log.Printf("Parsing %d blocklists and building Bloom Filter / SQLite DB...", len(inputs))

	domainCount, err := populateStaging(conn, inputs, bf, 50000)
	if err != nil {
		return nil, err
	}

	if err := swapStagingTable(conn, pathsHash); err != nil {
		return nil, err
	}

	// Save Bloom filter atomically to binary cache with pathsHash header.
	if dataDir != "" {
		tmpBloom := bloomPath + ".tmp"
		if f, err := os.Create(tmpBloom); err == nil {
			_, hErr := f.WriteString(bloomMagicPrefix + pathsHash + "\n")
			var wErr error
			if hErr == nil {
				_, wErr = bf.WriteTo(f)
			}
			cErr := f.Close()
			if hErr == nil && wErr == nil && cErr == nil {
				if err := os.Rename(tmpBloom, bloomPath); err != nil {
					log.Printf("Failed to rename bloom filter: %v", err)
					_ = os.Remove(tmpBloom)
				}
			} else {
				_ = os.Remove(tmpBloom)
			}
		} else {
			log.Printf("Failed to save bloom filter: %v", err)
		}
	}

	log.Printf("Successfully indexed %d domains into Bloom Filter and SQLite.", domainCount)

	// Force Go to immediately release parsed memory back to the OS
	debug.FreeOSMemory()

	return &Engine{
		customEngine: customEngine,
		bloomFilter:  bf,
		lruCache:     cache,
	}, nil
}

func populateStaging(conn *sql.DB, inputs []listInput, bf *bloom.BloomFilter, batchSize int) (int, error) {
	db.WriteMu.Lock()
	defer db.WriteMu.Unlock()

	if _, err := conn.Exec("CREATE TABLE IF NOT EXISTS blocklist_domains_staging (domain TEXT PRIMARY KEY, list_id INTEGER DEFAULT 0)"); err != nil {
		return 0, fmt.Errorf("failed to create staging table: %w", err)
	}
	if _, err := conn.Exec("DELETE FROM blocklist_domains_staging"); err != nil {
		return 0, fmt.Errorf("failed to clear staging table: %w", err)
	}

	tx, err := conn.Begin()
	if err != nil {
		return 0, fmt.Errorf("failed to begin staging tx: %w", err)
	}
	stmt, err := tx.Prepare("INSERT OR IGNORE INTO blocklist_domains_staging (domain, list_id) VALUES (?, ?)")
	if err != nil {
		_ = tx.Rollback()
		return 0, err
	}

	domainCount := 0
	for _, in := range inputs {
		if err := parseListIntoStaging(conn, in, bf, &tx, &stmt, &domainCount, batchSize); err != nil {
			if stmt != nil {
				_ = stmt.Close()
			}
			if tx != nil {
				_ = tx.Rollback()
			}
			return 0, err
		}
	}

	if err := stmt.Close(); err != nil {
		_ = tx.Rollback()
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("failed to commit staging batch tx: %w", err)
	}
	return domainCount, nil
}

func swapStagingTable(conn *sql.DB, pathsHash string) error {
	db.WriteMu.Lock()
	defer db.WriteMu.Unlock()

	swapTx, err := conn.Begin()
	if err != nil {
		return fmt.Errorf("failed to begin atomic swap tx: %w", err)
	}
	if _, err := swapTx.Exec("DROP TABLE IF EXISTS blocklist_domains"); err != nil {
		_ = swapTx.Rollback()
		return fmt.Errorf("failed to drop old blocklist_domains: %w", err)
	}
	if _, err := swapTx.Exec("ALTER TABLE blocklist_domains_staging RENAME TO blocklist_domains"); err != nil {
		_ = swapTx.Rollback()
		return fmt.Errorf("failed to rename staging table: %w", err)
	}
	if _, err := swapTx.Exec("CREATE TABLE IF NOT EXISTS blocklist_domains_staging (domain TEXT PRIMARY KEY, list_id INTEGER DEFAULT 0)"); err != nil {
		_ = swapTx.Rollback()
		return fmt.Errorf("failed to recreate staging table: %w", err)
	}
	if _, err := swapTx.Exec("INSERT INTO app_state (key, value) VALUES ('last_parsed_hash_v3', ?) ON CONFLICT(key) DO UPDATE SET value = ?", pathsHash, pathsHash); err != nil {
		_ = swapTx.Rollback()
		return fmt.Errorf("failed to store parsed hash: %w", err)
	}
	if err := swapTx.Commit(); err != nil {
		return fmt.Errorf("failed to commit atomic swap: %w", err)
	}
	return nil
}

func parseListIntoStaging(conn *sql.DB, in listInput, bf *bloom.BloomFilter, tx **sql.Tx, stmt **sql.Stmt, domainCount *int, batchSize int) error {
	file, err := os.Open(in.path)
	if err != nil {
		log.Printf("Failed to open list %s: %v", in.path, err)
		return nil
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	for scanner.Scan() {
		d := extractDomain(scanner.Text())
		if d == "" {
			continue
		}
		bf.AddString(d)
		if _, err := (*stmt).Exec(d, in.listID); err != nil {
			return fmt.Errorf("failed to insert domain %s into staging: %w", d, err)
		}
		*domainCount++

		// Batch commit to prevent SQLite transaction memory from ballooning
		if *domainCount%batchSize == 0 {
			log.Printf("Parsed %d domains so far...", *domainCount)
			if err := (*stmt).Close(); err != nil {
				return fmt.Errorf("failed to close batch stmt: %w", err)
			}
			if err := (*tx).Commit(); err != nil {
				return fmt.Errorf("failed to commit batch tx: %w", err)
			}

			newTx, err := conn.Begin()
			if err != nil {
				return fmt.Errorf("failed to begin batch tx: %w", err)
			}
			newStmt, err := newTx.Prepare("INSERT OR IGNORE INTO blocklist_domains_staging (domain, list_id) VALUES (?, ?)")
			if err != nil {
				_ = newTx.Rollback()
				return fmt.Errorf("failed to prepare batch stmt: %w", err)
			}
			*tx = newTx
			*stmt = newStmt
		}
	}
	if err := scanner.Err(); err != nil {
		log.Printf("Error reading file %s: %v", in.path, err)
	}
	return nil
}

// Check returns true if the domain is blocked, along with the rule text and list ID.
func (e *Engine) Check(domain string, qtype uint16) (bool, string, int) {
	domain = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(domain), "."))
	if domain == "" {
		return false, "", 0
	}

	// 1. Check Custom Rules (InMemory)
	if e.customEngine != nil {
		res, matched := e.customEngine.Match(domain)
		if matched && res.NetworkRule != nil {
			if res.NetworkRule.Whitelist {
				return false, "", 0
			}
			return true, res.NetworkRule.Text(), 9999
		}
	}

	// 2. Check LRU Cache
	if cached, ok := e.lruCache.Get(domain); ok {
		if cached.blocked {
			return true, cached.rule, cached.listID
		}
		return false, "", 0
	}

	// 3. Prepare domains to check (exact + parents)
	domainsToCheck := []string{domain}
	parts := strings.Split(domain, ".")
	for i := 1; i < len(parts)-1; i++ {
		domainsToCheck = append(domainsToCheck, strings.Join(parts[i:], "."))
	}

	// 4. Check Bloom Filter -> SQLite
	isBlocked := false
	matchedDomain := ""
	matchedListID := 0
	if conn := db.GetDB(); conn != nil {
		for _, d := range domainsToCheck {
			if e.bloomFilter.TestString(d) {
				var lid sql.NullInt64
				err := conn.QueryRow("SELECT list_id FROM blocklist_domains WHERE domain = ?", d).Scan(&lid)
				if err == nil {
					isBlocked = true
					matchedDomain = d
					if lid.Valid {
						matchedListID = int(lid.Int64)
					}
					break
				}
			}
		}
	}

	// 5. Update LRU and Return
	if isBlocked {
		ruleText := "Blocklist: " + matchedDomain
		e.lruCache.Add(domain, cacheEntry{
			blocked: true,
			rule:    ruleText,
			listID:  matchedListID,
		})
		return true, ruleText, matchedListID
	}

	e.lruCache.Add(domain, cacheEntry{blocked: false})
	return false, "", 0
}
