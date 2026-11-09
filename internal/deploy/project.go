package deploy

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"golang.org/x/sync/errgroup"

	"github.com/kondaurovDev/effortless-aws/internal/aws"
	"github.com/kondaurovDev/effortless-aws/internal/build"
	"github.com/kondaurovDev/effortless-aws/internal/discover"
)

// Result is a whole deploy.
type Result struct {
	Handlers []*HandlerResult
	Warnings []string
	Layer    *ManifestLayer
}

// ByType groups the results.
func (r *Result) ByType(t discover.HandlerType) []*HandlerResult {
	var out []*HandlerResult
	for _, h := range r.Handlers {
		if h.Type == t {
			out = append(out, h)
		}
	}
	return out
}

// validated is discovery plus the checks that gate a deploy.
type validated struct {
	files     []string
	handlers  []discover.Handler
	all       *discover.Discovered
	resources *resources
	counts    map[discover.HandlerType]int
}

// discoverAndValidate finds the handlers and refuses defaults, duplicates
// and unresolved deps.
func discoverAndValidate(in *Input, stage string) (*validated, error) {
	files, err := discover.ExpandPatterns(in.ProjectDir, in.Patterns)
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("no files match patterns: %s", strings.Join(in.Patterns, ", "))
	}
	all, err := discover.Discover(files)
	if err != nil {
		return nil, err
	}
	var handlers []discover.Handler
	counts := map[discover.HandlerType]int{}
	for _, h := range all.Flatten() {
		if in.NoSites && h.Type == discover.StaticSite {
			continue
		}
		if !in.Only.matches(h) {
			continue
		}
		handlers = append(handlers, h)
		counts[h.Type]++
	}
	if len(all.Flatten()) == 0 {
		return nil, errors.New("no handlers found in matched files")
	}
	if len(handlers) == 0 {
		return nil, errors.New("no handlers match the target")
	}
	if errs := validateHandlerNames(all); len(errs) > 0 {
		return nil, fmt.Errorf("invalid handler names:\n  ✗ %s", strings.Join(errs, "\n  ✗ "))
	}
	res, err := buildResources(all, in.Project, stage)
	if err != nil {
		return nil, err
	}
	if errs := validateDeps(all, res); len(errs) > 0 {
		return nil, fmt.Errorf("unresolved deps:\n  ✗ %s", strings.Join(errs, "\n  ✗ "))
	}
	return &validated{files: files, handlers: handlers, all: all, resources: res, counts: counts}, nil
}

// countsLine is "2 api, 1 table" in the manifest's type order.
func countsLine(counts map[discover.HandlerType]int) string {
	var parts []string
	for _, t := range discover.AllTypes {
		if n := counts[t]; n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, manifestType(string(t))))
		}
	}
	return strings.Join(parts, ", ")
}

// Run deploys the project.
func Run(ctx context.Context, in *Input) (*Result, error) {
	stage := in.Stage
	if stage == "" {
		stage = "dev"
	}
	if in.DryRun {
		return dryRun(ctx, in, stage)
	}
	out := in.out()
	report := newReporter()
	report.Log("[deploy] Starting deploy for %s (region: %s)", in.Project, in.Region)

	v, err := discoverAndValidate(in, stage)
	if err != nil {
		return nil, err
	}
	fmt.Fprintf(out, "\n  %s %s\n", paint(cDim, "Handlers:"), countsLine(v.counts))
	report.Log("[deploy] Discovered %s in %d file(s)", countsLine(v.counts), len(v.files))

	clients, err := aws.New(ctx, in.Region)
	if err != nil {
		return nil, err
	}
	r := &run{in: in, clients: clients, stage: stage, resources: v.resources, report: report}

	if err := r.prepareSecrets(ctx, v, out); err != nil {
		return nil, err
	}

	needsLambda := false
	for _, h := range v.handlers {
		if h.Type != discover.Worker {
			needsLambda = true
		}
	}
	var layer *ManifestLayer
	if needsLambda {
		depsDir := build.FindDepsDir(filepath.Dir(v.files[0]), in.ProjectDir)
		layerResult, err := clients.EnsureLayer(ctx, aws.LayerInput{Project: in.Project, Stage: stage, Region: in.Region, DepsDir: depsDir})
		if err != nil {
			return nil, fmt.Errorf("layer: %w", err)
		}
		if layerResult != nil {
			for _, w := range layerResult.Warnings {
				report.Warn("%s", w)
			}
			if layerResult.LayerVersionArn != "" {
				r.layerArn = layerResult.LayerVersionArn
				r.external = layerResult.External
				layer = &ManifestLayer{Arn: layerResult.LayerVersionArn, Version: layerResult.Version}
				status := paint(cGreen, "created")
				if layerResult.Status == aws.LayerCached {
					status = paint(cDim, "cached")
				}
				fmt.Fprintf(out, "  %s %s %s (%d packages)\n", paint(cDim, "Layer:"), status, paint(cDim, fmt.Sprintf("v%d", layerResult.Version)), len(r.external))
				report.Log("[layer] v%d (%d packages)", layerResult.Version, len(r.external))
			}
		}
	}
	fmt.Fprintln(out)

	if r.cfSigning != nil {
		r.cfDomain = r.resolveCFDomain(ctx, v.handlers)
	}

	r.progress = newProgress(out, v.handlers)
	results, err := r.deployAll(ctx, v)
	r.progress.finish()
	if err != nil {
		fmt.Fprintln(out)
		return nil, err
	}

	hasSites := false
	for _, res := range results {
		if res.Type == discover.StaticSite || res.Type == discover.App {
			hasSites = true
		}
	}
	if hasSites {
		if err := clients.CleanupOrphanedFunctions(ctx, in.Project, stage); err != nil {
			report.Log("[deploy] CloudFront Function cleanup failed (non-fatal): %v", err)
		}
	}

	report.Log("[deploy] Complete: %d handler(s) deployed", len(results))
	if err := writeState(in, stage, results, layer, report); err != nil {
		report.Warn("could not write deploy state: %v", err)
	}
	return &Result{Handlers: results, Warnings: report.Warnings(), Layer: layer}, nil
}

// prepareSecrets checks the handlers' SSM parameters, mints the generated
// ones, lists the rest for the person, and sets up CloudFront signing when
// a site has private bucket routes.
func (r *run) prepareSecrets(ctx context.Context, v *validated, out interface{ Write([]byte) (int, error) }) error {
	required := collectRequiredSecrets(v.all, r.in.Project, r.stage)
	if len(required) > 0 {
		missing, err := missingSecrets(ctx, r.clients, required)
		if err != nil {
			return fmt.Errorf("ssm: %w", err)
		}
		var manual []RequiredSecret
		generated := 0
		for _, m := range missing {
			if m.Generate == "" {
				manual = append(manual, m)
				continue
			}
			value, err := generateSecret(m.Generate)
			if err != nil {
				return fmt.Errorf("%s: %w", m.HandlerName, err)
			}
			if err := r.clients.PutSecureParameter(ctx, m.SSMPath, value, ""); err != nil {
				return fmt.Errorf("ssm %s: %w", m.SSMPath, err)
			}
			generated++
		}
		if generated > 0 {
			fmt.Fprintf(out, "\n  %s Auto-created %d secret(s)\n", paint(cGreen, "✓"), generated)
		}
		if len(manual) > 0 {
			fmt.Fprintf(out, "\n  %s Missing %d SSM parameter(s):\n\n", paint(cYellow, "⚠"), len(manual))
			for _, m := range manual {
				fmt.Fprintf(out, "    %s → %s\n", paint(cDim, m.HandlerName), paint(cYellow, m.SSMPath))
			}
			fmt.Fprintf(out, "\n  Run: %s\n", paint(cCyan, "eff config --stage "+r.stage))
		}
	}

	needsSigning := false
	for _, h := range v.handlers {
		if h.Type != discover.StaticSite {
			continue
		}
		for _, br := range h.Config.BucketRoutes {
			if br.Access == "private" {
				needsSigning = true
			}
		}
	}
	if needsSigning {
		signing, created, err := ensureCFSigning(ctx, r.clients, r.in.Project, r.stage)
		if err != nil {
			return fmt.Errorf("cloudfront signing: %w", err)
		}
		r.cfSigning = signing
		if created {
			fmt.Fprintf(out, "  %s Created CloudFront signing key pair\n", paint(cGreen, "✓"))
		}
	}
	return nil
}

// resolveCFDomain is the domain signed cookies are issued for: the site's
// custom domain, else its distribution's.
func (r *run) resolveCFDomain(ctx context.Context, handlers []discover.Handler) string {
	for _, h := range handlers {
		if h.Type != discover.StaticSite {
			continue
		}
		private := false
		for _, br := range h.Config.BucketRoutes {
			if br.Access == "private" {
				private = true
			}
		}
		if !private {
			continue
		}
		if d := Config(h.Config.Config).Domain(r.stage); d != "" {
			return d
		}
		if dist, err := r.clients.FindDistributionByTags(ctx, r.in.Project, r.stage, h.ExportName); err == nil && dist != nil {
			return dist.DomainName
		}
	}
	return ""
}

// deployAll runs the handlers in parallel. Sites and apps that route to
// APIs or buckets wait for a first phase, since they need the Function URLs.
func (r *run) deployAll(ctx context.Context, v *validated) ([]*HandlerResult, error) {
	var first, second []discover.Handler
	twoPhase := false
	for _, h := range v.handlers {
		if (h.Type == discover.StaticSite || h.Type == discover.App) && (len(h.Config.APIRoutes) > 0 || len(h.Config.BucketRoutes) > 0) {
			twoPhase = true
		}
	}
	for _, h := range v.handlers {
		if twoPhase && (h.Type == discover.StaticSite || h.Type == discover.App) {
			second = append(second, h)
		} else {
			first = append(first, h)
		}
	}

	var mu sync.Mutex
	var results []*HandlerResult
	apiURLs := map[string]string{}
	runPhase := func(handlers []discover.Handler, urls map[string]string) error {
		g, gctx := errgroup.WithContext(ctx)
		g.SetLimit(Concurrency)
		for _, h := range handlers {
			h := h
			g.Go(func() error {
				res, err := r.deployHandler(gctx, h, urls)
				if err != nil {
					return err
				}
				mu.Lock()
				results = append(results, res)
				if res.Type == discover.API || res.Type == discover.MCP {
					apiURLs[res.ExportName] = strings.TrimSuffix(strings.TrimPrefix(res.URL, "https://"), "/")
				}
				mu.Unlock()
				r.progress.complete(res.ExportName, res.Type, res.Status, res.BundleSize)
				return nil
			})
		}
		return g.Wait()
	}
	if err := runPhase(first, nil); err != nil {
		return nil, err
	}
	if len(second) > 0 {
		if err := runPhase(second, apiURLs); err != nil {
			return nil, err
		}
	}
	sort.SliceStable(results, func(i, j int) bool { return results[i].ExportName < results[j].ExportName })
	return results, nil
}

// deployHandler dispatches on the handler type. Sites and apps get the
// API URL map when they run in the second phase; in a single phase they
// have no routes and get nil.
func (r *run) deployHandler(ctx context.Context, h discover.Handler, apiURLs map[string]string) (*HandlerResult, error) {
	switch h.Type {
	case discover.Table:
		return r.deployTable(ctx, h)
	case discover.API, discover.MCP:
		return r.deployAPI(ctx, h)
	case discover.Cron:
		return r.deployCron(ctx, h)
	case discover.Queue:
		return r.deployQueue(ctx, h)
	case discover.Bucket:
		return r.deployBucket(ctx, h)
	case discover.Mailer:
		return r.deployMailer(ctx, h)
	case discover.StaticSite:
		return r.deploySite(ctx, h, apiURLs)
	case discover.App:
		return r.deployApp(ctx, h, apiURLs)
	case discover.Worker:
		return r.deployWorker(ctx, h)
	}
	return nil, fmt.Errorf("%s: unknown handler type %q", h.ExportName, h.Type)
}

// dryRun discovers, validates and bundles; nothing touches AWS.
func dryRun(_ context.Context, in *Input, stage string) (*Result, error) {
	out := in.out()
	report := newReporter()
	report.Log("[dry-run] Starting for %s (stage: %s, region: %s)", in.Project, stage, in.Region)
	v, err := discoverAndValidate(in, stage)
	if err != nil {
		return nil, err
	}
	fmt.Fprintf(out, "\n  %s %s\n", paint(cDim, "Handlers:"), countsLine(v.counts))
	report.Log("[dry-run] Discovered %s in %d file(s)", countsLine(v.counts), len(v.files))

	type row struct {
		name, typ string
		size      int
	}
	// The layer's packages stay external, as in a real deploy, so sizes mean
	// something.
	depsDir := build.FindDepsDir(filepath.Dir(v.files[0]), in.ProjectDir)
	var external []string
	if deps, err := build.ReadProductionDependencies(depsDir); err == nil && len(deps) > 0 {
		external = build.CollectLayerPackages(depsDir, deps).Packages
	}

	var rows []row
	var results []*HandlerResult
	for _, h := range v.handlers {
		def := discover.Handlers[h.Type]
		if def.WrapperFn == "" || (!h.Config.HasHandler && h.Type != discover.StaticSite) || (h.Type == discover.StaticSite) {
			rows = append(rows, row{h.ExportName, manifestType(string(h.Type)), 0})
			report.Log("[dry-run] %s (%s): skipped (no Lambda)", h.ExportName, h.Type)
			continue
		}
		file := h.File
		if !filepath.IsAbs(file) {
			file = filepath.Join(in.ProjectDir, file)
		}
		runtimeDir, err := build.ResolveRuntimeDir(file)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", h.ExportName, err)
		}
		bundled, err := build.Bundle(build.BundleInput{ProjectDir: in.ProjectDir, File: h.File, ExportName: h.ExportName, Type: h.Type, External: external, RuntimeDir: runtimeDir})
		if err != nil {
			return nil, fmt.Errorf("%s: %w", h.ExportName, err)
		}
		rows = append(rows, row{h.ExportName, manifestType(string(h.Type)), len(bundled.Code)})
		report.Bundle(h.ExportName, bundled.Code)
		report.Log("[dry-run] %s (%s): bundled %s", h.ExportName, h.Type, FormatBytes(len(bundled.Code)))
	}
	fmt.Fprintf(out, "\n%s\n", paint(cGreen, fmt.Sprintf("Dry run: %d handler(s) validated", len(rows))))
	for _, r := range rows {
		size := paint(cDim, "no bundle")
		if r.size > 0 {
			size = paint(cDim, FormatBytes(r.size))
		}
		fmt.Fprintf(out, "  %s %s  %s\n", paint(cCyan, fmt.Sprintf("%-9s", "["+r.typ+"]")), paint(cBold, r.name), size)
	}
	report.Log("[dry-run] Complete: %d handler(s) bundled", len(rows))
	if err := writeState(in, stage, results, nil, report); err != nil {
		report.Warn("could not write deploy state: %v", err)
	}
	return &Result{Handlers: results, Warnings: report.Warnings()}, nil
}
