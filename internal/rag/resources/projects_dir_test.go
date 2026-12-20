package resources

import (
	"path/filepath"
	"testing"
)

const relativeDirYAML = `sets:
  - name: docs
    mode: full
    paths:
      - projects/docs/a.md
      - docs/b.md
      - ../c.md
`

// A relative projects directory other than projects is read for resources too,
// and follows the absolute-directory rule: projects/ maps onto it and any other
// declaration is rejected with the fixed text.
func TestLoadWithProjectsDir_RelativeNonDefault(t *testing.T) {
	repoRoot := t.TempDir()
	writeYAML(t, filepath.Join(repoRoot, "cfg", "resources.yaml"), relativeDirYAML)
	writeYAML(t, filepath.Join(repoRoot, "projects", "resources.yaml"), "sets:\n  - name: other\n    mode: full\n    paths: []\n")

	registry, err := LoadWithProjectsDir(repoRoot, "cfg", "")
	if err != nil {
		t.Fatalf("LoadWithProjectsDir: %v", err)
	}
	if len(registry.Sets) != 1 || registry.Sets[0].Name != "docs" {
		t.Fatalf("sets = %+v, want the one set declared in cfg/resources.yaml", registry.Sets)
	}
	root, err := filepath.Abs(repoRoot)
	if err != nil {
		t.Fatalf("abs: %v", err)
	}
	wantPath := filepath.Join(root, "cfg", "docs", "a.md")
	if got := registry.Sets[0].Paths; len(got) != 1 || got[0] != wantPath {
		t.Errorf("paths = %v, want [%s]", got, wantPath)
	}
	if len(registry.RejectedPaths) != 2 {
		t.Fatalf("rejected = %+v, want docs/b.md and ../c.md", registry.RejectedPaths)
	}
	for _, rejected := range registry.RejectedPaths {
		if rejected.Reason != "path must start with projects/ when the projects directory is absolute" {
			t.Errorf("rejection of %q = %q, want the fixed projects/ text", rejected.Path, rejected.Reason)
		}
	}
}

// The default spellings keep today's layout: any path under the root is kept.
func TestLoadWithProjectsDir_DefaultSpellingsUnchanged(t *testing.T) {
	for _, dir := range []string{"projects", "./projects", ""} {
		repoRoot := t.TempDir()
		writeYAML(t, canonicalPath(repoRoot), "sets:\n  - name: docs\n    mode: full\n    paths: [docs/b.md]\n")
		registry, err := LoadWithProjectsDir(repoRoot, dir, "")
		if err != nil {
			t.Fatalf("LoadWithProjectsDir(%q): %v", dir, err)
		}
		if len(registry.Sets) != 1 || len(registry.Sets[0].Paths) != 1 || len(registry.RejectedPaths) != 0 {
			t.Errorf("LoadWithProjectsDir(%q) = %+v, want one set with docs/b.md accepted", dir, registry)
		}
	}
}
