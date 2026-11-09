package build

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/kondaurovDev/effortless-aws/internal/discover"
)

// fakeRuntime is a stand-in for effortless-aws/dist/runtime with just the
// wrappers the tests import.
func fakeRuntime(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "runtime")
	writeFile(t, filepath.Join(dir, "wrap-api.ts"), `
    export const wrapApi = (h: any) => {
      const fn = async () => h;
      fn.__preload = async () => { fn.ready = true; };
      return fn;
    };
  `)
	writeFile(t, filepath.Join(dir, "wrap-middleware.ts"), `
    export const wrapMiddlewareFn = (mw: any) => async (event: any) => mw(event.Records[0].cf.request);
  `)
	return dir
}

func TestBundle(t *testing.T) {
	runtime := fakeRuntime(t)
	project := t.TempDir()
	writeFile(t, filepath.Join(project, "handlers", "api.ts"), `
    import { helper } from "./helper";
    import { ext } from "some-external";
    export const api = { basePath: "/x", helper, ext };
  `)
	writeFile(t, filepath.Join(project, "handlers", "helper.ts"), `export const helper = () => "inlined-helper";`)

	result, err := Bundle(BundleInput{
		ProjectDir: project, File: "handlers/api.ts", ExportName: "api", Type: discover.API,
		External: []string{"some-external"}, RuntimeDir: runtime,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"createRequire", "inlined-helper", "__preload", `from "some-external"`} {
		if !strings.Contains(result.Code, want) {
			t.Fatalf("bundle lacks %q:\n%s", want, result.Code)
		}
	}
	var modules []string
	for _, m := range result.TopModules {
		modules = append(modules, m.Path)
	}
	if len(modules) == 0 || modules[0] != "<project>" {
		t.Fatalf("top modules %v", modules)
	}

	if _, err := Bundle(BundleInput{ProjectDir: project, File: "handlers/missing.ts", ExportName: "api", RuntimeDir: runtime}); err == nil || !strings.Contains(err.Error(), "esbuild") {
		t.Fatalf("missing file should fail with an esbuild error, got %v", err)
	}
}

func TestBundleMiddleware(t *testing.T) {
	runtime := fakeRuntime(t)
	project := t.TempDir()
	writeFile(t, filepath.Join(project, "site.ts"), `
    import { defineStaticSite } from "effortless-aws";
    import { heavy } from "./heavy";
    export const site = defineStaticSite({ dir: "dist" })
      .middleware((req) => { if (req.uri === "/health") return; return { redirect: "/login" }; })
      .build();
    export const other = heavy;
  `)
	code, err := BundleMiddleware(project, "site.ts", runtime)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(code, "/health") || strings.Contains(code, "defineStaticSite") || strings.Contains(code, "heavy") {
		t.Fatalf("middleware bundle:\n%s", code)
	}
}
