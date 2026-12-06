package api

import (
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
)

const contentSecurityPolicy = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; font-src 'self' data:; connect-src 'self'; object-src 'none'; base-uri 'self'; frame-ancestors 'self'; form-action 'self'"

func isLocalhostName(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	h = strings.TrimPrefix(h, "[")
	h = strings.TrimSuffix(h, "]")
	return h == "127.0.0.1" || h == "localhost" || h == "::1"
}

func parseAllowedHostsFromEnv() map[string]bool {
	allowed := map[string]bool{
		"127.0.0.1": true,
		"localhost": true,
		"::1":       true,
	}
	raw := strings.TrimSpace(os.Getenv("UBLOCKDNS_ALLOWED_HOSTS"))
	if raw != "" {
		for _, part := range strings.Split(raw, ",") {
			if hostOnly, ok := extractHostOnly(part); ok && hostOnly != "" {
				allowed[hostOnly] = true
			}
		}
	}
	return allowed
}

func extractHostOnly(hostHeader string) (string, bool) {
	trimmed := strings.TrimSpace(hostHeader)
	if trimmed == "" || strings.ContainsAny(trimmed, "/\\ @") {
		return "", false
	}
	if strings.HasPrefix(trimmed, "[") {
		if strings.Contains(trimmed, "]:") {
			h, _, err := net.SplitHostPort(trimmed)
			if err != nil {
				return "", false
			}
			return strings.ToLower(h), true
		}
		if strings.HasSuffix(trimmed, "]") {
			return strings.ToLower(strings.TrimSuffix(strings.TrimPrefix(trimmed, "["), "]")), true
		}
		return "", false
	}
	if strings.Count(trimmed, ":") == 1 {
		h, _, err := net.SplitHostPort(trimmed)
		if err != nil {
			return "", false
		}
		return strings.ToLower(h), true
	}
	return strings.ToLower(trimmed), true
}

func (s *Server) hostValidationMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hostOnly, ok := extractHostOnly(r.Host)
		if !ok || !s.allowedHosts[hostOnly] {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) isAllowedOrigin(r *http.Request, origin string) bool {
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	originHost, ok := extractHostOnly(u.Host)
	if !ok || !s.allowedHosts[originHost] {
		return false
	}
	originPort := u.Port()
	if originPort == "5173" && os.Getenv("UBLOCKDNS_DEV_CORS") == "1" {
		return true
	}
	_, serverPort, _ := net.SplitHostPort(s.addr)
	_, reqPort, _ := net.SplitHostPort(r.Host)
	if serverPort != "" && originPort == serverPort {
		return true
	}
	if reqPort != "" && originPort == reqPort {
		return true
	}
	if originPort == "" && ((u.Scheme == "http" && (serverPort == "80" || reqPort == "80")) || (u.Scheme == "https" && (serverPort == "443" || reqPort == "443"))) {
		return true
	}
	return false
}

func (s *Server) strictCORSMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := strings.TrimSpace(r.Header.Get("Origin"))
		if origin != "" {
			if !s.isAllowedOrigin(r, origin) {
				http.Error(w, "origin not allowed", http.StatusForbidden)
				return
			}
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Add("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Credentials", "true")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Accept, Authorization, Content-Type, X-CSRF-Token")
			w.Header().Set("Access-Control-Max-Age", "300")
			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func securityHeadersMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		w.Header().Set("Content-Security-Policy", contentSecurityPolicy)
		if strings.HasPrefix(r.URL.Path, "/api/") {
			w.Header().Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}
