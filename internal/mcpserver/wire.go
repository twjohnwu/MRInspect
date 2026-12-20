package mcpserver

import (
	"context"
	"errors"
	"io"
	"log/slog"

	"mrinspect/internal/config"
	"mrinspect/internal/diff"
	mrerrors "mrinspect/internal/errors"
	"mrinspect/internal/gitlab"
	"mrinspect/internal/interfaces"
	"mrinspect/internal/logger"
	"mrinspect/internal/project"
	"mrinspect/internal/prompt"
	"mrinspect/internal/reviewer"
	"mrinspect/internal/validator"
)

// forceMCPSettings returns a copy of cfg with the settings every review_mr
// call fixes, whatever the process environment says. The seven forced fields
// are scalars of value-typed structs, so the copy shares no state that the
// forcing could change in cfg. Callers build it once per call and pass it down.
// Every top-level field of config.Config has a decision in forced_test.go.
func forceMCPSettings(cfg config.Config, mode string) config.Config {
	cfg.ReviewMode = mode
	cfg.SelfReflection = false
	cfg.Incremental.Enabled = false
	cfg.Enrichment.Enabled = false
	cfg.ReviewDumpEnabled = false
	cfg.API.AILogDir = ""
	cfg.MetricsFile = ""
	cfg.ErrorReporting.PostToMR = false
	return cfg
}

// callValidator answers project and MR from the tool arguments instead of the
// CI environment. The branch names are empty: the API diff fetcher ignores
// them. Environment checks (ValidateEnvironment) are never called on this path.
type callValidator struct {
	interfaces.IReviewValidator
	projectID string
	mrIID     string
}

func (v callValidator) GetProjectID() string    { return v.projectID }
func (v callValidator) GetMRIID() string        { return v.mrIID }
func (v callValidator) GetSourceBranch() string { return "" }
func (v callValidator) GetTargetBranch() string { return "" }

// CredentialSecrets lists the credential values the config holds: the GitLab
// token, the AI provider key and the RAG embedding key. Every logger of the mcp
// subcommand redacts them, because upstream error text that reaches the log
// can echo a credential.
func CredentialSecrets(cfg config.Config) []string {
	return []string{cfg.GitLabToken, cfg.AIProviderKey, cfg.RAGEmbedding.Key}
}

// newCallLogger builds the logger of one review_mr call. It is created fresh
// per call so its counters start at zero (REQ-03 / S-21).
func newCallLogger(deps Deps, cfg config.Config) *logger.Logger {
	level := slog.LevelInfo
	if cfg.LogLevel == "debug" {
		level = slog.LevelDebug
	}
	w := io.Discard
	if deps.LogWriter != nil {
		w = deps.LogWriter
	}
	return logger.NewRedactingWithWriter(level, cfg.MetricsFile, w, CredentialSecrets(deps.Cfg))
}

// newCallReviewerWithLogger builds the reviewer for one review_mr call. cfg is the forced
// config of the call (forceMCPSettings, built once by the caller) and log is
// the call's logger, whose counters the caller reads when the call ends. The
// reviewer's GitLab client is read-only.
func newCallReviewerWithLogger(deps Deps, cfg config.Config, projectID, mrIID string, log *logger.Logger) (*reviewer.MRInspectReviewer, error) {
	if deps.GitLabFor == nil || deps.ProviderFor == nil {
		return nil, errors.New("GitLabFor and ProviderFor must be set")
	}
	gc := newCallGitLab(deps, cfg, log)
	provider, err := deps.ProviderFor(cfg, log)
	if err != nil {
		return nil, err
	}
	v := callValidator{IReviewValidator: validator.New(cfg), projectID: projectID, mrIID: mrIID}
	r := reviewer.New(cfg, gc, provider,
		diff.NewAPIDiffFetcher(gc, projectID, mrIID, log),
		project.NewLoader(cfg.Projects), prompt.NewComposer(), v, mrerrors.NewHandler(cfg, log), log)
	wireStartupProject(r, deps, projectID)
	return r, nil
}

// isStartupProject reports whether projectID is the startup project. Without a
// startup project nothing is.
func isStartupProject(deps Deps, projectID string) bool {
	return deps.MCP.ProjectID != "" && projectID == deps.MCP.ProjectID
}

// wireStartupProject gives the RAG and multi-lane dependencies to the reviewer
// of the startup project only (REQ-03). Enrichment is never installed. A nil
// dependency means "not configured".
func wireStartupProject(r *reviewer.MRInspectReviewer, deps Deps, projectID string) {
	if !isStartupProject(deps, projectID) {
		return
	}
	if deps.RAGPath != nil {
		r.SetRAGReviewPath(deps.RAGPath)
	}
	if deps.MultiLane != nil {
		r.SetMultiLaneReviewPath(*deps.MultiLane)
	}
}

// errReadOnly is what every write method of readOnlyGitLab returns.
var errReadOnly = errors.New("mcp: GitLab writes are disabled")

// readOnlyGitLab is a GitLab client that cannot write: the review_mr path never
// posts, and this makes it a property of the type instead of a convention.
// Every method that writes is overridden and returns errReadOnly without
// touching the network; the rest pass through to the embedded client.
type readOnlyGitLab struct {
	interfaces.IGitLabClient
}

func (readOnlyGitLab) PostNote(context.Context, string, string, string) (gitlab.Note, error) {
	return gitlab.Note{}, errReadOnly
}

func (readOnlyGitLab) UpdateNote(context.Context, string, string, int, string) (gitlab.Note, error) {
	return gitlab.Note{}, errReadOnly
}

// newCallGitLab builds the GitLab client of one call from the forced config.
// Every client the mcp server hands out goes through it.
func newCallGitLab(deps Deps, cfg config.Config, log *logger.Logger) interfaces.IGitLabClient {
	return readOnlyGitLab{IGitLabClient: deps.GitLabFor(cfg, log)}
}
