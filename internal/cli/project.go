package cli

import (
	"fmt"
	"log/slog"
	"os"

	"github.com/spf13/cobra"

	"github.com/kondaurovDev/effortless-aws/internal/config"
)

// projectFlags are the options every AWS-facing command takes.
type projectFlags struct {
	project string
	stage   string
	region  string
	verbose bool
}

func (f *projectFlags) register(cmd *cobra.Command) {
	cmd.Flags().StringVarP(&f.project, "project", "p", "", "project name (default: \"name\" in effortless.jsonc)")
	cmd.Flags().StringVarP(&f.stage, "stage", "s", "", "deployment stage (default: \"stage\" in effortless.jsonc, else "+config.DefaultStage+")")
	cmd.Flags().StringVarP(&f.region, "region", "r", "", "AWS region (default: \"region\" in effortless.jsonc, else "+config.DefaultRegion+")")
	cmd.Flags().BoolVarP(&f.verbose, "verbose", "v", false, "debug logging")
}

// projectContext is the resolved project: config file, directory, name,
// stage, region and handler patterns.
type projectContext struct {
	dir      string
	config   *config.Config
	project  string
	stage    string
	region   string
	patterns []string
}

// resolveProject reads the config in the working directory and applies the
// flags: a flag wins over the config, the config over the default.
func resolveProject(f *projectFlags) (*projectContext, error) {
	dir, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	loaded, err := config.Load(dir)
	if err != nil {
		return nil, fail("%v", err)
	}
	ctx := &projectContext{dir: dir, config: loaded.Config, project: f.project, stage: f.stage, region: f.region}
	if loaded.Config != nil {
		if ctx.project == "" {
			ctx.project = loaded.Config.Name
		}
		if ctx.stage == "" {
			ctx.stage = loaded.Config.Stage
		}
		if ctx.region == "" {
			ctx.region = loaded.Config.Region
		}
		ctx.patterns = config.HandlerPatterns(loaded.Config)
	}
	if ctx.project == "" {
		return nil, fail(`--project is required (or set "name" in effortless.jsonc)`)
	}
	if ctx.stage == "" {
		ctx.stage = config.DefaultStage
	}
	if ctx.region == "" {
		ctx.region = config.DefaultRegion
	}
	if f.verbose {
		slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug})))
	} else {
		slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})))
	}
	return ctx, nil
}

// needPatterns is the handler patterns, or a failure saying how to set them.
func (p *projectContext) needPatterns() ([]string, error) {
	if len(p.patterns) == 0 {
		return nil, fail(`no handler files: set "handlers" in effortless.jsonc`)
	}
	return p.patterns, nil
}

func (p *projectContext) String() string {
	return fmt.Sprintf("%s (stage %s, %s)", p.project, p.stage, p.region)
}
