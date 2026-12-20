package mcpserver

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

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

// maxReviewTextBytes is the largest review text review_mr returns.
const maxReviewTextBytes = 900000

// reviewMR serves review_mr (REQ-03): it reviews one MR without writing to
// GitLab and keeps the result in the review store.
func (s *Server) reviewMR(ctx context.Context, in reviewMRInput) (*mcp.CallToolResult, reviewMROutput, error) {
	mode, msg := s.checkReviewMRInput(in)
	if msg != "" {
		return failure[reviewMROutput](codeInvalidArgument, msg)
	}
	release, code, msg := s.acquirePermit(ctx)
	if release == nil {
		return failure[reviewMROutput](code, msg)
	}
	defer release()
	r, err := newCallReviewer(s.deps, in.ProjectID, strconv.Itoa(in.MRIID), mode)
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
	outcome, err := r.ReviewWithoutPosting(reviewCtx, mode)

	// A finished call wins over whatever the review returned, even a success.
	if code, msg, done := contextFailure(ctx, reviewCtx); done {
		s.log.Error("review_mr failed", "code", code, "stage", stageOf(err))
		return failure[reviewMROutput](code, msg)
	}
	if err != nil {
		code, msg := classify(err)
		s.log.Error("review_mr failed", "code", code, "stage", stageOf(err), "error", err.Error())
		return failure[reviewMROutput](code, msg)
	}
	if len(outcome.ReviewText) > maxReviewTextBytes {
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

// stageOf names the review stage a failure came from, for the log.
func stageOf(err error) string {
	var re *reviewer.ReviewError
	if errors.As(err, &re) {
		return string(re.Stage)
	}
	return "review"
}

// checkReviewMRInput applies the REQ-03 input rules. It returns the effective
// mode, or the invalid_argument message.
func (s *Server) checkReviewMRInput(in reviewMRInput) (mode, msg string) {
	if msg := checkMRRef(in.ProjectID, in.MRIID); msg != "" {
		return "", msg
	}
	mode = in.Mode
	switch mode {
	case "":
		mode = modeSingle
	case modeSingle, modeReflect:
	case modeMulti:
		if s.deps.MCP.ProjectID == "" || in.ProjectID != s.deps.MCP.ProjectID {
			return "", "mode multi is only available for the startup project"
		}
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
