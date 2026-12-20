package ragwire

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mrinspect/internal/rag"
	"mrinspect/internal/rag/resources"
)

const leakyPath = "/private/store/rag.sqlite"

func assertFixedDegradation(t *testing.T, degraded []string) {
	t.Helper()
	if len(degraded) == 0 {
		t.Fatal("want a degradation entry")
	}
	for _, entry := range degraded {
		if strings.Contains(entry, "/private") || strings.Contains(entry, "denied") || strings.Contains(entry, ".sqlite") {
			t.Errorf("degradation entry carries error detail: %q", entry)
		}
	}
}

func leakyResolver() *resolvedStore {
	return newResolvedStore(rag.ResolverConfig{}, func(context.Context, rag.ResolverConfig) (rag.StoreResolution, error) {
		return rag.StoreResolution{
			Degraded: []rag.DegradedEntry{{Source: "path", Err: errors.New("open " + leakyPath + ": permission denied")}},
		}, errors.New("resolve " + leakyPath + ": permission denied")
	})
}

func TestReviewPath_DegradationTextIsFixed(t *testing.T) {
	state, err := (&ReviewPath{store: leakyResolver()}).RetrieveForReview(context.Background(), "diff")
	if err != nil {
		t.Fatalf("RetrieveForReview: %v", err)
	}
	assertFixedDegradation(t, state.Degraded)
}

func TestResolvingRetriever_DegradationTextIsFixed(t *testing.T) {
	result, err := (&resolvingRetriever{store: leakyResolver()}).Retrieve(context.Background(), rag.Query{})
	if err != nil {
		t.Fatalf("Retrieve: %v", err)
	}
	assertFixedDegradation(t, result.Degraded)
}

func TestSanitizeRetrieverDegraded(t *testing.T) {
	got := sanitizeRetrieverDegraded([]string{
		"store unavailable: unable to open database file: " + leakyPath,
		"store retrieval unavailable: " + leakyPath,
		`resource set "docs" is not indexed in store`,
	})
	assertFixedDegradation(t, got)
	if got[2] != `resource set "docs" is not indexed in store` {
		t.Errorf("unrelated entry changed: %q", got[2])
	}
}

func TestFullLoader_DegradationTextIsFixed(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.md")
	if err := os.WriteFile(outside, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	set := resources.Set{Name: "s", Root: root, Mode: resources.ModeFull, Paths: []string{outside, filepath.Join(root, "gone.md")}}
	result, err := (resourceFullLoader{sets: []resources.Set{set}}).LoadFull(context.Background(), []string{"s"})
	if err != nil {
		t.Fatalf("LoadFull: %v", err)
	}
	if len(result.Degraded) != 2 {
		t.Fatalf("Degraded = %q, want two entries", result.Degraded)
	}
	for _, entry := range result.Degraded {
		if strings.Contains(entry, root) || strings.Contains(entry, outside) || strings.Contains(entry, "no such file") || strings.Contains(entry, "escapes") {
			t.Errorf("degradation entry carries a path or error text: %q", entry)
		}
	}
}
