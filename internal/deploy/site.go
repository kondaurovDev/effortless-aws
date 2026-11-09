package deploy

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	ltypes "github.com/aws/aws-sdk-go-v2/service/lambda/types"

	"github.com/kondaurovDev/effortless-aws/internal/aws"
	"github.com/kondaurovDev/effortless-aws/internal/build"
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

// runBuild runs a site's or app's build command in the project directory.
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

// resolvedRoutes are a site's or app's routes with their origins known.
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

// deployMiddleware is a site's middleware as Lambda@Edge in us-east-1.
func (r *run) deployMiddleware(ctx context.Context, h discover.Handler) (string, error) {
	name := h.ExportName + "-middleware"
	roleArn, err := r.clients.EnsureEdgeRole(ctx, r.in.Project, r.stage, name, r.tags(h.ExportName))
	if err != nil {
		return "", err
	}
	runtimeDir, err := build.ResolveRuntimeDir(r.absFile(h.File))
	if err != nil {
		return "", err
	}
	code, err := build.BundleMiddleware(r.in.ProjectDir, h.File, runtimeDir)
	if err != nil {
		return "", err
	}
	if kb := len(code) / 1024; kb > 50 {
		r.report.Warn("[middleware] Bundle size is %dKB (expected <50KB). Middleware may be pulling in unrelated dependencies via barrel imports. Use direct file imports instead (e.g. import { Auth } from \"./core/auth\" instead of \"./core\").", kb)
	}
	zipped, err := build.Zip(code, "", nil)
	if err != nil {
		return "", err
	}
	if _, err := r.clients.EnsureLambda(ctx, aws.LambdaConfig{
		Project: r.in.Project, Stage: r.stage, Name: name, RoleArn: roleArn, Code: zipped, Memory: 128, Timeout: 5,
		Architecture: ltypes.ArchitectureX8664, Tags: r.tags(h.ExportName), Edge: true,
	}); err != nil {
		return "", err
	}
	functionName := r.name(name)
	if err := r.clients.EnsureEdgePermission(ctx, functionName); err != nil {
		return "", err
	}
	return r.clients.PublishVersion(ctx, functionName, true)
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
	viewerFnArn, edgeArn := "", ""
	if h.Config.HasHandler {
		edgeArn, err = r.deployMiddleware(ctx, h)
		if err != nil {
			return nil, fmt.Errorf("%s: middleware: %w", h.ExportName, err)
		}
	} else if isSPA || !isSPA || wwwDomain != "" {
		fnName := r.in.Project + "-" + r.stage + "-url-rewrite"
		if isSPA || wwwDomain != "" {
			fnName = r.name(h.ExportName) + "-viewer-req"
		}
		viewerFnArn, err = r.clients.EnsureViewerRequestFunction(ctx, fnName, aws.ViewerRequestConfig{SpaFallback: isSPA, RewriteUrls: !isSPA, RedirectWwwDomain: wwwDomain})
		if err != nil {
			return nil, fmt.Errorf("%s: viewer request function: %w", h.ExportName, err)
		}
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
		Tags: r.tags(h.ExportName), URLRewriteFunctionArn: viewerFnArn, LambdaEdgeArn: edgeArn, Aliases: aliases, ACMCertificateArn: certArn,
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
		if keyPath := seo.String("googleIndexing"); keyPath != "" {
			keys, err := collectHTMLKeys(sourceDir)
			if err != nil {
				return nil, err
			}
			indexing, err := submitToGoogleIndexing(ctx, r.clients, keyPath, r.in.ProjectDir, bucketName, keysToURLs(siteURL, keys))
			if err != nil {
				return nil, err
			}
			result.Indexing = indexing
		}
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

// deployApp is an SSR app: build, server zip as a Lambda behind a Function
// URL, assets bucket, distribution routing asset patterns to S3.
func (r *run) deployApp(ctx context.Context, h discover.Handler, apiURLs map[string]string) (*HandlerResult, error) {
	cfg := Config(h.Config.Config)
	if len(h.Config.RoutePatterns) > 0 && apiURLs == nil {
		return nil, fmt.Errorf("app %q has routes but no API handler was deployed. Ensure defineApi() handlers are included in the discovery patterns.", h.ExportName)
	}
	if command := cfg.String("build"); command != "" {
		if err := r.runBuild(ctx, h.ExportName, command); err != nil {
			return nil, err
		}
	}
	code, err := build.ZipDirectory(filepath.Join(r.in.ProjectDir, cfg.String("server")))
	if err != nil {
		return nil, fmt.Errorf("%s: server dir: %w", h.ExportName, err)
	}
	options, err := cfg.Lambda()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", h.ExportName, err)
	}
	roleArn, err := r.clients.EnsureRole(ctx, r.in.Project, r.stage, h.ExportName, options.Permissions, r.tags(h.ExportName))
	if err != nil {
		return nil, err
	}
	memory := options.Memory
	if memory == 0 {
		memory = 1024
	}
	timeout := options.Timeout
	if timeout == 0 {
		timeout = 30
	}
	fn, err := r.clients.EnsureLambda(ctx, aws.LambdaConfig{
		Project: r.in.Project, Stage: r.stage, Name: h.ExportName, RoleArn: roleArn, Code: code, Memory: memory, Timeout: timeout,
		Tags: r.tags(h.ExportName), Environment: map[string]string{"EFF_PROJECT": r.in.Project, "EFF_STAGE": r.stage, "EFF_HANDLER": h.ExportName},
	})
	if err != nil {
		return nil, fmt.Errorf("%s: lambda: %w", h.ExportName, err)
	}
	lambdaName := r.name(h.ExportName)
	url, err := r.clients.EnsureFunctionURL(ctx, lambdaName, "")
	if err != nil {
		return nil, err
	}
	lambdaOrigin := strings.TrimSuffix(strings.TrimPrefix(url, "https://"), "/")

	bucketName := strings.ToLower(lambdaName + "-assets")
	if _, err := r.clients.EnsureBucket(ctx, bucketName, r.in.Region, r.tags(h.ExportName)); err != nil {
		return nil, err
	}
	oacID, err := r.clients.EnsureOAC(ctx, r.in.Project+"-"+r.stage+"-oac", "s3")
	if err != nil {
		return nil, err
	}
	assetsDir := filepath.Join(r.in.ProjectDir, cfg.String("assets"))
	patterns, err := build.DetectAssetPatterns(assetsDir)
	if err != nil {
		return nil, err
	}
	domain := cfg.Domain(r.stage)
	var aliases []string
	certArn := ""
	if domain != "" {
		cert, err := r.clients.FindCertificate(ctx, domain)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", h.ExportName, err)
		}
		certArn = cert.Arn
		aliases = []string{domain}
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
	dist, err := r.clients.EnsureSsrDistribution(ctx, r.in.Project, r.stage, aws.SsrDistributionInput{
		Project: r.in.Project, Stage: r.stage, HandlerName: h.ExportName, BucketName: bucketName, BucketRegion: r.in.Region, S3OACID: oacID,
		LambdaOriginDomain: lambdaOrigin, AssetPatterns: patterns, Tags: r.tags(h.ExportName), Aliases: aliases, ACMCertificateArn: certArn,
		APIRoutes: routes.api, APICachePolicyID: apiCachePolicyID,
	})
	if err != nil {
		return nil, fmt.Errorf("%s: distribution: %w", h.ExportName, err)
	}
	if err := r.clients.AddFunctionURLPublicAccess(ctx, lambdaName); err != nil {
		return nil, err
	}
	if err := r.clients.PutBucketPolicyForOAC(ctx, bucketName, dist.Arn); err != nil {
		return nil, err
	}
	if _, err := r.clients.SyncFiles(ctx, bucketName, assetsDir); err != nil {
		return nil, fmt.Errorf("%s: assets: %w", h.ExportName, err)
	}
	if err := r.clients.InvalidateDistribution(ctx, dist.ID); err != nil {
		return nil, err
	}
	appURL := "https://" + dist.DomainName
	if domain != "" {
		appURL = "https://" + domain
	}
	return &HandlerResult{ExportName: h.ExportName, Type: h.Type, Status: fn.Status, URL: appURL, FunctionArn: fn.FunctionArn, DistributionDomain: dist.DomainName, DistributionID: dist.ID, BucketName: bucketName}, nil
}
