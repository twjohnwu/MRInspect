package mcpserver

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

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
	mode, msg := checkReviewMRInput(in)
	if msg != "" {
		return failure[reviewMROutput](codeInvalidArgument, msg)
	}
	if !s.checkAllowed(in.ProjectID) {
		return failure[reviewMROutput](codeProjectNotAllowed, msgProjectNotAllowed)
	}
	if mode == modeMulti && !isStartupProject(s.deps, in.ProjectID) {
		return failure[reviewMROutput](codeInvalidArgument, msgMultiStartupOnly)
	}
	release, code, msg := s.acquirePermit(ctx)
	if release == nil {
		return failure[reviewMROutput](code, msg)
	}
	defer release()
	callLog := newCallLogger(s.deps, forceMCPSettings(s.deps.Cfg, mode))
	r, err := newCallReviewerWithLogger(s.deps, in.ProjectID, strconv.Itoa(in.MRIID), mode, callLog)
	if err != nil {
		s.log.Error("review_mr failed", "code", codeInternalError, "stage", "setup", "error", err.Error())
		return failure[reviewMROutput](codeInternalError, "the review could not be set up")
	}
	timeout := s.deps.ReviewTimeout
	if timeout <= 0 {
		timeout = defaultReviewTimeout
	}
	reviewCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	started := time.Now()
	outcome, err := r.ReviewWithoutPosting(reviewCtx, mode)
	result := codeOK
	defer func() {
		s.logCompletion(callLog, in, mode, result, time.Since(started))
	}()

	// A finished call wins over whatever the review returned, even a success.
	if code, msg, done := contextFailure(ctx, reviewCtx); done {
		result = code
		s.log.Error("review_mr failed", "code", code, "stage", stageOf(err))
		return failure[reviewMROutput](code, msg)
	}
	if err != nil {
		code, msg := classify(err)
		result = code
		s.log.Error("review_mr failed", "code", code, "stage", stageOf(err), "error", err.Error())
		return failure[reviewMROutput](code, msg)
	}
	if len(outcome.ReviewText) > maxReviewTextBytes {
		result = codeReviewFailed
		s.log.Error("review_mr failed", "code", codeReviewFailed, "stage", "result", "bytes", len(outcome.ReviewText))
		return failure[reviewMROutput](codeReviewFailed, msgReviewTooLarge)
	}
	id := s.store.Put(storedReview{
		ProjectID: in.ProjectID, MRIID: in.MRIID, HeadSHA: outcome.HeadSHA,
		Mode: mode, ReviewText: outcome.ReviewText, Findings: outcome.Findings,
	})
	return nil, reviewMROutput{
		ReviewID: id, ProjectID: in.ProjectID, MRIID: in.MRIID, HeadSHA: outcome.HeadSHA,
		Mode: mode, ReviewText: outcome.ReviewText, Findings: findingsSummary(outcome.Findings),
	}, nil
}

// codeOK is the result field of the completion log for a successful review.
const codeOK = "ok"

// logCompletion writes the per-call completion log (REQ-03 / S-21): the call's
// own step and API-call counts, never the diff, the reply or a token.
func (s *Server) logCompletion(callLog *logger.Logger, in reviewMRInput, mode, result string, took time.Duration) {
	m := callLog.MetricsSnapshot()
	s.log.Info("review_mr finished",
		"project_id", in.ProjectID, "mr_iid", in.MRIID, "mode", mode, "result", result,
		"steps", len(m.Steps), "apiCalls", len(m.APICalls), "durationMs", took.Milliseconds())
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
	mode = in.Mode
	switch mode {
	case "":
		mode = modeSingle
	case modeSingle, modeReflect, modeMulti:
	default:
		return "", "mode must be single, reflect or multi"
	}
	return mode, ""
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

// acquirePermit waits for the one-review-at-a-time permit (REQ-03). On success
// it returns the release func; the caller defers it so the permit is handed
// back only after the review function has returned. When ctx ends first it
// returns a nil release with the cancelled/timeout code and writes an Info log.
func (s *Server) acquirePermit(ctx context.Context) (release func(), code, msg string) {
	s.queued.Add(1)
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
