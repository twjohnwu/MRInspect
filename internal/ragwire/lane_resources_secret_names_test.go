package ragwire

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mrinspect/internal/rag/resources"
)

func writeSecretNameFixtures(t *testing.T, root string) []string {
	t.Helper()
	names := []string{"credentials.json", "service-account.json", "secrets.yaml", "token.json", "vault.kdbx"}
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(root, name), []byte("SENTINEL-SECRET-NAME-CONTENT"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "notes.md"), []byte("ordinary notes"), 0o644); err != nil {
		t.Fatal(err)
	}
	return names
}

func TestResourceFullLoader_DirectorySetSkipsSecretNames(t *testing.T) {
	root := t.TempDir()
	writeSecretNameFixtures(t, root)
	loader := resourceFullLoader{sets: []resources.Set{{
		Name: "dir", Mode: resources.ModeFull, Root: root, Paths: []string{root}, Include: []string{"**/*"},
	}}}
	result, err := loader.LoadFull(context.Background(), []string{"dir"})
	if err != nil {
		t.Fatalf("LoadFull: %v", err)
	}
	for _, doc := range result.Docs {
		if strings.Contains(string(doc.Bytes), "SENTINEL") {
			t.Errorf("secret-named file reached the prompt via %q", doc.Source)
		}
	}
	if len(result.Docs) != 1 {
		t.Errorf("want only notes.md, got %d docs", len(result.Docs))
	}
}

func TestResourceFullLoader_DirectPathRejectsSecretNames(t *testing.T) {
	root := t.TempDir()
	names := writeSecretNameFixtures(t, root)
	var paths []string
	for _, name := range names {
		paths = append(paths, filepath.Join(root, name))
	}
	loader := resourceFullLoader{sets: []resources.Set{{
		Name: "direct", Mode: resources.ModeFull, Root: root, Paths: paths,
	}}}
	result, err := loader.LoadFull(context.Background(), []string{"direct"})
	if err != nil {
		t.Fatalf("LoadFull: %v", err)
	}
	if len(result.Docs) != 0 {
		t.Errorf("want no docs from secret-named direct paths, got %d", len(result.Docs))
	}
}
