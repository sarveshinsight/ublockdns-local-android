package updater

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestValidateSafeURLSSRFRejections(t *testing.T) {
	rejected := []string{
		"",
		"http://example.com/list.txt",
		"file:///etc/passwd",
		"ftp://example.com/list.txt",
		"https://user:pass@example.com/list.txt",
		"https://localhost/list.txt",
		"https://sub.localhost/list.txt",
		"https://router.local/list.txt",
		"https://metadata.internal/list.txt",
		"https://127.0.0.1/list.txt",
		"https://10.0.0.1/list.txt",
		"https://172.16.5.4/list.txt",
		"https://192.168.1.1/list.txt",
		"https://169.254.169.254/latest/meta-data/",
		"https://100.64.0.1/list.txt",
		"https://0.0.0.0/list.txt",
		"https://[::1]/list.txt",
		"https://[fe80::1]/list.txt",
		"https://[fd00::1]/list.txt",
		"https://[::ffff:127.0.0.1]/list.txt",
	}

	for _, u := range rejected {
		if err := ValidateSafeURL(u); err == nil {
			t.Errorf("expected ValidateSafeURL(%q) to fail, but it passed", u)
		}
	}

	allowed := []string{
		"https://raw.githubusercontent.com/hagezi/dns-blocklists/main/adblock/multi.txt",
		"https://big.oisd.nl/",
		"https://1.1.1.1/list.txt",
	}
	for _, u := range allowed {
		if err := ValidateSafeURL(u); err != nil {
			t.Errorf("expected ValidateSafeURL(%q) to pass, got error: %v", u, err)
		}
	}
}

func TestSafeHTTPClientBlocksPrivateRedirectAndSizeLimit(t *testing.T) {
	client := NewSafeHTTPClient(5 * time.Second)

	// Dialing localhost directly through safe client must be blocked
	if err := DownloadBlocklist(context.Background(), client, "https://127.0.0.1:8443/list.txt", filepath.Join(t.TempDir(), "a.txt"), MaxBlocklistBytes); err == nil {
		t.Fatalf("expected SSRF block for 127.0.0.1")
	}

	// Simulate redirect to private IP / http:// using CheckRedirect from NewSafeHTTPClient
	redirectTransport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusFound,
			Header:     http.Header{"Location": []string{"http://169.254.169.254/latest/meta-data/"}},
			Body:       io.NopCloser(strings.NewReader("")),
			Request:    req,
		}, nil
	})
	redirectClient := &http.Client{
		Transport:     redirectTransport,
		CheckRedirect: client.CheckRedirect,
	}
	err := DownloadBlocklist(context.Background(), redirectClient, "https://example.com/list.txt", filepath.Join(t.TempDir(), "redir.txt"), MaxBlocklistBytes)
	if err == nil || !strings.Contains(err.Error(), "redirect") {
		t.Fatalf("expected redirect SSRF rejection, got: %v", err)
	}

	// Enforce maxBytes download limit without leaving partial target file
	oversizeClient := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode:    http.StatusOK,
				ContentLength: -1,
				Body:          io.NopCloser(strings.NewReader(strings.Repeat("a", 2048))),
				Request:       req,
			}, nil
		}),
		CheckRedirect: client.CheckRedirect,
	}
	dest := filepath.Join(t.TempDir(), "oversize.txt")
	err = DownloadBlocklist(context.Background(), oversizeClient, "https://example.com/list.txt", dest, 1024)
	if err == nil || !strings.Contains(err.Error(), "exceeded") {
		t.Fatalf("expected size limit error, got: %v", err)
	}
	if _, statErr := os.Stat(dest); !os.IsNotExist(statErr) {
		t.Fatalf("expected oversized download not to leave destination file %s", dest)
	}
}

func TestIsTrustedReleaseDownloadURL(t *testing.T) {
	if !IsTrustedReleaseDownloadURL("https://github.com/sarveshinsight/ublockdns-local-android/releases/download/v1.0.1/ublockdns-1.0.1.apk") {
		t.Fatalf("expected official release URL to be trusted")
	}
	// objects.githubusercontent.com is allowed ONLY on redirect (isRedirect == true)
	redirectAsset := "https://objects.githubusercontent.com/github-production-release-asset-123/app.apk"
	if IsTrustedReleaseDownloadURL(redirectAsset) {
		t.Fatalf("expected direct objects.githubusercontent.com URL to be rejected when not redirecting")
	}
	if !IsTrustedReleaseURL(redirectAsset, true) {
		t.Fatalf("expected objects.githubusercontent.com asset URL to be trusted on redirect")
	}
	badURLs := []string{
		"http://github.com/sarveshinsight/ublockdns-local-android/releases/download/v1.0.1/app.apk",
		"https://github.com/attacker/evil/releases/download/v1.0/app.apk",
		"https://github.com/sarveshinsight/ublockdns-local-android/releases/download/v1.0/../../evil.apk",
		"https://github.com/sarveshinsight/ublockdns-local-android/releases/download/v1.0/%2e%2e/evil.apk",
		"https://github.com/sarveshinsight/ublockdns-local-android/releases/download/v1.0/app.apk?foo=bar",
		"https://github.com/sarveshinsight/ublockdns-local-android/releases/download/v1.0/app.apk#frag",
		"https://github.com:8443/sarveshinsight/ublockdns-local-android/releases/download/v1.0/app.apk",
		"https://user@github.com/sarveshinsight/ublockdns-local-android/releases/download/v1.0/app.apk",
		"https://evil.com/app.apk",
	}
	for _, u := range badURLs {
		if IsTrustedReleaseDownloadURL(u) || IsTrustedReleaseURL(u, true) {
			t.Errorf("expected %q to be rejected", u)
		}
	}
}
