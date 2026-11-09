package cli

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/kondaurovDev/effortless-aws/internal/aws"
	"github.com/kondaurovDev/effortless-aws/internal/discover"
)

var sinceRe = regexp.MustCompile(`^(\d+)(s|m|h|d)$`)

// parseSince reads "5m", "1h", "30s", "7d"; anything else is 5 minutes.
func parseSince(s string) time.Duration {
	m := sinceRe.FindStringSubmatch(s)
	if m == nil {
		return 5 * time.Minute
	}
	n, _ := strconv.Atoi(m[1])
	switch m[2] {
	case "s":
		return time.Duration(n) * time.Second
	case "h":
		return time.Duration(n) * time.Hour
	case "d":
		return time.Duration(n) * 24 * time.Hour
	}
	return time.Duration(n) * time.Minute
}

var lambdaPrefixRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T[\d:.]+Z\t[a-f0-9-]+\t(\w+)\t`)

// formatLogMessage strips Lambda's timestamp/request-id prefix, colours the
// level, and drops the START/END/REPORT lines.
func formatLogMessage(message string) string {
	msg := strings.TrimSuffix(message, "\n")
	if m := lambdaPrefixRe.FindStringSubmatch(msg); m != nil {
		level := m[1]
		msg = msg[len(m[0]):]
		if level != "INFO" {
			tag := "[" + level + "]"
			switch level {
			case "ERROR":
				tag = red(tag)
			case "WARN":
				tag = yellow(tag)
			case "DEBUG":
				tag = dim(tag)
			}
			msg = tag + " " + msg
		}
	}
	for _, prefix := range []string{"START RequestId:", "END RequestId:", "REPORT RequestId:"} {
		if strings.HasPrefix(msg, prefix) {
			return ""
		}
	}
	return msg
}

// findHandler locates a handler by name in the project's code.
func findHandler(p *projectContext, name string) (*discover.Handler, []string, error) {
	patterns, err := p.needPatterns()
	if err != nil {
		return nil, nil, err
	}
	files, err := discover.ExpandPatterns(p.dir, patterns)
	if err != nil {
		return nil, nil, fail("%v", err)
	}
	d, err := discover.Discover(files)
	if err != nil {
		return nil, nil, fail("%v", err)
	}
	var names []string
	for _, h := range d.Flatten() {
		if h.ExportName == name {
			h := h
			return &h, nil, nil
		}
		names = append(names, h.ExportName)
	}
	return nil, names, nil
}

func notFound(cmd *cobra.Command, name string, available []string) error {
	fmt.Fprintf(cmd.ErrOrStderr(), "Handler %q not found in code\n", name)
	if len(available) > 0 {
		fmt.Fprintln(cmd.OutOrStdout(), "\nAvailable handlers:")
		for _, n := range available {
			fmt.Fprintf(cmd.OutOrStdout(), "  %s\n", n)
		}
	}
	return &exitError{code: 1}
}

func logsCmd() *cobra.Command {
	var flags projectFlags
	var tail bool
	var since string
	cmd := &cobra.Command{
		Use:   "logs <handler>",
		Short: "Show a handler's CloudWatch logs",
		Long:  "Prints the handler's recent log events (Lambda's START/END/REPORT lines left out). --tail keeps polling for new ones.",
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
			resource := aws.StdName(p.project, p.stage, h.ExportName)
			logGroup := "/aws/lambda/" + resource
			if h.Type == discover.Worker {
				logGroup = "/ecs/" + resource
			}
			ctx := cmd.Context()
			clients, err := aws.New(ctx, p.region)
			if err != nil {
				return fail("%v", err)
			}
			out := cmd.OutOrStdout()
			start := time.Now().Add(-parseSince(since)).UnixMilli()
			events, err := clients.FilterLogEvents(ctx, logGroup, start)
			if err != nil {
				return fail("%v", err)
			}
			fmt.Fprintf(out, "Logs for %s %s:\n\n", bold(h.ExportName), dim("("+logGroup+")"))
			printed := 0
			if len(events) > 100 {
				events = events[len(events)-100:]
			}
			for _, e := range events {
				if msg := formatLogMessage(e.Message); msg != "" {
					fmt.Fprintf(out, "%s  %s\n", dim(time.UnixMilli(e.Timestamp).Format("15:04:05.000")), msg)
					printed++
				}
				if e.Timestamp+1 > start {
					start = e.Timestamp + 1
				}
			}
			if printed == 0 && !tail {
				fmt.Fprintln(out, "No logs found. Try --since 1h or --tail to wait for new logs.")
				return nil
			}
			if !tail {
				return nil
			}
			if printed == 0 {
				fmt.Fprint(out, "Waiting for logs... (Ctrl+C to stop)\n\n")
			}
			ticker := time.NewTicker(2 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return nil
				case <-ticker.C:
				}
				more, err := clients.FilterLogEvents(ctx, logGroup, start)
				if err != nil {
					continue
				}
				for _, e := range more {
					if msg := formatLogMessage(e.Message); msg != "" {
						fmt.Fprintf(out, "%s  %s\n", dim(time.UnixMilli(e.Timestamp).Format("15:04:05.000")), msg)
					}
					if e.Timestamp+1 > start {
						start = e.Timestamp + 1
					}
				}
			}
		},
	}
	flags.register(cmd)
	cmd.Flags().BoolVarP(&tail, "tail", "f", false, "keep polling for new logs")
	cmd.Flags().StringVar(&since, "since", "5m", "how far back to start (30s, 5m, 1h, 7d)")
	return cmd
}
