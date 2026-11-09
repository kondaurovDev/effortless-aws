package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/spf13/cobra"

	"github.com/kondaurovDev/effortless-aws/internal/build"
	"github.com/kondaurovDev/effortless-aws/internal/discover"
)

// depsDirFor is the directory whose package.json feeds the layer: next to
// the first handler file in a monorepo, else the project.
func depsDirFor(p *projectContext) string {
	if len(p.patterns) == 0 {
		return p.dir
	}
	files, err := discover.ExpandPatterns(p.dir, p.patterns)
	if err != nil || len(files) == 0 {
		return p.dir
	}
	return build.FindDepsDir(filepath.Dir(files[0]), p.dir)
}

func layerCmd() *cobra.Command {
	var flags projectFlags
	var buildLayer bool
	var output string
	cmd := &cobra.Command{
		Use:   "layer",
		Short: "Inspect the dependency layer, or assemble it locally",
		Long:  "Shows the production dependencies, the packages the layer would carry and its hash. --build copies the packages into <output>/nodejs/node_modules for inspection.",
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := resolveProject(&flags)
			if err != nil {
				return err
			}
			depsDir := depsDirFor(p)
			out := cmd.OutOrStdout()
			title := "=== Layer Packages Preview ==="
			if buildLayer {
				title = "=== Building Layer Locally ==="
			}
			fmt.Fprintf(out, "\n%s\n\n", bold(title))
			if warnings := build.CheckDependencyWarnings(depsDir); len(warnings) > 0 {
				for _, w := range warnings {
					fmt.Fprintln(out, yellow("  ⚠ "+w))
				}
				fmt.Fprintln(out)
			}
			deps, err := build.ReadProductionDependencies(depsDir)
			if err != nil || len(deps) == 0 {
				fmt.Fprintln(out, "No production dependencies found in package.json\nLayer will not be created.")
				return nil
			}
			fmt.Fprintf(out, "Production dependencies (%d):\n", len(deps))
			for _, d := range deps {
				fmt.Fprintf(out, "  %s\n", d)
			}
			if hash, err := build.ComputeLockfileHash(depsDir); err == nil {
				fmt.Fprintf(out, "\nLockfile hash: %s\n", hash)
			} else {
				fmt.Fprintf(out, "\nNo lockfile hash: %v\n", err)
			}
			packages := build.CollectLayerPackages(depsDir, deps)
			if len(packages.Warnings) > 0 {
				fmt.Fprintln(out, yellow(fmt.Sprintf("\nWarnings (%d):", len(packages.Warnings))))
				for _, w := range packages.Warnings {
					fmt.Fprintln(out, yellow("  ⚠ "+w))
				}
			}
			sorted := append([]string{}, packages.Packages...)
			sort.Strings(sorted)

			if !buildLayer {
				fmt.Fprintf(out, "\nTotal packages for layer %s:\n", dim(fmt.Sprintf("(%d)", len(sorted))))
				shown := sorted
				if !flags.verbose && len(shown) > 20 {
					shown = shown[:20]
				}
				for _, pkg := range shown {
					fmt.Fprintf(out, "  %s\n", pkg)
				}
				if len(shown) < len(sorted) {
					fmt.Fprintf(out, "  ... and %d more (use --verbose to see all)\n", len(sorted)-len(shown))
				}
				fmt.Fprintf(out, "\nLayer name: %s-%s-deps\n", p.project, p.stage)
				return nil
			}

			outDir := output
			if !filepath.IsAbs(outDir) {
				outDir = filepath.Join(p.dir, outDir)
			}
			layerRoot := filepath.Join(outDir, "nodejs")
			layerDir := filepath.Join(layerRoot, "node_modules")
			if err := os.RemoveAll(layerRoot); err != nil {
				return err
			}
			if err := os.MkdirAll(layerDir, 0o755); err != nil {
				return err
			}
			fmt.Fprintf(out, "\nCollected %d packages for layer\n", len(sorted))
			if flags.verbose {
				for _, pkg := range sorted {
					fmt.Fprintf(out, "  %s\n", pkg)
				}
			}
			fmt.Fprintln(out, "\nCopying packages...")
			copied, skipped := 0, 0
			for _, pkg := range packages.Packages {
				src := packages.ResolvedPaths[pkg]
				if src == "" {
					skipped++
					if flags.verbose {
						fmt.Fprintf(out, "  [skip] %s (not found)\n", pkg)
					}
					continue
				}
				dest := filepath.Join(layerDir, pkg)
				if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
					return err
				}
				if err := os.CopyFS(dest, os.DirFS(src)); err != nil {
					return fmt.Errorf("copy %s: %w", pkg, err)
				}
				copied++
			}
			fmt.Fprintf(out, "%s\nPackages copied: %s\n", green("\nLayer built: "+layerRoot), green(fmt.Sprint(copied)))
			if skipped > 0 {
				fmt.Fprintf(out, "Packages skipped: %s\n", yellow(fmt.Sprint(skipped)))
			}
			fmt.Fprintf(out, "\nTo inspect: ls %s\n", layerDir)
			return nil
		},
	}
	flags.register(cmd)
	cmd.Flags().BoolVar(&buildLayer, "build", false, "assemble the layer directory locally")
	cmd.Flags().StringVarP(&output, "output", "o", ".effortless", "output directory for --build")
	return cmd
}
