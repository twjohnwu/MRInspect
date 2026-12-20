package pathconfine

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
)

// CheckProjectsDir reports whether the projects directory dir may be read.
// A relative dir (the default ./projects) is taken relative to root and must
// resolve, symlinks followed, inside root: the checkout cannot point its own
// projects directory at files elsewhere. An absolute dir was configured by
// the operator (for example PROJECTS_DIR), not by the checkout, so it is its
// own trusted root and is accepted as is. A dir that does not exist is not an
// error here; the caller meets that when it reads.
func CheckProjectsDir(root, dir string) error {
	if filepath.IsAbs(dir) {
		return nil
	}
	if _, err := Resolve(root, filepath.Join(root, dir)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("projects directory: %w", err)
	}
	return nil
}
