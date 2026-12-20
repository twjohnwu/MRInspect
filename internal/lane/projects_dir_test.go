package lane

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// With an absolute projects directory a template must be declared under
// projects/; the rejection is fixed text and nothing is read from the repo root.
func TestLoadWithProjectsDirRejectsTemplatesOutsideProjectsPrefix(t *testing.T) {
	for _, template := range []string{"t.md", "docs/t.md", "../t.md", "/etc/hosts", "projects", "projects/../t.md"} {
		t.Run(template, func(t *testing.T) {
			operatorDir := filepath.Join(t.TempDir(), "operator-projects")
			writeLaneYAML(t, filepath.Join(operatorDir, "lanes.yaml"), laneYAMLWithTemplate(template))
			_, err := LoadWithProjectsDir(t.TempDir(), operatorDir, "")
			if err == nil {
				t.Fatalf("LoadWithProjectsDir accepted template %q", template)
			}
			if template != "projects" && strings.Contains(err.Error(), template) {
				t.Errorf("error echoes the template: %v", err)
			}
		})
	}
}

func TestLoadWithProjectsDirAcceptsProjectsPrefix(t *testing.T) {
	for _, template := range []string{"projects/_lanes/a.md", "./projects/_lanes/a.md"} {
		operatorDir := filepath.Join(t.TempDir(), "operator-projects")
		writeLaneYAML(t, filepath.Join(operatorDir, "lanes.yaml"), laneYAMLWithTemplate(template))
		if _, err := LoadWithProjectsDir(t.TempDir(), operatorDir, ""); err != nil {
			t.Errorf("LoadWithProjectsDir rejected template %q: %v", template, err)
		}
	}
}

// A relative projects directory other than projects is read for lanes too, and
// follows the absolute-directory rule: projects/ maps onto it, other templates
// are rejected with the fixed text, and the template is read from it.
func TestLoadWithProjectsDirRelativeNonDefault(t *testing.T) {
	repoRoot := t.TempDir()
	writeLaneYAML(t, filepath.Join(repoRoot, "cfg", "lanes.yaml"), laneYAMLWithTemplate("projects/_lanes/a.md"))
	writeLaneYAML(t, filepath.Join(repoRoot, "cfg", "_lanes", "a.md"), "from cfg")
	writeLaneYAML(t, filepath.Join(repoRoot, "projects", "lanes.yaml"), laneYAMLWithTemplate("projects/_lanes/other.md"))

	registry, err := LoadWithProjectsDir(repoRoot, "cfg", "")
	if err != nil {
		t.Fatalf("LoadWithProjectsDir: %v", err)
	}
	if len(registry.Lanes) != 1 || registry.Lanes[0].Template != "projects/_lanes/a.md" {
		t.Fatalf("lanes = %+v, want the one lane declared in cfg/lanes.yaml", registry.Lanes)
	}
	resolved, err := resolveTemplatePath(registry.Lanes[0])
	if err != nil {
		t.Fatalf("resolveTemplatePath: %v", err)
	}
	want, err := filepath.EvalSymlinks(filepath.Join(repoRoot, "cfg", "_lanes", "a.md"))
	if err != nil {
		t.Fatalf("resolve fixture: %v", err)
	}
	if resolved != want {
		t.Errorf("template resolved to %q, want %q", resolved, want)
	}
}

func TestLoadWithProjectsDirRelativeNonDefaultRejectsOtherTemplates(t *testing.T) {
	for _, template := range []string{"t.md", "docs/t.md", "../t.md", "cfg/_lanes/a.md"} {
		t.Run(template, func(t *testing.T) {
			repoRoot := t.TempDir()
			writeLaneYAML(t, filepath.Join(repoRoot, "cfg", "lanes.yaml"), laneYAMLWithTemplate(template))
			if _, err := LoadWithProjectsDir(repoRoot, "cfg", ""); err == nil {
				t.Fatalf("LoadWithProjectsDir accepted template %q", template)
			}
		})
	}
}

// The default spellings keep the layout Load documents, so a template outside
// projects/ is still accepted at load time.
func TestLoadWithProjectsDirDefaultSpellingsUnchanged(t *testing.T) {
	for _, dir := range []string{"projects", "./projects", ""} {
		repoRoot := t.TempDir()
		writeLaneYAML(t, filepath.Join(repoRoot, "projects", "lanes.yaml"), laneYAMLWithTemplate("projects/_lanes/a.md"))
		registry, err := LoadWithProjectsDir(repoRoot, dir, "")
		if err != nil || len(registry.Lanes) != 1 {
			t.Errorf("LoadWithProjectsDir(%q) = %+v, %v; want one lane", dir, registry.Lanes, err)
		}
	}
}

// A relative projects directory that leaves the working-directory root is
// refused, not read.
func TestLoadWithProjectsDirRelativeEscapeRefused(t *testing.T) {
	base := t.TempDir()
	repoRoot := filepath.Join(base, "repo")
	writeLaneYAML(t, filepath.Join(base, "outside", "lanes.yaml"), laneYAMLWithTemplate("projects/_lanes/a.md"))
	if err := os.MkdirAll(repoRoot, 0o755); err != nil {
		t.Fatalf("create repo root: %v", err)
	}
	if err := os.Symlink(filepath.Join(base, "outside"), filepath.Join(repoRoot, "cfg")); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	for _, dir := range []string{"cfg", "../outside"} {
		if registry, err := LoadWithProjectsDir(repoRoot, dir, ""); err == nil && len(registry.Lanes) != 0 {
			t.Errorf("LoadWithProjectsDir(%q) read lanes from outside the root: %+v", dir, registry.Lanes)
		}
	}
}
