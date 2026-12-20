package ragwire

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mrinspect/internal/rag/resources"
)

// A spelling the filesystem folds onto a secret file's name must not reach the
// prompt through a direct resource path.
func TestDirectPathChunksSkipsFoldedSecretNames(t *testing.T) {
	for _, spelling := range []string{"\u017fecrets.yaml", "SECRETS.yaml"} {
		t.Run(spelling, func(t *testing.T) {
			root := t.TempDir()
			real := filepath.Join(root, "secrets.yaml")
			if err := os.WriteFile(real, []byte(sensitiveSentinel), 0o644); err != nil {
				t.Fatal(err)
			}
			want, err := os.Stat(real)
			if err != nil {
				t.Fatal(err)
			}
			folded := filepath.Join(root, spelling)
			if got, err := os.Stat(folded); err != nil || !os.SameFile(want, got) {
				t.Skipf("filesystem does not fold %q onto secrets.yaml", spelling)
			}
			chunks, skipped := directPathChunks(resources.Set{Name: "s", Root: root, Paths: []string{folded}})
			for _, c := range chunks {
				if strings.Contains(c.Text, sensitiveSentinel) {
					t.Errorf("secret content read through %q", spelling)
				}
			}
			if skipped != 1 {
				t.Errorf("skipped = %d, want 1", skipped)
			}
		})
	}
}
