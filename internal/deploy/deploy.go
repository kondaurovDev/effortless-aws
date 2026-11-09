// Package deploy turns discovered handlers into AWS resources: for each
// handler type the resources it needs (a Lambda with its role, a table, a
// queue, a bucket, a distribution...), created or updated idempotently and
// in parallel, with deps resolved to environment variables and IAM
// permissions, secrets checked in SSM, and the dependency layer shared by
// every Lambda of the stage.
package deploy

import (
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"github.com/kondaurovDev/effortless-aws/internal/discover"
)

// Input is one deploy run.
type Input struct {
	ProjectDir string
	// Patterns are the handler files or globs to discover.
	Patterns []string
	Project  string
	Stage    string
	Region   string
	// NoSites skips static sites.
	NoSites bool
	Verbose bool
	// DryRun discovers, validates and bundles without touching AWS.
	DryRun bool
	// Only, when set, deploys just the handlers it selects; discovery still
	// covers everything, so deps resolve.
	Only *Filter
	// Out receives progress and summaries; nil means stdout.
	Out io.Writer
}

// Filter selects handlers by export name or by source file.
type Filter struct {
	Name string
	File string
}

func (f *Filter) matches(h discover.Handler) bool {
	if f == nil {
		return true
	}
	if f.Name != "" && h.ExportName != f.Name {
		return false
	}
	if f.File != "" && h.File != f.File {
		return false
	}
	return true
}

// Concurrency is how many handlers deploy at once.
const Concurrency = 5

// Reporter collects what the deploy wants to say after the progress lines:
// warnings, the deploy log, and the bundles written to the state directory.
type Reporter struct {
	mu       sync.Mutex
	warnings []string
	log      []string
	bundles  map[string]string
}

func newReporter() *Reporter {
	return &Reporter{bundles: map[string]string{}}
}

// Warn defers a warning to the end of the deploy.
func (r *Reporter) Warn(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.warnings = append(r.warnings, fmt.Sprintf(format, args...))
}

// Log appends a timestamped line to the deploy log.
func (r *Reporter) Log(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.log = append(r.log, time.Now().UTC().Format(time.RFC3339Nano)+" "+fmt.Sprintf(format, args...))
}

// Bundle records a handler's bundled code.
func (r *Reporter) Bundle(name, code string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.bundles[name] = code
}

// Warnings lists the deferred warnings.
func (r *Reporter) Warnings() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string{}, r.warnings...)
}

func (in *Input) out() io.Writer {
	if in.Out != nil {
		return in.Out
	}
	return os.Stdout
}
