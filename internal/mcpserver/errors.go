package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"mrinspect/internal/diffbudget"
	"mrinspect/internal/gitlab"
	"mrinspect/internal/reviewer"
	"mrinspect/internal/validator"
)

// Tool error codes. A tool error's text is "<code>: <message>".
const (
	codeInvalidArgument   = "invalid_argument"
	codeProjectNotAllowed = "project_not_allowed"
	codeReviewNotFound    = "review_not_found"
	codeCancelled         = "cancelled"
	codeTimeout           = "timeout"
	codeNotFound          = "not_found"
	codeForbidden         = "forbidden"
	codeGitLabError       = "gitlab_error"
	codeInvalidMR         = "invalid_mr"
	codeDiffRejected      = "diff_rejected"
	codeReviewFailed      = "review_failed"
	codeInternalError     = "internal_error"
	codeBusy              = "busy"
	codeTooLarge          = "too_large"
)

// toolError builds a tool error result. msg must be written by this package:
// it never carries GitLab or AI provider response text.
func toolError(code, msg string) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		IsError: true,
		Content: []mcp.Content{&mcp.TextContent{Text: code + ": " + msg}},
	}
}

// Fixed messages, one per cause. They never carry upstream text, URLs, tokens,
// diff or reply content; only the HTTP status number and the validator rule
// class (fixed vocabulary) may be named.
const (
	msgProjectNotAllowed = "the project is not in the allowed project list"
	msgCancelled         = "the call was cancelled"
	msgTimeout           = "the review did not finish within the time limit"
	msgNotFound          = "GitLab returned 404: the project or merge request was not found"
	msgForbidden         = "GitLab refused access to the project or merge request"
	msgGitLabError       = "GitLab could not be reached or returned an unusable response"
	msgInvalidMR         = "the merge request data did not pass validation"
	msgDiffRejected      = "the diff did not pass validation"
	msgDiffNoFit         = "the diff does not fit the prompt budget even after dropping files"
	msgReviewFailed      = "the AI review could not be produced"
	msgReviewTooLarge    = "the review text exceeds the size limit"
	msgInternal          = "the review failed"
	msgBusy              = "another review is running and the wait queue is full"
	msgTooLarge          = "the merge request data exceeds the size limit"
)

// contextFailure reports the cancelled or timeout code when the call is over.
// parent is the caller's context, derived is the review's own time-limited one;
// the parent is checked first so a client cancellation is never read as our
// deadline. ok is false while neither has ended.
func contextFailure(parent, derived context.Context) (code, msg string, ok bool) {
	switch {
	case errors.Is(parent.Err(), context.Canceled):
		return codeCancelled, msgCancelled, true
	case errors.Is(parent.Err(), context.DeadlineExceeded), errors.Is(derived.Err(), context.DeadlineExceeded):
		return codeTimeout, msgTimeout, true
	case derived.Err() != nil:
		return codeCancelled, msgCancelled, true
	}
	return "", "", false
}

// statusFailure maps a GitLab HTTP status error to its code.
func statusFailure(se gitlab.StatusError) (code, msg string) {
	switch se.Status {
	case http.StatusNotFound:
		return codeNotFound, msgNotFound
	case http.StatusUnauthorized, http.StatusForbidden:
		return codeForbidden, msgForbidden
	}
	return codeGitLabError, fmt.Sprintf("GitLab returned HTTP status %d", se.Status)
}

// classify maps a review failure to its tool error code and message
// (design-be "classify" steps 2-7; step 1, the context, is contextFailure).
func classify(err error) (code, msg string) {
	var se gitlab.StatusError
	var re gitlab.RequestError
	var ve *validator.ValidationError
	if errors.As(err, &se) {
		return statusFailure(se)
	}
	if errors.Is(err, gitlab.ErrResponseTooLarge) {
		return codeTooLarge, msgTooLarge
	}
	if errors.As(err, &re) || errors.Is(err, gitlab.ErrNotesTooLarge) {
		return codeGitLabError, msgGitLabError
	}
	// Validation codes outside this table fall through to the later steps.
	if errors.As(err, &ve) {
		switch ve.Code {
		case "INVALID_MR":
			return codeInvalidMR, msgInvalidMR
		case "EMPTY_DIFF", "DIFF_TOO_LARGE", "TOO_MANY_FILES", "NO_SUPPORTED_FILES":
			return codeDiffRejected, msgDiffRejected + " (" + ve.Code + ")"
		}
	}
	if errors.Is(err, diffbudget.ErrCannotFit) {
		return codeDiffRejected, msgDiffNoFit
	}
	if errors.Is(err, reviewer.ErrGenerateFailed) {
		return codeReviewFailed, msgReviewFailed
	}
	return codeInternalError, msgInternal
}

// classifyNotes maps a failed note listing (list_findings, review_history):
// the context, then the GitLab status, and everything else is gitlab_error.
func classifyNotes(parent context.Context, err error) (code, msg string) {
	if code, msg, ok := contextFailure(parent, parent); ok {
		return code, msg
	}
	var se gitlab.StatusError
	if errors.As(err, &se) {
		return statusFailure(se)
	}
	return codeGitLabError, msgGitLabError
}
