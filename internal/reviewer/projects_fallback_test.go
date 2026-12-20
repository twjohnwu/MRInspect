package reviewer

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mrinspect/internal/config"
	"mrinspect/internal/project"
)

// An unusable projects directory (missing, escaping the root, unreadable) must
// degrade multi mode to single mode with the fixed lanes text, never fail the
// review, and never put the directory in the posted note.
func TestRun_UnusableProjectsDirFallsBackToSingleMode(t *testing.T) {
	tmp := t.TempDir()
	root := filepath.Join(tmp, "repo")
	outside := filepath.Join(tmp, "outside-dir-name")
	unreadable := filepath.Join(tmp, "unreadable-dir-name")
	for _, dir := range []string{root, outside, unreadable} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(unreadable, "registry.yaml"), []byte("services: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(unreadable, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(unreadable, 0o755) })
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}

	cases := []struct {
		name string
		dir  string
	}{
		{"missing", filepath.Join(tmp, "missing-dir-name")},
		{"escapes root", "escape"},
		{"unreadable", unreadable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "unreadable" {
				if _, err := os.ReadFile(filepath.Join(unreadable, "registry.yaml")); err == nil {
					t.Skip("running with privileges that ignore directory permissions")
				}
			}
			r, gl := newReviewerFixture(t, fakeComposer{prompt: "single prompt"})
			r.cfg.ReviewMode = "multi"
			r.ai = newModeRoutingProvider()
			r.projects = project.NewLoaderInRoot(config.ProjectsConfig{
				Directory: tc.dir, RegistryFile: filepath.Join(tc.dir, "registry.yaml"), SharedDir: filepath.Join(tc.dir, "_shared"),
			}, root)
			r.SetMultiLaneReviewPath(MultiLaneReviewPath{RepoRoot: root, ModelLimits: reviewerModelLimits()})

			r.Run(context.Background())

			note := gl.lastNote(t)
			if !strings.Contains(note, "MRInspect degradation: lanes configuration could not be loaded") {
				t.Errorf("note lacks the lanes degradation line: %q", note)
			}
			for _, forbidden := range []string{"internal_error", "dir-name", root, "escape"} {
				if strings.Contains(note, forbidden) {
					t.Errorf("note carries %q: %q", forbidden, note)
				}
			}
		})
	}
}
