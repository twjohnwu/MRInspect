package reviewer

import "context"

// ReviewStage names the step of ReviewWithoutPosting that failed.
type ReviewStage string

// Stages of ReviewWithoutPosting.
const (
	StageMR       ReviewStage = "mr"
	StageDiff     ReviewStage = "diff"
	StageGenerate ReviewStage = "generate"
)

// ReviewError wraps a failure of ReviewWithoutPosting with the stage it came from.
type ReviewError struct {
	Stage ReviewStage
	Err   error
}

func (e *ReviewError) Error() string { return string(e.Stage) + ": " + e.Err.Error() }

func (e *ReviewError) Unwrap() error { return e.Err }

// ReviewOutcome is the result of a review that was not posted to GitLab.
type ReviewOutcome struct {
	ReviewText string
	Findings   FindingsResult
	HeadSHA    string
}

// ReviewWithoutPosting runs the fetch, reduce-and-validate and generate steps
// of Run for the reviewer's MR and returns the review text and findings. It
// never writes to GitLab and reads neither prior notes nor incremental state.
func (r *MRInspectReviewer) ReviewWithoutPosting(ctx context.Context, mode string) (ReviewOutcome, error) {
	mr, err := r.fetchMRDetails(ctx)
	if err != nil {
		return ReviewOutcome{}, &ReviewError{Stage: StageMR, Err: err}
	}
	fetched, err := r.fetchDiff(ctx)
	if err != nil {
		return ReviewOutcome{}, &ReviewError{Stage: StageDiff, Err: err}
	}
	content, footer, status, err := r.generateReviewForExplicitModeWithStatus(ctx, EvalMode(mode), fetched.diff, fetched.changes, mr)
	if err != nil {
		return ReviewOutcome{}, &ReviewError{Stage: StageGenerate, Err: err}
	}
	postFooter := r.ragFooterWithAggregation(fetched.annotate(footer))
	return ReviewOutcome{
		ReviewText: r.sanitizedContent(content, postFooter),
		Findings:   status.findings,
		HeadSHA:    mr.SHA,
	}, nil
}
