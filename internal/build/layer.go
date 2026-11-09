package build

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// The dependency layer: the project's production dependencies, with their
// transitive dependencies, zipped as nodejs/node_modules/<pkg>. Bundles
// import them at runtime instead of inlining them, so a code change does not
// re-upload the dependencies and the layer is reused while they are the same.

// layerIgnore lists what published packages carry that Lambda never loads.
// Packages whose entry is raw TypeScript are filtered out before packing (see
// isRawTypeScript), so anything reaching the zip ships JS: its src/ and
// stray .ts files are dead weight.
var layerIgnore = []*regexp.Regexp{
	regexp.MustCompile(`\.d\.[cm]?ts$`),
	regexp.MustCompile(`\.d\.[cm]?ts\.map$`),
	regexp.MustCompile(`\.[cm]?js\.map$`),
	regexp.MustCompile(`(?:^|/)src(?:/|$)`),
	regexp.MustCompile(`(?:^|/)tests?(?:/|$)`),
	regexp.MustCompile(`(?:^|/)__tests?__(?:/|$)`),
	regexp.MustCompile(`(?:^|/)examples?(?:/|$)`),
	regexp.MustCompile(`(?:^|/)\.github(?:/|$)`),
	regexp.MustCompile(`(?i)(?:^|/)README(?:\.[^/]+)?$`),
	regexp.MustCompile(`(?i)(?:^|/)CHANGELOG(?:\.[^/]+)?$`),
	regexp.MustCompile(`(?i)(?:^|/)LICENSE(?:\.[^/]+)?$`),
	regexp.MustCompile(`(?:^|/)\.npmignore$`),
	regexp.MustCompile(`(?:^|/)\.gitignore$`),
	regexp.MustCompile(`(?:^|/)tsconfig.*\.json$`),
}

// layerPackingFingerprint is mixed into the layer hash so a change to the
// packing rules above republishes layers for users whose dependencies did
// not change. It is the TypeScript CLI's value for the same rules (a sha256
// of the sorted JavaScript regex sources), kept so published layers stay
// cache hits across the port. Change it when layerIgnore changes.
const layerPackingFingerprint = "d6bee05e"

func shouldIgnoreLayerEntry(relative string) bool {
	normalized := strings.ReplaceAll(relative, "\\", "/")
	for _, re := range layerIgnore {
		if re.MatchString(normalized) {
			return true
		}
	}
	return false
}

// ============ package.json ============

type packageJSON struct {
	Name                 string            `json:"name"`
	Version              string            `json:"version"`
	Main                 any               `json:"main"`
	Module               any               `json:"module"`
	Exports              any               `json:"exports"`
	Dependencies         map[string]string `json:"dependencies"`
	DevDependencies      map[string]string `json:"devDependencies"`
	OptionalDependencies map[string]string `json:"optionalDependencies"`
	PeerDependencies     map[string]string `json:"peerDependencies"`
}

func readPackageJSON(dir string) (*packageJSON, error) {
	data, err := os.ReadFile(filepath.Join(dir, "package.json"))
	if err != nil {
		return nil, err
	}
	var pkg packageJSON
	if err := json.Unmarshal(data, &pkg); err != nil {
		return nil, err
	}
	return &pkg, nil
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// devOnlyPackages are almost certainly build tools that do not belong in
// `dependencies`.
var devOnlyPackages = map[string]bool{
	"typescript": true, "ts-node": true, "tsx": true, "vitest": true, "jest": true, "mocha": true,
	"eslint": true, "prettier": true, "tsup": true, "esbuild": true, "webpack": true, "rollup": true,
	"vite": true, "turbo": true, "husky": true, "lint-staged": true, "commitlint": true, "nodemon": true,
	"ts-jest": true, "concurrently": true, "rimraf": true, "@effortless-aws/cli": true, "effortless-aws": true,
}

var devOnlyPrefixes = []string{"@types/", "@typescript-eslint/", "@eslint/", "eslint-plugin-", "eslint-config-", "@vitest/", "@jest/", "@effortless-aws/"}

func isDevOnly(pkg string) bool {
	if devOnlyPackages[pkg] {
		return true
	}
	for _, p := range devOnlyPrefixes {
		if strings.HasPrefix(pkg, p) {
			return true
		}
	}
	return false
}

// isAWSRuntime says the Lambda runtime provides the package.
func isAWSRuntime(pkg string) bool {
	return strings.HasPrefix(pkg, "@aws-sdk/") || strings.HasPrefix(pkg, "@smithy/") ||
		strings.HasPrefix(pkg, "@aws-crypto/") || strings.HasPrefix(pkg, "@aws/")
}

// ReadProductionDependencies lists `dependencies` minus obvious dev tools.
func ReadProductionDependencies(dir string) ([]string, error) {
	pkg, err := readPackageJSON(dir)
	if err != nil {
		return nil, fmt.Errorf("cannot read package.json at %s", filepath.Join(dir, "package.json"))
	}
	var deps []string
	for _, d := range sortedKeys(pkg.Dependencies) {
		if !isDevOnly(d) {
			deps = append(deps, d)
		}
	}
	return deps, nil
}

// FindDepsDir is the nearest directory at or above startDir (up to rootDir)
// whose package.json has production dependencies. In a monorepo the
// handlers may sit in a subdirectory with its own package.json while the
// root only has workspace devDependencies.
func FindDepsDir(startDir, rootDir string) string {
	dir := startDir
	for {
		if pkg, err := readPackageJSON(dir); err == nil {
			for d := range pkg.Dependencies {
				if !isDevOnly(d) {
					return dir
				}
			}
		}
		if dir == rootDir || filepath.Dir(dir) == dir {
			break
		}
		dir = filepath.Dir(dir)
	}
	return rootDir
}

// ============ entry points ============

// runtimeConditions are the `exports` conditions Node follows at runtime;
// custom ones ("@zod/source") pointing at .ts files are not a problem.
var runtimeConditions = map[string]bool{"import": true, "require": true, "default": true, "node": true}

func extractExportPaths(value any, key string, top bool) []string {
	if !top && !strings.HasPrefix(key, ".") && !runtimeConditions[key] {
		return nil
	}
	switch v := value.(type) {
	case string:
		return []string{v}
	case map[string]any:
		var out []string
		for _, k := range sortedAnyKeys(v) {
			out = append(out, extractExportPaths(v[k], k, false)...)
		}
		return out
	}
	return nil
}

func sortedAnyKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

var rawTS = regexp.MustCompile(`\.(?:ts|tsx|mts|cts)$`)

func isRawTypeScript(p string) bool {
	return rawTS.MatchString(p) && !strings.HasSuffix(p, ".d.ts") && !strings.HasSuffix(p, ".d.mts") && !strings.HasSuffix(p, ".d.cts")
}

func entryPoints(pkg *packageJSON) []string {
	var out []string
	if s, ok := pkg.Main.(string); ok {
		out = append(out, s)
	}
	if s, ok := pkg.Module.(string); ok {
		out = append(out, s)
	}
	out = append(out, extractExportPaths(pkg.Exports, "", true)...)
	return out
}

func tsEntryPoints(pkgDir string) []string {
	pkg, err := readPackageJSON(pkgDir)
	if err != nil {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for _, p := range entryPoints(pkg) {
		if isRawTypeScript(p) && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

// CheckDependencyWarnings reports common package.json mistakes: dev tools in
// `dependencies` (bloat), nothing in `dependencies` while devDependencies
// has packages (missing from the layer), and dependencies whose entry is
// raw TypeScript (Node refuses to strip types under node_modules).
func CheckDependencyWarnings(dir string) []string {
	pkg, err := readPackageJSON(dir)
	if err != nil {
		return nil
	}
	deps := sortedKeys(pkg.Dependencies)
	var warnings []string
	var devInProd []string
	for _, d := range deps {
		if isDevOnly(d) {
			devInProd = append(devInProd, d)
		}
	}
	if len(devInProd) > 0 {
		warnings = append(warnings, fmt.Sprintf(`These packages are in "dependencies" but look like dev tools (they will bloat the Lambda layer): %s. Consider moving them to "devDependencies".`, strings.Join(devInProd, ", ")))
	}
	if len(deps) == 0 && len(pkg.DevDependencies) > 0 {
		warnings = append(warnings, fmt.Sprintf(`"dependencies" is empty but "devDependencies" has %d package(s). Runtime packages must be in "dependencies" to be included in the Lambda layer.`, len(pkg.DevDependencies)))
	}
	for _, d := range deps {
		depDir := packageRealPath(dir, d)
		if depDir == "" {
			continue
		}
		if ts := tsEntryPoints(depDir); len(ts) > 0 {
			warnings = append(warnings, fmt.Sprintf(`Package "%s" has TypeScript entry points (%s) — it will be bundled by esbuild instead of included in the layer.`, d, strings.Join(ts, ", ")))
		}
	}
	return warnings
}

// ============ locating packages ============

// packageRealPath is node_modules/<pkg> under dir with symlinks resolved
// (pnpm links into its store), or "" when absent.
func packageRealPath(dir, pkg string) string {
	p := filepath.Join(dir, "node_modules", pkg)
	if _, err := os.Stat(p); err != nil {
		return ""
	}
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return ""
	}
	return real
}

// findInPnpmStore looks for node_modules/.pnpm/<pkg>@*/node_modules/<pkg>.
func findInPnpmStore(projectDir, pkg string) string {
	pnpmDir := filepath.Join(projectDir, "node_modules", ".pnpm")
	entries, err := os.ReadDir(pnpmDir)
	if err != nil {
		return ""
	}
	prefix := strings.Replace(pkg, "/", "+", 1) + "@"
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), prefix) {
			continue
		}
		candidate := filepath.Join(pnpmDir, e.Name(), "node_modules", pkg)
		if _, err := os.Stat(candidate); err != nil {
			continue
		}
		if real, err := filepath.EvalSymlinks(candidate); err == nil {
			return real
		}
	}
	return ""
}

func findPackagePath(projectDir, pkg string) string {
	if p := packageRealPath(projectDir, pkg); p != "" {
		return p
	}
	return findInPnpmStore(projectDir, pkg)
}

type packageDeps struct {
	required []string
	optional []string
	all      []string
}

func getPackageDeps(pkgDir string) packageDeps {
	pkg, err := readPackageJSON(pkgDir)
	if err != nil {
		return packageDeps{}
	}
	required := sortedKeys(pkg.Dependencies)
	optionalSet := map[string]bool{}
	for _, k := range sortedKeys(pkg.OptionalDependencies) {
		optionalSet[k] = true
	}
	for _, k := range sortedKeys(pkg.PeerDependencies) {
		optionalSet[k] = true
	}
	optional := make([]string, 0, len(optionalSet))
	for k := range optionalSet {
		optional = append(optional, k)
	}
	sort.Strings(optional)
	all := append([]string{}, required...)
	for _, o := range optional {
		if !containsString(all, o) {
			all = append(all, o)
		}
	}
	return packageDeps{required: required, optional: optional, all: all}
}

func containsString(list []string, s string) bool {
	for _, item := range list {
		if item == s {
			return true
		}
	}
	return false
}

// parentNodeModules is the node_modules a package was installed into: for
// pnpm, where its own dependencies sit as siblings.
func parentNodeModules(pkg, realPath string) string {
	if strings.HasPrefix(pkg, "@") {
		return filepath.Dir(filepath.Dir(realPath))
	}
	return filepath.Dir(realPath)
}

// LayerPackages is what CollectLayerPackages found.
type LayerPackages struct {
	// Packages to put in the layer, in discovery order.
	Packages []string
	// ResolvedPaths maps each package to its directory on disk.
	ResolvedPaths map[string]string
	Warnings      []string
}

type collector struct {
	projectDir    string
	visited       []string
	visitedSet    map[string]bool
	resolvedPaths map[string]string
	warnings      []string
}

// collect walks declared dependencies recursively from searchPath, falling
// back to the root node_modules (npm/yarn hoisting) and the pnpm store.
// Missing optional or peer dependencies are expected and skipped quietly.
func (c *collector) collect(deps []string, searchPath string, optionalNames map[string]bool) {
	rootNodeModules := filepath.Join(c.projectDir, "node_modules")
	for _, dep := range deps {
		if c.visitedSet[dep] {
			continue
		}
		realPath := c.realPath(filepath.Join(searchPath, dep), dep)
		if realPath == "" && searchPath != rootNodeModules {
			realPath = c.realPath(filepath.Join(rootNodeModules, dep), dep)
		}
		if realPath == "" {
			realPath = findInPnpmStore(c.projectDir, dep)
		}
		if realPath == "" {
			if !optionalNames[dep] {
				c.warnings = append(c.warnings, fmt.Sprintf(`Package "%s" not found (searched: %s, root node_modules, pnpm store) — entire subtree skipped`, dep, searchPath))
			}
			continue
		}
		c.visitedSet[dep] = true
		c.visited = append(c.visited, dep)
		c.resolvedPaths[dep] = realPath

		pkgDeps := getPackageDeps(realPath)
		if len(pkgDeps.all) == 0 {
			continue
		}
		next := map[string]bool{}
		for k := range optionalNames {
			next[k] = true
		}
		for _, o := range pkgDeps.optional {
			next[o] = true
		}
		c.collect(pkgDeps.all, parentNodeModules(dep, realPath), next)
	}
}

func (c *collector) realPath(candidate, dep string) string {
	if _, err := os.Lstat(candidate); err != nil {
		return ""
	}
	real, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		c.warnings = append(c.warnings, fmt.Sprintf(`realpath failed for "%s" at %s: %v`, dep, candidate, err))
		return ""
	}
	return real
}

// CollectLayerPackages lists every package the production dependencies
// need: their declared dependencies recursively, then a completeness pass
// that adds anything an included package depends on that was missed (pnpm
// may hold several versions of one package with different dependency sets).
// AWS SDK packages are left out (the runtime has them), as are packages
// whose entry is raw TypeScript (esbuild bundles those instead) and anything
// that could not be located on disk.
func CollectLayerPackages(projectDir string, dependencies []string) *LayerPackages {
	if len(dependencies) == 0 {
		return &LayerPackages{Packages: []string{}, ResolvedPaths: map[string]string{}}
	}
	c := &collector{projectDir: projectDir, visitedSet: map[string]bool{}, resolvedPaths: map[string]string{}}
	c.collect(dependencies, filepath.Join(projectDir, "node_modules"), map[string]bool{})

	for changed := true; changed; {
		changed = false
		for _, pkg := range append([]string{}, c.visited...) {
			if isAWSRuntime(pkg) {
				continue
			}
			var pkgPaths []string
			if p := c.resolvedPaths[pkg]; p != "" {
				pkgPaths = append(pkgPaths, p)
			}
			if p := findPackagePath(projectDir, pkg); p != "" && !containsString(pkgPaths, p) {
				pkgPaths = append(pkgPaths, p)
			}
			for _, pkgPath := range pkgPaths {
				pkgDeps := getPackageDeps(pkgPath)
				optional := map[string]bool{}
				for _, o := range pkgDeps.optional {
					optional[o] = true
				}
				for _, dep := range pkgDeps.all {
					if c.visitedSet[dep] || isAWSRuntime(dep) {
						continue
					}
					depPath := findPackagePath(projectDir, dep)
					if depPath == "" {
						inParent := filepath.Join(parentNodeModules(pkg, pkgPath), dep)
						if _, err := os.Lstat(inParent); err == nil {
							if real, err := filepath.EvalSymlinks(inParent); err == nil {
								depPath = real
							}
						}
					}
					if depPath == "" && optional[dep] {
						continue
					}
					c.visitedSet[dep] = true
					c.visited = append(c.visited, dep)
					changed = true
					if depPath != "" {
						c.resolvedPaths[dep] = depPath
					}
				}
			}
		}
	}

	filtered := make([]string, 0, len(c.visited))
	for _, pkg := range c.visited {
		if isAWSRuntime(pkg) {
			continue
		}
		pkgPath := c.resolvedPaths[pkg]
		if pkgPath == "" {
			pkgPath = findPackagePath(projectDir, pkg)
		}
		if pkgPath == "" {
			continue
		}
		if len(tsEntryPoints(pkgPath)) > 0 {
			c.warnings = append(c.warnings, fmt.Sprintf(`Package "%s" has TypeScript entry points — it will be bundled by esbuild instead of included in the layer`, pkg))
			continue
		}
		filtered = append(filtered, pkg)
	}
	return &LayerPackages{Packages: filtered, ResolvedPaths: c.resolvedPaths, Warnings: c.warnings}
}

// ============ hash ============

// ComputeLockfileHash fingerprints the production dependency tree by
// package@version, so the layer is rebuilt when a runtime dependency
// changes and reused otherwise. AWS SDK packages do not count.
func ComputeLockfileHash(projectDir string) (string, error) {
	deps, err := ReadProductionDependencies(projectDir)
	if err != nil {
		return "", err
	}
	if len(deps) == 0 {
		return "", errors.New("no production dependencies")
	}
	c := &collector{projectDir: projectDir, visitedSet: map[string]bool{}, resolvedPaths: map[string]string{}}
	c.collect(deps, filepath.Join(projectDir, "node_modules"), map[string]bool{})

	names := make([]string, 0, len(c.visited))
	for _, pkg := range c.visited {
		if !isAWSRuntime(pkg) {
			names = append(names, pkg)
		}
	}
	sort.Strings(names)
	var versions []string
	for _, pkg := range names {
		pkgPath := c.resolvedPaths[pkg]
		if pkgPath == "" {
			pkgPath = findInPnpmStore(projectDir, pkg)
		}
		if pkgPath == "" {
			pkgPath = packageRealPath(projectDir, pkg)
		}
		if pkgPath == "" {
			continue
		}
		if p, err := readPackageJSON(pkgPath); err == nil && p.Version != "" {
			versions = append(versions, pkg+"@"+p.Version)
		}
	}
	if len(versions) == 0 {
		return "", errors.New("no package versions found")
	}
	content := "packing:" + layerPackingFingerprint + "\n" + strings.Join(versions, "\n")
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])[:8], nil
}

// ============ zip ============

// LayerZip is a packed layer and what went into it.
type LayerZip struct {
	Content          []byte
	IncludedPackages []string
	// SkippedPackages could not be located on disk.
	SkippedPackages []string
}

// CreateLayerZip packs the packages as nodejs/node_modules/<pkg>, using
// resolvedPaths where given and looking the rest up under the project.
func CreateLayerZip(projectDir string, packages []string, resolvedPaths map[string]string) (*LayerZip, error) {
	var buf bytes.Buffer
	w := newZipWriter(&buf)
	out := &LayerZip{IncludedPackages: []string{}, SkippedPackages: []string{}}
	added := map[string]bool{}
	for _, pkg := range packages {
		realPath := resolvedPaths[pkg]
		if realPath == "" {
			realPath = findPackagePath(projectDir, pkg)
		}
		if realPath == "" || added[realPath] {
			if realPath == "" {
				out.SkippedPackages = append(out.SkippedPackages, pkg)
			}
			continue
		}
		added[realPath] = true
		out.IncludedPackages = append(out.IncludedPackages, pkg)
		if err := addDirectory(w, realPath, "nodejs/node_modules/"+pkg, func(rel string) bool { return !shouldIgnoreLayerEntry(rel) }); err != nil {
			return nil, fmt.Errorf("pack %s: %w", pkg, err)
		}
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	out.Content = buf.Bytes()
	return out, nil
}
