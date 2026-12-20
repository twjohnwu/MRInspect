package mcpserver

import (
	"context"
	"strconv"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"mrinspect/internal/reviewer"
)

// Valid review_mr modes; modeSingle is the default.
const (
	modeSingle  = "single"
	modeReflect = "reflect"
	modeMulti   = "multi"
)

// reviewMR serves review_mr (REQ-03): it reviews one MR without writing to
// GitLab and keeps the result in the review store. Error classification
// arrives with T7; every failure is internal_error for now.
func (s *Server) reviewMR(ctx context.Context, in reviewMRInput) (*mcp.CallToolResult, reviewMROutput, error) {
	mode, msg := s.checkReviewMRInput(in)
	if msg != "" {
		return failure[reviewMROutput](codeInvalidArgument, msg)
	}
	r, err := newCallReviewer(s.deps, in.ProjectID, strconv.Itoa(in.MRIID), mode)
	if err != nil {
		return failure[reviewMROutput](codeInternalError, "the review could not be set up")
	}
	outcome, err := r.ReviewWithoutPosting(ctx, mode)
	if err != nil {
		return failure[reviewMROutput](codeInternalError, "the review failed")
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
