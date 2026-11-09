package build

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// fixedDate makes archives deterministic: the same content zips to the
// same bytes, so a hash of the zip means something.
var fixedDate = time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC)

// StaticFile is a file bundled into a handler's zip next to its code.
type StaticFile struct {
	Content []byte
	// ZipPath is the path inside the archive, relative to the project.
	ZipPath string
}

// newZipWriter is a zip writer at the best deflate level.
func newZipWriter(buf *bytes.Buffer) *zip.Writer {
	w := zip.NewWriter(buf)
	w.RegisterCompressor(zip.Deflate, func(out io.Writer) (io.WriteCloser, error) {
		return flate.NewWriter(out, flate.BestCompression)
	})
	return w
}

func addZipEntry(w *zip.Writer, name string, content []byte) error {
	header := &zip.FileHeader{Name: filepath.ToSlash(name), Method: zip.Deflate, Modified: fixedDate}
	header.SetMode(0o644)
	f, err := w.CreateHeader(header)
	if err != nil {
		return err
	}
	_, err = f.Write(content)
	return err
}

// Zip packs bundled code (as index.mjs unless named otherwise) with its
// static files.
func Zip(content string, filename string, staticFiles []StaticFile) ([]byte, error) {
	if filename == "" {
		filename = "index.mjs"
	}
	var buf bytes.Buffer
	w := newZipWriter(&buf)
	if err := addZipEntry(w, filename, []byte(content)); err != nil {
		return nil, err
	}
	for _, f := range staticFiles {
		if err := addZipEntry(w, f.ZipPath, f.Content); err != nil {
			return nil, err
		}
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// ZipDirectory packs a directory's contents (not the directory itself) —
// an SSR framework's server output.
func ZipDirectory(dir string) ([]byte, error) {
	var buf bytes.Buffer
	w := newZipWriter(&buf)
	if err := addDirectory(w, dir, "", nil); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// addDirectory adds dir's files under prefix, in lexical order, skipping
// entries the filter rejects. File symlinks are followed; directory
// symlinks are not.
func addDirectory(w *zip.Writer, dir, prefix string, keep func(relative string) bool) error {
	return filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == dir {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if keep != nil && !keep(rel) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			info, err := os.Stat(path)
			if err != nil || info.IsDir() {
				return nil
			}
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		name := rel
		if prefix != "" {
			name = prefix + "/" + rel
		}
		return addZipEntry(w, name, content)
	})
}

// StaticFiles is what ResolveStaticFiles found.
type StaticFiles struct {
	Files   []StaticFile
	Missing []string
}

// ResolveStaticFiles reads the `.include()` paths: files as they are,
// directories recursively; a path that does not exist is reported.
func ResolveStaticFiles(paths []string, projectDir string) (*StaticFiles, error) {
	out := &StaticFiles{}
	for _, p := range paths {
		rel := strings.TrimPrefix(p, "/")
		if err := collectStatic(out, filepath.Join(projectDir, rel), rel); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func collectStatic(out *StaticFiles, abs, rel string) error {
	info, err := os.Stat(abs)
	if err != nil {
		if os.IsNotExist(err) {
			out.Missing = append(out.Missing, rel)
			return nil
		}
		return err
	}
	if info.IsDir() {
		entries, err := os.ReadDir(abs)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if err := collectStatic(out, filepath.Join(abs, e.Name()), filepath.ToSlash(filepath.Join(rel, e.Name()))); err != nil {
				return err
			}
		}
		return nil
	}
	content, err := os.ReadFile(abs)
	if err != nil {
		return err
	}
	out.Files = append(out.Files, StaticFile{Content: content, ZipPath: rel})
	return nil
}

// DetectAssetPatterns lists an assets directory's top level as CloudFront
// path patterns: `/dir/*` for directories, `/file` for files. A missing
// directory gives none.
func DetectAssetPatterns(assetsDir string) ([]string, error) {
	entries, err := os.ReadDir(assetsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return []string{}, nil
		}
		return nil, err
	}
	patterns := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			patterns = append(patterns, "/"+e.Name()+"/*")
		} else {
			patterns = append(patterns, "/"+e.Name())
		}
	}
	sort.Strings(patterns)
	return patterns, nil
}
