package pathconfine

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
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

// ErrNotUnderProjects reports a declared path that does not start with the
// projects/ prefix while the projects directory is an absolute, operator-set
// one (see MapProjectsPath).
var ErrNotUnderProjects = errors.New("path does not start with projects/")

// MapProjectsPath maps a path declared in a lanes or resources file onto the
// operator-set absolute projects directory dir: the declaration is cleaned,
// must start with projects/ (a leading ./ is cleaned away), and the rest is
// joined to dir. Anything else, an absolute or parent-relative path included,
// yields ErrNotUnderProjects. The result still needs confining to dir at read
// time, since its tail can hold symlinks.
func MapProjectsPath(dir, declared string) (string, error) {
	rest, ok := strings.CutPrefix(filepath.Clean(declared), "projects"+string(filepath.Separator))
	if !ok || rest == "" {
		return "", ErrNotUnderProjects
	}
	return filepath.Join(dir, rest), nil
}

// RelativeProjectsDir reports the cleaned form of a relative projects dir and
// whether it is a non-default one. The default (projects, ./projects, or
// empty) keeps the layout where declarations are root-relative; any other
// relative dir is mapped like an absolute one (see MapProjectsPath).
func RelativeProjectsDir(dir string) (clean string, nonDefault bool) {
	if dir == "" {
		return "projects", false
	}
	clean = filepath.Clean(dir)
	return clean, clean != "projects"
}
