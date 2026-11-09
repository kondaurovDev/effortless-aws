package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/kondaurovDev/effortless-aws/internal/version"
)

func TestVersion(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := execute([]string{"--version"}, &out, &errOut); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errOut.String())
	}
	if got, want := out.String(), "eff v"+version.Version+"\n"; got != want {
		t.Fatalf("stdout %q, want %q", got, want)
	}
}

func TestUnknownCommand(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := execute([]string{"nope"}, &out, &errOut); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	if !strings.Contains(errOut.String(), "see --help") {
		t.Fatalf("stderr %q lacks the help pointer", errOut.String())
	}
}
