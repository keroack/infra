//go:build !windows

package strategy

import (
	"fmt"
	"os"
	"path/filepath"
)

// normalizePythonStage removes uv's minor-version link from a staged root, as Windows removes its
// junction: uv names the staged installation by the stage's absolute path, which the stage's
// rename into place leaves dangling. A link naming anything else stays, and the stage fails.
func normalizePythonStage(path, python, version string) error {
	installation, alias, ok := pythonMinorAlias(path, python, version)
	if !ok {
		return fmt.Errorf("unrecognized staged Python installation: %s", python)
	}
	root, err := physicalDirectory(path, false)
	if err != nil {
		return err
	}
	defer root.Close()
	info, err := root.Lstat(alias)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink == 0 {
		return fmt.Errorf("preserving unexpected staged Python alias %s: not a link", alias)
	}
	target, err := root.Readlink(alias)
	if err != nil {
		return err
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(path, target)
	}
	if filepath.Clean(target) != filepath.Join(path, installation) {
		return fmt.Errorf("preserving unexpected staged Python alias %s: it names %s", alias, target)
	}
	return root.Remove(alias)
}
