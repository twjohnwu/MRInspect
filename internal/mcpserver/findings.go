package mcpserver

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"mrinspect/internal/reviewer"
)

// Sources and statuses of the list_findings output (REQ-05).
const (
	sourceMemory = "memory"

	statusOK               = "ok"
	statusNoStructuredData = "no_structured_data"
)

// listFindings serves list_findings: arguments are checked first (REQ-05), then
// the findings come from a stored review or, for project_id with mr_iid, from
// the latest review note on the MR.
func (s *Server) listFindings(_ context.Context, in listFindingsInput) (*mcp.CallToolResult, listFindingsOutput, error) {
	if msg := checkListFindingsInput(in); msg != "" {
		return failure[listFindingsOutput](codeInvalidArgument, msg)
	}
	if in.ReviewID != "" {
		return s.listStoredFindings(in)
	}
	return s.listNoteFindings(in)
}

// failure is a tool error result with a zero output.
func failure[Out any](code, msg string) (*mcp.CallToolResult, Out, error) {
	var zero Out
	return toolError(code, msg), zero, nil
}

// checkListFindingsInput returns the invalid_argument message for in, or "".
// It runs before any allowlist check and before any lookup.
func checkListFindingsInput(in listFindingsInput) string {
	hasMR := in.ProjectID != "" || in.MRIID != 0
	switch {
	case in.ReviewID != "" && hasMR:
		return "give either review_id or project_id with mr_iid, not both"
	case in.ReviewID == "" && !hasMR:
		return "give either review_id or project_id with mr_iid"
	case in.ReviewID == "" && (in.ProjectID == "" || in.MRIID == 0):
		return "project_id and mr_iid must be given together"
	}
	switch in.Severity {
	case "", "high", "medium", "low":
	default:
		return "severity must be high, medium or low"
	}
	if in.ReviewID == "" {
		return checkMRRef(in.ProjectID, in.MRIID)
	}
	return ""
}

// checkMRRef returns the invalid_argument message for a project_id and mr_iid
// that break the REQ-03 rules, or "".
func checkMRRef(projectID string, mrIID int) string {
	if projectID == "" {
		return "project_id must not be empty"
	}
	for _, c := range projectID {
		if c < '0' || c > '9' {
			return "project_id must contain only ASCII digits"
		}
	}
	if mrIID <= 0 {
		return "mr_iid must be a positive integer"
	}
	return ""
}

// listStoredFindings answers from a review_mr result held in memory.
func (s *Server) listStoredFindings(in listFindingsInput) (*mcp.CallToolResult, listFindingsOutput, error) {
	r, ok := s.store.Get(in.ReviewID)
	if !ok {
		return failure[listFindingsOutput](codeReviewNotFound, "no review is held under that review_id")
	}
	if !r.Findings.Available {
		return nil, listFindingsOutput{Source: sourceMemory, Status: statusNoStructuredData}, nil
	}
	return nil, findingsOutput(sourceMemory, r.Findings.Partial, reviewer.BlockFindings(r.Findings), in), nil
}

// listNoteFindings is the project_id with mr_iid source. T10 implements it.
func (s *Server) listNoteFindings(listFindingsInput) (*mcp.CallToolResult, listFindingsOutput, error) {
	return notImplemented[listFindingsOutput]()
}

// findingsOutput builds the status-ok output: total_count counts all findings,
// items only those that pass the severity and file filters of in.
func findingsOutput(source string, partial bool, all []reviewer.BlockFinding, in listFindingsInput) listFindingsOutput {
	total := len(all)
	items := make([]reviewer.BlockFinding, 0, total)
	for _, f := range toItems(all) {
		if (in.Severity == "" || f.Severity == in.Severity) && (in.File == "" || f.File == in.File) {
			items = append(items, f)
		}
	}
	return listFindingsOutput{Source: source, Status: statusOK, Partial: &partial, TotalCount: &total, Items: items}
}
