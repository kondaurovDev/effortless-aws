package build

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

func writeJSON(t *testing.T, path string, v any) {
	t.Helper()
	data, _ := json.Marshal(v)
	writeFile(t, path, string(data))
}

// layerProject is a project with pkg-a, pkg-b → pkg-c, @scope/pkg-d and a
// dev-only package.
func layerProject(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	writeJSON(t, filepath.Join(dir, "package.json"), map[string]any{
		"name":            "test-project",
		"dependencies":    map[string]string{"pkg-a": "1.0.0", "pkg-b": "2.0.0"},
		"devDependencies": map[string]string{"dev-pkg": "1.0.0"},
	})
	nm := filepath.Join(dir, "node_modules")
	writeJSON(t, filepath.Join(nm, "pkg-a", "package.json"), map[string]any{"name": "pkg-a", "version": "1.0.0"})
	writeFile(t, filepath.Join(nm, "pkg-a", "index.js"), `module.exports = "pkg-a";`)
	writeJSON(t, filepath.Join(nm, "pkg-b", "package.json"), map[string]any{"name": "pkg-b", "version": "2.0.0", "dependencies": map[string]string{"pkg-c": "3.0.0"}})
	writeFile(t, filepath.Join(nm, "pkg-b", "index.js"), `module.exports = require("pkg-c");`)
	writeJSON(t, filepath.Join(nm, "pkg-c", "package.json"), map[string]any{"name": "pkg-c", "version": "3.0.0"})
	writeFile(t, filepath.Join(nm, "pkg-c", "index.js"), `module.exports = "pkg-c";`)
	writeJSON(t, filepath.Join(nm, "@scope", "pkg-d", "package.json"), map[string]any{"name": "@scope/pkg-d", "version": "1.0.0"})
	writeFile(t, filepath.Join(nm, "@scope", "pkg-d", "index.js"), `module.exports = "scoped";`)
	writeJSON(t, filepath.Join(nm, "dev-pkg", "package.json"), map[string]any{"name": "dev-pkg", "version": "1.0.0"})
	return dir
}

func TestReadProductionDependencies(t *testing.T) {
	dir := layerProject(t)
	deps, err := ReadProductionDependencies(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(deps, []string{"pkg-a", "pkg-b"}) {
		t.Fatalf("deps %v", deps)
	}
}

func TestComputeLockfileHash(t *testing.T) {
	dir := layerProject(t)
	h1, err := ComputeLockfileHash(dir)
	if err != nil {
		t.Fatal(err)
	}
	h2, _ := ComputeLockfileHash(dir)
	if h1 != h2 || !regexp.MustCompile(`^[a-f0-9]{8}$`).MatchString(h1) {
		t.Fatalf("hash %q / %q", h1, h2)
	}

	// A version change changes the hash.
	writeJSON(t, filepath.Join(dir, "node_modules", "pkg-a", "package.json"), map[string]any{"name": "pkg-a", "version": "2.0.0"})
	h3, _ := ComputeLockfileHash(dir)
	if h3 == h1 {
		t.Fatal("hash did not change with a version")
	}
	writeJSON(t, filepath.Join(dir, "node_modules", "pkg-a", "package.json"), map[string]any{"name": "pkg-a", "version": "1.0.0"})

	// AWS SDK packages do not count.
	nm := filepath.Join(dir, "node_modules")
	writeJSON(t, filepath.Join(nm, "@aws-sdk", "client-s3", "package.json"), map[string]any{"name": "@aws-sdk/client-s3", "version": "3.500.0"})
	writeJSON(t, filepath.Join(nm, "pkg-b", "package.json"), map[string]any{"name": "pkg-b", "version": "2.0.0", "dependencies": map[string]string{"pkg-c": "3.0.0", "@aws-sdk/client-s3": "3.500.0"}})
	h4, _ := ComputeLockfileHash(dir)
	if h4 != h1 {
		t.Fatal("AWS SDK package changed the hash")
	}
}

func TestCreateLayerZip(t *testing.T) {
	dir := layerProject(t)

	t.Run("structure", func(t *testing.T) {
		z, err := CreateLayerZip(dir, []string{"pkg-a", "pkg-b"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		entries := zipEntries(t, z.Content)
		for _, want := range []string{"nodejs/node_modules/pkg-a/package.json", "nodejs/node_modules/pkg-a/index.js", "nodejs/node_modules/pkg-b/index.js"} {
			if !containsString(entries, want) {
				t.Fatalf("missing %s in %v", want, entries)
			}
		}
		for _, e := range entries {
			if strings.Contains(e, "pkg-c") || strings.Contains(e, "dev-pkg") {
				t.Fatalf("unexpected %s", e)
			}
		}
	})

	t.Run("transitive via CollectLayerPackages", func(t *testing.T) {
		lp := CollectLayerPackages(dir, []string{"pkg-b"})
		if !reflect.DeepEqual(lp.Packages, []string{"pkg-b", "pkg-c"}) {
			t.Fatalf("packages %v", lp.Packages)
		}
		for _, pkg := range lp.Packages {
			if lp.ResolvedPaths[pkg] == "" {
				t.Fatalf("%s has no resolved path", pkg)
			}
		}
		z, _ := CreateLayerZip(dir, lp.Packages, lp.ResolvedPaths)
		if entries := zipEntries(t, z.Content); !containsString(entries, "nodejs/node_modules/pkg-c/package.json") {
			t.Fatalf("entries %v", entries)
		}
	})

	t.Run("scoped, deterministic, empty", func(t *testing.T) {
		z, _ := CreateLayerZip(dir, []string{"@scope/pkg-d"}, nil)
		if entries := zipEntries(t, z.Content); !containsString(entries, "nodejs/node_modules/@scope/pkg-d/index.js") {
			t.Fatalf("entries %v", entries)
		}
		z1, _ := CreateLayerZip(dir, []string{"pkg-a"}, nil)
		z2, _ := CreateLayerZip(dir, []string{"pkg-a"}, nil)
		if !bytes.Equal(z1.Content, z2.Content) {
			t.Fatal("not deterministic")
		}
		empty, _ := CreateLayerZip(dir, nil, nil)
		if len(zipEntries(t, empty.Content)) != 0 {
			t.Fatal("empty list should give an empty zip")
		}
	})

	t.Run("resolvedPaths for packages outside node_modules", func(t *testing.T) {
		hidden := filepath.Join(dir, ".nested-pkg")
		writeJSON(t, filepath.Join(hidden, "package.json"), map[string]any{"name": "pkg-hidden", "version": "1.0.0"})
		writeFile(t, filepath.Join(hidden, "index.js"), `module.exports = "hidden";`)
		without, _ := CreateLayerZip(dir, []string{"pkg-hidden"}, nil)
		if !containsString(without.SkippedPackages, "pkg-hidden") {
			t.Fatal("should be skipped without a resolved path")
		}
		with, _ := CreateLayerZip(dir, []string{"pkg-hidden"}, map[string]string{"pkg-hidden": hidden})
		if !containsString(with.IncludedPackages, "pkg-hidden") || !containsString(zipEntries(t, with.Content), "nodejs/node_modules/pkg-hidden/index.js") {
			t.Fatal("should be included with a resolved path")
		}
	})

	t.Run("ignores declarations, maps, src, tests and docs", func(t *testing.T) {
		bloated := filepath.Join(dir, ".bloated-pkg")
		writeJSON(t, filepath.Join(bloated, "package.json"), map[string]any{"name": "bloated-pkg", "version": "1.0.0", "main": "dist/index.js"})
		for _, keep := range []string{"dist/index.js", "dist/index.cjs"} {
			writeFile(t, filepath.Join(bloated, keep), "module.exports = {};")
		}
		for _, bloat := range []string{
			"dist/index.d.ts", "dist/index.d.ts.map", "dist/index.d.cts", "dist/index.d.mts", "dist/index.js.map", "dist/index.cjs.map",
			"src/index.ts", "test/foo.test.js", "__tests__/bar.js", "examples/demo.js", ".github/workflows.yml",
			"README.md", "CHANGELOG.md", "LICENSE", "LICENSE.txt", ".npmignore", ".gitignore", "tsconfig.json", "tsconfig.build.json",
		} {
			writeFile(t, filepath.Join(bloated, bloat), "")
		}
		z, err := CreateLayerZip(dir, []string{"bloated-pkg"}, map[string]string{"bloated-pkg": bloated})
		if err != nil {
			t.Fatal(err)
		}
		entries := zipEntries(t, z.Content)
		want := []string{"nodejs/node_modules/bloated-pkg/dist/index.cjs", "nodejs/node_modules/bloated-pkg/dist/index.js", "nodejs/node_modules/bloated-pkg/package.json"}
		if !reflect.DeepEqual(entries, want) {
			t.Fatalf("entries %v", entries)
		}
	})
}

func TestCollectLayerPackages(t *testing.T) {
	t.Run("pnpm nested deps via the parent's node_modules", func(t *testing.T) {
		dir := layerProject(t)
		store := filepath.Join(dir, "node_modules", ".pnpm", "pkg-parent@1.0.0", "node_modules")
		writeJSON(t, filepath.Join(store, "pkg-parent", "package.json"), map[string]any{"name": "pkg-parent", "version": "1.0.0", "dependencies": map[string]string{"pkg-child": "1.0.0"}})
		writeFile(t, filepath.Join(store, "pkg-parent", "index.js"), `module.exports = require("pkg-child");`)
		writeJSON(t, filepath.Join(store, "pkg-child", "package.json"), map[string]any{"name": "pkg-child", "version": "1.0.0"})
		writeFile(t, filepath.Join(store, "pkg-child", "index.js"), `module.exports = "child";`)
		if err := os.Symlink(filepath.Join(store, "pkg-parent"), filepath.Join(dir, "node_modules", "pkg-parent")); err != nil {
			t.Fatal(err)
		}
		lp := CollectLayerPackages(dir, []string{"pkg-parent"})
		if !reflect.DeepEqual(lp.Packages, []string{"pkg-parent", "pkg-child"}) {
			t.Fatalf("packages %v", lp.Packages)
		}
		z, _ := CreateLayerZip(dir, lp.Packages, lp.ResolvedPaths)
		if !containsString(z.IncludedPackages, "pkg-child") || !containsString(zipEntries(t, z.Content), "nodejs/node_modules/pkg-child/package.json") {
			t.Fatal("pkg-child not packed")
		}
	})

	t.Run("AWS runtime packages are left out", func(t *testing.T) {
		dir := layerProject(t)
		nm := filepath.Join(dir, "node_modules")
		writeJSON(t, filepath.Join(nm, "pkg-with-aws", "package.json"), map[string]any{"name": "pkg-with-aws", "version": "1.0.0",
			"dependencies": map[string]string{"@aws-sdk/client-dynamodb": "3.0.0", "@smithy/types": "1.0.0", "@aws-crypto/sha256-js": "5.0.0"}})
		writeJSON(t, filepath.Join(nm, "@aws-sdk", "client-dynamodb", "package.json"), map[string]any{"name": "@aws-sdk/client-dynamodb", "version": "3.0.0"})
		writeJSON(t, filepath.Join(nm, "@smithy", "types", "package.json"), map[string]any{"name": "@smithy/types", "version": "1.0.0"})
		writeJSON(t, filepath.Join(nm, "@aws-crypto", "sha256-js", "package.json"), map[string]any{"name": "@aws-crypto/sha256-js", "version": "5.0.0"})
		lp := CollectLayerPackages(dir, []string{"pkg-with-aws"})
		if !reflect.DeepEqual(lp.Packages, []string{"pkg-with-aws"}) {
			t.Fatalf("packages %v", lp.Packages)
		}
	})

	t.Run("TypeScript-entry packages are bundled, not layered", func(t *testing.T) {
		dir := layerProject(t)
		nm := filepath.Join(dir, "node_modules")
		writeJSON(t, filepath.Join(nm, "ts-pkg", "package.json"), map[string]any{"name": "ts-pkg", "version": "1.0.0", "main": "src/index.ts",
			"dependencies": map[string]string{"pkg-c": "3.0.0"}})
		lp := CollectLayerPackages(dir, []string{"ts-pkg"})
		if !reflect.DeepEqual(lp.Packages, []string{"pkg-c"}) {
			t.Fatalf("packages %v", lp.Packages)
		}
		if len(lp.Warnings) != 1 || !strings.Contains(lp.Warnings[0], "ts-pkg") {
			t.Fatalf("warnings %v", lp.Warnings)
		}
	})

	t.Run("second pass follows another version's deps", func(t *testing.T) {
		dir := layerProject(t)
		nm := filepath.Join(dir, "node_modules")
		v2 := filepath.Join(nm, ".pnpm", "pkg-multi@2.0.0", "node_modules")
		writeJSON(t, filepath.Join(v2, "pkg-multi", "package.json"), map[string]any{"name": "pkg-multi", "version": "2.0.0", "dependencies": map[string]string{"pkg-v2-dep": "1.0.0"}})
		writeJSON(t, filepath.Join(v2, "pkg-v2-dep", "package.json"), map[string]any{"name": "pkg-v2-dep", "version": "1.0.0"})
		writeFile(t, filepath.Join(v2, "pkg-v2-dep", "index.js"), `module.exports = "v2-dep";`)
		writeJSON(t, filepath.Join(nm, "pkg-consumer", "package.json"), map[string]any{"name": "pkg-consumer", "version": "1.0.0", "dependencies": map[string]string{"pkg-multi": "3.0.0"}})
		if err := os.Symlink(filepath.Join(v2, "pkg-multi"), filepath.Join(nm, "pkg-multi")); err != nil {
			t.Fatal(err)
		}
		lp := CollectLayerPackages(dir, []string{"pkg-consumer"})
		if !containsString(lp.Packages, "pkg-v2-dep") || lp.ResolvedPaths["pkg-v2-dep"] == "" {
			t.Fatalf("packages %v paths %v", lp.Packages, lp.ResolvedPaths)
		}
	})
}

func TestCheckDependencyWarnings(t *testing.T) {
	dir := t.TempDir()
	writeJSON(t, filepath.Join(dir, "package.json"), map[string]any{
		"dependencies":    map[string]string{"typescript": "5", "zod": "3"},
		"devDependencies": map[string]string{"vitest": "1"},
	})
	writeJSON(t, filepath.Join(dir, "node_modules", "zod", "package.json"), map[string]any{"name": "zod", "version": "3.0.0", "exports": map[string]any{".": map[string]any{"@zod/source": "./src/index.ts", "import": "./dist/index.js"}}})
	warnings := CheckDependencyWarnings(dir)
	if len(warnings) != 1 || !strings.Contains(warnings[0], "typescript") {
		t.Fatalf("warnings %v", warnings)
	}
	if deps := FindDepsDir(filepath.Join(dir, "a", "b"), dir); deps != dir {
		t.Fatalf("deps dir %s", deps)
	}
}
