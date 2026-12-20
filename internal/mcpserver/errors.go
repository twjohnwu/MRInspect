package mcpserver

import "github.com/modelcontextprotocol/go-sdk/mcp"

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
)

// toolError builds a tool error result. msg must be written by this package:
// it never carries GitLab or AI provider response text.
func toolError(code, msg string) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		IsError: true,
		Content: []mcp.Content{&mcp.TextContent{Text: code + ": " + msg}},
	}
}

// classify maps a review failure to its tool error code and message. Stub: the
// classification arrives with T7 GREEN.
func classify(err error) (code string, msg string) {
	return codeInternalError, "the review failed"
}
