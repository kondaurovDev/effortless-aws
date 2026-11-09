package discover

import (
	"strconv"
	"strings"

	"github.com/buke/typescript-go-internal/v7/pkg/ast"
)

// evalLiteral turns a literal expression into a JSON-shaped Go value:
// strings (quoted or template without substitutions), numbers (float64),
// booleans, null, arrays and object literals. Anything that would need
// evaluation — identifiers, calls, spreads, computed keys, templates with
// substitutions — makes it fail, and the caller drops the whole object, the
// way the TypeScript CLI did when `new Function` threw on it.
//
// Type assertions (`as`, `satisfies`, `!`) and parentheses are seen through.
// A property whose value is `undefined` is left out, matching what JSON (and
// vitest's toEqual) make of it.
func evalLiteral(node *ast.Node) (any, bool) {
	node = unwrap(node)
	if node == nil {
		return nil, false
	}
	switch node.Kind {
	case ast.KindStringLiteral, ast.KindNoSubstitutionTemplateLiteral:
		return node.Text(), true
	case ast.KindNumericLiteral:
		return parseNumber(node.Text())
	case ast.KindTrueKeyword:
		return true, true
	case ast.KindFalseKeyword:
		return false, true
	case ast.KindNullKeyword:
		return nil, true
	case ast.KindPrefixUnaryExpression:
		prefix := node.AsPrefixUnaryExpression()
		value, ok := evalLiteral(prefix.Operand)
		if !ok {
			return nil, false
		}
		n, isNumber := value.(float64)
		if !isNumber {
			return nil, false
		}
		switch prefix.Operator {
		case ast.KindMinusToken:
			return -n, true
		case ast.KindPlusToken:
			return n, true
		}
		return nil, false
	case ast.KindArrayLiteralExpression:
		elements := node.AsArrayLiteralExpression().Elements.Nodes
		out := make([]any, 0, len(elements))
		for _, el := range elements {
			value, ok := evalLiteral(el)
			if !ok {
				return nil, false
			}
			out = append(out, value)
		}
		return out, true
	case ast.KindObjectLiteralExpression:
		return evalObject(node)
	}
	return nil, false
}

// evalObject evaluates an object literal to a map. Keys are identifiers,
// string or numeric literals.
func evalObject(node *ast.Node) (map[string]any, bool) {
	out := map[string]any{}
	for _, prop := range node.AsObjectLiteralExpression().Properties.Nodes {
		if prop.Kind != ast.KindPropertyAssignment {
			return nil, false
		}
		key, ok := propertyKey(prop)
		if !ok {
			return nil, false
		}
		init := unwrap(prop.AsPropertyAssignment().Initializer)
		if init != nil && init.Kind == ast.KindIdentifier && init.Text() == "undefined" {
			continue
		}
		value, ok := evalLiteral(init)
		if !ok {
			return nil, false
		}
		out[key] = value
	}
	return out, true
}

// propertyKey is the name of an object-literal member: identifier, string or
// numeric literal. A computed name has no static key.
func propertyKey(prop *ast.Node) (string, bool) {
	name := prop.Name()
	if name == nil {
		return "", false
	}
	switch name.Kind {
	case ast.KindIdentifier, ast.KindStringLiteral, ast.KindNumericLiteral, ast.KindNoSubstitutionTemplateLiteral:
		return name.Text(), true
	}
	return "", false
}

// unwrap sees through parentheses and TypeScript-only wrappers that leave
// the runtime value as it is.
func unwrap(node *ast.Node) *ast.Node {
	for node != nil {
		switch node.Kind {
		case ast.KindParenthesizedExpression, ast.KindAsExpression, ast.KindSatisfiesExpression, ast.KindNonNullExpression:
			node = node.Expression()
		default:
			return node
		}
	}
	return nil
}

// parseNumber reads a JavaScript numeric literal: decimal, hex, octal,
// binary, with `_` separators.
func parseNumber(text string) (any, bool) {
	text = strings.ReplaceAll(text, "_", "")
	if len(text) > 1 && text[0] == '0' {
		switch text[1] {
		case 'x', 'X', 'o', 'O', 'b', 'B':
			n, err := strconv.ParseInt(text, 0, 64)
			if err != nil {
				return nil, false
			}
			return float64(n), true
		}
	}
	n, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return nil, false
	}
	return n, true
}
