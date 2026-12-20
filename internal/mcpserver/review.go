package mcpserver

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"mrinspect/internal/gitlab"
	"mrinspect/internal/logger"
	"mrinspect/internal/reviewer"
)

// Valid review_mr modes; modeSingle is the default.
const (
	modeSingle  = "single"
	modeReflect = "reflect"
	modeMulti   = "multi"
)

// defaultReviewTimeout is the time limit of one review when Deps.ReviewTimeout
// is zero.
const defaultReviewTimeout = 600 * time.Second

// msgMultiStartupOnly is the invalid_argument message for mode=multi on a
// project other than the startup project.
const msgMultiStartupOnly = "mode multi is only available for the startup project"

// maxReviewTextBytes is the largest review text review_mr returns.
const maxReviewTextBytes = 900000

// reviewMR serves review_mr (REQ-03): it reviews one MR without writing to
// GitLab and keeps the result in the review store.
func (s *Server) reviewMR(ctx context.Context, in reviewMRInput) (*mcp.CallToolResult, reviewMROutput, error) {
	started := time.Now()
	// A panic unwinds past every return, so the log then reports internal_error.
	result := codeInternalError
	var callLog *logger.Logger // nil until a reviewer is being built
	// Every call writes one completion log, whatever the outcome (REQ-03).
	defer func() {
		s.logCompletion(callLog, in, result, time.Since(started))
	}()
	fail := func(code, msg string) (*mcp.CallToolResult, reviewMROutput, error) {
		result = code
		return failure[reviewMROutput](code, msg)
	}

	mode, msg := checkReviewMRInput(in)
	if msg != "" {
		return fail(codeInvalidArgument, msg)
	}
	if !s.checkAllowed(in.ProjectID) {
		return fail(codeProjectNotAllowed, msgProjectNotAllowed)
	}
	if mode == modeMulti && !isStartupProject(s.deps, in.ProjectID) {
		return fail(codeInvalidArgument, msgMultiStartupOnly)
	}
	release, code, msg := s.acquirePermit(ctx)
	if release == nil {
		return fail(code, msg)
	}
	defer release()
	cfg := forceMCPSettings(s.deps.Cfg, mode) // built once; every part of the call gets this copy
	callLog = newCallLogger(s.deps, cfg)
	r, err := newCallReviewerWithLogger(s.deps, cfg, in.ProjectID, strconv.Itoa(in.MRIID), callLog)
	if err != nil {
		s.logFailure(in, mode, codeInternalError, "setup", nil)
		return fail(codeInternalError, "the review could not be set up")
	}
	timeout := s.deps.ReviewTimeout
	if timeout <= 0 {
		timeout = defaultReviewTimeout
	}
	reviewCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	outcome, err := r.ReviewWithoutPosting(reviewCtx, mode)

	// A finished call wins over whatever the review returned, even a success.
	if code, msg, done := contextFailure(ctx, reviewCtx); done {
		s.logFailure(in, mode, code, stageOf(err), err)
		return fail(code, msg)
	}
	if err != nil {
		code, msg := classify(err)
		s.logFailure(in, mode, code, stageOf(err), err)
		return fail(code, msg)
	}
	// Model and GitLab text is cleaned before the size cap, so the cap applies
	// to what the client receives.
	reviewText, headSHA := stripControl(outcome.ReviewText), stripLineControl(outcome.HeadSHA)
	if len(reviewText) > maxReviewTextBytes {
		s.logFailure(in, mode, codeReviewFailed, "result", nil)
		return fail(codeReviewFailed, msgReviewTooLarge)
	}
	id := s.store.Put(storedReview{
		ProjectID: in.ProjectID, MRIID: in.MRIID, HeadSHA: headSHA,
		Mode: mode, ReviewText: reviewText, Findings: outcome.Findings,
	})
	// The call may have ended while the result was being stored; a finished
	// call leaves no data, so the entry goes again.
	if code, msg, done := contextFailure(ctx, reviewCtx); done {
		s.store.Delete(id)
		s.logFailure(in, mode, code, "result", nil)
		return fail(code, msg)
	}
	result = codeOK
	return nil, reviewMROutput{
		ReviewID: id, ProjectID: in.ProjectID, MRIID: in.MRIID, HeadSHA: headSHA,
		Mode: mode, ReviewText: reviewText, Findings: findingsSummary(outcome.Findings),
	}, nil
}

// codeOK is the result field of the completion log for a successful review.
const codeOK = "ok"

// logCompletion writes the per-call completion log (REQ-03 / S-21): the call's
// own step and API-call counts (zero when no reviewer ran, callLog nil), never
// the diff, the reply or a token. project_id and mr_iid are logged only when
// they passed format validation, and mode only when it is one of the three
// valid modes (an empty mode is logged as the default); free text from the
// caller never reaches the log.
func (s *Server) logCompletion(callLog *logger.Logger, in reviewMRInput, result string, took time.Duration) {
	var steps, apiCalls int
	if callLog != nil {
		m := callLog.MetricsSnapshot()
		steps, apiCalls = len(m.Steps), len(m.APICalls)
	}
	attrs := append(s.callAttrs(in, effectiveMode(in.Mode)),
		"result", result, "steps", steps, "apiCalls", apiCalls, "durationMs", took.Milliseconds())
	s.log.Info("review_mr finished", attrs...)
}

// callAttrs returns the log attributes that identify a call: project_id and
// mr_iid when they pass the format check, mode when it is not empty.
func (s *Server) callAttrs(in reviewMRInput, mode string) []any {
	var attrs []any
	if checkMRRef(in.ProjectID, in.MRIID) == "" {
		attrs = append(attrs, "project_id", in.ProjectID, "mr_iid", in.MRIID)
	}
	if mode != "" {
		attrs = append(attrs, "mode", mode)
	}
	return attrs
}

// logFailure writes the Error log of a failed review. It carries the project,
// MR, mode, classified code, review stage and, for a GitLab status error, the
// HTTP status number; never err's text, which can embed an upstream response
// body, a URL or a token.
func (s *Server) logFailure(in reviewMRInput, mode, code, stage string, err error) {
	attrs := append(s.callAttrs(in, mode), "code", code, "stage", stage)
	var se gitlab.StatusError
	if errors.As(err, &se) {
		attrs = append(attrs, "status", se.Status)
	}
	s.log.Error("review_mr failed", attrs...)
}

// stageOf names the review stage a failure came from, for the log.
func stageOf(err error) string {
	var re *reviewer.ReviewError
	if errors.As(err, &re) {
		return string(re.Stage)
	}
	return "review"
}

// checkReviewMRInput applies the REQ-03 input rules. It returns the effective
// mode, or the invalid_argument message. The multi-only-for-the-startup-project
// rule is not here: it runs after the allowlist check (REQ-07).
func checkReviewMRInput(in reviewMRInput) (mode, msg string) {
	if msg := checkMRRef(in.ProjectID, in.MRIID); msg != "" {
		return "", msg
	}
	if mode = effectiveMode(in.Mode); mode == "" {
		return "", "mode must be single, reflect or multi"
	}
	return mode, ""
}

// effectiveMode returns the mode a call runs in: the given mode, or modeSingle
// when none was given. It returns "" for a mode that is not valid.
func effectiveMode(given string) string {
	switch given {
	case "":
		return modeSingle
	case modeSingle, modeReflect, modeMulti:
		return given
	}
	return ""
}

// findingsSummary builds the findings part of the output: partial, count and
// items appear only when the findings are available.
func findingsSummary(res reviewer.FindingsResult) reviewFindings {
	if !res.Available {
		return reviewFindings{}
	}
	items := toItems(reviewer.BlockFindings(res))
	partial, count := res.Partial, len(items)
	return reviewFindings{Available: true, Partial: &partial, Count: &count, Items: items}
}

// acquirePermit waits for the one-review-at-a-time permit (REQ-03), with at most
// maxQueuedReviews calls waiting; a call beyond that gets busy at once. On success
// it returns the release func; the caller defers it so the permit is handed
// back only after the review function has returned. When ctx ends first it
// returns a nil release with the cancelled/timeout code and writes an Info log.
func (s *Server) acquirePermit(ctx context.Context) (release func(), code, msg string) {
	select {
	case s.permit <- struct{}{}:
		return func() { <-s.permit }, "", ""
	default:
	}
	// The permit is taken: wait, unless maxQueuedReviews calls already do.
	if s.queued.Add(1) > maxQueuedReviews {
		s.queued.Add(-1)
		s.log.Info("review_mr rejected: wait queue full", "code", codeBusy)
		return nil, codeBusy, msgBusy
	}
	defer s.queued.Add(-1)
	select {
	case s.permit <- struct{}{}:
		return func() { <-s.permit }, "", ""
	case <-ctx.Done():
		code, msg, _ := contextFailure(ctx, ctx)
		s.log.Info("review_mr cancelled while waiting", "code", code)
		return nil, code, msg
	}
}

// waiting is the number of review_mr calls queued for the review permit.
func (s *Server) waiting() int {
	return int(s.queued.Load())
}

// maxQueuedReviews is how many review_mr calls may wait for the review permit;
// a call beyond that returns busy at once.
const maxQueuedReviews = 4
