package reviewer

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mrinspect/internal/logger"
)

// TestRun_LaneConfigDegradationIsFixedText verifies that a lanes.yaml decode
// error (which quotes scalar bytes and the file path) never reaches the posted
// note, while the full error reaches the log.
func TestRun_LaneConfigDegradationIsFixedText(t *testing.T) {
	r, gl := newReviewerFixture(t, fakeComposer{prompt: "single prompt"})
	r.cfg.ReviewMode = "multi"
	r.ai = newModeRoutingProvider()
	var logged bytes.Buffer
	r.log = logger.NewWithWriter(slog.LevelDebug, filepath.Join(t.TempDir(), "metrics.json"), &logged)
	root := t.TempDir()
	lanesPath := filepath.Join(root, "projects", "lanes.yaml")
	if err := os.MkdirAll(filepath.Dir(lanesPath), 0o755); err != nil {
		t.Fatal(err)
	}
	const leaked = "LEAKEDSCALAR"
	if err := os.WriteFile(lanesPath, []byte("lanes:\n  - id: a\n    topK: "+leaked+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r.SetMultiLaneReviewPath(MultiLaneReviewPath{RepoRoot: root, ModelLimits: reviewerModelLimits()})

	r.Run(context.Background())

	note := gl.lastNote(t)
	if !strings.Contains(note, "MRInspect degradation: lanes configuration could not be loaded") {
		t.Errorf("note lacks the lanes degradation line: %q", note)
	}
	for _, forbidden := range []string{"LEAKEDS", root, "yaml:", "cannot unmarshal"} {
		if strings.Contains(note, forbidden) {
			t.Errorf("note carries %q: %q", forbidden, note)
		}
	}
	if !strings.Contains(logged.String(), "LEAKEDS") {
		t.Errorf("full load error missing from log: %q", logged.String())
	}
}

type failingStorePath struct{ err error }

func (p failingStorePath) RetrieveForReview(context.Context, string) (ReviewRAGState, error) {
	return ReviewRAGState{}, p.err
}

// TestRun_RAGRetrievalFailureFooterIsFixedText verifies that a retrieval error
// carrying a store path reaches the log but not the posted footer.
func TestRun_RAGRetrievalFailureFooterIsFixedText(t *testing.T) {
	r, gl := newReviewerFixture(t, fakeComposer{prompt: "RAG prompt"})
	var logged bytes.Buffer
	r.log = logger.NewWithWriter(slog.LevelDebug, filepath.Join(t.TempDir(), "metrics.json"), &logged)
	r.rag.ReviewPath = failingStorePath{err: errors.New("open /private/store/rag.sqlite: permission denied")}

	r.Run(context.Background())

	note := gl.lastNote(t)
	if !strings.Contains(note, "degraded: RAG retrieval failed") {
		t.Errorf("footer lacks the retrieval degradation: %q", note)
	}
	if strings.Contains(note, "/private/store") || strings.Contains(note, "permission denied") {
		t.Errorf("footer carries the retrieval error: %q", note)
	}
	if !strings.Contains(logged.String(), "/private/store/rag.sqlite") {
		t.Errorf("full retrieval error missing from log: %q", logged.String())
	}
}
