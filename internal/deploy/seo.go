package deploy

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/kondaurovDev/effortless-aws/internal/aws"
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

// IndexingResult counts a Google Indexing API submission.
type IndexingResult struct {
	Submitted int `json:"submitted"`
	Skipped   int `json:"skipped"`
	Failed    int `json:"failed"`
}

type serviceAccount struct {
	ClientEmail string `json:"client_email"`
	PrivateKey  string `json:"private_key"`
}

// indexedURLsKey tracks what was already submitted, in the site's bucket.
const indexedURLsKey = "_effortless/indexed-urls.json"

func signJWT(sa serviceAccount) (string, error) {
	block, _ := pem.Decode([]byte(sa.PrivateKey))
	if block == nil {
		return "", fmt.Errorf("service account private_key is not PEM")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return "", err
	}
	key, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return "", fmt.Errorf("service account key is not RSA")
	}
	now := time.Now().Unix()
	header, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT"})
	payload, _ := json.Marshal(map[string]any{
		"iss": sa.ClientEmail, "scope": "https://www.googleapis.com/auth/indexing",
		"aud": "https://oauth2.googleapis.com/token", "iat": now, "exp": now + 3600,
	})
	enc := base64.RawURLEncoding
	input := enc.EncodeToString(header) + "." + enc.EncodeToString(payload)
	digest := sha256.Sum256([]byte(input))
	signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		return "", err
	}
	return input + "." + enc.EncodeToString(signature), nil
}

func googleAccessToken(ctx context.Context, sa serviceAccount) (string, error) {
	jwt, err := signJWT(sa)
	if err != nil {
		return "", err
	}
	form := url.Values{"grant_type": {"urn:ietf:params:oauth:grant-type:jwt-bearer"}, "assertion": {jwt}}
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://oauth2.googleapis.com/token", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("failed to get Google access token: %w", err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("failed to get Google access token: %d %s", res.StatusCode, body)
	}
	var token struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(body, &token); err != nil {
		return "", err
	}
	return token.AccessToken, nil
}

func publishURL(ctx context.Context, token, pageURL string) error {
	payload, _ := json.Marshal(map[string]string{"url": pageURL, "type": "URL_UPDATED"})
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://indexing.googleapis.com/v3/urlNotifications:publish", bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(res.Body)
		return fmt.Errorf("%d %s", res.StatusCode, body)
	}
	return nil
}

// submitToGoogleIndexing submits the pages not yet submitted (tracked in
// the bucket), at most 200 per run — the API's daily quota.
func submitToGoogleIndexing(ctx context.Context, clients *aws.Clients, keyPath, projectDir, bucket string, pageURLs []string) (*IndexingResult, error) {
	indexed := map[string]bool{}
	if data, err := clients.GetObject(ctx, bucket, indexedURLsKey); err != nil {
		return nil, err
	} else if data != nil {
		var list []string
		if err := json.Unmarshal(data, &list); err == nil {
			for _, u := range list {
				indexed[u] = true
			}
		}
	}
	current := map[string]bool{}
	var toSubmit []string
	for _, u := range pageURLs {
		current[u] = true
		if !indexed[u] {
			toSubmit = append(toSubmit, u)
		}
	}
	for u := range indexed {
		if !current[u] {
			delete(indexed, u)
		}
	}
	if len(toSubmit) == 0 {
		return &IndexingResult{Skipped: len(pageURLs)}, nil
	}

	if strings.HasPrefix(keyPath, "~/") {
		home, _ := os.UserHomeDir()
		keyPath = filepath.Join(home, keyPath[2:])
	}
	if !filepath.IsAbs(keyPath) {
		keyPath = filepath.Join(projectDir, keyPath)
	}
	raw, err := os.ReadFile(keyPath)
	if err != nil {
		return nil, fmt.Errorf("Google service account key not found: %s", keyPath)
	}
	var sa serviceAccount
	if err := json.Unmarshal(raw, &sa); err != nil || sa.ClientEmail == "" || sa.PrivateKey == "" {
		return nil, fmt.Errorf("invalid service account key: missing client_email or private_key")
	}
	token, err := googleAccessToken(ctx, sa)
	if err != nil {
		return nil, err
	}
	if len(toSubmit) > 200 {
		toSubmit = toSubmit[:200]
	}
	result := &IndexingResult{Skipped: len(pageURLs) - len(toSubmit)}
	for _, u := range toSubmit {
		if err := publishURL(ctx, token, u); err != nil {
			result.Failed++
			continue
		}
		result.Submitted++
		indexed[u] = true
	}
	list := make([]string, 0, len(indexed))
	for u := range indexed {
		list = append(list, u)
	}
	sort.Strings(list)
	saved, _ := json.MarshalIndent(list, "", "  ")
	if err := clients.PutObject(ctx, bucket, indexedURLsKey, saved, "application/json; charset=utf-8", ""); err != nil {
		return nil, err
	}
	return result, nil
}
