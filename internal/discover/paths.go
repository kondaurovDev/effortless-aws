package discover

import "path/filepath"

// joinIfRelative resolves a pattern or path against the project directory
// unless it is already absolute.
func joinIfRelative(projectDir, p string) string {
	if filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(projectDir, p)
}
