package pathconfine

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// resolveManyTime is the ceiling for resolving manyFiles distinct files in one
// directory. The uncached name check re-listed the directory per file and took
// tens of seconds here; a listing reused per directory takes about a second.
const (
	manyFiles       = 4000
	resolveManyTime = 12 * time.Second
)

func TestResolveManyFilesInOneDirectoryIsNearLinear(t *testing.T) {
	if testing.Short() {
		t.Skip("timing test skipped under -short")
	}
	root := t.TempDir()
	dir := filepath.Join(root, "set")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatalf("create directory: %v", err)
	}
	for i := range manyFiles {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("file-%05d.md", i)), []byte("x"), 0o644); err != nil {
			t.Fatalf("write fixture: %v", err)
		}
	}

	start := time.Now()
	for i := range manyFiles {
		if _, err := Resolve(root, filepath.Join(dir, fmt.Sprintf("file-%05d.md", i))); err != nil {
			t.Fatalf("Resolve file %d: %v", i, err)
		}
	}
	if elapsed := time.Since(start); elapsed > resolveManyTime {
		t.Fatalf("resolving %d files in one directory took %v, want under %v", manyFiles, elapsed, resolveManyTime)
	}
}

// caseInsensitiveDir reports whether dir's filesystem opens a file through a
// differently cased spelling.
func caseInsensitiveDir(t *testing.T, dir string) bool {
	t.Helper()
	probe := filepath.Join(dir, "case-probe.md")
	if err := os.WriteFile(probe, []byte("x"), 0o644); err != nil {
		t.Fatalf("write probe: %v", err)
	}
	defer func() { _ = os.Remove(probe) }()
	_, err := os.Stat(filepath.Join(dir, "CASE-PROBE.md"))
	return err == nil
}

// A listing cached for a directory must not outlive a change to it: a file
// created later is found, and a file renamed to another spelling is rejected
// under its old one. aged back-dates the directory so its listing is trusted
// at once; otherwise the listing is too fresh to be reused.
func TestResolveSeesDirectoryChangesAfterCaching(t *testing.T) {
	for _, aged := range []bool{false, true} {
		t.Run(fmt.Sprintf("aged=%v", aged), func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, "set")
			if err := os.Mkdir(dir, 0o755); err != nil {
				t.Fatalf("create directory: %v", err)
			}
			write := func(name string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
					t.Fatalf("write %s: %v", name, err)
				}
			}
			age := func() {
				t.Helper()
				if !aged {
					return
				}
				old := time.Now().Add(-time.Hour)
				if err := os.Chtimes(dir, old, old); err != nil {
					t.Fatalf("age directory: %v", err)
				}
			}
			resolve := func(name string) error {
				_, err := Resolve(root, filepath.Join(dir, name))
				return err
			}

			write("a.md")
			age()
			if err := resolve("a.md"); err != nil {
				t.Fatalf("Resolve a.md: %v", err)
			}

			write("b.md")
			if err := resolve("b.md"); err != nil {
				t.Fatalf("Resolve b.md created after the listing was cached: %v", err)
			}

			if !caseInsensitiveDir(t, dir) {
				t.Skip("filesystem is case-sensitive: a differently cased name cannot open the file, so the rename case does not apply")
			}
			age()
			if err := resolve("a.md"); err != nil {
				t.Fatalf("Resolve a.md before the rename: %v", err)
			}
			if err := os.Rename(filepath.Join(dir, "a.md"), filepath.Join(dir, "A.md")); err != nil {
				t.Fatalf("rename: %v", err)
			}
			if err := resolve("a.md"); !errors.Is(err, ErrNonCanonicalName) {
				t.Fatalf("Resolve a.md after rename to A.md = %v, want ErrNonCanonicalName", err)
			}
			if err := resolve("A.md"); err != nil {
				t.Fatalf("Resolve A.md after rename: %v", err)
			}
		})
	}
}

// Removing a file after it was cached must not leave a stale listing that
// vouches for its spelling.
func TestResolveSeesRemovalAfterCaching(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "set")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatalf("create directory: %v", err)
	}
	path := filepath.Join(dir, "gone.md")
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(dir, old, old); err != nil {
		t.Fatalf("age directory: %v", err)
	}
	if _, err := Resolve(root, path); err != nil {
		t.Fatalf("Resolve before removal: %v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatalf("recreate: %v", err)
	}
	if _, err := Resolve(root, path); err != nil {
		t.Fatalf("Resolve after recreate: %v", err)
	}
}
