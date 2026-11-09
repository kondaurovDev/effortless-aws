// Package config reads the project file, effortless.jsonc (or .json): the
// project name, the default region and stage, and where the handlers are.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/tailscale/hujson"
)

const (
	DefaultStage  = "dev"
	DefaultRegion = "eu-central-1"
)

// FileNames are the config files looked for, in order.
var FileNames = []string{"effortless.jsonc", "effortless.json"}

// legacyFile is the TypeScript config the npm-era CLI read.
const legacyFile = "effortless.config.ts"

// Config is the project file.
type Config struct {
	// Schema is the editor's `$schema` pointer; ignored.
	Schema string `json:"$schema,omitempty"`
	// Name is used for resource naming and tagging: it becomes part of Lambda
	// function names, IAM roles, and so on.
	Name string `json:"name"`
	// Region is the default AWS region; `--region` overrides it.
	Region string `json:"region,omitempty"`
	// Stage is the default deployment stage; `--stage` overrides it.
	Stage string `json:"stage,omitempty"`
	// Handlers are glob patterns, directories or files to scan for handlers.
	Handlers Patterns `json:"handlers,omitempty"`
}

// Patterns is a string or a list of strings in JSON.
type Patterns []string

func (p *Patterns) UnmarshalJSON(data []byte) error {
	var one string
	if err := json.Unmarshal(data, &one); err == nil {
		*p = Patterns{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(data, &many); err != nil {
		return errors.New("handlers must be a string or a list of strings")
	}
	*p = many
	return nil
}

// Loaded is a config with the directory it came from.
type Loaded struct {
	Config *Config
	Dir    string
	Path   string
}

// Load reads the config file in dir. No file is not an error: Config is nil
// then and Dir is dir. A leftover effortless.config.ts is reported with the
// JSON to write instead.
func Load(dir string) (*Loaded, error) {
	for _, name := range FileNames {
		path := filepath.Join(dir, name)
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		cfg, err := Parse(data)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		return &Loaded{Config: cfg, Dir: dir, Path: path}, nil
	}
	if _, err := os.Stat(filepath.Join(dir, legacyFile)); err == nil {
		return nil, fmt.Errorf("%s is no longer read — move its values to effortless.jsonc:\n\n"+
			"  {\n    \"name\": \"my-project\",\n    \"region\": \"eu-central-1\",\n    \"handlers\": [\"src/handlers.ts\"]\n  }\n", legacyFile)
	}
	return &Loaded{Config: nil, Dir: dir}, nil
}

// Parse reads JSON or JSONC (comments, trailing commas). Unknown keys are
// errors, so a typo does not quietly do nothing.
func Parse(data []byte) (*Config, error) {
	standard, err := hujson.Standardize(data)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(standard))
	dec.DisallowUnknownFields()
	var cfg Config
	if err := dec.Decode(&cfg); err != nil {
		return nil, err
	}
	if strings.TrimSpace(cfg.Name) == "" {
		return nil, errors.New(`"name" is required`)
	}
	return &cfg, nil
}

var tsFile = regexp.MustCompile(`\.tsx?$`)

// HandlerPatterns turns the config's handlers into globs: a directory gets
// `/**/*.ts`, a .ts/.tsx file and a glob pass through. Nil when the config
// names none.
func HandlerPatterns(cfg *Config) []string {
	if cfg == nil || len(cfg.Handlers) == 0 {
		return nil
	}
	out := make([]string, 0, len(cfg.Handlers))
	for _, p := range cfg.Handlers {
		if !strings.ContainsAny(p, "*?") && !tsFile.MatchString(p) {
			p = strings.TrimSuffix(p, "/") + "/**/*.ts"
		}
		out = append(out, p)
	}
	return out
}
