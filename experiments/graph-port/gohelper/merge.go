package main

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"slices"

	"mrinspect/internal/lane"
	"mrinspect/internal/qualityeval"
)

// mergeStdin is the stdin of merge. Every field is required.
type mergeStdin struct {
	LaneOrder []string           `json:"lane_order"`
	Results   []mergeStdinResult `json:"results"`
}

// mergeStdinResult holds the findings of one lane that succeeded.
type mergeStdinResult struct {
	Lane     string         `json:"lane"`
	Findings []lane.Finding `json:"findings"`
}

// mergeStdout is the stdout of merge: the same findings, in the same order, as
// lane.Merge returns them and in the state file's form.
type mergeStdout struct {
	Merged   []lane.MergedFinding  `json:"merged"`
	Findings []qualityeval.Finding `json:"findings"`
}

// runMerge merges the findings of the lanes as the multi review does.
func runMerge(args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) != 0 {
		return errUsage
	}
	var in mergeStdin
	if err := readInput(stdin, &in); err != nil {
		return err
	}
	results, err := laneResults(in)
	if err != nil {
		return fmt.Errorf("%w: %w", errInput, err)
	}
	merged := lane.Merge(in.LaneOrder, results)
	return writeOutput(stdout, mergeStdout{Merged: merged, Findings: qualityeval.StateFindings(merged)})
}

// laneResults returns the results of in ordered by lane_order, so that the order
// they came in does not show in the merge. Each lane must be in lane_order and
// have at most one result.
func laneResults(in mergeStdin) ([]lane.LaneResult, error) {
	if in.LaneOrder == nil || in.Results == nil {
		return nil, errors.New(`"lane_order" and "results" are required`)
	}
	seen := map[string]bool{}
	results := make([]lane.LaneResult, 0, len(in.Results))
	for _, r := range in.Results {
		switch {
		case !slices.Contains(in.LaneOrder, r.Lane):
			return nil, fmt.Errorf("lane %q is not in lane_order", r.Lane)
		case seen[r.Lane]:
			return nil, fmt.Errorf("lane %q has two results", r.Lane)
		case r.Findings == nil:
			return nil, fmt.Errorf(`lane %q has no "findings"`, r.Lane)
		}
		seen[r.Lane] = true
		results = append(results, lane.LaneResult{LaneID: r.Lane, Findings: r.Findings})
	}
	slices.SortFunc(results, func(a, b lane.LaneResult) int {
		return cmp.Compare(slices.Index(in.LaneOrder, a.LaneID), slices.Index(in.LaneOrder, b.LaneID))
	})
	return results, nil
}
