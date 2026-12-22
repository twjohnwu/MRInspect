package toolselecteval

import (
	"context"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"mrinspect/internal/ai"
	"mrinspect/internal/evalfile"
	"mrinspect/internal/mcpserver"
)

// Slot is one requested run of one question in one variant.
type Slot struct {
	Variant  string
	Question Question
	Run      int
	Record   *Record // nil means not completed
}

// Result covers every run the invocation asked for, ordered by
// variant, then question, then run. The degraded variant holds only the
// questions labelled with the degraded tool.
type Result struct {
	Slots []Slot
}

// Incomplete returns the number of requested runs that did not complete.
func (r Result) Incomplete() int {
	n := 0
	for _, s := range r.Slots {
		if s.Record == nil {
			n++
		}
	}
	return n
}

// Deps are the collaborators of Run; tests inject fakes for the provider,
// the clock and the sleep.
type Deps struct {
	Provider     ai.TurnProvider
	ProviderName string // cfg.AIProvider
	Model        string // model name of the configured provider; also set in every request's Options.Model
	Tools        []mcpserver.ToolDefinition
	Questions    []Question
	Runs         int // runs per question; the command passes runsPerQuestion
	StatePath    string
	Now          func() time.Time
	Sleep        func(context.Context, time.Duration) error
	Log          *slog.Logger
}

const (
	// stopAfterConsecutive is the number of consecutive incomplete sent
	// requests after which nothing more is sent.
	stopAfterConsecutive = 3
	// degradedDescription replaces the description of the degraded tool.
	degradedDescription = "A tool."
	// maxArgsBytes caps the argument text stored in a record.
	maxArgsBytes = 8 << 10
	// intro opens every request, before the question's prompt.
	intro = "You can use the tools listed below to answer the user's request. " +
		"If no tool is needed, answer directly."
)

// variant is one round of the eval: a name, the tool definitions sent and the
// questions asked.
type variant struct {
	name      string
	tools     []mcpserver.ToolDefinition
	questions []Question
}

// runner holds the state shared by every request of one Run call.
type runner struct {
	opts        Options
	deps        Deps
	lastSent    time.Time
	sent        bool
	consecutive int
	state       map[stateKey]Record // completed runs read from the state file
}

// stored returns the state-file record of the requested run, when one
// exists. Only the key counts: the variant and question id of the returned
// record are the requested ones, so a renamed question reuses the result.
func (r *runner) stored(v variant, q Question, run int) (Record, bool) {
	rec, ok := r.state[stateKey{
		Provider:    r.deps.ProviderName,
		Model:       r.deps.Model,
		RequestHash: requestHash(q.Prompt, v.tools),
		Run:         run,
	}]
	rec.Variant, rec.QuestionID = v.name, q.ID
	return rec, ok
}

// Run sends every requested run of every question to the model, round by
// round within each variant. Each slot
// gets exactly one request: nothing is retried, and tool calls are never
// executed. The result always holds one slot per requested run. A cancelled
// ctx or a failed state write stops sending: the error is returned, slots
// with a stored result are still reused and every other slot is incomplete.
func Run(ctx context.Context, opts Options, deps Deps) (Result, error) {
	r := &runner{opts: opts, deps: deps, state: loadState(deps.StatePath, deps.Log)}
	var res Result
	var stopErr error
	for _, v := range variants(opts, deps.Tools, deps.Questions) {
		// Requests go out round by round (run 1 of every question, then
		// run 2, ...); the slots keep the question-then-run order.
		slots := make([]Slot, len(v.questions)*deps.Runs)
		for run := 1; run <= deps.Runs; run++ {
			for qi, q := range v.questions {
				slot := &slots[qi*deps.Runs+run-1]
				*slot = Slot{Variant: v.name, Question: q, Run: run}
				if stopErr == nil {
					stopErr = ctx.Err()
				}
				if rec, ok := r.stored(v, q, run); ok {
					slot.Record = &rec
				} else if stopErr == nil && r.consecutive < stopAfterConsecutive {
					slot.Record, stopErr = r.attempt(ctx, v, q, run)
				}
			}
		}
		res.Slots = append(res.Slots, slots...)
	}
	return res, stopErr
}

// variants lists the rounds to run: normal with every question, then, when
// requested, degraded with only the questions labelled with the degraded tool.
func variants(opts Options, tools []mcpserver.ToolDefinition, questions []Question) []variant {
	vs := []variant{{name: normalVariant, tools: tools, questions: questions}}
	if opts.Degrade == "" {
		return vs
	}
	var labelled []Question
	for _, q := range questions {
		if q.Tool == opts.Degrade {
			labelled = append(labelled, q)
		}
	}
	degraded := make([]mcpserver.ToolDefinition, len(tools))
	copy(degraded, tools)
	for i := range degraded {
		if degraded[i].Name == opts.Degrade {
			degraded[i].Description = degradedDescription
		}
	}
	return append(vs, variant{name: degradedPrefix + opts.Degrade, tools: degraded, questions: labelled})
}

// attempt sends one request and returns the record when the run completed,
// nil when it did not. The error is non-nil when ctx ended or the record
// could not be written; a record that was not saved is not returned.
func (r *runner) attempt(ctx context.Context, v variant, q Question, run int) (*Record, error) {
	if err := r.pace(ctx); err != nil {
		return nil, err
	}
	specs := make([]ai.ToolSpec, len(v.tools))
	for i, t := range v.tools {
		specs[i] = ai.ToolSpec{Name: t.Name, Description: t.Description, Parameters: t.InputSchema}
	}
	r.sent = true
	r.lastSent = r.deps.Now()
	res, err := r.deps.Provider.GenerateTurn(ctx, ai.TurnRequest{
		Prompt:   intro + "\n\n" + q.Prompt,
		Tools:    specs,
		Options:  ai.GenerateOptions{Model: r.deps.Model},
		OmitHint: true,
	})
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		r.fail(v, q, run, "request failed", "error", err)
		return nil, nil
	}
	if len(res.ToolCalls) == 0 && strings.TrimSpace(res.Text) == "" {
		r.fail(v, q, run, "empty response")
		return nil, nil
	}
	rec := r.record(v, q, run, res)
	r.consecutive = 0
	if err := evalfile.AppendJSONLine(r.deps.StatePath, rec); err != nil {
		return nil, err
	}
	return &rec, nil
}

// pace waits until Interval has passed since the previous sent request.
func (r *runner) pace(ctx context.Context) error {
	if !r.sent {
		return nil
	}
	wait := r.opts.Interval - r.deps.Now().Sub(r.lastSent)
	if wait <= 0 {
		return nil
	}
	return r.deps.Sleep(ctx, wait)
}

// fail counts an incomplete sent request. Details go to the log only.
func (r *runner) fail(v variant, q Question, run int, msg string, attrs ...any) {
	r.consecutive++
	r.deps.Log.Warn(msg, append([]any{"variant", v.name, "question", q.ID, "run", run}, attrs...)...)
}

// record builds the state line of a completed run.
func (r *runner) record(v variant, q Question, run int, res ai.TurnResult) Record {
	rec := Record{
		Provider:    r.deps.ProviderName,
		Model:       r.deps.Model,
		RequestHash: requestHash(q.Prompt, v.tools),
		Run:         run,
		Variant:     v.name,
		QuestionID:  q.ID,
		CallCount:   len(res.ToolCalls),
		At:          r.deps.Now().UTC(),
	}
	if len(res.ToolCalls) > 0 {
		rec.Tool = res.ToolCalls[0].Name
		rec.ArgsText = truncateUTF8(string(res.ToolCalls[0].Args), maxArgsBytes)
	}
	return rec
}

// truncateUTF8 cuts s to at most max bytes without splitting a multi-byte
// character.
func truncateUTF8(s string, max int) string {
	if len(s) <= max {
		return s
	}
	for max > 0 && !utf8.RuneStart(s[max]) {
		max--
	}
	return s[:max]
}
