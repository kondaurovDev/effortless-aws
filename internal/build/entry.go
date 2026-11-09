// Package build turns a discovered handler into what Lambda runs: a
// generated entry point that wraps the user's export with the runtime, an
// esbuild bundle of it, a zip with any static files, and the dependency
// layer the bundle treats as external.
package build

import (
	"fmt"
	"strings"

	"github.com/kondaurovDev/effortless-aws/internal/discover"
)

// GenerateEntryPoint writes the module Lambda loads: it imports the user's
// export, wraps it with the runtime's wrapper for its type, and runs the
// wrapper's preload once at init.
func GenerateEntryPoint(sourcePath, exportName string, typ discover.HandlerType, runtimeDir string) string {
	def := discover.Handlers[typ]
	wrapperPath := def.WrapperPath
	if runtimeDir != "" {
		wrapperPath = strings.Replace(wrapperPath, "~/runtime", runtimeDir, 1)
	}
	importName := exportName
	importStmt := fmt.Sprintf(`import { %s } from "%s";`, exportName, sourcePath)
	if exportName == "default" {
		importName = "__handler"
		importStmt = fmt.Sprintf(`import __handler from "%s";`, sourcePath)
	}
	return fmt.Sprintf("%s\nimport { %s } from \"%s\";\nexport const handler = %s(%s);\nawait handler.__preload?.();\n",
		importStmt, def.WrapperFn, wrapperPath, def.WrapperFn, importName)
}

// GenerateMiddlewareEntryPoint writes a standalone Lambda@Edge module from
// just the middleware function and the imports it uses.
func GenerateMiddlewareEntryPoint(source, runtimeDir string) (entryPoint, exportName string, err error) {
	mw, err := discover.ExtractMiddleware(source)
	if err != nil {
		return "", "", err
	}
	wrapperPath := discover.Handlers[discover.StaticSite].WrapperPath
	if runtimeDir != "" {
		wrapperPath = strings.Replace(wrapperPath, "~/runtime", runtimeDir, 1)
	}
	entryPoint = fmt.Sprintf("%s\nimport { wrapMiddlewareFn } from \"%s\";\nconst __middleware = %s;\nexport const handler = wrapMiddlewareFn(__middleware);\n",
		strings.Join(mw.Imports, "\n"), wrapperPath, mw.FnText)
	return entryPoint, mw.ExportName, nil
}
