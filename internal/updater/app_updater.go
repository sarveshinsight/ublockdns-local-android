package updater

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	GitHubRepo       = "sarveshinsight/ublockdns-local-android"
	GitHubAPI        = "https://api.github.com/repos/" + GitHubRepo + "/releases/latest"
	ReleaseURLPrefix = "https://github.com/" + GitHubRepo + "/releases/download/"
)

// AppUpdate holds information about an available app update.
type AppUpdate struct {
	Available    bool   `json:"available"`
	CurrentVer   string `json:"current_version"`
	LatestVer    string `json:"latest_version"`
	DownloadURL  string `json:"download_url"`
	ReleaseNotes string `json:"release_notes"`
	SizeBytes    int64  `json:"size_bytes"`
	PublishedAt  string `json:"published_at"`
}

type githubRelease struct {
	TagName     string        `json:"tag_name"`
	Name        string        `json:"name"`
	Body        string        `json:"body"`
	HtmlUrl     string        `json:"html_url"`
	PublishedAt string        `json:"published_at"`
	Assets      []githubAsset `json:"assets"`
}

type githubAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
	Size               int64  `json:"size"`
	ContentType        string `json:"content_type"`
}

// IsTrustedReleaseDownloadURL verifies that the initial APK download URL uses HTTPS,
// contains no credentials, query, fragment, non-443 port, or path traversal, and targets
// the official GitHub releases download prefix.
func IsTrustedReleaseDownloadURL(rawURL string) bool {
	return IsTrustedReleaseURL(rawURL, false)
}

// IsTrustedReleaseURL validates APK update URLs, permitting objects.githubusercontent.com
// only on verified HTTPS redirects.
func IsTrustedReleaseURL(rawURL string, isRedirect bool) bool {
	if strings.TrimSpace(rawURL) == "" || strings.ContainsAny(rawURL, "\\\r\n") {
		return false
	}
	u, err := url.Parse(rawURL)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.User != nil {
		return false
	}
	if u.ForceQuery || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	if port := u.Port(); port != "" && port != "443" {
		return false
	}
	for _, seg := range strings.Split(u.Path, "/") {
		if seg == ".." || seg == "." {
			return false
		}
	}
	lowerEscaped := strings.ToLower(u.EscapedPath())
	if strings.Contains(lowerEscaped, "..") || strings.Contains(lowerEscaped, "%2e") {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if host == "github.com" {
		return strings.HasPrefix(u.EscapedPath(), "/"+GitHubRepo+"/releases/download/")
	}
	return isRedirect && (host == "objects.githubusercontent.com" || host == "release-assets.githubusercontent.com")
}

var releaseHTTPClient = NewSafeHTTPClient(15 * time.Second)

// CheckForUpdate checks GitHub Releases for a newer version.
func CheckForUpdate(currentVersion string) (*AppUpdate, error) {
	defer releaseHTTPClient.CloseIdleConnections()

	req, err := http.NewRequest(http.MethodGet, GitHubAPI, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "UblockDNS-Updater/1.0")

	resp, err := releaseHTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch release info: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return &AppUpdate{
			Available:  false,
			CurrentVer: currentVersion,
			LatestVer:  currentVersion,
		}, nil
	}

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub API returned status %d", resp.StatusCode)
	}

	var release githubRelease
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&release); err != nil {
		return nil, fmt.Errorf("failed to decode release: %w", err)
	}

	latestVer := strings.TrimPrefix(release.TagName, "v")
	currentClean := strings.TrimPrefix(currentVersion, "v")

	update := &AppUpdate{
		CurrentVer:   currentClean,
		LatestVer:    latestVer,
		ReleaseNotes: truncateNotes(release.Body, 500),
		PublishedAt:  release.PublishedAt,
	}

	for _, asset := range release.Assets {
		if strings.HasSuffix(strings.ToLower(asset.Name), ".apk") && IsTrustedReleaseURL(asset.BrowserDownloadURL, false) {
			update.DownloadURL = asset.BrowserDownloadURL
			update.SizeBytes = asset.Size
			break
		}
	}

	update.Available = compareVersions(currentClean, latestVer)

	if update.Available {
		log.Printf("AppUpdater: update available %s -> %s", currentClean, latestVer)
	}

	return update, nil
}

// compareVersions returns true if latest > current using semver-like comparison.
func compareVersions(current, latest string) bool {
	currentParts := strings.Split(current, ".")
	latestParts := strings.Split(latest, ".")

	maxLen := len(currentParts)
	if len(latestParts) > maxLen {
		maxLen = len(latestParts)
	}

	for i := 0; i < maxLen; i++ {
		var c, l int
		if i < len(currentParts) {
			_, _ = fmt.Sscanf(currentParts[i], "%d", &c)
		}
		if i < len(latestParts) {
			_, _ = fmt.Sscanf(latestParts[i], "%d", &l)
		}
		if l > c {
			return true
		}
		if l < c {
			return false
		}
	}
	return false
}

func truncateNotes(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "..."
}
