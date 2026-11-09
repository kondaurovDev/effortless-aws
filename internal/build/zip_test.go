package build

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
)

// zipEntries lists an archive's file names.
func zipEntries(t *testing.T, content []byte) []string {
	t.Helper()
	r, err := zip.NewReader(bytes.NewReader(content), int64(len(content)))
	if err != nil {
		t.Fatalf("not a zip: %v", err)
	}
	var names []string
	for _, f := range r.File {
		names = append(names, f.Name)
	}
	sort.Strings(names)
	return names
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestZip(t *testing.T) {
	content, err := Zip("export const handler = 1;", "", []StaticFile{{Content: []byte("hi"), ZipPath: "static/hello.txt"}})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(content, []byte("PK")) {
		t.Fatal("no zip signature")
	}
	if got := zipEntries(t, content); !reflect.DeepEqual(got, []string{"index.mjs", "static/hello.txt"}) {
		t.Fatalf("entries %v", got)
	}
	again, _ := Zip("export const handler = 1;", "", []StaticFile{{Content: []byte("hi"), ZipPath: "static/hello.txt"}})
	if !bytes.Equal(content, again) {
		t.Fatal("zip is not deterministic")
	}
}

func TestResolveStaticFiles(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "templates", "a.ejs"), "a")
	writeFile(t, filepath.Join(dir, "templates", "nested", "b.ejs"), "b")
	writeFile(t, filepath.Join(dir, "hello.txt"), "hello")

	got, err := ResolveStaticFiles([]string{"/hello.txt", "templates", "missing.txt"}, dir)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, f := range got.Files {
		paths = append(paths, f.ZipPath)
	}
	sort.Strings(paths)
	if !reflect.DeepEqual(paths, []string{"hello.txt", "templates/a.ejs", "templates/nested/b.ejs"}) {
		t.Fatalf("paths %v", paths)
	}
	if !reflect.DeepEqual(got.Missing, []string{"missing.txt"}) {
		t.Fatalf("missing %v", got.Missing)
	}
}

func TestDetectAssetPatterns(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "_nuxt", "x.js"), "")
	writeFile(t, filepath.Join(dir, "favicon.ico"), "")
	got, err := DetectAssetPatterns(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"/_nuxt/*", "/favicon.ico"}) {
		t.Fatalf("patterns %v", got)
	}
	none, err := DetectAssetPatterns(filepath.Join(dir, "nope"))
	if err != nil || len(none) != 0 {
		t.Fatalf("missing dir: %v %v", none, err)
	}
}

func TestZipDirectory(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "index.mjs"), "x")
	writeFile(t, filepath.Join(dir, "chunks", "a.mjs"), "y")
	content, err := ZipDirectory(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := zipEntries(t, content); !reflect.DeepEqual(got, []string{"chunks/a.mjs", "index.mjs"}) {
		t.Fatalf("entries %v", got)
	}
}
