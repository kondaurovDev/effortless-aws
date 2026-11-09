// Package cli is the eff command line. The subcommands (deploy, status,
// logs, stats, cleanup, layer, config) arrive with the Go port of the
// TypeScript CLI, one module at a time; the root and --version come first.
package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/kondaurovDev/effortless-aws/internal/version"
)

// exitError ends the command with a code; an empty message means everything
// was already printed.
type exitError struct {
	code int
	msg  string
}

func (e *exitError) Error() string { return e.msg }

// fail is a user-facing failure: one line, exit code 1, no stack.
func fail(format string, args ...any) error {
	return &exitError{code: 1, msg: fmt.Sprintf(format, args...)}
}

// Execute runs the command line and returns the process exit code.
func Execute(args []string) int {
	return execute(args, os.Stdout, os.Stderr)
}

func execute(args []string, stdout, stderr io.Writer) int {
	root := newRoot()
	root.SetArgs(args)
	root.SetOut(stdout)
	root.SetErr(stderr)
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	update := make(chan string, 1)
	go func() { update <- checkForUpdate(ctx) }()
	err := root.ExecuteContext(ctx)
	select {
	case latest := <-update:
		if latest != "" {
			printUpdateNote(stderr, latest)
		}
	case <-time.After(200 * time.Millisecond):
	}
	var exit *exitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &exit):
		if exit.msg != "" {
			fmt.Fprintf(stderr, "eff: %s\n", exit.msg)
		}
		return exit.code
	default:
		// Usage errors from argument parsing.
		fmt.Fprintf(stderr, "eff: %s (see --help)\n", err)
		return 1
	}
}

func newRoot() *cobra.Command {
	root := &cobra.Command{
		Use:           "eff",
		Short:         "Code-first AWS Lambda framework: export handlers, deploy with one command.",
		Version:       version.Version,
		Args:          cobra.NoArgs,
		SilenceErrors: true,
		SilenceUsage:  true,
		// Bare `eff` is the help; a non-runnable root would skip Args.
		RunE: func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	root.SetVersionTemplate("eff v{{.Version}}\n")
	root.AddCommand(deployCmd(), statusCmd(), logsCmd(), statsCmd(), cleanupCmd(), layerCmd(), configCmd(), discoverCmd(), buildCmd())
	return root
}
