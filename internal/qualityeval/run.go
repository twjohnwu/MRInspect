package qualityeval

import (
	"cmp"
	"context"
	"fmt"
	"time"

	"mrinspect/internal/evalfile"
	"mrinspect/internal/logger"
)

// RunsPerCase is how many times the command reviews each case in each mode.
const RunsPerCase = 3

// stopAfterIncomplete is the number of sent reviews in a row that may stay
// incomplete before nothing more is sent.
const stopAfterIncomplete = 3

// Why the loop stopped early (RunResult.Stopped).
const (
	stoppedIncomplete = "3 reviews in a row did not complete"
	stoppedCancelled  = "cancelled"
	stoppedNotStored  = "a result could not be written to the state file"
	stoppedNoReview   = "no review is possible"
)

// Why a slot is not complete (Slot.Reason), when the review itself gives no reason.
const (
	reasonNotRun    = "not run"
	reasonNotStored = "the result could not be stored"
	reasonNoReview  = "the review could not be started"
	reasonUnknown   = "the review did not complete"
)

// ReviewFunc reviews one case once in one mode. An error means no review is
// possible at all; a failed review is an outcome with Complete false.
type ReviewFunc func(ctx context.Context, c Case, mode string) (ReviewOutcome, error)

// InputSettings holds the review settings that, besides the case and the
// projects directory, decide whether a stored result is still valid.
type InputSettings struct {
	ServiceName, ServiceType string
	MaxOutputTokens          string // effective value, rendered as text
	DiffPromptShare          string // raw env value; empty when unset
	PromptBudgetFactor       string // raw env value; empty when unset
	ModelLimits              string // raw table value
}

// RunDeps is what Run needs from the caller.
type RunDeps struct {
	Review      ReviewFunc
	StatePath   string
	Provider    string
	Model       string
	Settings    InputSettings
	ProjectsDir string
	Runs        int // runs per case; at least 1
	Now         func() time.Time
	Logger      *logger.Logger
}

// Slot is one requested run of one case in one mode.
type Slot struct {
	CaseID     string
	Mode       string
	Run        int // 1-based
	Complete   bool
	Reused     bool // taken from the state file, no review sent
	Structured bool
	Findings   []Finding // nil when not complete
	Reason     string    // why not complete
}

// RunResult covers every run the invocation asked for.
type RunResult struct {
	Slots   []Slot // one per case, mode and run, in a stable order
	Stopped string // why the loop stopped early; empty when it did not
}

// runner holds the state shared by every review of one Run call.
type runner struct {
	deps       RunDeps
	state      map[stateKey]record // complete reviews read from the state file
	incomplete int                 // sent reviews in a row that did not complete
	stopped    string              // why nothing more is sent; empty while the loop goes on
	err        error               // what Run returns with a stopped loop
}

// Run reviews every case deps.Runs times in every mode, reusing the results
// already in the state file. The modes run one after the other; within a mode
// the reviews go out round by round (run 1 of every case, then run 2, ...).
//
// It refuses to start, with a zero result and an error, when deps.Runs is below
// 1 or when the state file or the projects directory cannot be read. Otherwise
// the result has every slot, ordered by mode, then case, then run. Three
// incomplete reviews in a row or a cancelled ctx stop the sending and set
// Stopped; a failed state write or an error of deps.Review also returns that
// error. After a stop, slots with a stored result are still reused.
func Run(ctx context.Context, deps RunDeps, cases []Case, modes []string) (RunResult, error) {
	if deps.Runs < 1 {
		return RunResult{}, fmt.Errorf("qualityeval: runs per case is %d, must be at least 1", deps.Runs)
	}
	state, err := loadState(deps.StatePath, deps.Logger)
	if err != nil {
		return RunResult{}, fmt.Errorf("qualityeval: %w", err)
	}
	projects, err := projectsHash(deps.ProjectsDir)
	if err != nil {
		return RunResult{}, fmt.Errorf("qualityeval: %w", err)
	}
	inputs := make([]string, len(cases))
	for i, c := range cases {
		inputs[i] = inputHash(c, deps.Settings, projects)
	}

	logReuse(deps, state, cases, inputs, modes)

	r := &runner{deps: deps, state: state}
	var res RunResult
	for _, mode := range modes {
		slots := make([]Slot, len(cases)*deps.Runs)
		for run := 1; run <= deps.Runs; run++ {
			for i, c := range cases {
				key := stateKey{provider: deps.Provider, model: deps.Model, mode: mode, input: inputs[i], run: run}
				slots[i*deps.Runs+run-1] = r.slot(ctx, c, key)
			}
		}
		res.Slots = append(res.Slots, slots...)
	}
	res.Stopped = r.stopped
	return res, r.err
}

// logReuse says before the first review how many of the requested slots are
// stored and how many are left to send. It also warns when a slot to be sent has
// a stored result whose input hash differs. It changes nothing about what is
// reused. inputs holds the input hash of each case.
func logReuse(deps RunDeps, state map[stateKey]record, cases []Case, inputs, modes []string) {
	type slotID struct {
		mode, caseID string
		run          int
	}
	requested := len(modes) * len(cases) * deps.Runs
	missing := map[slotID]bool{}
	for _, mode := range modes {
		for i, c := range cases {
			for run := 1; run <= deps.Runs; run++ {
				key := stateKey{provider: deps.Provider, model: deps.Model, mode: mode, input: inputs[i], run: run}
				if _, ok := state[key]; !ok {
					missing[slotID{mode, c.ID, run}] = true
				}
			}
		}
	}
	deps.Logger.Info("quality reviews planned",
		"requested", requested, "reused", requested-len(missing), "to_send", len(missing))

	// A record of a missing slot under this provider and model can only differ
	// in its input. One left behind by a slot that has since been stored again
	// is not counted.
	stale := 0
	for key, rec := range state {
		if key.provider == deps.Provider && key.model == deps.Model && missing[slotID{key.mode, rec.Case, key.run}] {
			stale++
		}
	}
	if stale > 0 {
		deps.Logger.Warn("stored quality results do not match the current inputs; their reviews will be sent again",
			"records", stale, "changed", "settings, case content, or files under the projects directory")
	}
}

// slot fills the slot of c under key: from the state file when it is stored
// there, otherwise by a review unless the loop has stopped.
func (r *runner) slot(ctx context.Context, c Case, key stateKey) Slot {
	if ctx.Err() != nil {
		r.stop(stoppedCancelled, nil)
	}
	s := Slot{CaseID: c.ID, Mode: key.mode, Run: key.run}
	if rec, ok := r.state[key]; ok {
		s.Reused = true
		s.complete(rec)
		return s
	}
	if r.stopped != "" {
		s.Reason = reasonNotRun
		return s
	}
	r.review(ctx, c, key, &s)
	return s
}

// complete fills s with the result in rec.
func (s *Slot) complete(rec record) {
	s.Complete, s.Structured, s.Findings = true, *rec.Structured, rec.Findings
}

// review sends one review, stores its result when it is complete, and stops
// the loop when a stop rule applies. A review that completed is stored even if
// ctx was cancelled meanwhile; a result that was not stored is not kept.
func (r *runner) review(ctx context.Context, c Case, key stateKey, s *Slot) {
	out, err := r.deps.Review(ctx, c, key.mode)
	if err != nil {
		s.Reason = reasonNoReview
		r.stop(stoppedNoReview, err)
		return
	}
	if out.Complete {
		r.incomplete = 0
		rec := r.record(c, key, out)
		if err := evalfile.AppendJSONLine(r.deps.StatePath, rec); err != nil {
			s.Reason = reasonNotStored
			r.stop(stoppedNotStored, fmt.Errorf("qualityeval: state file %s: %w", r.deps.StatePath, err))
			return
		}
		s.complete(rec)
	} else {
		r.incomplete++
		s.Reason = cmp.Or(out.Reason, reasonUnknown)
	}
	if ctx.Err() != nil {
		r.stop(stoppedCancelled, nil)
	} else if r.incomplete >= stopAfterIncomplete {
		r.stop(stoppedIncomplete, nil)
	}
}

// stop ends the sending. Only the first call counts.
func (r *runner) stop(reason string, err error) {
	if r.stopped == "" {
		r.stopped, r.err = reason, err
	}
}

// record builds the state line of a complete review.
func (r *runner) record(c Case, key stateKey, out ReviewOutcome) record {
	return record{
		Provider: key.provider, Model: key.model, Mode: key.mode, Input: key.input, Run: key.run,
		Case: c.ID,
		// Never nil, so that the line always holds an array.
		Findings:   append([]Finding{}, out.Findings...),
		Structured: &out.Structured,
		Time:       r.deps.Now().UTC(),
	}
}
