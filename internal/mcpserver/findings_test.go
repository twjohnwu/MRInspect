package mcpserver

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"mrinspect/internal/ai"
	"mrinspect/internal/config"
	"mrinspect/internal/gitlab"
	"mrinspect/internal/interfaces"
	"mrinspect/internal/lane"
	"mrinspect/internal/logger"
	"mrinspect/internal/reviewer"
	"mrinspect/internal/testfake"
)

const (
	findingsProjectID = "100"
	findingsMRIID     = 5
	findingsBotID     = 7
)

// mergedFinding is one finding as the reviewer holds it before it is written
// into a block.
func mergedFinding(title, severity, file string, line int) lane.MergedFinding {
	f := lane.Finding{Title: title, Severity: lane.Severity(severity), Rationale: "why " + title, File: file}
	if line > 0 {
		f.Line = &line
	}
	return lane.MergedFinding{Finding: f, ReportedBy: []string{"single"}}
}

// threeFindings is the S-15 set: high/a.go, low/a.go, high/b.go.
func threeFindings() []lane.MergedFinding {
	return []lane.MergedFinding{
		mergedFinding("first", "high", "a.go", 3),
		mergedFinding("second", "low", "a.go", 9),
		mergedFinding("third", "high", "b.go", 0),
	}
}

func availableResult(fs []lane.MergedFinding) reviewer.FindingsResult {
	return reviewer.FindingsResult{Available: true, Findings: fs}
}

// reviewNoteBody is a review note body: marker first, some text, then the block
// as the last line.
func reviewNoteBody(block string) string {
	return reviewer.ReviewNoteMarker + "\n## Code Review\nLooks mostly fine.\n" + block
}

// botNote is a note by author with a valid block of fs.
func botNote(id, author int, fs []lane.MergedFinding) gitlab.Note {
	return gitlab.Note{
		ID:        id,
		Author:    gitlab.Author{ID: author},
		Body:      reviewNoteBody(reviewer.EncodeFindingsBlock(availableResult(fs))),
		CreatedAt: "2026-01-01T00:00:00Z",
		UpdatedAt: "2026-01-01T00:00:00Z",
	}
}

// blockWithPayload wraps payload in a version-1 block line.
func blockWithPayload(payload string) string {
	return reviewer.FindingsBlockOpen + base64.StdEncoding.EncodeToString([]byte(payload)) + reviewer.FindingsBlockClose
}

// findingsEnv is a server whose GitLab client is a fake holding the given notes.
type findingsEnv struct {
	gl            *testfake.FakeGitLabClient
	srv           *Server
	cs            *mcp.ClientSession
	log           *syncBuffer
	gitLabFactory atomic.Int32 // GitLabFor calls
	providerCalls atomic.Int32 // ProviderFor calls
}

// newFindingsEnv builds a server with mcpCfg and notes returned, in the given
// order, for every note listing. The fake does not page: it returns the whole
// slice at once, in exactly this order.
func newFindingsEnv(t *testing.T, mcpCfg Config, notes []gitlab.Note) *findingsEnv {
	t.Helper()
	e := &findingsEnv{
		gl:  &testfake.FakeGitLabClient{DefaultListNotesResponse: testfake.ListNotesResponse{Notes: notes}},
		log: &syncBuffer{},
	}
	deps := newTestDeps()
	deps.MCP = mcpCfg
	deps.LogWriter = e.log
	deps.GitLabFor = func(config.Config, *logger.Logger) interfaces.IGitLabClient {
		e.gitLabFactory.Add(1)
		return e.gl
	}
	deps.ProviderFor = func(config.Config, *logger.Logger) (ai.Provider, error) {
		e.providerCalls.Add(1)
		return nil, errors.New("list_findings must not call the AI provider")
	}
	srv, err := New(deps)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	e.srv = srv
	e.cs = connectServer(t, srv)
	return e
}

// call runs list_findings with args and fails the test on a protocol error.
func (e *findingsEnv) call(t *testing.T, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), serverWait)
	defer cancel()
	res, err := e.cs.CallTool(ctx, &mcp.CallToolParams{Name: "list_findings", Arguments: args})
	if err != nil {
		t.Fatalf("list_findings: protocol error %v", err)
	}
	return res
}

// callMR runs list_findings for the fixture MR.
func (e *findingsEnv) callMR(t *testing.T, extra map[string]any) *mcp.CallToolResult {
	t.Helper()
	args := map[string]any{"project_id": findingsProjectID, "mr_iid": findingsMRIID}
	for k, v := range extra {
		args[k] = v
	}
	return e.call(t, args)
}

// warnReasons returns the reason attribute of every Warn line in the log
// ("" for a Warn without one).
func (e *findingsEnv) warnReasons(t *testing.T) []string {
	t.Helper()
	var reasons []string
	for _, line := range strings.Split(e.log.String(), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("log line is not JSON: %q", line)
		}
		if rec["level"] == "WARN" {
			reason, _ := rec["reason"].(string)
			reasons = append(reasons, reason)
		}
	}
	return reasons
}

// okOutput fails the test unless res is a successful result, and returns its
// structured content.
func okOutput(t *testing.T, res *mcp.CallToolResult) map[string]any {
	t.Helper()
	if res.IsError {
		t.Fatalf("list_findings is a tool error: %q", resultText(res))
	}
	return decodeStructured(t, res)
}

// wantItems is the JSON form of the items list a block of fs must produce.
func wantItems(t *testing.T, fs []lane.MergedFinding) []any {
	t.Helper()
	raw, err := json.Marshal(reviewer.BlockFindings(availableResult(fs)))
	if err != nil {
		t.Fatalf("marshal want items: %v", err)
	}
	var items []any
	if err := json.Unmarshal(raw, &items); err != nil {
		t.Fatalf("decode want items: %v", err)
	}
	return items
}

// requireAbsent fails when out has any of keys.
func requireAbsent(t *testing.T, out map[string]any, keys ...string) {
	t.Helper()
	for _, k := range keys {
		if v, present := out[k]; present {
			t.Errorf("key %q is present (%v), want it omitted", k, v)
		}
	}
}

// requireItems checks items is a JSON array equal to want (an empty want means
// a present, empty array, not an omitted key).
func requireItems(t *testing.T, out map[string]any, want []any) {
	t.Helper()
	got, present := out["items"]
	if !present {
		t.Fatalf("items is missing, want %d items", len(want))
	}
	arr, ok := got.([]any)
	if !ok {
		t.Fatalf("items = %v (%T), want an array", got, got)
	}
	if len(arr) != len(want) {
		t.Fatalf("len(items) = %d, want %d", len(arr), len(want))
	}
	if len(want) > 0 && !reflect.DeepEqual(arr, want) {
		t.Errorf("items differ:\n got %v\nwant %v", arr, want)
	}
}

// requireItemCount checks items is a present JSON array of n entries.
func requireItemCount(t *testing.T, out map[string]any, n int) {
	t.Helper()
	arr, ok := out["items"].([]any)
	if !ok {
		t.Fatalf("items = %v (%T), want an array", out["items"], out["items"])
	}
	if len(arr) != n {
		t.Errorf("len(items) = %d, want %d", len(arr), n)
	}
}

// TestListFindings_DecodesBlockPerTable covers REQ-05 / S-13: one sub-test per
// row of the Decision table "findings 區塊的讀取", in table order.
func TestListFindings_DecodesBlockPerTable(t *testing.T) {
	two := []lane.MergedFinding{mergedFinding("nil deref", "high", "a.go", 3), mergedFinding("naming", "low", "b.go", 0)}
	many := make([]lane.MergedFinding, 120)
	for i := range many {
		many[i] = mergedFinding(fmt.Sprintf("finding %d", i), "medium", "m.go", i+1)
	}
	urgent := []lane.MergedFinding{mergedFinding("odd one", "urgent", "u.go", 1), mergedFinding("normal", "high", "u.go", 2)}
	validBlock := func(fs []lane.MergedFinding) string { return reviewer.EncodeFindingsBlock(availableResult(fs)) }
	crlf := func(s string) string { return strings.ReplaceAll(s, "\n", "\r\n") }
	huge := []lane.MergedFinding{mergedFinding("big", "high", "a.go", 1)}
	huge[0].Rationale = strings.Repeat("x", reviewer.FindingsBlockLineLimit+1)

	rows := []struct {
		name   string
		body   string
		status string
		reason string // for status no_structured_data
		want   []lane.MergedFinding
	}{
		{"valid block on the last line, 2 findings", reviewNoteBody(validBlock(two)), "ok", "", two},
		{"valid block, CRLF line endings", crlf(reviewNoteBody(validBlock(two))), "ok", "", two},
		{"valid block followed by two blank lines", reviewNoteBody(validBlock(two)) + "\n\n\n", "ok", "", two},
		{"valid block, findings is an empty array", reviewNoteBody(validBlock(nil)), "ok", "", nil},
		{"valid block, 120 findings", reviewNoteBody(validBlock(many)), "ok", "", many},
		{"valid block, one severity is urgent", reviewNoteBody(validBlock(urgent)), "ok", "", urgent},
		{"CRLF line endings and two blank lines after the block", crlf(reviewNoteBody(validBlock(two)) + "\n\n\n"), "ok", "", two},
		{"no block line", reviewNoteBody("closing words, no block"), "no_structured_data", "no_block", nil},
		{"block line is not the last non-blank line", reviewNoteBody(validBlock(two)) + "\nA trailing sentence.", "no_structured_data", "no_block", nil},
		{"block line over 262144 bytes", reviewNoteBody(validBlock(huge)), "no_structured_data", "too_large", nil},
		{"version is v=2", reviewNoteBody(strings.Replace(validBlock(two), "v=1", "v=2", 1)), "no_structured_data", "unsupported_version", nil},
		{"base64 cannot be decoded", reviewNoteBody(reviewer.FindingsBlockOpen + "%%%not base64%%%" + reviewer.FindingsBlockClose), "no_structured_data", "bad_base64", nil},
		{"decoded content is not valid JSON", reviewNoteBody(blockWithPayload("this is { not json")), "no_structured_data", "invalid_json", nil},
		{"valid JSON but a finding has no title", reviewNoteBody(blockWithPayload(`{"partial":false,"findings":[{"title":"ok one","severity":"high"},{"severity":"high","rationale":"r"}]}`)), "no_structured_data", "invalid_json", nil},
	}

	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			// GIVEN one bot-authored review note with this body
			const noteID = 11
			env := newFindingsEnv(t, Config{BotUserIDs: []int{findingsBotID}}, []gitlab.Note{
				{ID: noteID, Author: gitlab.Author{ID: findingsBotID}, Body: row.body},
			})

			// WHEN list_findings is called with project_id and mr_iid
			res := env.callMR(t, nil)
			out := okOutput(t, res)

			// THEN source, note_id and status follow the table
			if out["source"] != "note" {
				t.Errorf("source = %v, want note", out["source"])
			}
			if out["note_id"] != float64(noteID) {
				t.Errorf("note_id = %v, want %d", out["note_id"], noteID)
			}
			if out["status"] != row.status {
				t.Fatalf("status = %v, want %s", out["status"], row.status)
			}
			reasons := env.warnReasons(t)
			if row.status == "ok" {
				// AND items equal the findings that were written, total_count counts them
				if out["total_count"] != float64(len(row.want)) {
					t.Errorf("total_count = %v, want %d", out["total_count"], len(row.want))
				}
				if _, ok := out["partial"].(bool); !ok {
					t.Errorf("partial = %v, want a boolean", out["partial"])
				}
				requireItems(t, out, wantItems(t, row.want))
				if len(reasons) != 0 {
					t.Errorf("Warn lines for a readable block: %v", reasons)
				}
			} else {
				// AND partial, total_count and items are absent, with one Warn naming the reason
				requireAbsent(t, out, "partial", "total_count", "items")
				if len(reasons) != 1 || reasons[0] != row.reason {
					t.Errorf("Warn reasons = %v, want exactly [%s]", reasons, row.reason)
				}
			}
			// AND the fake AI provider was not called
			if n := env.providerCalls.Load(); n != 0 {
				t.Errorf("ProviderFor called %d times, want 0", n)
			}

			// The pure decoder agrees with the table.
			payload, reason := decodeFindingsBlock(row.body)
			if reason != row.reason {
				t.Errorf("decodeFindingsBlock reason = %q, want %q", reason, row.reason)
			}
			if row.status == "ok" && len(payload.Findings) != len(row.want) {
				t.Errorf("decodeFindingsBlock returned %d findings, want %d", len(payload.Findings), len(row.want))
			}
		})
	}
}

// TestListFindings_TrustsOnlyBotAuthors covers REQ-05 / S-14. The fake returns
// notes in exactly the order given below, without paging, so the largest-ID
// rule is told apart from "first" and "last" in the list.
func TestListFindings_TrustsOnlyBotAuthors(t *testing.T) {
	forged3 := []lane.MergedFinding{mergedFinding("f1", "high", "x.go", 1), mergedFinding("f2", "high", "x.go", 2), mergedFinding("f3", "high", "x.go", 3)}
	edited := botNote(1, 7, []lane.MergedFinding{mergedFinding("real", "high", "a.go", 1)})
	edited.UpdatedAt = "2026-01-02T00:00:00Z" // edited after posting: still trusted by author ID
	plain := botNote(2, 8, threeFindings())   // bot author, valid block, but no marker on line 1
	plain.Body = strings.TrimPrefix(plain.Body, reviewer.ReviewNoteMarker+"\n")
	forged := botNote(3, 9, forged3) // marker and block, author not a bot
	// Listed by descending ID: the trusted note is last in the list, the
	// untrusted ones with larger IDs come first.
	spec := []gitlab.Note{forged, plain, edited}

	t.Run("bot IDs 7 and 8: only the author-7 review note counts", func(t *testing.T) {
		env := newFindingsEnv(t, Config{BotUserIDs: []int{7, 8}}, spec)
		out := okOutput(t, env.callMR(t, nil))
		if out["status"] != "ok" || out["total_count"] != float64(1) || out["note_id"] != float64(1) {
			t.Errorf("got status=%v total_count=%v note_id=%v, want ok/1/1", out["status"], out["total_count"], out["note_id"])
		}
	})

	t.Run("no bot IDs configured: no note is trusted and the token user is never asked", func(t *testing.T) {
		// New refuses this configuration, so the server is built by hand.
		gl := &testfake.FakeGitLabClient{DefaultListNotesResponse: testfake.ListNotesResponse{Notes: spec}}
		gl.SetCurrentUser(gitlab.Author{ID: 9}, nil)
		deps := newTestDeps()
		deps.MCP = Config{}
		deps.GitLabFor = func(config.Config, *logger.Logger) interfaces.IGitLabClient { return gl }
		s := &Server{deps: deps}

		notes, failed := s.trustedReviewNotes(context.Background(), "1", "2")

		if failed != nil {
			t.Fatalf("trustedReviewNotes failed: %+v", failed)
		}
		if len(notes) != 0 {
			t.Errorf("trusted notes = %d, want 0 (the author-9 note must not count)", len(notes))
		}
		if n := gl.CurrentUserCallCount(); n != 0 {
			t.Errorf("CurrentUser calls = %d, want 0", n)
		}
	})

	t.Run("largest note ID wins among trusted notes, wherever it sits in the list", func(t *testing.T) {
		// IDs 4 (author 7), 6 (author 8), 5 (author 7) are trusted; 9 is forged.
		// In the list the largest trusted ID (6) is neither first nor last.
		notes := []gitlab.Note{
			botNote(9, 9, forged3),
			botNote(4, 7, []lane.MergedFinding{mergedFinding("one", "low", "a.go", 1)}),
			botNote(6, 8, []lane.MergedFinding{mergedFinding("one", "low", "a.go", 1), mergedFinding("two", "low", "a.go", 2)}),
			botNote(5, 7, threeFindings()),
		}
		env := newFindingsEnv(t, Config{BotUserIDs: []int{7, 8}}, notes)
		out := okOutput(t, env.callMR(t, nil))
		if out["status"] != "ok" || out["note_id"] != float64(6) || out["total_count"] != float64(2) {
			t.Errorf("got status=%v note_id=%v total_count=%v, want ok/6/2", out["status"], out["note_id"], out["total_count"])
		}
	})

	t.Run("a marker followed by CRLF still counts as the first line", func(t *testing.T) {
		n := botNote(2, 7, threeFindings())
		n.Body = strings.ReplaceAll(n.Body, "\n", "\r\n")
		env := newFindingsEnv(t, Config{BotUserIDs: []int{7}}, []gitlab.Note{n})
		out := okOutput(t, env.callMR(t, nil))
		if out["status"] != "ok" || out["note_id"] != float64(2) {
			t.Errorf("got status=%v note_id=%v, want ok/2", out["status"], out["note_id"])
		}
	})

	t.Run("a marker on the second line does not count", func(t *testing.T) {
		n := botNote(2, 7, threeFindings())
		n.Body = "intro line\n" + n.Body
		env := newFindingsEnv(t, Config{BotUserIDs: []int{7}}, []gitlab.Note{n})
		out := okOutput(t, env.callMR(t, nil))
		if out["status"] != "no_review_note" {
			t.Errorf("status = %v, want no_review_note", out["status"])
		}
	})

	t.Run("no trusted note: no_review_note without note_id, partial, total_count or items", func(t *testing.T) {
		env := newFindingsEnv(t, Config{BotUserIDs: []int{5}}, spec)
		out := okOutput(t, env.callMR(t, nil))
		if out["source"] != "note" || out["status"] != "no_review_note" {
			t.Errorf("got source=%v status=%v, want note/no_review_note", out["source"], out["status"])
		}
		requireAbsent(t, out, "note_id", "partial", "total_count", "items")
	})
}

// TestListFindings_SourceAndFilters covers REQ-05 / S-15.
func TestListFindings_SourceAndFilters(t *testing.T) {
	cfg := Config{AllowedProjects: []string{"100"}, BotUserIDs: []int{findingsBotID}}
	notes := []gitlab.Note{botNote(21, findingsBotID, threeFindings())}

	seedMemory := func(env *findingsEnv) string {
		return env.srv.store.Put(storedReview{
			ProjectID: findingsProjectID, MRIID: findingsMRIID, Mode: "single",
			Findings: availableResult(threeFindings()),
		})
	}

	t.Run("review_id source: filters over memory, no GitLab call", func(t *testing.T) {
		env := newFindingsEnv(t, cfg, notes)
		id := seedMemory(env)
		cases := []struct {
			name  string
			extra map[string]any
			want  int
		}{
			{"severity=high", map[string]any{"severity": "high"}, 2},
			{"file=a.go", map[string]any{"file": "a.go"}, 2},
			{"severity=high and file=a.go", map[string]any{"severity": "high", "file": "a.go"}, 1},
			{"no filter", nil, 3},
			{"severity=medium matches none", map[string]any{"severity": "medium"}, 0},
			{"file must match exactly", map[string]any{"file": "a"}, 0},
		}
		for _, c := range cases {
			args := map[string]any{"review_id": id}
			for k, v := range c.extra {
				args[k] = v
			}
			out := okOutput(t, env.call(t, args))
			if out["source"] != "memory" || out["status"] != "ok" {
				t.Errorf("%s: source=%v status=%v, want memory/ok", c.name, out["source"], out["status"])
			}
			if out["total_count"] != float64(3) {
				t.Errorf("%s: total_count = %v, want 3", c.name, out["total_count"])
			}
			requireItemCount(t, out, c.want)
			requireAbsent(t, out, "note_id")
		}
		if env.gl.ListNotesCallCount() != 0 || env.gitLabFactory.Load() != 0 {
			t.Errorf("GitLab was used for a review_id source: ListNotes=%d factory=%d", env.gl.ListNotesCallCount(), env.gitLabFactory.Load())
		}
	})

	t.Run("review_id source: unknown id is review_not_found", func(t *testing.T) {
		env := newFindingsEnv(t, cfg, notes)
		res := env.call(t, map[string]any{"review_id": strings.Repeat("0", 32)})
		if !res.IsError || !strings.HasPrefix(resultText(res), "review_not_found:") {
			t.Errorf("result = %q (error=%v), want review_not_found", resultText(res), res.IsError)
		}
	})

	t.Run("note source: severity and file filters, total_count stays unfiltered", func(t *testing.T) {
		env := newFindingsEnv(t, cfg, notes)
		all := threeFindings()
		cases := []struct {
			name  string
			extra map[string]any
			want  []lane.MergedFinding
		}{
			{"severity=high", map[string]any{"severity": "high"}, []lane.MergedFinding{all[0], all[2]}},
			{"file=a.go", map[string]any{"file": "a.go"}, []lane.MergedFinding{all[0], all[1]}},
			{"severity=high and file=a.go", map[string]any{"severity": "high", "file": "a.go"}, []lane.MergedFinding{all[0]}},
			{"severity=medium matches none", map[string]any{"severity": "medium"}, nil},
		}
		for _, c := range cases {
			out := okOutput(t, env.callMR(t, c.extra))
			if out["source"] != "note" || out["status"] != "ok" || out["note_id"] != float64(21) {
				t.Errorf("%s: source=%v status=%v note_id=%v, want note/ok/21", c.name, out["source"], out["status"], out["note_id"])
				continue
			}
			if out["total_count"] != float64(3) {
				t.Errorf("%s: total_count = %v, want 3", c.name, out["total_count"])
			}
			requireItems(t, out, wantItems(t, c.want))
		}
	})

	t.Run("invalid arguments are invalid_argument, before the allowlist and any lookup", func(t *testing.T) {
		env := newFindingsEnv(t, cfg, notes)
		id := seedMemory(env)
		cases := []struct {
			name string
			args map[string]any
		}{
			{"severity=bogus", map[string]any{"review_id": id, "severity": "bogus"}},
			{"severity=bogus on the MR source", map[string]any{"project_id": "100", "mr_iid": 5, "severity": "bogus"}},
			{"review_id and project_id=200 with mr_iid", map[string]any{"review_id": id, "project_id": "200", "mr_iid": 5}},
			{"no source at all", map[string]any{}},
			{"project_id only", map[string]any{"project_id": "100"}},
			{"mr_iid only", map[string]any{"mr_iid": 5}},
			{"project_id not digits", map[string]any{"project_id": "12a", "mr_iid": 5}},
			{"project_id empty with mr_iid", map[string]any{"project_id": "", "mr_iid": 5}},
			{"mr_iid zero", map[string]any{"project_id": "100", "mr_iid": 0}},
			{"mr_iid negative", map[string]any{"project_id": "100", "mr_iid": -3}},
		}
		for _, c := range cases {
			res := env.call(t, c.args)
			if !res.IsError || !strings.HasPrefix(resultText(res), "invalid_argument:") {
				t.Errorf("%s: result = %q (error=%v), want invalid_argument", c.name, resultText(res), res.IsError)
			}
		}
		if env.gl.ListNotesCallCount() != 0 || env.gitLabFactory.Load() != 0 {
			t.Errorf("GitLab was used for invalid arguments: ListNotes=%d factory=%d", env.gl.ListNotesCallCount(), env.gitLabFactory.Load())
		}
	})

	t.Run("note listing failures map to codes and carry no upstream text", func(t *testing.T) {
		cases := []struct {
			name string
			err  error
			code string
		}{
			{"HTTP 404", fmt.Errorf("ListNotes: %w %s", gitlab.StatusError{Status: 404}, upstreamCanary), "not_found"},
			{"HTTP 401", fmt.Errorf("ListNotes: %w %s", gitlab.StatusError{Status: 401}, upstreamCanary), "forbidden"},
			{"HTTP 403", fmt.Errorf("ListNotes: %w %s", gitlab.StatusError{Status: 403}, upstreamCanary), "forbidden"},
			{"HTTP 500", fmt.Errorf("ListNotes: %w %s", gitlab.StatusError{Status: 500}, upstreamCanary), "gitlab_error"},
			{"request error", fmt.Errorf("ListNotes: %w", gitlab.RequestError{Err: errors.New("dial " + upstreamCanary)}), "gitlab_error"},
			{"notes too large", fmt.Errorf("ListNotes: %w %s", gitlab.ErrNotesTooLarge, upstreamCanary), "gitlab_error"},
		}
		for _, c := range cases {
			env := newFindingsEnv(t, cfg, notes)
			env.gl.SetListNotesBoundedError(c.err)
			res := env.callMR(t, nil)
			text := resultText(res)
			if !res.IsError || !strings.HasPrefix(text, c.code+":") {
				t.Errorf("%s: result = %q (error=%v), want %s", c.name, text, res.IsError, c.code)
			}
			if strings.Contains(text, upstreamCanary) {
				t.Errorf("%s: message leaks upstream text: %q", c.name, text)
			}
		}
	})
}

// TestNoteReads_PassTheNoteByteLimit checks that list_findings and
// review_history hand Deps.NoteByteLimit to the bounded note read, and the
// 64 MiB production value when it is zero (REQ-05).
func TestNoteReads_PassTheNoteByteLimit(t *testing.T) {
	notes := []gitlab.Note{botNote(21, findingsBotID, threeFindings())}
	cases := []struct {
		name  string
		limit int64
		want  int64
	}{
		{"configured limit", 12345, 12345},
		{"zero means 64 MiB", 0, 64 << 20},
	}
	for _, c := range cases {
		for _, tool := range []string{"list_findings", "review_history"} {
			t.Run(c.name+"/"+tool, func(t *testing.T) {
				env := newFindingsEnv(t, Config{BotUserIDs: []int{findingsBotID}}, notes)
				env.srv.deps.NoteByteLimit = c.limit
				args := map[string]any{"project_id": findingsProjectID, "mr_iid": findingsMRIID}
				ctx, cancel := context.WithTimeout(context.Background(), serverWait)
				defer cancel()
				res, err := env.cs.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
				if err != nil || res.IsError {
					t.Fatalf("%s: err=%v result=%q", tool, err, resultText(res))
				}
				if got := env.gl.ListNotesBoundedLastLimit(); got != c.want {
					t.Errorf("ListNotesBounded limit = %d, want %d", got, c.want)
				}
			})
		}
	}
}

// TestListFindings_NoteSourceStripsControlCharacters checks that control
// characters in a note's findings are removed from the output, \n and \t
// included (only review_text keeps them).
func TestListFindings_NoteSourceStripsControlCharacters(t *testing.T) {
	f := mergedFinding("a\x1b[31mred\x00title", "high", "a.go", 3)
	f.Rationale = "line1\nline2\tcol\r\x1b[0m end\x00"
	env := newFindingsEnv(t, Config{BotUserIDs: []int{findingsBotID}}, []gitlab.Note{botNote(21, findingsBotID, []lane.MergedFinding{f})})

	out := okOutput(t, env.callMR(t, nil))

	items, _ := out["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("items = %v, want 1 item", out["items"])
	}
	item, _ := items[0].(map[string]any)
	if got, want := item["title"], "a[31mredtitle"; got != want {
		t.Errorf("title = %q, want %q", got, want)
	}
	if got, want := item["rationale"], "line1line2col[0m end"; got != want {
		t.Errorf("rationale = %q, want %q", got, want)
	}
}
