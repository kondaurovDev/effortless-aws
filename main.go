// Command eff deploys effortless-aws projects: it reads the handlers a
// project exports, bundles them, provisions the AWS resources they need and
// wires the permissions — the TypeScript stays the single source of truth.
package main

import (
	"os"

	"github.com/kondaurovDev/effortless-aws/internal/cli"
)

func main() {
	os.Exit(cli.Execute(os.Args[1:]))
}
