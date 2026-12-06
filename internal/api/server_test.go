package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ugzv/ublockdnsclient/internal/config"
	"github.com/ugzv/ublockdnsclient/internal/db"
	"github.com/ugzv/ublockdnsclient/internal/resolver"
	"github.com/ugzv/ublockdnsclient/internal/updater"
)

func setupAPIServer(t *testing.T) (*Server, http.Handler, *resolver.Server, string) {
	t.Helper()
	dir := t.TempDir()
	if err := db.InitDB(dir); err != nil {
		t.Fatalf("InitDB failed: %v", err)
	}
	t.Cleanup(func() { _ = db.CloseDB() })

	cfgPath := filepath.Join(dir, "config.yaml")
	cfg := &config.Config{
		UpstreamDNS: "1.1.1.1:853,8.8.8.8:853",
		ListenAddr:  "127.0.0.1:10053",
		Blocklists:  []string{"https://big.oisd.nl/"},
		CustomRules: []string{"||ads.example.com^"},
	}
	if err := config.SaveConfig(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}

	res := resolver.NewServer("127.0.0.1:0", cfg.UpstreamDNS, nil)
	t.Cleanup(func() { res.Close() })

	upd := updater.NewUpdater(dir, nil)
	srv := NewServer("127.0.0.1:8080", cfg, res, cfgPath, upd, "1.0.0")
	srv.SetAuthDir(dir)
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })
	return srv, srv.Handler(), res, dir
}

func TestSecurityHeadersHostValidationAndCORS(t *testing.T) {
	_, handler, _, _ := setupAPIServer(t)

	// Disallowed Host header must be rejected
	reqBadHost := httptest.NewRequest(http.MethodGet, "http://evil.com/api/health", nil)
	reqBadHost.Host = "evil.com"
	recBadHost := httptest.NewRecorder()
	handler.ServeHTTP(recBadHost, reqBadHost)
	if recBadHost.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for Host evil.com, got %d", recBadHost.Code)
	}

	// Disallowed Origin header must be rejected
	reqBadOrigin := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/health", nil)
	reqBadOrigin.Header.Set("Origin", "https://evil.com")
	recBadOrigin := httptest.NewRecorder()
	handler.ServeHTTP(recBadOrigin, reqBadOrigin)
	if recBadOrigin.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for Origin https://evil.com, got %d", recBadOrigin.Code)
	}

	// Valid localhost Origin gets explicit Origin echo (never *) + security headers
	reqOK := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/health", nil)
	reqOK.Header.Set("Origin", "http://127.0.0.1:8080")
	recOK := httptest.NewRecorder()
	handler.ServeHTTP(recOK, reqOK)
	if recOK.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid localhost health check, got %d", recOK.Code)
	}
	if got := recOK.Header().Get("Access-Control-Allow-Origin"); got != "http://127.0.0.1:8080" {
		t.Fatalf("expected exact origin echo, got %q", got)
	}
	if recOK.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("missing X-Content-Type-Options header")
	}
	if recOK.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("missing Referrer-Policy header")
	}
	if recOK.Header().Get("X-Frame-Options") != "SAMEORIGIN" {
		t.Fatalf("missing X-Frame-Options header")
	}
	if !strings.Contains(recOK.Header().Get("Content-Security-Policy"), "default-src 'self'") {
		t.Fatalf("missing tight CSP header: %q", recOK.Header().Get("Content-Security-Policy"))
	}

	// Ensure source .go files are NOT embedded in WebFS
	reqSource := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/server.go", nil)
	recSource := httptest.NewRecorder()
	handler.ServeHTTP(recSource, reqSource)
	if recSource.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for /server.go (must not be embedded), got %d", recSource.Code)
	}

	// Origin with mismatched port must be rejected even on localhost
	reqBadPort := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/health", nil)
	reqBadPort.Header.Set("Origin", "http://127.0.0.1:9999")
	recBadPort := httptest.NewRecorder()
	handler.ServeHTTP(recBadPort, reqBadPort)
	if recBadPort.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for mismatched origin port, got %d", recBadPort.Code)
	}
}

func TestAllowedHostsEnvStripsPortAndCORSMatchesHost(t *testing.T) {
	t.Setenv("UBLOCKDNS_ALLOWED_HOSTS", "console.local:8080")
	_, handler, _, _ := setupAPIServer(t)

	req := httptest.NewRequest(http.MethodGet, "http://console.local:8080/api/health", nil)
	req.Host = "console.local:8080"
	req.Header.Set("Origin", "http://console.local:8080")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 when UBLOCKDNS_ALLOWED_HOSTS includes host:port, got %d", rec.Code)
	}
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "http://console.local:8080" {
		t.Fatalf("expected Access-Control-Allow-Origin http://console.local:8080, got %q", got)
	}
}

func TestEphemeralSessionTokenAuth(t *testing.T) {
	srv, handler, _, _ := setupAPIServer(t)
	srv.SetSessionToken("ephemeral-test-token-123")

	// /api/health and /api/auth/status remain accessible
	reqStatus := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/auth/status", nil)
	recStatus := httptest.NewRecorder()
	handler.ServeHTTP(recStatus, reqStatus)
	if recStatus.Code != http.StatusOK {
		t.Fatalf("expected 200 on /api/auth/status, got %d", recStatus.Code)
	}
	var statusBody map[string]interface{}
	if err := json.Unmarshal(recStatus.Body.Bytes(), &statusBody); err != nil {
		t.Fatal(err)
	}
	if statusBody["auth_required"] != true || statusBody["authenticated"] != false || statusBody["mode"] != "token" {
		t.Fatalf("unexpected auth status body: %+v", statusBody)
	}

	// Protected routes fail with 401 without token or with wrong token
	for _, path := range []string{"/api/config", "/api/stats", "/api/logs", "/api/analytics/summary"} {
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080"+path, nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 on %s without token, got %d", path, rec.Code)
		}
	}

	// Bearer token succeeds
	reqBearer := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/config", nil)
	reqBearer.Header.Set("Authorization", "Bearer ephemeral-test-token-123")
	recBearer := httptest.NewRecorder()
	handler.ServeHTTP(recBearer, reqBearer)
	if recBearer.Code != http.StatusOK {
		t.Fatalf("expected 200 with valid Bearer token, got %d", recBearer.Code)
	}

	// HttpOnly session cookie succeeds (Android WebView CookieManager path)
	reqCookie := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/analytics/summary", nil)
	reqCookie.AddCookie(&http.Cookie{Name: "ublock_session", Value: "ephemeral-test-token-123"})
	recCookie := httptest.NewRecorder()
	handler.ServeHTTP(recCookie, reqCookie)
	if recCookie.Code != http.StatusOK {
		t.Fatalf("expected 200 with valid ublock_session cookie, got %d", recCookie.Code)
	}
}

func TestDesktopPasscodeAuthFlowAndLockout(t *testing.T) {
	_, handler, _, _ := setupAPIServer(t)

	// Initially auth_required=false in desktop mode without passcode
	reqStatus := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/auth/status", nil)
	recStatus := httptest.NewRecorder()
	handler.ServeHTTP(recStatus, reqStatus)
	var st map[string]interface{}
	_ = json.Unmarshal(recStatus.Body.Bytes(), &st)
	if st["auth_required"] != false || st["mode"] != "none" {
		t.Fatalf("expected auth_required=false initially, got %+v", st)
	}

	// Set passcode
	body := bytes.NewBufferString(`{"new_passcode":"correct-horse-battery"}`)
	reqSet := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/auth/passcode", body)
	recSet := httptest.NewRecorder()
	handler.ServeHTTP(recSet, reqSet)
	if recSet.Code != http.StatusOK {
		t.Fatalf("expected 200 setting passcode, got %d: %s", recSet.Code, recSet.Body.String())
	}

	// Unauthenticated request now returns 401
	reqUnauth := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/config", nil)
	recUnauth := httptest.NewRecorder()
	handler.ServeHTTP(recUnauth, reqUnauth)
	if recUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 once passcode enabled, got %d", recUnauth.Code)
	}

	// Login with valid passcode issues session cookie
	reqLogin := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/auth/login", bytes.NewBufferString(`{"passcode":"correct-horse-battery"}`))
	reqLogin.RemoteAddr = "127.0.0.1:50001"
	recLogin := httptest.NewRecorder()
	handler.ServeHTTP(recLogin, reqLogin)
	if recLogin.Code != http.StatusOK {
		t.Fatalf("expected 200 on valid login, got %d", recLogin.Code)
	}
	cookies := recLogin.Result().Cookies()
	if len(cookies) == 0 || cookies[0].Name != "ublock_session" || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode {
		t.Fatalf("expected HttpOnly SameSite=Strict ublock_session cookie on login, got %+v", cookies)
	}

	// Cookie grants access
	reqAuthed := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/config", nil)
	reqAuthed.AddCookie(cookies[0])
	recAuthed := httptest.NewRecorder()
	handler.ServeHTTP(recAuthed, reqAuthed)
	if recAuthed.Code != http.StatusOK {
		t.Fatalf("expected 200 with session cookie, got %d", recAuthed.Code)
	}

	// Logout revokes session
	reqLogout := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/auth/logout", nil)
	reqLogout.AddCookie(cookies[0])
	recLogout := httptest.NewRecorder()
	handler.ServeHTTP(recLogout, reqLogout)
	if recLogout.Code != http.StatusOK {
		t.Fatalf("expected 200 on logout, got %d", recLogout.Code)
	}
	reqAfterLogout := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/config", nil)
	reqAfterLogout.AddCookie(cookies[0])
	recAfterLogout := httptest.NewRecorder()
	handler.ServeHTTP(recAfterLogout, reqAfterLogout)
	if recAfterLogout.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after logout, got %d", recAfterLogout.Code)
	}

	// Brute-force lockout after 5 bad attempts cannot be bypassed with X-Forwarded-For spoofing
	for i := 0; i < 6; i++ {
		reqBad := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/auth/login", bytes.NewBufferString(`{"passcode":"wrong"}`))
		reqBad.RemoteAddr = "127.0.0.1:50002"
		reqBad.Header.Set("X-Forwarded-For", "198.51.100."+string(rune('1'+i)))
		recBad := httptest.NewRecorder()
		handler.ServeHTTP(recBad, reqBad)
		if i == 5 && recBad.Code != http.StatusTooManyRequests {
			t.Fatalf("expected 429 lockout on 6th bad attempt despite X-Forwarded-For header, got %d", recBad.Code)
		}
	}
}

func TestConfigValidationAndLogsFilters(t *testing.T) {
	_, handler, res, dir := setupAPIServer(t)

	// Reject unsafe SSRF blocklist URLs and loopback upstreams in POST /api/config
	badPayloads := []string{
		`{"upstream_dns":"127.0.0.1:53","blocklists":[],"custom_rules":[]}`,
		`{"upstream_dns":"1.1.1.1:853","blocklists":["http://example.com/list.txt"],"custom_rules":[]}`,
		`{"upstream_dns":"1.1.1.1:853","blocklists":["https://169.254.169.254/latest"],"custom_rules":[]}`,
		`{"upstream_dns":"1.1.1.1:853","blocklists":["https://10.0.0.1/list.txt"],"custom_rules":[]}`,
	}
	for _, p := range badPayloads {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/config", bytes.NewBufferString(p))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for unsafe config %s, got %d", p, rec.Code)
		}
	}

	// Valid config update persists with 0600
	goodPayload := `{"upstream_dns":"9.9.9.9:853","blocklists":["https://big.oisd.nl/"],"custom_rules":["||ads.test^"]}`
	reqGood := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/config", bytes.NewBufferString(goodPayload))
	recGood := httptest.NewRecorder()
	handler.ServeHTTP(recGood, reqGood)
	if recGood.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid config update, got %d: %s", recGood.Code, recGood.Body.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "config.yaml")); err != nil {
		t.Fatal(err)
	}

	// Test /api/logs filters
	res.EnqueueLog(resolver.LogEntry{Domain: "blocked.ads.test", Type: "A", Action: "BLOCKED", Rcode: "NOERROR", LatencyMs: 0.4})
	res.EnqueueLog(resolver.LogEntry{Domain: "broken.net", Type: "A", Action: "ERROR", Rcode: "SERVFAIL", LatencyMs: 5.0})
	res.FlushLogs()

	reqLogs := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/logs?action=BLOCKED&search=ads.test", nil)
	recLogs := httptest.NewRecorder()
	handler.ServeHTTP(recLogs, reqLogs)
	if recLogs.Code != http.StatusOK {
		t.Fatalf("expected 200 on /api/logs, got %d", recLogs.Code)
	}
	var entries []resolver.LogEntry
	if err := json.Unmarshal(recLogs.Body.Bytes(), &entries); err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Domain != "blocked.ads.test" {
		t.Fatalf("unexpected filtered logs: %+v", entries)
	}
}
