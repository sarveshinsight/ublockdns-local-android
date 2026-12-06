package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

func TestValidateConfigRejectsUnsafeValues(t *testing.T) {
	valid := &Config{
		UpstreamDNS: "1.1.1.1:853,8.8.8.8:853",
		ListenAddr:  "127.0.0.1:10053",
		Blocklists:  []string{"https://big.oisd.nl/"},
		CustomRules: []string{"||ads.example.com^"},
	}
	if err := ValidateConfig(valid); err != nil {
		t.Fatalf("expected valid config to pass, got: %v", err)
	}

	cases := []struct {
		name string
		cfg  *Config
	}{
		{"nil", nil},
		{"empty_upstream", &Config{UpstreamDNS: ""}},
		{"missing_port_upstream", &Config{UpstreamDNS: "1.1.1.1"}},
		{"loopback_upstream", &Config{UpstreamDNS: "127.0.0.1:53"}},
		{"ipv6_loopback_upstream", &Config{UpstreamDNS: "[::1]:53"}},
		{"metadata_upstream", &Config{UpstreamDNS: "169.254.169.254:53"}},
		{"http_blocklist", &Config{UpstreamDNS: "1.1.1.1:853", Blocklists: []string{"http://example.com/list.txt"}}},
		{"private_ip_blocklist", &Config{UpstreamDNS: "1.1.1.1:853", Blocklists: []string{"https://10.0.0.1/list.txt"}}},
		{"localhost_blocklist", &Config{UpstreamDNS: "1.1.1.1:853", Blocklists: []string{"https://localhost/list.txt"}}},
		{"control_char_rule", &Config{UpstreamDNS: "1.1.1.1:853", CustomRules: []string{"||bad\x00.com^"}}},
		{"oversized_rule", &Config{UpstreamDNS: "1.1.1.1:853", CustomRules: []string{strings.Repeat("a", MaxCustomRuleLen+1)}}},
	}

	for _, tc := range cases {
		if err := ValidateConfig(tc.cfg); err == nil {
			t.Errorf("%s: expected ValidateConfig error, got nil", tc.name)
		}
	}
}

func TestSaveLoadAndConcurrentApplyUpdate(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")

	cfg := &Config{
		UpstreamDNS: "1.1.1.1:853",
		ListenAddr:  "127.0.0.1:10053",
		Blocklists:  []string{"https://big.oisd.nl/"},
		CustomRules: []string{"||tracker.example.^"},
	}
	if err := SaveConfig(cfgPath, cfg); err != nil {
		t.Fatalf("SaveConfig failed: %v", err)
	}

	info, err := os.Stat(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 permissions, got %o", info.Mode().Perm())
	}

	loaded, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if loaded.CustomRules[0] != "||tracker.example^" {
		t.Fatalf("expected sanitized custom rule, got %q", loaded.CustomRules[0])
	}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, err := loaded.ApplyUpdate("9.9.9.9:853", []string{"https://small.oisd.nl/"}, []string{"||test.example^"})
			if err != nil {
				t.Errorf("ApplyUpdate %d failed: %v", idx, err)
			}
			_ = loaded.Clone()
			_ = loaded.GetBlocklists()
		}(i)
	}
	wg.Wait()
}
