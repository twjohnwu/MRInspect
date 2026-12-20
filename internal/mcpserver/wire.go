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

// newCallReviewer builds the reviewer for one review_mr call from the forced
// config, with its own logger, GitLab client and provider.
func newCallReviewer(deps Deps, projectID, mrIID, mode string) (*reviewer.MRInspectReviewer, error) {
	if deps.GitLabFor == nil || deps.ProviderFor == nil {
		return nil, errors.New("GitLabFor and ProviderFor must be set")
	}
	cfg := forceMCPSettings(deps.Cfg, mode)
	level := slog.LevelInfo
	if cfg.LogLevel == "debug" {
		level = slog.LevelDebug
	}
	var w io.Writer = io.Discard
	if deps.LogWriter != nil {
		w = deps.LogWriter
	}
	log := logger.NewWithWriter(level, cfg.MetricsFile, w)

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

// wireStartupProject is the seam for the RAG and multi-lane dependencies,
// which only the startup project gets (T9). Nothing is wired yet.
func wireStartupProject(*reviewer.MRInspectReviewer, Deps, string) {}
