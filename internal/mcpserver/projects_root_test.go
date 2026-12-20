package mcpserver

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"mrinspect/internal/config"
)

const projectsRootSentinel = "SENTINEL-PROJECTS-OUTSIDE-CHECKOUT"

func writeSentinelProjects(t *testing.T, dir string) {
	t.Helper()
	for sub, files := range map[string]map[string]string{
		".":       {"registry.yaml": "defaultSystem: sys\n"},
		"sys":     {"system.yaml": "name: Sentinel System\n", "notes.md": projectsRootSentinel},
		"_shared": {"guide.md": projectsRootSentinel},
	} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
		for name, body := range files {
			if err := os.WriteFile(filepath.Join(dir, sub, name), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// TestReviewMR_ProjectsSymlinkOutsideCheckoutIsNotLoaded builds the reviewer
// the way review_mr does and checks which project files reach the AI prompt.
func TestReviewMR_ProjectsSymlinkOutsideCheckoutIsNotLoaded(t *testing.T) {
	run := func(t *testing.T, repo string) (promptText string, err error) {
		t.Chdir(repo)
		rec := &factoryRecorder{gl: newFixtureGitLab(), reply: fixtureReply}
		deps := newTestDeps()
		deps.Cfg = fixtureConfig(t)
		deps.Cfg.Projects = config.ProjectsConfig{
			Directory:    "./projects",
			RegistryFile: "./projects/registry.yaml",
			SharedDir:    "./projects/_shared",
		}
		deps.GitLabFor = rec.gitLabFor
		deps.ProviderFor = rec.providerFor
		r, err := newCallReviewer(deps, fixtureProjectID, strconv.Itoa(fixtureMRIID), "single")
		if err != nil {
			t.Fatalf("newCallReviewer: %v", err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), serverWait)
		defer cancel()
		_, err = r.ReviewWithoutPosting(ctx, "single")
		var prompts []string
		for _, p := range rec.providers {
			for _, call := range p.GenerateCalls() {
				prompts = append(prompts, call.Prompt)
			}
		}
		return strings.Join(prompts, "\n"), err
	}

	t.Run("control: projects inside the checkout is loaded", func(t *testing.T) {
		repo := filepath.Join(t.TempDir(), "repo")
		writeSentinelProjects(t, filepath.Join(repo, "projects"))
		text, err := run(t, repo)
		if err != nil || !strings.Contains(text, projectsRootSentinel) {
			t.Fatalf("control did not load the in-checkout projects: err=%v", err)
		}
	})
	t.Run("projects symlinked outside the checkout", func(t *testing.T) {
		tmp := t.TempDir()
		repo := filepath.Join(tmp, "repo")
		if err := os.MkdirAll(repo, 0o755); err != nil {
			t.Fatal(err)
		}
		writeSentinelProjects(t, filepath.Join(tmp, "outside", "projects"))
		if err := os.Symlink(filepath.Join(tmp, "outside", "projects"), filepath.Join(repo, "projects")); err != nil {
			t.Skipf("symlink unsupported: %v", err)
		}
		// The reviewer falls back to its legacy template when no project loads, so
		// the review itself may succeed; only the prompt content is judged.
		text, _ := run(t, repo)
		if strings.Contains(text, projectsRootSentinel) {
			t.Error("outside project content reached the AI prompt")
		}
	})
}
