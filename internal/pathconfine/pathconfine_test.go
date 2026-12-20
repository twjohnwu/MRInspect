package pathconfine

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestReadFile(t *testing.T) {
	tmp := t.TempDir()
	root := filepath.Join(tmp, "root")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(tmp, "outside.txt")
	for path, body := range map[string]string{outside: "outside", filepath.Join(root, "in.txt"): "inside"} {
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape.txt")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}

	if got, err := ReadFile(root, filepath.Join(root, "in.txt")); err != nil || string(got) != "inside" {
		t.Errorf("ReadFile inside = %q, %v", got, err)
	}
	if _, err := ReadFile(root, filepath.Join(root, "escape.txt")); !errors.Is(err, ErrEscapesRoot) {
		t.Errorf("ReadFile escaping symlink: err = %v, want ErrEscapesRoot", err)
	}
	if _, err := ReadFile(root, filepath.Join(root, "missing.txt")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("ReadFile missing: err = %v, want fs.ErrNotExist", err)
	}
}
