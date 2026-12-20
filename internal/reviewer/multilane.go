package reviewer

import (
	"context"
	"errors"
	"fmt"

	"mrinspect/internal/gitlab"
	"mrinspect/internal/lane"
	"mrinspect/internal/lane/hunk"
	"mrinspect/internal/rag"
)

func (r *MRInspectReviewer) generateMultiReview(ctx context.Context, codeDiff string, changes []gitlab.Change, mr gitlab.MergeRequest) (string, footerAggregation, *lane.FanoutResult, FindingsResult, error) {
	loadedProject, err := r.loadServiceProject()
	if errors.Is(err, errProjectsUnavailable) {
		// Single mode already runs without a projects directory, so multi mode
		// degrades to it. The reason is fixed text; nothing names the directory.
		r.log.Warn("projects directory not available; lanes configuration could not be loaded", "error", err.Error())
		content, footer, findings, err := r.generateSingleDegradation(ctx, codeDiff, mr, "lanes configuration could not be loaded")
		return content, footer, nil, findings, err
	}
	if err != nil {
		return "", footerAggregation{}, nil, FindingsResult{}, fmt.Errorf("multi-lane project load failed: %w", err)
	}

	registry, err := lane.LoadWithProjectsDir(r.multi.RepoRoot, r.multi.ProjectsDir, loadedProject.SystemDirectory)
	if err != nil || len(registry.Lanes) == 0 {
		reason := "lanes configuration missing"
		if err != nil {
			// The load error can quote file bytes and paths, so the rendered reason is
			// fixed text and the detail goes to the log.
			reason = "lanes configuration could not be loaded"
			r.log.Warn("lanes configuration could not be loaded", "error", err.Error())
		}
		// A/S-64 forbids silently replacing a failed prompt composition with a
		// legacy template. This is a separate, named configuration-level fallback.
		content, footer, findings, err := r.generateSingleDegradation(ctx, codeDiff, mr, reason)
		return content, footer, nil, findings, err
	}
	if !hasEnabledLane(registry.Lanes) {
		content, footer, findings, err := r.generateSingleDegradation(ctx, codeDiff, mr, "no runnable lane; degraded to single review mode")
		return content, footer, nil, findings, err
	}

	r.retrieveReviewRAG(ctx, codeDiff)

	input := lane.FanoutInput{
		Lanes:                   registry.Lanes,
		Terms:                   lane.Terms(changes),
		ResourceRegistry:        r.multi.ResourceRegistry,
		Retriever:               r.multi.Retriever,
		FullLoader:              r.multi.FullLoader,
		Project:                 loadedProject,
		Diff:                    codeDiff,
		MergeRequest:            mr,
		Provider:                r.ai,
		Attempts:                r.cfg.Validation.AIRetryAttempts,
		GlobalModel:             r.cfg.Providers[r.cfg.AIProvider].Model,
		ModelLimits:             r.multi.ModelLimits,
		NormativeEvictionPolicy: r.cfg.RAGOnNormativeEviction,
		Concurrency:             r.cfg.LaneConcurrency,
		ConcurrencySet:          r.cfg.LaneConcurrencySet,
		Logger:                  r.log,
	}
	if r.cfg.Enrichment.Enabled {
		input.Enrichment = r.enrich
	}
	fanout := r.multi.Fanout
	if fanout == nil {
		fanout = lane.Fanout
	}
	result, err := fanout(ctx, input)
	if err != nil {
		return "", footerAggregation{}, nil, FindingsResult{}, fmt.Errorf("multi-lane fan-out failed: %w", err)
	}
	r.logMultiLanePromptBreakdowns(result.LaneResults)

	renderInput, selectorDegraded := r.multiRenderInputWithDegradations(registry.Lanes, result, changes)
	footer := aggregateLaneFooter(result.LaneResults)
	footer = mergeLaneDegradations(footer, result.LaneResults, selectorDegraded)
	footer.laneFailures = len(result.Failures)
	// Capture the merged findings before the eviction branch clears them for
	// rendering. A nil merge result becomes a non-nil empty slice.
	findings := FindingsResult{
		Findings:  renderInput.Findings,
		Available: len(result.LaneResults) > 0,
		Partial:   len(result.Failures) > 0,
	}
	if findings.Findings == nil {
		findings.Findings = []lane.MergedFinding{}
	}
	if r.cfg.RAGOnNormativeEviction == "fail" {
		if failure, ok := normativeEvictionFailure(result.Failures); ok {
			renderInput.Findings = nil
			renderInput.FailedLanes = []lane.LaneFailure{failure}
			return lane.Render(renderInput), footer, &result, FindingsResult{}, nil
		}
	}

	return lane.Render(renderInput), footer, &result, findings, nil
}

func (r *MRInspectReviewer) generateSingleDegradation(ctx context.Context, codeDiff string, mr gitlab.MergeRequest, reason string) (string, footerAggregation, FindingsResult, error) {
	content, findings, err := r.generateReviewWithFindings(ctx, codeDiff, mr)
	if err != nil {
		r.logFindingsUnavailable(findings)
		return "", footerAggregation{}, findings, err
	}
	if r.cfg.SelfReflection {
		content, findings, _, _ = r.selfReflectWithFindings(ctx, content, findings)
	}
	r.logFindingsUnavailable(findings)
	return content + "\n\n> MRInspect degradation: " + reason, footerAggregation{degradedToSingle: true, enrichmentDegraded: r.enrichDegraded}, findings, nil
}

func hasEnabledLane(lanes []lane.Lane) bool {
	for _, declaration := range lanes {
		if declaration.Enabled {
			return true
		}
	}
	return false
}

func normativeEvictionFailure(failures []lane.LaneFailure) (lane.LaneFailure, bool) {
	for _, failure := range failures {
		if failure.NormativeEvicted {
			return failure, true
		}
	}
	return lane.LaneFailure{}, false
}

func (r *MRInspectReviewer) multiRenderInputWithDegradations(declarations []lane.Lane, result lane.FanoutResult, changes []gitlab.Change) (lane.RenderInput, []namedLaneDegradation) {
	laneOrder := make([]string, 0, len(declarations))
	renderLanes := make([]lane.RenderLane, 0, len(declarations))
	var selectorDegraded []namedLaneDegradation
	for _, declaration := range declarations {
		laneOrder = append(laneOrder, declaration.ID)
		sets, unknown := r.multi.ResourceRegistry.Resolve(declaration.Resources.Sets, declaration.Resources.Tags)
		setNames := make([]string, 0, len(sets))
		for _, set := range sets {
			setNames = append(setNames, set.Name)
		}
		for range unknown {
			selectorDegraded = append(selectorDegraded, namedLaneDegradation{
				laneID:  declaration.ID,
				message: lane.UnknownSelectorDegraded,
			})
		}
		renderLanes = append(renderLanes, lane.RenderLane{Declaration: declaration, ResolvedResourceSets: setNames})
	}

	receivedChunks := make(map[string][]rag.Chunk, len(result.LaneResults))
	resourceDegradations := make(map[string][]string, len(result.LaneResults))
	for _, laneResult := range result.LaneResults {
		receivedChunks[laneResult.LaneID] = laneResult.Chunks
		resourceDegradations[laneResult.LaneID] = laneResult.Degraded
	}

	return lane.RenderInput{
		Findings:             lane.Merge(laneOrder, result.LaneResults),
		Lanes:                renderLanes,
		FailedLanes:          result.Failures,
		ReceivedChunks:       receivedChunks,
		ResourceDegradations: resourceDegradations,
		Changes:              changes,
		ChangedLines:         hunk.Build(changes),
	}, selectorDegraded
}
