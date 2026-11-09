package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"github.com/kondaurovDev/effortless-aws/internal/deploy"
	"github.com/kondaurovDev/effortless-aws/internal/discover"
)

func deployCmd() *cobra.Command {
	var flags projectFlags
	var noSites, dryRun bool
	cmd := &cobra.Command{
		Use:   "deploy [handler or file]",
		Short: "Deploy the handlers to AWS",
		Long: `Deploys every handler the config's "handlers" patterns find: a Lambda with
its role for each handler function, the table, queue, bucket, schedule or
distribution it declares, deps wired as environment variables and IAM
permissions, secrets checked in SSM, and one dependency layer per stage.

A handler name deploys that handler alone; a file path deploys the handlers
in that file. Discovery still covers the whole project, so deps resolve.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := resolveProject(&flags)
			if err != nil {
				return err
			}
			patterns, err := p.needPatterns()
			if err != nil {
				return err
			}
			in := &deploy.Input{
				ProjectDir: p.dir, Patterns: patterns, Project: p.project, Stage: p.stage, Region: p.region,
				NoSites: noSites, Verbose: flags.verbose, DryRun: dryRun, Out: cmd.OutOrStdout(),
			}
			if len(args) == 1 {
				in.Only, err = targetFilter(p.dir, args[0])
				if err != nil {
					return err
				}
			}
			result, err := deploy.Run(cmd.Context(), in)
			if err != nil {
				return fail("%v", err)
			}
			for _, w := range result.Warnings {
				fmt.Fprintf(cmd.ErrOrStderr(), "\nwarning: %s\n", w)
			}
			if !dryRun {
				printSummary(cmd, result)
			}
			return nil
		},
	}
	flags.register(cmd)
	cmd.Flags().BoolVar(&noSites, "no-sites", false, "skip static sites")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "discover, validate and bundle without deploying")
	return cmd
}

// targetFilter reads a deploy target: a path (has a separator or a .ts/.js
// extension) selects a file, anything else a handler name.
func targetFilter(projectDir, target string) (*deploy.Filter, error) {
	isPath := strings.ContainsAny(target, `/\`) || strings.HasSuffix(target, ".ts") || strings.HasSuffix(target, ".js")
	if !isPath {
		return &deploy.Filter{Name: target}, nil
	}
	path := target
	if !filepath.IsAbs(path) {
		path = filepath.Join(projectDir, path)
	}
	if _, err := os.Stat(path); err != nil {
		return nil, fail("%s: %v", target, err)
	}
	return &deploy.Filter{File: path}, nil
}

func printSummary(cmd *cobra.Command, result *deploy.Result) {
	out := cmd.OutOrStdout()
	fmt.Fprintf(out, "\n%s\n", green(fmt.Sprintf("Deployed %d handler(s):", len(result.Handlers))))
	handlers := append([]*deploy.HandlerResult{}, result.Handlers...)
	sort.SliceStable(handlers, func(i, j int) bool { return handlers[i].ExportName < handlers[j].ExportName })
	for _, h := range handlers {
		tag := cyan(fmt.Sprintf("%-8s", "["+shortType(h.Type)+"]"))
		switch h.Type {
		case discover.API, discover.MCP, discover.App:
			fmt.Fprintf(out, "  %s %s  %s\n", tag, bold(h.ExportName), dim(h.URL))
		case discover.Cron:
			tz := ""
			if h.Timezone != "" {
				tz = " " + dim(h.Timezone)
			}
			fmt.Fprintf(out, "  %s %s  %s%s\n", tag, bold(h.ExportName), dim(h.Schedule), tz)
		case discover.StaticSite:
			line := fmt.Sprintf("  %s %s: %s", tag, bold(h.ExportName), cyan(h.URL))
			if !strings.Contains(h.URL, h.DistributionDomain) {
				line += "  " + dim(h.DistributionDomain)
			}
			var extras []string
			if len(h.SEOGenerated) > 0 {
				extras = append(extras, "seo: "+strings.Join(h.SEOGenerated, ", "))
			}
			if h.Indexing != nil {
				if h.Indexing.Submitted > 0 || h.Indexing.Failed > 0 {
					parts := []string{fmt.Sprintf("%d submitted", h.Indexing.Submitted)}
					if h.Indexing.Failed > 0 {
						parts = append(parts, red(fmt.Sprintf("%d failed", h.Indexing.Failed)))
					}
					extras = append(extras, "indexing: "+strings.Join(parts, ", "))
				} else {
					extras = append(extras, fmt.Sprintf("indexing: all %d pages already indexed", h.Indexing.Skipped))
				}
			}
			if len(extras) > 0 {
				line += "  " + dim(strings.Join(extras, " | "))
			}
			fmt.Fprintln(out, line)
		case discover.Mailer:
			fmt.Fprintf(out, "  %s %s  %s\n", tag, bold(h.ExportName), dim(h.Domain))
			if !h.Verified && len(h.DKIMRecords) > 0 {
				fmt.Fprintf(out, "\n  %s Domain %s is not verified. Add these DNS records:\n\n", yellow("⚠"), cyan(h.Domain))
				for _, rec := range h.DKIMRecords {
					fmt.Fprintf(out, "    %s %s\n    %s     %s\n\n", dim("CNAME"), rec.Name, dim("→"), rec.Value)
				}
			}
		default:
			fmt.Fprintf(out, "  %s %s\n", tag, bold(h.ExportName))
		}
	}
}

func shortType(t discover.HandlerType) string {
	if t == discover.StaticSite {
		return "site"
	}
	return string(t)
}

func wrap(code string) func(string) string {
	return func(s string) string { return "\x1b[" + code + "m" + s + "\x1b[0m" }
}

var (
	bold   = wrap("1")
	dim    = wrap("2")
	red    = wrap("31")
	green  = wrap("32")
	yellow = wrap("33")
	cyan   = wrap("36")
)
