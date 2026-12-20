package reviewer

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"mrinspect/internal/ai"
	"mrinspect/internal/config"
	"mrinspect/internal/diff"
	"mrinspect/internal/diffbudget"
	"mrinspect/internal/enrich"
	"mrinspect/internal/gitlab"
	"mrinspect/internal/interfaces"
	"mrinspect/internal/lane"
	"mrinspect/internal/logger"
	"mrinspect/internal/project"
	"mrinspect/internal/prompt"
	"mrinspect/internal/rag"
	"mrinspect/internal/rag/resources"
)

// ErrGenerateFailed marks a review whose every generation attempt failed.
var ErrGenerateFailed = errors.New("reviewer: all generation attempts failed")

// generateFailedError is the "all attempts failed" error. Its text is just the
// message. It matches ErrGenerateFailed through Is and unwraps to the last
// attempt's error, so callers that walk the chain with errors.Unwrap still
// reach the underlying cause.
type generateFailedError struct {
	msg   string
	cause error
}

func (e generateFailedError) Error() string { return e.msg }

func (e generateFailedError) Unwrap() error { return e.cause }

func (e generateFailedError) Is(target error) bool { return target == ErrGenerateFailed }

// ReviewNoteMarker identifies review notes owned by MRInspect.
const ReviewNoteMarker = "<!-- mrinspect:review -->"

// ReviewRAGState is the reviewer-facing RAG result and footer provenance.
type ReviewRAGState struct {
	StorePresent         bool
	Store                rag.StoreResolution
	ResourcesSHA256      string
	PackageVersionPinned bool
	Chunks               []rag.Chunk
	SkippedFiles         int
	Degraded             []string
	Composition          prompt.ComposeResult
}

type fetchedDiff struct {
	diff    string
	changes []gitlab.Change
	dropped []diffbudget.DroppedFile
	// unavailable lists GitLab-truncated files excluded from review; kept apart
	// from dropped, which is size-budget only.
	unavailable []diffbudget.DroppedFile

	// Facts for the incremental clean-run check (REQ-06); read only when an
	// incremental plan exists.
	sourceSHA       string
	changesSHA      string
	changesOverflow bool
	changesErr      error
	// allChanges is the full GetMRChanges list of a full run, before any size
	// budget drop; changes holds only the kept files.
	allChanges []gitlab.Change
}

// RAGReviewPath supplies retrieval data to the review path. Its API has no indexing
// operation, so the reviewer cannot request store construction through this seam.
type RAGReviewPath interface {
	RetrieveForReview(ctx context.Context, diff string) (ReviewRAGState, error)
}

// RAGIndexer is an explicit tripwire for tests proving the review path does not index.
type RAGIndexer interface {
	Index(ctx context.Context) error
}

// MultiLaneReviewPath is the injectable wiring required by the multi-lane review path.
type MultiLaneReviewPath struct {
	RepoRoot         string
	ProjectsDir      string
	ResourceRegistry resources.Registry
	Retriever        rag.Retriever
	FullLoader       rag.FullLoader
	ModelLimits      map[string]int
	Fanout           func(context.Context, lane.FanoutInput) (lane.FanoutResult, error)
}

type footerAggregation struct {
	additionalDegraded int
	laneEvictions      []string
	droppedFiles       []string
	unavailableFiles   []string
	degradedToSingle   bool
	laneFailures       int
	enrichmentDegraded []string
}

type namedLaneDegradation struct {
	laneID  string
	message string
}

type generationStatus struct {
	reflectApplied bool
	reflectChanged bool
	multiFanout    *lane.FanoutResult
	findings       FindingsResult
}

// MRInspectReviewer orchestrates the full code review pipeline.
type MRInspectReviewer struct {
	cfg        config.Config
	gitlab     interfaces.IGitLabClient
	ai         ai.Provider
	diff       interfaces.IDiffFetcher
	projects   interfaces.IProjectLoader
	prompt     interfaces.IPromptComposer
	validator  interfaces.IReviewValidator
	errHandler interfaces.IErrorHandler
	log        *logger.Logger

	projectID string
	mrIID     string

	// rag keeps the review-only retrieval dependency and the result used in the note footer.
	rag struct {
		ReviewPath RAGReviewPath
		Indexer    RAGIndexer
		State      ReviewRAGState
	}
	multi MultiLaneReviewPath

	// enrich is the optional tool-calling executor for the enrichment round
	// (REQ-04). A nil executor preserves the default review behavior even
	// when Enrichment.Enabled is set.
	enrich *enrich.Executor

	// enrichDegraded carries the deduped enrichment degradation codes from
	// the most recent generateReview call's successful attempt, so
	// generateReviewForExplicitModeWithStatus can fold them into that
	// call's footerAggregation without changing generateReview's return
	// signature (reviewer_test.go binds it to exactly two return values).
	// generateReview resets it on every call; callers must read it
	// immediately after generateReview returns.
	enrichDegraded []string
}

func New(
	cfg config.Config,
	gc interfaces.IGitLabClient,
	provider ai.Provider,
	df interfaces.IDiffFetcher,
	pl interfaces.IProjectLoader,
	pc interfaces.IPromptComposer,
	v interfaces.IReviewValidator,
	eh interfaces.IErrorHandler,
	log *logger.Logger,
) *MRInspectReviewer {
	return &MRInspectReviewer{
		cfg:        cfg,
		gitlab:     gc,
		ai:         provider,
		diff:       df,
		projects:   pl,
		prompt:     pc,
		validator:  v,
		errHandler: eh,
		log:        log,
		projectID:  v.GetProjectID(),
		mrIID:      v.GetMRIID(),
	}
}

// SetRAGReviewPath installs the optional, review-only RAG retrieval path.
// A nil path disables retrieval, preserving the default review behavior.
func (r *MRInspectReviewer) SetRAGReviewPath(path RAGReviewPath) {
	if r != nil {
		r.rag.ReviewPath = path
	}
}

// SetMultiLaneReviewPath installs multi-lane dependencies.
func (r *MRInspectReviewer) SetMultiLaneReviewPath(path MultiLaneReviewPath) {
	if r != nil {
		r.multi = path
	}
}

// SetEnrichment installs the tool-calling executor used by the enrichment
// round (REQ-04). A nil executor disables enrichment even when
// Enrichment.Enabled is set, preserving the default review behavior.
func (r *MRInspectReviewer) SetEnrichment(exec *enrich.Executor) {
	if r != nil {
		r.enrich = exec
	}
}

// Run executes the full review pipeline. It always returns; the process exits 0
// so it never blocks the GitLab pipeline (allow_failure: true semantics).
func (r *MRInspectReviewer) Run(ctx context.Context) {
	r.log.StartReview(0, 0)
	r.log.Info("MRInspect starting", "provider", r.cfg.AIProvider, "crossRepo", r.cfg.CrossRepo.Enabled)

	var finalErr error
	var stage string

	defer func() {
		summary := r.log.CompleteReview(finalErr == nil, finalErr)
		r.log.Info("MRInspect completed",
			"success", finalErr == nil,
			"duration", summary.TotalDuration,
			"apiCalls", summary.APICalls.Total,
		)
		if err := r.log.SaveMetrics(); err != nil {
			r.log.Warn("failed to save metrics", "error", err)
		}
	}()

	stage = "validateSystem"
	if err := r.validateSystem(ctx); err != nil {
		finalErr = err
		r.postErrorComment(ctx, err, stage)
		return
	}

	stage = "fetchMRDetails"
	mr, err := r.fetchMRDetails(ctx)
	if err != nil {
		finalErr = err
		r.postErrorComment(ctx, err, stage)
		return
	}

	var plan *incrementalRun
	if r.cfg.Incremental.Enabled {
		plan = r.planIncremental(ctx, mr, r.projectID)
		if plan.decision.Skip {
			r.log.Info("incremental: head unchanged, skipping review", "head", shortSHA(plan.head))
			return
		}
	}

	stage = "fetchDiff"
	fetched, ok := r.fetchUpdateDiff(ctx, plan)
	if !ok {
		fetched, err = r.fetchDiff(ctx)
		if err != nil {
			finalErr = err
			r.postErrorComment(ctx, err, stage)
			return
		}
	}

	stage = "generateReview"
	reviewContent, footer, status, err := r.generateReviewForMode(ctx, fetched.diff, fetched.changes, mr)
	if err != nil {
		finalErr = err
		r.postErrorComment(ctx, err, stage)
		return
	}
	footer = fetched.annotate(footer)

	postFooter := r.ragFooterWithAggregation(footer)
	if plan != nil {
		plan.assessRun(r, fetched, footer)
		err = r.postIncrementalNote(ctx, plan, reviewContent, postFooter, status.findings)
	} else {
		err = r.postReviewWithFindings(ctx, reviewContent, postFooter, status.findings)
	}
	if err != nil {
		finalErr = err
		r.log.Error("failed to post review", "error", err)
		return
	}

	r.log.Info("review posted successfully", "mr", r.mrIID, "project", r.projectID)
}

// annotate records the files the diff fetch dropped or could not obtain on
// footer, so the review footer discloses them.
func (f fetchedDiff) annotate(footer footerAggregation) footerAggregation {
	footer.droppedFiles = dropPaths(f.dropped)
	footer.unavailableFiles = dropPaths(f.unavailable)
	return footer
}

func (r *MRInspectReviewer) generateReviewForMode(ctx context.Context, codeDiff string, changes []gitlab.Change, mr gitlab.MergeRequest) (string, footerAggregation, generationStatus, error) {
	mode := EvalModeSingle
	if r.cfg.SelfReflection {
		mode = EvalModeReflect
	}
	if r.cfg.ReviewMode == "multi" {
		mode = EvalModeMulti
	}
	return r.generateReviewForExplicitModeWithStatus(ctx, mode, codeDiff, changes, mr)
}

// generateReviewForExplicitMode is the shared generation seam used by both
// production and offline evaluation. Callers decide the mode; this helper does
// not read process-global mode configuration.
func (r *MRInspectReviewer) generateReviewForExplicitMode(ctx context.Context, mode EvalMode, codeDiff string, changes []gitlab.Change, mr gitlab.MergeRequest) (string, footerAggregation, error) {
	content, footer, _, err := r.generateReviewForExplicitModeWithStatus(ctx, mode, codeDiff, changes, mr)
	return content, footer, err
}

func (r *MRInspectReviewer) generateReviewForExplicitModeWithStatus(ctx context.Context, mode EvalMode, codeDiff string, changes []gitlab.Change, mr gitlab.MergeRequest) (string, footerAggregation, generationStatus, error) {
	switch mode {
	case EvalModeSingle:
		content, findings, err := r.generateReviewWithFindings(ctx, codeDiff, mr)
		r.logFindingsUnavailable(findings)
		return content, footerAggregation{enrichmentDegraded: r.enrichDegraded}, generationStatus{findings: findings}, err
	case EvalModeReflect:
		content, findings, err := r.generateReviewWithFindings(ctx, codeDiff, mr)
		footer := footerAggregation{enrichmentDegraded: r.enrichDegraded}
		reflectApplied := false
		reflectChanged := false
		if err == nil {
			content, findings, reflectApplied, reflectChanged = r.selfReflectWithFindings(ctx, content, findings)
		}
		r.logFindingsUnavailable(findings)
		return content, footer, generationStatus{
			findings:       findings,
			reflectApplied: reflectApplied,
			reflectChanged: reflectChanged,
		}, err
	case EvalModeMulti:
		content, footer, fanout, findings, err := r.generateMultiReview(ctx, codeDiff, changes, mr)
		return content, footer, generationStatus{multiFanout: fanout, findings: findings}, err
	default:
		return "", footerAggregation{}, generationStatus{}, fmt.Errorf("unsupported eval mode %q", mode)
	}
}

func (r *MRInspectReviewer) validateSystem(ctx context.Context) error {
	start := time.Now()
	if err := r.validator.ValidateEnvironment(); err != nil {
		return fmt.Errorf("validateSystem: %w", err)
	}
	if !r.gitlab.HealthCheck(ctx) {
		return fmt.Errorf("validateSystem: GitLab API is not reachable")
	}
	dur := time.Since(start).Milliseconds()
	r.log.LogStep("validateSystem", &dur, nil)
	return nil
}

func (r *MRInspectReviewer) fetchMRDetails(ctx context.Context) (gitlab.MergeRequest, error) {
	start := time.Now()
	mr, err := r.gitlab.GetMergeRequest(ctx, r.projectID, r.mrIID)
	if err != nil {
		return gitlab.MergeRequest{}, fmt.Errorf("fetchMRDetails: %w", err)
	}
	if err := r.validator.ValidateMergeRequest(mr); err != nil {
		return gitlab.MergeRequest{}, fmt.Errorf("fetchMRDetails: validate: %w", err)
	}
	dur := time.Since(start).Milliseconds()
	r.log.LogStep("fetchMRDetails", &dur, map[string]any{"mrIID": mr.IID, "title": mr.Title})
	return mr, nil
}

func (r *MRInspectReviewer) fetchDiff(ctx context.Context) (fetchedDiff, error) {
	start := time.Now()
	src := r.validator.GetSourceBranch()
	tgt := r.validator.GetTargetBranch()
	var codeDiff, sourceSHA string
	var err error
	if sf, ok := r.diff.(interfaces.IDiffSourceFetcher); ok {
		codeDiff, sourceSHA, err = sf.FetchWithSource(ctx, src, tgt)
	} else {
		codeDiff, err = r.diff.Fetch(ctx, src, tgt)
	}
	if err != nil {
		return fetchedDiff{}, fmt.Errorf("fetchDiff: %w", err)
	}

	changesResp, err := r.gitlab.GetMRChanges(ctx, r.projectID, r.mrIID)
	if err != nil {
		if r.cfg.ReviewMode == "multi" {
			return fetchedDiff{}, fmt.Errorf("fetchDiff: %w", err)
		}
		r.log.Warn("GetMRChanges failed in single mode; skipping diff-size reduction", "error", err.Error())
		result, validateErr := r.validator.ValidateDiff(codeDiff)
		if validateErr != nil {
			return fetchedDiff{}, fmt.Errorf("fetchDiff: validate: %w", validateErr)
		}
		dur := time.Since(start).Milliseconds()
		r.log.LogStep("fetchDiff", &dur, map[string]any{
			"sizeKB":         result.SizeKB,
			"filesChanged":   result.FilesChanged,
			"supportedFiles": result.SupportedFiles,
			"droppedFiles":   0,
		})
		return fetchedDiff{diff: codeDiff, sourceSHA: sourceSHA, changesErr: err}, nil
	}

	fetched, err := r.reduceAndValidate(start, codeDiff, changesResp.Changes)
	if err != nil {
		return fetchedDiff{}, err
	}
	fetched.sourceSHA = sourceSHA
	fetched.changesSHA = changesResp.SHA
	fetched.changesOverflow = changesResp.Overflow
	fetched.allChanges = changesResp.Changes
	return fetched, nil
}

// reduceAndValidate applies truncation split, diff-size reduction and
// ValidateDiff to codeDiff, whose per-file form is changes. It is the shared
// tail of fetchDiff and the incremental update fetch.
func (r *MRInspectReviewer) reduceAndValidate(start time.Time, codeDiff string, changes []gitlab.Change) (fetchedDiff, error) {
	// Files whose diff GitLab withheld are never sent as header-only entries;
	// they are disclosed in the trailer alongside budget drops.
	reviewable, unavailable := diffbudget.SplitTruncated(changes)
	kept, dropped, err := r.reduceDiff(codeDiff, reviewable, unavailable)
	if err != nil {
		return fetchedDiff{}, fmt.Errorf("fetchDiff: %w", err)
	}

	reduced := codeDiff
	if len(dropped) == 0 {
		// The reviewed text is the fetcher's own diff, which may still cover
		// files GitLab truncated (the local go-git diff does); only files with
		// no section in it are unavailable.
		unavailable = absentFromDiff(reduced, unavailable, changes)
	}
	if len(dropped) > 0 {
		rebuilt, convErr := diff.ConvertChangesToDiff(kept)
		if convErr != nil {
			return fetchedDiff{}, fmt.Errorf("fetchDiff: %w", convErr)
		}
		reduced = rebuilt + diffbudget.Trailer(append(append([]diffbudget.DroppedFile(nil), dropped...), unavailable...))
	}

	result, err := r.validator.ValidateDiff(reduced)
	if err != nil {
		return fetchedDiff{}, fmt.Errorf("fetchDiff: validate: %w", err)
	}
	dur := time.Since(start).Milliseconds()
	r.log.LogStep("fetchDiff", &dur, map[string]any{
		"sizeKB":         result.SizeKB,
		"filesChanged":   result.FilesChanged,
		"supportedFiles": result.SupportedFiles,
		"droppedFiles":   len(dropped),
	})
	return fetchedDiff{diff: reduced, changes: kept, dropped: dropped, unavailable: unavailable}, nil
}

// absentFromDiff keeps the unavailable entries whose file has no section in
// diffText, matching the entry path and, when it differs, the file's old path.
func absentFromDiff(diffText string, unavailable []diffbudget.DroppedFile, changes []gitlab.Change) []diffbudget.DroppedFile {
	var absent []diffbudget.DroppedFile
	for _, u := range unavailable {
		paths := []string{u.Path}
		for _, c := range changes {
			if c.NewPath == u.Path && c.OldPath != "" && c.OldPath != c.NewPath {
				paths = append(paths, c.OldPath)
			}
		}
		if !diff.HasFileSection(diffText, paths...) {
			absent = append(absent, u)
		}
	}
	return absent
}

// reduceDiff applies the diff-size reduction stage: dropping whole files
// (never truncating a hunk — a truncated hunk would make the model report
// findings against code that does not exist) so an oversized diff shrinks
// to fit the effective model's prompt budget instead of hard-failing the
// whole run. A model with no registered token budget (unknown to both
// prompt.ModelLimitsFromEnv and the multi-lane ModelLimits override) skips
// reduction entirely and relies on the existing ValidateDiff KB backstop,
// so an unconfigured model cannot turn this new stage into a new class of
// failure for setups that worked before it existed.
func (r *MRInspectReviewer) reduceDiff(codeDiff string, changes []gitlab.Change, unavailable []diffbudget.DroppedFile) ([]gitlab.Change, []diffbudget.DroppedFile, error) {
	budget, ok := r.budgetForModel(true)
	if !ok {
		return changes, nil, nil
	}

	return diffbudget.Reduce(changes, diffbudget.Options{
		ModelBudget:   budget,
		MaxDiffSizeKB: r.cfg.Validation.MaxDiffSizeKB,
		PromptShare:   r.cfg.DiffPromptShare,
		Logger:        r.log,
		InitialDiff:   codeDiff,
		Render: func(kept []gitlab.Change, dropped []diffbudget.DroppedFile) (string, error) {
			rendered, renderErr := diff.ConvertChangesToDiff(kept)
			return rendered + diffbudget.Trailer(append(append([]diffbudget.DroppedFile(nil), dropped...), unavailable...)), renderErr
		},
	})
}

// generateReview is the findings-less view of generateReviewWithFindings.
func (r *MRInspectReviewer) generateReview(ctx context.Context, codeDiff string, mr gitlab.MergeRequest) (string, error) {
	content, _, err := r.generateReviewWithFindings(ctx, codeDiff, mr)
	return content, err
}

// generateReviewWithFindings returns the review text and the structured
// findings of the adopted attempt. It never logs the findings outcome; callers
// do so through logFindingsUnavailable once the result is final.
func (r *MRInspectReviewer) generateReviewWithFindings(ctx context.Context, codeDiff string, mr gitlab.MergeRequest) (string, FindingsResult, error) {
	start := time.Now()
	r.retrieveReviewRAG(ctx, codeDiff)
	r.enrichDegraded = nil

	var reviewPrompt string
	loadedProject, projectErr := r.loadServiceProject()
	if projectErr == nil {
		var err error
		reviewPrompt, err = r.prompt.ComposeReviewPrompt(loadedProject, codeDiff, mr)
		if err != nil {
			return "", FindingsResult{}, fmt.Errorf("prompt composition failed: %w", err)
		}
	}
	if projectErr != nil {
		r.log.Info("using legacy template", "reason", projectErr.Error())
		tmplFn := prompt.SelectTemplate(r.cfg.Service.Type, r.cfg)
		reviewPrompt = tmplFn(codeDiff, mr, r.cfg.Service, r.cfg.AIProvider)
	}
	r.logSinglePromptBreakdown(reviewPrompt, codeDiff)

	enrichmentActive := r.cfg.Enrichment.Enabled && r.enrich != nil
	var turnProvider ai.TurnProvider
	if enrichmentActive {
		var ok bool
		turnProvider, ok = r.ai.(ai.TurnProvider)
		if !ok {
			return "", FindingsResult{}, fmt.Errorf("enrichment: provider does not support tool calls")
		}
	}

	var reviewContent string
	var findings FindingsResult
	var lastErr error
	var sentPrompt string
	dumpsEnabled := r.cfg.ReviewDumpEnabled
	for attempt := 1; attempt <= r.cfg.Validation.AIRetryAttempts; attempt++ {
		if attempt > 1 {
			// Retry from the prompt actually sent last time (contract included).
			reviewPrompt = r.buildRetryPrompt(sentPrompt, lastErr)
			r.log.Info("retrying AI call", "attempt", attempt, "reason", lastErr.Error())
		}

		sentPrompt = reviewPrompt + singleFindingsContract

		var rawResponse string
		var err error
		var degraded []string
		if enrichmentActive {
			var round enrich.RoundResult
			round, err = enrich.RunRound(ctx, turnProvider, sentPrompt, r.enrich, r.aiOptions())
			rawResponse = round.Text
			degraded = round.Degraded
		} else {
			rawResponse, err = r.callAI(ctx, sentPrompt)
		}
		if err != nil {
			lastErr = err
			continue
		}

		reviewText, split, reason := splitSingleReply(rawResponse)
		split.reason = reason
		cleaned := r.cleanResponse(reviewText)
		if err := r.validator.ValidateReviewContent(cleaned); err != nil {
			lastErr = err
			r.logValidationFailure(attempt, reviewPrompt, rawResponse, cleaned, err, dumpsEnabled)
			continue
		}

		reviewContent = cleaned
		findings = split
		r.enrichDegraded = degraded
		break
	}

	if reviewContent == "" {
		if lastErr != nil {
			return "", FindingsResult{}, generateFailedError{
				msg:   fmt.Sprintf("generateReview: all attempts failed: %v", lastErr),
				cause: lastErr,
			}
		}
		return "", FindingsResult{}, fmt.Errorf("generateReview: no review generated")
	}

	dur := time.Since(start).Milliseconds()
	r.log.LogStep("generateReview", &dur, map[string]any{"contentLength": len(reviewContent)})
	return reviewContent, findings, nil
}

// logFindingsUnavailable warns when structured findings could not be split from
// a reply. Only the reason and whether the tail was dropped are logged, never
// reply content.
func (r *MRInspectReviewer) logFindingsUnavailable(res FindingsResult) {
	if res.reason == "" {
		return
	}
	r.log.Warn("structured findings unavailable", "reason", res.reason, "tail_dropped", res.tailDropped)
}

func (r *MRInspectReviewer) callAI(ctx context.Context, reviewPrompt string) (string, error) {
	return r.ai.Generate(ctx, reviewPrompt, r.aiOptions())
}

// aiOptions builds the GenerateOptions shared by callAI and the enrichment
// round loop (enrich.RunRound), so both paths call the provider with the
// same model/token configuration.
func (r *MRInspectReviewer) aiOptions() ai.GenerateOptions {
	return ai.GenerateOptions{
		Model:     r.cfg.Providers[r.cfg.AIProvider].Model,
		MaxTokens: r.cfg.Providers[r.cfg.AIProvider].MaxTokens,
	}
}

func (r *MRInspectReviewer) selfReflect(ctx context.Context, review string) string {
	reflected, _, _ := r.selfReflectWithStatus(ctx, review)
	return reflected
}

func (r *MRInspectReviewer) selfReflectWithStatus(ctx context.Context, review string) (string, bool, bool) {
	adopted, _, applied, changed := r.selfReflectWithFindings(ctx, review, FindingsResult{})
	return adopted, applied, changed
}

// selfReflectWithFindings runs self-reflection and returns the adopted review
// text with the findings that belong to it: first when the original review is
// kept, the revision's split findings when the revision is adopted. It does not
// log the findings-unavailable Warn; the caller does so once on the final result.
func (r *MRInspectReviewer) selfReflectWithFindings(ctx context.Context, review string, first FindingsResult) (string, FindingsResult, bool, bool) {
	loadedProject, err := r.loadServiceProject()
	if err != nil {
		return review, first, false, false
	}
	reflectPrompt := r.prompt.ComposeSelfReflectionPrompt(loadedProject, review)
	r.logSelfReflectPromptBreakdown(review, reflectPrompt)
	result, err := r.callAI(ctx, reflectPrompt+singleFindingsContract)
	if err != nil {
		r.log.Warn("self-reflection failed", "error", err)
		return review, first, false, false
	}
	reviewText, revised, reason := splitSingleReply(result)
	revised.reason = reason
	if strings.Contains(reviewText, "REVIEW VALIDATED") {
		r.log.Info("self-reflection: review validated")
		return review, first, true, false
	}

	// Never adopt a reflection result that has not been re-validated: a
	// garbage reflection would otherwise silently replace a valid review.
	// Validate the cleaned reflection output before adopting it.
	dumpsEnabled := r.cfg.ReviewDumpEnabled
	cleaned := r.cleanResponse(reviewText)
	if err := r.validator.ValidateReviewContent(cleaned); err != nil {
		r.log.Warn("self-reflection produced an invalid review; keeping original", "error", err.Error())
		r.dumpForensics(dumpsEnabled, "Response", "self-reflection", result)
		return review, first, false, false
	}

	r.log.Info("self-reflection: review updated")
	return cleaned, revised, true, cleaned != review
}

func (r *MRInspectReviewer) postReview(ctx context.Context, content string) error {
	return r.postReviewWithFooter(ctx, content, r.ragFooter())
}

func (r *MRInspectReviewer) postReviewWithFooter(ctx context.Context, content, footer string) error {
	return r.postReviewWithFindings(ctx, content, footer, FindingsResult{})
}

// withFindingsBlock appends the findings block to body and logs a Warn when the
// block is left out; the note is then posted without it.
func (r *MRInspectReviewer) withFindingsBlock(body string, res FindingsResult) string {
	out, reason, blockBytes, bodyBytes := appendFindingsBlock(body, res)
	if reason != "" {
		r.log.Warn("findings block omitted", "reason", reason, "block_bytes", blockBytes, "body_bytes", bodyBytes)
	}
	return out
}

// sanitizedContent is the review text exactly as it sits in a posted note,
// between the marker line and the findings block line.
func (r *MRInspectReviewer) sanitizedContent(content, footer string) string {
	return r.validator.SanitizeInput(content + footer)
}

// postReviewWithFindings posts the review note carrying the findings block.
func (r *MRInspectReviewer) postReviewWithFindings(ctx context.Context, content, footer string, res FindingsResult) error {
	// Preserve the existing content/footer sanitization byte-for-byte, then add
	// the stable HTML marker so the sanitizer cannot escape it.
	safe := r.withFindingsBlock(ReviewNoteMarker+"\n"+r.sanitizedContent(content, footer), res)
	currentUser, currentErr := r.gitlab.CurrentUser(ctx)
	if currentErr != nil {
		r.log.Warn("failed to get current GitLab user; falling back to PostNote", "error", currentErr)
	} else {
		if notes, listErr := r.gitlab.ListNotes(ctx, r.projectID, r.mrIID); listErr != nil {
			r.log.Warn("failed to list GitLab notes; falling back to PostNote", "error", listErr)
		} else {
			for _, note := range notes {
				if strings.Contains(note.Body, ReviewNoteMarker) && sameAuthor(note.Author, currentUser) {
					if _, err := r.gitlab.UpdateNote(ctx, r.projectID, r.mrIID, note.ID, safe); err != nil {
						return fmt.Errorf("postReview: %w", err)
					}
					return nil
				}
			}
		}
	}

	_, err := r.gitlab.PostNote(ctx, r.projectID, r.mrIID, safe)
	if err != nil {
		return fmt.Errorf("postReview: %w", err)
	}
	return nil
}

func sameAuthor(left, right gitlab.Author) bool {
	return left.ID != 0 && left.ID == right.ID ||
		left.Username != "" && left.Username == right.Username
}

// retrieveReviewRAG never indexes. Retrieval failures degrade the review so a missing
// store cannot block it (REQ-07).
func (r *MRInspectReviewer) retrieveReviewRAG(ctx context.Context, codeDiff string) {
	if r.rag.ReviewPath == nil {
		return
	}

	state, err := r.rag.ReviewPath.RetrieveForReview(ctx, codeDiff)
	if err != nil {
		// The error can carry store paths; the footer gets fixed text, the log the detail.
		r.log.Warn("RAG retrieval failed", "error", err.Error())
		state.Degraded = append(state.Degraded, "RAG retrieval failed")
	}
	r.rag.State = state
}

func (r *MRInspectReviewer) postErrorComment(ctx context.Context, err error, stage string) {
	if err == nil {
		return
	}
	cat := r.errHandler.Categorize(err)
	r.log.LogError("review_error", stage, string(cat), err)
	if !r.errHandler.ShouldPost(err, cat) {
		return
	}
	msg := r.errHandler.GenerateMessage(err, stage, cat)
	if _, postErr := r.gitlab.PostNote(ctx, r.projectID, r.mrIID, msg); postErr != nil {
		r.log.Warn("failed to post error comment", "error", postErr)
	}
}

// errProjectsUnavailable reports a projects directory that is missing, escapes
// its root or cannot be read.
var errProjectsUnavailable = errors.New("projects directory not available")

func (r *MRInspectReviewer) loadServiceProject() (project.LoadedProject, error) {
	if !r.projects.IsAvailable() {
		return project.LoadedProject{}, errProjectsUnavailable
	}
	return r.projects.LoadProfile(r.cfg.Service.Name, r.cfg.Service.Type)
}

func (r *MRInspectReviewer) buildRetryPrompt(original string, validationErr error) string {
	return original + fmt.Sprintf(
		"\n\n---\nPrevious attempt was rejected: %s\n"+
			"Please ensure your response includes ## Findings and ## Verdict sections.\n",
		validationErr.Error(),
	)
}
