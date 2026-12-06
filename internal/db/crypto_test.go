package db

import (
	"bytes"
	"database/sql"
	"encoding/base64"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	_ "modernc.org/sqlite"
)

func TestInitEncryptionHKDFAndErrorHandling(t *testing.T) {
	dir := t.TempDir()
	if err := InitEncryption(dir); err != nil {
		t.Fatalf("InitEncryption failed: %v", err)
	}

	keyPath := filepath.Join(dir, "db_key.bin")
	info, err := os.Stat(keyPath)
	if err != nil {
		t.Fatalf("db_key.bin not created: %v", err)
	}
	if info.Size() != 32 {
		t.Fatalf("expected 32-byte db_key.bin, got %d", info.Size())
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 permissions, got %o", info.Mode().Perm())
	}

	cryptoMu.RLock()
	mKey := append([]byte(nil), masterKey...)
	eKey := append([]byte(nil), encKey...)
	hKey := append([]byte(nil), macKey...)
	cryptoMu.RUnlock()

	if bytes.Equal(mKey, eKey) || bytes.Equal(mKey, hKey) || bytes.Equal(eKey, hKey) {
		t.Fatalf("HKDF derived keys must be domain-separated and distinct from masterKey")
	}

	// Corrupt length key file should fail cleanly rather than overwriting
	badDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(badDir, "db_key.bin"), []byte("short"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := InitEncryption(badDir); err == nil {
		t.Fatalf("expected error for invalid db_key.bin length")
	}
	if hasEncryptionKeys() {
		t.Fatalf("expected stale encryption keys to be cleared after InitEncryption failure")
	}
	if encPlain := EncryptDomainRandom("secret.example"); encPlain == "secret.example" {
		t.Fatalf("expected EncryptDomainRandom never to fall back to plaintext when keys are cleared")
	}

	// Unwritable directory (file path used as directory) must return error
	blockingFile := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blockingFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := InitEncryption(blockingFile); err == nil {
		t.Fatalf("expected error when dataDir is not writable directory")
	}

	// Restore valid key dir for remaining tests
	if err := InitEncryption(dir); err != nil {
		t.Fatal(err)
	}
}

func TestEncryptDecryptRandomAndLegacyCompatibility(t *testing.T) {
	dir := t.TempDir()
	if err := InitEncryption(dir); err != nil {
		t.Fatalf("InitEncryption failed: %v", err)
	}

	domain := "ads.tracker.example.com"
	enc1 := EncryptDomainRandom(domain)
	enc2 := EncryptDomainRandom(domain)
	if enc1 == domain || enc2 == domain {
		t.Fatalf("expected encrypted output, got plaintext")
	}
	if enc1 == enc2 {
		t.Fatalf("expected random IV per encryption, got identical ciphertexts")
	}

	raw1, err := base64.StdEncoding.DecodeString(enc1)
	if err != nil {
		t.Fatalf("EncryptDomainRandom must produce valid base64: %v", err)
	}
	if len(raw1) != gcmNonceSize+len(domain)+gcmTagSize {
		t.Fatalf("unexpected ciphertext length: got %d, want %d", len(raw1), gcmNonceSize+len(domain)+gcmTagSize)
	}

	if got := DecryptDomain(enc1); got != domain {
		t.Fatalf("DecryptDomain(enc1) = %q, want %q", got, domain)
	}
	if got := DecryptDomain(enc2); got != domain {
		t.Fatalf("DecryptDomain(enc2) = %q, want %q", got, domain)
	}

	// Legacy deterministic GCM ciphertext must still decrypt seamlessly
	legacy := EncryptDomain(domain)
	if legacy == enc1 || legacy == domain {
		t.Fatalf("expected distinct legacy ciphertext")
	}
	if got := DecryptDomain(legacy); got != domain {
		t.Fatalf("DecryptDomain(legacy) = %q, want %q", got, domain)
	}

	// Plaintext and malformed values pass through safely
	if got := DecryptDomain("plain.example.com"); got != "plain.example.com" {
		t.Fatalf("expected passthrough for plaintext, got %q", got)
	}
	if got := DecryptDomain(""); got != "" {
		t.Fatalf("expected empty string, got %q", got)
	}
}

func TestHashDomainKeyedDeterministic(t *testing.T) {
	dir1 := t.TempDir()
	if err := InitEncryption(dir1); err != nil {
		t.Fatal(err)
	}

	h1 := HashDomain("Ads.Example.COM.")
	h2 := HashDomain("ads.example.com")
	if h1 == "" || len(h1) != 64 {
		t.Fatalf("expected 64-char hex HMAC-SHA256 tag, got %q", h1)
	}
	if h1 != h2 {
		t.Fatalf("expected canonicalized domain hashes to match: %q != %q", h1, h2)
	}

	dir2 := t.TempDir()
	if err := InitEncryption(dir2); err != nil {
		t.Fatal(err)
	}
	h3 := HashDomain("ads.example.com")
	if h1 == h3 {
		t.Fatalf("expected keyed HMAC-SHA256 to differ across distinct db_key.bin keys")
	}
}

func TestInitDBLegacyMigrationAndIdempotency(t *testing.T) {
	dir := t.TempDir()
	if err := InitEncryption(dir); err != nil {
		t.Fatal(err)
	}

	// Create a legacy SQLite DB with old schema and legacy EncryptDomain entries
	dbPath := filepath.Join(dir, "ublockdns.db")
	legacyConn, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	legacyDDL := `
	CREATE TABLE query_logs (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		domain TEXT,
		type TEXT,
		action TEXT,
		speed TEXT,
		rule TEXT,
		list_id INTEGER,
		time DATETIME DEFAULT CURRENT_TIMESTAMP
	);
	CREATE TABLE domain_history (
		domain TEXT PRIMARY KEY,
		count INTEGER DEFAULT 0,
		blocked_count INTEGER DEFAULT 0
	);
	CREATE TABLE time_history (
		bucket INTEGER PRIMARY KEY,
		queries INTEGER DEFAULT 0,
		blocked INTEGER DEFAULT 0
	);
	CREATE TABLE domain_time_history (
		domain TEXT,
		bucket INTEGER,
		queries INTEGER DEFAULT 0,
		blocked INTEGER DEFAULT 0,
		PRIMARY KEY(domain, bucket)
	);
	CREATE TABLE blocklist_domains (
		domain TEXT PRIMARY KEY
	);
	`
	if _, err := legacyConn.Exec(legacyDDL); err != nil {
		_ = legacyConn.Close()
		t.Fatal(err)
	}

	legacyEnc := EncryptDomain("legacy.ads.example")
	if _, err := legacyConn.Exec("INSERT INTO query_logs (domain, type, action, speed, rule, list_id) VALUES (?, 'A', 'BLOCKED', '1ms', 'rule1', 2)", legacyEnc); err != nil {
		_ = legacyConn.Close()
		t.Fatal(err)
	}
	if _, err := legacyConn.Exec("INSERT INTO domain_history (domain, count, blocked_count) VALUES (?, 7, 5)", legacyEnc); err != nil {
		_ = legacyConn.Close()
		t.Fatal(err)
	}
	if _, err := legacyConn.Exec("INSERT INTO domain_time_history (domain, bucket, queries, blocked) VALUES (?, 1700000100, 4, 3)", legacyEnc); err != nil {
		_ = legacyConn.Close()
		t.Fatal(err)
	}
	if _, err := legacyConn.Exec("INSERT INTO blocklist_domains (domain) VALUES ('legacy.ads.example')"); err != nil {
		_ = legacyConn.Close()
		t.Fatal(err)
	}
	_ = legacyConn.Close()

	// Run InitDB migration
	if err := InitDB(dir); err != nil {
		t.Fatalf("InitDB migration failed: %v", err)
	}
	t.Cleanup(func() { _ = CloseDB() })

	// Running InitDB again must be idempotent
	if err := InitDB(dir); err != nil {
		t.Fatalf("second InitDB call failed: %v", err)
	}

	expectedHash := HashDomain("legacy.ads.example")

	var encHist string
	var cnt, blk int
	if err := DB.QueryRow("SELECT domain_enc, count, blocked_count FROM domain_history WHERE domain_hash = ?", expectedHash).Scan(&encHist, &cnt, &blk); err != nil {
		t.Fatalf("migrated domain_history lookup failed: %v", err)
	}
	if cnt != 7 || blk != 5 || DecryptDomain(encHist) != "legacy.ads.example" {
		t.Fatalf("unexpected migrated domain_history values: enc=%q(%q) cnt=%d blk=%d", encHist, DecryptDomain(encHist), cnt, blk)
	}

	var dtEnc string
	var dtQ, dtB int
	if err := DB.QueryRow("SELECT domain_enc, queries, blocked FROM domain_time_history WHERE domain_hash = ? AND bucket = 1700000100", expectedHash).Scan(&dtEnc, &dtQ, &dtB); err != nil {
		t.Fatalf("migrated domain_time_history lookup failed: %v", err)
	}
	if dtQ != 4 || dtB != 3 || DecryptDomain(dtEnc) != "legacy.ads.example" {
		t.Fatalf("unexpected migrated domain_time_history values: q=%d b=%d domain=%q", dtQ, dtB, DecryptDomain(dtEnc))
	}

	var tsMs int64
	var listID int
	if err := DB.QueryRow("SELECT timestamp_ms, list_id FROM query_logs LIMIT 1").Scan(&tsMs, &listID); err != nil {
		t.Fatalf("migrated query_logs scan failed: %v", err)
	}
	if tsMs <= 0 || listID != 2 {
		t.Fatalf("expected backfilled timestamp_ms > 0 and list_id=2, got tsMs=%d listID=%d", tsMs, listID)
	}

	var blListID int
	if err := DB.QueryRow("SELECT list_id FROM blocklist_domains WHERE domain = 'legacy.ads.example'").Scan(&blListID); err != nil {
		t.Fatalf("migrated blocklist_domains scan failed: %v", err)
	}
	if blListID != 0 {
		t.Fatalf("expected default list_id=0, got %d", blListID)
	}
}
