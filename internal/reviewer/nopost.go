package reviewer

import "context"

// ReviewStage names the step of ReviewWithoutPosting that failed.
type ReviewStage string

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

// ReviewWithoutPosting is a stub until T6 GREEN lands.
func (r *MRInspectReviewer) ReviewWithoutPosting(ctx context.Context, mode string) (ReviewOutcome, error) {
	return ReviewOutcome{}, nil
}
