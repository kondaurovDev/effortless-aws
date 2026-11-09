package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestHandlerPatterns(t *testing.T) {
	cfg := func(handlers ...string) *Config { return &Config{Name: "test", Handlers: handlers} }
	cases := []struct {
		name string
		cfg  *Config
		want []string
	}{
		{"nil config", nil, nil},
		{"no handlers", &Config{Name: "test"}, nil},
		{"empty list", cfg(), nil},
		{"bare directory", cfg("src"), []string{"src/**/*.ts"}},
		{"directory path", cfg("src/handlers"), []string{"src/handlers/**/*.ts"}},
		{"trailing slash", cfg("src/handlers/"), []string{"src/handlers/**/*.ts"}},
		{"several directories", cfg("src", "lib"), []string{"src/**/*.ts", "lib/**/*.ts"}},
		{"ts file", cfg("src/handlers.ts"), []string{"src/handlers.ts"}},
		{"tsx file", cfg("src/handlers.tsx"), []string{"src/handlers.tsx"}},
		{"several files", cfg("src/api.ts", "src/stream.ts"), []string{"src/api.ts", "src/stream.ts"}},
		{"star glob", cfg("src/**/*.ts"), []string{"src/**/*.ts"}},
		{"question glob", cfg("src/handler?.ts"), []string{"src/handler?.ts"}},
		{"mixed", cfg("src/handlers", "src/api.ts", "lib/**/*.ts"), []string{"src/handlers/**/*.ts", "src/api.ts", "lib/**/*.ts"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := HandlerPatterns(c.cfg); !reflect.DeepEqual(got, c.want) {
				t.Fatalf("got %v, want %v", got, c.want)
			}
		})
	}
}

func TestParse(t *testing.T) {
	cfg, err := Parse([]byte(`{
		// the docs site
		"name": "effortless-docs",
		"region": "eu-central-1",
		"handlers": "src/handlers.ts",
	}`))
	if err != nil {
		t.Fatal(err)
	}
	want := &Config{Name: "effortless-docs", Region: "eu-central-1", Handlers: Patterns{"src/handlers.ts"}}
	if !reflect.DeepEqual(cfg, want) {
		t.Fatalf("got %+v, want %+v", cfg, want)
	}

	if _, err := Parse([]byte(`{"name": "x", "handler": ["a"]}`)); err == nil || !strings.Contains(err.Error(), "handler") {
		t.Fatalf("unknown key should be reported, got %v", err)
	}
	if _, err := Parse([]byte(`{"region": "eu-central-1"}`)); err == nil {
		t.Fatal("missing name should be reported")
	}
}

func TestLoad(t *testing.T) {
	dir := t.TempDir()
	loaded, err := Load(dir)
	if err != nil || loaded.Config != nil || loaded.Dir != dir {
		t.Fatalf("empty dir: %+v, %v", loaded, err)
	}

	if err := os.WriteFile(filepath.Join(dir, "effortless.config.ts"), []byte("export default {}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "effortless.jsonc") {
		t.Fatalf("legacy config should point at the JSON file, got %v", err)
	}

	if err := os.WriteFile(filepath.Join(dir, "effortless.jsonc"), []byte(`{"name": "p", "handlers": ["src"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	loaded, err = Load(dir)
	if err != nil || loaded.Config == nil || loaded.Config.Name != "p" {
		t.Fatalf("jsonc config: %+v, %v", loaded, err)
	}
}
