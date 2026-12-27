package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"mrinspect/internal/evalfile"
	"mrinspect/internal/qualityeval"
)

// reasonNotStored is what the report gives for a run without a stored result.
const reasonNotStored = "the state file has no result"

// runScore writes the quality report of the results in a state file. It sends no
// review and leaves the state file as it is.
func runScore(ctx context.Context, args []string, stderr io.Writer) error {
	s, err := loadSetup("score", args, 2, stderr)
	if err != nil {
		return err
	}
	statePath, reportPath := s.args[0], s.args[1]
	if err := checkReportApart(statePath, reportPath); err != nil {
		return err
	}

	review := func(context.Context, qualityeval.Case, string) (qualityeval.ReviewOutcome, error) {
		return qualityeval.ReviewOutcome{Reason: reasonNotStored, Findings: []qualityeval.Finding{}}, nil
	}
	result, err := s.evaluate(ctx, review, statePath, s.cases, qualityeval.RunsPerCase)
	if err != nil {
		return err
	}
	report := qualityeval.BuildReport(qualityeval.ReportInput{
		Cases:  s.cases,
		Modes:  []string{multiMode},
		Runs:   qualityeval.RunsPerCase,
		Result: result,
		Header: qualityeval.ReportHeader(string(s.cfg.AIProvider), s.cfg.Providers[s.cfg.AIProvider].Model,
			qualityeval.SettingsFromConfig(s.cfg)),
		Now: time.Now(),
	})
	if err := os.MkdirAll(filepath.Dir(reportPath), 0o755); err != nil {
		return err
	}
	written, err := qualityeval.WriteReport(reportPath, report)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(stderr, "quality report written to %s (complete: %t)\n", written, report.Complete)
	if !report.Complete {
		return errors.New("the report is incomplete")
	}
	return nil
}

// checkReportApart wants a state file that exists, which Run would otherwise
// read as an empty one, and that writing the report cannot replace or remove.
func checkReportApart(statePath, reportPath string) error {
	state, err := os.Stat(statePath)
	if err != nil {
		return fmt.Errorf("state file: %w", err)
	}
	for _, complete := range []bool{true, false} {
		report, err := os.Stat(evalfile.ReportFilePath(reportPath, complete))
		if err == nil && os.SameFile(state, report) {
			return fmt.Errorf("the report %s would overwrite the state file", reportPath)
		}
	}
	return nil
}
