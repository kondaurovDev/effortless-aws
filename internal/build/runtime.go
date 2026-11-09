package build

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// RuntimeDirEnv overrides where the runtime wrappers come from — for
// working on the runtime package itself.
const RuntimeDirEnv = "EFF_RUNTIME_DIR"

// ResolveRuntimeDir finds the `effortless-aws` package the handler file
// resolves to — node_modules/effortless-aws, walking up from the file's
// directory — and returns its dist/runtime directory.
func ResolveRuntimeDir(file string) (string, error) {
	if dir := os.Getenv(RuntimeDirEnv); dir != "" {
		return dir, nil
	}
	dir := filepath.Dir(file)
	for {
		candidate := filepath.Join(dir, "node_modules", "effortless-aws")
		if info, err := os.Stat(filepath.Join(candidate, "package.json")); err == nil && info.Mode().IsRegular() {
			real, err := filepath.EvalSymlinks(candidate)
			if err != nil {
				return "", err
			}
			runtime := filepath.Join(real, "dist", "runtime")
			if _, err := os.Stat(runtime); err != nil {
				return "", fmt.Errorf("%s has no dist/runtime — reinstall effortless-aws", real)
			}
			return runtime, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return "", errors.New("effortless-aws is not installed next to the handlers — `npm install effortless-aws`")
}
