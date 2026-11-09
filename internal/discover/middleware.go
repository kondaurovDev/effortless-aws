package discover

import (
	"errors"
	"strings"

	"github.com/buke/typescript-go-internal/v7/pkg/ast"
)

// Middleware is a static site's `.middleware(fn)` lifted out of its file:
// the function's source, the imports it uses and the export it belongs to.
// Lambda@Edge gets a bundle of just this, not the whole handler module with
// its HTTP clients and friends.
type Middleware struct {
	ExportName string
	// FnText is the middleware function as written.
	FnText string
	// Imports are the import declarations the function refers to, verbatim.
	Imports []string
}

// ErrNoMiddleware says the source has no exported defineStaticSite chain
// with a `.middleware()`.
var ErrNoMiddleware = errors.New("could not extract middleware function from source")

// ExtractMiddleware finds the first exported defineStaticSite chain with a
// `.middleware(fn)` step.
func ExtractMiddleware(text string) (*Middleware, error) {
	src := parseSource(text)
	for _, stmt := range src.file.Statements.Nodes {
		switch stmt.Kind {
		case ast.KindVariableStatement:
			if stmt.ModifierFlags()&ast.ModifierFlagsExport == 0 {
				continue
			}
			for _, decl := range stmt.AsVariableStatement().DeclarationList.AsVariableDeclarationList().Declarations.Nodes {
				name := decl.Name()
				if name == nil || name.Kind != ast.KindIdentifier || decl.Initializer() == nil {
					continue
				}
				if fn := middlewareInChain(src, decl.Initializer()); fn != nil {
					return src.middleware(name.Text(), fn), nil
				}
			}
		case ast.KindExportAssignment:
			if stmt.AsExportAssignment().IsExportEquals {
				continue
			}
			if fn := middlewareInChain(src, stmt.Expression()); fn != nil {
				return src.middleware("default", fn), nil
			}
		}
	}
	return nil, ErrNoMiddleware
}

// middlewareInChain walks a call chain whose root is defineStaticSite and
// returns the argument of its `.middleware()` step.
func middlewareInChain(src *source, node *ast.Node) *ast.Node {
	var fn *ast.Node
	current := node
	for current != nil && current.Kind == ast.KindCallExpression {
		expr := current.Expression()
		if expr.Kind == ast.KindPropertyAccessExpression {
			if expr.Name().Text() == "middleware" && fn == nil {
				if args := current.Arguments(); len(args) > 0 {
					fn = args[0]
				}
			}
			current = expr.Expression()
			continue
		}
		if bareName(src, expr) == Handlers[StaticSite].DefineFn {
			return fn
		}
		return nil
	}
	return nil
}

// middleware builds the result: the function text and the imports whose
// local names occur in it.
func (s *source) middleware(exportName string, fn *ast.Node) *Middleware {
	fnText := s.textOf(fn)
	var imports []string
	for _, stmt := range s.file.Statements.Nodes {
		if stmt.Kind != ast.KindImportDeclaration {
			continue
		}
		if s.importUsedBy(stmt, fnText) {
			imports = append(imports, s.textOf(stmt))
		}
	}
	return &Middleware{ExportName: exportName, FnText: fnText, Imports: imports}
}

// importUsedBy says whether any local name the import declares appears in
// the text — the same substring test the TypeScript CLI made.
func (s *source) importUsedBy(decl *ast.Node, text string) bool {
	clause := decl.ImportClause()
	if clause == nil {
		return false
	}
	if name := clause.Name(); name != nil && strings.Contains(text, name.Text()) {
		return true
	}
	bindings := clause.AsImportClause().NamedBindings
	if bindings == nil {
		return false
	}
	switch bindings.Kind {
	case ast.KindNamedImports:
		for _, spec := range bindings.AsNamedImports().Elements.Nodes {
			if strings.Contains(text, spec.Name().Text()) {
				return true
			}
		}
	case ast.KindNamespaceImport:
		if name := bindings.Name(); name != nil && strings.Contains(text, name.Text()) {
			return true
		}
	}
	return false
}
