package ragwire

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mrinspect/internal/gitlab"
	"mrinspect/internal/lane"
	"mrinspect/internal/project"
	"mrinspect/internal/prompt"
	"mrinspect/internal/rag/resources"
)

func writeProjectsFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// With an absolute projects directory the lane registry, the resources
// registry, the templates and the resource files all come from that directory;
// the working directory (here a hostile checkout passed as the repo root) is
// never read, and a declared path that does not start with projects/ is
// rejected.
func TestAbsoluteProjectsDirIsTheOnlyRoot(t *testing.T) {
	const hostile, trusted = "SENTINEL-FROM-CHECKOUT", "SENTINEL-FROM-OPERATOR-DIR"
	lanesYAML := func(template string) string {
		return "lanes:\n  - id: a\n    enabled: true\n    template: " + template + "\n    intent: x\n    resources: {sets: [docs], tags: []}\n"
	}
	resourcesYAML := func(paths ...string) string {
		return "sets:\n  - name: docs\n    mode: full\n    paths: [" + strings.Join(paths, ", ") + "]\n"
	}
	checkout := t.TempDir()
	writeProjectsFile(t, filepath.Join(checkout, "projects", "lanes.yaml"), lanesYAML("./projects/_lanes/a.tmpl.md"))
	writeProjectsFile(t, filepath.Join(checkout, "projects", "resources.yaml"), resourcesYAML("projects/docs/one.md", "./projects/docs/two.md", "docs/three.md"))
	for rel, body := range map[string]string{
		"projects/_lanes/a.tmpl.md": hostile + "-TEMPLATE",
		"projects/docs/one.md":      hostile + "-ONE",
		"projects/docs/two.md":      hostile + "-TWO",
		"docs/three.md":             hostile + "-THREE",
	} {
		writeProjectsFile(t, filepath.Join(checkout, filepath.FromSlash(rel)), body)
	}

	operatorDir := filepath.Join(t.TempDir(), "operator-projects")
	writeProjectsFile(t, filepath.Join(operatorDir, "lanes.yaml"), lanesYAML("./projects/_lanes/a.tmpl.md"))
	writeProjectsFile(t, filepath.Join(operatorDir, "resources.yaml"),
		resourcesYAML("projects/docs/one.md", "./projects/docs/two.md", "docs/three.md", "/etc/hosts"))
	for rel, body := range map[string]string{
		"_lanes/a.tmpl.md": trusted + "-TEMPLATE",
		"docs/one.md":      trusted + "-ONE",
		"docs/two.md":      trusted + "-TWO",
		"docs/three.md":    trusted + "-THREE",
	} {
		writeProjectsFile(t, filepath.Join(operatorDir, filepath.FromSlash(rel)), body)
	}

	lanes, err := lane.LoadWithProjectsDir(checkout, operatorDir, "")
	if err != nil || len(lanes.Lanes) != 1 {
		t.Fatalf("LoadWithProjectsDir lanes = %+v, %v", lanes, err)
	}
	registry, err := resources.LoadWithProjectsDir(checkout, operatorDir, "")
	if err != nil {
		t.Fatalf("resources.LoadWithProjectsDir: %v", err)
	}
	if len(registry.RejectedPaths) != 2 {
		t.Errorf("RejectedPaths = %+v, want the two paths without the projects/ prefix", registry.RejectedPaths)
	}
	for _, rejected := range registry.RejectedPaths {
		if strings.Contains(rejected.Reason, "etc") || strings.Contains(rejected.Reason, "three") {
			t.Errorf("rejection reason echoes the path: %q", rejected.Reason)
		}
	}

	result, err := lane.Compose(context.Background(), lane.ComposeInput{
		Lane:             lanes.Lanes[0],
		Composer:         prompt.NewComposer(),
		ResourceRegistry: registry,
		FullLoader:       resourceFullLoader{sets: registry.Sets},
		Project:          project.LoadedProject{System: project.SystemProject{Name: "S"}, ResolvedServiceType: "backend"},
		Diff:             "DIFF",
		MergeRequest:     gitlab.MergeRequest{IID: 1, Title: "t", SourceBranch: "f", TargetBranch: "main", Author: gitlab.Author{Name: "A"}},
	})
	if err != nil {
		t.Fatalf("Compose: %v", err)
	}
	if strings.Contains(result.Prompt, hostile) {
		t.Errorf("a checkout file reached the prompt")
	}
	for _, want := range []string{trusted + "-TEMPLATE", trusted + "-ONE", trusted + "-TWO"} {
		if !strings.Contains(result.Prompt, want) {
			t.Errorf("prompt lacks %q", want)
		}
	}
	if strings.Contains(result.Prompt, trusted+"-THREE") {
		t.Errorf("a path without the projects/ prefix reached the prompt")
	}
}
