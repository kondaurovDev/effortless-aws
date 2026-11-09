package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/kondaurovDev/effortless-aws/internal/build"
	"github.com/kondaurovDev/effortless-aws/internal/discover"
)

func buildCmd() *cobra.Command {
	var out string
	var withLayer bool
	cmd := &cobra.Command{
		Use:   "build [files or globs...]",
		Short: "Bundle the handlers locally, without touching AWS",
		Long: `Bundles every handler that needs a Lambda the way deploy does — generated
entry point, esbuild, the dependency layer's packages kept external — and
writes <name>.mjs and <name>.zip into the output directory. With --layer the
dependency layer is packed too, as layer.zip.`,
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
			outDir := out
			if !filepath.IsAbs(outDir) {
				outDir = filepath.Join(projectDir, outDir)
			}
			if err := os.MkdirAll(outDir, 0o755); err != nil {
				return err
			}

			var warnings []string
			layers := map[string]*build.LayerPackages{}
			layerFor := func(file string) *build.LayerPackages {
				depsDir := build.FindDepsDir(filepath.Dir(file), projectDir)
				if lp, ok := layers[depsDir]; ok {
					return lp
				}
				deps, err := build.ReadProductionDependencies(depsDir)
				if err != nil {
					deps = nil
				}
				lp := build.CollectLayerPackages(depsDir, deps)
				for _, w := range lp.Warnings {
					warnings = append(warnings, "[layer] "+w)
				}
				layers[depsDir] = lp
				return lp
			}

			w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			for _, h := range d.Flatten() {
				def := discover.Handlers[h.Type]
				if !h.Config.HasHandler || def.WrapperFn == "" {
					continue
				}
				runtimeDir, err := build.ResolveRuntimeDir(h.File)
				if err != nil {
					return fail("%s: %v", relative(projectDir, h.File), err)
				}
				if h.Type == discover.StaticSite {
					code, err := build.BundleMiddleware(projectDir, h.File, runtimeDir)
					if err != nil {
						return fail("%s middleware: %v", h.ExportName, err)
					}
					path := filepath.Join(outDir, h.ExportName+".middleware.mjs")
					if err := os.WriteFile(path, []byte(code), 0o644); err != nil {
						return err
					}
					fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", h.Type, h.ExportName, formatBytes(len(code)), relative(projectDir, path))
					continue
				}
				lp := layerFor(h.File)
				result, err := build.Bundle(build.BundleInput{
					ProjectDir: projectDir, File: h.File, ExportName: h.ExportName, Type: h.Type,
					External: lp.Packages, RuntimeDir: runtimeDir,
				})
				if err != nil {
					return fail("%s: %v", h.ExportName, err)
				}
				var static []build.StaticFile
				if len(h.Config.StaticGlobs) > 0 {
					resolved, err := build.ResolveStaticFiles(h.Config.StaticGlobs, projectDir)
					if err != nil {
						return fail("%s static files: %v", h.ExportName, err)
					}
					if len(resolved.Missing) > 0 {
						warnings = append(warnings, fmt.Sprintf("Static files not found for %q: %v", h.ExportName, resolved.Missing))
					}
					static = resolved.Files
				}
				zipped, err := build.Zip(result.Code, "", static)
				if err != nil {
					return err
				}
				base := filepath.Join(outDir, h.ExportName)
				if err := os.WriteFile(base+".mjs", []byte(result.Code), 0o644); err != nil {
					return err
				}
				if err := os.WriteFile(base+".zip", zipped, 0o644); err != nil {
					return err
				}
				fmt.Fprintf(w, "%s\t%s\t%s\t%s (zip %s)\n", h.Type, h.ExportName, formatBytes(len(result.Code)), relative(projectDir, base+".mjs"), formatBytes(len(zipped)))
			}
			if err := w.Flush(); err != nil {
				return err
			}

			if withLayer {
				for depsDir, lp := range layers {
					if len(lp.Packages) == 0 {
						fmt.Fprintf(cmd.OutOrStdout(), "layer: no production dependencies in %s\n", relative(projectDir, depsDir))
						continue
					}
					hash, err := build.ComputeLockfileHash(depsDir)
					if err != nil {
						return fail("layer hash: %v", err)
					}
					z, err := build.CreateLayerZip(depsDir, lp.Packages, lp.ResolvedPaths)
					if err != nil {
						return fail("layer: %v", err)
					}
					path := filepath.Join(outDir, "layer.zip")
					if err := os.WriteFile(path, z.Content, 0o644); err != nil {
						return err
					}
					fmt.Fprintf(cmd.OutOrStdout(), "layer: %d packages, hash %s, %s → %s\n", len(z.IncludedPackages), hash, formatBytes(len(z.Content)), relative(projectDir, path))
					if len(z.SkippedPackages) > 0 {
						warnings = append(warnings, fmt.Sprintf("layer skipped %d packages (not found): %v", len(z.SkippedPackages), z.SkippedPackages))
					}
				}
			}
			for _, warning := range warnings {
				fmt.Fprintf(cmd.ErrOrStderr(), "warning: %s\n", warning)
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&out, "out", "o", ".effortless", "output directory")
	cmd.Flags().BoolVar(&withLayer, "layer", false, "also pack the dependency layer")
	return cmd
}
