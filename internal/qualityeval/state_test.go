package qualityeval

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"mrinspect/internal/logger"
)

// scriptedReason is the reason of every scripted incomplete review. It must
// never reach the state file.
const scriptedReason = "scripted failure text"

var stateTestTime = time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)

// reviewScript answers the n-th review of one invocation, counted from 1.
type reviewScript func(n int) (ReviewOutcome, error)

func completeOutcome(structured bool, findings ...Finding) ReviewOutcome {
	return ReviewOutcome{
		Complete: true, Structured: structured, Requests: 1, Expected: 1,
		Findings: append([]Finding{}, findings...),
	}
}

// incompleteOutcome carries a finding, which the slot must not keep.
func incompleteOutcome() ReviewOutcome {
	return ReviewOutcome{
		Reason: scriptedReason, Requests: 1, Failed: 1, Expected: 1,
		Findings: []Finding{finding(fixtureRoot+"alpha.go", 11)},
	}
}

// completes answers with one finding on line 11 of alpha.go, the region of
// every case reviewCase makes.
func completes(int) (ReviewOutcome, error) {
	return completeOutcome(true, finding(fixtureRoot+"alpha.go", 11)), nil
}

func neverCompletes(int) (ReviewOutcome, error) { return incompleteOutcome(), nil }

// stateFixture is the input of Run. Tests change it between invocations.
type stateFixture struct {
	deps  RunDeps
	cases []Case
	modes []string
}

// newStateFixture has caseCount cases named case-1, case-2, ... in single mode,
// a projects directory and no state file.
func newStateFixture(t *testing.T, caseCount, runs int) *stateFixture {
	t.Helper()
	f := &stateFixture{
		deps: RunDeps{
			StatePath: filepath.Join(t.TempDir(), "state", "quality.jsonl"),
			Provider:  "fake-provider",
			Model:     reviewTestModel,
			Settings: InputSettings{
				ServiceName: "quality-svc", ServiceType: "backend", MaxOutputTokens: "100",
				DiffPromptShare: "0.5", PromptBudgetFactor: "0.8", ModelLimits: smallModelLimits,
			},
			ProjectsDir: oneLane().write(t),
			Runs:        runs,
			Now:         func() time.Time { return stateTestTime },
			Logger:      discardLogger(),
		},
		modes: []string{modeSingle},
	}
	for i := range caseCount {
		f.cases = append(f.cases, reviewCase(t, fmt.Sprintf("case-%d", i+1), "change alpha", "why it changes", "alpha := 1"))
	}
	return f
}

// invocation is what one call of Run did.
type invocation struct {
	res   RunResult
	err   error
	calls []string // "mode case-id" of each review sent, in order
}

func (f *stateFixture) run(ctx context.Context, script reviewScript) invocation {
	var inv invocation
	deps := f.deps
	deps.Review = func(_ context.Context, c Case, mode string) (ReviewOutcome, error) {
		inv.calls = append(inv.calls, mode+" "+c.ID)
		return script(len(inv.calls))
	}
	inv.res, inv.err = Run(ctx, deps, f.cases, f.modes)
	return inv
}

// store runs f to the end, so that every slot is in the state file.
func (f *stateFixture) store(t *testing.T) {
	t.Helper()
	inv := f.run(t.Context(), completes)
	if inv.err != nil {
		t.Fatalf("storing the results: %v", inv.err)
	}
	want := len(f.cases) * len(f.modes) * f.deps.Runs
	if lines := stateLines(t, f.deps.StatePath); len(inv.calls) != want || len(lines) != want {
		t.Fatalf("storing the results: %d reviews and %d state lines, want %d of each", len(inv.calls), len(lines), want)
	}
}

// storedFixture is one case with three stored runs.
func storedFixture(t *testing.T) *stateFixture {
	t.Helper()
	f := newStateFixture(t, 1, 3)
	f.store(t)
	return f
}

type slotKey struct {
	mode, caseID string
	run          int
}

// slots checks what holds for every result that is not a refusal: exactly one
// slot per mode, case and run, each either complete or with a reason.
func (f *stateFixture) slots(t *testing.T, inv invocation) map[slotKey]Slot {
	t.Helper()
	got := map[slotKey]Slot{}
	for _, s := range inv.res.Slots {
		key := slotKey{s.Mode, s.CaseID, s.Run}
		if _, ok := got[key]; ok {
			t.Errorf("slot %+v is there twice", key)
		}
		got[key] = s
		if s.Complete && (s.Findings == nil || s.Reason != "") {
			t.Errorf("complete slot %+v: Findings nil = %t, Reason = %q", key, s.Findings == nil, s.Reason)
		}
		if !s.Complete && (s.Findings != nil || s.Reason == "" || s.Reused) {
			t.Errorf("incomplete slot = %+v, want a reason, no findings and not reused", s)
		}
	}
	for _, mode := range f.modes {
		for _, c := range f.cases {
			for run := 1; run <= f.deps.Runs; run++ {
				if _, ok := got[slotKey{mode, c.ID, run}]; !ok {
					t.Errorf("no slot for mode %s, case %s, run %d", mode, c.ID, run)
				}
			}
		}
	}
	if want := len(f.modes) * len(f.cases) * f.deps.Runs; len(inv.res.Slots) != want {
		t.Fatalf("%d slots, want %d (error: %v)", len(inv.res.Slots), want, inv.err)
	}
	return got
}

func countSlots(slots map[slotKey]Slot) (complete, reused int) {
	for _, s := range slots {
		if s.Complete {
			complete++
		}
		if s.Reused {
			reused++
		}
	}
	return complete, reused
}

// checkCounts checks the number of complete and of reused slots.
func (f *stateFixture) checkCounts(t *testing.T, inv invocation, wantComplete, wantReused int) map[slotKey]Slot {
	t.Helper()
	slots := f.slots(t, inv)
	if complete, reused := countSlots(slots); complete != wantComplete || reused != wantReused {
		t.Errorf("%d complete and %d reused slots, want %d and %d", complete, reused, wantComplete, wantReused)
	}
	return slots
}

// checkFinished checks that the loop ran to its end.
func checkFinished(t *testing.T, inv invocation) {
	t.Helper()
	if inv.err != nil || inv.res.Stopped != "" {
		t.Errorf("error = %v, Stopped = %q, want neither", inv.err, inv.res.Stopped)
	}
}

// checkStopped checks that the loop stopped early without an error.
func checkStopped(t *testing.T, inv invocation) {
	t.Helper()
	if inv.err != nil || inv.res.Stopped == "" {
		t.Errorf("error = %v, Stopped = %q, want no error and a reason", inv.err, inv.res.Stopped)
	}
}

// checkRefused checks that nothing was run and that the error says why.
func checkRefused(t *testing.T, inv invocation, cause string) {
	t.Helper()
	if inv.err == nil || !strings.Contains(strings.ToLower(inv.err.Error()), strings.ToLower(cause)) {
		t.Errorf("error = %v, want one naming %q", inv.err, cause)
	}
	if len(inv.calls) != 0 || len(inv.res.Slots) != 0 || inv.res.Stopped != "" {
		t.Errorf("%d reviews, %d slots, Stopped = %q, want a zero result", len(inv.calls), len(inv.res.Slots), inv.res.Stopped)
	}
}

func checkCalls(t *testing.T, inv invocation, want ...string) {
	t.Helper()
	if !slices.Equal(inv.calls, want) {
		t.Errorf("reviews sent = %q, want %q (error: %v)", inv.calls, want, inv.err)
	}
}

// singleCalls are the calls of single reviews of the numbered cases.
func singleCalls(numbers ...int) []string {
	calls := make([]string, len(numbers))
	for i, n := range numbers {
		calls[i] = fmt.Sprintf("%s case-%d", modeSingle, n)
	}
	return calls
}

// stateLines returns the lines of the state file, none when there is no file.
func stateLines(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return slices.Collect(strings.Lines(string(data)))
}

func decodeStateLine(t *testing.T, line string) map[string]json.RawMessage {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(line), &fields); err != nil {
		t.Fatalf("state line %q: %v", line, err)
	}
	return fields
}

// editedStateLine returns line after edit changed its fields.
func editedStateLine(t *testing.T, line string, edit func(map[string]json.RawMessage)) string {
	t.Helper()
	fields := decodeStateLine(t, line)
	edit(fields)
	data, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return string(data) + "\n"
}

func writeTestFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// restrict sets the permissions of path. It skips the test for root, whom
// permissions do not stop.
func restrict(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if os.Getuid() == 0 {
		t.Skip("permissions do not apply to root")
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

// checkStateLine checks the keys of a state line of run 1 in single mode, and
// every value but the findings.
func checkStateLine(t *testing.T, line, caseID string, structured bool) {
	t.Helper()
	fields := decodeStateLine(t, line)
	wantKeys := []string{"case", "findings", "input", "mode", "model", "provider", "run", "structured", "time"}
	if keys := slices.Sorted(maps.Keys(fields)); !slices.Equal(keys, wantKeys) {
		t.Errorf("state line keys = %q, want %q", keys, wantKeys)
	}
	for key, want := range map[string]string{
		"provider": `"fake-provider"`, "model": `"` + reviewTestModel + `"`, "mode": `"single"`,
		"run": "1", "case": `"` + caseID + `"`, "structured": fmt.Sprint(structured),
	} {
		if got := string(fields[key]); got != want {
			t.Errorf("state line of %s: %s = %s, want %s", caseID, key, got, want)
		}
	}
	if !regexp.MustCompile(`^"[0-9a-f]{64}"$`).Match(fields["input"]) {
		t.Errorf("state line of %s: input = %s, want a hex SHA-256", caseID, fields["input"])
	}
	var at time.Time
	if err := json.Unmarshal(fields["time"], &at); err != nil || !at.Equal(stateTestTime) {
		t.Errorf("state line of %s: time = %s, want %s", caseID, fields["time"], stateTestTime)
	}
	if !bytes.HasPrefix(fields["findings"], []byte("[")) {
		t.Errorf("state line of %s: findings = %s, want an array", caseID, fields["findings"])
	}
	if strings.Contains(line, scriptedReason) {
		t.Errorf("state line of %s holds the reason of an incomplete review: %s", caseID, line)
	}
}

// TestState_ResumeRoundsAndStopRule covers REQ-05, S-07: reviews go out round by
// round, three incomplete ones in a row stop the loop, and the next invocation
// sends only what is not stored.
func TestState_ResumeRoundsAndStopRule(t *testing.T) {
	f := newStateFixture(t, 5, 2)

	// The three results differ from each other and from what completes returns.
	ranged := graded("low", fixtureRoot+"alpha.go", 42)
	end := 44
	ranged.EndLine = &end
	stored := []ReviewOutcome{
		completeOutcome(true, ranged),
		completeOutcome(false),
		completeOutcome(true, Finding{File: fixtureRoot + "alpha.go", Severity: "medium"}),
	}
	first := f.run(t.Context(), func(n int) (ReviewOutcome, error) {
		if n <= len(stored) {
			return stored[n-1], nil
		}
		return incompleteOutcome(), nil
	})

	checkCalls(t, first, singleCalls(1, 2, 3, 4, 5, 1)...)
	checkStopped(t, first)
	lines := stateLines(t, f.deps.StatePath)
	if len(lines) != 3 {
		t.Fatalf("%d state lines after the first invocation, want 3", len(lines))
	}
	for i, line := range lines {
		checkStateLine(t, line, f.cases[i].ID, stored[i].Structured)
	}
	if got := string(decodeStateLine(t, lines[1])["findings"]); got != "[]" {
		t.Errorf("findings of a review without any = %s, want []", got)
	}
	f.checkCounts(t, first, 3, 0)

	second := f.run(t.Context(), completes)

	checkCalls(t, second, singleCalls(4, 5, 1, 2, 3, 4, 5)...)
	checkFinished(t, second)
	if n := len(stateLines(t, f.deps.StatePath)); n != 10 {
		t.Errorf("%d state lines after the second invocation, want 10", n)
	}
	slots := f.checkCounts(t, second, 10, 3)
	for i, want := range stored {
		got := slots[slotKey{modeSingle, f.cases[i].ID, 1}]
		if !got.Reused || got.Structured != want.Structured || !reflect.DeepEqual(got.Findings, want.Findings) {
			t.Errorf("run 1 of %s: Reused = %t, Structured = %t, Findings = %s, want true, %t, %s", f.cases[i].ID,
				got.Reused, got.Structured, showFindings(got.Findings), want.Structured, showFindings(want.Findings))
		}
	}
	for i := range second.res.Slots {
		a, b := first.res.Slots[i], second.res.Slots[i]
		if a.Mode != b.Mode || a.CaseID != b.CaseID || a.Run != b.Run {
			t.Errorf("slot %d is %s/%s/%d, then %s/%s/%d: the order is not stable",
				i, a.Mode, a.CaseID, a.Run, b.Mode, b.CaseID, b.Run)
		}
	}
}

// reuseTest changes one thing after three runs of one case were stored.
type reuseTest struct {
	name      string
	change    func(t *testing.T, f *stateFixture)
	wantCalls int // 3 = the stored results no longer count, 0 = all reused
}

func (tc reuseTest) run(t *testing.T) {
	f := storedFixture(t)
	tc.change(t, f)
	inv := f.run(t.Context(), completes)
	if len(inv.calls) != tc.wantCalls {
		t.Errorf("%d reviews sent, want %d", len(inv.calls), tc.wantCalls)
	}
	checkFinished(t, inv)
	f.checkCounts(t, inv, 3, 3-tc.wantCalls)
}

// recallOf scores the complete slots of inv against the current regions.
func (f *stateFixture) recallOf(t *testing.T, inv invocation) Rate {
	t.Helper()
	slots := f.slots(t, inv)
	var runs []ScoredRun
	for _, c := range f.cases {
		for run := 1; run <= f.deps.Runs; run++ {
			if s := slots[slotKey{modeSingle, c.ID, run}]; s.Complete {
				runs = append(runs, ScoredRun{Case: c, Findings: s.Findings})
			}
		}
	}
	return Aggregate(runs).Recall
}

// TestState_WhatInvalidatesResults covers REQ-05, S-08: a change of what the
// model would see sends the reviews again; a change of the labels does not.
func TestState_WhatInvalidatesResults(t *testing.T) {
	for _, tc := range []reuseTest{
		{name: "nothing changed", change: func(*testing.T, *stateFixture) {}},
		{name: "diff content", wantCalls: 3, change: func(t *testing.T, f *stateFixture) {
			edited := reviewCase(t, "case-1", "", "", "alpha := 2")
			f.cases[0].RawDiff, f.cases[0].Files = edited.RawDiff, edited.Files
		}},
		{name: "case id", wantCalls: 3, change: func(_ *testing.T, f *stateFixture) { f.cases[0].ID = "case-renamed" }},
		{name: "model name", wantCalls: 3, change: func(_ *testing.T, f *stateFixture) { f.deps.Model = "other-model" }},
		{name: "projects file content", wantCalls: 3, change: func(t *testing.T, f *stateFixture) {
			writeTestFile(t, filepath.Join(f.deps.ProjectsDir, "lanes", "alpha.md"), "Alpha lame.\n")
		}},
		{name: "output token limit", wantCalls: 3, change: func(_ *testing.T, f *stateFixture) {
			f.deps.Settings.MaxOutputTokens = "200"
		}},
		{name: "dot file added", change: func(t *testing.T, f *stateFixture) {
			writeTestFile(t, filepath.Join(f.deps.ProjectsDir, ".notes"), "new\n")
		}},
	} {
		t.Run(tc.name, tc.run)
	}

	t.Run("region lines", func(t *testing.T) {
		f := storedFixture(t)
		before := f.run(t.Context(), completes)
		if got, want := f.recallOf(t, before), (Rate{Num: 3, Den: 3}); got != want {
			t.Fatalf("recall under the first regions = %+v, want %+v", got, want)
		}

		f.cases[0].Regions[0].StartLine, f.cases[0].Regions[0].EndLine = 12, 13
		after := f.run(t.Context(), completes)
		checkCalls(t, after)
		checkFinished(t, after)
		f.checkCounts(t, after, 3, 3)
		if got, want := f.recallOf(t, after), (Rate{Num: 0, Den: 3}); got != want {
			t.Errorf("recall under the new regions = %+v, want %+v", got, want)
		}
	})
}

// TestState_WriteFailureCancelUnreadable covers REQ-05, S-09: what Run does when
// it cannot write a result, is cancelled, or cannot read the state file.
func TestState_WriteFailureCancelUnreadable(t *testing.T) {
	t.Run("write failure", func(t *testing.T) {
		f := newStateFixture(t, 3, 1)
		writeTestFile(t, f.deps.StatePath, "")
		restrict(t, f.deps.StatePath, 0o400)

		inv := f.run(t.Context(), completes)
		checkCalls(t, inv, singleCalls(1)...)
		if inv.err == nil || inv.res.Stopped == "" {
			t.Errorf("error = %v, Stopped = %q, want both set", inv.err, inv.res.Stopped)
		}
		f.checkCounts(t, inv, 0, 0)
	})

	t.Run("cancelled before the start", func(t *testing.T) {
		f := newStateFixture(t, 3, 1)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		inv := f.run(ctx, completes)
		checkCalls(t, inv)
		checkStopped(t, inv)
		f.checkCounts(t, inv, 0, 0)
	})

	t.Run("state path is a directory", func(t *testing.T) {
		f := newStateFixture(t, 3, 1)
		if err := os.MkdirAll(f.deps.StatePath, 0o700); err != nil {
			t.Fatal(err)
		}
		checkRefused(t, f.run(t.Context(), completes), f.deps.StatePath)
	})
}

// TestState_RulesWithoutScenarioRows covers the REQ-05 rules that no scenario
// has a row for.
func TestState_RulesWithoutScenarioRows(t *testing.T) {
	setting := func(change func(*InputSettings)) func(*testing.T, *stateFixture) {
		return func(_ *testing.T, f *stateFixture) { change(&f.deps.Settings) }
	}
	labels := func(change func(*Case)) func(*testing.T, *stateFixture) {
		return func(_ *testing.T, f *stateFixture) { change(&f.cases[0]) }
	}
	addFile := func(name string) func(*testing.T, *stateFixture) {
		return func(t *testing.T, f *stateFixture) {
			writeTestFile(t, filepath.Join(f.deps.ProjectsDir, filepath.FromSlash(name)), "new\n")
		}
	}
	for _, tc := range []reuseTest{
		{name: "title", wantCalls: 3, change: labels(func(c *Case) { c.Title = "another title" })},
		{name: "description", wantCalls: 3, change: labels(func(c *Case) { c.Description = "another reason" })},
		{name: "text moved from title to description", wantCalls: 3, change: labels(func(c *Case) {
			c.Title, c.Description = "change ", "alpha"+c.Description
		})},
		{name: "mode", wantCalls: 3, change: func(_ *testing.T, f *stateFixture) { f.modes = []string{modeReflect} }},
		{name: "provider name", wantCalls: 3, change: func(_ *testing.T, f *stateFixture) { f.deps.Provider = "other-provider" }},
		{name: "service name", wantCalls: 3, change: setting(func(s *InputSettings) { s.ServiceName = "other-svc" })},
		{name: "service type", wantCalls: 3, change: setting(func(s *InputSettings) { s.ServiceType = "frontend" })},
		{name: "diff share", wantCalls: 3, change: setting(func(s *InputSettings) { s.DiffPromptShare = "0.6" })},
		{name: "budget factor", wantCalls: 3, change: setting(func(s *InputSettings) { s.PromptBudgetFactor = "0.9" })},
		{name: "model limits", wantCalls: 3, change: setting(func(s *InputSettings) { s.ModelLimits = "" })},
		{name: "kind", change: labels(func(c *Case) { c.Kind = kindReverted })},
		{name: "pairs_with", change: labels(func(c *Case) { c.PairsWith = "case-2" })},
		{name: "region note", change: labels(func(c *Case) { c.Regions[0].Note = "another note" })},

		{name: "projects file added", wantCalls: 3, change: addFile("demo/extra.md")},
		{name: "projects file removed", wantCalls: 3, change: func(t *testing.T, f *stateFixture) {
			if err := os.Remove(filepath.Join(f.deps.ProjectsDir, "lanes", "beta.md")); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "projects file renamed", wantCalls: 3, change: func(t *testing.T, f *stateFixture) {
			lanes := filepath.Join(f.deps.ProjectsDir, "lanes")
			if err := os.Rename(filepath.Join(lanes, "beta.md"), filepath.Join(lanes, "bravo.md")); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "file in a dot directory", change: addFile("demo/.cache/extra.md")},
		{name: "not a regular file", change: func(t *testing.T, f *stateFixture) {
			if err := os.Symlink("alpha.md", filepath.Join(f.deps.ProjectsDir, "lanes", "link.md")); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "projects directory through a symlink", change: func(t *testing.T, f *stateFixture) {
			link := filepath.Join(t.TempDir(), "link")
			if err := os.Symlink(f.deps.ProjectsDir, link); err != nil {
				t.Fatal(err)
			}
			f.deps.ProjectsDir = link
		}},
	} {
		t.Run(tc.name, tc.run)
	}

	t.Run("projects directory missing", func(t *testing.T) {
		f := newStateFixture(t, 1, 3)
		f.deps.ProjectsDir = filepath.Join(t.TempDir(), "none")
		f.store(t)
		inv := f.run(t.Context(), completes)
		checkCalls(t, inv)
		checkFinished(t, inv)
		f.checkCounts(t, inv, 3, 3)
	})

	// The refusals start from a fixture that runs, so only the fault can cause them.
	t.Run("projects file unreadable", func(t *testing.T) {
		f := storedFixture(t)
		restrict(t, filepath.Join(f.deps.ProjectsDir, "lanes", "beta.md"), 0)
		checkRefused(t, f.run(t.Context(), completes), "beta.md")
	})
	t.Run("state file cannot be opened", func(t *testing.T) {
		f := storedFixture(t)
		restrict(t, f.deps.StatePath, 0)
		checkRefused(t, f.run(t.Context(), completes), f.deps.StatePath)
	})
	t.Run("no runs", func(t *testing.T) {
		f := storedFixture(t)
		f.deps.Runs = 0
		checkRefused(t, f.run(t.Context(), completes), "runs")
	})

	t.Run("last line of a key wins", func(t *testing.T) {
		f := newStateFixture(t, 1, 1)
		f.store(t)
		line := stateLines(t, f.deps.StatePath)[0]
		later := editedStateLine(t, line, func(fields map[string]json.RawMessage) {
			fields["findings"] = json.RawMessage(`[{"file":"later.go","line":7,"end_line":null,"severity":"low"}]`)
			fields["structured"] = json.RawMessage("false")
		})
		writeTestFile(t, f.deps.StatePath, line+later)

		inv := f.run(t.Context(), completes)
		checkCalls(t, inv)
		checkFinished(t, inv)
		got := f.checkCounts(t, inv, 1, 1)[slotKey{modeSingle, "case-1", 1}]
		if want := []Finding{graded("low", "later.go", 7)}; got.Structured || !reflect.DeepEqual(got.Findings, want) {
			t.Errorf("Structured = %t, Findings = %s, want false, %s", got.Structured, showFindings(got.Findings), showFindings(want))
		}
	})

	for _, tc := range []struct {
		name string
		edit func(t *testing.T, line string) string
	}{
		{name: "garbled line", edit: func(_ *testing.T, line string) string { return line[:len(line)/2] + "\n" }},
		{name: "line without findings", edit: func(t *testing.T, line string) string {
			return editedStateLine(t, line, func(fields map[string]json.RawMessage) { delete(fields, "findings") })
		}},
		{name: "line without structured", edit: func(t *testing.T, line string) string {
			return editedStateLine(t, line, func(fields map[string]json.RawMessage) { delete(fields, "structured") })
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := storedFixture(t)
			lines := stateLines(t, f.deps.StatePath)
			lines[1] = tc.edit(t, lines[1]) // run 2
			writeTestFile(t, f.deps.StatePath, strings.Join(lines, ""))
			var log bytes.Buffer
			f.deps.Logger = logger.NewWithWriter(slog.LevelWarn, "", &log)

			inv := f.run(t.Context(), completes)
			checkCalls(t, inv, singleCalls(1)...)
			checkFinished(t, inv)
			slots := f.checkCounts(t, inv, 3, 2)
			if slots[slotKey{modeSingle, "case-1", 2}].Reused {
				t.Error("run 2 is reused from a line that should be skipped")
			}
			if n := strings.Count(log.String(), "WARN"); n != 1 {
				t.Errorf("%d warnings, want 1: %s", n, log.String())
			}
		})
	}

	t.Run("complete review resets the count", func(t *testing.T) {
		f := newStateFixture(t, 6, 1)
		inv := f.run(t.Context(), func(n int) (ReviewOutcome, error) {
			if n%3 == 0 {
				return completes(n)
			}
			return incompleteOutcome(), nil
		})
		checkCalls(t, inv, singleCalls(1, 2, 3, 4, 5, 6)...)
		checkFinished(t, inv)
		f.checkCounts(t, inv, 2, 0)
	})

	t.Run("reused slots leave the count alone", func(t *testing.T) {
		f := newStateFixture(t, 7, 1)
		all := f.cases
		f.cases = []Case{all[1], all[3], all[6]}
		f.store(t)
		f.cases = all

		// Case 7 comes after the stop and is still reused.
		inv := f.run(t.Context(), neverCompletes)
		checkCalls(t, inv, singleCalls(1, 3, 5)...)
		checkStopped(t, inv)
		f.checkCounts(t, inv, 3, 3)
	})

	t.Run("modes one after the other", func(t *testing.T) {
		f := newStateFixture(t, 2, 2)
		f.modes = []string{modeReflect, modeSingle}
		inv := f.run(t.Context(), completes)
		checkCalls(t, inv,
			"reflect case-1", "reflect case-2", "reflect case-1", "reflect case-2",
			"single case-1", "single case-2", "single case-1", "single case-2")
		checkFinished(t, inv)
		f.checkCounts(t, inv, 8, 0)
	})

	t.Run("count goes on into the next mode", func(t *testing.T) {
		f := newStateFixture(t, 2, 1)
		f.modes = []string{modeReflect, modeSingle}
		inv := f.run(t.Context(), neverCompletes)
		checkCalls(t, inv, "reflect case-1", "reflect case-2", "single case-1")
		checkStopped(t, inv)
		f.checkCounts(t, inv, 0, 0)
	})

	t.Run("review error", func(t *testing.T) {
		f := newStateFixture(t, 3, 1)
		setupFault := errors.New("no review is possible")
		inv := f.run(t.Context(), func(n int) (ReviewOutcome, error) {
			if n == 2 {
				return ReviewOutcome{Findings: []Finding{}}, setupFault
			}
			return completes(n)
		})
		checkCalls(t, inv, singleCalls(1, 2)...)
		if !errors.Is(inv.err, setupFault) || inv.res.Stopped == "" {
			t.Errorf("error = %v, Stopped = %q, want %v and a reason", inv.err, inv.res.Stopped, setupFault)
		}
		f.checkCounts(t, inv, 1, 0)
	})

	t.Run("cancelled while a review completes", func(t *testing.T) {
		f := newStateFixture(t, 3, 1)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		inv := f.run(ctx, func(n int) (ReviewOutcome, error) {
			cancel()
			return completes(n)
		})
		checkCalls(t, inv, singleCalls(1)...)
		checkStopped(t, inv)
		if n := len(stateLines(t, f.deps.StatePath)); n != 1 {
			t.Errorf("%d state lines, want 1", n)
		}
		f.checkCounts(t, inv, 1, 0)
	})
}
