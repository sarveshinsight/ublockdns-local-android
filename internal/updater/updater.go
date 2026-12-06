package updater

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ugzv/ublockdnsclient/internal/config"
	"github.com/ugzv/ublockdnsclient/internal/db"
)

const (
	// MaxBlocklistBytes limits downloaded blocklists to 50 MiB to prevent DoS/OOM.
	MaxBlocklistBytes int64 = 50 * 1024 * 1024
	maxRedirects            = 5
)

var cgnatPrefix = netip.MustParsePrefix("100.64.0.0/10")
var thisNetPrefix = netip.MustParsePrefix("0.0.0.0/8")

type Updater struct {
	dataDir        string
	onSyncComplete func()
	ForceSync      chan bool
	syncMu         sync.Mutex
	urlMu          sync.RWMutex
	extraURLs      []string
}

func NewUpdater(dataDir string, onSyncComplete func()) *Updater {
	return &Updater{dataDir: dataDir, onSyncComplete: onSyncComplete, ForceSync: make(chan bool, 1)}
}

// SetCustomURLs registers additional blocklist URLs to sync alongside the catalog.
func (u *Updater) SetCustomURLs(urls []string) {
	u.urlMu.Lock()
	defer u.urlMu.Unlock()
	u.extraURLs = append([]string(nil), urls...)
}

func (u *Updater) Start(ctx context.Context) {
	conn := db.GetDB()
	if conn != nil {
		_, _ = conn.Exec("CREATE TABLE IF NOT EXISTS app_state (key TEXT PRIMARY KEY, value TEXT)")
	}

	var lastUpdateStr string
	var err error
	if conn != nil {
		err = conn.QueryRow("SELECT value FROM app_state WHERE key = 'last_update'").Scan(&lastUpdateStr)
	} else {
		err = errors.New("db not initialized")
	}
	var lastUpdate time.Time
	if err == nil {
		ts, _ := strconv.ParseInt(lastUpdateStr, 10, 64)
		lastUpdate = time.Unix(ts, 0)
	}

	now := time.Now()
	y, m, d := now.Date()
	todayMidnight := time.Date(y, m, d, 0, 0, 0, 0, now.Location())

	// Catch-up logic: If we never updated today (after 12:00 AM), do it now.
	if lastUpdate.Before(todayMidnight) {
		log.Println("Catch-up sync required. Starting SyncMaster...")
		go u.SyncMasterContext(ctx)
	}

	// Handle ForceSync channel to keep API compatibility without an infinite polling loop.
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-u.ForceSync:
				u.SyncMasterContext(ctx)
			}
		}
	}()
}

func (u *Updater) GetStatus() (lastUpdate int64, nextUpdate int64) {
	var lastUpdateStr string
	if conn := db.GetDB(); conn != nil {
		_ = conn.QueryRow("SELECT value FROM app_state WHERE key = 'last_update'").Scan(&lastUpdateStr)
	}
	ts, _ := strconv.ParseInt(lastUpdateStr, 10, 64)

	now := time.Now()
	nextMidnight := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, now.Location())
	return ts, nextMidnight.Unix()
}

// ValidateSafeURL verifies that rawURL uses HTTPS and does not target localhost,
// link-local, loopback, private, or non-public IP addresses.
func ValidateSafeURL(rawURL string) error {
	if strings.TrimSpace(rawURL) == "" {
		return fmt.Errorf("empty URL")
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("invalid URL: %w", err)
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return fmt.Errorf("only https URLs are allowed (got %q)", u.Scheme)
	}
	if u.User != nil {
		return fmt.Errorf("URL credentials are not allowed")
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" {
		return fmt.Errorf("URL host is required")
	}
	if isBlockedHostname(host) {
		return fmt.Errorf("host %q is not permitted", host)
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if !isPublicAddr(addr) {
			return fmt.Errorf("non-public IP %s is not permitted", addr)
		}
	}
	return nil
}

func isBlockedHostname(host string) bool {
	if host == "localhost" ||
		strings.HasSuffix(host, ".localhost") ||
		strings.HasSuffix(host, ".local") ||
		strings.HasSuffix(host, ".internal") ||
		strings.HasSuffix(host, ".arpa") {
		return true
	}
	return false
}

func isPublicAddr(addr netip.Addr) bool {
	addr = addr.Unmap()
	if !addr.IsValid() {
		return false
	}
	if addr.IsLoopback() ||
		addr.IsPrivate() ||
		addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() ||
		addr.IsMulticast() ||
		addr.IsUnspecified() ||
		!addr.IsGlobalUnicast() {
		return false
	}
	if cgnatPrefix.Contains(addr) || thisNetPrefix.Contains(addr) {
		return false
	}
	return true
}

// NewSafeHTTPClient builds an HTTP client that enforces HTTPS, blocks redirects
// to private/non-HTTPS endpoints, and validates resolved IPs at dial time to mitigate SSRF.
func NewSafeHTTPClient(timeout time.Duration) *http.Client {
	dialer := &net.Dialer{
		Timeout:   15 * time.Second,
		KeepAlive: 30 * time.Second,
	}

	transport := &http.Transport{
		Proxy:                 nil, // Avoid unintended proxy bypass of IP checks
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          10,
		IdleConnTimeout:       30 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, fmt.Errorf("invalid address %q: %w", addr, err)
			}
			hostLower := strings.ToLower(strings.TrimSpace(host))
			if isBlockedHostname(hostLower) {
				return nil, fmt.Errorf("SSRF blocked: forbidden host %q", host)
			}

			if ip, err := netip.ParseAddr(host); err == nil {
				if !isPublicAddr(ip) {
					return nil, fmt.Errorf("SSRF blocked: non-public IP %s", ip)
				}
				return dialer.DialContext(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
			}

			ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil || len(ips) == 0 {
				return nil, fmt.Errorf("DNS lookup failed for %q: %w", host, err)
			}

			var safeIPs []netip.Addr
			for _, ipAddr := range ips {
				parsed, ok := netip.AddrFromSlice(ipAddr.IP)
				if !ok || !isPublicAddr(parsed) {
					return nil, fmt.Errorf("SSRF blocked: %q resolved to non-public IP %v", host, ipAddr.IP)
				}
				safeIPs = append(safeIPs, parsed.Unmap())
			}

			var lastErr error
			for _, safeIP := range safeIPs {
				conn, dialErr := dialer.DialContext(ctx, network, net.JoinHostPort(safeIP.String(), port))
				if dialErr == nil {
					return conn, nil
				}
				lastErr = dialErr
			}
			return nil, lastErr
		},
	}

	return &http.Client{
		Timeout:   timeout,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return fmt.Errorf("stopped after %d redirects", maxRedirects)
			}
			if err := ValidateSafeURL(req.URL.String()); err != nil {
				return fmt.Errorf("redirect SSRF blocked: %w", err)
			}
			return nil
		},
	}
}

// DownloadBlocklist fetches rawURL using client and atomically writes up to maxBytes to destPath.
func DownloadBlocklist(ctx context.Context, client *http.Client, rawURL, destPath string, maxBytes int64) error {
	if err := ValidateSafeURL(rawURL); err != nil {
		return err
	}
	if maxBytes <= 0 {
		maxBytes = MaxBlocklistBytes
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("User-Agent", "UblockDNS-Updater/1.0")

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("unexpected HTTP status %d", resp.StatusCode)
	}
	if resp.ContentLength > maxBytes {
		return fmt.Errorf("content length %d exceeds limit %d bytes", resp.ContentLength, maxBytes)
	}

	tmpPath := destPath + ".tmp"
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("failed to create temp file: %w", err)
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	written, err := io.Copy(f, io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		_ = f.Close()
		return fmt.Errorf("download read failed: %w", err)
	}
	if written > maxBytes {
		_ = f.Close()
		return fmt.Errorf("download exceeded %d byte limit", maxBytes)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("temp file sync failed: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("temp file close failed: %w", err)
	}
	if err := os.Rename(tmpPath, destPath); err != nil {
		return fmt.Errorf("atomic rename failed: %w", err)
	}
	cleanup = false
	return nil
}

func (u *Updater) SyncMaster() {
	u.SyncMasterContext(context.Background())
}

func (u *Updater) SyncMasterContext(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	if !u.syncMu.TryLock() {
		log.Println("Updater: sync already in progress, skipping")
		return
	}
	defer u.syncMu.Unlock()

	masterDir := filepath.Join(u.dataDir, "master")
	if err := os.MkdirAll(masterDir, 0o755); err != nil {
		log.Printf("Updater: failed to create master dir: %v", err)
		return
	}

	urls := u.collectSyncURLs()
	log.Printf("Updater: syncing master list repository (%d lists)...", len(urls))
	client := NewSafeHTTPClient(30 * time.Second)
	defer client.CloseIdleConnections()

	for i, listURL := range urls {
		if ctx.Err() != nil {
			log.Printf("Updater: sync cancelled: %v", ctx.Err())
			return
		}
		hash := fmt.Sprintf("%x", sha256.Sum256([]byte(listURL)))
		filename := filepath.Join(masterDir, fmt.Sprintf("list_%s.txt", hash[:16]))

		info, err := os.Stat(filename)
		if err == nil && info.Size() > 0 && time.Since(info.ModTime()) < 24*time.Hour {
			continue // Valid cache
		}

		log.Printf("Updater: downloading blocklist %d: %s", i+1, listURL)
		if err := DownloadBlocklist(ctx, client, listURL, filename, MaxBlocklistBytes); err != nil {
			log.Printf("Updater: failed to download %s: %v", listURL, err)
			continue
		}
	}

	// Record successful sync timestamp in SQLite
	if conn := db.GetDB(); conn != nil {
		nowUnix := fmt.Sprintf("%d", time.Now().Unix())
		_, _ = conn.Exec("INSERT INTO app_state (key, value) VALUES ('last_update', ?) ON CONFLICT(key) DO UPDATE SET value = ?", nowUnix, nowUnix)
	}

	log.Printf("Updater: master list repository sync complete.")

	if u.onSyncComplete != nil {
		u.onSyncComplete()
	}
}

func (u *Updater) collectSyncURLs() []string {
	seen := make(map[string]bool)
	var urls []string
	for _, item := range config.Catalog {
		if !seen[item.URL] {
			seen[item.URL] = true
			urls = append(urls, item.URL)
		}
	}
	u.urlMu.RLock()
	extra := append([]string(nil), u.extraURLs...)
	u.urlMu.RUnlock()

	for _, raw := range extra {
		if !seen[raw] {
			seen[raw] = true
			urls = append(urls, raw)
		}
	}
	return urls
}
