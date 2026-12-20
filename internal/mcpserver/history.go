package mcpserver

import (
	"context"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"mrinspect/internal/gitlab"
	"mrinspect/internal/reviewer"
)

// reviewHistory serves review_history (REQ-06): every trusted review note of
// the MR, newest first. It never builds or calls an AI provider and never takes
// the review permit.
func (s *Server) reviewHistory(ctx context.Context, in reviewHistoryInput) (*mcp.CallToolResult, reviewHistoryOutput, error) {
	if msg := checkMRRef(in.ProjectID, in.MRIID); msg != "" {
		return failure[reviewHistoryOutput](codeInvalidArgument, msg)
	}
	if !s.checkAllowed(in.ProjectID) {
		return failure[reviewHistoryOutput](codeProjectNotAllowed, msgProjectNotAllowed)
	}
	notes, errRes := s.trustedReviewNotes(ctx, in.ProjectID, strconv.Itoa(in.MRIID))
	if errRes != nil {
		return failure[reviewHistoryOutput](errRes.code, errRes.msg)
	}
	entries := make([]historyEntry, 0, len(notes))
	for _, n := range notes {
		entries = append(entries, newHistoryEntry(n))
	}
	return nil, reviewHistoryOutput{Entries: entries}, nil
}

// newHistoryEntry summarises one review note. An unreadable findings block is
// reported as no_structured_data without a log line (REQ-06 names no Warn).
func newHistoryEntry(n gitlab.Note) historyEntry {
	e := historyEntry{
		NoteID:         n.ID,
		CreatedAt:      stripLineControl(n.CreatedAt),
		UpdatedAt:      stripLineControl(n.UpdatedAt),
		State:          noteState(n.Body),
		FindingsStatus: statusNoStructuredData,
	}
	if payload, reason := decodeFindingsBlock(n.Body); reason == "" {
		count, partial := len(payload.Findings), payload.Partial
		e.FindingsStatus, e.FindingsCount, e.Partial = statusOK, &count, &partial
	}
	return e
}

// noteState parses line 2 of body, without a trailing \r, as an incremental
// state line; nil when it does not parse.
func noteState(body string) *historyState {
	lines := strings.SplitN(body, "\n", 3)
	if len(lines) < 2 {
		return nil
	}
	st, ok := reviewer.ParseState(strings.TrimSuffix(lines[1], "\r"))
	if !ok {
		return nil
	}
	return &historyState{
		SHA:   stripLineControl(st.SHA),
		Base:  stripLineControl(st.Base),
		Mode:  stripLineControl(string(st.Mode)),
		Round: st.Round,
	}
}
