package toolselecteval

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mrinspect/internal/mcpserver"
)

func failureTestTools(t *testing.T) []mcpserver.ToolDefinition {
	t.Helper()
	tools, err := mcpserver.ToolDefinitions(context.Background())
	if err != nil {
		t.Fatalf("ToolDefinitions: %v", err)
	}
	return tools
}

func failureTestQuestions(n int) []Question {
	ids := []string{"q1", "q2", "q3"}
	qs := make([]Question, n)
	for i := range qs {
		qs[i] = Question{ID: ids[i], Lang: "en", Prompt: "Review merge request " + ids[i], Tool: "review_mr"}
	}
	return qs
}

// A failed state write must leave the report incomplete: every requested slot
// is returned and the unsaved record does not count as completed.
func TestRun_StateWriteFailureKeepsReportIncomplete(t *testing.T) {
	tools := failureTestTools(t)
	call := scriptedResponse{result: toolCall("review_mr", `{"mr_iid":1}`)}
	prov := &fakeProvider{script: []scriptedResponse{call, call, call}}
	qs := failureTestQuestions(3)
	deps, _ := newRunDeps(t, prov, tools, qs, 1)

	// The state file's parent is a regular file, so it can never be created.
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, nil, 0o644); err != nil {
		t.Fatalf("write blocker: %v", err)
	}
	deps.StatePath = filepath.Join(blocker, "state.jsonl")
	opts := Options{Interval: 13 * time.Second}

	res, err := Run(context.Background(), opts, deps)
	if err == nil {
		t.Fatal("Run returned a nil error after a failed state write")
	}
	if len(res.Slots) != 3 {
		t.Errorf("len(Slots) = %d, want 3", len(res.Slots))
	}
	if got := res.Incomplete(); got != 3 {
		t.Errorf("Incomplete() = %d, want 3", got)
	}
	if len(prov.requests) != 1 {
		t.Errorf("provider called %d times, want 1", len(prov.requests))
	}
	names := make([]string, len(tools))
	for i, tl := range tools {
		names[i] = tl.Name
	}
	text, complete := BuildReport(Header{ToolNames: names, Questions: len(qs), RunsPerQuestion: 1}, res, opts)
	if complete {
		t.Error("BuildReport complete = true, want false")
	}
	var status string
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, "完成狀況") {
			status = line
			break
		}
	}
	if !strings.HasPrefix(status, "INCOMPLETE") {
		t.Errorf("status line %q does not start with INCOMPLETE", status)
	}
}

func TestRun_CancelledContextReturnsEverySlot(t *testing.T) {
	tools := failureTestTools(t)
	prov := &fakeProvider{}
	deps, _ := newRunDeps(t, prov, tools, failureTestQuestions(2), 2)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	res, err := Run(ctx, Options{Interval: 13 * time.Second}, deps)
	if err == nil {
		t.Fatal("Run returned a nil error for a cancelled context")
	}
	if len(res.Slots) != 4 {
		t.Errorf("len(Slots) = %d, want 4", len(res.Slots))
	}
	if got := res.Incomplete(); got != 4 {
		t.Errorf("Incomplete() = %d, want 4", got)
	}
	if len(prov.requests) != 0 {
		t.Errorf("provider called %d times, want 0", len(prov.requests))
	}
}
