package qualityeval

import (
	"context"
	"fmt"

	"mrinspect/internal/gitlab"
	"mrinspect/internal/interfaces"
)

// The merge request fields that do not come from the case. They reach the
// prompt, so they are the same for every case.
const (
	reviewProjectID    = "1"
	reviewMRIID        = 1
	reviewBotUserID    = 1
	reviewAuthorID     = 2
	reviewAuthor       = "quality-eval"
	reviewSourceBranch = "quality-eval-change"
	reviewTargetBranch = "main"
	reviewHeadSHA      = "1111111111111111111111111111111111111111"
	reviewBaseSHA      = "2222222222222222222222222222222222222222"
)

// caseGitLab answers the two reads a review makes from one case. Every method
// is written out, so a call the eval does not expect is an error, not a panic.
type caseGitLab struct {
	c Case
}

var _ interfaces.IGitLabClient = caseGitLab{}

func (g caseGitLab) GetMergeRequest(context.Context, string, string) (gitlab.MergeRequest, error) {
	return gitlab.MergeRequest{
		ID:           reviewMRIID,
		IID:          reviewMRIID,
		Title:        g.c.Title,
		Description:  g.c.Description,
		SourceBranch: reviewSourceBranch,
		TargetBranch: reviewTargetBranch,
		Author:       gitlab.Author{ID: reviewAuthorID, Name: reviewAuthor, Username: reviewAuthor},
		SHA:          reviewHeadSHA,
		DiffRefs:     gitlab.DiffRefs{BaseSHA: reviewBaseSHA},
	}, nil
}

func (g caseGitLab) GetMRChanges(context.Context, string, string) (gitlab.MRChangesResponse, error) {
	return gitlab.MRChangesResponse{Changes: Changes(g.c.Files), SHA: reviewHeadSHA}, nil
}

// HealthCheck has no error to return; false is its failure.
func (caseGitLab) HealthCheck(context.Context) bool { return false }

func (caseGitLab) CurrentUser(context.Context) (gitlab.Author, error) {
	return gitlab.Author{}, errNoGitLab("CurrentUser")
}

func (caseGitLab) GetMergeBase(context.Context, string, string, string) (string, error) {
	return "", errNoGitLab("GetMergeBase")
}

func (caseGitLab) Compare(context.Context, string, string, string) (gitlab.CompareResponse, error) {
	return gitlab.CompareResponse{}, errNoGitLab("Compare")
}

func (caseGitLab) ListNotes(context.Context, string, string) ([]gitlab.Note, error) {
	return nil, errNoGitLab("ListNotes")
}

func (caseGitLab) ListNotesBounded(context.Context, string, string, int64) ([]gitlab.Note, error) {
	return nil, errNoGitLab("ListNotesBounded")
}

func (caseGitLab) PostNote(context.Context, string, string, string) (gitlab.Note, error) {
	return gitlab.Note{}, errNoGitLab("PostNote")
}

func (caseGitLab) UpdateNote(context.Context, string, string, int, string) (gitlab.Note, error) {
	return gitlab.Note{}, errNoGitLab("UpdateNote")
}

// errNoGitLab reports a GitLab call the case set cannot answer.
func errNoGitLab(method string) error {
	return fmt.Errorf("qualityeval: no GitLab here: %s is not available", method)
}
