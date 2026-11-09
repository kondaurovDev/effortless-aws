package discover

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/buke/typescript-go-internal/v7/pkg/ast"
	"github.com/buke/typescript-go-internal/v7/pkg/core"
	"github.com/buke/typescript-go-internal/v7/pkg/parser"
	"github.com/buke/typescript-go-internal/v7/pkg/scanner"
	"github.com/buke/typescript-go-internal/v7/pkg/tspath"
)

// source is one parsed file: the tree plus the text, for slices of it.
type source struct {
	file *ast.SourceFile
	text string
}

func parseSource(text string) *source {
	file := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/input.ts",
		Path:     tspath.Path("/input.ts"),
	}, text, core.ScriptKindTS)
	return &source{file: file, text: text}
}

// textOf is the node's source text, trivia excluded.
func (s *source) textOf(node *ast.Node) string {
	return scanner.GetTextOfNodeFromSourceText(s.text, node, false)
}

// ============ Public ============

// NonLiteralError is a config option the deploy cannot read statically.
type NonLiteralError struct {
	Export string
	Method string
	Key    string
	Line   int
}

func (e *NonLiteralError) Error() string {
	return fmt.Sprintf("%s: option %q of %s(...) on line %d is not a literal — configs are read statically, write the value inline",
		e.Export, e.Key, e.Method, e.Line)
}

// ExtractConfigs returns the finalized handlers of one type exported by the
// source.
func ExtractConfigs(text string, typ HandlerType) ([]*ExtractedConfig, error) {
	src := parseSource(text)
	var out []*ExtractedConfig
	for _, chain := range findExportedChains(src) {
		if chain.typ != typ || !isFinalized(chain.typ, chain.steps) {
			continue
		}
		config, err := processChain(src, chain)
		if err != nil {
			return nil, err
		}
		out = append(out, config)
	}
	return out, nil
}

// Extracted is every finalized handler of one type found in a source.
type Extracted struct {
	Type    HandlerType
	Configs []*ExtractedConfig
}

// ExtractAll returns the finalized handlers of every type exported by the
// source, grouped by type in order of first appearance.
func ExtractAll(text string) ([]Extracted, error) {
	src := parseSource(text)
	var out []Extracted
	index := map[HandlerType]int{}
	for _, chain := range findExportedChains(src) {
		if !isFinalized(chain.typ, chain.steps) {
			continue
		}
		config, err := processChain(src, chain)
		if err != nil {
			return nil, err
		}
		i, seen := index[chain.typ]
		if !seen {
			index[chain.typ] = len(out)
			out = append(out, Extracted{Type: chain.typ})
			i = len(out) - 1
		}
		out[i].Configs = append(out[i].Configs, config)
	}
	return out, nil
}

// ResolveStaticSiteRoutes turns the identifiers in a site's `.route()` calls
// into export names (following imports from other files) and sorts them into
// API routes and bucket routes.
func ResolveStaticSiteRoutes(sites []*ExtractedConfig, allExports map[string]ExportRef, text string) {
	src := parseSource(text)
	for _, site := range sites {
		apiRoutes := []APIRouteEntry{}
		bucketRoutes := []BucketRouteEntry{}
		for _, route := range site.APIRoutes {
			exportName := resolveIdentifierToExport(route.HandlerExport, src, allExports)
			ref, known := allExports[exportName]
			if known && ref.Type == Bucket {
				access := route.Access
				if access == "" {
					access = "public"
				}
				bucketRoutes = append(bucketRoutes, BucketRouteEntry{Pattern: route.Pattern, BucketExportName: exportName, Access: access})
			} else {
				apiRoutes = append(apiRoutes, APIRouteEntry{Pattern: route.Pattern, HandlerExport: exportName})
			}
		}
		site.APIRoutes = apiRoutes
		site.BucketRoutes = bucketRoutes
	}
}

// ============ Chain walking ============

type chainStep struct {
	method string
	args   []*ast.Node
}

type exportedChain struct {
	exportName string
	typ        HandlerType
	steps      []chainStep
}

// walkChain reads a builder chain from its outermost call down to the
// define* root: `defineApi(a).deps(b).get(c)` gives the steps defineApi,
// deps, get. The factory form `defineApp()(options)` is a root too.
func walkChain(src *source, node *ast.Node) (HandlerType, []chainStep, bool) {
	var steps []chainStep
	current := node
	for current != nil && current.Kind == ast.KindCallExpression {
		expr := current.Expression()
		args := current.Arguments()
		if expr.Kind == ast.KindPropertyAccessExpression {
			steps = prepend(steps, chainStep{method: expr.Name().Text(), args: args})
			current = expr.Expression()
			continue
		}
		if typ, ok := resolveDefineFn(src, bareName(src, expr)); ok {
			return typ, prepend(steps, chainStep{method: bareName(src, expr), args: args}), true
		}
		// Factory pattern: defineApp()(options).
		if expr.Kind == ast.KindCallExpression {
			inner := expr.Expression()
			if typ, ok := resolveDefineFn(src, bareName(src, inner)); ok {
				return typ, prepend(steps, chainStep{method: bareName(src, inner), args: args}), true
			}
		}
		return "", nil, false
	}
	return "", nil, false
}

func prepend(steps []chainStep, step chainStep) []chainStep {
	return append([]chainStep{step}, steps...)
}

// bareName is the last segment of a callee: `ns.defineApi` → "defineApi".
func bareName(src *source, expr *ast.Node) string {
	switch expr.Kind {
	case ast.KindIdentifier:
		return expr.Text()
	case ast.KindPropertyAccessExpression:
		return expr.Name().Text()
	}
	text := src.textOf(expr)
	if dot := strings.LastIndex(text, "."); dot != -1 {
		return text[dot+1:]
	}
	return text
}

// importSpec is one named import: `import { a as b }` has imported "a" and
// local "b".
type importSpec struct {
	imported string
	local    string
}

// imports reads the file's import declarations: module → specifiers and the
// default import's local name.
type importDecl struct {
	module      string
	named       []importSpec
	defaultName string
}

func (s *source) imports() []importDecl {
	var out []importDecl
	for _, stmt := range s.file.Statements.Nodes {
		if stmt.Kind != ast.KindImportDeclaration {
			continue
		}
		decl := importDecl{module: stmt.ModuleSpecifier().Text()}
		if clause := stmt.ImportClause(); clause != nil {
			if name := clause.Name(); name != nil {
				decl.defaultName = name.Text()
			}
			if bindings := clause.AsImportClause().NamedBindings; bindings != nil && bindings.Kind == ast.KindNamedImports {
				for _, spec := range bindings.AsNamedImports().Elements.Nodes {
					local := spec.Name().Text()
					imported := local
					if prop := spec.PropertyName(); prop != nil {
						imported = prop.Text()
					}
					decl.named = append(decl.named, importSpec{imported: imported, local: local})
				}
			}
		}
		out = append(out, decl)
	}
	return out
}

// resolveDefineFn says which handler type a local name is, if it was
// imported from "effortless-aws" as a define* function.
func resolveDefineFn(src *source, fnName string) (HandlerType, bool) {
	for _, imp := range src.imports() {
		if imp.module != "effortless-aws" {
			continue
		}
		for _, spec := range imp.named {
			if spec.local != fnName {
				continue
			}
			if typ, ok := defineFnToType[spec.imported]; ok {
				return typ, true
			}
		}
	}
	return "", false
}

// ============ Extractors ============

// badOption is a config member that is not a literal: which, and where.
type badOption struct {
	key  string
	node *ast.Node
}

// extractStaticConfig evaluates an object-literal argument, leaving out the
// function-valued properties (handlers, schemas, setup) that are the
// runtime's business. A non-object argument gives an empty config; a member
// that is not a literal is reported.
func extractStaticConfig(arg *ast.Node) (map[string]any, *badOption) {
	arg = unwrap(arg)
	if arg == nil || arg.Kind != ast.KindObjectLiteralExpression {
		return map[string]any{}, nil
	}
	out := map[string]any{}
	for _, prop := range arg.AsObjectLiteralExpression().Properties.Nodes {
		if prop.Kind != ast.KindPropertyAssignment {
			key, _ := propertyKey(prop)
			return nil, &badOption{key: key, node: prop}
		}
		init := unwrap(prop.AsPropertyAssignment().Initializer)
		if init != nil && (init.Kind == ast.KindArrowFunction || init.Kind == ast.KindFunctionExpression) {
			continue
		}
		key, ok := propertyKey(prop)
		if !ok {
			return nil, &badOption{node: prop}
		}
		if init != nil && init.Kind == ast.KindIdentifier && init.Text() == "undefined" {
			continue
		}
		value, ok := evalLiteral(init)
		if !ok {
			return nil, &badOption{key: key, node: prop}
		}
		out[key] = value
	}
	return out, nil
}

// lineOf is the 1-based line a node starts on.
func (s *source) lineOf(node *ast.Node) int {
	pos := scanner.SkipTrivia(s.text, node.Pos())
	if pos > len(s.text) {
		pos = len(s.text)
	}
	return 1 + strings.Count(s.text[:pos], "\n")
}

// extractDepsKeys reads the property names of the object a `.deps()`
// callback returns.
func extractDepsKeys(arg *ast.Node) []string {
	obj := findObjectLiteralInFnBody(arg)
	if obj == nil {
		return nil
	}
	var keys []string
	for _, prop := range obj.AsObjectLiteralExpression().Properties.Nodes {
		switch prop.Kind {
		case ast.KindShorthandPropertyAssignment, ast.KindPropertyAssignment:
			if key, ok := propertyKey(prop); ok {
				keys = append(keys, key)
			}
		}
	}
	return keys
}

// findObjectLiteralInFnBody is the object literal an arrow function or
// function expression returns: `() => ({...})`, `() => { return {...} }` or
// a bare `() => {...}` that parses as an object.
func findObjectLiteralInFnBody(node *ast.Node) *ast.Node {
	if node == nil {
		return nil
	}
	if node.Kind != ast.KindArrowFunction && node.Kind != ast.KindFunctionExpression {
		return nil
	}
	body := node.Body()
	if body == nil {
		return nil
	}
	switch body.Kind {
	case ast.KindParenthesizedExpression:
		if inner := unwrap(body); inner != nil && inner.Kind == ast.KindObjectLiteralExpression {
			return inner
		}
	case ast.KindBlock:
		for _, stmt := range body.AsBlock().Statements.Nodes {
			if stmt.Kind != ast.KindReturnStatement {
				continue
			}
			if expr := unwrap(stmt.Expression()); expr != nil && expr.Kind == ast.KindObjectLiteralExpression {
				return expr
			}
			return nil
		}
	case ast.KindObjectLiteralExpression:
		return body
	}
	return nil
}

var camelBoundary = regexp.MustCompile(`([a-z0-9])([A-Z])`)

func toKebabCase(s string) string {
	return strings.ToLower(camelBoundary.ReplaceAllString(s, "$1-$2"))
}

// extractSecretEntries reads the `defineSecret()` calls in the object a
// `.config()` callback returns.
func extractSecretEntries(src *source, arg *ast.Node) []SecretEntry {
	obj := findObjectLiteralInFnBody(arg)
	if obj == nil {
		return nil
	}
	var entries []SecretEntry
	for _, prop := range obj.AsObjectLiteralExpression().Properties.Nodes {
		if prop.Kind != ast.KindPropertyAssignment {
			continue
		}
		propName, ok := propertyKey(prop)
		if !ok {
			continue
		}
		call := unwrap(prop.AsPropertyAssignment().Initializer)
		if call == nil || call.Kind != ast.KindCallExpression || bareName(src, call.Expression()) != "defineSecret" {
			continue
		}
		entry := SecretEntry{PropName: propName, SSMKey: toKebabCase(propName)}
		if args := call.Arguments(); len(args) > 0 {
			opts, _ := evalLiteral(args[0])
			if m, isMap := opts.(map[string]any); isMap {
				if key, isString := m["key"].(string); isString && key != "" {
					entry.SSMKey = key
				}
				if generate, isString := m["generate"].(string); isString && generate != "" {
					entry.Generate = generate
				}
			}
		}
		entries = append(entries, entry)
	}
	return entries
}

// extractLambdaOptions reads `.setup({...})` or `.setup(fn, {...})`.
func extractLambdaOptions(args []*ast.Node) (map[string]any, *badOption) {
	if len(args) == 0 {
		return nil, nil
	}
	first := unwrap(args[0])
	if first == nil {
		return nil, nil
	}
	if first.Kind == ast.KindObjectLiteralExpression {
		return extractStaticConfig(first)
	}
	if len(args) >= 2 && (first.Kind == ast.KindArrowFunction || first.Kind == ast.KindFunctionExpression) {
		if second := unwrap(args[1]); second != nil && second.Kind == ast.KindObjectLiteralExpression {
			return extractStaticConfig(second)
		}
	}
	return nil, nil
}

// extractRoutePath reads the `path` of an API route definition.
func extractRoutePath(args []*ast.Node) (string, bool) {
	if len(args) == 0 {
		return "", false
	}
	def := unwrap(args[0])
	if def == nil || def.Kind != ast.KindObjectLiteralExpression {
		return "", false
	}
	for _, prop := range def.AsObjectLiteralExpression().Properties.Nodes {
		if prop.Kind != ast.KindPropertyAssignment {
			continue
		}
		if key, ok := propertyKey(prop); !ok || key != "path" {
			continue
		}
		if init := unwrap(prop.AsPropertyAssignment().Initializer); init != nil && isStringLiteral(init) {
			return init.Text(), true
		}
	}
	return "", false
}

type siteRoute struct {
	pattern    string
	originName string
	access     string
}

// extractStaticSiteRoute reads `.route(pattern, handler, { access })`.
func extractStaticSiteRoute(src *source, args []*ast.Node) (siteRoute, bool) {
	if len(args) < 2 {
		return siteRoute{}, false
	}
	pattern := unwrap(args[0])
	if pattern == nil || !isStringLiteral(pattern) {
		return siteRoute{}, false
	}
	route := siteRoute{pattern: pattern.Text(), originName: src.textOf(args[1])}
	if len(args) >= 3 {
		if opts := unwrap(args[2]); opts != nil && opts.Kind == ast.KindObjectLiteralExpression {
			for _, prop := range opts.AsObjectLiteralExpression().Properties.Nodes {
				if prop.Kind != ast.KindPropertyAssignment {
					continue
				}
				if key, ok := propertyKey(prop); !ok || key != "access" {
					continue
				}
				if init := unwrap(prop.AsPropertyAssignment().Initializer); init != nil && isStringLiteral(init) {
					route.access = init.Text()
				}
			}
		}
	}
	return route, true
}

func isStringLiteral(node *ast.Node) bool {
	return node.Kind == ast.KindStringLiteral || node.Kind == ast.KindNoSubstitutionTemplateLiteral
}

// ============ Chain analysis ============

var apiRouteMethods = map[string]bool{"get": true, "post": true, "put": true, "patch": true, "delete": true}
var mcpEntryMethods = map[string]bool{"tool": true, "resource": true, "prompt": true}

// findExportedChains collects every exported define* chain: `export const x
// = defineX(...)...` and `export default defineX(...)...`.
func findExportedChains(src *source) []exportedChain {
	var out []exportedChain
	for _, stmt := range src.file.Statements.Nodes {
		switch stmt.Kind {
		case ast.KindVariableStatement:
			if stmt.ModifierFlags()&ast.ModifierFlagsExport == 0 {
				continue
			}
			for _, decl := range stmt.AsVariableStatement().DeclarationList.AsVariableDeclarationList().Declarations.Nodes {
				name := decl.Name()
				init := decl.Initializer()
				if name == nil || name.Kind != ast.KindIdentifier || init == nil {
					continue
				}
				if typ, steps, ok := walkChain(src, init); ok {
					out = append(out, exportedChain{exportName: name.Text(), typ: typ, steps: steps})
				}
			}
		case ast.KindExportAssignment:
			if stmt.AsExportAssignment().IsExportEquals {
				continue
			}
			if typ, steps, ok := walkChain(src, stmt.Expression()); ok {
				out = append(out, exportedChain{exportName: "default", typ: typ, steps: steps})
			}
		}
	}
	return out
}

// isFinalized says the chain ends in something deployable: a handler
// method, an API route, an MCP entry or `.build()`. Apps and mailers are
// complete as declared.
func isFinalized(typ HandlerType, steps []chainStep) bool {
	if typ == App || typ == Mailer {
		return true
	}
	def := Handlers[typ]
	for _, step := range steps {
		if contains(def.HandlerProps, step.method) {
			return true
		}
		if typ == API && apiRouteMethods[step.method] {
			return true
		}
		if typ == MCP && mcpEntryMethods[step.method] {
			return true
		}
		if step.method == "build" {
			return true
		}
	}
	return false
}

func contains(list []string, s string) bool {
	for _, item := range list {
		if item == s {
			return true
		}
	}
	return false
}

// processChain reads the chain's steps into an ExtractedConfig.
func processChain(src *source, chain exportedChain) (*ExtractedConfig, error) {
	def := Handlers[chain.typ]
	root := chain.steps[0]
	var rootArg *ast.Node
	if len(root.args) > 0 {
		rootArg = root.args[0]
	}
	nonLiteral := func(method string, bad *badOption) error {
		return &NonLiteralError{Export: chain.exportName, Method: method, Key: bad.key, Line: src.lineOf(bad.node)}
	}
	config, bad := extractStaticConfig(rootArg)
	if bad != nil {
		return nil, nonLiteral(root.method, bad)
	}
	out := &ExtractedConfig{
		ExportName:    chain.exportName,
		Config:        config,
		DepsKeys:      []string{},
		SecretEntries: []SecretEntry{},
		StaticGlobs:   []string{},
		RoutePatterns: []string{},
		APIRoutes:     []APIRouteEntry{},
		BucketRoutes:  []BucketRouteEntry{},
	}

	for _, step := range chain.steps[1:] {
		switch step.method {
		case "deps":
			if len(step.args) > 0 {
				if keys := extractDepsKeys(step.args[0]); keys != nil {
					out.DepsKeys = keys
				}
			}
		case "config":
			if len(step.args) > 0 {
				if entries := extractSecretEntries(src, step.args[0]); entries != nil {
					out.SecretEntries = entries
				}
			}
		case "include":
			if len(step.args) > 0 {
				if arg := unwrap(step.args[0]); arg != nil && isStringLiteral(arg) {
					out.StaticGlobs = append(out.StaticGlobs, arg.Text())
				}
			}
		case "setup":
			options, bad := extractLambdaOptions(step.args)
			if bad != nil {
				return nil, nonLiteral(step.method, bad)
			}
			mergeSection(out.Config, "lambda", options)
		case "stream", "poller":
			if (step.method == "stream" && chain.typ != Table) || (step.method == "poller" && chain.typ != Queue) || len(step.args) == 0 {
				break
			}
			options, bad := extractStaticConfig(step.args[0])
			if bad != nil {
				return nil, nonLiteral(step.method, bad)
			}
			mergeSection(out.Config, step.method, options)
		case "route":
			if route, ok := extractStaticSiteRoute(src, step.args); ok {
				out.RoutePatterns = append(out.RoutePatterns, route.pattern)
				out.APIRoutes = append(out.APIRoutes, APIRouteEntry{Pattern: route.pattern, HandlerExport: route.originName, Access: route.access})
			}
		case "build":
			// Resource-only: nothing to record.
		case "middleware":
			out.HasHandler = true
		default:
			if contains(def.HandlerProps, step.method) {
				out.HasHandler = true
			}
			if chain.typ == API && apiRouteMethods[step.method] {
				out.HasHandler = true
				if path, ok := extractRoutePath(step.args); ok {
					out.RoutePatterns = append(out.RoutePatterns, strings.ToUpper(step.method)+" "+path)
				}
			}
			if chain.typ == MCP && mcpEntryMethods[step.method] {
				out.HasHandler = true
			}
		}
	}
	return out, nil
}

// mergeSection folds options into config[key], keeping what earlier calls
// put there (two `.poller()` calls add up).
func mergeSection(config map[string]any, key string, options map[string]any) {
	if len(options) == 0 {
		return
	}
	section, _ := config[key].(map[string]any)
	merged := make(map[string]any, len(section)+len(options))
	for k, v := range section {
		merged[k] = v
	}
	for k, v := range options {
		merged[k] = v
	}
	config[key] = merged
}

// ============ Identifier resolution ============

// resolveIdentifierToExport maps a local identifier to the export name it
// stands for: itself when the file exports it, the imported name when it
// came through `import { x as y }`, "default" for a default import.
func resolveIdentifierToExport(name string, src *source, allExports map[string]ExportRef) string {
	if _, ok := allExports[name]; ok {
		return name
	}
	for _, imp := range src.imports() {
		if imp.module == "effortless-aws" {
			continue
		}
		for _, spec := range imp.named {
			if spec.local == name {
				if _, ok := allExports[spec.imported]; ok {
					return spec.imported
				}
			}
		}
		if imp.defaultName == name {
			if _, ok := allExports["default"]; ok {
				return "default"
			}
		}
	}
	return name
}
