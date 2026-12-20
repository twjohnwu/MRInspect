package ragwire

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"mrinspect/internal/rag"
	"mrinspect/internal/rag/resources"
)

func TestResolvingRetriever_MemoizesStoreResolution(t *testing.T) {
	var calls atomic.Int32
	store := newResolvedStore(rag.ResolverConfig{}, func(context.Context, rag.ResolverConfig) (rag.StoreResolution, error) {
		calls.Add(1)
		return rag.StoreResolution{Path: "unused-by-noop-retriever"}, nil
	})
	retriever := &resolvingRetriever{store: store}

	for range 3 {
		if _, err := retriever.Retrieve(context.Background(), rag.Query{}); err != nil {
			t.Fatalf("sequential Retrieve: %v", err)
		}
	}

	var workers sync.WaitGroup
	workers.Add(4)
	for range 4 {
		go func() {
			defer workers.Done()
			if _, err := retriever.Retrieve(context.Background(), rag.Query{}); err != nil {
				t.Errorf("concurrent Retrieve: %v", err)
			}
		}()
	}
	workers.Wait()

	if got := calls.Load(); got != 1 {
		t.Fatalf("resolver calls = %d, want exactly 1", got)
	}
}

func TestResolvingRetriever_CleansTempOnClose(t *testing.T) {
	file, err := os.CreateTemp(t.TempDir(), "resolved-store-*")
	if err != nil {
		t.Fatalf("CreateTemp: %v", err)
	}
	path := file.Name()
	if err := file.Close(); err != nil {
		t.Fatalf("close temp file: %v", err)
	}
	t.Cleanup(func() { _ = os.Remove(path) })

	store := newResolvedStore(rag.ResolverConfig{}, func(context.Context, rag.ResolverConfig) (rag.StoreResolution, error) {
		return rag.StoreResolution{
			Path:    path,
			Cleanup: func() error { return os.Remove(path) },
		}, nil
	})
	retriever := &resolvingRetriever{store: store}
	if _, err := retriever.Retrieve(context.Background(), rag.Query{}); err != nil {
		t.Fatalf("Retrieve: %v", err)
	}
	if err := retriever.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("resolved temp file still exists after Close; Stat error = %v", err)
	}
}

func TestResourceFullLoader_ConfinesReadsToSetRoot(t *testing.T) {
	tmp := t.TempDir()
	root := filepath.Join(tmp, "repo")
	outside := filepath.Join(tmp, "outside.md")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	for path, content := range map[string]string{
		outside:                          "SENTINEL-OUTSIDE-RESOURCE",
		filepath.Join(root, "inside.md"): "inside content",
	} {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape.md")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if err := os.Symlink(filepath.Join(root, "inside.md"), filepath.Join(root, "alias.md")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}

	loader := resourceFullLoader{sets: []resources.Set{{
		Name: "linked", Mode: resources.ModeFull, Root: root,
		Paths: []string{
			filepath.Join(root, "escape.md"),
			filepath.Join(root, "alias.md"),
			outside,
		},
	}}}
	result, err := loader.LoadFull(context.Background(), []string{"linked"})
	if err != nil {
		t.Fatalf("LoadFull: %v", err)
	}
	if len(result.Docs) != 1 || string(result.Docs[0].Bytes) != "inside content" {
		t.Errorf("want only the inside-root symlink loaded, got %d docs", len(result.Docs))
	}
	for _, doc := range result.Docs {
		if strings.Contains(string(doc.Bytes), "SENTINEL") {
			t.Errorf("outside content leaked via %q", doc.Source)
		}
	}
}
