package mcpserver

import (
	"errors"
	"io"
	"log/slog"

	"mrinspect/internal/config"
	"mrinspect/internal/diff"
	mrerrors "mrinspect/internal/errors"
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
// forcing could change in cfg.
func forceMCPSettings(cfg config.Config, mode string) config.Config {
	cfg.ReviewMode = mode
	cfg.SelfReflection = false
	cfg.Incremental.Enabled = false
	cfg.Enrichment.Enabled = false
	cfg.ReviewDumpEnabled = false
	cfg.API.AILogDir = ""
	cfg.MetricsFile = ""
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

// newCallReviewer builds the reviewer for one review_mr call from the forced
// config, with its own logger, GitLab client and provider.
func newCallReviewer(deps Deps, projectID, mrIID, mode string) (*reviewer.MRInspectReviewer, error) {
	log := newCallLogger(deps, forceMCPSettings(deps.Cfg, mode))
	return newCallReviewerWithLogger(deps, projectID, mrIID, mode, log)
}

// newCallReviewerWithLogger is newCallReviewer with the call's logger supplied
// by the caller, which reads its counters when the call ends.
func newCallReviewerWithLogger(deps Deps, projectID, mrIID, mode string, log *logger.Logger) (*reviewer.MRInspectReviewer, error) {
	if deps.GitLabFor == nil || deps.ProviderFor == nil {
		return nil, errors.New("GitLabFor and ProviderFor must be set")
	}
	cfg := forceMCPSettings(deps.Cfg, mode)
	gc := deps.GitLabFor(cfg, log)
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
