package ragwire

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mrinspect/internal/rag/resources"
)

const sensitiveSentinel = "SENTINEL-SENSITIVE-RESOURCE"

func sensitiveRepo(t *testing.T) (root string, sensitive []string, ok string) {
	t.Helper()
	root = t.TempDir()
	for rel, body := range map[string]string{
		".env":        sensitiveSentinel,
		".git/config": sensitiveSentinel,
		"id_rsa":      sensitiveSentinel,
		"docs/ok.md":  "ordinary doc",
	} {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root, []string{filepath.Join(root, ".env"), filepath.Join(root, ".git", "config"), filepath.Join(root, "id_rsa")}, filepath.Join(root, "docs", "ok.md")
}

func TestDirectPathChunksSkipsSensitiveFiles(t *testing.T) {
	root, sensitive, ok := sensitiveRepo(t)
	chunks, skipped := directPathChunks(resources.Set{Name: "s", Root: root, Paths: append(sensitive, ok)})
	for _, c := range chunks {
		if strings.Contains(c.Text, sensitiveSentinel) {
			t.Errorf("sensitive content read from %q", c.Source)
		}
	}
	if len(chunks) != 1 || skipped != len(sensitive) {
		t.Errorf("want 1 chunk and %d skipped, got %d chunks and %d skipped", len(sensitive), len(chunks), skipped)
	}
}

func TestFullLoaderSkipsSensitiveFiles(t *testing.T) {
	root, sensitive, ok := sensitiveRepo(t)
	loader := resourceFullLoader{sets: []resources.Set{{
		Name: "s", Mode: resources.ModeFull, Root: root, Paths: append(sensitive, ok),
	}}}
	result, err := loader.LoadFull(context.Background(), []string{"s"})
	if err != nil {
		t.Fatalf("LoadFull: %v", err)
	}
	if len(result.Docs) != 1 || string(result.Docs[0].Bytes) != "ordinary doc" {
		t.Errorf("want only the ordinary doc, got %d docs", len(result.Docs))
	}
	for _, d := range result.Degraded {
		if strings.Contains(d, sensitiveSentinel) {
			t.Errorf("degraded text leaks content: %q", d)
		}
	}
	want := fmt.Sprintf("%d resource paths unavailable: hidden or secret file", len(sensitive))
	if len(result.Degraded) != 1 || result.Degraded[0] != want {
		t.Errorf("want one counted entry %q, got %v", want, result.Degraded)
	}
}
