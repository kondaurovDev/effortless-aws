package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/kondaurovDev/effortless-aws/internal/config"
	"github.com/kondaurovDev/effortless-aws/internal/discover"
)

// discoveredHandler is one row of `eff discover --json`: the flat view plus
// everything extraction learned.
type discoveredHandler struct {
	File       string               `json:"file"`
	Type       discover.HandlerType `json:"type"`
	ExportName string               `json:"exportName"`
	*discover.ExtractedConfig
}

func discoverCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "discover [files or globs...]",
		Short: "List the handlers the project exports, as the deploy would see them",
		Long: `Parses the handler files statically and prints what each exported define*
chain declares: its type, config, deps, secrets and routes. Without
arguments the files come from "handlers" in effortless.jsonc.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			projectDir, err := os.Getwd()
			if err != nil {
				return err
			}
			files, err := handlerFiles(projectDir, args)
			if err != nil {
				return err
			}
			d, err := discover.Discover(files)
			if err != nil {
				return fail("%v", err)
			}
			rows := make([]discoveredHandler, 0)
			for _, h := range d.Flatten() {
				rows = append(rows, discoveredHandler{File: relative(projectDir, h.File), Type: h.Type, ExportName: h.ExportName, ExtractedConfig: h.Config})
			}
			if asJSON {
				enc := json.NewEncoder(cmd.OutOrStdout())
				enc.SetIndent("", "  ")
				return enc.Encode(rows)
			}
			if len(rows) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "no handlers found")
				return nil
			}
			w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			for _, r := range rows {
				kind := "resource only"
				if r.HasHandler {
					kind = "lambda"
				}
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", r.Type, r.ExportName, r.File, kind)
			}
			return w.Flush()
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

// handlerFiles resolves the handler files: the arguments as globs or paths,
// else the config's "handlers".
func handlerFiles(projectDir string, args []string) ([]string, error) {
	patterns := args
	if len(patterns) == 0 {
		loaded, err := config.Load(projectDir)
		if err != nil {
			return nil, fail("%v", err)
		}
		patterns = config.HandlerPatterns(loaded.Config)
		if patterns == nil {
			return nil, fail(`no handler files: pass them as arguments or set "handlers" in effortless.jsonc`)
		}
	}
	files, err := discover.ExpandPatterns(projectDir, patterns)
	if err != nil {
		return nil, fail("%v", err)
	}
	if len(files) == 0 {
		return nil, fail("no files match %v", patterns)
	}
	return files, nil
}

func relative(base, path string) string {
	if rel, err := filepath.Rel(base, path); err == nil {
		return rel
	}
	return path
}
