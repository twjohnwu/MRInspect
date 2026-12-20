package pathconfine

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// foldedSpellings writes secrets.yaml under a fresh root and returns the root
// plus the spellings of that name that the filesystem folds onto it. It skips
// the test when a spelling does not open the same file (a case-sensitive
// filesystem), because then there is no folding to guard against.
func foldedSpellings(t *testing.T, spellings ...string) (string, []string) {
	t.Helper()
	root := t.TempDir()
	real := filepath.Join(root, "secrets.yaml")
	if err := os.WriteFile(real, []byte("token: fake"), 0o644); err != nil {
		t.Fatal(err)
	}
	want, err := os.Stat(real)
	if err != nil {
		t.Fatal(err)
	}
	var folded []string
	for _, spelling := range spellings {
		got, err := os.Stat(filepath.Join(root, spelling))
		if err == nil && os.SameFile(want, got) {
			folded = append(folded, spelling)
		}
	}
	return root, folded
}

func TestResolveRejectsFoldedSpellings(t *testing.T) {
	for _, spelling := range []string{"\u017fecrets.yaml", "SECRETS.yaml"} {
		t.Run(spelling, func(t *testing.T) {
			root, folded := foldedSpellings(t, spelling)
			if len(folded) == 0 {
				t.Skipf("filesystem does not fold %q onto secrets.yaml", spelling)
			}
			_, err := Resolve(root, filepath.Join(root, spelling))
			if !errors.Is(err, ErrNonCanonicalName) {
				t.Errorf("Resolve(%q) err = %v, want ErrNonCanonicalName", spelling, err)
			}
		})
	}
}

func TestResolveRejectsFoldedDirectoryComponent(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "docs", "a.md"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "DOCS", "a.md")); err != nil {
		t.Skip("filesystem is case-sensitive: DOCS does not open docs")
	}
	if _, err := Resolve(root, filepath.Join(root, "DOCS", "a.md")); !errors.Is(err, ErrNonCanonicalName) {
		t.Errorf("Resolve with folded directory err = %v, want ErrNonCanonicalName", err)
	}
}

func TestResolveAcceptsOnDiskName(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "docs", "a.md")
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Resolve(root, path); err != nil {
		t.Errorf("Resolve on-disk name: %v", err)
	}
}
