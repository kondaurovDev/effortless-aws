package discover

import (
	"fmt"
	"os"
	"sort"

	"github.com/bmatcuk/doublestar/v4"
)

// FileHandlers are the handlers of one type found in one file.
type FileHandlers struct {
	File    string
	Type    HandlerType
	Exports []*ExtractedConfig
}

// Discovered is a project's handlers, in file order then type order.
type Discovered struct {
	Groups []FileHandlers
}

// OfType returns the groups of one handler type.
func (d *Discovered) OfType(typ HandlerType) []FileHandlers {
	var out []FileHandlers
	for _, g := range d.Groups {
		if g.Type == typ {
			out = append(out, g)
		}
	}
	return out
}

// Handler is one export with its file and type: the flat view.
type Handler struct {
	File       string           `json:"file"`
	Type       HandlerType      `json:"type"`
	ExportName string           `json:"exportName"`
	Config     *ExtractedConfig `json:"-"`
}

// Flatten lists every handler across files and types.
func (d *Discovered) Flatten() []Handler {
	var out []Handler
	for _, g := range d.Groups {
		for _, e := range g.Exports {
			out = append(out, Handler{File: g.File, Type: g.Type, ExportName: e.ExportName, Config: e})
		}
	}
	return out
}

// Discover parses the files, extracts their handlers and resolves the
// cross-file references of static-site routes. Directories and missing
// paths are skipped; unreadable files are errors.
func Discover(files []string) (*Discovered, error) {
	out := &Discovered{}
	allExports := map[string]ExportRef{}
	sources := map[string]string{}

	for _, file := range files {
		info, err := os.Stat(file)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		data, err := os.ReadFile(file)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", file, err)
		}
		text := string(data)
		sources[file] = text
		all, err := ExtractAll(text)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
		for _, extracted := range all {
			out.Groups = append(out.Groups, FileHandlers{File: file, Type: extracted.Type, Exports: extracted.Configs})
			for _, config := range extracted.Configs {
				allExports[config.ExportName] = ExportRef{Type: extracted.Type, ExportName: config.ExportName}
			}
		}
	}

	for _, g := range out.OfType(StaticSite) {
		ResolveStaticSiteRoutes(g.Exports, allExports, sources[g.File])
	}
	return out, nil
}

// ExpandPatterns resolves handler globs (`src/**/*.ts`) and plain paths
// against the project directory into a sorted, de-duplicated file list.
func ExpandPatterns(projectDir string, patterns []string) ([]string, error) {
	seen := map[string]bool{}
	var files []string
	for _, pattern := range patterns {
		matches, err := doublestar.FilepathGlob(joinIfRelative(projectDir, pattern))
		if err != nil {
			return nil, fmt.Errorf("pattern %q: %w", pattern, err)
		}
		for _, m := range matches {
			if !seen[m] {
				seen[m] = true
				files = append(files, m)
			}
		}
	}
	sort.Strings(files)
	return files, nil
}
