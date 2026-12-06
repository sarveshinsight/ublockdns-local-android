package resolver

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/miekg/dns"
	"github.com/ugzv/ublockdnsclient/internal/config"
	"github.com/ugzv/ublockdnsclient/internal/db"
	"github.com/ugzv/ublockdnsclient/internal/filtering"
)

const highEntropyThreshold = 3.6

type Server struct {
	addr      string
	upstream  string
	engine    *filtering.Engine
	udpClient *dns.Client
	tlsClient *dns.Client
	mu        sync.RWMutex
	reloadMu  sync.Mutex
	logQueue  chan LogEntry
	flushCh   chan chan struct{}
	stopCh    chan struct{}
	closeOnce sync.Once
	wg        sync.WaitGroup
}

type LogEntry struct {
	Domain      string  `json:"domain"`
	Type        string  `json:"type"`
	Action      string  `json:"action"`
	Speed       string  `json:"speed"`
	Seen        string  `json:"seen"`
	Rule        string  `json:"rule,omitempty"`
	ListID      int     `json:"list_id,omitempty"`
	TimestampMs int64   `json:"timestamp_ms,omitempty"`
	Rcode       string  `json:"rcode,omitempty"`
	LatencyMs   float64 `json:"latency_ms,omitempty"`
	Cached      bool    `json:"cached,omitempty"`
	AnswerCount int     `json:"answer_count,omitempty"`
}

type DomainCount struct {
	Domain string `json:"domain"`
	Count  int    `json:"count"`
}

type HighEntropyAlert struct {
	Domain  string  `json:"domain"`
	Entropy float64 `json:"entropy"`
	Count   int     `json:"count"`
	Action  string  `json:"action"`
	Rcode   string  `json:"rcode"`
}

type CategoryStat struct {
	Category string `json:"category"`
	Count    int    `json:"count"`
	Blocked  int    `json:"blocked"`
}

func NewServer(addr string, upstream string, engine *filtering.Engine) *Server {
	s := &Server{
		addr:     addr,
		upstream: upstream,
		engine:   engine,
		logQueue: make(chan LogEntry, 10000),
		flushCh:  make(chan chan struct{}, 4),
		stopCh:   make(chan struct{}),
		udpClient: &dns.Client{
			Net:     "udp",
			Timeout: 5 * time.Second,
		},
		tlsClient: &dns.Client{
			Net:     "tcp-tls",
			Timeout: 5 * time.Second,
		},
	}
	s.wg.Add(1)
	go s.startLogFlusher()
	return s
}

func (s *Server) ListenAndServe() error {
	mux := dns.NewServeMux()
	mux.HandleFunc(".", s.handleRequest)

	server := &dns.Server{
		Addr:    s.addr,
		Net:     "udp4",
		Handler: mux,
	}
	log.Printf("Starting DNS server on %s, forwarding to %s", s.addr, s.upstream)
	return server.ListenAndServe()
}

func (s *Server) ReloadConfig(cfg *config.Config, dataDir string) error {
	if cfg == nil {
		return fmt.Errorf("config is nil")
	}
	s.reloadMu.Lock()
	defer s.reloadMu.Unlock()

	blocklists := cfg.GetBlocklists()
	customRules := cfg.GetCustomRules()
	upstream := cfg.GetUpstreamDNS()

	log.Printf("ReloadConfig starting with %d blocklists and %d custom rules", len(blocklists), len(customRules))
	var allURLs []string
	for _, l := range config.Catalog {
		allURLs = append(allURLs, l.URL)
	}

	paths, err := filtering.RouteActiveLists(dataDir, blocklists, allURLs)
	if err != nil {
		log.Printf("ReloadConfig RouteActiveLists error: %v", err)
		return err
	}

	newEngine, err := filtering.NewEngine(paths, customRules, dataDir)
	if err != nil {
		log.Printf("ReloadConfig NewEngine error: %v", err)
		return err
	}

	s.mu.Lock()
	s.upstream = upstream
	s.engine = newEngine
	s.mu.Unlock()

	log.Printf("ReloadConfig SUCCESS")
	return nil
}

func (s *Server) SetUpstream(up string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.upstream = up
}

// FlushLogs drains pending queued log entries and commits them to SQLite.
func (s *Server) FlushLogs() {
	done := make(chan struct{})
	select {
	case <-s.stopCh:
		return
	case s.flushCh <- done:
	}
	select {
	case <-done:
	case <-s.stopCh:
	}
}

// Close flushes remaining logs and stops the background log flusher.
func (s *Server) Close() {
	s.closeOnce.Do(func() {
		close(s.stopCh)
		s.wg.Wait()
	})
}

func (s *Server) Save() {
	s.FlushLogs()
}

func (s *Server) GetRecentQueries(limit int) []LogEntry {
	return s.GetFilteredQueries(limit, "", "", "")
}

// GetFilteredQueries returns recent query logs filtered by action, rcode, and/or
// a case-insensitive substring search against decrypted domain names or rules.
func (s *Server) GetFilteredQueries(limit int, action, rcode, search string) []LogEntry {
	logs := []LogEntry{}
	conn := db.GetDB()
	if conn == nil {
		return logs
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}

	actionNorm := strings.ToUpper(strings.TrimSpace(action))
	if actionNorm == "ALL" {
		actionNorm = ""
	}
	rcodeNorm := strings.ToUpper(strings.TrimSpace(rcode))
	if rcodeNorm == "ALL" {
		rcodeNorm = ""
	}
	searchNorm := strings.ToLower(strings.TrimSpace(search))

	var whereParts []string
	var args []interface{}
	if actionNorm != "" {
		whereParts = append(whereParts, "UPPER(action) = ?")
		args = append(args, actionNorm)
	}
	if rcodeNorm != "" {
		whereParts = append(whereParts, "UPPER(rcode) = ?")
		args = append(args, rcodeNorm)
	}

	fetchLimit := limit
	if searchNorm != "" {
		fetchLimit = limit * 20
		if fetchLimit < 1000 {
			fetchLimit = 1000
		}
		if fetchLimit > 5000 {
			fetchLimit = 5000
		}
	}

	query := "SELECT domain, type, action, speed, time, rule, list_id, timestamp_ms, rcode, latency_ms, cached, answer_count FROM query_logs"
	if len(whereParts) > 0 {
		query += " WHERE " + strings.Join(whereParts, " AND ")
	}
	query += " ORDER BY id DESC LIMIT ?"
	args = append(args, fetchLimit)

	rows, err := conn.Query(query, args...)
	if err != nil {
		return logs
	}
	defer rows.Close()

	for rows.Next() {
		var l LogEntry
		var t string
		var rule, rc sql.NullString
		var listID, tsMs, cachedInt, ansCnt sql.NullInt64
		var latMs sql.NullFloat64
		if err := rows.Scan(&l.Domain, &l.Type, &l.Action, &l.Speed, &t, &rule, &listID, &tsMs, &rc, &latMs, &cachedInt, &ansCnt); err != nil {
			log.Printf("scan error: %v", err)
			continue
		}
		l.Seen = t
		if rule.Valid {
			l.Rule = rule.String
		}
		if listID.Valid {
			l.ListID = int(listID.Int64)
		}
		if tsMs.Valid {
			l.TimestampMs = tsMs.Int64
		}
		if rc.Valid {
			l.Rcode = rc.String
		}
		if latMs.Valid {
			l.LatencyMs = math.Round(latMs.Float64*100) / 100
		}
		if cachedInt.Valid {
			l.Cached = cachedInt.Int64 != 0
		}
		if ansCnt.Valid {
			l.AnswerCount = int(ansCnt.Int64)
		}
		l.Domain = db.DecryptDomain(l.Domain)

		if searchNorm != "" {
			if !strings.Contains(strings.ToLower(l.Domain), searchNorm) &&
				!strings.Contains(strings.ToLower(l.Rule), searchNorm) {
				continue
			}
		}

		logs = append(logs, l)
		if len(logs) >= limit {
			break
		}
	}
	return logs
}

func buildTimeframeClause(hours int) (string, []interface{}) {
	if hours <= 0 {
		return "", nil
	}
	minMs := time.Now().Add(time.Duration(-hours) * time.Hour).UnixMilli()
	mod := fmt.Sprintf("-%d hours", hours)
	return " WHERE ((timestamp_ms > 0 AND timestamp_ms >= ?) OR (timestamp_ms = 0 AND time >= datetime('now', ?)))", []interface{}{minMs, mod}
}

func (s *Server) GetStats(hours int) map[string]interface{} {
	topQ := []DomainCount{}
	topB := []DomainCount{}
	histArr := []map[string]interface{}{}
	typeStats := []map[string]interface{}{}
	rcodeStats := []map[string]interface{}{}

	conn := db.GetDB()
	if conn == nil {
		return map[string]interface{}{
			"total_queries":    0,
			"blocked":          0,
			"block_rate":       0.0,
			"top_queried":      topQ,
			"top_blocked":      topB,
			"history":          histArr,
			"query_type_stats": typeStats,
			"rcode_stats":      rcodeStats,
			"nxdomain_count":   0,
			"avg_latency_ms":   0.0,
		}
	}

	whereClause, whereArgs := buildTimeframeClause(hours)
	minBucket := int64(0)
	if hours > 0 {
		minBucket = time.Now().Add(time.Duration(-hours) * time.Hour).Unix()
	}

	var totalQ, totalB int
	if hours <= 0 {
		if err := conn.QueryRow("SELECT COALESCE(SUM(count), 0), COALESCE(SUM(blocked_count), 0) FROM domain_history").Scan(&totalQ, &totalB); err != nil {
			log.Printf("scan error: %v", err)
		}
		rowsQ, _ := conn.Query("SELECT domain_enc, count FROM domain_history ORDER BY count DESC LIMIT 10")
		if rowsQ != nil {
			defer rowsQ.Close()
			for rowsQ.Next() {
				var dc DomainCount
				if err := rowsQ.Scan(&dc.Domain, &dc.Count); err != nil {
					log.Printf("scan error: %v", err)
					continue
				}
				dc.Domain = db.DecryptDomain(dc.Domain)
				topQ = append(topQ, dc)
			}
		}
		rowsB, _ := conn.Query("SELECT domain_enc, blocked_count FROM domain_history WHERE blocked_count > 0 ORDER BY blocked_count DESC LIMIT 10")
		if rowsB != nil {
			defer rowsB.Close()
			for rowsB.Next() {
				var dc DomainCount
				if err := rowsB.Scan(&dc.Domain, &dc.Count); err != nil {
					log.Printf("scan error: %v", err)
					continue
				}
				dc.Domain = db.DecryptDomain(dc.Domain)
				topB = append(topB, dc)
			}
		}
	} else if hours <= 24 {
		qCounts := make(map[string]int)
		bCounts := make(map[string]int)
		rowsD, err := conn.Query("SELECT COALESCE(domain, ''), COALESCE(action, '') FROM query_logs"+whereClause, whereArgs...)
		if err == nil && rowsD != nil {
			defer rowsD.Close()
			for rowsD.Next() {
				var encDom, act string
				if err := rowsD.Scan(&encDom, &act); err != nil {
					continue
				}
				totalQ++
				if act == "BLOCKED" {
					totalB++
				}
				plain := db.DecryptDomain(encDom)
				if plain == "" {
					continue
				}
				qCounts[plain]++
				if act == "BLOCKED" {
					bCounts[plain]++
				}
			}
		} else if err != nil {
			log.Printf("scan error: %v", err)
		}
		topQ = topDomainCounts(qCounts, 10)
		topB = topDomainCounts(bCounts, 10)
	} else {
		if err := conn.QueryRow("SELECT COALESCE(SUM(queries), 0), COALESCE(SUM(blocked), 0) FROM time_history WHERE bucket >= ?", minBucket).Scan(&totalQ, &totalB); err != nil {
			log.Printf("scan error: %v", err)
		}
		qCounts := make(map[string]int)
		bCounts := make(map[string]int)
		rowsDTH, err := conn.Query("SELECT MAX(domain_enc), COALESCE(SUM(queries), 0), COALESCE(SUM(blocked), 0) FROM domain_time_history WHERE bucket >= ? GROUP BY domain_hash", minBucket)
		if err == nil && rowsDTH != nil {
			defer rowsDTH.Close()
			for rowsDTH.Next() {
				var encDom string
				var qc, bc int
				if err := rowsDTH.Scan(&encDom, &qc, &bc); err != nil {
					continue
				}
				plain := db.DecryptDomain(encDom)
				if plain == "" {
					continue
				}
				qCounts[plain] += qc
				if bc > 0 {
					bCounts[plain] += bc
				}
			}
		} else if err != nil {
			log.Printf("scan error: %v", err)
		}
		topQ = topDomainCounts(qCounts, 10)
		topB = topDomainCounts(bCounts, 10)
	}

	blockRate := 0.0
	if totalQ > 0 {
		blockRate = float64(totalB) / float64(totalQ) * 100
	}

	rowsH, _ := conn.Query("SELECT bucket, queries, blocked FROM time_history WHERE bucket >= ? ORDER BY bucket ASC", minBucket)
	if rowsH != nil {
		defer rowsH.Close()
		for rowsH.Next() {
			var bucket int64
			var q, b int
			if err := rowsH.Scan(&bucket, &q, &b); err != nil {
				log.Printf("scan error: %v", err)
				continue
			}
			histArr = append(histArr, map[string]interface{}{
				"timestamp": bucket,
				"queries":   q,
				"blocked":   b,
			})
		}
	}

	rowsT, _ := conn.Query("SELECT type, COUNT(*) as cnt FROM query_logs"+whereClause+" GROUP BY type ORDER BY cnt DESC LIMIT 10", whereArgs...)
	if rowsT != nil {
		defer rowsT.Close()
		for rowsT.Next() {
			var qtype string
			var cnt int
			if err := rowsT.Scan(&qtype, &cnt); err != nil {
				continue
			}
			typeStats = append(typeStats, map[string]interface{}{
				"type":  qtype,
				"count": cnt,
			})
		}
	}

	nxdomainCount := 0
	rowsR, _ := conn.Query("SELECT COALESCE(NULLIF(rcode, ''), 'UNKNOWN') as rc, COUNT(*) as cnt FROM query_logs"+whereClause+" GROUP BY rc ORDER BY cnt DESC LIMIT 10", whereArgs...)
	if rowsR != nil {
		defer rowsR.Close()
		for rowsR.Next() {
			var rc string
			var cnt int
			if err := rowsR.Scan(&rc, &cnt); err != nil {
				continue
			}
			if rc == "NXDOMAIN" {
				nxdomainCount = cnt
			}
			rcodeStats = append(rcodeStats, map[string]interface{}{
				"rcode": rc,
				"count": cnt,
			})
		}
	}

	var avgLatency float64
	_ = conn.QueryRow("SELECT COALESCE(AVG(latency_ms), 0) FROM query_logs"+whereClause, whereArgs...).Scan(&avgLatency)
	avgLatency = math.Round(avgLatency*100) / 100

	return map[string]interface{}{
		"total_queries":    totalQ,
		"blocked":          totalB,
		"block_rate":       blockRate,
		"top_queried":      topQ,
		"top_blocked":      topB,
		"history":          histArr,
		"query_type_stats": typeStats,
		"rcode_stats":      rcodeStats,
		"nxdomain_count":   nxdomainCount,
		"avg_latency_ms":   avgLatency,
	}
}

func (s *Server) GetDomainStats(domain string) map[string]interface{} {
	normDomain := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(domain), "."))
	domainHash := db.HashDomain(normDomain)
	legacyEncRaw := db.EncryptDomain(domain)
	legacyEncNorm := db.EncryptDomain(normDomain)

	var totalQ, totalB int
	histArr := []map[string]interface{}{}

	if conn := db.GetDB(); conn != nil {
		err := conn.QueryRow("SELECT count, blocked_count FROM domain_history WHERE domain_hash = ?", domainHash).Scan(&totalQ, &totalB)
		if err == sql.ErrNoRows && legacyEncRaw != "" {
			err = conn.QueryRow("SELECT count, blocked_count FROM domain_history WHERE domain_hash = ? OR domain_hash = ?", legacyEncRaw, legacyEncNorm).Scan(&totalQ, &totalB)
		}
		if err != nil && err != sql.ErrNoRows {
			log.Printf("scan error: %v", err)
		}

		rowsH, _ := conn.Query("SELECT bucket, queries, blocked FROM domain_time_history WHERE domain_hash = ? ORDER BY bucket ASC", domainHash)
		if rowsH != nil {
			for rowsH.Next() {
				var bucket int64
				var q, b int
				if err := rowsH.Scan(&bucket, &q, &b); err == nil {
					histArr = append(histArr, map[string]interface{}{
						"timestamp": bucket,
						"queries":   q,
						"blocked":   b,
					})
				}
			}
			_ = rowsH.Close()
		}

		if len(histArr) == 0 && legacyEncRaw != "" {
			rowsLegacy, _ := conn.Query("SELECT bucket, queries, blocked FROM domain_time_history WHERE domain_hash = ? OR domain_hash = ? ORDER BY bucket ASC", legacyEncRaw, legacyEncNorm)
			if rowsLegacy != nil {
				for rowsLegacy.Next() {
					var bucket int64
					var q, b int
					if err := rowsLegacy.Scan(&bucket, &q, &b); err == nil {
						histArr = append(histArr, map[string]interface{}{
							"timestamp": bucket,
							"queries":   q,
							"blocked":   b,
						})
					}
				}
				_ = rowsLegacy.Close()
			}
		}
	}

	s.mu.RLock()
	eng := s.engine
	s.mu.RUnlock()

	isBlocked := false
	ruleTxt := ""
	listID := 0
	if eng != nil && normDomain != "" {
		isBlocked, ruleTxt, listID = eng.Check(normDomain, dns.TypeA)
	}

	blockRate := 0.0
	if totalQ > 0 {
		blockRate = float64(totalB) / float64(totalQ) * 100
	}

	return map[string]interface{}{
		"domain":     normDomain,
		"queries":    totalQ,
		"blocked":    totalB,
		"block_rate": blockRate,
		"history":    histArr,
		"is_blocked": isBlocked,
		"rule":       ruleTxt,
		"list_id":    listID,
	}
}

// SubdomainEntropy computes Shannon entropy (in bits/char) over the subdomain
// labels of a domain name. Apex/two-label domains return 0.
func SubdomainEntropy(domain string) float64 {
	norm := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(domain), "."))
	if norm == "" {
		return 0
	}
	labels := strings.Split(norm, ".")
	if len(labels) <= 2 {
		return 0
	}
	sub := strings.Join(labels[:len(labels)-2], "")
	return shannonEntropy(sub)
}

func shannonEntropy(s string) float64 {
	if len(s) == 0 {
		return 0
	}
	freq := make(map[rune]int)
	total := 0
	for _, r := range s {
		freq[r]++
		total++
	}
	var entropy float64
	for _, count := range freq {
		p := float64(count) / float64(total)
		entropy -= p * math.Log2(p)
	}
	return entropy
}

func classifyDomainCategory(domain string, listID int) string {
	d := strings.ToLower(domain)
	if listID > 0 && listID <= len(config.Catalog) {
		name := strings.ToLower(config.Catalog[listID-1].Name)
		if strings.Contains(name, "threat") || strings.Contains(name, "fake") {
			return "Malware & Threats"
		}
		if strings.Contains(name, "nsfw") {
			return "Adult Content"
		}
	}
	switch {
	case strings.Contains(d, "doubleclick") || strings.Contains(d, "googlesyndication") || strings.Contains(d, "adservice") || strings.Contains(d, "adnxs") || strings.Contains(d, "ads"):
		return "Ad Networks"
	case strings.Contains(d, "telemetry") || strings.Contains(d, "metric") || strings.Contains(d, "analytic") || strings.Contains(d, "crashlytics") || strings.Contains(d, "sentry") || strings.Contains(d, "app-measurement"):
		return "Telemetry"
	case strings.Contains(d, "facebook") || strings.Contains(d, "fbcdn") || strings.Contains(d, "meta") || strings.Contains(d, "tiktok") || strings.Contains(d, "snapchat") || strings.Contains(d, "instagram"):
		return "Social Trackers"
	case strings.Contains(d, "malware") || strings.Contains(d, "phish") || strings.Contains(d, "scam"):
		return "Malware & Threats"
	default:
		return "Other"
	}
}

// GetAnalyticsSummary computes lightweight on-device analytics over recent queries
// decrypted in Go, including subdomain Shannon entropy alerts and NXDOMAIN metrics.
func (s *Server) GetAnalyticsSummary(hours int) map[string]interface{} {
	alerts := []HighEntropyAlert{}
	categories := []CategoryStat{}
	rcodeStats := []map[string]interface{}{}

	conn := db.GetDB()
	if conn == nil {
		return map[string]interface{}{
			"hours":               hours,
			"total_queries":       0,
			"blocked_queries":     0,
			"nxdomain_count":      0,
			"nxdomain_rate":       0.0,
			"avg_latency_ms":      0.0,
			"avg_entropy":         0.0,
			"high_entropy_count":  0,
			"high_entropy_alerts": alerts,
			"category_breakdown":  categories,
			"rcode_stats":         rcodeStats,
		}
	}

	whereClause, whereArgs := buildTimeframeClause(hours)
	args := append(append([]interface{}{}, whereArgs...), 5000)

	rows, err := conn.Query(
		"SELECT domain, action, COALESCE(rcode, ''), COALESCE(latency_ms, 0), COALESCE(list_id, 0) FROM query_logs"+whereClause+" ORDER BY id DESC LIMIT ?",
		args...,
	)
	if err != nil {
		log.Printf("GetAnalyticsSummary query error: %v", err)
		return map[string]interface{}{
			"hours":               hours,
			"total_queries":       0,
			"blocked_queries":     0,
			"nxdomain_count":      0,
			"nxdomain_rate":       0.0,
			"avg_latency_ms":      0.0,
			"avg_entropy":         0.0,
			"high_entropy_count":  0,
			"high_entropy_alerts": alerts,
			"category_breakdown":  categories,
			"rcode_stats":         rcodeStats,
		}
	}
	defer rows.Close()

	var totalQueries, blockedQueries, nxdomainCount, entropySamples int
	var sumLatency, sumEntropy float64

	alertMap := make(map[string]*HighEntropyAlert)
	catMap := make(map[string]*CategoryStat)
	rcodeMap := make(map[string]int)

	for rows.Next() {
		var encDomain, action, rcode string
		var latencyMs float64
		var listID int
		if err := rows.Scan(&encDomain, &action, &rcode, &latencyMs, &listID); err != nil {
			continue
		}
		plain := db.DecryptDomain(encDomain)
		totalQueries++
		sumLatency += latencyMs

		isBlocked := strings.EqualFold(action, "BLOCKED")
		if isBlocked {
			blockedQueries++
		}

		rc := strings.ToUpper(strings.TrimSpace(rcode))
		if rc == "" {
			rc = "UNKNOWN"
		}
		rcodeMap[rc]++
		if rc == "NXDOMAIN" {
			nxdomainCount++
		}

		ent := SubdomainEntropy(plain)
		if ent > 0 {
			sumEntropy += ent
			entropySamples++
		}
		if ent >= highEntropyThreshold {
			key := strings.ToLower(plain)
			if existing, ok := alertMap[key]; ok {
				existing.Count++
			} else {
				alertMap[key] = &HighEntropyAlert{
					Domain:  plain,
					Entropy: math.Round(ent*100) / 100,
					Count:   1,
					Action:  action,
					Rcode:   rc,
				}
			}
		}

		catName := classifyDomainCategory(plain, listID)
		cs, ok := catMap[catName]
		if !ok {
			cs = &CategoryStat{Category: catName}
			catMap[catName] = cs
		}
		cs.Count++
		if isBlocked {
			cs.Blocked++
		}
	}

	for _, a := range alertMap {
		alerts = append(alerts, *a)
	}
	sort.Slice(alerts, func(i, j int) bool {
		if alerts[i].Entropy != alerts[j].Entropy {
			return alerts[i].Entropy > alerts[j].Entropy
		}
		return alerts[i].Count > alerts[j].Count
	})
	highEntropyCount := len(alerts)
	if len(alerts) > 25 {
		alerts = alerts[:25]
	}

	for _, cs := range catMap {
		categories = append(categories, *cs)
	}
	sort.Slice(categories, func(i, j int) bool {
		return categories[i].Count > categories[j].Count
	})

	for rc, cnt := range rcodeMap {
		rcodeStats = append(rcodeStats, map[string]interface{}{
			"rcode": rc,
			"count": cnt,
		})
	}
	sort.Slice(rcodeStats, func(i, j int) bool {
		return rcodeStats[i]["count"].(int) > rcodeStats[j]["count"].(int)
	})

	nxRate := 0.0
	avgLat := 0.0
	if totalQueries > 0 {
		nxRate = math.Round((float64(nxdomainCount)/float64(totalQueries)*100)*100) / 100
		avgLat = math.Round((sumLatency/float64(totalQueries))*100) / 100
	}
	avgEnt := 0.0
	if entropySamples > 0 {
		avgEnt = math.Round((sumEntropy/float64(entropySamples))*100) / 100
	}

	return map[string]interface{}{
		"hours":               hours,
		"total_queries":       totalQueries,
		"blocked_queries":     blockedQueries,
		"nxdomain_count":      nxdomainCount,
		"nxdomain_rate":       nxRate,
		"avg_latency_ms":      avgLat,
		"avg_entropy":         avgEnt,
		"high_entropy_count":  highEntropyCount,
		"high_entropy_alerts": alerts,
		"category_breakdown":  categories,
		"rcode_stats":         rcodeStats,
	}
}

func rcodeToString(rcode int) string {
	if s, ok := dns.RcodeToString[rcode]; ok && s != "" {
		return s
	}
	return fmt.Sprintf("RCODE%d", rcode)
}

func (s *Server) ProcessDNSMsg(r *dns.Msg) *dns.Msg {
	start := time.Now()

	m := new(dns.Msg)
	if r == nil || len(r.Question) == 0 {
		if r != nil {
			m.SetReply(r)
		}
		m.Rcode = dns.RcodeFormatError
		return m
	}

	m.SetReply(r)
	m.Compress = false

	q := r.Question[0]
	qtypeStr := dns.TypeToString[q.Qtype]
	if qtypeStr == "" {
		qtypeStr = fmt.Sprintf("TYPE%d", q.Qtype)
	}

	s.mu.RLock()
	eng := s.engine
	up := s.upstream
	s.mu.RUnlock()

	isBlocked := false
	ruleTxt := ""
	listID := 0
	if eng != nil {
		isBlocked, ruleTxt, listID = eng.Check(q.Name, q.Qtype)
	}

	if isBlocked {
		switch q.Qtype {
		case dns.TypeA:
			rr, _ := dns.NewRR(q.Name + " 10 IN A 0.0.0.0")
			if rr != nil {
				m.Answer = append(m.Answer, rr)
			}
		case dns.TypeAAAA:
			rr, _ := dns.NewRR(q.Name + " 10 IN AAAA ::")
			if rr != nil {
				m.Answer = append(m.Answer, rr)
			}
		default:
			m.Rcode = dns.RcodeNameError
		}

		elapsed := time.Since(start)
		latencyMs := float64(elapsed.Nanoseconds()) / 1e6
		s.logQueryAsync(q.Name, qtypeStr, "BLOCKED", elapsed.String(), ruleTxt, listID, rcodeToString(m.Rcode), latencyMs, false, len(m.Answer))
		return m
	}

	// Route to upstream
	upstreams := strings.Split(up, ",")
	var validUpstreams []string
	for _, u := range upstreams {
		u = strings.TrimSpace(u)
		if u != "" {
			validUpstreams = append(validUpstreams, u)
		}
	}
	if len(validUpstreams) == 0 {
		log.Printf("WARNING: all configured upstreams failed or empty, using TLS fallback")
		validUpstreams = []string{"1.1.1.1:853"}
	}

	type result struct {
		resp *dns.Msg
		err  error
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	resc := make(chan result, len(validUpstreams))
	for _, u := range validUpstreams {
		go func(addr string) {
			var res *dns.Msg
			var err error
			if strings.HasSuffix(addr, ":853") {
				res, _, err = s.tlsClient.ExchangeContext(ctx, r.Copy(), addr)
			} else {
				res, _, err = s.udpClient.ExchangeContext(ctx, r.Copy(), addr)
			}
			resc <- result{res, err}
		}(u)
	}

	var resp *dns.Msg
	var err error
	for i := 0; i < len(validUpstreams); i++ {
		res := <-resc
		if res.err == nil && res.resp != nil {
			resp = res.resp
			err = nil
			cancel()
			break
		}
		err = res.err
	}

	elapsed := time.Since(start)
	latencyMs := float64(elapsed.Nanoseconds()) / 1e6

	if err != nil || resp == nil {
		m.Rcode = dns.RcodeServerFailure
		s.logQueryAsync(q.Name, qtypeStr, "ERROR", elapsed.String(), "", 0, "SERVFAIL", latencyMs, false, 0)
		return m
	}

	s.logQueryAsync(q.Name, qtypeStr, "ALLOWED", elapsed.String(), "", 0, rcodeToString(resp.Rcode), latencyMs, false, len(resp.Answer))
	return resp
}

func (s *Server) handleRequest(w dns.ResponseWriter, r *dns.Msg) {
	resp := s.ProcessDNSMsg(r)
	if resp != nil {
		_ = w.WriteMsg(resp)
	}
}

func (s *Server) startLogFlusher() {
	defer s.wg.Done()
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()

	var batch []LogEntry

	drainQueue := func(maxDrain int) {
		for i := 0; i < maxDrain; i++ {
			select {
			case l := <-s.logQueue:
				batch = append(batch, l)
			default:
				return
			}
		}
	}

	flush := func() {
		drainQueue(2000)
		conn := db.GetDB()
		if len(batch) == 0 || conn == nil {
			batch = nil
			return
		}

		currentBatch := batch
		batch = nil
		if err := flushLogBatch(conn, currentBatch); err != nil {
			log.Printf("log flusher error: %v", err)
		}
	}

	for {
		select {
		case l := <-s.logQueue:
			batch = append(batch, l)
			if len(batch) >= 50 {
				flush()
			}
		case <-ticker.C:
			flush()
		case done := <-s.flushCh:
			flush()
			close(done)
		case <-s.stopCh:
			flush()
			return
		}
	}
}

func (s *Server) logQueryAsync(domain, qtype, action, speed, rule string, listID int, rcode string, latencyMs float64, cached bool, answerCount int) {
	s.EnqueueLog(LogEntry{
		Domain:      strings.ToLower(strings.TrimSuffix(strings.TrimSpace(domain), ".")),
		Type:        qtype,
		Action:      action,
		Speed:       speed,
		Rule:        rule,
		ListID:      listID,
		TimestampMs: time.Now().UnixMilli(),
		Rcode:       rcode,
		LatencyMs:   latencyMs,
		Cached:      cached,
		AnswerCount: answerCount,
	})
}

// EnqueueLog adds a log entry asynchronously without blocking DNS resolution.
func (s *Server) EnqueueLog(entry LogEntry) {
	entry.Domain = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(entry.Domain), "."))
	if entry.TimestampMs <= 0 {
		entry.TimestampMs = time.Now().UnixMilli()
	}

	select {
	case <-s.stopCh:
		return
	case s.logQueue <- entry:
	default:
		// Queue full, drop log to avoid blocking DNS resolution
	}
}

func topDomainCounts(counts map[string]int, limit int) []DomainCount {
	if len(counts) == 0 || limit <= 0 {
		return []DomainCount{}
	}
	out := make([]DomainCount, 0, len(counts))
	for dom, cnt := range counts {
		out = append(out, DomainCount{Domain: dom, Count: cnt})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count == out[j].Count {
			return out[i].Domain < out[j].Domain
		}
		return out[i].Count > out[j].Count
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

func flushLogBatch(conn *sql.DB, currentBatch []LogEntry) error {
	db.WriteMu.Lock()
	defer db.WriteMu.Unlock()

	tx, err := conn.Begin()
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	qStmt, err := tx.Prepare(`
		INSERT INTO query_logs (domain, type, action, speed, rule, list_id, time, timestamp_ms, rcode, latency_ms, cached, answer_count)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`)
	if err != nil {
		return fmt.Errorf("prepare query_logs: %w", err)
	}
	defer func() { _ = qStmt.Close() }()

	dStmt, err := tx.Prepare(`
		INSERT INTO domain_history (domain_hash, domain_enc, count, blocked_count)
		VALUES (?, ?, 1, ?)
		ON CONFLICT(domain_hash) DO UPDATE SET
			count = domain_history.count + 1,
			blocked_count = domain_history.blocked_count + ?
	`)
	if err != nil {
		return fmt.Errorf("prepare domain_history: %w", err)
	}
	defer func() { _ = dStmt.Close() }()

	tStmt, err := tx.Prepare(`
		INSERT INTO time_history (bucket, queries, blocked)
		VALUES (?, 1, ?)
		ON CONFLICT(bucket) DO UPDATE SET
			queries = time_history.queries + 1,
			blocked = time_history.blocked + ?
	`)
	if err != nil {
		return fmt.Errorf("prepare time_history: %w", err)
	}
	defer func() { _ = tStmt.Close() }()

	dtStmt, err := tx.Prepare(`
		INSERT INTO domain_time_history (domain_hash, bucket, domain_enc, queries, blocked)
		VALUES (?, ?, ?, 1, ?)
		ON CONFLICT(domain_hash, bucket) DO UPDATE SET
			queries = domain_time_history.queries + 1,
			blocked = domain_time_history.blocked + ?
	`)
	if err != nil {
		return fmt.Errorf("prepare domain_time_history: %w", err)
	}
	defer func() { _ = dtStmt.Close() }()

	for _, l := range currentBatch {
		b := 0
		if l.Action == "BLOCKED" {
			b = 1
		}
		cachedInt := 0
		if l.Cached {
			cachedInt = 1
		}

		tsMs := l.TimestampMs
		if tsMs <= 0 {
			tsMs = time.Now().UnixMilli()
		}
		entryTime := time.UnixMilli(tsMs).UTC()
		bucket := entryTime.Truncate(5 * time.Minute).Unix()
		timeStr := entryTime.Format("2006-01-02 15:04:05")

		domainHash := db.HashDomain(l.Domain)
		domainEnc := db.EncryptDomainRandom(l.Domain)

		if _, err := qStmt.Exec(domainEnc, l.Type, l.Action, l.Speed, l.Rule, l.ListID, timeStr, tsMs, l.Rcode, l.LatencyMs, cachedInt, l.AnswerCount); err != nil {
			return fmt.Errorf("insert query_logs: %w", err)
		}
		if domainHash != "" {
			if _, err := dStmt.Exec(domainHash, domainEnc, b, b); err != nil {
				return fmt.Errorf("upsert domain_history: %w", err)
			}
			if _, err := dtStmt.Exec(domainHash, bucket, domainEnc, b, b); err != nil {
				return fmt.Errorf("upsert domain_time_history: %w", err)
			}
		}
		if _, err := tStmt.Exec(bucket, b, b); err != nil {
			return fmt.Errorf("upsert time_history: %w", err)
		}
	}

	cutoff24hMs := time.Now().Add(-24 * time.Hour).UnixMilli()
	if _, err := tx.Exec("DELETE FROM query_logs WHERE (timestamp_ms > 0 AND timestamp_ms < ?) OR (timestamp_ms = 0 AND time < datetime('now', '-24 hours'))", cutoff24hMs); err != nil {
		return fmt.Errorf("prune query_logs: %w", err)
	}
	thirtyDaysAgo := time.Now().Add(-30 * 24 * time.Hour).Unix()
	if _, err := tx.Exec("DELETE FROM time_history WHERE bucket < ?", thirtyDaysAgo); err != nil {
		return fmt.Errorf("prune time_history: %w", err)
	}
	if _, err := tx.Exec("DELETE FROM domain_time_history WHERE bucket < ?", thirtyDaysAgo); err != nil {
		return fmt.Errorf("prune domain_time_history: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit tx: %w", err)
	}
	return nil
}
