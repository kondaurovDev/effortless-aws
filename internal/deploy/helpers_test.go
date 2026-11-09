package deploy

import (
	"os"
	"path/filepath"
)

// osMkdirWrite creates an empty file with its directories.
func osMkdirWrite(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(""), 0o644)
}
