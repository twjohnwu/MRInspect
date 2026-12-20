package lane

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mrinspect/internal/prompt"
)

const sensitiveSentinel = "SENTINEL-SENSITIVE-TEMPLATE"

func TestComposeRefusesSensitiveAndNonProjectTemplates(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		".env":                          sensitiveSentinel,
		"projects/.env":                 sensitiveSentinel,
		".git/config":                   sensitiveSentinel,
		"projects/_lanes/.hidden.md":    sensitiveSentinel,
		"docs/outside-projects.tmpl.md": sensitiveSentinel,
		"projects/_lanes/ok.tmpl.md":    "INSIDE-PROJECTS-PREAMBLE",
	}
	for rel, body := range files {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	compose := func(template string) (ComposeResult, error) {
		input := composeTestInput(t, Lane{ID: "a"}, nil, loadComposeResourceRegistry(t, ""), "DIFF")
		input.Lane.root = root
		input.Lane.Template = template
		input.Composer = prompt.NewComposer()
		return Compose(context.Background(), input)
	}

	for _, template := range []string{
		"./.env", "./projects/.env", "./.git/config", "./projects/_lanes/.hidden.md", "./docs/outside-projects.tmpl.md",
	} {
		t.Run(template, func(t *testing.T) {
			result, err := compose(template)
			if err == nil || strings.Contains(result.Prompt, sensitiveSentinel) {
				t.Errorf("template %q was read: err=%v", template, err)
			}
		})
	}
	t.Run("template inside projects", func(t *testing.T) {
		result, err := compose("./projects/_lanes/ok.tmpl.md")
		if err != nil || !strings.Contains(result.Prompt, "INSIDE-PROJECTS-PREAMBLE") {
			t.Errorf("shipped-style template must load: err=%v", err)
		}
	})
}

func TestComposeRefusesSecretNamedTemplates(t *testing.T) {
	root := t.TempDir()
	names := []string{"credentials.json", "service-account.json", "secrets.yaml", "token.json", "vault.kdbx"}
	for _, name := range names {
		path := filepath.Join(root, "projects", "_lanes", name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(sensitiveSentinel), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			input := composeTestInput(t, Lane{ID: "a"}, nil, loadComposeResourceRegistry(t, ""), "DIFF")
			input.Lane.root = root
			input.Lane.Template = "./projects/_lanes/" + name
			input.Composer = prompt.NewComposer()
			result, err := Compose(context.Background(), input)
			if err == nil || strings.Contains(result.Prompt, sensitiveSentinel) {
				t.Errorf("template %q was read: err=%v", name, err)
			}
		})
	}
}
