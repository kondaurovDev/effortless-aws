package cli

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"github.com/kondaurovDev/effortless-aws/internal/aws"
	"github.com/kondaurovDev/effortless-aws/internal/deploy"
	"github.com/kondaurovDev/effortless-aws/internal/discover"
)

// inferHandlerType guesses a handler's type from its tagged resources.
func inferHandlerType(resources []aws.TaggedResource) discover.HandlerType {
	kinds := map[string]bool{}
	site := false
	for _, r := range resources {
		kinds[aws.ResourceTypeFromArn(r.Arn)] = true
		if strings.Contains(r.Arn, "-site") {
			site = true
		}
	}
	switch {
	case kinds["dynamodb"]:
		return discover.Table
	case kinds["ecs"]:
		return discover.Worker
	case kinds["scheduler"]:
		return discover.Cron
	case kinds["cloudfront-distribution"] && site:
		return discover.StaticSite
	case kinds["cloudfront-distribution"]:
		return discover.App
	case kinds["sqs"]:
		return discover.Queue
	case kinds["ses"]:
		return discover.Mailer
	case kinds["s3-bucket"]:
		return discover.Bucket
	case kinds["lambda"]:
		return discover.API
	}
	return ""
}

// primaryResource is the resource that must exist for a handler of the
// type to count as deployed; when it is gone, the rest is stale.
var primaryResource = map[discover.HandlerType]string{
	discover.Table: "lambda", discover.API: "lambda", discover.Cron: "lambda", discover.Queue: "lambda", discover.Bucket: "lambda",
	discover.Mailer: "ses", discover.StaticSite: "cloudfront-distribution", discover.App: "lambda", discover.Worker: "ecs", discover.MCP: "lambda",
}

type cleanupTarget struct {
	name   string
	typ    discover.HandlerType
	reason string
}

type staleResource struct {
	handler string
	typ     discover.HandlerType
	spec    deploy.ResourceSpec
}

type cleanupPlan struct {
	handlers       []cleanupTarget
	staleResources []staleResource
	staleLayers    []aws.LayerVersion
	skipShared     bool
}

func (p *cleanupPlan) total() int {
	n := len(p.staleResources) + len(p.staleLayers)
	for _, h := range p.handlers {
		for _, spec := range deploy.Resources[h.typ] {
			if !(p.skipShared && spec.Shared) {
				n++
			}
		}
	}
	return n
}

var layerVersionRe = regexp.MustCompile(`:(\d+)$`)
var hashRe = regexp.MustCompile(`hash:([a-f0-9]+)`)

// planCleanup decides what to delete for the mode.
func planCleanup(ctx context.Context, clients *aws.Clients, p *projectContext, handler string, stale, all bool) (*cleanupPlan, error) {
	codeTypes := map[string]discover.HandlerType{}
	var codeNames []string
	if len(p.patterns) > 0 {
		files, err := discover.ExpandPatterns(p.dir, p.patterns)
		if err != nil {
			return nil, err
		}
		d, err := discover.Discover(files)
		if err != nil {
			return nil, err
		}
		for _, h := range d.Flatten() {
			codeTypes[h.ExportName] = h.Type
			codeNames = append(codeNames, h.ExportName)
		}
	}
	resources, err := clients.AllResourcesByTags(ctx, p.project, p.stage)
	if err != nil {
		return nil, err
	}
	byHandler := groupByHandler(resources)
	prefix := p.project + "-" + p.stage + "-"
	if schedules, err := clients.ListSchedulesByPrefix(ctx, prefix); err == nil {
		for _, s := range schedules {
			name := strings.TrimPrefix(s.Name, prefix)
			if name != "" {
				byHandler[name] = append(byHandler[name], aws.TaggedResource{Arn: s.Arn, Tags: map[string]string{"effortless:handler": name}})
			}
		}
	}
	names := make([]string, 0, len(byHandler))
	for name := range byHandler {
		names = append(names, name)
	}
	sort.Strings(names)

	plan := &cleanupPlan{skipShared: !all}
	switch {
	case stale:
		if len(p.patterns) == 0 {
			return nil, fmt.Errorf(`no "handlers" patterns in effortless.jsonc`)
		}
		for _, name := range names {
			if internalHandlers[name] {
				continue
			}
			typ := inferHandlerType(byHandler[name])
			if typ == "" {
				continue
			}
			if _, inCode := codeTypes[name]; !inCode {
				plan.handlers = append(plan.handlers, cleanupTarget{name: name, typ: typ, reason: "not in code"})
				continue
			}
			kinds := map[string]bool{}
			for _, r := range byHandler[name] {
				kinds[aws.ResourceTypeFromArn(r.Arn)] = true
			}
			primary := primaryResource[typ]
			if kinds[primary] {
				continue
			}
			for _, spec := range deploy.Resources[typ] {
				if spec.Type != primary && kinds[spec.Type] {
					plan.staleResources = append(plan.staleResources, staleResource{handler: name, typ: typ, spec: spec})
				}
			}
		}
		versions, err := clients.ListLayerVersions(ctx, aws.LayerName(p.project, p.stage))
		if err != nil {
			return nil, err
		}
		used := map[int64]bool{}
		for _, list := range byHandler {
			for _, r := range list {
				if aws.ResourceTypeFromArn(r.Arn) != "lambda" {
					continue
				}
				cfg, err := clients.GetFunctionConfig(ctx, aws.FunctionNameFromArn(r.Arn))
				if err != nil || cfg == nil {
					continue
				}
				for _, l := range cfg.Layers {
					if l.Arn == nil {
						continue
					}
					if m := layerVersionRe.FindStringSubmatch(*l.Arn); m != nil {
						var v int64
						fmt.Sscan(m[1], &v)
						used[v] = true
					}
				}
			}
		}
		for _, v := range versions {
			if !used[v.Version] {
				plan.staleLayers = append(plan.staleLayers, v)
			}
		}
	case handler != "":
		typ, inCode := codeTypes[handler]
		if !inCode {
			list, ok := byHandler[handler]
			if !ok {
				return nil, fmt.Errorf("handler %q not found", handler)
			}
			typ = inferHandlerType(list)
			if typ == "" {
				return nil, fmt.Errorf("cannot determine type for %q", handler)
			}
		}
		plan.handlers = append(plan.handlers, cleanupTarget{name: handler, typ: typ, reason: "targeted"})
	case all:
		seen := map[string]bool{}
		for _, name := range codeNames {
			if internalHandlers[name] {
				continue
			}
			seen[name] = true
			plan.handlers = append(plan.handlers, cleanupTarget{name: name, typ: codeTypes[name], reason: "all"})
		}
		for _, name := range names {
			if seen[name] || internalHandlers[name] {
				continue
			}
			if typ := inferHandlerType(byHandler[name]); typ != "" {
				plan.handlers = append(plan.handlers, cleanupTarget{name: name, typ: typ, reason: "all"})
			}
		}
	}
	return plan, nil
}

// confirm asks a yes/no question on the terminal; no is the default.
func confirm(question string) bool {
	fmt.Fprintf(os.Stderr, "%s [y/N] ", question)
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	answer := strings.ToLower(strings.TrimSpace(line))
	return answer == "y" || answer == "yes"
}

func cleanupCmd() *cobra.Command {
	var flags projectFlags
	var handler string
	var stale, all, yes, dryRun bool
	cmd := &cobra.Command{
		Use:   "cleanup",
		Short: "Delete deployed resources",
		Long: `Deletes the AWS resources of handlers: one handler (--handler), the
stale ones (--stale: handlers no longer in code, leftovers whose main
resource is gone, unused layer versions), or everything (--all). The plan
is shown first; --dry-run stops there, --yes skips the confirmation.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if handler == "" && !stale && !all {
				return fail("specify --stale, --all, or --handler <name>; see eff cleanup --help")
			}
			p, err := resolveProject(&flags)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			clients, err := aws.New(ctx, p.region)
			if err != nil {
				return fail("%v", err)
			}
			plan, err := planCleanup(ctx, clients, p, handler, stale, all)
			if err != nil {
				return fail("%v", err)
			}
			out := cmd.OutOrStdout()
			if plan.total() == 0 {
				fmt.Fprintln(out, "No resources found to delete.")
				return nil
			}
			fmt.Fprintf(out, "\nResources to delete in %s:\n\n", bold(p.project+"/"+p.stage))
			for _, h := range plan.handlers {
				fmt.Fprintf(out, "  %s %s\n", bold(h.name), dim(fmt.Sprintf("(%s — %s)", shortType(h.typ), h.reason)))
			}
			nameCtx := func(h string) deploy.NameCtx { return deploy.NameCtx{Project: p.project, Stage: p.stage, Handler: h} }
			for _, sr := range plan.staleResources {
				fmt.Fprintf(out, "  %s  %s %s\n", dim(sr.handler), cyan(fmt.Sprintf("%-24s", sr.spec.Label)), dim(sr.spec.Name(nameCtx(sr.handler))))
			}
			for _, v := range plan.staleLayers {
				hash := "unknown"
				if m := hashRe.FindStringSubmatch(v.Description); m != nil {
					hash = m[1]
				}
				fmt.Fprintf(out, "  %s %s\n", cyan(fmt.Sprintf("%-24s", "Layer Version")), dim(fmt.Sprintf("v%d (hash: %s)", v.Version, hash)))
			}
			fmt.Fprintf(out, "\nTotal: ~%d resource(s)\n", plan.total())
			if dryRun {
				fmt.Fprintf(out, "\n%s No resources were deleted.\n", yellow("[DRY RUN]"))
				return nil
			}
			if !yes && !confirm(fmt.Sprintf("Delete %d resource(s)?", plan.total())) {
				return nil
			}
			fmt.Fprintln(out, red("\nDeleting resources..."))
			onError := func(label, name string, err error) {
				fmt.Fprintf(cmd.ErrOrStderr(), "  %s %s %s: %v\n", dim("skip"), label, name, err)
			}
			for _, h := range plan.handlers {
				deploy.DeleteHandlerResources(ctx, clients, h.typ, nameCtx(h.name), plan.skipShared, onError)
			}
			for _, sr := range plan.staleResources {
				if err := sr.spec.Delete(ctx, clients, nameCtx(sr.handler)); err != nil {
					onError(sr.spec.Label, sr.spec.Name(nameCtx(sr.handler)), err)
				}
			}
			for _, v := range plan.staleLayers {
				if err := clients.DeleteLayerVersion(ctx, v.LayerName, v.Version); err != nil {
					onError("Layer Version", fmt.Sprintf("v%d", v.Version), err)
				}
			}
			fmt.Fprintln(out, green("\nDone!"))
			return nil
		},
	}
	flags.register(cmd)
	cmd.Flags().StringVarP(&handler, "handler", "H", "", "handler to delete")
	cmd.Flags().BoolVar(&stale, "stale", false, "delete stale resources: handlers not in code, leftovers, unused layer versions")
	cmd.Flags().BoolVar(&all, "all", false, "delete every resource of the stage")
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "skip the confirmation")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "show the plan without deleting")
	return cmd
}
