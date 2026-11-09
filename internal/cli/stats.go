package cli

import (
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/spf13/cobra"

	"github.com/kondaurovDev/effortless-aws/internal/aws"
	"github.com/kondaurovDev/effortless-aws/internal/discover"
)

// Lambda pricing (us-east-1, arm64), for the estimate.
const (
	pricePerGBSecond = 0.0000133334
	pricePerRequest  = 0.0000002
)

var nonLambdaTypes = map[discover.HandlerType]bool{discover.Worker: true, discover.StaticSite: true, discover.App: true, discover.Mailer: true}

func formatMs(ms float64) string {
	switch {
	case ms < 1:
		return "<1ms"
	case ms < 1000:
		return fmt.Sprintf("%dms", int(math.Round(ms)))
	}
	return fmt.Sprintf("%.1fs", ms/1000)
}

func formatCount(n float64) string {
	s := strconv.FormatInt(int64(n), 10)
	var out []byte
	for i, c := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			out = append(out, ',')
		}
		out = append(out, byte(c))
	}
	return string(out)
}

func formatPct(n float64) string { return fmt.Sprintf("%.1f%%", n) }

func sum(values []float64) float64 {
	total := 0.0
	for _, v := range values {
		total += v
	}
	return total
}

func maxOf(values []float64) float64 {
	m := 0.0
	for _, v := range values {
		if v > m {
			m = v
		}
	}
	return m
}

func avg(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	return sum(values) / float64(len(values))
}

func statsCmd() *cobra.Command {
	var flags projectFlags
	var since string
	cmd := &cobra.Command{
		Use:   "stats <handler>",
		Short: "Show a Lambda handler's invocations, duration, cold starts, memory and cost",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := resolveProject(&flags)
			if err != nil {
				return err
			}
			h, available, err := findHandler(p, args[0])
			if err != nil {
				return err
			}
			if h == nil {
				return notFound(cmd, args[0], available)
			}
			if nonLambdaTypes[h.Type] {
				return fail("%q is a %s handler. Stats are only supported for Lambda handlers (api, table, queue, bucket, cron, mcp).", h.ExportName, shortType(h.Type))
			}
			ctx := cmd.Context()
			clients, err := aws.New(ctx, p.region)
			if err != nil {
				return fail("%v", err)
			}
			functionName := aws.StdName(p.project, p.stage, h.ExportName)
			end := time.Now()
			start := end.Add(-parseSince(since))

			q := func(id, metric, stat string) aws.MetricQuery {
				return aws.MetricQuery{ID: id, MetricName: metric, Stat: stat}
			}
			metrics, err := clients.LambdaMetrics(ctx, functionName, start, end, []aws.MetricQuery{
				q("invocations", "Invocations", "Sum"), q("errors", "Errors", "Sum"), q("throttles", "Throttles", "Sum"),
				q("p50", "Duration", "p50"), q("p95", "Duration", "p95"), q("p99", "Duration", "p99"), q("duration_max", "Duration", "Maximum"),
				q("concurrency_max", "ConcurrentExecutions", "Maximum"), q("concurrency_avg", "ConcurrentExecutions", "Average"),
			})
			if err != nil {
				return fail("%v", err)
			}
			cfg, _ := clients.GetFunctionConfig(ctx, functionName)
			insights, _ := clients.InsightsQuery(ctx, "/aws/lambda/"+functionName,
				"filter @type = \"REPORT\"\n| stats count() as total,\n  count(@initDuration) as coldStarts,\n  avg(@initDuration) as avgInit,\n  max(@maxMemoryUsed) as peakMemory", start, end)

			invocations := sum(metrics["invocations"])
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "\nStats for %s %s:\n\n", bold(h.ExportName), dim("(last "+since+")"))
			if invocations == 0 {
				fmt.Fprintln(out, "  No invocations found. Try --since 7d for a longer time range.")
				return nil
			}
			errorsN := sum(metrics["errors"])
			throttles := sum(metrics["throttles"])
			errorsStr := formatCount(errorsN)
			if errorsN > 0 {
				errorsStr = red(fmt.Sprintf("%s (%s)", formatCount(errorsN), formatPct(errorsN/invocations*100)))
			}
			throttlesStr := formatCount(throttles)
			if throttles > 0 {
				throttlesStr = yellow(throttlesStr)
			}
			fmt.Fprintf(out, "  Invocations   %s\n  Errors        %s\n  Throttles     %s\n\n", formatCount(invocations), errorsStr, throttlesStr)

			p50, p95, p99, dmax := avg(metrics["p50"]), avg(metrics["p95"]), avg(metrics["p99"]), maxOf(metrics["duration_max"])
			timeout := 0
			memory := 0
			if cfg != nil {
				if cfg.Timeout != nil {
					timeout = int(*cfg.Timeout)
				}
				if cfg.MemorySize != nil {
					memory = int(*cfg.MemorySize)
				}
			}
			line := fmt.Sprintf("  Duration      p50: %s  p95: %s  p99: %s", formatMs(p50), formatMs(p95), formatMs(p99))
			if dmax > 0 {
				maxStr := "max: " + formatMs(dmax)
				if timeout > 0 && dmax > float64(timeout)*1000*0.8 {
					maxStr = red(fmt.Sprintf("max: %s (timeout: %ds)", formatMs(dmax), timeout))
				}
				line += "  " + maxStr
			}
			fmt.Fprintln(out, line)

			insightsTotal, coldStarts, avgInit, peakMemory := 0.0, 0.0, 0.0, 0.0
			if insights != nil {
				insightsTotal, _ = strconv.ParseFloat(insights["total"], 64)
				coldStarts, _ = strconv.ParseFloat(insights["coldStarts"], 64)
				avgInit, _ = strconv.ParseFloat(insights["avgInit"], 64)
				peak, _ := strconv.ParseFloat(insights["peakMemory"], 64)
				peakMemory = math.Round(peak / (1024 * 1024))
			}
			totalForRate := insightsTotal
			if totalForRate == 0 {
				totalForRate = invocations
			}
			coldStr := "0"
			if coldStarts > 0 {
				coldStr = fmt.Sprintf("%s (%s)  avg init: %s", formatCount(coldStarts), formatPct(coldStarts/totalForRate*100), formatMs(avgInit))
			}
			fmt.Fprintf(out, "  Cold starts   %s\n", coldStr)
			if memory > 0 {
				memStr := fmt.Sprintf("%d MB configured", memory)
				if peakMemory > 0 {
					pct := peakMemory / float64(memory) * 100
					memStr = fmt.Sprintf("%d MB configured, peak %d MB (%s)", memory, int(peakMemory), formatPct(pct))
					if pct > 85 {
						memStr = yellow(memStr)
					}
				}
				fmt.Fprintf(out, "  Memory        %s\n", memStr)
			}
			if peak := maxOf(metrics["concurrency_max"]); peak > 0 {
				fmt.Fprintf(out, "  Concurrency   peak: %d  avg: %.1f\n", int(math.Round(peak)), avg(metrics["concurrency_avg"]))
			}
			if memory > 0 {
				gbSeconds := float64(memory) / 1024 * (p50 / 1000) * invocations
				cost := gbSeconds*pricePerGBSecond + invocations*pricePerRequest
				costStr := fmt.Sprintf("$%.2f", cost)
				if cost < 0.005 {
					costStr = "<$0.01"
				}
				fmt.Fprintf(out, "  Cost          ~%s %s\n", costStr, dim("(excl. free tier)"))
			}
			fmt.Fprintln(out)
			return nil
		},
	}
	flags.register(cmd)
	cmd.Flags().StringVar(&since, "since", "24h", "how far back to query (1h, 24h, 7d)")
	return cmd
}
