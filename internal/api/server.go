package api

import (
	"context"
	"embed"
	"encoding/json"
	"io"
	"io/fs"
	"log"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/ugzv/ublockdnsclient/internal/config"
	"github.com/ugzv/ublockdnsclient/internal/resolver"
	"github.com/ugzv/ublockdnsclient/internal/updater"
)

//go:embed all:web_dist
var WebFS embed.FS

type Server struct {
	addr         string
	config       *config.Config
	dnsResolver  *resolver.Server
	configPath   string
	dataDir      string
	updater      *updater.Updater
	appVersion   string
	allowedHosts map[string]bool
	auth         *authManager
	srvMu        sync.Mutex
	httpServer   *http.Server
	reloadWg     sync.WaitGroup
}

func NewServer(addr string, cfg *config.Config, dnsResolver *resolver.Server, configPath string, upd *updater.Updater, appVersion string) *Server {
	authDir := ""
	if configPath != "" {
		authDir = filepath.Dir(configPath)
	}
	return &Server{
		addr:         addr,
		config:       cfg,
		dnsResolver:  dnsResolver,
		configPath:   configPath,
		updater:      upd,
		appVersion:   appVersion,
		allowedHosts: parseAllowedHostsFromEnv(),
		auth:         newAuthManager(authDir),
	}
}

// SetSessionToken configures an ephemeral per-launch authentication token (Android mode).
func (s *Server) SetSessionToken(tok string) {
	s.auth.setSessionToken(tok)
}

// SetAuthDir overrides the directory where desktop/Docker passcode state is persisted.
func (s *Server) SetAuthDir(dir string) {
	s.dataDir = dir
	s.auth.setAuthDir(dir)
}

// ConfigurePasscode sets or clears the optional desktop/Docker passcode.
func (s *Server) ConfigurePasscode(passcode string) error {
	return s.auth.setPasscode(passcode)
}

// Handler builds and returns the secured HTTP router.
func (s *Server) Handler() http.Handler {
	r := chi.NewRouter()

	r.Use(middleware.RequestID)
	r.Use(middleware.Logger)
	r.Use(middleware.Recoverer)
	r.Use(middleware.Timeout(60 * time.Second))
	r.Use(s.hostValidationMiddleware)
	r.Use(s.strictCORSMiddleware)
	r.Use(securityHeadersMiddleware)

	r.Route("/api", func(r chi.Router) {
		r.Get("/health", s.handleHealth)
		r.Get("/auth/status", s.handleAuthStatus)
		r.Post("/auth/login", s.handleAuthLogin)
		r.Post("/auth/logout", s.handleAuthLogout)

		r.Group(func(r chi.Router) {
			r.Use(s.authMiddleware)
			r.Post("/auth/passcode", s.handleSetPasscode)
			r.Get("/config", s.handleGetConfig)
			r.Post("/config", s.handleUpdateConfig)
			r.Get("/logs", s.handleGetLogs)
			r.Get("/stats", s.handleGetStats)
			r.Get("/analytics/summary", s.handleGetAnalyticsSummary)
			r.Get("/domain/{domain}", s.handleGetDomain)
			r.Get("/catalog", s.handleGetCatalog)
			r.Get("/updater/status", s.handleGetUpdaterStatus)
			r.Post("/updater/force", s.handleForceUpdate)
			r.Get("/app/check-update", s.handleCheckAppUpdate)
		})
	})

	// Serve the static frontend using embedded filesystem
	var staticFS http.FileSystem
	dir, err := WebFS.ReadDir("web_dist")
	if err == nil && len(dir) > 0 {
		subFS, _ := fs.Sub(WebFS, "web_dist")
		staticFS = http.FS(subFS)
	} else {
		staticFS = http.Dir("./web/dist")
	}

	r.Handle("/*", http.FileServer(staticFS))
	return r
}

func (s *Server) Start() error {
	httpSrv := &http.Server{
		Addr:              s.addr,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	s.srvMu.Lock()
	s.httpServer = httpSrv
	s.srvMu.Unlock()

	log.Printf("Starting API server on %s", s.addr)
	err := httpSrv.ListenAndServe()
	if err == http.ErrServerClosed {
		return nil
	}
	return err
}

func (s *Server) Shutdown(ctx context.Context) error {
	s.srvMu.Lock()
	httpSrv := s.httpServer
	s.srvMu.Unlock()
	var err error
	if httpSrv != nil {
		err = httpSrv.Shutdown(ctx)
	}
	done := make(chan struct{})
	go func() {
		s.reloadWg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
	return err
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
}

func (s *Server) handleGetConfig(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(s.config.Clone())
}

func (s *Server) handleUpdateConfig(w http.ResponseWriter, r *http.Request) {
	var newCfg config.Config
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&newCfg); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	updated, err := s.config.ApplyUpdate(newCfg.UpstreamDNS, newCfg.Blocklists, newCfg.CustomRules)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	if err := config.SaveConfig(s.configPath, updated); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	s.dnsResolver.SetUpstream(updated.UpstreamDNS)

	if s.updater != nil {
		s.updater.SetCustomURLs(updated.Blocklists)
		select {
		case s.updater.ForceSync <- true:
		default:
		}
	}

	s.reloadWg.Add(1)
	go func(cfgSnapshot *config.Config) {
		defer s.reloadWg.Done()
		dataDir := s.dataDir
		if dataDir == "" {
			dataDir = filepath.Dir(s.configPath)
		}
		if err := s.dnsResolver.ReloadConfig(cfgSnapshot, dataDir); err != nil {
			log.Printf("Error reloading config asynchronously: %v", err)
		}
	}(updated)

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(updated)
}

func (s *Server) handleGetLogs(w http.ResponseWriter, r *http.Request) {
	limit := 50
	if l, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && l > 0 {
		limit = l
	}
	if limit > 500 {
		limit = 500
	}

	action := r.URL.Query().Get("action")
	rcode := r.URL.Query().Get("rcode")
	search := r.URL.Query().Get("search")

	w.Header().Set("Content-Type", "application/json")
	logs := s.dnsResolver.GetFilteredQueries(limit, action, rcode, search)
	_ = json.NewEncoder(w).Encode(logs)
}

func parseHoursQuery(r *http.Request, defaultHours int) int {
	hours := defaultHours
	if h := r.URL.Query().Get("hours"); h != "" {
		if val, err := strconv.Atoi(h); err == nil && val >= 0 {
			hours = val
		}
	} else if h := r.URL.Query().Get("range"); h != "" {
		if val, err := strconv.Atoi(strings.TrimSuffix(h, "h")); err == nil && val >= 0 {
			hours = val
		}
	}
	return hours
}

func (s *Server) handleGetStats(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	hours := parseHoursQuery(r, 24)
	stats := s.dnsResolver.GetStats(hours)
	_ = json.NewEncoder(w).Encode(stats)
}

func (s *Server) handleGetAnalyticsSummary(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	hours := parseHoursQuery(r, 24)
	summary := s.dnsResolver.GetAnalyticsSummary(hours)
	_ = json.NewEncoder(w).Encode(summary)
}

func (s *Server) handleGetDomain(w http.ResponseWriter, r *http.Request) {
	domain := strings.TrimSpace(chi.URLParam(r, "domain"))
	if domain == "" || len(domain) > 253 || strings.ContainsAny(domain, " \t\r\n/") {
		http.Error(w, "invalid domain", http.StatusBadRequest)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	stats := s.dnsResolver.GetDomainStats(domain)
	_ = json.NewEncoder(w).Encode(stats)
}

func (s *Server) handleGetCatalog(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(config.Catalog)
}

func (s *Server) handleGetUpdaterStatus(w http.ResponseWriter, r *http.Request) {
	last, next := s.updater.GetStatus()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]int64{
		"lastUpdate": last,
		"nextUpdate": next,
	})
}

func (s *Server) handleForceUpdate(w http.ResponseWriter, r *http.Request) {
	select {
	case s.updater.ForceSync <- true:
	default:
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"status": "Update triggered"})
}

func (s *Server) handleCheckAppUpdate(w http.ResponseWriter, r *http.Request) {
	ver := s.appVersion
	if v := r.URL.Query().Get("current_version"); v != "" {
		ver = v
	}
	update, err := updater.CheckForUpdate(ver)
	if err != nil {
		log.Printf("App update check failed: %v", err)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"available":       false,
			"current_version": ver,
			"error":           err.Error(),
		})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(update)
}
