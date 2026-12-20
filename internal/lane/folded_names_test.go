package lane

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mrinspect/internal/prompt"
)

// A template spelling the filesystem folds onto a secret file's name must not
// be read into the prompt.
func TestComposeRefusesFoldedSecretNamedTemplates(t *testing.T) {
	for _, spelling := range []string{"\u017fecrets.yaml", "SECRETS.yaml"} {
		t.Run(spelling, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, "projects", "_lanes")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			real := filepath.Join(dir, "secrets.yaml")
			if err := os.WriteFile(real, []byte(sensitiveSentinel), 0o644); err != nil {
				t.Fatal(err)
			}
			want, err := os.Stat(real)
			if err != nil {
				t.Fatal(err)
			}
			if got, err := os.Stat(filepath.Join(dir, spelling)); err != nil || !os.SameFile(want, got) {
				t.Skipf("filesystem does not fold %q onto secrets.yaml", spelling)
			}
			input := composeTestInput(t, Lane{ID: "a"}, nil, loadComposeResourceRegistry(t, ""), "DIFF")
			input.Lane.root = root
			input.Lane.Template = "./projects/_lanes/" + spelling
			input.Composer = prompt.NewComposer()
			result, err := Compose(context.Background(), input)
			if err == nil || strings.Contains(result.Prompt, sensitiveSentinel) {
				t.Errorf("template %q was read: err=%v", spelling, err)
			}
		})
	}
}
