package api

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	sessionCookieName = "ublock_session"
	sessionTTL        = 24 * time.Hour
	pbkdf2Iterations  = 100000
	maxLoginFailures  = 5
	loginLockoutDur   = 60 * time.Second
)

type persistedAuth struct {
	SaltHex string `json:"salt_hex"`
	HashHex string `json:"hash_hex"`
}

type loginAttempt struct {
	failures    int
	lockedUntil time.Time
	lastAttempt time.Time
}

type authManager struct {
	mu           sync.RWMutex
	sessionToken string
	authFilePath string
	passcodeSalt []byte
	passcodeHash []byte
	sessions     map[string]time.Time
	attempts     map[string]*loginAttempt
}

func newAuthManager(authDir string) *authManager {
	am := &authManager{
		sessions: make(map[string]time.Time),
		attempts: make(map[string]*loginAttempt),
	}
	if authDir != "" {
		am.setAuthDir(authDir)
	}
	return am
}

func (am *authManager) setAuthDir(dir string) {
	if dir == "" {
		return
	}
	path := filepath.Join(dir, ".ublockdns_auth.json")
	am.mu.Lock()
	am.authFilePath = path
	am.mu.Unlock()
	am.loadPasscodeFromDisk()
}

func (am *authManager) loadPasscodeFromDisk() {
	am.mu.RLock()
	path := am.authFilePath
	am.mu.RUnlock()
	if path == "" {
		return
	}

	b, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var pa persistedAuth
	if err := json.Unmarshal(b, &pa); err != nil || pa.SaltHex == "" || pa.HashHex == "" {
		return
	}
	salt, err1 := hex.DecodeString(pa.SaltHex)
	hash, err2 := hex.DecodeString(pa.HashHex)
	if err1 != nil || err2 != nil || len(salt) == 0 || len(hash) == 0 {
		return
	}

	am.mu.Lock()
	am.passcodeSalt = salt
	am.passcodeHash = hash
	am.mu.Unlock()
}

func (am *authManager) setSessionToken(tok string) {
	am.mu.Lock()
	defer am.mu.Unlock()
	am.sessionToken = strings.TrimSpace(tok)
}

func (am *authManager) setPasscode(passcode string) error {
	passcode = strings.TrimSpace(passcode)

	am.mu.Lock()
	defer am.mu.Unlock()

	if passcode == "" {
		am.passcodeSalt = nil
		am.passcodeHash = nil
		am.sessions = make(map[string]time.Time)
		if am.authFilePath != "" {
			_ = os.Remove(am.authFilePath)
		}
		return nil
	}

	if len(passcode) < 6 || len(passcode) > 128 {
		return fmt.Errorf("passcode must be between 6 and 128 characters")
	}

	salt := make([]byte, 16)
	if _, err := io.ReadFull(rand.Reader, salt); err != nil {
		return err
	}
	hash, err := pbkdf2.Key(sha256.New, passcode, salt, pbkdf2Iterations, 32)
	if err != nil {
		return err
	}

	if am.authFilePath != "" {
		payload, err := json.Marshal(persistedAuth{
			SaltHex: hex.EncodeToString(salt),
			HashHex: hex.EncodeToString(hash),
		})
		if err != nil {
			return err
		}
		if err := writePrivateFileAtomic(am.authFilePath, payload); err != nil {
			return err
		}
	}

	am.passcodeSalt = salt
	am.passcodeHash = hash
	am.sessions = make(map[string]time.Time)
	return nil
}

func writePrivateFileAtomic(targetPath string, data []byte) error {
	dir := filepath.Dir(targetPath)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return err
		}
	}
	tmp, err := os.CreateTemp(dir, ".auth-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, targetPath); err != nil {
		return err
	}
	cleanup = false
	_ = os.Chmod(targetPath, 0o600)
	return nil
}

func (am *authManager) verifyPasscode(passcode string) bool {
	am.mu.RLock()
	salt := append([]byte(nil), am.passcodeSalt...)
	expected := append([]byte(nil), am.passcodeHash...)
	am.mu.RUnlock()

	if len(salt) == 0 || len(expected) == 0 {
		return false
	}
	derived, err := pbkdf2.Key(sha256.New, strings.TrimSpace(passcode), salt, pbkdf2Iterations, len(expected))
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(derived, expected) == 1
}

func (am *authManager) modeLocked() string {
	if am.sessionToken != "" {
		return "token"
	}
	if len(am.passcodeHash) > 0 {
		return "passcode"
	}
	return "none"
}

func (am *authManager) isAuthRequired() bool {
	am.mu.RLock()
	defer am.mu.RUnlock()
	return am.sessionToken != "" || len(am.passcodeHash) > 0
}

func (am *authManager) status(r *http.Request) map[string]interface{} {
	am.mu.RLock()
	mode := am.modeLocked()
	passcodeSet := len(am.passcodeHash) > 0
	authRequired := mode != "none"
	am.mu.RUnlock()

	authenticated := !authRequired || am.isRequestAuthenticated(r)
	return map[string]interface{}{
		"auth_required": authRequired,
		"authenticated": authenticated,
		"mode":          mode,
		"passcode_set":  passcodeSet,
	}
}

func extractRequestToken(r *http.Request) string {
	authHeader := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(authHeader) > 7 && strings.EqualFold(authHeader[:7], "Bearer ") {
		if tok := strings.TrimSpace(authHeader[7:]); tok != "" {
			return tok
		}
	}
	if cookie, err := r.Cookie(sessionCookieName); err == nil {
		if tok := strings.TrimSpace(cookie.Value); tok != "" {
			return tok
		}
	}
	return ""
}

func (am *authManager) isRequestAuthenticated(r *http.Request) bool {
	am.mu.RLock()
	tok := am.sessionToken
	hasPasscode := len(am.passcodeHash) > 0
	am.mu.RUnlock()

	if tok == "" && !hasPasscode {
		return true
	}

	presented := extractRequestToken(r)
	if presented == "" {
		return false
	}

	if tok != "" {
		return subtle.ConstantTimeCompare([]byte(presented), []byte(tok)) == 1
	}

	now := time.Now()
	am.mu.Lock()
	defer am.mu.Unlock()
	am.pruneExpiredLocked(now)
	exp, ok := am.sessions[presented]
	if !ok {
		return false
	}
	if now.After(exp) {
		delete(am.sessions, presented)
		return false
	}
	return true
}

func (am *authManager) createSession() (string, error) {
	b := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, b); err != nil {
		return "", err
	}
	sid := hex.EncodeToString(b)
	now := time.Now()
	am.mu.Lock()
	am.pruneExpiredLocked(now)
	am.sessions[sid] = now.Add(sessionTTL)
	am.mu.Unlock()
	return sid, nil
}

func (am *authManager) pruneExpiredLocked(now time.Time) {
	for k, exp := range am.sessions {
		if now.After(exp) {
			delete(am.sessions, k)
		}
	}
	for k, att := range am.attempts {
		if (!att.lockedUntil.IsZero() && now.After(att.lockedUntil)) || (!att.lastAttempt.IsZero() && now.Sub(att.lastAttempt) > 10*loginLockoutDur) {
			delete(am.attempts, k)
		}
	}
}

func (am *authManager) deleteSession(sid string) {
	if sid == "" {
		return
	}
	am.mu.Lock()
	delete(am.sessions, sid)
	am.mu.Unlock()
}

func clientRateKey(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil && host != "" {
		return host
	}
	return r.RemoteAddr
}

func (am *authManager) isLockedOut(key string) bool {
	now := time.Now()
	am.mu.Lock()
	defer am.mu.Unlock()
	am.pruneExpiredLocked(now)
	att, ok := am.attempts[key]
	if !ok {
		return false
	}
	if !att.lockedUntil.IsZero() && now.Before(att.lockedUntil) {
		return true
	}
	if !att.lockedUntil.IsZero() && now.After(att.lockedUntil) {
		delete(am.attempts, key)
	}
	return false
}

func (am *authManager) recordFailure(key string) bool {
	now := time.Now()
	am.mu.Lock()
	defer am.mu.Unlock()
	am.pruneExpiredLocked(now)
	att, ok := am.attempts[key]
	if !ok {
		if len(am.attempts) >= 4096 {
			for k := range am.attempts {
				delete(am.attempts, k)
				break
			}
		}
		att = &loginAttempt{}
		am.attempts[key] = att
	}
	att.lastAttempt = now
	att.failures++
	if att.failures >= maxLoginFailures {
		att.lockedUntil = now.Add(loginLockoutDur)
		return true
	}
	return false
}

func (am *authManager) resetFailures(key string) {
	am.mu.Lock()
	delete(am.attempts, key)
	am.mu.Unlock()
}

func setSessionCookie(w http.ResponseWriter, r *http.Request, value string) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    value,
		Path:     "/",
		HttpOnly: true,
		Secure:   r != nil && r.TLS != nil,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   int(sessionTTL.Seconds()),
	})
}

func clearSessionCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   r != nil && r.TLS != nil,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   -1,
	})
}

func (s *Server) authMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.auth.isRequestAuthenticated(r) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleAuthStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(s.auth.status(r))
}

func (s *Server) handleAuthLogin(w http.ResponseWriter, r *http.Request) {
	rateKey := clientRateKey(r)
	if s.auth.isLockedOut(rateKey) {
		http.Error(w, "too many login attempts; please wait", http.StatusTooManyRequests)
		return
	}

	var req struct {
		Passcode string `json:"passcode"`
		Token    string `json:"token"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}

	s.auth.mu.RLock()
	mode := s.auth.modeLocked()
	tok := s.auth.sessionToken
	s.auth.mu.RUnlock()

	switch mode {
	case "token":
		if subtle.ConstantTimeCompare([]byte(strings.TrimSpace(req.Token)), []byte(tok)) != 1 {
			if s.auth.recordFailure(rateKey) {
				http.Error(w, "too many login attempts; please wait", http.StatusTooManyRequests)
				return
			}
			http.Error(w, "invalid token", http.StatusUnauthorized)
			return
		}
		s.auth.resetFailures(rateKey)
		setSessionCookie(w, r, tok)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]bool{"authenticated": true})
	case "passcode":
		if !s.auth.verifyPasscode(req.Passcode) {
			if s.auth.recordFailure(rateKey) {
				http.Error(w, "too many login attempts; please wait", http.StatusTooManyRequests)
				return
			}
			http.Error(w, "invalid passcode", http.StatusUnauthorized)
			return
		}
		s.auth.resetFailures(rateKey)
		sid, err := s.auth.createSession()
		if err != nil {
			http.Error(w, "failed to create session", http.StatusInternalServerError)
			return
		}
		setSessionCookie(w, r, sid)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]bool{"authenticated": true})
	default:
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]bool{"authenticated": true})
	}
}

func (s *Server) handleAuthLogout(w http.ResponseWriter, r *http.Request) {
	if tok := extractRequestToken(r); tok != "" {
		s.auth.deleteSession(tok)
	}
	clearSessionCookie(w, r)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]bool{"authenticated": false})
}

func (s *Server) handleSetPasscode(w http.ResponseWriter, r *http.Request) {
	s.auth.mu.RLock()
	hasPasscode := len(s.auth.passcodeHash) > 0
	hasToken := s.auth.sessionToken != ""
	s.auth.mu.RUnlock()

	if hasToken {
		http.Error(w, "passcode management is disabled in ephemeral token mode", http.StatusBadRequest)
		return
	}

	var req struct {
		CurrentPasscode string `json:"current_passcode"`
		NewPasscode     string `json:"new_passcode"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}

	if hasPasscode && !s.auth.verifyPasscode(req.CurrentPasscode) {
		http.Error(w, "current passcode is incorrect", http.StatusUnauthorized)
		return
	}

	if err := s.auth.setPasscode(req.NewPasscode); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	passcodeSet := strings.TrimSpace(req.NewPasscode) != ""
	if passcodeSet {
		sid, err := s.auth.createSession()
		if err == nil {
			setSessionCookie(w, r, sid)
		}
	} else {
		clearSessionCookie(w, r)
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"passcode_set":  passcodeSet,
		"authenticated": true,
	})
}
