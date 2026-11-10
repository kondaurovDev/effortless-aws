package deploy

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// collectHTMLKeys lists a site's HTML files as bucket keys, skipping the
// error pages.
func collectHTMLKeys(sourceDir string) ([]string, error) {
	var keys []string
	err := filepath.WalkDir(sourceDir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		name := d.Name()
		if !strings.HasSuffix(name, ".html") && !strings.HasSuffix(name, ".htm") {
			return nil
		}
		if name == "404.html" || name == "500.html" {
			return nil
		}
		rel, err := filepath.Rel(sourceDir, path)
		if err != nil {
			return err
		}
		keys = append(keys, filepath.ToSlash(rel))
		return nil
	})
	sort.Strings(keys)
	return keys, err
}

// keysToURLs turns "about/index.html" into "https://site/about/".
func keysToURLs(siteURL string, keys []string) []string {
	base := strings.TrimSuffix(siteURL, "/")
	out := make([]string, 0, len(keys))
	for _, key := range keys {
		path := "/" + key
		path = strings.TrimSuffix(path, "index.html")
		path = strings.TrimSuffix(path, "index.htm")
		out = append(out, base+path)
	}
	return out
}

func generateSitemap(siteURL, sourceDir string) (string, error) {
	keys, err := collectHTMLKeys(sourceDir)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<urlset xmlns=\"http://www.sitemaps.org/schemas/sitemap/0.9\">\n")
	for _, u := range keysToURLs(siteURL, keys) {
		fmt.Fprintf(&b, "  <url>\n    <loc>%s</loc>\n  </url>\n", u)
	}
	b.WriteString("</urlset>\n")
	return b.String(), nil
}

func generateRobots(siteURL, sitemapName string) string {
	return fmt.Sprintf("User-agent: *\nAllow: /\n\nSitemap: %s/%s\n", strings.TrimSuffix(siteURL, "/"), sitemapName)
}
