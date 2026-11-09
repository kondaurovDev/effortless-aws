package deploy

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/kondaurovDev/effortless-aws/internal/aws"
	"github.com/kondaurovDev/effortless-aws/internal/build"
	"github.com/kondaurovDev/effortless-aws/internal/discover"
)

// run is what every handler deploy shares: the input, the clients, the
// stage, the dependency layer and the resource maps.
type run struct {
	in        *Input
	clients   *aws.Clients
	stage     string
	layerArn  string
	external  []string
	resources *resources
	cfSigning *CFSigning
	cfDomain  string
	report    *Reporter
	progress  *progress
}

func (r *run) tags(handler string) aws.Tags {
	return aws.MakeTags(r.in.Project, r.stage, handler)
}

func (r *run) name(handler string) string {
	return aws.StdName(r.in.Project, r.stage, handler)
}

func (r *run) absFile(file string) string {
	if filepath.IsAbs(file) {
		return file
	}
	return filepath.Join(r.in.ProjectDir, file)
}

// coreLambdaInput is one Lambda-backed handler.
type coreLambdaInput struct {
	Handler            discover.Handler
	DefaultPermissions []string
	Env                *handlerEnv
	// ExtraEnv is merged over the deps env (EFF_DEP_SELF, queue URLs).
	ExtraEnv map[string]string
}

// coreLambdaResult is the deployed function.
type coreLambdaResult struct {
	FunctionArn string
	Status      aws.Status
	BundleSize  int
}

// deployCoreLambda is the shared Lambda path: role, bundle, static files,
// zip, function.
func (r *run) deployCoreLambda(ctx context.Context, in coreLambdaInput) (*coreLambdaResult, error) {
	h := in.Handler
	cfg := Config(h.Config.Config)
	options, err := cfg.Lambda()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", h.ExportName, err)
	}
	memory := options.Memory
	if memory == 0 {
		memory = 256
	}
	timeout := options.Timeout
	if timeout == 0 {
		timeout = 30
	}
	r.report.Log("[%s] %s: starting deploy", h.Type, h.ExportName)
	if len(r.external) > 0 {
		r.report.Log("[%s] %s: %d external packages", h.Type, h.ExportName, len(r.external))
	}

	permissions := append([]string{}, in.DefaultPermissions...)
	permissions = append(permissions, options.Permissions...)
	if in.Env != nil {
		permissions = append(permissions, in.Env.Permissions...)
	}
	roleArn, err := r.clients.EnsureRole(ctx, r.in.Project, r.stage, h.ExportName, permissions, r.tags(h.ExportName))
	if err != nil {
		return nil, fmt.Errorf("%s: role: %w", h.ExportName, err)
	}

	runtimeDir, err := build.ResolveRuntimeDir(r.absFile(h.File))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", h.ExportName, err)
	}
	bundled, err := build.Bundle(build.BundleInput{ProjectDir: r.in.ProjectDir, File: h.File, ExportName: h.ExportName, Type: h.Type, External: r.external, RuntimeDir: runtimeDir})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", h.ExportName, err)
	}
	var static []build.StaticFile
	if len(h.Config.StaticGlobs) > 0 {
		resolved, err := build.ResolveStaticFiles(h.Config.StaticGlobs, r.in.ProjectDir)
		if err != nil {
			return nil, fmt.Errorf("%s: static files: %w", h.ExportName, err)
		}
		if len(resolved.Missing) > 0 {
			r.report.Warn("Static files not found for %q: %s", h.ExportName, strings.Join(resolved.Missing, ", "))
		}
		static = resolved.Files
	}
	size := len(bundled.Code)
	if size > 500*1024 && len(bundled.TopModules) > 0 {
		top := bundled.TopModules
		if len(top) > 10 {
			top = top[:10]
		}
		var lines []string
		for _, m := range top {
			lines = append(lines, fmt.Sprintf("  %8s  %s", FormatBytes(m.Bytes), m.Path))
		}
		r.report.Warn("Bundle %q is %s — top modules:\n%s", h.ExportName, FormatBytes(size), strings.Join(lines, "\n"))
	}
	code, err := build.Zip(bundled.Code, "", static)
	if err != nil {
		return nil, err
	}

	env := map[string]string{"EFF_PROJECT": r.in.Project, "EFF_STAGE": r.stage, "EFF_HANDLER": h.ExportName}
	if in.Env != nil {
		for k, v := range in.Env.Env {
			env[k] = v
		}
	}
	for k, v := range in.ExtraEnv {
		env[k] = v
	}
	var layers []string
	if r.layerArn != "" {
		layers = []string{r.layerArn}
	}
	fn, err := r.clients.EnsureLambda(ctx, aws.LambdaConfig{
		Project: r.in.Project, Stage: r.stage, Name: h.ExportName, RoleArn: roleArn, Code: code,
		Memory: memory, Timeout: timeout, Tags: r.tags(h.ExportName), Layers: layers, Environment: env,
	})
	if err != nil {
		return nil, fmt.Errorf("%s: lambda: %w", h.ExportName, err)
	}
	r.report.Bundle(h.ExportName, bundled.Code)
	r.report.Log("[%s] %s: %s (%s)", h.Type, h.ExportName, fn.Status, FormatBytes(size))
	return &coreLambdaResult{FunctionArn: fn.FunctionArn, Status: fn.Status, BundleSize: size}, nil
}

// FormatBytes prints a size: 512B, 1.5KB, 2.00MB.
func FormatBytes(n int) string {
	if n < 1024 {
		return fmt.Sprintf("%dB", n)
	}
	kb := float64(n) / 1024
	if kb < 1024 {
		return fmt.Sprintf("%.1fKB", kb)
	}
	return fmt.Sprintf("%.2fMB", kb/1024)
}
