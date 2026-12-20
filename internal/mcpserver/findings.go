package mcpserver

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"mrinspect/internal/gitlab"
	"mrinspect/internal/interfaces"
	"mrinspect/internal/reviewer"
)

// Sources and statuses of the list_findings output (REQ-05).
const (
	sourceMemory = "memory"
	sourceNote   = "note"

	statusOK               = "ok"
	statusNoReviewNote     = "no_review_note"
	statusNoStructuredData = "no_structured_data"
)

// listFindings serves list_findings: arguments are checked first (REQ-05), then
// the findings come from a stored review or, for project_id with mr_iid, from
// the latest review note on the MR.
func (s *Server) listFindings(ctx context.Context, in listFindingsInput) (*mcp.CallToolResult, listFindingsOutput, error) {
	if msg := checkListFindingsInput(in); msg != "" {
		return failure[listFindingsOutput](codeInvalidArgument, msg)
	}
	if in.ReviewID != "" {
		return s.listStoredFindings(in)
	}
	if !s.checkAllowed(in.ProjectID) {
		return failure[listFindingsOutput](codeProjectNotAllowed, msgProjectNotAllowed)
	}
	return s.listNoteFindings(ctx, in)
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

// listNoteFindings is the project_id with mr_iid source: the findings block of
// the latest bot-written review note. It never builds or calls an AI provider.
func (s *Server) listNoteFindings(ctx context.Context, in listFindingsInput) (*mcp.CallToolResult, listFindingsOutput, error) {
	notes, errRes := s.trustedReviewNotes(ctx, in.ProjectID, strconv.Itoa(in.MRIID))
	if errRes != nil {
		return failure[listFindingsOutput](errRes.code, errRes.msg)
	}
	if len(notes) == 0 {
		return nil, listFindingsOutput{Source: sourceNote, Status: statusNoReviewNote}, nil
	}
	note := notes[0] // newest: trustedReviewNotes sorts by ID descending
	payload, reason := decodeFindingsBlock(note.Body)
	if reason != "" {
		s.log.Warn("review note has no readable findings block",
			"reason", reason, "project_id", in.ProjectID, "mr_iid", in.MRIID, "note_id", note.ID)
		return nil, listFindingsOutput{Source: sourceNote, Status: statusNoStructuredData, NoteID: note.ID}, nil
	}
	out := findingsOutput(sourceNote, payload.Partial, payload.Findings, in)
	out.NoteID = note.ID
	return nil, out, nil
}

// noteFailure is the code and fixed message of a failed note read.
type noteFailure struct{ code, msg string }

// defaultNoteByteLimit is the note-read limit used when Deps.NoteByteLimit is
// zero: the 64 MiB production value (REQ-05).
const defaultNoteByteLimit int64 = 64 << 20

// trustedReviewNotes reads the notes of an MR with a per-call GitLab client (no
// AI provider) and returns every bot-written review note, largest ID first.
// It is the one place that decides which notes are review notes; list_findings
// takes the first, review_history lists all.
func (s *Server) trustedReviewNotes(ctx context.Context, projectID, mrIID string) ([]gitlab.Note, *noteFailure) {
	if s.deps.GitLabFor == nil {
		return nil, &noteFailure{codeInternalError, msgInternal}
	}
	cfg := forceMCPSettings(s.deps.Cfg, s.deps.Cfg.ReviewMode)
	gc := s.deps.GitLabFor(cfg, newCallLogger(s.deps, cfg))
	botIDs, err := s.botUserIDs(ctx, gc)
	if err != nil {
		return nil, newNoteFailure(ctx, err)
	}
	limit := s.deps.NoteByteLimit
	if limit == 0 {
		limit = defaultNoteByteLimit
	}
	notes, err := gc.ListNotesBounded(ctx, projectID, mrIID, limit)
	if err != nil {
		return nil, newNoteFailure(ctx, err)
	}
	return selectReviewNotes(notes, botIDs), nil
}

// newNoteFailure maps a failed GitLab read to classifyNotes's code and message.
func newNoteFailure(ctx context.Context, err error) *noteFailure {
	code, msg := classifyNotes(ctx, err)
	return &noteFailure{code, msg}
}

// botUserIDs returns the configured bot user IDs. With none configured the
// token owner is the bot (REQ-01: LoadConfig always fills the list in
// production, so the lookup only runs for a Server built without it). An ID
// that is not positive is never trusted.
func (s *Server) botUserIDs(ctx context.Context, gc interfaces.IGitLabClient) ([]int, error) {
	if len(s.deps.MCP.BotUserIDs) > 0 {
		return s.deps.MCP.BotUserIDs, nil
	}
	me, err := gc.CurrentUser(ctx)
	if err != nil || me.ID <= 0 {
		return nil, err
	}
	return []int{me.ID}, nil
}

// selectReviewNotes returns the notes written by one of botIDs whose first line
// is the review marker, sorted by ID descending whatever the list order.
func selectReviewNotes(notes []gitlab.Note, botIDs []int) []gitlab.Note {
	var out []gitlab.Note
	for _, n := range notes {
		if slices.Contains(botIDs, n.Author.ID) && hasReviewMarker(n.Body) {
			out = append(out, n)
		}
	}
	slices.SortFunc(out, func(a, b gitlab.Note) int { return b.ID - a.ID })
	return out
}

// hasReviewMarker reports whether the first line of body, without a trailing
// \r, is the review note marker.
func hasReviewMarker(body string) bool {
	first, _, _ := strings.Cut(body, "\n")
	return strings.TrimSuffix(first, "\r") == reviewer.ReviewNoteMarker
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
