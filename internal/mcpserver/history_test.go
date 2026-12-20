package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"mrinspect/internal/gitlab"
	"mrinspect/internal/lane"
	"mrinspect/internal/reviewer"
)

const historyBotID = findingsBotID

// historyStateLine renders a state line with the production writer.
func historyStateLine(sha, base string, mode reviewer.ReviewMode, round int) string {
	return reviewer.FormatState(reviewer.State{SHA: sha, Base: base, Mode: mode, Round: round})
}

// historyBody is a review note body: marker, optional line 2, text, optional block.
func historyBody(line2, block string) string {
	var b strings.Builder
	b.WriteString(reviewer.ReviewNoteMarker + "\n")
	if line2 != "" {
		b.WriteString(line2 + "\n")
	}
	b.WriteString("Full review at abc1234\n\n## Code Review\nLooks fine.\n")
	b.WriteString(block)
	return b.String()
}

// historyNote is a note by author with the given body and timestamps.
func historyNote(id, author int, body, created, updated string) gitlab.Note {
	return gitlab.Note{ID: id, Author: gitlab.Author{ID: author}, Body: body, CreatedAt: created, UpdatedAt: updated}
}

// callHistory runs review_history and fails the test on a protocol error.
func (e *findingsEnv) callHistory(t *testing.T, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), serverWait)
	defer cancel()
	res, err := e.cs.CallTool(ctx, &mcp.CallToolParams{Name: "review_history", Arguments: args})
	if err != nil {
		t.Fatalf("review_history: protocol error %v", err)
	}
	return res
}

// callHistoryMR runs review_history for the fixture MR.
func (e *findingsEnv) callHistoryMR(t *testing.T) *mcp.CallToolResult {
	t.Helper()
	return e.callHistory(t, map[string]any{"project_id": findingsProjectID, "mr_iid": findingsMRIID})
}

// historyEntries fails the test unless res is a successful result with an
// entries array, and returns the entries as generic maps.
func historyEntries(t *testing.T, res *mcp.CallToolResult) []map[string]any {
	t.Helper()
	if res.IsError {
		t.Fatalf("review_history is a tool error: %q", resultText(res))
	}
	out := decodeStructured(t, res)
	arr, ok := out["entries"].([]any)
	if !ok {
		t.Fatalf("entries = %v (%T), want a JSON array (present, not null)", out["entries"], out["entries"])
	}
	entries := make([]map[string]any, len(arr))
	for i, a := range arr {
		m, ok := a.(map[string]any)
		if !ok {
			t.Fatalf("entries[%d] = %v (%T), want an object", i, a, a)
		}
		entries[i] = m
	}
	return entries
}

// requireKeys fails unless m has exactly the given keys.
func requireKeys(t *testing.T, label string, m map[string]any, want ...string) {
	t.Helper()
	got := make([]string, 0, len(m))
	for k := range m {
		got = append(got, k)
	}
	wantSet := map[string]bool{}
	for _, k := range want {
		wantSet[k] = true
		if _, ok := m[k]; !ok {
			t.Errorf("%s: key %q is missing", label, k)
		}
	}
	for _, k := range got {
		if !wantSet[k] {
			t.Errorf("%s: unexpected key %q", label, k)
		}
	}
}

// requireNullState fails unless state is present and JSON null.
func requireNullState(t *testing.T, label string, e map[string]any) {
	t.Helper()
	v, present := e["state"]
	if !present {
		t.Errorf("%s: state is missing, want null", label)
	} else if v != nil {
		t.Errorf("%s: state = %v, want null", label, v)
	}
}

// requireState fails unless state is the object want.
func requireState(t *testing.T, label string, e map[string]any, want reviewer.State) {
	t.Helper()
	got, ok := e["state"].(map[string]any)
	if !ok {
		t.Errorf("%s: state = %v (%T), want an object", label, e["state"], e["state"])
		return
	}
	wantMap := map[string]any{"sha": want.SHA, "base": want.Base, "mode": string(want.Mode), "round": float64(want.Round)}
	if !reflect.DeepEqual(got, wantMap) {
		t.Errorf("%s: state = %v, want %v", label, got, wantMap)
	}
}

// TestReviewHistory_ListsBotReviewNotes covers REQ-06 / S-16: only bot-written
// notes whose first line is the marker are listed, newest note ID first, each
// with its state (line 2 only), findings status and, for ok, count and partial.
func TestReviewHistory_ListsBotReviewNotes(t *testing.T) {
	shaA, baseA := strings.Repeat("a", 40), strings.Repeat("b", 40)
	shaB, baseB := strings.Repeat("c", 40), strings.Repeat("d", 40)
	shaG, baseG := strings.Repeat("e", 40), strings.Repeat("f", 40)
	stateA := reviewer.State{SHA: shaA, Base: baseA, Mode: reviewer.ModeFull, Round: 1}
	stateB := reviewer.State{SHA: shaB, Base: baseB, Mode: reviewer.ModeUpdate, Round: 2}
	stateG := reviewer.State{SHA: shaG, Base: baseG, Mode: reviewer.ModeFull, Round: 0}

	twoFindings := []lane.MergedFinding{mergedFinding("nil deref", "high", "a.go", 3), mergedFinding("naming", "low", "b.go", 0)}
	block := func(fs []lane.MergedFinding, partial bool) string {
		return reviewer.EncodeFindingsBlock(reviewer.FindingsResult{Available: true, Partial: partial, Findings: fs})
	}
	badState := strings.Replace(historyStateLine(shaA, baseA, reviewer.ModeFull, 3), shaA, "zz"+shaA[2:], 1)
	if _, ok := reviewer.ParseState(badState); ok {
		t.Fatalf("fixture error: %q must not parse", badState)
	}

	// Note IDs rise A < G < B < E < C < H < D, while created_at falls: only the
	// note ID can produce the expected order, and the list order is shuffled.
	noteA := historyNote(20, historyBotID,
		historyBody(historyStateLine(shaA, baseA, reviewer.ModeFull, 1), block(twoFindings, false)),
		"2026-05-01T10:00:00.000Z", "2026-05-01T10:07:30.500Z") // edited: still listed
	noteG := historyNote(25, historyBotID,
		strings.ReplaceAll(historyBody(historyStateLine(shaG, baseG, reviewer.ModeFull, 0), block(twoFindings[:1], false)), "\n", "\r\n"),
		"2026-04-01T10:00:00.000Z", "2026-04-01T10:00:00.000Z") // CRLF note
	noteB := historyNote(35, historyBotID,
		historyBody(historyStateLine(shaB, baseB, reviewer.ModeUpdate, 2), ""),
		"2026-03-01T10:00:00.000Z", "2026-03-01T10:00:00.000Z") // no block
	noteE := historyNote(45, historyBotID,
		historyBody(historyStateLine(shaA, baseA, reviewer.ModeFull, 4), blockWithPayload("not json")),
		"2026-02-15T10:00:00.000Z", "2026-02-15T10:00:00.000Z") // unreadable block
	noteC := historyNote(50, historyBotID,
		historyBody("", block([]lane.MergedFinding{}, false)),
		"2026-02-01T10:00:00.000Z", "2026-02-01T10:00:00.000Z") // no state line, 0 findings
	noteH := historyNote(55, historyBotID,
		reviewer.ReviewNoteMarker+"\nFull review at abc1234\n"+historyStateLine(shaA, baseA, reviewer.ModeFull, 5)+"\n"+block(twoFindings[:1], true),
		"2026-01-15T10:00:00.000Z", "2026-01-15T10:00:00.000Z") // state on line 3, not 2
	noteD := historyNote(60, historyBotID,
		historyBody(badState, block(twoFindings[:1], true)),
		"2026-01-01T10:00:00.000Z", "2026-01-01T10:00:00.000Z") // malformed state, partial block

	human := historyNote(80, 9, historyBody(historyStateLine(shaA, baseA, reviewer.ModeFull, 9), block(twoFindings, false)),
		"2026-06-01T10:00:00.000Z", "2026-06-01T10:00:00.000Z") // forged marker, human author
	noMarker := historyNote(70, historyBotID, "## Code Review\n"+block(twoFindings, false),
		"2026-06-02T10:00:00.000Z", "2026-06-02T10:00:00.000Z") // bot, no marker
	markerNotFirst := historyNote(90, historyBotID, "intro\n"+historyBody(historyStateLine(shaA, baseA, reviewer.ModeFull, 9), block(twoFindings, false)),
		"2026-06-03T10:00:00.000Z", "2026-06-03T10:00:00.000Z") // marker on line 2

	notes := []gitlab.Note{noteB, human, noteA, noMarker, noteD, noteG, markerNotFirst, noteC, noteE, noteH}
	env := newFindingsEnv(t, Config{BotUserIDs: []int{historyBotID}}, notes)

	entries := historyEntries(t, env.callHistoryMR(t))

	// S-16 THEN: only the eight bot review notes, newest note ID first.
	var gotIDs []float64
	for _, e := range entries {
		id, _ := e["note_id"].(float64)
		gotIDs = append(gotIDs, id)
	}
	wantIDs := []float64{60, 55, 50, 45, 35, 25, 20}
	if !reflect.DeepEqual(gotIDs, wantIDs) {
		t.Fatalf("entry note_ids = %v, want %v (bot review notes only, by note ID descending)", gotIDs, wantIDs)
	}

	type want struct {
		label            string
		created, updated string
		state            *reviewer.State
		status           string
		count            int // -1 when findings_count and partial must be absent
		partial          bool
	}
	wants := []want{
		{"D 60 (malformed state)", "2026-01-01T10:00:00.000Z", "2026-01-01T10:00:00.000Z", nil, "ok", 1, true},
		{"H 55 (state on line 3)", "2026-01-15T10:00:00.000Z", "2026-01-15T10:00:00.000Z", nil, "ok", 1, true},
		{"C 50 (no state line, 0 findings)", "2026-02-01T10:00:00.000Z", "2026-02-01T10:00:00.000Z", nil, "ok", 0, false},
		{"E 45 (unreadable block)", "2026-02-15T10:00:00.000Z", "2026-02-15T10:00:00.000Z", &reviewer.State{SHA: shaA, Base: baseA, Mode: reviewer.ModeFull, Round: 4}, "no_structured_data", -1, false},
		{"B 35 (round 2, no block)", "2026-03-01T10:00:00.000Z", "2026-03-01T10:00:00.000Z", &stateB, "no_structured_data", -1, false},
		{"G 25 (CRLF, round 0)", "2026-04-01T10:00:00.000Z", "2026-04-01T10:00:00.000Z", &stateG, "ok", 1, false},
		{"A 20 (round 1, 2 findings, edited)", "2026-05-01T10:00:00.000Z", "2026-05-01T10:07:30.500Z", &stateA, "ok", 2, false},
	}
	for i, w := range wants {
		e := entries[i]
		if e["created_at"] != w.created || e["updated_at"] != w.updated {
			t.Errorf("%s: created_at/updated_at = %v/%v, want %s/%s", w.label, e["created_at"], e["updated_at"], w.created, w.updated)
		}
		if w.state == nil {
			requireNullState(t, w.label, e)
		} else {
			requireState(t, w.label, e, *w.state)
		}
		if e["findings_status"] != w.status {
			t.Errorf("%s: findings_status = %v, want %s", w.label, e["findings_status"], w.status)
		}
		if w.count < 0 {
			requireKeys(t, w.label, e, "note_id", "created_at", "updated_at", "state", "findings_status")
			requireAbsent(t, e, "findings_count", "partial")
			continue
		}
		requireKeys(t, w.label, e, "note_id", "created_at", "updated_at", "state", "findings_status", "findings_count", "partial")
		if e["findings_count"] != float64(w.count) {
			t.Errorf("%s: findings_count = %v, want %d", w.label, e["findings_count"], w.count)
		}
		if e["partial"] != w.partial {
			t.Errorf("%s: partial = %v, want %v", w.label, e["partial"], w.partial)
		}
	}

	// No AI provider call, no GitLab write.
	if env.providerCalls.Load() != 0 {
		t.Errorf("AI provider factory was called %d times, want 0", env.providerCalls.Load())
	}
	if env.gl.PostNoteCallCount() != 0 || env.gl.UpdateNoteCallCount() != 0 {
		t.Errorf("GitLab was written: PostNote=%d UpdateNote=%d, want 0/0", env.gl.PostNoteCallCount(), env.gl.UpdateNoteCallCount())
	}
	if env.gl.ListNotesCallCount() == 0 {
		t.Errorf("review_history never read the notes")
	}
}

// TestReviewHistory_EmptyAndGitLabFailures covers REQ-06 / S-17: no notes is an
// empty entries array, invalid arguments never reach GitLab, and a failed note
// read maps to its code without upstream text, for review_history and for the
// project_id source of list_findings.
func TestReviewHistory_EmptyAndGitLabFailures(t *testing.T) {
	cfg := Config{BotUserIDs: []int{historyBotID}}

	t.Run("no review notes: entries is an empty array, not an error", func(t *testing.T) {
		env := newFindingsEnv(t, cfg, nil)
		entries := historyEntries(t, env.callHistoryMR(t))
		if len(entries) != 0 {
			t.Errorf("entries = %v, want none", entries)
		}
		if env.gl.ListNotesCallCount() == 0 {
			t.Errorf("review_history never read the notes")
		}
	})

	t.Run("notes but none is a bot review note: entries is empty", func(t *testing.T) {
		human := historyNote(3, 9, historyBody("", ""), "2026-01-01T00:00:00Z", "2026-01-01T00:00:00Z")
		env := newFindingsEnv(t, cfg, []gitlab.Note{human})
		if entries := historyEntries(t, env.callHistoryMR(t)); len(entries) != 0 {
			t.Errorf("entries = %v, want none", entries)
		}
	})

	t.Run("invalid arguments are invalid_argument before any GitLab call", func(t *testing.T) {
		env := newFindingsEnv(t, cfg, []gitlab.Note{botNote(21, historyBotID, threeFindings())})
		cases := []struct {
			name string
			args map[string]any
		}{
			{"project_id empty", map[string]any{"project_id": "", "mr_iid": 5}},
			{"project_id not digits", map[string]any{"project_id": "12a", "mr_iid": 5}},
			{"project_id with a sign", map[string]any{"project_id": "-1", "mr_iid": 5}},
			{"mr_iid zero", map[string]any{"project_id": "100", "mr_iid": 0}},
			{"mr_iid negative", map[string]any{"project_id": "100", "mr_iid": -3}},
		}
		for _, c := range cases {
			res := env.callHistory(t, c.args)
			if !res.IsError || !strings.HasPrefix(resultText(res), "invalid_argument:") {
				t.Errorf("%s: result = %q (error=%v), want invalid_argument", c.name, resultText(res), res.IsError)
			}
		}
		if env.gl.ListNotesCallCount() != 0 || env.gitLabFactory.Load() != 0 || env.providerCalls.Load() != 0 {
			t.Errorf("GitLab or AI was used for invalid arguments: ListNotes=%d factory=%d provider=%d",
				env.gl.ListNotesCallCount(), env.gitLabFactory.Load(), env.providerCalls.Load())
		}
	})

	t.Run("note read failures map to codes and carry no upstream text", func(t *testing.T) {
		cases := []struct {
			name string
			err  error
			code string
		}{
			{"plain error, no status", errors.New("ListNotes: boom " + upstreamCanary), "gitlab_error"},
			{"HTTP 404", fmt.Errorf("ListNotes: %w %s", gitlab.StatusError{Status: 404}, upstreamCanary), "not_found"},
			{"HTTP 401", fmt.Errorf("ListNotes: %w %s", gitlab.StatusError{Status: 401}, upstreamCanary), "forbidden"},
			{"HTTP 403", fmt.Errorf("ListNotes: %w %s", gitlab.StatusError{Status: 403}, upstreamCanary), "forbidden"},
			{"HTTP 500", fmt.Errorf("ListNotes: %w %s", gitlab.StatusError{Status: 500}, upstreamCanary), "gitlab_error"},
			{"request error", fmt.Errorf("ListNotes: %w", gitlab.RequestError{Err: errors.New("dial " + upstreamCanary)}), "gitlab_error"},
			{"notes too large", fmt.Errorf("ListNotes: %w %s", gitlab.ErrNotesTooLarge, upstreamCanary), "gitlab_error"},
		}
		tools := []struct {
			name string
			call func(*findingsEnv) *mcp.CallToolResult
		}{
			{"review_history", func(e *findingsEnv) *mcp.CallToolResult { return e.callHistoryMR(t) }},
			{"list_findings", func(e *findingsEnv) *mcp.CallToolResult { return e.callMR(t, nil) }},
		}
		for _, c := range cases {
			for _, tool := range tools {
				env := newFindingsEnv(t, cfg, []gitlab.Note{botNote(21, historyBotID, threeFindings())})
				env.gl.SetListNotesBoundedError(c.err)
				res := tool.call(env)
				text := resultText(res)
				if !res.IsError || !strings.HasPrefix(text, c.code+":") {
					t.Errorf("%s / %s: result = %q (error=%v), want %s", tool.name, c.name, text, res.IsError, c.code)
				}
				if strings.Contains(text, upstreamCanary) {
					t.Errorf("%s / %s: message leaks upstream text: %q", tool.name, c.name, text)
				}
			}
		}
	})
}
