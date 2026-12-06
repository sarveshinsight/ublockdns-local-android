package config

import (
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"gopkg.in/yaml.v3"
)

const (
	MaxBlocklistCount  = 64
	MaxBlocklistURLLen = 2048
	MaxCustomRules     = 5000
	MaxCustomRuleLen   = 512
	MaxUpstreams       = 8
)

var cgnatPrefix = netip.MustParsePrefix("100.64.0.0/10")
var thisNetPrefix = netip.MustParsePrefix("0.0.0.0/8")

type Config struct {
	mu          sync.RWMutex
	UpstreamDNS string   `yaml:"upstream_dns" json:"upstream_dns"`
	ListenAddr  string   `yaml:"listen_addr" json:"listen_addr"`
	Blocklists  []string `yaml:"blocklists" json:"blocklists"`
	CustomRules []string `yaml:"custom_rules" json:"custom_rules"`
}

func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cfg Config
	if err := yaml.Unmarshal(b, &cfg); err != nil {
		return nil, err
	}
	if cfg.ListenAddr == "" {
		cfg.ListenAddr = "0.0.0.0:53"
	}
	if cfg.UpstreamDNS == "" {
		cfg.UpstreamDNS = "1.1.1.1:853,8.8.8.8:853"
	}
	cfg.CustomRules = sanitizeCustomRules(cfg.CustomRules)
	return &cfg, nil
}

// Clone returns a race-safe deep copy of Config without copying the mutex.
func (c *Config) Clone() *Config {
	if c == nil {
		return nil
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return &Config{
		UpstreamDNS: c.UpstreamDNS,
		ListenAddr:  c.ListenAddr,
		Blocklists:  append([]string(nil), c.Blocklists...),
		CustomRules: append([]string(nil), c.CustomRules...),
	}
}

func (c *Config) GetUpstreamDNS() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.UpstreamDNS
}

func (c *Config) GetBlocklists() []string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return append([]string(nil), c.Blocklists...)
}

func (c *Config) GetCustomRules() []string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return append([]string(nil), c.CustomRules...)
}

// ApplyUpdate validates the candidate values and atomically updates Config under write lock.
// Returns a deep-cloned snapshot of the updated Config.
func (c *Config) ApplyUpdate(upstreamDNS string, blocklists, customRules []string) (*Config, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	candidate := &Config{
		UpstreamDNS: strings.TrimSpace(upstreamDNS),
		ListenAddr:  c.ListenAddr,
		Blocklists:  trimNonEmptyStrings(blocklists),
		CustomRules: sanitizeCustomRules(customRules),
	}
	if err := validateConfigLocked(candidate); err != nil {
		return nil, err
	}

	c.UpstreamDNS = candidate.UpstreamDNS
	c.Blocklists = append([]string(nil), candidate.Blocklists...)
	c.CustomRules = append([]string(nil), candidate.CustomRules...)

	return &Config{
		UpstreamDNS: c.UpstreamDNS,
		ListenAddr:  c.ListenAddr,
		Blocklists:  append([]string(nil), c.Blocklists...),
		CustomRules: append([]string(nil), c.CustomRules...),
	}, nil
}

// ValidateConfig verifies UpstreamDNS, ListenAddr, Blocklists, and CustomRules bounds.
func ValidateConfig(cfg *Config) error {
	if cfg == nil {
		return fmt.Errorf("config is nil")
	}
	cfg.mu.RLock()
	snapshot := &Config{
		UpstreamDNS: cfg.UpstreamDNS,
		ListenAddr:  cfg.ListenAddr,
		Blocklists:  append([]string(nil), cfg.Blocklists...),
		CustomRules: append([]string(nil), cfg.CustomRules...),
	}
	cfg.mu.RUnlock()
	return validateConfigLocked(snapshot)
}

func validateConfigLocked(cfg *Config) error {
	if strings.TrimSpace(cfg.UpstreamDNS) == "" {
		return fmt.Errorf("upstream_dns cannot be empty")
	}
	upstreams := strings.Split(cfg.UpstreamDNS, ",")
	validUpstreams := 0
	for _, raw := range upstreams {
		entry := strings.TrimSpace(raw)
		if entry == "" {
			continue
		}
		validUpstreams++
		if validUpstreams > MaxUpstreams {
			return fmt.Errorf("too many upstream DNS servers (max %d)", MaxUpstreams)
		}
		if err := validateUpstreamEntry(entry); err != nil {
			return err
		}
	}
	if validUpstreams == 0 {
		return fmt.Errorf("at least one valid upstream_dns entry is required")
	}

	if strings.TrimSpace(cfg.ListenAddr) != "" {
		host, portStr, err := net.SplitHostPort(strings.TrimSpace(cfg.ListenAddr))
		if err != nil {
			return fmt.Errorf("invalid listen_addr %q: %w", cfg.ListenAddr, err)
		}
		if err := validatePort(portStr); err != nil {
			return fmt.Errorf("invalid listen_addr port: %w", err)
		}
		if host != "" {
			if _, err := netip.ParseAddr(host); err != nil && !isValidHostname(host) {
				return fmt.Errorf("invalid listen_addr host %q", host)
			}
		}
	}

	if len(cfg.Blocklists) > MaxBlocklistCount {
		return fmt.Errorf("too many blocklists (max %d)", MaxBlocklistCount)
	}
	for _, rawURL := range cfg.Blocklists {
		if err := validateBlocklistURL(rawURL); err != nil {
			return err
		}
	}

	if len(cfg.CustomRules) > MaxCustomRules {
		return fmt.Errorf("too many custom rules (max %d)", MaxCustomRules)
	}
	for i, rule := range cfg.CustomRules {
		if len(rule) > MaxCustomRuleLen {
			return fmt.Errorf("custom rule %d exceeds max length (%d chars)", i+1, MaxCustomRuleLen)
		}
		for _, r := range rule {
			if r == 0x7f || (unicode.IsControl(r) && r != '\t') {
				return fmt.Errorf("custom rule %d contains invalid control characters", i+1)
			}
		}
	}

	return nil
}

func validateUpstreamEntry(entry string) error {
	host, portStr, err := net.SplitHostPort(entry)
	if err != nil {
		return fmt.Errorf("invalid upstream DNS %q (expected host:port): %w", entry, err)
	}
	if err := validatePort(portStr); err != nil {
		return fmt.Errorf("invalid upstream DNS %q: %w", entry, err)
	}

	hostLower := strings.ToLower(strings.TrimSpace(host))
	if hostLower == "" || hostLower == "localhost" ||
		strings.HasSuffix(hostLower, ".localhost") ||
		strings.HasSuffix(hostLower, ".local") ||
		strings.HasSuffix(hostLower, ".internal") {
		return fmt.Errorf("unsafe upstream DNS host %q", host)
	}

	if ip, err := netip.ParseAddr(hostLower); err == nil {
		ip = ip.Unmap()
		if !ip.IsValid() || ip.IsLoopback() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || thisNetPrefix.Contains(ip) {
			return fmt.Errorf("unsafe upstream DNS IP %s", ip)
		}
		return nil
	}

	if !isValidHostname(hostLower) {
		return fmt.Errorf("invalid upstream DNS hostname %q", host)
	}
	return nil
}

func validatePort(portStr string) error {
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return fmt.Errorf("port %q out of range (1-65535)", portStr)
	}
	return nil
}

func validateBlocklistURL(rawURL string) error {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return fmt.Errorf("blocklist URL cannot be empty")
	}
	if len(rawURL) > MaxBlocklistURLLen {
		return fmt.Errorf("blocklist URL exceeds max length (%d)", MaxBlocklistURLLen)
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("invalid blocklist URL %q: %w", rawURL, err)
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return fmt.Errorf("blocklist URL %q must use https", rawURL)
	}
	if u.User != nil {
		return fmt.Errorf("blocklist URL %q cannot contain credentials", rawURL)
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" || host == "localhost" ||
		strings.HasSuffix(host, ".localhost") ||
		strings.HasSuffix(host, ".local") ||
		strings.HasSuffix(host, ".internal") ||
		strings.HasSuffix(host, ".arpa") {
		return fmt.Errorf("blocklist URL %q uses forbidden host %q", rawURL, host)
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		ip = ip.Unmap()
		if !ip.IsValid() || ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() || !ip.IsGlobalUnicast() || cgnatPrefix.Contains(ip) || thisNetPrefix.Contains(ip) {
			return fmt.Errorf("blocklist URL %q targets non-public IP %s", rawURL, ip)
		}
	} else if !isValidHostname(host) {
		return fmt.Errorf("blocklist URL %q has invalid hostname %q", rawURL, host)
	}
	return nil
}

func isValidHostname(host string) bool {
	if len(host) == 0 || len(host) > 253 {
		return false
	}
	for _, r := range host {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '-' {
			continue
		}
		return false
	}
	return !strings.HasPrefix(host, ".") && !strings.HasSuffix(host, ".") && !strings.Contains(host, "..")
}

func sanitizeCustomRules(rules []string) []string {
	var out []string
	for _, r := range rules {
		r = strings.TrimSpace(strings.ReplaceAll(r, ".^", "^"))
		if r == "" {
			continue
		}
		out = append(out, r)
	}
	return out
}

func trimNonEmptyStrings(items []string) []string {
	var out []string
	for _, s := range items {
		s = strings.TrimSpace(s)
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

// SaveConfig validates cfg and atomically writes it to filename with 0600 permissions.
func SaveConfig(filename string, cfg *Config) error {
	if cfg == nil {
		return fmt.Errorf("config is nil")
	}
	snapshot := cfg.Clone()
	snapshot.CustomRules = sanitizeCustomRules(snapshot.CustomRules)
	snapshot.Blocklists = trimNonEmptyStrings(snapshot.Blocklists)

	if err := validateConfigLocked(snapshot); err != nil {
		return err
	}

	data, err := yaml.Marshal(snapshot)
	if err != nil {
		return err
	}

	dir := filepath.Dir(filename)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return err
		}
	}

	tmpFile, err := os.CreateTemp(dir, ".config-*.yaml.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmpFile.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmpFile.Chmod(0o600); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if _, err := tmpFile.Write(data); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if err := tmpFile.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, filename); err != nil {
		return err
	}
	cleanup = false
	_ = os.Chmod(filename, 0o600)
	return nil
}
