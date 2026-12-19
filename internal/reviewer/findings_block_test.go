package reviewer

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"regexp"
	"sort"
	"strings"
	"testing"

	"mrinspect/internal/gitlab"
)

const (
	findingsBlockPrefix = "<!-- mrinspect:findings"
	// Byte limits from REQ-05.
	findingsBlockMaxLine = 262144
)

var findingsBlockLineRe = regexp.MustCompile(`^<!-- mrinspect:findings v=1 [A-Za-z0-9+/=]+ -->$`)

// blockSanitizer escapes angle brackets like the real SanitizeInput, so a block
// that wrongly went through the sanitizer would stop matching the block regex.
type blockSanitizer struct{ configurableValidator }

func (blockSanitizer) SanitizeInput(input string) string {
	return strings.NewReplacer("<", "&lt;", ">", "&gt;").Replace(input)
}

// blockFindingView is the decoded shape of one finding inside a findings block.
type blockFindingView struct {
	Title      string   `json:"title"`
	Severity   string   `json:"severity"`
	Rationale  string   `json:"rationale"`
	File       string   `json:"file"`
	Line       *int     `json:"line"`
	EndLine    *int     `json:"endLine"`
	Category   string   `json:"category"`
	Suggestion string   `json:"suggestion"`
	ReportedBy []string `json:"reportedBy"`
}

// blockAllowedKeys is the REQ-05 allowlist of finding keys.
var blockAllowedKeys = map[string]bool{
	"title": true, "severity": true, "rationale": true, "file": true, "line": true,
	"endLine": true, "category": true, "suggestion": true, "reportedBy": true,
}

// postedBlock is a decoded findings block.
type postedBlock struct {
	partial  bool
	raw      []json.RawMessage
	views    []blockFindingView
	keys     []map[string]json.RawMessage
	payload  []byte
	lineText string
}

// splitBlockLine splits body into everything before the final newline and the
// last line.
func splitBlockLine(body string) (head, last string) {
	i := strings.LastIndex(body, "\n")
	if i < 0 {
		return "", body
	}
	return body[:i], body[i+1:]
}

// blockLineCount counts lines that start a findings block.
func blockLineCount(body string) int {
	n := 0
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, findingsBlockPrefix) {
			n++
		}
	}
	return n
}

// anyBlockLine reports whether any line of body matches the block regex.
func anyBlockLine(body string) bool {
	for _, line := range strings.Split(body, "\n") {
		if findingsBlockLineRe.MatchString(line) {
			return true
		}
	}
	return false
}

// decodeBlock checks the last line of body against the REQ-05 regex and
// decodes it. Failures are fatal: every later assertion depends on a block.
func decodeBlock(t *testing.T, body string) postedBlock {
	t.Helper()
	_, last := splitBlockLine(body)
	if !findingsBlockLineRe.MatchString(last) {
		t.Fatalf("last line does not match the findings block regex: %q", truncateForLog(last))
	}
	encoded := strings.TrimSuffix(strings.TrimPrefix(last, "<!-- mrinspect:findings v=1 "), " -->")
	payload, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatalf("block payload is not standard base64 with padding: %v", err)
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, payload); err != nil || compact.String() != string(payload) {
		t.Errorf("block JSON is not compact: %q", truncateForLog(string(payload)))
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(payload, &top); err != nil {
		t.Fatalf("decode block JSON: %v", err)
	}
	topKeys := make([]string, 0, len(top))
	for k := range top {
		topKeys = append(topKeys, k)
	}
	sort.Strings(topKeys)
	if strings.Join(topKeys, ",") != "findings,partial" {
		t.Errorf("block top-level keys = %v, want [findings partial]", topKeys)
	}
	block := postedBlock{payload: payload, lineText: last}
	if err := json.Unmarshal(top["partial"], &block.partial); err != nil {
		t.Errorf("decode partial: %v", err)
	}
	findingsRaw := bytes.TrimSpace(top["findings"])
	if !bytes.HasPrefix(findingsRaw, []byte("[")) {
		t.Fatalf("findings is not a JSON array: %q", truncateForLog(string(findingsRaw)))
	}
	if err := json.Unmarshal(findingsRaw, &block.raw); err != nil {
		t.Fatalf("decode findings array: %v", err)
	}
	for i, raw := range block.raw {
		var keys map[string]json.RawMessage
		if err := json.Unmarshal(raw, &keys); err != nil {
			t.Fatalf("decode finding %d keys: %v", i, err)
		}
		var view blockFindingView
		if err := json.Unmarshal(raw, &view); err != nil {
			t.Fatalf("decode finding %d: %v", i, err)
		}
		block.keys = append(block.keys, keys)
		block.views = append(block.views, view)
	}
	return block
}

func truncateForLog(s string) string {
	if len(s) > 200 {
		return s[:200] + "..."
	}
	return s
}

// assertFindingKeys fails when a finding carries a key outside the allowlist,
// lacks a required key, or carries a key from the denylist.
func assertFindingKeys(t *testing.T, i int, keys map[string]json.RawMessage) {
	t.Helper()
	for k := range keys {
		if !blockAllowedKeys[k] {
			t.Errorf("finding %d has key %q outside the REQ-05 allowlist", i, k)
		}
	}
	for _, k := range []string{"title", "severity", "rationale", "reportedBy"} {
		if _, ok := keys[k]; !ok {
			t.Errorf("finding %d lacks required key %q", i, k)
		}
	}
	for _, k := range []string{"summary", "positives", "notes", "citations"} {
		if _, ok := keys[k]; ok {
			t.Errorf("finding %d carries excluded key %q", i, k)
		}
	}
}

// warnsByMessage decodes the WARN records whose line contains msg.
func warnsByMessage(t *testing.T, logs, msg string) []map[string]any {
	t.Helper()
	var warns []map[string]any
	for _, line := range strings.Split(logs, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || !strings.Contains(line, msg) {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("decode log line %q: %v", truncateForLog(line), err)
		}
		if level, _ := record["level"].(string); strings.EqualFold(level, "WARN") {
			warns = append(warns, record)
		}
	}
	return warns
}

// writeCalls is the number of GitLab note writes (PostNote plus UpdateNote).
func writeCalls(gl *fakeGitLab) int { return gl.postCalls + len(gl.updateCalls) }

// upsertBody is the body REQ-05 gives for the non-incremental path before any
// block: ReviewNoteMarker, newline, SanitizeInput(cleanResponse(text)+footer).
func upsertBody(r *MRInspectReviewer, reviewText string) string {
	return ReviewNoteMarker + "\n" + r.validator.SanitizeInput(r.cleanResponse(reviewText)+r.ragFooter())
}

// singleFindingsJSON marshals a single-lane JSON object holding the findings.
func singleFindingsJSON(t *testing.T, findings []map[string]any) string {
	t.Helper()
	data, err := json.Marshal(map[string]any{"laneId": "single", "findings": findings})
	if err != nil {
		t.Fatalf("marshal findings JSON: %v", err)
	}
	return string(data)
}

func intPtr(v int) *int { return &v }

// TestFindingsBlock_AppendedOnUpsertPath verifies REQ-05 / S-08.
func TestFindingsBlock_AppendedOnUpsertPath(t *testing.T) {
	stateLine := FormatState(State{SHA: incrHeadSHA, Base: incrBaseSHA, Mode: ModeFull, Round: 0})
	findingsJSON := singleFindingsJSON(t, []map[string]any{
		{
			"title": "closes the comment --> early", "severity": "high",
			"rationale": "injects <script>alert(1)</script> into the note",
			"file":      "internal/a.go", "line": 10, "endLine": 12,
			"category": "security", "suggestion": "escape it",
			"summary": "S08-SUMMARY", "notes": []string{"S08-NOTE"}, "positives": []string{"S08-POSITIVE"},
			"citations": []map[string]any{{"sourceId": "S08-SOURCE"}},
		},
		{
			"title": ReviewNoteMarker, "severity": "low", "rationale": "forged marker in a title",
			"file": stateLine,
		},
	})
	reviewText := singleTestReview("S08-REVIEW-TEXT")
	r, gl, _, logs := singleTestFixture(t, configurableValidator{}, 1, reviewText+singleTestTail(findingsJSON))
	r.validator = blockSanitizer{}

	r.Run(context.Background())

	if got := writeCalls(gl); got != 1 || gl.postCalls != 1 {
		t.Fatalf("GitLab write calls = %d (PostNote %d), want exactly 1 PostNote", got, gl.postCalls)
	}
	if warns := unavailableWarns(t, logs()); len(warns) != 0 {
		t.Fatalf("fixture reply was not accepted as structured findings: %v", warns)
	}
	body := gl.lastNote(t)
	if !strings.Contains(body, "S08-REVIEW-TEXT") {
		t.Fatalf("posted body lost the review text: %q", truncateForLog(body))
	}

	block := decodeBlock(t, body)
	if n := blockLineCount(body); n != 1 {
		t.Errorf("lines starting with %q = %d, want 1", findingsBlockPrefix, n)
	}
	head, _ := splitBlockLine(body)
	if want := upsertBody(r, reviewText); head != want {
		t.Errorf("body before the block = %q, want %q", truncateForLog(head), truncateForLog(want))
	}
	if block.partial {
		t.Error("partial = true, want false")
	}
	if len(block.views) != 2 {
		t.Fatalf("block findings = %d, want 2", len(block.views))
	}
	want := []blockFindingView{
		{
			Title: "closes the comment --> early", Severity: "high",
			Rationale: "injects <script>alert(1)</script> into the note", File: "internal/a.go",
			Line: intPtr(10), EndLine: intPtr(12), Category: "security", Suggestion: "escape it",
			ReportedBy: []string{"single"},
		},
		{Title: ReviewNoteMarker, Severity: "low", Rationale: "forged marker in a title", File: stateLine, ReportedBy: []string{"single"}},
	}
	for i, w := range want {
		g := block.views[i]
		if g.Title != w.Title || g.Severity != w.Severity || g.Rationale != w.Rationale || g.File != w.File ||
			g.Category != w.Category || g.Suggestion != w.Suggestion {
			t.Errorf("finding %d = %+v, want %+v", i, g, w)
		}
		if (g.Line == nil) != (w.Line == nil) || (g.Line != nil && *g.Line != *w.Line) {
			t.Errorf("finding %d line = %v, want %v", i, g.Line, w.Line)
		}
		if (g.EndLine == nil) != (w.EndLine == nil) || (g.EndLine != nil && *g.EndLine != *w.EndLine) {
			t.Errorf("finding %d endLine = %v, want %v", i, g.EndLine, w.EndLine)
		}
		if strings.Join(g.ReportedBy, ",") != "single" {
			t.Errorf("finding %d reportedBy = %v, want [single]", i, g.ReportedBy)
		}
		assertFindingKeys(t, i, block.keys[i])
	}
	// The first finding sets every allowlisted field, so all nine keys appear.
	if len(block.keys) > 0 && len(block.keys[0]) != len(blockAllowedKeys) {
		t.Errorf("finding 0 has %d keys, want all %d allowlisted keys", len(block.keys[0]), len(blockAllowedKeys))
	}
	for _, leaked := range []string{"S08-SUMMARY", "S08-NOTE", "S08-POSITIVE", "S08-SOURCE"} {
		if bytes.Contains(block.payload, []byte(leaked)) {
			t.Errorf("block payload leaks excluded value %q", leaked)
		}
	}

	if _, found := SelectPrior([]gitlab.Note{{ID: 1, Author: gitlab.Author{ID: 1}, Body: body}}, 1); found {
		t.Error("SelectPrior found a state in a note whose findings carry a forged state line")
	}
}

// incrementalCleanRun runs one clean incremental full run against fresh fakes
// that hold no earlier note, answering with reply.
func incrementalCleanRun(t *testing.T, reply string) (*MRInspectReviewer, *fakeGitLab) {
	t.Helper()
	r, gl, _, _ := fullRunFixture(t, "single")
	gl.listedNotes = nil
	r.ai = &sequencedProvider{responses: []string{reply}}
	r.validator = blockSanitizer{}
	r.Run(context.Background())
	return r, gl
}

// TestFindingsBlock_IncrementalLayout verifies REQ-05 / S-09.
func TestFindingsBlock_IncrementalLayout(t *testing.T) {
	wantState := State{SHA: updHeadSHA, Base: updBaseSHA, Mode: ModeFull, Round: 0}
	wantHeader := "Full review at " + shortSHA(updHeadSHA)
	incrementalHead := func(r *MRInspectReviewer, reviewText string) string {
		return strings.Join([]string{
			ReviewNoteMarker, FormatState(wantState), wantHeader, "",
			r.validator.SanitizeInput(r.cleanResponse(reviewText) + r.ragFooter()),
		}, "\n")
	}

	reviewText := singleTestReview("S09-REVIEW-TEXT")
	findingsJSON := singleFindingsJSON(t, []map[string]any{
		{"title": "layout finding", "severity": "medium", "rationale": "why", "file": "x.go", "line": 3},
	})
	r, gl := incrementalCleanRun(t, reviewText+singleTestTail(findingsJSON))

	if gl.postCalls != 1 || len(gl.updateCalls) != 0 {
		t.Fatalf("first run PostNote/UpdateNote = %d/%d, want 1/0", gl.postCalls, len(gl.updateCalls))
	}
	body := gl.lastNote(t)
	lines := strings.Split(body, "\n")
	if lines[0] != ReviewNoteMarker {
		t.Errorf("line 1 = %q, want the review marker", lines[0])
	}
	if len(lines) < 2 {
		t.Fatalf("body has %d lines: %q", len(lines), body)
	}
	if st, ok := ParseState(lines[1]); !ok || st != wantState {
		t.Errorf("line 2 = %q, want the valid state line %+v", lines[1], wantState)
	}
	block := decodeBlock(t, body)
	if len(block.views) != 1 || block.views[0].Title != "layout finding" || block.partial {
		t.Errorf("block = partial %v findings %+v, want one finding \"layout finding\", partial=false", block.partial, block.views)
	}
	if n := blockLineCount(body); n != 1 {
		t.Errorf("lines starting with %q = %d, want 1", findingsBlockPrefix, n)
	}
	head, _ := splitBlockLine(body)
	if want := incrementalHead(r, reviewText); head != want {
		t.Errorf("body before the block = %q, want %q", truncateForLog(head), truncateForLog(want))
	}
	posted := []gitlab.Note{{ID: 1, Author: gitlab.Author{ID: 101}, Body: body}}
	if st, found := SelectPrior(posted, 101); !found || st != wantState {
		t.Errorf("SelectPrior = %+v found=%v, want %+v", st, found, wantState)
	}

	// Second run: fresh fakes, a reply without a separator line.
	plain := singleTestReview("S09-PLAIN-REVIEW")
	r2, gl2 := incrementalCleanRun(t, plain)
	if gl2.postCalls != 1 || len(gl2.updateCalls) != 0 {
		t.Fatalf("second run PostNote/UpdateNote = %d/%d, want 1/0", gl2.postCalls, len(gl2.updateCalls))
	}
	body2 := gl2.lastNote(t)
	lines2 := strings.Split(body2, "\n")
	if len(lines2) < 2 {
		t.Fatalf("second body has %d lines: %q", len(lines2), body2)
	}
	if st, ok := ParseState(lines2[1]); !ok || st != wantState {
		t.Errorf("second body line 2 = %q, want the valid state line", lines2[1])
	}
	if anyBlockLine(body2) || blockLineCount(body2) != 0 {
		t.Errorf("second body carries a findings block: %q", truncateForLog(body2))
	}
	if want := incrementalHead(r2, plain); body2 != want {
		t.Errorf("second body = %q, want %q", truncateForLog(body2), truncateForLog(want))
	}
}

// omittedRow is one row of the S-10 table: a fresh reviewer plus what it must post.
type omittedRow struct {
	id         string
	build      func(t *testing.T) (r *MRInspectReviewer, gl *fakeGitLab, logs func() string, reviewText string)
	wantReason string // reason of the findings block omitted Warn; "" means no such Warn
	wantBlock  string // "line" or "body" bytes check on the Warn
	errorNote  string // non-empty: the row posts an error note containing this text
}

// bigFindingsReply builds a single reply with count findings so large that the
// encoded block line exceeds the 262144-byte limit while the model JSON still
// fits lane.Parse's response limit.
func bigFindingsReply(t *testing.T, count int) string {
	t.Helper()
	findings := make([]map[string]any, 0, count)
	for i := 0; i < count; i++ {
		findings = append(findings, map[string]any{
			"title": "ROW-B-TITLE", "severity": "low",
			"rationale":  strings.Repeat("r", 3900),
			"suggestion": strings.Repeat("s", 1000),
		})
	}
	payload := singleFindingsJSON(t, findings)
	if len(payload) > 256*1024 {
		t.Fatalf("row (b) fixture JSON is %d bytes, over the parse limit", len(payload))
	}
	if len(payload)*4/3 <= findingsBlockMaxLine {
		t.Fatalf("row (b) fixture JSON is %d bytes, too small to exceed the block line limit", len(payload))
	}
	return singleTestReview("ROW-B-REVIEW") + singleTestTail(payload)
}

// TestFindingsBlock_Omitted verifies REQ-05 / S-10, rows (a) to (e) in spec order.
func TestFindingsBlock_Omitted(t *testing.T) {
	oneFinding := func(t *testing.T) string {
		return singleFindingsJSON(t, []map[string]any{{"title": "ROW-FINDING", "severity": "low", "rationale": "why"}})
	}
	rows := []omittedRow{
		{
			id: "a no separator line",
			build: func(t *testing.T) (*MRInspectReviewer, *fakeGitLab, func() string, string) {
				text := singleTestReview("ROW-A-REVIEW")
				r, gl, _, logs := singleTestFixture(t, configurableValidator{}, 1, text)
				return r, gl, logs, text
			},
		},
		{
			id: "b block line over the limit",
			build: func(t *testing.T) (*MRInspectReviewer, *fakeGitLab, func() string, string) {
				r, gl, _, logs := singleTestFixture(t, configurableValidator{}, 1, bigFindingsReply(t, 48))
				return r, gl, logs, singleTestReview("ROW-B-REVIEW")
			},
			wantReason: "line_too_long", wantBlock: "line",
		},
		{
			id: "c body over the limit once the block is added",
			build: func(t *testing.T) (*MRInspectReviewer, *fakeGitLab, func() string, string) {
				// Pad the review so the body alone is 899900 bytes: under the limit by
				// itself, over it once any real block line is appended.
				r, gl, _, logs := singleTestFixture(t, configurableValidator{}, 1, "")
				base := len(upsertBody(r, singleTestReview("")))
				text := singleTestReview(strings.Repeat("c", 899900-base))
				if got := len(upsertBody(r, text)); got != 899900 {
					t.Fatalf("row (c) body = %d bytes, want 899900", got)
				}
				r.ai = &sequencedProvider{responses: []string{text + singleTestTail(oneFinding(t))}}
				return r, gl, logs, text
			},
			wantReason: "body_too_long", wantBlock: "body",
		},
		{
			id: "d error note",
			build: func(t *testing.T) (*MRInspectReviewer, *fakeGitLab, func() string, string) {
				// A reply with a valid findings tail whose review text always fails
				// validation, so generation errors out and postErrorComment runs.
				v := configurableValidator{validateReviewContent: func(string) error { return errors.New("ROW-D-FORCED-FAILURE") }}
				r, gl, _, logs := singleTestFixture(t, v, 1, singleTestReview("ROW-D-REVIEW")+singleTestTail(oneFinding(t)))
				return r, gl, logs, ""
			},
			errorNote: "ROW-D-FORCED-FAILURE",
		},
		{
			id: "e open fence",
			build: func(t *testing.T) (*MRInspectReviewer, *fakeGitLab, func() string, string) {
				text := "## Code Review\n## Findings\n" + singleTestFence + "go\nROW-E-UNCLOSED\n## Verdict\nApproved"
				r, gl, _, logs := singleTestFixture(t, configurableValidator{}, 1, text+singleTestTail(oneFinding(t)))
				return r, gl, logs, text
			},
			wantReason: "open_fence",
		},
	}

	for _, row := range rows {
		t.Run(row.id, func(t *testing.T) {
			r, gl, logs, reviewText := row.build(t)

			r.Run(context.Background())

			if got := writeCalls(gl); got != 1 || gl.postCalls != 1 {
				t.Fatalf("GitLab write calls = %d (PostNote %d), want exactly 1 PostNote", got, gl.postCalls)
			}
			body := gl.lastNote(t)
			if strings.Contains(body, "mrinspect:findings") || anyBlockLine(body) {
				t.Errorf("body carries a findings block: %q", truncateForLog(body))
			}
			if row.errorNote != "" {
				if !strings.Contains(body, row.errorNote) {
					t.Errorf("posted note is not the error note (lacks %q): %q", row.errorNote, truncateForLog(body))
				}
				if strings.Contains(body, ReviewNoteMarker) {
					t.Errorf("error note carries the review marker: %q", truncateForLog(body))
				}
			} else if want := upsertBody(r, reviewText); body != want {
				t.Errorf("body = %q, want %q", truncateForLog(body), truncateForLog(want))
			}

			omitted := warnsByMessage(t, logs(), "findings block omitted")
			if row.wantReason == "" {
				if len(omitted) != 0 {
					t.Errorf("unexpected findings block omitted warns: %v", omitted)
				}
				return
			}
			if len(omitted) != 1 {
				t.Fatalf("findings block omitted warns = %d, want 1", len(omitted))
			}
			w := omitted[0]
			if got := w["reason"]; got != row.wantReason {
				t.Errorf("warn reason = %v, want %q", got, row.wantReason)
			}
			blockBytes, haveBlock := w["block_bytes"].(float64)
			bodyBytes, haveBody := w["body_bytes"].(float64)
			if !haveBlock || !haveBody || blockBytes <= 0 || bodyBytes <= 0 {
				t.Errorf("warn byte counts block_bytes=%v body_bytes=%v, want positive numbers", w["block_bytes"], w["body_bytes"])
			}
			switch row.wantBlock {
			case "line":
				if blockBytes <= findingsBlockMaxLine {
					t.Errorf("block_bytes = %v, want over %d", blockBytes, findingsBlockMaxLine)
				}
			case "body":
				if blockBytes > findingsBlockMaxLine {
					t.Errorf("block_bytes = %v, want at most %d", blockBytes, findingsBlockMaxLine)
				}
			}
			if line, _ := json.Marshal(w); strings.Contains(string(line), "ROW-B-TITLE") || strings.Contains(string(line), "ROW-FINDING") {
				t.Errorf("warn record carries findings content: %s", truncateForLog(string(line)))
			}
			if row.wantReason == "open_fence" {
				if strings.Contains(body, findingsSeparator) {
					t.Errorf("body still contains %q", findingsSeparator)
				}
				if !strings.Contains(body, "ROW-E-UNCLOSED") {
					t.Errorf("body lost the review text: %q", truncateForLog(body))
				}
				if warns := unavailableWarns(t, logs()); len(warns) != 0 {
					t.Errorf("row (e) findings were reported unavailable: %v", warns)
				}
			}
		})
	}
}

// TestFindingsBlock_MultiPartialOnUpdatePath verifies REQ-05: a multi run with
// one failed lane updates the existing bot note and its block carries
// partial=true with a non-empty reportedBy on every finding.
func TestFindingsBlock_MultiPartialOnUpdatePath(t *testing.T) {
	r, gl, provider, _ := incrFixture(t, "multi", false, incrState())
	provider.laneErrors["code-diff"] = errors.New("code diff provider unavailable")

	r.Run(context.Background())

	if len(gl.updateCalls) != 1 || gl.postCalls != 0 {
		t.Fatalf("UpdateNote/PostNote calls = %d/%d, want 1/0", len(gl.updateCalls), gl.postCalls)
	}
	body := gl.updateCalls[0].body
	block := decodeBlock(t, body)
	if !block.partial {
		t.Error("partial = false, want true with one failed lane")
	}
	if len(block.views) != 1 {
		t.Fatalf("block findings = %d, want 1", len(block.views))
	}
	for i, raw := range block.raw {
		var reported struct {
			ReportedBy []string `json:"reportedBy"`
		}
		if err := json.Unmarshal(raw, &reported); err != nil {
			t.Fatalf("decode finding %d: %v", i, err)
		}
		if len(reported.ReportedBy) == 0 {
			t.Errorf("finding %d reportedBy is empty or null: %s", i, truncateForLog(string(raw)))
		}
		if !strings.Contains(string(block.keys[i]["reportedBy"]), "[\"") {
			t.Errorf("finding %d raw reportedBy = %s, want a non-empty array", i, block.keys[i]["reportedBy"])
		}
	}
}
