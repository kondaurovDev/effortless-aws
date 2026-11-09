package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/kondaurovDev/effortless-aws/internal/deploy"
	"github.com/kondaurovDev/effortless-aws/internal/version"
)

// The update check asks GitHub for the latest release once a day and, when
// it is newer than this binary, prints a note after the command.

const releasesURL = "https://api.github.com/repos/kondaurovDev/effortless-aws/releases/latest"
const updateCheckInterval = 24 * time.Hour

type updateCache struct {
	LastCheck     int64  `json:"lastCheck"`
	LatestVersion string `json:"latestVersion"`
}

func updateCachePath() string {
	return filepath.Join(deploy.StateRoot(), "update-check.json")
}

var semverRe = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)`)

func parseVersion(v string) ([3]int, bool) {
	m := semverRe.FindStringSubmatch(v)
	if m == nil {
		return [3]int{}, false
	}
	var out [3]int
	for i := 0; i < 3; i++ {
		out[i], _ = strconv.Atoi(m[i+1])
	}
	return out, true
}

// newerThan says latest is a higher release than current.
func newerThan(current, latest string) bool {
	c, ok1 := parseVersion(current)
	l, ok2 := parseVersion(latest)
	if !ok1 || !ok2 || strings.Contains(current, "-dev") {
		return false
	}
	for i := 0; i < 3; i++ {
		if l[i] != c[i] {
			return l[i] > c[i]
		}
	}
	return false
}

func fetchLatestVersion(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, releasesURL, nil)
	req.Header.Set("Accept", "application/vnd.github+json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return ""
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return ""
	}
	body, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	var release struct {
		TagName string `json:"tag_name"`
	}
	if json.Unmarshal(body, &release) != nil {
		return ""
	}
	return strings.TrimPrefix(release.TagName, "v")
}

// checkForUpdate returns the newer version, or "" — from the cache when it
// is fresh, else from GitHub.
func checkForUpdate(ctx context.Context) string {
	if strings.Contains(version.Version, "-dev") {
		return ""
	}
	var cache updateCache
	if data, err := os.ReadFile(updateCachePath()); err == nil {
		_ = json.Unmarshal(data, &cache)
	}
	latest := cache.LatestVersion
	if time.Since(time.UnixMilli(cache.LastCheck)) > updateCheckInterval {
		if fetched := fetchLatestVersion(ctx); fetched != "" {
			latest = fetched
			if data, err := json.Marshal(updateCache{LastCheck: time.Now().UnixMilli(), LatestVersion: fetched}); err == nil {
				_ = os.MkdirAll(deploy.StateRoot(), 0o755)
				_ = os.WriteFile(updateCachePath(), data, 0o644)
			}
		}
	}
	if latest != "" && newerThan(version.Version, latest) {
		return latest
	}
	return ""
}

func printUpdateNote(w io.Writer, latest string) {
	fmt.Fprintf(w, "\n  Update available: %s → %s\n  brew upgrade effortless-aws, or see https://github.com/kondaurovDev/effortless-aws/releases\n\n",
		dim(version.Version), green(latest))
}
