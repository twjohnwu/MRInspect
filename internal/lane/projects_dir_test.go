package lane

import (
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
