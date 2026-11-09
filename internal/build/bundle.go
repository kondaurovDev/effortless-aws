package build

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/evanw/esbuild/pkg/api"

	"github.com/kondaurovDev/effortless-aws/internal/discover"
)

// BundleInput is one handler to bundle.
type BundleInput struct {
	ProjectDir string
	// File is the handler module, absolute or relative to ProjectDir.
	File       string
	ExportName string
	Type       discover.HandlerType
	// External are packages the bundle imports at runtime instead of
	// inlining: the dependency layer's packages.
	External []string
	// RuntimeDir is where the runtime wrappers are (see ResolveRuntimeDir).
	RuntimeDir string
}

// ModuleSize is one package's share of a bundle.
type ModuleSize struct {
	Path  string
	Bytes int
}

// BundleResult is the bundled code and what it is made of.
type BundleResult struct {
	Code string
	// TopModules lists packages by size, largest first.
	TopModules []ModuleSize
}

// createRequireBanner lets CJS dependencies `require()` Node builtins from
// an ESM bundle.
const createRequireBanner = "import { createRequire } from 'module'; const require = createRequire(import.meta.url);"

// Bundle bundles a handler with esbuild, through a generated entry point.
// AWS SDK packages stay external for Lambda handlers (the runtime provides
// them); a worker runs in a plain Node container, so for it they are
// bundled in.
func Bundle(input BundleInput) (*BundleResult, error) {
	exportName := input.ExportName
	if exportName == "" {
		exportName = "default"
	}
	typ := input.Type
	if typ == "" {
		typ = discover.API
	}
	sourcePath := input.File
	if !filepath.IsAbs(sourcePath) {
		sourcePath = "./" + sourcePath
	}
	entryPoint := GenerateEntryPoint(sourcePath, exportName, typ, input.RuntimeDir)

	externals := append([]string{}, nodeBuiltinExternals()...)
	externals = append(externals, input.External...)

	options := api.BuildOptions{
		Stdin: &api.StdinOptions{
			Contents:   entryPoint,
			Loader:     api.LoaderTS,
			ResolveDir: input.ProjectDir,
		},
		Bundle:   true,
		Platform: api.PlatformNode,
		Engines:  []api.Engine{{Name: api.EngineNode, Version: "24"}},
		Write:    false,
		Format:   api.FormatESModule,
		External: dedupe(externals),
		Metafile: true,
		Banner:   map[string]string{"js": createRequireBanner},
		LogLevel: api.LogLevelSilent,
	}
	if typ != discover.Worker {
		options.Plugins = []api.Plugin{awsSDKExternalPlugin()}
	}

	result := api.Build(options)
	if len(result.Errors) > 0 {
		return nil, buildError(result.Errors)
	}
	if len(result.OutputFiles) == 0 {
		return nil, errors.New("esbuild produced no output")
	}
	out := &BundleResult{Code: string(result.OutputFiles[0].Contents)}
	if result.Metafile != "" {
		out.TopModules = analyzeMetafile(result.Metafile)
	}
	return out, nil
}

// awsSDKExternalPlugin keeps `@aws-sdk/*` and `@smithy/*` out of the bundle
// — the Lambda runtime provides them — while leaving dynamic imports of them
// lazy at runtime, which a plain `external` entry would not.
func awsSDKExternalPlugin() api.Plugin {
	return api.Plugin{
		Name: "aws-sdk-external",
		Setup: func(build api.PluginBuild) {
			build.OnResolve(api.OnResolveOptions{Filter: `^@aws-sdk/|^@smithy/`}, func(args api.OnResolveArgs) (api.OnResolveResult, error) {
				return api.OnResolveResult{Path: args.Path, External: true, SideEffects: api.SideEffectsFalse}, nil
			})
		},
	}
}

// BundleMiddleware bundles a static site's middleware alone for
// Lambda@Edge, so the bundle does not pull in the handler module's other
// dependencies.
func BundleMiddleware(projectDir, file, runtimeDir string) (string, error) {
	absFile := file
	if !filepath.IsAbs(absFile) {
		absFile = filepath.Join(projectDir, file)
	}
	source, err := os.ReadFile(absFile)
	if err != nil {
		return "", err
	}
	entryPoint, _, err := GenerateMiddlewareEntryPoint(string(source), runtimeDir)
	if err != nil {
		return "", err
	}
	result := api.Build(api.BuildOptions{
		Stdin: &api.StdinOptions{
			Contents:   entryPoint,
			Loader:     api.LoaderTS,
			ResolveDir: filepath.Dir(absFile),
		},
		Bundle:   true,
		Platform: api.PlatformNode,
		Engines:  []api.Engine{{Name: api.EngineNode, Version: "24"}},
		Write:    false,
		Format:   api.FormatESModule,
		External: []string{"@aws-sdk/*", "@smithy/*"},
		LogLevel: api.LogLevelSilent,
	})
	if len(result.Errors) > 0 {
		return "", buildError(result.Errors)
	}
	if len(result.OutputFiles) == 0 {
		return "", errors.New("esbuild produced no output for middleware")
	}
	return string(result.OutputFiles[0].Contents), nil
}

func buildError(messages []api.Message) error {
	lines := api.FormatMessages(messages, api.FormatMessagesOptions{Kind: api.ErrorMessage})
	return fmt.Errorf("esbuild: %s", strings.TrimSpace(strings.Join(lines, "")))
}

// analyzeMetafile sums the bundle's inputs by top-level package.
func analyzeMetafile(metafile string) []ModuleSize {
	var meta struct {
		Inputs map[string]struct {
			Bytes int `json:"bytes"`
		} `json:"inputs"`
	}
	if err := json.Unmarshal([]byte(metafile), &meta); err != nil {
		return nil
	}
	sizes := map[string]int{}
	for file, info := range meta.Inputs {
		key := "<project>"
		if i := strings.LastIndex(file, "node_modules/"); i != -1 {
			after := file[i+len("node_modules/"):]
			parts := strings.SplitN(after, "/", 3)
			if strings.HasPrefix(after, "@") && len(parts) >= 2 {
				key = parts[0] + "/" + parts[1]
			} else {
				key = parts[0]
			}
		}
		sizes[key] += info.Bytes
	}
	out := make([]ModuleSize, 0, len(sizes))
	for p, b := range sizes {
		out = append(out, ModuleSize{Path: p, Bytes: b})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Bytes != out[j].Bytes {
			return out[i].Bytes > out[j].Bytes
		}
		return out[i].Path < out[j].Path
	})
	return out
}

func dedupe(list []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(list))
	for _, s := range list {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// nodeBuiltins are Node's built-in modules; the bundle imports them at
// runtime, with and without the `node:` prefix.
var nodeBuiltins = []string{
	"assert", "assert/strict", "async_hooks", "buffer", "child_process", "cluster", "console",
	"constants", "crypto", "dgram", "diagnostics_channel", "dns", "dns/promises", "domain",
	"events", "fs", "fs/promises", "http", "http2", "https", "inspector", "inspector/promises",
	"module", "net", "os", "path", "path/posix", "path/win32", "perf_hooks", "process",
	"punycode", "querystring", "readline", "readline/promises", "repl", "stream",
	"stream/consumers", "stream/promises", "stream/web", "string_decoder", "sys", "timers",
	"timers/promises", "tls", "trace_events", "tty", "url", "util", "util/types", "v8", "vm",
	"wasi", "worker_threads", "zlib",
}

func nodeBuiltinExternals() []string {
	out := make([]string, 0, 2*len(nodeBuiltins))
	for _, m := range nodeBuiltins {
		out = append(out, m, "node:"+m)
	}
	return out
}
