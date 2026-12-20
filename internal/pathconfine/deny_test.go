package pathconfine

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestResolveRejectsSensitiveFiles(t *testing.T) {
	root := t.TempDir()
	for _, rel := range []string{
		".env", ".env.local", ".git/config", ".ssh/known_hosts", ".aws/credentials",
		".npmrc", "sub/id_rsa", "sub/server.pem", "terraform.tfvars", "docs/.hidden/note.md", "ok.md", "docs/guide.md",
	} {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	denied := []string{".env", ".env.local", ".git/config", ".ssh/known_hosts", ".aws/credentials", ".npmrc", "sub/id_rsa", "sub/server.pem", "terraform.tfvars", "docs/.hidden/note.md"}
	for _, rel := range denied {
		_, err := Resolve(root, filepath.Join(root, filepath.FromSlash(rel)))
		if !errors.Is(err, ErrSensitivePath) {
			t.Errorf("Resolve(%q) err = %v, want ErrSensitivePath", rel, err)
		}
	}
	for _, rel := range []string{"ok.md", "docs/guide.md", "docs", "."} {
		if _, err := Resolve(root, filepath.Join(root, filepath.FromSlash(rel))); err != nil {
			t.Errorf("Resolve(%q) err = %v, want nil", rel, err)
		}
	}
}

func TestResolveRejectsSymlinkToSensitiveFile(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, ".env"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, ".env"), filepath.Join(root, "notes.md")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if _, err := Resolve(root, filepath.Join(root, "notes.md")); !errors.Is(err, ErrSensitivePath) {
		t.Errorf("Resolve through symlink err = %v, want ErrSensitivePath", err)
	}
}

// Only the part below the root is judged: a root that lives under a hidden
// directory is the operator's choice.
func TestResolveIgnoresHiddenComponentsOfRoot(t *testing.T) {
	root := filepath.Join(t.TempDir(), ".work", "repo")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "ok.md"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Resolve(root, filepath.Join(root, "ok.md")); err != nil {
		t.Errorf("Resolve under hidden root err = %v, want nil", err)
	}
}

func TestCheckProjectsDir(t *testing.T) {
	tmp := t.TempDir()
	root := filepath.Join(tmp, "repo")
	outside := filepath.Join(tmp, "outside")
	for _, dir := range []string{filepath.Join(root, "real"), outside} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if err := os.Symlink(filepath.Join(root, "real"), filepath.Join(root, "alias")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if err := CheckProjectsDir(root, "escape"); !errors.Is(err, ErrEscapesRoot) {
		t.Errorf("escaping symlink err = %v, want ErrEscapesRoot", err)
	}
	if err := CheckProjectsDir(root, "../outside"); !errors.Is(err, ErrEscapesRoot) {
		t.Errorf("relative parent err = %v, want ErrEscapesRoot", err)
	}
	for _, dir := range []string{"real", "alias", "missing", outside} {
		if err := CheckProjectsDir(root, dir); err != nil {
			t.Errorf("CheckProjectsDir(%q) = %v, want nil", dir, err)
		}
	}
}
