package cli

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/kondaurovDev/effortless-aws/internal/aws"
	"github.com/kondaurovDev/effortless-aws/internal/build"
	"github.com/kondaurovDev/effortless-aws/internal/discover"
)

// internalHandlers are tag values that are not handlers of the project.
var internalHandlers = map[string]bool{"api": true, "platform": true}

// awsHandler is what the tagging API knows about one handler.
type awsHandler struct {
	name            string
	typ             string
	lambdaArn       string
	distributionArn string
}

// groupByHandler buckets tagged resources by their handler tag.
func groupByHandler(resources []aws.TaggedResource) map[string][]aws.TaggedResource {
	out := map[string][]aws.TaggedResource{}
	for _, r := range resources {
		name := r.Handler()
		if name == "" {
			name = "unknown"
		}
		out[name] = append(out[name], r)
	}
	return out
}

// inferTypeFromResources guesses a handler's type from the resource kinds it
// owns, for handlers that are no longer in the code.
func inferTypeFromResources(resources []aws.TaggedResource) string {
	kinds := map[string]bool{}
	for _, r := range resources {
		kinds[aws.ResourceTypeFromArn(r.Arn)] = true
	}
	switch {
	case kinds["dynamodb"]:
		return "dynamodb"
	case kinds["cloudfront-distribution"]:
		return "s3-bucket"
	case kinds["sqs"]:
		return "sqs"
	case kinds["ses"]:
		return "ses"
	case kinds["ecs"]:
		return "ecs"
	case kinds["scheduler"]:
		return "scheduler"
	case kinds["lambda"]:
		return "lambda"
	}
	return "unknown"
}

func awsHandlers(resources []aws.TaggedResource) []awsHandler {
	var out []awsHandler
	grouped := groupByHandler(resources)
	names := make([]string, 0, len(grouped))
	for name := range grouped {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if internalHandlers[name] {
			continue
		}
		h := awsHandler{name: name, typ: inferTypeFromResources(grouped[name])}
		for _, r := range grouped[name] {
			switch aws.ResourceTypeFromArn(r.Arn) {
			case "lambda":
				h.lambdaArn = r.Arn
			case "cloudfront-distribution":
				h.distributionArn = r.Arn
			}
		}
		out = append(out, h)
	}
	return out
}

var typeLabels = map[string]string{"dynamodb": "table", "sqs": "queue", "s3-bucket": "site", "lambda-layer": "layer", "staticSite": "site"}

func typeLabel(t string) string {
	if l, ok := typeLabels[t]; ok {
		return l
	}
	return t
}

func relativeTime(t time.Time) string {
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	case d < 7*24*time.Hour:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	}
	return t.Format("Jan 2")
}

// dlqName is the dead-letter queue a handler type provisions, or "".
func dlqName(typ, project, stage, name string) string {
	std := aws.StdName(project, stage, name)
	switch typ {
	case "table", "dynamodb":
		return std + "-dlq"
	case "queue", "sqs":
		return std + "-dlq.fifo"
	}
	return ""
}

type statusEntry struct {
	status  string
	name    string
	typ     string
	details string
	domain  string
	custom  string
	dlq     int
}

// handlerDetails reads a deployed handler's Lambda config, distribution and
// DLQ depth.
func handlerDetails(ctx context.Context, clients *aws.Clients, p *projectContext, h awsHandler, typ string, entry *statusEntry) {
	if h.lambdaArn != "" {
		if cfg, err := clients.GetFunctionConfig(ctx, aws.FunctionNameFromArn(h.lambdaArn)); err == nil && cfg != nil {
			var parts []string
			if cfg.LastModified != nil {
				if t, err := time.Parse("2006-01-02T15:04:05.000-0700", *cfg.LastModified); err == nil {
					parts = append(parts, relativeTime(t))
				}
			}
			if cfg.MemorySize != nil {
				parts = append(parts, fmt.Sprintf("%dMB", *cfg.MemorySize))
			}
			if cfg.Timeout != nil {
				parts = append(parts, fmt.Sprintf("%ds", *cfg.Timeout))
			}
			entry.details = strings.Join(parts, "  ")
		}
	}
	if h.distributionArn != "" {
		if info := clients.GetDistributionInfo(ctx, h.distributionArn); info != nil {
			entry.domain, entry.custom = info.Domain, info.CustomDomain
		}
	}
	if dlq := dlqName(typ, p.project, p.stage, h.name); dlq != "" {
		if n, err := clients.QueueMessageCount(ctx, dlq); err == nil && n > 0 {
			entry.dlq = n
		}
	}
}

func statusCmd() *cobra.Command {
	var flags projectFlags
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Compare the handlers in code with what is deployed",
		Long:  "Lists each handler as new (in code only), deployed (in both) or stale (in AWS only), with the Lambda's last update, memory, timeout and any messages waiting in its dead-letter queue.",
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := resolveProject(&flags)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			var code []discover.Handler
			var files []string
			if len(p.patterns) > 0 {
				files, err = discover.ExpandPatterns(p.dir, p.patterns)
				if err != nil {
					return fail("%v", err)
				}
				d, err := discover.Discover(files)
				if err != nil {
					return fail("%v", err)
				}
				code = d.Flatten()
			}
			clients, err := aws.New(ctx, p.region)
			if err != nil {
				return fail("%v", err)
			}
			resources, err := clients.AllResourcesByTags(ctx, p.project, p.stage)
			if err != nil {
				return fail("%v", err)
			}
			inAWS := map[string]awsHandler{}
			for _, h := range awsHandlers(resources) {
				inAWS[h.name] = h
			}

			var entries []statusEntry
			inCode := map[string]bool{}
			for _, h := range code {
				inCode[h.ExportName] = true
				entry := statusEntry{name: h.ExportName, typ: string(h.Type), status: "new"}
				if a, ok := inAWS[h.ExportName]; ok {
					entry.status = "deployed"
					handlerDetails(ctx, clients, p, a, string(h.Type), &entry)
				}
				entries = append(entries, entry)
			}
			for _, h := range awsHandlers(resources) {
				if inCode[h.name] {
					continue
				}
				entry := statusEntry{name: h.name, typ: h.typ, status: "stale"}
				handlerDetails(ctx, clients, p, h, h.typ, &entry)
				entries = append(entries, entry)
			}
			order := map[string]int{"new": 0, "deployed": 1, "stale": 2}
			sort.SliceStable(entries, func(i, j int) bool { return order[entries[i].status] < order[entries[j].status] })

			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "\nStatus for %s:\n\n", bold(p.project+"/"+p.stage))
			if len(entries) == 0 {
				fmt.Fprintln(out, "No handlers found in code or AWS.")
				return nil
			}
			counts := map[string]int{}
			for _, e := range entries {
				counts[e.status]++
				colored := map[string]func(string) string{"new": yellow, "deployed": green, "stale": red}[e.status]
				parts := []string{colored(fmt.Sprintf("%-10s", e.status)), cyan(fmt.Sprintf("%-8s", "["+typeLabel(e.typ)+"]")), bold(e.name)}
				if e.custom != "" {
					parts = append(parts, cyan(e.custom))
				}
				if e.domain != "" {
					parts = append(parts, dim(e.domain))
				}
				if e.details != "" {
					parts = append(parts, dim(e.details))
				}
				if e.dlq > 0 {
					parts = append(parts, red(fmt.Sprintf("⚠ %d in DLQ", e.dlq)))
				}
				fmt.Fprintf(out, "  %s\n", strings.Join(parts, "  "))
			}
			var summary []string
			if counts["new"] > 0 {
				summary = append(summary, yellow(fmt.Sprintf("%d new", counts["new"])))
			}
			if counts["deployed"] > 0 {
				summary = append(summary, green(fmt.Sprintf("%d deployed", counts["deployed"])))
			}
			if counts["stale"] > 0 {
				summary = append(summary, red(fmt.Sprintf("%d stale", counts["stale"])))
			}
			fmt.Fprintf(out, "\nTotal: %s\n", strings.Join(summary, ", "))

			depsDir := p.dir
			if len(files) > 0 {
				depsDir = build.FindDepsDir(filepath.Dir(files[0]), p.dir)
			}
			if warnings := build.CheckDependencyWarnings(depsDir); len(warnings) > 0 {
				fmt.Fprintln(out)
				for _, w := range warnings {
					fmt.Fprintln(out, yellow("  ⚠ "+w))
				}
			}
			return nil
		},
	}
	flags.register(cmd)
	return cmd
}
