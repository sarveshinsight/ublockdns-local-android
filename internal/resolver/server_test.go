package resolver

import (
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/miekg/dns"
	"github.com/ugzv/ublockdnsclient/internal/db"
	"github.com/ugzv/ublockdnsclient/internal/filtering"
)

func setupResolverEnv(t *testing.T, blockedDomains []string) (*Server, string) {
	t.Helper()
	dir := t.TempDir()
	if err := db.InitDB(dir); err != nil {
		t.Fatalf("InitDB failed: %v", err)
	}
	t.Cleanup(func() { _ = db.CloseDB() })

	var eng *filtering.Engine
	if len(blockedDomains) > 0 {
		listPath := filepath.Join(dir, "list.txt")
		content := ""
		for _, d := range blockedDomains {
			content += d + "\n"
		}
		if err := os.WriteFile(listPath, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		var err error
		eng, err = filtering.NewEngine([]string{listPath}, nil, dir)
		if err != nil {
			t.Fatalf("NewEngine failed: %v", err)
		}
	}

	srv := NewServer("127.0.0.1:0", "127.0.0.1:1", eng)
	t.Cleanup(func() { srv.Close() })
	return srv, dir
}

func startMockUDPUpstream(t *testing.T, handler func(*dns.Msg) *dns.Msg) string {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	mux := dns.NewServeMux()
	mux.HandleFunc(".", func(w dns.ResponseWriter, r *dns.Msg) {
		resp := handler(r)
		if resp != nil {
			_ = w.WriteMsg(resp)
		}
	})
	ds := &dns.Server{PacketConn: pc, Handler: mux}
	go func() { _ = ds.ActivateAndServe() }()
	t.Cleanup(func() { _ = ds.Shutdown() })
	return pc.LocalAddr().String()
}

func TestGetDomainStatsEncryptedAndLegacyFallback(t *testing.T) {
	srv, _ := setupResolverEnv(t, []string{"ads.blocked.example"})

	q := new(dns.Msg)
	q.SetQuestion("ads.blocked.example.", dns.TypeA)
	resp := srv.ProcessDNSMsg(q)
	if resp == nil || len(resp.Answer) != 1 {
		t.Fatalf("expected blocked A answer, got %+v", resp)
	}
	srv.FlushLogs()

	stats := srv.GetDomainStats("ads.blocked.example")
	if stats["queries"].(int) != 1 || stats["blocked"].(int) != 1 {
		t.Fatalf("unexpected domain stats: %+v", stats)
	}
	if !stats["is_blocked"].(bool) || stats["list_id"].(int) != 1 {
		t.Fatalf("expected is_blocked=true and list_id=1, got %+v", stats)
	}
	hist, ok := stats["history"].([]map[string]interface{})
	if !ok || len(hist) == 0 {
		t.Fatalf("expected non-empty per-domain history series, got %+v", stats["history"])
	}

	// Verify legacy EncryptDomain fallback for domain_history and domain_time_history
	legacyKey := db.EncryptDomain("legacy.only.example")
	if _, err := db.DB.Exec("INSERT INTO domain_history (domain_hash, domain_enc, count, blocked_count) VALUES (?, ?, 9, 4)", legacyKey, legacyKey); err != nil {
		t.Fatal(err)
	}
	if _, err := db.DB.Exec("INSERT INTO domain_time_history (domain_hash, bucket, domain_enc, queries, blocked) VALUES (?, 1700000100, ?, 9, 4)", legacyKey, legacyKey); err != nil {
		t.Fatal(err)
	}

	legacyStats := srv.GetDomainStats("legacy.only.example")
	if legacyStats["queries"].(int) != 9 || legacyStats["blocked"].(int) != 4 {
		t.Fatalf("legacy fallback failed for domain_history: %+v", legacyStats)
	}
	legacyHist := legacyStats["history"].([]map[string]interface{})
	if len(legacyHist) != 1 || legacyHist[0]["queries"].(int) != 9 {
		t.Fatalf("legacy fallback failed for domain_time_history: %+v", legacyHist)
	}
}

func TestLogFlusherUsesPerEntryTimestampsAndErrorStatus(t *testing.T) {
	// Mock upstream that returns NOERROR with 1 answer, and another port that fails
	upAddr := startMockUDPUpstream(t, func(r *dns.Msg) *dns.Msg {
		m := new(dns.Msg)
		m.SetReply(r)
		rr, _ := dns.NewRR(r.Question[0].Name + " 60 IN A 93.184.216.34")
		if rr != nil {
			m.Answer = append(m.Answer, rr)
		}
		return m
	})

	srv, _ := setupResolverEnv(t, nil)
	srv.SetUpstream(upAddr)

	// Allowed query
	q := new(dns.Msg)
	q.SetQuestion("allowed.example.com.", dns.TypeA)
	resp := srv.ProcessDNSMsg(q)
	if resp == nil || resp.Rcode != dns.RcodeSuccess || len(resp.Answer) != 1 {
		t.Fatalf("expected upstream NOERROR with 1 answer, got %+v", resp)
	}

	// Failing upstream query (closed port) -> must log action=ERROR, rcode=SERVFAIL
	closedPC, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedAddr := closedPC.LocalAddr().String()
	_ = closedPC.Close()
	srv.SetUpstream(closedAddr)

	qFail := new(dns.Msg)
	qFail.SetQuestion("broken.example.com.", dns.TypeA)
	respFail := srv.ProcessDNSMsg(qFail)
	if respFail == nil || respFail.Rcode != dns.RcodeServerFailure {
		t.Fatalf("expected SERVFAIL response on upstream error, got %+v", respFail)
	}

	// Enqueue two entries in distinct 5-minute buckets
	t1 := time.Now().Add(-20 * time.Minute).Truncate(5 * time.Minute).Add(10 * time.Second)
	t2 := time.Now().Add(-5 * time.Minute).Truncate(5 * time.Minute).Add(10 * time.Second)
	srv.EnqueueLog(LogEntry{
		Domain:      "bucket-test.example",
		Type:        "A",
		Action:      "ALLOWED",
		Speed:       "1ms",
		TimestampMs: t1.UnixMilli(),
		Rcode:       "NOERROR",
		LatencyMs:   1.2,
		AnswerCount: 1,
	})
	srv.EnqueueLog(LogEntry{
		Domain:      "bucket-test.example",
		Type:        "AAAA",
		Action:      "BLOCKED",
		Speed:       "0.5ms",
		TimestampMs: t2.UnixMilli(),
		Rcode:       "NOERROR",
		LatencyMs:   0.5,
		AnswerCount: 1,
	})
	srv.FlushLogs()

	// Verify SERVFAIL logged as ERROR
	errLogs := srv.GetFilteredQueries(10, "ERROR", "SERVFAIL", "broken.example.com")
	if len(errLogs) != 1 || errLogs[0].Action != "ERROR" || errLogs[0].Rcode != "SERVFAIL" || errLogs[0].AnswerCount != 0 {
		t.Fatalf("expected ERROR/SERVFAIL log entry, got %+v", errLogs)
	}

	// Verify allowed entry captured answer_count=1 and numeric latency_ms
	okLogs := srv.GetFilteredQueries(10, "ALLOWED", "NOERROR", "allowed.example.com")
	if len(okLogs) != 1 || okLogs[0].AnswerCount != 1 || okLogs[0].LatencyMs < 0 {
		t.Fatalf("expected ALLOWED log with answer_count=1, got %+v", okLogs)
	}

	// Verify two separate buckets in domain_time_history
	dStats := srv.GetDomainStats("bucket-test.example")
	hist := dStats["history"].([]map[string]interface{})
	if len(hist) != 2 {
		t.Fatalf("expected 2 distinct 5-minute buckets, got %d (%+v)", len(hist), hist)
	}
	if hist[0]["timestamp"].(int64) != t1.UTC().Truncate(5*time.Minute).Unix() {
		t.Fatalf("first bucket mismatch: got %v, want %v", hist[0]["timestamp"], t1.UTC().Truncate(5*time.Minute).Unix())
	}
	if hist[1]["timestamp"].(int64) != t2.UTC().Truncate(5*time.Minute).Unix() {
		t.Fatalf("second bucket mismatch: got %v, want %v", hist[1]["timestamp"], t2.UTC().Truncate(5*time.Minute).Unix())
	}
}

func TestGetStatsTimeframeAndAnalyticsSummaryEntropy(t *testing.T) {
	srv, _ := setupResolverEnv(t, nil)

	now := time.Now()
	oldTs := now.Add(-48 * time.Hour).UnixMilli()
	sixHoursAgoTs := now.Add(-6 * time.Hour).UnixMilli()
	recentTs := now.Add(-30 * time.Minute).UnixMilli()

	// Insert an old 48h entry directly (since FlushLogs cleans >24h query_logs)
	if _, err := db.DB.Exec(`
		INSERT INTO query_logs (domain, type, action, speed, rule, list_id, time, timestamp_ms, rcode, latency_ms, cached, answer_count)
		VALUES (?, 'TXT', 'ALLOWED', '2ms', '', 0, datetime('now', '-48 hours'), ?, 'NOERROR', 2.0, 0, 1)
	`, db.EncryptDomainRandom("old.example.com"), oldTs); err != nil {
		t.Fatal(err)
	}

	srv.EnqueueLog(LogEntry{
		Domain:      "sixhours.example.net",
		Type:        "A",
		Action:      "BLOCKED",
		Speed:       "1ms",
		TimestampMs: sixHoursAgoTs,
		Rcode:       "NOERROR",
		LatencyMs:   1.5,
		AnswerCount: 1,
	})

	srv.EnqueueLog(LogEntry{
		Domain:      "a8f9k2m7x4q1p9z3b5.c2.example.com",
		Type:        "A",
		Action:      "ALLOWED",
		Speed:       "4ms",
		TimestampMs: recentTs,
		Rcode:       "NXDOMAIN",
		LatencyMs:   4.0,
		AnswerCount: 0,
	})
	srv.EnqueueLog(LogEntry{
		Domain:      "ads.doubleclick.net",
		Type:        "A",
		Action:      "BLOCKED",
		Speed:       "1ms",
		TimestampMs: recentTs,
		Rcode:       "NOERROR",
		LatencyMs:   1.0,
		AnswerCount: 1,
	})
	srv.EnqueueLog(LogEntry{
		Domain:      "www.google.com",
		Type:        "AAAA",
		Action:      "ALLOWED",
		Speed:       "3ms",
		TimestampMs: recentTs,
		Rcode:       "NOERROR",
		LatencyMs:   3.0,
		AnswerCount: 1,
	})
	srv.FlushLogs()

	// GetStats(1) must only include the 30-minute window (excluding 6h and 48h queries)
	stats1 := srv.GetStats(1)
	if stats1["total_queries"].(int) != 3 || stats1["blocked"].(int) != 1 {
		t.Fatalf("expected 1h stats total=3 blocked=1, got total=%v blocked=%v", stats1["total_queries"], stats1["blocked"])
	}

	// GetStats(24) must exclude the 48h-old TXT query and include the 6h query
	stats24 := srv.GetStats(24)
	if stats24["total_queries"].(int) != 4 || stats24["blocked"].(int) != 2 {
		t.Fatalf("expected 24h stats total=4 blocked=2, got total=%v blocked=%v", stats24["total_queries"], stats24["blocked"])
	}
	typeStats24 := stats24["query_type_stats"].([]map[string]interface{})
	for _, ts := range typeStats24 {
		if ts["type"] == "TXT" {
			t.Fatalf("24h query_type_stats should not include 48h-old TXT entry")
		}
	}
	if stats24["nxdomain_count"].(int) != 1 {
		t.Fatalf("expected nxdomain_count=1 in 24h window, got %v", stats24["nxdomain_count"])
	}
	if stats24["avg_latency_ms"].(float64) <= 0 {
		t.Fatalf("expected positive avg_latency_ms, got %v", stats24["avg_latency_ms"])
	}

	// Analytics summary: entropy alert + NXDOMAIN rate + category breakdown
	summary := srv.GetAnalyticsSummary(24)
	if summary["total_queries"].(int) != 4 || summary["nxdomain_count"].(int) != 1 {
		t.Fatalf("unexpected summary counts: %+v", summary)
	}
	alerts := summary["high_entropy_alerts"].([]HighEntropyAlert)
	if len(alerts) != 1 || alerts[0].Domain != "a8f9k2m7x4q1p9z3b5.c2.example.com" || alerts[0].Entropy < 3.6 {
		t.Fatalf("expected single high-entropy alert >= 3.6 bits, got %+v", alerts)
	}
	if SubdomainEntropy("www.google.com") >= 3.6 {
		t.Fatalf("expected low entropy for www.google.com, got %f", SubdomainEntropy("www.google.com"))
	}
	cats := summary["category_breakdown"].([]CategoryStat)
	if len(cats) == 0 {
		t.Fatalf("expected non-empty category_breakdown")
	}
}
