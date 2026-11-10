package deploy

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/kondaurovDev/effortless-aws/internal/aws"
	"github.com/kondaurovDev/effortless-aws/internal/discover"
)

// errorPageKey is where the generated 404 page lives in a site's bucket.
const errorPageKey = "_effortless/404.html"

const errorPageHTML = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>404 — Page not found</title>
<style>
  * { margin: 0; padding: 0; box-sizing: border-box; }
  body {
    font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, Helvetica, Arial, sans-serif;
    display: flex;
    align-items: center;
    justify-content: center;
    min-height: 100vh;
    background: #fff;
    color: #111;
  }
  .c { text-align: center; }
  h1 { font-size: 4rem; font-weight: 200; letter-spacing: 0.1em; }
  hr { width: 40px; border: none; border-top: 1px solid #ccc; margin: 1.5rem auto; }
  p { font-size: 1rem; color: #666; }
  a { display: inline-block; margin-top: 1.5rem; color: #666; font-size: 0.875rem; text-decoration: none; }
  a:hover { color: #111; }
</style>
</head>
<body>
<div class="c">
  <h1>404</h1>
  <hr>
  <p>This page does not exist.</p>
  <a href="javascript:history.back()">&larr; Back</a>
</div>
</body>
</html>`

// runBuild runs a site's build command in the project directory.
func (r *run) runBuild(ctx context.Context, what, command string) error {
	r.report.Log("[%s] building: %s", what, command)
	started := time.Now()
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", command)
	cmd.Dir = r.in.ProjectDir
	if r.in.Verbose {
		cmd.Stdout = os.Stderr
		cmd.Stderr = os.Stderr
	}
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s build failed: %s: %w", what, command, err)
	}
	r.report.Log("[%s] built in %.1fs", what, time.Since(started).Seconds())
	return nil
}

// resolvedRoutes are a site's routes with their origins known.
type resolvedRoutes struct {
	api     []aws.APIRoute
	buckets []aws.BucketOrigin
}

// resolveRoutes maps route targets to Function URL domains and bucket
// origins; apiURLs comes from the first deploy phase.
func (r *run) resolveRoutes(h discover.Handler, apiURLs map[string]string, oacID string) (*resolvedRoutes, error) {
	out := &resolvedRoutes{}
	for _, route := range h.Config.APIRoutes {
		domain, ok := apiURLs[route.HandlerExport]
		if !ok {
			return nil, fmt.Errorf("API route %q references %q which was not found", route.Pattern, route.HandlerExport)
		}
		out.api = append(out.api, aws.APIRoute{Pattern: route.Pattern, OriginDomain: domain})
	}
	for _, route := range h.Config.BucketRoutes {
		bucket, ok := r.resources.buckets[route.BucketExportName]
		if !ok {
			return nil, fmt.Errorf("Bucket route %q references %q which was not found", route.Pattern, route.BucketExportName)
		}
		origin := aws.BucketOrigin{OriginID: "S3-" + bucket, BucketName: bucket, BucketRegion: r.in.Region, OACID: oacID, PathPattern: route.Pattern}
		if route.Access == "private" && r.cfSigning != nil {
			origin.KeyGroupID = r.cfSigning.KeyGroupID
		}
		out.buckets = append(out.buckets, origin)
	}
	return out, nil
}

// deploySite is a static site: build, bucket, OAC, certificate, viewer
// request hook, distribution, files, SEO, invalidation.
func (r *run) deploySite(ctx context.Context, h discover.Handler, apiURLs map[string]string) (*HandlerResult, error) {
	cfg := Config(h.Config.Config)
	if len(h.Config.RoutePatterns) > 0 && len(h.Config.APIRoutes) > 0 && apiURLs == nil {
		return nil, fmt.Errorf("static site %q has routes but no API handler was deployed. Ensure defineApi() handlers are included in the discovery patterns.", h.ExportName)
	}
	if command := cfg.String("build"); command != "" {
		if err := r.runBuild(ctx, h.ExportName, command); err != nil {
			return nil, err
		}
	}
	bucketName := strings.ToLower(r.name(h.ExportName) + "-site")
	if _, err := r.clients.EnsureBucket(ctx, bucketName, r.in.Region, r.tags(h.ExportName)); err != nil {
		return nil, fmt.Errorf("%s: bucket: %w", h.ExportName, err)
	}
	oacID, err := r.clients.EnsureOAC(ctx, r.in.Project+"-"+r.stage+"-oac", "s3")
	if err != nil {
		return nil, fmt.Errorf("%s: oac: %w", h.ExportName, err)
	}

	domain := cfg.Domain(r.stage)
	var aliases []string
	certArn, wwwDomain := "", ""
	if domain != "" {
		cert, err := r.clients.FindCertificate(ctx, domain)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", h.ExportName, err)
		}
		certArn = cert.Arn
		aliases = []string{domain}
		if strings.Count(domain, ".") == 1 {
			www := "www." + domain
			covers := false
			for _, d := range cert.CoveredDomains {
				if d == www || d == "*."+domain {
					covers = true
				}
			}
			if covers {
				aliases = append(aliases, www)
				wwwDomain = www
			} else {
				r.report.Warn("ACM certificate does not cover %s. For SEO, add %s to your ACM certificate in us-east-1 to enable www → non-www redirect.", www, www)
			}
		}
	}

	index := cfg.String("index")
	if index == "" {
		index = "index.html"
	}
	isSPA := cfg.String("errorPage") == index
	fnName := r.in.Project + "-" + r.stage + "-url-rewrite"
	if isSPA || wwwDomain != "" {
		fnName = r.name(h.ExportName) + "-viewer-req"
	}
	viewerFnArn, err := r.clients.EnsureViewerRequestFunction(ctx, fnName, aws.ViewerRequestConfig{SpaFallback: isSPA, RewriteUrls: !isSPA, RedirectWwwDomain: wwwDomain})
	if err != nil {
		return nil, fmt.Errorf("%s: viewer request function: %w", h.ExportName, err)
	}

	errorPagePath := ""
	if !isSPA {
		errorPagePath = "/" + errorPageKey
		if page := cfg.String("errorPage"); page != "" {
			errorPagePath = "/" + page
		}
	}
	routes, err := r.resolveRoutes(h, apiURLs, oacID)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", h.ExportName, err)
	}
	apiCachePolicyID := ""
	if len(routes.api) > 0 {
		if apiCachePolicyID, err = r.clients.EnsureApiCachePolicy(ctx); err != nil {
			return nil, err
		}
	}
	dist, err := r.clients.EnsureDistribution(ctx, r.in.Project, r.stage, aws.DistributionInput{
		Project: r.in.Project, Stage: r.stage, HandlerName: h.ExportName, BucketName: bucketName, BucketRegion: r.in.Region, OACID: oacID, Index: index,
		Tags: r.tags(h.ExportName), URLRewriteFunctionArn: viewerFnArn, Aliases: aliases, ACMCertificateArn: certArn,
		APIRoutes: routes.api, APICachePolicyID: apiCachePolicyID, ErrorPagePath: errorPagePath, BucketOrigins: routes.buckets,
	})
	if err != nil {
		return nil, fmt.Errorf("%s: distribution: %w", h.ExportName, err)
	}
	if err := r.clients.PutBucketPolicyForOAC(ctx, bucketName, dist.Arn); err != nil {
		return nil, err
	}
	for _, bo := range routes.buckets {
		if err := r.clients.PutBucketPolicyForOAC(ctx, bo.BucketName, dist.Arn); err != nil {
			return nil, err
		}
	}

	sourceDir := filepath.Join(r.in.ProjectDir, cfg.String("dir"))
	if _, err := r.clients.SyncFiles(ctx, bucketName, sourceDir); err != nil {
		return nil, fmt.Errorf("%s: sync: %w", h.ExportName, err)
	}
	siteURL := "https://" + dist.DomainName
	if domain != "" {
		siteURL = "https://" + domain
	}
	result := &HandlerResult{ExportName: h.ExportName, Type: h.Type, Status: aws.Updated, URL: siteURL, DistributionDomain: dist.DomainName, DistributionID: dist.ID, BucketName: bucketName}

	if seo := cfg.Map("seo"); seo != nil {
		sitemapName := seo.String("sitemap")
		if sitemapName == "" {
			sitemapName = "sitemap.xml"
		}
		if _, err := os.Stat(filepath.Join(sourceDir, sitemapName)); err != nil {
			sitemap, err := generateSitemap(siteURL, sourceDir)
			if err != nil {
				return nil, err
			}
			if err := r.clients.PutObject(ctx, bucketName, sitemapName, []byte(sitemap), "application/xml; charset=utf-8", ""); err != nil {
				return nil, err
			}
			result.SEOGenerated = append(result.SEOGenerated, sitemapName)
		}
		if err := r.clients.PutObject(ctx, bucketName, "robots.txt", []byte(generateRobots(siteURL, sitemapName)), "text/plain; charset=utf-8", ""); err != nil {
			return nil, err
		}
		result.SEOGenerated = append(result.SEOGenerated, "robots.txt")
	}
	if !isSPA && cfg.String("errorPage") == "" {
		if err := r.clients.PutObject(ctx, bucketName, errorPageKey, []byte(errorPageHTML), "text/html; charset=utf-8", ""); err != nil {
			return nil, err
		}
	}
	if err := r.clients.InvalidateDistribution(ctx, dist.ID); err != nil {
		return nil, err
	}
	return result, nil
}
