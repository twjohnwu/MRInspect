package mcpserver

import (
	"context"
	"strings"
	"testing"
	"time"
)

// endingStore wraps the review store and, once Put has stored the result, runs
// afterPut: the controlled point at which the call ends in these tests.
type endingStore struct {
	reviewStorer
	afterPut func()
}

func (s *endingStore) Put(r storedReview) string {
	id := s.reviewStorer.Put(r)
	s.afterPut()
	return id
}

// TestReviewMR_CancelAfterReviewStoresNothing covers REQ-03 (cancellation wins
// and leaves no data) for a call that ends after the review finished, while
// its result is being stored.
func TestReviewMR_CancelAfterReviewStoresNothing(t *testing.T) {
	cases := []struct {
		name    string
		code    string
		timeout time.Duration
		// afterPut ends the call; the wrapper runs it right after the store Put.
		afterPut func(cancel context.CancelFunc)
	}{
		{"caller cancels", "cancelled", time.Second, func(cancel context.CancelFunc) { cancel() }},
		// The review deadline is 300ms; sleeping past it ends the review context.
		{"review deadline passes", "timeout", 300 * time.Millisecond, func(context.CancelFunc) { time.Sleep(450 * time.Millisecond) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// GIVEN a review that succeeds, and a call that ends right after Put
			env := newFailureEnv(t)
			env.timeout = tc.timeout
			srv, err := New(env.deps())
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			put := false
			srv.store = &endingStore{reviewStorer: srv.store, afterPut: func() { put = true; tc.afterPut(cancel) }}

			// WHEN review_mr runs
			res, _, err := srv.reviewMR(ctx, reviewMRInput{ProjectID: fixtureProjectID, MRIID: fixtureMRIID})

			// THEN the result was stored and removed again, and is the failure
			if err != nil {
				t.Fatalf("protocol error: %v", err)
			}
			if !put {
				t.Fatalf("the review ended before the store step; fixture too slow")
			}
			if res == nil || !res.IsError || !strings.HasPrefix(resultText(res), tc.code+": ") {
				t.Fatalf("result = %+v, want a %s tool error", res, tc.code)
			}
			if n := srv.store.Len(); n != 0 {
				t.Errorf("store holds %d reviews, want 0", n)
			}
			// AND the completion log says so
			recs := completionLogs(env.log)
			if len(recs) != 1 || recs[0]["result"] != tc.code {
				t.Errorf("completion logs = %v, want one with result %s", recs, tc.code)
			}
		})
	}
}

// TestReviewMR_CompletionLogForEveryOutcome covers REQ-03: exactly one
// completion log per review_mr call, whatever the outcome.
func TestReviewMR_CompletionLogForEveryOutcome(t *testing.T) {
	const unvalidated = "evil-ID-FREETEXT"
	cancelled, cancelNow := context.WithCancel(context.Background())
	cancelNow()
	cases := []struct {
		name    string
		in      reviewMRInput
		deps    func(*failureEnv, *Deps)
		hold    bool            // hold the review permit so the call has to wait
		ctx     context.Context // nil: a live context
		result  string
		mode    string // "" means the log carries no mode value
		noIDs   bool   // project_id and mr_iid must not be logged
		ranStep bool   // the review ran: steps and apiCalls above 0
	}{
		{name: "invalid project_id", in: reviewMRInput{ProjectID: unvalidated, MRIID: 3},
			result: "invalid_argument", mode: "single", noIDs: true},
		{name: "invalid mr_iid", in: reviewMRInput{ProjectID: fixtureProjectID, MRIID: 0},
			result: "invalid_argument", mode: "single", noIDs: true},
		{name: "invalid mode", in: reviewMRInput{ProjectID: fixtureProjectID, MRIID: fixtureMRIID, Mode: unvalidated},
			result: "invalid_argument"},
		{name: "project not allowed", in: reviewMRInput{ProjectID: fixtureProjectID, MRIID: fixtureMRIID},
			deps:   func(_ *failureEnv, d *Deps) { d.MCP.AllowedProjects = []string{"999"} },
			result: "project_not_allowed", mode: "single"},
		{name: "multi on another project", in: reviewMRInput{ProjectID: fixtureProjectID, MRIID: fixtureMRIID, Mode: "multi"},
			deps:   func(_ *failureEnv, d *Deps) { d.MCP.ProjectID = "999" },
			result: "invalid_argument", mode: "multi"},
		{name: "cancelled while waiting for the permit", in: reviewMRInput{ProjectID: fixtureProjectID, MRIID: fixtureMRIID, Mode: "reflect"},
			hold: true, ctx: cancelled, result: "cancelled", mode: "reflect"},
		{name: "reviewer set-up fails", in: reviewMRInput{ProjectID: fixtureProjectID, MRIID: fixtureMRIID},
			deps:   func(e *failureEnv, _ *Deps) { e.providerErr = context.DeadlineExceeded },
			result: "internal_error", mode: "single"},
		{name: "success", in: reviewMRInput{ProjectID: fixtureProjectID, MRIID: fixtureMRIID},
			result: "ok", mode: "single", ranStep: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newFailureEnv(t)
			deps := env.deps()
			if tc.deps != nil {
				tc.deps(env, &deps)
			}
			srv, err := New(deps)
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			if tc.hold {
				srv.permit <- struct{}{}
			}
			ctx := tc.ctx
			if ctx == nil {
				var stop context.CancelFunc
				ctx, stop = context.WithTimeout(context.Background(), time.Minute)
				defer stop()
			}

			res, _, err := srv.reviewMR(ctx, tc.in)
			if err != nil {
				t.Fatalf("protocol error: %v", err)
			}
			if res != nil && res.IsError != (tc.result != "ok") {
				t.Fatalf("result = %q", resultText(res))
			}

			recs := completionLogs(env.log)
			if len(recs) != 1 {
				t.Fatalf("completion logs = %d, want 1; log:\n%s", len(recs), env.log.String())
			}
			rec := recs[0]
			if rec["result"] != tc.result {
				t.Errorf("result = %v, want %s", rec["result"], tc.result)
			}
			if got, _ := rec["mode"].(string); got != tc.mode {
				t.Errorf("mode = %q, want %q", got, tc.mode)
			}
			for _, key := range []string{"durationMs", "steps", "apiCalls"} {
				if _, ok := rec[key].(float64); !ok {
					t.Errorf("field %s = %v, want a number", key, rec[key])
				}
			}
			steps, _ := rec["steps"].(float64)
			calls, _ := rec["apiCalls"].(float64)
			// the fake GitLab client records no API calls, so only steps tell a run
			if tc.ranStep != (steps > 0) || (!tc.ranStep && calls != 0) {
				t.Errorf("steps=%v apiCalls=%v, review ran = %v", steps, calls, tc.ranStep)
			}
			_, hasProject := rec["project_id"]
			_, hasMR := rec["mr_iid"]
			if tc.noIDs == (hasProject || hasMR) {
				t.Errorf("project_id present = %v, mr_iid present = %v, want absent = %v", hasProject, hasMR, tc.noIDs)
			}
			if strings.Contains(env.log.String(), unvalidated) {
				t.Errorf("log carries unvalidated input %q", unvalidated)
			}
		})
	}
}
