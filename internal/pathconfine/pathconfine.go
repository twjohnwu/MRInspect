// Package pathconfine keeps local file reads inside a configured root.
// Configuration files (system names, lane templates, resource paths) can come
// from an untrusted checkout, so every such read resolves symlinks and checks
// containment before opening the file.
package pathconfine

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"mrinspect/internal/rag/intake"
)

// ErrEscapesRoot reports a candidate that resolves outside its root.
var ErrEscapesRoot = errors.New("path escapes its configured root")

// ErrSensitivePath reports a candidate that is inside its root but names a
// hidden or secret-shaped file (see Resolve).
var ErrSensitivePath = errors.New("path names a hidden or secret file")

// ErrNonCanonicalName reports a candidate with a component whose written name
// differs from the name the filesystem stores for it (see Resolve).
var ErrNonCanonicalName = errors.New("path name differs from the name on disk")

// Resolve returns the symlink-resolved path of candidate only when it lies
// inside root once both are resolved. Relative paths are taken as written
// (relative to the working directory), so callers join root themselves.
// A candidate with a hidden component below the root, or whose name the
// indexer walker denies (secrets, keys), yields ErrSensitivePath.
// Callers read the returned path, never the original candidate. A candidate
// that does not exist yields an error wrapping the filesystem error, so
// os.IsNotExist-style checks keep working.
func Resolve(root, candidate string) (string, error) {
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", fmt.Errorf("resolve root %q: %w", root, err)
	}
	realRoot, err = filepath.Abs(realRoot)
	if err != nil {
		return "", fmt.Errorf("resolve root %q: %w", root, err)
	}
	realCandidate, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", fmt.Errorf("resolve path %q: %w", candidate, err)
	}
	realCandidate, err = filepath.Abs(realCandidate)
	if err != nil {
		return "", fmt.Errorf("resolve path %q: %w", candidate, err)
	}
	rel, err := filepath.Rel(realRoot, realCandidate)
	if err != nil || filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%w: %q", ErrEscapesRoot, candidate)
	}
	// The hidden/secret check below judges names, so it must see the names the
	// filesystem stores: a case-insensitive or normalizing filesystem opens
	// secrets.yaml through a spelling such as "ſecrets.yaml" that no denylist
	// pattern matches.
	if err := checkOnDiskNames(realRoot, rel); err != nil {
		return "", fmt.Errorf("%w: %q", err, candidate)
	}
	if sensitive(rel) {
		return "", fmt.Errorf("%w: %q", ErrSensitivePath, candidate)
	}
	return realCandidate, nil
}

// checkOnDiskNames requires every component of rel (relative to root, "." for
// the root itself) to be byte-identical to a name its parent directory lists.
// A component the filesystem opened through a different spelling (case,
// Unicode folding or normalization) has no such listing, so it yields
// ErrNonCanonicalName; so does a directory that cannot be listed.
func checkOnDiskNames(root, rel string) error {
	if rel == "." {
		return nil
	}
	current := root
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		entries, err := os.ReadDir(current)
		if err != nil {
			return ErrNonCanonicalName
		}
		exact := false
		for _, entry := range entries {
			if entry.Name() == part {
				exact = true
				break
			}
		}
		if !exact {
			return ErrNonCanonicalName
		}
		current = filepath.Join(current, part)
	}
	return nil
}

// sensitive reports whether rel (resolved, relative to the root, "." for the
// root itself) has a component starting with "." (.env, .git, .ssh, .aws,
// .npmrc, ...) or ends in a name the indexer walker already treats as secret.
// Only the part below the root is judged, so a root under a hidden directory
// is fine.
func sensitive(rel string) bool {
	if rel == "." {
		return false
	}
	parts := strings.Split(rel, string(filepath.Separator))
	for _, part := range parts {
		if strings.HasPrefix(part, ".") {
			return true
		}
	}
	return intake.IsDenylisted(parts[len(parts)-1])
}

// ReadFile reads candidate only when it resolves inside root (see Resolve).
// A missing file yields an error wrapping fs.ErrNotExist.
func ReadFile(root, candidate string) ([]byte, error) {
	resolved, err := Resolve(root, candidate)
	if err != nil {
		return nil, err
	}
	return os.ReadFile(resolved)
}
