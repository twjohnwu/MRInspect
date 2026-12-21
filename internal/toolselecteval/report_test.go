package toolselecteval

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var reportTools = []string{"get_review", "list_findings", "review_mr"}

func testHeader() Header {
	// A non-UTC zone: the report must show the UTC time (2026-12-20 17:30).
	at := time.Date(2026, 12, 21, 1, 30, 0, 0, time.FixedZone("x", 8*3600))
	return Header{
		GeneratedAt:     at,
		Provider:        "fakeprov",
		Model:           "fake-model-1",
		RunsPerQuestion: 3,
		ToolsHash:       "hash0123abcd",
		ToolNames:       reportTools,
		Questions:       4,
	}
}

func rec(tool, args string) *Record {
	return &Record{Tool: tool, ArgsText: args, CallCount: 1}
}

func slots(variant string, q Question, recs ...*Record) []Slot {
	out := make([]Slot, len(recs))
	for i, r := range recs {
		out[i] = Slot{Variant: variant, Question: q, Run: i + 1, Record: r}
	}
	return out
}

// rowCells returns the trimmed cells of the first markdown table row whose
// first cell equals id.
func rowCells(t *testing.T, text, id string) []string {
	t.Helper()
	var found [][]string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "|") {
			continue
		}
		cells := strings.Split(strings.Trim(line, "|"), "|")
		for i := range cells {
			cells[i] = strings.TrimSpace(cells[i])
		}
		if cells[0] == id {
			found = append(found, cells)
		}
	}
	if len(found) != 1 {
		t.Fatalf("want exactly 1 table row for %q, got %d\n%s", id, len(found), text)
	}
	return found[0]
}

// perRunResults tokenizes the per-run result cells (everything between the
// labelled-tool cell and the last two cells).
func perRunResults(cells []string) []string {
	joined := strings.Join(cells[3:len(cells)-2], " ")
	return strings.FieldsFunc(joined, func(r rune) bool {
		return r == ',' || r == ' ' || r == '/' || r == '|'
	})
}

// TestReport_Numbers covers REQ-05 / S-10: rates, INCOMPLETE lines, the
// per-question table, the fixed result vocabulary and the header.
func TestReport_Numbers(t *testing.T) {
	q1 := Question{ID: "q-all-strict", Lang: "en", Tool: "review_mr"}
	q2 := Question{ID: "q-one-other", Lang: "zh", Tool: "review_mr"}
	q3 := Question{ID: "q-bad-args", Lang: "en", Tool: "get_review", Args: map[string]any{"mr_iid": float64(34)}}
	q4 := Question{ID: "q-no-tool", Lang: "zh", Tool: "none"}

	var all []Slot
	all = append(all, slots("normal", q1, rec("review_mr", ""), rec("review_mr", ""), rec("review_mr", ""))...)
	all = append(all, slots("normal", q2, rec("review_mr", ""), rec("review_mr", ""), rec("list_findings", ""))...)
	bad := `{"mr_iid":35}`
	all = append(all, slots("normal", q3, rec("get_review", bad), rec("get_review", bad), rec("get_review", bad))...)
	all = append(all, slots("normal", q4, rec("", ""), rec("x|y", "{}"), nil)...)

	text, complete := BuildReport(testHeader(), Result{Slots: all}, Options{})
	if complete {
		t.Errorf("complete = true, want false (one run is incomplete)")
	}
	lines := strings.Split(text, "\n")

	idx := -1
	for i, l := range lines {
		if strings.HasPrefix(l, "INCOMPLETE") {
			idx = i
			break
		}
	}
	if idx < 0 {
		t.Fatalf("no line starts with INCOMPLETE:\n%s", text)
	}
	for _, want := range []string{"12", "11", "1"} {
		if !strings.Contains(lines[idx], want) {
			t.Errorf("INCOMPLETE line %q lacks %q", lines[idx], want)
		}
	}
	if idx+1 >= len(lines) || !strings.Contains(lines[idx+1], "q-no-tool") {
		t.Errorf("line after INCOMPLETE must list q-no-tool, got %q", lines[min(idx+1, len(lines)-1)])
	} else {
		for _, other := range []string{"q-all-strict", "q-one-other", "q-bad-args"} {
			if strings.Contains(lines[idx+1], other) {
				t.Errorf("line after INCOMPLETE lists complete question %q", other)
			}
		}
	}

	for _, want := range []string{"6/11（55%）", "9/11（82%）"} {
		if !strings.Contains(text, want) {
			t.Errorf("report lacks %q", want)
		}
	}
	if strings.Contains(text, "x|y") {
		t.Errorf("report contains the model-supplied tool name x|y")
	}

	wantResults := map[string][]string{
		"q-all-strict": {"review_mr", "review_mr", "review_mr"},
		"q-one-other":  {"review_mr", "review_mr", "list_findings"},
		"q-bad-args":   {"get_review", "get_review", "get_review"},
		"q-no-tool":    {"none", "other", "-"},
	}
	wantInconsistent := map[string]string{
		"q-all-strict": "no", "q-one-other": "yes", "q-bad-args": "no", "q-no-tool": "yes",
	}
	for id, want := range wantResults {
		cells := rowCells(t, text, id)
		got := perRunResults(cells)
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("%s results = %v, want %v", id, got, want)
		}
		if last := cells[len(cells)-1]; last != wantInconsistent[id] {
			t.Errorf("%s inconsistent = %q, want %q", id, last, wantInconsistent[id])
		}
	}

	for _, want := range []string{"2026-12-20", "17:30", "fakeprov", "fake-model-1", "hash0123abcd", "3", "4"} {
		if !strings.Contains(text, want) {
			t.Errorf("header lacks %q", want)
		}
	}
}

// TestReport_IncompleteDoesNotOverwrite covers REQ-05 / S-11: an incomplete
// report never replaces a complete one; a complete one clears the sidecar.
func TestReport_IncompleteDoesNotOverwrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "TOOLS.md")
	sidecar := filepath.Join(dir, "TOOLS.incomplete.md")
	if err := os.WriteFile(path, []byte("OLD"), 0o644); err != nil {
		t.Fatal(err)
	}
	q := Question{ID: "q-one", Lang: "en", Tool: "review_mr"}

	incompleteText, complete := BuildReport(testHeader(), Result{Slots: slots("normal", q, nil, nil, nil)}, Options{ReportPath: path})
	if complete {
		t.Errorf("complete = true for an all-incomplete result")
	}
	if !strings.Contains(incompleteText, "n/a") {
		t.Errorf("incomplete report lacks n/a:\n%s", incompleteText)
	}
	hasIncomplete := false
	for _, l := range strings.Split(incompleteText, "\n") {
		if strings.HasPrefix(l, "INCOMPLETE") {
			hasIncomplete = true
		}
	}
	if !hasIncomplete {
		t.Errorf("no line starts with INCOMPLETE:\n%s", incompleteText)
	}
	if err := WriteReport(path, incompleteText, complete); err != nil {
		t.Fatalf("WriteReport (incomplete): %v", err)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "OLD" {
		t.Errorf("report path = %q, %v; want OLD untouched", b, err)
	}
	if b, err := os.ReadFile(sidecar); err != nil || string(b) != incompleteText || incompleteText == "" {
		t.Errorf("sidecar = %q, %v; want the incomplete text", b, err)
	}

	done := Result{Slots: slots("normal", q, rec("review_mr", ""), rec("review_mr", ""), rec("review_mr", ""))}
	completeText, complete := BuildReport(testHeader(), done, Options{ReportPath: path})
	if !complete {
		t.Errorf("complete = false for an all-complete result")
	}
	if err := WriteReport(path, completeText, complete); err != nil {
		t.Fatalf("WriteReport (complete): %v", err)
	}
	b, err := os.ReadFile(path)
	if err != nil || string(b) != completeText || completeText == "" {
		t.Errorf("report path = %q, %v; want the new complete text", b, err)
	}
	if strings.Contains(string(b), "INCOMPLETE") {
		t.Errorf("complete report contains INCOMPLETE")
	}
	if _, err := os.Stat(sidecar); !os.IsNotExist(err) {
		t.Errorf("sidecar still exists after a complete report (stat err = %v)", err)
	}
}

// TestReport_DiscriminationVerdicts covers REQ-06 / S-12: one sub-case per
// verdict rule, in the spec's order.
func TestReport_DiscriminationVerdicts(t *testing.T) {
	const tool = "review_mr"
	// 6 questions x 3 runs = 18 runs per variant. strict marks the first n
	// completed runs as strict hits; the rest are misses; missing runs at
	// the end are incomplete.
	variant := func(name string, strict, incomplete int) []Slot {
		var out []Slot
		n := 0
		for qi := 0; qi < 6; qi++ {
			q := Question{ID: "q-" + string(rune('a'+qi)), Lang: "en", Tool: tool}
			recs := make([]*Record, 3)
			for run := 0; run < 3; run++ {
				switch {
				case n >= 18-incomplete:
					recs[run] = nil
				case n < strict:
					recs[run] = rec(tool, "")
				default:
					recs[run] = rec("", "")
				}
				n++
			}
			out = append(out, slots(name, q, recs...)...)
		}
		return out
	}

	tests := []struct {
		name             string
		normal, degraded int
		degradedMissing  int
		want             string
		others           []string
		contains         []string
	}{
		{name: "9 vs 16 yes", normal: 16, degraded: 9, want: "signal: yes", contains: []string{"9/18", "16/18"}},
		{name: "13 vs 16 yes (exactly 3 lower)", normal: 16, degraded: 13, want: "signal: yes"},
		{name: "15 vs 16 none", normal: 16, degraded: 15, want: "signal: none"},
		{name: "16 vs 16 none", normal: 16, degraded: 16, want: "signal: none"},
		{name: "1 vs 2 none low baseline", normal: 2, degraded: 1, want: "signal: none", contains: []string{"原本的命中率太低"}},
		{name: "degraded 2 incomplete unknown", normal: 16, degraded: 9, degradedMissing: 2, want: "signal: unknown", contains: []string{"還缺 2 次"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			all := variant("normal", tt.normal, 0)
			all = append(all, variant("degraded:"+tool, tt.degraded, tt.degradedMissing)...)
			text, _ := BuildReport(testHeader(), Result{Slots: all}, Options{Degrade: tool})

			for _, s := range []string{"signal: yes", "signal: none", "signal: unknown"} {
				if strings.Contains(text, s) {
					if s != tt.want {
						t.Errorf("report contains %q, want only %q", s, tt.want)
					}
				}
			}
			if !strings.Contains(text, tt.want) {
				t.Errorf("report lacks %q:\n%s", tt.want, text)
			}
			for _, c := range tt.contains {
				if !strings.Contains(text, c) {
					t.Errorf("report lacks %q", c)
				}
			}
			if tt.want != "signal: yes" && strings.Contains(text, "說明有效") {
				t.Errorf("non-yes verdict claims the description is effective")
			}
		})
	}
}
