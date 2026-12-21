package toolselecteval

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"mrinspect/internal/ai"
	"mrinspect/internal/mcpserver"
)

// scriptedResponse is one reply the fake provider plays.
type scriptedResponse struct {
	result ai.TurnResult
	err    error
}

// fakeProvider records every request and plays scripted responses in order;
// past the script it returns an empty response.
type fakeProvider struct {
	now      func() time.Time
	requests []ai.TurnRequest
	sentAt   []time.Time
	script   []scriptedResponse
}

func (f *fakeProvider) GenerateTurn(_ context.Context, req ai.TurnRequest) (ai.TurnResult, error) {
	f.requests = append(f.requests, req)
	f.sentAt = append(f.sentAt, f.now())
	i := len(f.requests) - 1
	if i >= len(f.script) {
		return ai.TurnResult{}, nil
	}
	return f.script[i].result, f.script[i].err
}

// fakeClock is a controllable clock; sleep advances it without waiting.
type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time { return c.t }

func (c *fakeClock) sleep(_ context.Context, d time.Duration) error {
	c.t = c.t.Add(d)
	return nil
}

func newRunDeps(t *testing.T, prov *fakeProvider, tools []mcpserver.ToolDefinition, qs []Question, runs int) (Deps, string) {
	t.Helper()
	clock := &fakeClock{t: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	prov.now = clock.now
	statePath := filepath.Join(t.TempDir(), "state.jsonl")
	return Deps{
		Provider:     prov,
		ProviderName: "fake",
		Model:        "fake-model",
		Tools:        tools,
		Questions:    qs,
		Runs:         runs,
		StatePath:    statePath,
		Now:          clock.now,
		Sleep:        clock.sleep,
		Log:          slog.New(slog.NewTextHandler(io.Discard, nil)),
	}, statePath
}

func toolCall(name, args string) ai.TurnResult {
	return ai.TurnResult{ToolCalls: []ai.ToolCall{{ID: "c1", Name: name, Args: json.RawMessage(args)}}}
}

func stateLines(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatalf("read state file: %v", err)
	}
	text := strings.TrimRight(string(data), "\n")
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

// REQ-02 / S-02: the request carries the server's own tool definitions;
// the degraded variant changes only one description.
func TestRun_SendsServerToolDefinitions(t *testing.T) {
	tools, err := mcpserver.ToolDefinitions(context.Background())
	if err != nil {
		t.Fatalf("ToolDefinitions: %v", err)
	}
	wantNames := []string{"list_findings", "review_history", "review_mr"}
	if len(tools) != len(wantNames) {
		t.Fatalf("server advertises %d tools, want %d", len(tools), len(wantNames))
	}
	for i, n := range wantNames {
		if tools[i].Name != n {
			t.Fatalf("tool %d = %q, want %q", i, tools[i].Name, n)
		}
	}

	prov := &fakeProvider{script: []scriptedResponse{
		{result: toolCall("review_mr", `{"mr_iid":1}`)},
		{result: toolCall("review_mr", `{"mr_iid":1}`)},
	}}
	// The degraded round only sends questions labelled with the degraded tool.
	qs := []Question{{ID: "q1", Lang: "en", Prompt: "Review merge request 1", Tool: "review_history"}}
	deps, _ := newRunDeps(t, prov, tools, qs, 1)
	opts := Options{Degrade: "review_history", Interval: 13 * time.Second}

	if _, err := Run(context.Background(), opts, deps); err != nil {
		t.Fatalf("Run: %v", err)
	}

	if len(prov.requests) != 2 {
		t.Fatalf("provider called %d times, want 2", len(prov.requests))
	}
	normal, degraded := prov.requests[0], prov.requests[1]

	if len(normal.Tools) != 3 {
		t.Fatalf("normal request has %d tool specs, want 3", len(normal.Tools))
	}
	for i, spec := range normal.Tools {
		if spec.Name != tools[i].Name || spec.Description != tools[i].Description ||
			!bytes.Equal(spec.Parameters, tools[i].InputSchema) {
			t.Errorf("normal tool spec %d (%q) differs from the server definition", i, spec.Name)
		}
	}
	if !normal.OmitHint || !degraded.OmitHint {
		t.Errorf("OmitHint = %v / %v, want true on both requests", normal.OmitHint, degraded.OmitHint)
	}

	if len(degraded.Tools) != len(normal.Tools) {
		t.Fatalf("degraded request has %d tool specs, want %d", len(degraded.Tools), len(normal.Tools))
	}
	for i, spec := range degraded.Tools {
		want := normal.Tools[i]
		if spec.Name == "review_history" {
			if spec.Description != "A tool." {
				t.Errorf("degraded review_history description = %q, want %q", spec.Description, "A tool.")
			}
			want.Description = "A tool."
		}
		if !reflect.DeepEqual(spec, want) {
			t.Errorf("degraded tool spec %d (%q) differs from normal beyond the description", i, spec.Name)
		}
	}
	if normal.Prompt != degraded.Prompt {
		t.Errorf("prompt differs between variants")
	}
}

// REQ-02 / S-05: pacing, no retry, empty responses are incomplete; also
// REQ-04: argument text over 8 KiB is stored truncated to 8 KiB.
func TestRun_PacingNoRetryAndEmptyResponses(t *testing.T) {
	tools := []mcpserver.ToolDefinition{
		{Name: "list_findings", Description: "Lists findings.", InputSchema: json.RawMessage(`{"type":"object"}`)},
		{Name: "review_history", Description: "Shows history.", InputSchema: json.RawMessage(`{"type":"object"}`)},
		{Name: "review_mr", Description: "Reviews an MR.", InputSchema: json.RawMessage(`{"type":"object"}`)},
	}
	bigArgs := `{"note":"` + strings.Repeat("x", 9000) + `"}`
	prov := &fakeProvider{script: []scriptedResponse{
		{result: toolCall("review_mr", bigArgs)},
		{result: ai.TurnResult{}},
		{result: ai.TurnResult{Text: " \n\t "}},
		{result: ai.TurnResult{Text: "I would not call a tool."}},
		{err: errors.New("quota exceeded")},
	}}
	qs := []Question{{ID: "q1", Lang: "en", Prompt: "Review merge request 1", Tool: "review_mr"}}
	deps, statePath := newRunDeps(t, prov, tools, qs, 5)
	opts := Options{Interval: 13 * time.Second}

	res, err := Run(context.Background(), opts, deps)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	if len(prov.requests) != 5 {
		t.Fatalf("provider called %d times, want 5", len(prov.requests))
	}
	// Five calls for five requested runs: a failed or empty run was not resent.
	for i := 1; i < len(prov.sentAt); i++ {
		if gap := prov.sentAt[i].Sub(prov.sentAt[i-1]); gap < 13*time.Second {
			t.Errorf("requests %d and %d sent %v apart, want at least 13s", i-1, i, gap)
		}
	}

	if len(res.Slots) != 5 {
		t.Fatalf("Result has %d slots, want 5", len(res.Slots))
	}
	wantComplete := []bool{true, false, false, true, false}
	for i, s := range res.Slots {
		if s.Run != i+1 {
			t.Errorf("slot %d has Run %d, want %d", i, s.Run, i+1)
		}
		if got := s.Record != nil; got != wantComplete[i] {
			t.Errorf("run %d complete = %v, want %v", i+1, got, wantComplete[i])
		}
	}
	if res.Incomplete() != 3 {
		t.Errorf("Incomplete() = %d, want 3", res.Incomplete())
	}

	lines := stateLines(t, statePath)
	if len(lines) != 2 {
		t.Fatalf("state file has %d lines, want 2", len(lines))
	}
	var first Record
	if err := json.Unmarshal([]byte(lines[0]), &first); err != nil {
		t.Fatalf("state line 1 is not a record: %v", err)
	}
	if got := len(first.ArgsText); got != 8<<10 {
		t.Errorf("stored args_text length = %d, want %d", got, 8<<10)
	}
}
