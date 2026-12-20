package lane

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mrinspect/internal/ai"
	"mrinspect/internal/prompt"
	"mrinspect/internal/testfake"
)

const templateSentinel = "SENTINEL-OUTSIDE-TEMPLATE"

func laneYAMLWithTemplate(template string) string {
	return "lanes:\n  - id: a\n    enabled: true\n    template: \"" + template + "\"\n    intent: x\n    resources: {sets: [], tags: []}\n"
}

func TestLoadRejectsEscapingTemplate(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "secret.md")
	for name, template := range map[string]string{
		"absolute":   outside,
		"parent":     "../../etc/passwd",
		"dot-prefix": "./projects/../../outside.md",
	} {
		t.Run(name, func(t *testing.T) {
			repoRoot := t.TempDir()
			writeLaneYAML(t, canonicalLanePath(repoRoot), laneYAMLWithTemplate(template))
			if _, err := Load(repoRoot, ""); err == nil {
				t.Errorf("Load accepted template %q", template)
			}
		})
	}
}

func TestLoadRejectsEscapingSystemName(t *testing.T) {
	repoRoot := t.TempDir()
	writeLaneYAML(t, canonicalLanePath(repoRoot), laneYAMLWithTemplate("t.md"))
	writeLaneYAML(t, filepath.Join(repoRoot, "outside", "lanes.yaml"), laneYAMLWithTemplate("overlay.md"))
	registry, err := Load(repoRoot, "../outside")
	if err == nil {
		t.Errorf("Load accepted system %q: %+v", "../outside", registry.Lanes)
	}
}

func TestComposeConfinesTemplateToRoot(t *testing.T) {
	tmp := t.TempDir()
	root := filepath.Join(tmp, "root")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(tmp, "outside.md")
	if err := os.WriteFile(outside, []byte(templateSentinel), 0o644); err != nil {
		t.Fatal(err)
	}
	projects := filepath.Join(root, "projects")
	if err := os.MkdirAll(projects, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projects, "real.md"), []byte("INSIDE-PREAMBLE"), 0o644); err != nil {
		t.Fatal(err)
	}
	symlinkOrSkip(t, outside, filepath.Join(projects, "escape.md"))
	symlinkOrSkip(t, filepath.Join(projects, "real.md"), filepath.Join(projects, "alias.md"))

	compose := func(template string) (ComposeResult, error) {
		input := composeTestInput(t, Lane{ID: "a"}, nil, loadComposeResourceRegistry(t, ""), "DIFF")
		input.Lane.root = root
		input.Lane.Template = template
		input.Composer = prompt.NewComposer()
		return Compose(context.Background(), input)
	}

	for name, template := range map[string]string{
		"absolute outside": outside,
		"parent traversal": "../outside.md",
		"escaping symlink": "projects/escape.md",
	} {
		t.Run(name, func(t *testing.T) {
			result, err := compose(template)
			if err == nil || strings.Contains(result.Prompt, templateSentinel) {
				t.Errorf("template %q escaped root: err=%v", template, err)
			}
		})
	}
	t.Run("inside symlink", func(t *testing.T) {
		result, err := compose("projects/alias.md")
		if err != nil || !strings.Contains(result.Prompt, "INSIDE-PREAMBLE") {
			t.Errorf("inside-root symlink template must load: err=%v", err)
		}
	})
}

func symlinkOrSkip(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
}

// TestExecuteLane_RenderedReasonsAreFixedText verifies that compose and parse
// failures render fixed reasons while the full error reaches the log.
func TestExecuteLane_RenderedReasonsAreFixedText(t *testing.T) {
	t.Run("compose", func(t *testing.T) {
		input := composeTestInput(t, Lane{ID: "compose-lane"}, nil, loadComposeResourceRegistry(t, ""), "DIFF")
		input.Lane.Template = filepath.Join(input.Lane.root, "missing-template-path.md")
		recorder := &warnRecorder{}

		got := executeLaneWithOptions(context.Background(), input, nil, 1, ai.GenerateOptions{}, nil, recorder)
		if got.Failure == nil || got.Failure.Kind != FailureKindCompose {
			t.Fatalf("want compose failure, got %+v", got.Failure)
		}
		if want := "compose lane prompt failed"; got.Failure.Reason != want {
			t.Errorf("Reason = %q, want %q", got.Failure.Reason, want)
		}
		if joined := strings.Join(recorder.lines, "\n"); !strings.Contains(joined, "missing-template-path.md") {
			t.Errorf("full compose error missing from log: %q", joined)
		}
	})

	t.Run("parse", func(t *testing.T) {
		input := composeTestInput(t, Lane{ID: "declared-lane"}, nil, loadComposeResourceRegistry(t, ""), "DIFF")
		provider := &testfake.FakeProvider{DefaultResponse: testfake.ProviderResponse{
			Output: `{"laneId":"model-controlled-id","findings":[]}`,
		}}
		recorder := &warnRecorder{}

		got := executeLaneWithOptions(context.Background(), input, provider, 2, ai.GenerateOptions{}, nil, recorder)
		if got.Failure == nil || got.Failure.Kind != FailureKindParse {
			t.Fatalf("want parse failure, got %+v", got.Failure)
		}
		if want := "parse lane response failed after 2 attempts"; got.Failure.Reason != want {
			t.Errorf("Reason = %q, want %q", got.Failure.Reason, want)
		}
		if joined := strings.Join(recorder.lines, "\n"); !strings.Contains(joined, "model-controlled-id") {
			t.Errorf("full parse error missing from log: %q", joined)
		}
	})
}

func TestLoadAcceptsAbsoluteTemplateInsideRoot(t *testing.T) {
	repoRoot := t.TempDir()
	template := filepath.Join(repoRoot, "projects", "_lanes", "a.tmpl.md")
	writeLaneYAML(t, canonicalLanePath(repoRoot), laneYAMLWithTemplate(template))
	registry, err := Load(repoRoot, "")
	if err != nil || len(registry.Lanes) != 1 {
		t.Fatalf("Load rejected an absolute template inside the root: %v", err)
	}
}

func TestLoadRejectsSymlinkedLaneFiles(t *testing.T) {
	for name, system := range map[string]string{"canonical": "", "overlay": "sys"} {
		t.Run(name, func(t *testing.T) {
			repoRoot := t.TempDir()
			outside := filepath.Join(t.TempDir(), "lanes.yaml")
			writeLaneYAML(t, outside, laneYAMLWithTemplate("t.md"))
			link := canonicalLanePath(repoRoot)
			if system != "" {
				writeLaneYAML(t, canonicalLanePath(repoRoot), laneYAMLWithTemplate("t.md"))
				link = systemLanePath(repoRoot, system)
				if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
					t.Fatal(err)
				}
			} else if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
				t.Fatal(err)
			}
			symlinkOrSkip(t, outside, link)
			registry, err := Load(repoRoot, system)
			if err == nil {
				t.Errorf("Load read a lanes.yaml symlinked outside the root: %+v", registry.Lanes)
			}
		})
	}
}
