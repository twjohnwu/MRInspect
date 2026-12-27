package qualityeval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"mrinspect/internal/ai"
	"mrinspect/internal/config"
	"mrinspect/internal/interfaces"
	"mrinspect/internal/lane"
	"mrinspect/internal/logger"
	"mrinspect/internal/mcpserver"
	"mrinspect/internal/project"
	"mrinspect/internal/prompt"
	"mrinspect/internal/reviewer"
)

const (
	reviewTool = "review_mr"
	// reviewRepoRoot is the checkout root the MCP server's own project loader
	// uses; counting the lanes from anywhere else could give another number.
	reviewRepoRoot = "."
	// baseReviewTimeout is the time limit of one review without the pacing.
	baseReviewTimeout = 600 * time.Second
	// maxFindingPathBytes is the longest file path a finding keeps.
	maxFindingPathBytes = 512
)

// ReviewDeps is what one review needs from the caller.
type ReviewDeps struct {
	Cfg         *config.Config // loaded app config; copied and adjusted, never mutated
	Provider    ai.Provider    // built by the caller; this package never constructs one
	ProjectsDir string         // must equal Cfg.Projects.Directory
	Pacer       *Pacer
	Logger      *logger.Logger
}

// ReviewOutcome is the result of one review.
type ReviewOutcome struct {
	Complete   bool
	Reason     string    // why incomplete; empty when complete
	Findings   []Finding // never nil
	Structured bool      // the tool returned structured findings
	Requests   int       // provider requests sent in this review
	Failed     int       // of those, how many returned an error
	Expected   int       // single 1, reflect 2, multi = enabled lanes (0 if unreadable or none)
}

// ReviewOnce reviews one case in one mode through the in-process review_mr
// tool. An error means no review is possible at all; a failed or incomplete
// review is an outcome with Complete false.
func ReviewOnce(ctx context.Context, deps ReviewDeps, c Case, mode string) (ReviewOutcome, error) {
	if err := checkReviewDeps(deps); err != nil {
		return ReviewOutcome{Findings: []Finding{}}, fmt.Errorf("qualityeval: %w", err)
	}
	cfg := reviewSettings(*deps.Cfg)
	out := ReviewOutcome{Findings: []Finding{}, Expected: expectedRequests(cfg, mode)}
	provider := &countingProvider{next: deps.Provider, pacer: deps.Pacer}
	srv, err := newReviewServer(cfg, c, provider, deps.Pacer.interval, out.Expected)
	if err != nil {
		return out, fmt.Errorf("qualityeval: %w", err)
	}

	result, toolError := callReviewTool(ctx, srv, mode)
	out.Requests, out.Failed = provider.counts()
	out.Structured = result.Findings.Available
	for _, item := range result.Findings.Items {
		out.Findings = append(out.Findings, item.finding())
	}
	out.Reason = incompleteReason(reviewFacts{
		mode:      mode,
		toolError: toolError,
		requests:  out.Requests, failed: out.Failed, expected: out.Expected,
		partial:    result.Findings.Partial != nil && *result.Findings.Partial,
		structured: result.Findings.Available,
		text:       result.ReviewText,
	})
	out.Complete = out.Reason == ""

	// Counts and fixed words only: the review text and the prompt are not logged.
	deps.Logger.Info("quality review finished", "case", c.ID, "mode", mode,
		"complete", out.Complete, "reason", out.Reason, "requests", out.Requests,
		"failed", out.Failed, "expected", out.Expected, "findings", len(out.Findings))
	return out, nil
}

// checkReviewDeps refuses dependencies no review can run with.
func checkReviewDeps(deps ReviewDeps) error {
	if deps.Cfg == nil || deps.Provider == nil || deps.Pacer == nil || deps.Logger == nil {
		return errors.New("a review needs a config, a provider, a pacer and a logger")
	}
	// The review reads the project settings from one and the lanes from the other.
	if deps.ProjectsDir != deps.Cfg.Projects.Directory {
		return errors.New("the projects directory is not the one the config names")
	}
	return nil
}

// reviewSettings returns cfg with the settings REQ-02 fixes: one attempt per
// request, one lane at a time, no retrieval embeddings, no transcript and no
// metrics. Only scalar fields change, so the maps and slices the copy shares
// with the caller's config stay as they are.
//
// The API and SDK retry settings take effect only where the provider is built,
// and the transcript directory is read there too. The provider comes from the
// caller, who must set those three before building it.
func reviewSettings(cfg config.Config) config.Config {
	cfg.Validation.AIRetryAttempts = 1
	cfg.API.RetryAttempts = 1
	cfg.API.DisableSDKRetry = true
	cfg.API.AILogDir = ""
	cfg.LaneConcurrency = "1"
	cfg.LaneConcurrencySet = true
	cfg.RAGEmbedding = config.RAGEmbeddingConfig{}
	cfg.Enrichment.Enabled = false
	cfg.ReviewDumpEnabled = false
	cfg.MetricsFile = ""
	return cfg
}

// expectedRequests is the number of provider requests a complete review of
// mode sends. For multi it is 0 when the lanes cannot be read or none is enabled.
func expectedRequests(cfg config.Config, mode string) int {
	switch mode {
	case modeSingle:
		return 1
	case modeReflect:
		return 2
	case modeMulti:
		return enabledLanes(cfg)
	}
	return 0
}

// enabledLanes counts the enabled lanes as the multi review loads them: the
// lanes of the service's system, with that system's overlay.
func enabledLanes(cfg config.Config) int {
	profile, err := project.NewLoaderInRoot(cfg.Projects, reviewRepoRoot).LoadProfile(cfg.Service.Name, cfg.Service.Type)
	if err != nil {
		return 0
	}
	registry, err := lane.LoadWithProjectsDir(reviewRepoRoot, cfg.Projects.Directory, profile.SystemDirectory)
	if err != nil {
		return 0
	}
	n := 0
	for _, l := range registry.Lanes {
		if l.Enabled {
			n++
		}
	}
	return n
}

// newReviewServer builds the MCP server of one review. It knows one project,
// whose merge request is c, and has no retrieval and no resources. Its own log
// is dropped, because it can hold text that came from the model.
func newReviewServer(cfg config.Config, c Case, provider ai.Provider, interval time.Duration, expected int) (*mcpserver.Server, error) {
	modelLimits, err := prompt.ModelLimitsFromEnv(cfg.ModelLimits)
	if err != nil {
		return nil, fmt.Errorf("model limits: %w", err)
	}
	return mcpserver.New(mcpserver.Deps{
		Cfg: cfg,
		MCP: mcpserver.Config{
			ProjectID:       reviewProjectID,
			AllowedProjects: []string{reviewProjectID},
			BotUserIDs:      []int{reviewBotUserID},
		},
		GitLabFor:   func(config.Config, *logger.Logger) interfaces.IGitLabClient { return caseGitLab{c: c} },
		ProviderFor: func(config.Config, *logger.Logger) (ai.Provider, error) { return provider, nil },
		MultiLane: &reviewer.MultiLaneReviewPath{
			RepoRoot:    reviewRepoRoot,
			ProjectsDir: cfg.Projects.Directory,
			ModelLimits: modelLimits,
		},
		ReviewTimeout: baseReviewTimeout + interval*time.Duration(expected),
	})
}

// toolResult is the part of the review_mr output the eval reads.
type toolResult struct {
	ReviewText string `json:"review_text"`
	Findings   struct {
		Available bool       `json:"available"`
		Partial   *bool      `json:"partial"` // set whenever Available is true
		Items     []toolItem `json:"items"`
	} `json:"findings"`
}

// toolItem is one finding as the tool returns it. Its keys are not those of
// Finding, which is the state file's format.
type toolItem struct {
	File     string `json:"file"`
	Line     *int   `json:"line"`
	EndLine  *int   `json:"endLine"`
	Severity string `json:"severity"`
}

func (i toolItem) finding() Finding {
	return Finding{File: cutPath(i.File), Line: i.Line, EndLine: i.EndLine, Severity: i.Severity}
}

// StateFindings converts merged lane findings to the state file's form, the way
// ReviewOnce gets them from the review tool: the block fields, cleaned as tool
// items and with the path cut. The result is never nil.
func StateFindings(merged []lane.MergedFinding) []Finding {
	items := mcpserver.ToItems(reviewer.BlockFindings(reviewer.FindingsResult{Findings: merged}))
	findings := make([]Finding, 0, len(items))
	for _, f := range items {
		item := toolItem{File: f.File, Line: f.Line, EndLine: f.EndLine, Severity: f.Severity}
		findings = append(findings, item.finding())
	}
	return findings
}

// cutPath shortens path to maxFindingPathBytes without splitting a character.
func cutPath(path string) string {
	if len(path) <= maxFindingPathBytes {
		return path
	}
	end := maxFindingPathBytes
	for end > 0 && !utf8.RuneStart(path[end]) {
		end--
	}
	return path[:end]
}

// What toolError says when the tool gave no error code of its own.
const (
	toolNotReached = "the tool could not be called"
	toolUnreadable = "the tool result could not be read"
)

// callReviewTool calls review_mr once over an in-memory connection. toolError
// is empty when the tool returned a review. The connection and the server
// goroutine are gone when it returns, on every path.
func callReviewTool(ctx context.Context, srv *mcpserver.Server, mode string) (result toolResult, toolError string) {
	ctx, cancel := context.WithCancel(ctx)
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Run(ctx, serverTransport)
	}()
	// Cancel first so Run ends even when Connect failed; then wait for it.
	defer func() {
		cancel()
		<-done
	}()

	client := mcp.NewClient(&mcp.Implementation{Name: "mrinspect-quality-eval", Version: "0.0.0"}, nil)
	cs, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		return toolResult{}, toolNotReached
	}
	defer func() { _ = cs.Close() }()

	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: reviewTool, Arguments: map[string]any{
		"project_id": reviewProjectID, "mr_iid": reviewMRIID, "mode": mode,
	}})
	if err != nil {
		return toolResult{}, toolNotReached
	}
	return readToolResult(res)
}

// readToolResult decodes the structured output of a review_mr call.
func readToolResult(res *mcp.CallToolResult) (result toolResult, toolError string) {
	if res.IsError {
		return toolResult{}, toolErrorCode(res)
	}
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		return toolResult{}, toolUnreadable
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return toolResult{}, toolUnreadable
	}
	// Any JSON object decodes, so a result without the fields every review has
	// is refused instead of read as a clean one.
	if result.ReviewText == "" || result.Findings.Available && result.Findings.Partial == nil {
		return toolResult{}, toolUnreadable
	}
	return result, ""
}

var toolErrorCodeRule = regexp.MustCompile(`^[a-z_]{1,40}$`)

// toolErrorCode returns the code of a tool error, whose text is
// "<code>: <message>". Any other text is not passed on.
func toolErrorCode(res *mcp.CallToolResult) string {
	for _, content := range res.Content {
		text, ok := content.(*mcp.TextContent)
		if !ok {
			continue
		}
		if code, _, found := strings.Cut(text.Text, ":"); found && toolErrorCodeRule.MatchString(code) {
			return code
		}
	}
	return "no error code"
}
