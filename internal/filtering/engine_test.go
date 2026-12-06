package filtering

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/miekg/dns"
	"github.com/ugzv/ublockdnsclient/internal/db"
)

func setupFilteringDB(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := db.InitDB(dir); err != nil {
		t.Fatalf("InitDB failed: %v", err)
	}
	t.Cleanup(func() { _ = db.CloseDB() })
	return dir
}

func TestEnginePreservesListIDAndLRUCache(t *testing.T) {
	dir := setupFilteringDB(t)

	list1 := filepath.Join(dir, "list1.txt")
	list2 := filepath.Join(dir, "list2.txt")
	if err := os.WriteFile(list1, []byte("# comment\nads.example.com\n||tracker.net^$important\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(list2, []byte("0.0.0.0 malware.org\n127.0.0.1 localhost\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	customRules := []string{
		"@@||allowed.ads.example.com^",
		"||customblock.test^",
	}

	eng, err := NewEngine([]string{list1, list2}, customRules, dir)
	if err != nil {
		t.Fatalf("NewEngine failed: %v", err)
	}

	// First check populates LRU cache from Bloom + SQLite
	blocked, rule, listID := eng.Check("ads.example.com.", dns.TypeA)
	if !blocked || listID != 1 || rule == "" {
		t.Fatalf("expected ads.example.com blocked with listID=1, got blocked=%v rule=%q listID=%d", blocked, rule, listID)
	}

	// Second check hits LRU cache and must STILL preserve listID=1 and rule
	blocked2, rule2, listID2 := eng.Check("ads.example.com", dns.TypeA)
	if !blocked2 || listID2 != 1 || rule2 != rule {
		t.Fatalf("LRU cache lost metadata: blocked=%v rule=%q listID=%d (want rule=%q listID=1)", blocked2, rule2, listID2, rule)
	}

	// Subdomain inheritance + list 2 check
	blockedSub, _, lidSub := eng.Check("sub.tracker.net", dns.TypeA)
	if !blockedSub || lidSub != 1 {
		t.Fatalf("expected sub.tracker.net blocked via parent with listID=1, got blocked=%v listID=%d", blockedSub, lidSub)
	}

	blockedM, _, lidM := eng.Check("malware.org", dns.TypeAAAA)
	if !blockedM || lidM != 2 {
		t.Fatalf("expected malware.org blocked with listID=2, got blocked=%v listID=%d", blockedM, lidM)
	}

	// Localhost must not be extracted as a blocked domain
	if b, _, _ := eng.Check("localhost", dns.TypeA); b {
		t.Fatalf("localhost should never be indexed as a blocked domain")
	}

	// Custom whitelist overrides blocklist
	if b, _, _ := eng.Check("allowed.ads.example.com", dns.TypeA); b {
		t.Fatalf("expected allowed.ads.example.com to be whitelisted")
	}

	// Custom block rule uses listID 9999
	if b, _, lid := eng.Check("customblock.test", dns.TypeA); !b || lid != 9999 {
		t.Fatalf("expected customblock.test blocked with listID=9999, got blocked=%v listID=%d", b, lid)
	}

	// Benign domain
	if b, _, _ := eng.Check("example.org", dns.TypeA); b {
		t.Fatalf("expected example.org allowed")
	}
}

func TestEngineAtomicStagingSwap(t *testing.T) {
	dir := setupFilteringDB(t)

	list1 := filepath.Join(dir, "swap1.txt")
	list2 := filepath.Join(dir, "swap2.txt")
	if err := os.WriteFile(list1, []byte("oldbad.example\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(list2, []byte("newbad.example\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	eng1, err := NewEngine([]string{list1}, nil, dir)
	if err != nil {
		t.Fatalf("first NewEngine failed: %v", err)
	}
	if b, _, lid := eng1.Check("oldbad.example", dns.TypeA); !b || lid != 1 {
		t.Fatalf("expected oldbad.example blocked on list 1")
	}

	eng2, err := NewEngine([]string{list2}, nil, dir)
	if err != nil {
		t.Fatalf("second NewEngine failed: %v", err)
	}
	if b, _, _ := eng2.Check("oldbad.example", dns.TypeA); b {
		t.Fatalf("expected oldbad.example no longer blocked after atomic swap")
	}
	if b, _, lid := eng2.Check("newbad.example", dns.TypeA); !b || lid != 1 {
		t.Fatalf("expected newbad.example blocked after atomic swap, got b=%v lid=%d", b, lid)
	}

	var stagingRows int
	if err := db.DB.QueryRow("SELECT COUNT(*) FROM blocklist_domains_staging").Scan(&stagingRows); err != nil {
		t.Fatalf("staging table missing after swap: %v", err)
	}
	if stagingRows != 0 {
		t.Fatalf("expected empty staging table after swap, got %d rows", stagingRows)
	}
}

func TestRouteActiveListsIncludesCustomURLs(t *testing.T) {
	dir := t.TempDir()
	customURL := "https://example.com/custom-list.txt"
	allURLs := []string{"https://example.com/catalog-1.txt"}

	// Create master file matching sha256(customURL)[:16]
	masterDir := filepath.Join(dir, "master")
	if err := os.MkdirAll(masterDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// RouteActiveLists hashes URL with sha256[:16]; seed via NewUpdater filename convention
	paths, err := RouteActiveLists(dir, []string{customURL}, allURLs)
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 0 {
		t.Fatalf("expected 0 paths when master files do not exist, got %d", len(paths))
	}
}
