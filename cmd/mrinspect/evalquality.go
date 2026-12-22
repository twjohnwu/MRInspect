package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"mrinspect/internal/ai"
	"mrinspect/internal/config"
	"mrinspect/internal/logger"
	"mrinspect/internal/qualityeval"
)

const (
	// qualityCasesPath is the labelled case set shipped with the repository.
	qualityCasesPath = "eval/quality-cases.yaml"
	// qualityDiffDir holds the diff file of each case.
	qualityDiffDir = "eval/quality-cases"
	// qualityStatePath holds the complete reviews between invocations.
	qualityStatePath = ".mrinspect-eval/quality.jsonl"
	// promptBudgetFactorEnv is read by prompt.PromptBudgetForModel straight
	// from the environment; the config does not carry it.
	promptBudgetFactorEnv = "MRI_PROMPT_BUDGET_FACTOR"
	// maxCauseBytes and truncatedSuffix bound the logged text of a failed
	// request.
	maxCauseBytes   = 200
	truncatedSuffix = " …(truncated)"
)

// qualityEvalDeps is what the quality eval takes from the process.
type qualityEvalDeps struct {
	casesPath, diffDir, statePath string

	newProvider    func(config.Config, *logger.Logger) (ai.Provider, error)
	now            func() time.Time
	sleep          func(context.Context, time.Duration) error
	stdout, stderr io.Writer
}

// runQualityEval runs `mrinspect eval -quality` against the configured model
// and returns the process exit code.
func runQualityEval(ctx context.Context, args, toolNames []string) int {
	return qualityEval(ctx, args, toolNames, qualityEvalDeps{
		casesPath:   qualityCasesPath,
		diffDir:     qualityDiffDir,
		statePath:   qualityStatePath,
		newProvider: ai.NewProvider,
		now:         time.Now,
		sleep:       sleepContext,
		stdout:      os.Stdout,
		stderr:      os.Stderr,
	})
}

// qualityEval returns 0 only when every requested review is complete and the
// report was written. The provider is built by the first review that has to be
// sent, so a run that is refused, or that finds every result in the state
// file, builds none.
func qualityEval(ctx context.Context, args, toolNames []string, deps qualityEvalDeps) int {
	opts, _, err := qualityeval.ParseOptions(args, toolNames)
	if err != nil {
		_, _ = fmt.Fprintln(deps.stderr, "evaluation arguments error:", err)
		return 1
	}
	cfg, err := config.LoadForEval()
	if err != nil {
		_, _ = fmt.Fprintln(deps.stderr, "evaluation configuration error:", err)
		return 1
	}
	// These three take effect only where the provider is built.
	cfg.API.RetryAttempts = 1
	cfg.API.DisableSDKRetry = true
	cfg.API.AILogDir = ""
	log := newCILogger(cfg, deps.stdout)
	installDefaultLogger(log)

	if err := checkStateOutsideProjects(deps.statePath, cfg.Projects.Directory); err != nil {
		log.Error("quality evaluation refused", "error", err)
		return 1
	}
	cases, err := qualityeval.LoadCasesWithConfig(&cfg, deps.casesPath, deps.diffDir)
	if err != nil {
		log.Error("quality case set invalid", "error", err)
		return 1
	}

	providerName, model := string(cfg.AIProvider), cfg.Providers[cfg.AIProvider].Model
	settings := qualitySettings(cfg)
	result, runErr := qualityeval.Run(ctx, qualityeval.RunDeps{
		Review:      qualityReview(cfg, qualityeval.NewPacer(opts.Interval, deps.now, deps.sleep), deps.newProvider, log),
		StatePath:   deps.statePath,
		Provider:    providerName,
		Model:       model,
		Settings:    settings,
		ProjectsDir: cfg.Projects.Directory,
		Runs:        qualityeval.RunsPerCase,
		Now:         deps.now,
		Logger:      log,
	}, cases, opts.Modes)
	if runErr != nil {
		log.Error("quality evaluation stopped", "error", runErr)
	}
	if len(result.Slots) == 0 {
		// Run refused to start: there is nothing to report on.
		return 1
	}
	if result.Stopped != "" {
		_, _ = fmt.Fprintln(deps.stderr, "quality evaluation stopped early:", result.Stopped)
	}

	report := qualityeval.BuildReport(qualityeval.ReportInput{
		Cases:  cases,
		Modes:  opts.Modes,
		Runs:   qualityeval.RunsPerCase,
		Result: result,
		Header: qualityHeader(providerName, model, settings),
		Now:    deps.now(),
	})
	if err := os.MkdirAll(filepath.Dir(opts.ReportPath), 0o755); err != nil {
		log.Error("cannot create report directory", "error", err)
		return 1
	}
	written, err := qualityeval.WriteReport(opts.ReportPath, report)
	if err != nil {
		log.Error("cannot write report", "error", err)
		return 1
	}
	_, _ = fmt.Fprintf(deps.stderr, "quality report written to %s (complete: %t)\n", written, report.Complete)

	if runErr != nil || !report.Complete {
		return 1
	}
	return 0
}

// qualityReview returns the review function of one invocation. Every review
// shares pacer and one provider, which the first call builds. Run calls it
// from one goroutine and stops at its first error.
func qualityReview(cfg config.Config, pacer *qualityeval.Pacer, newProvider func(config.Config, *logger.Logger) (ai.Provider, error), log *logger.Logger) qualityeval.ReviewFunc {
	var provider ai.Provider
	return func(ctx context.Context, c qualityeval.Case, mode string) (qualityeval.ReviewOutcome, error) {
		if provider == nil {
			built, err := newProvider(cfg, log)
			if err != nil {
				return qualityeval.ReviewOutcome{}, fmt.Errorf("initialize AI provider %s: %w", cfg.AIProvider, err)
			}
			provider = &failureLogger{next: built, log: log, secrets: config.CredentialSecrets(cfg)}
		}
		return qualityeval.ReviewOnce(ctx, qualityeval.ReviewDeps{
			Cfg:         &cfg,
			Provider:    provider,
			ProjectsDir: cfg.Projects.Directory,
			Pacer:       pacer,
			Logger:      log,
		}, c, mode)
	}
}

// failureLogger logs why a provider request failed, which the review drops: it
// reaches neither the state file nor the report. It implements only
// ai.Provider, like the counting wrapper around it.
type failureLogger struct {
	next     ai.Provider
	log      *logger.Logger // redacts the configured credentials
	secrets  []string       // those credentials, which the cut must not split
	requests atomic.Int64   // sent by this invocation
}

func (p *failureLogger) Name() string { return p.next.Name() }

func (p *failureLogger) Generate(ctx context.Context, prompt string, opts ai.GenerateOptions) (string, error) {
	request := p.requests.Add(1)
	text, err := p.next.Generate(ctx, prompt, opts)
	if err != nil {
		p.log.Warn("quality provider request failed", "request", request, "error", boundedCause(err.Error(), p.secrets))
	}
	return text, err
}

// boundedCause returns what is logged of a provider error: its first line, at
// most maxCauseBytes of it. An SDK can append the response body, which holds
// model text, after a line break. The cut falls between characters, and before
// a secret it would split, because a part of a secret is not redacted.
func boundedCause(text string, secrets []string) string {
	end := strings.IndexAny(text, "\r\n")
	if end < 0 {
		end = len(text)
	}
	if end > maxCauseBytes {
		end = maxCauseBytes
		for end > 0 && !utf8.RuneStart(text[end]) {
			end--
		}
	}
	// Moving the cut back can split another secret, so repeat until it stays.
	for moved := true; moved; {
		moved = false
		for _, secret := range secrets {
			if secret == "" {
				continue // not configured
			}
			from := max(0, end-len(secret)+1)
			if i := strings.Index(text[from:], secret); i >= 0 && from+i < end {
				end, moved = from+i, true
			}
		}
	}
	if end == len(text) {
		return text
	}
	return text[:end] + truncatedSuffix
}

// qualitySettings returns the review settings that decide whether a stored
// result is still valid, each from where the review itself reads it.
func qualitySettings(cfg config.Config) qualityeval.InputSettings {
	return qualityeval.InputSettings{
		ServiceName:        cfg.Service.Name,
		ServiceType:        cfg.Service.Type,
		MaxOutputTokens:    strconv.Itoa(cfg.Providers[cfg.AIProvider].MaxTokens),
		DiffPromptShare:    cfg.DiffPromptShare,
		PromptBudgetFactor: os.Getenv(promptBudgetFactorEnv),
		ModelLimits:        cfg.ModelLimits,
	}
}

// qualityHeader lists the provider, the model and the settings for the report,
// which is in Traditional Chinese.
func qualityHeader(provider, model string, s qualityeval.InputSettings) []qualityeval.HeaderLine {
	return []qualityeval.HeaderLine{
		{Name: "provider", Value: provider},
		{Name: "模型", Value: model},
		{Name: "服務名稱", Value: s.ServiceName},
		{Name: "服務類型", Value: s.ServiceType},
		{Name: "輸出 token 上限", Value: s.MaxOutputTokens},
		{Name: "diff 佔 prompt 的比例", Value: s.DiffPromptShare},
		{Name: "prompt 預算係數", Value: s.PromptBudgetFactor},
		{Name: "模型上限表", Value: s.ModelLimits},
	}
}

// checkStateOutsideProjects refuses a state file inside the projects
// directory. The content of that directory is part of the key of every stored
// result, so a result stored there could make all the others count as missing.
func checkStateOutsideProjects(statePath, projectsDir string) error {
	state, err := resolveExisting(statePath)
	if err != nil {
		return fmt.Errorf("state file %s: %w", statePath, err)
	}
	projects, err := resolveExisting(projectsDir)
	if err != nil {
		return fmt.Errorf("projects directory %s: %w", projectsDir, err)
	}
	rel, err := filepath.Rel(projects, state)
	inside := err == nil && filepath.IsLocal(rel)
	// The names can differ in case only, so existing directories are compared
	// by identity as well.
	if info, err := os.Stat(projects); err == nil {
		for dir := state; !inside && dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
			ancestor, err := os.Stat(dir)
			inside = err == nil && os.SameFile(info, ancestor)
		}
	}
	if inside {
		return fmt.Errorf("the state file %s is inside the projects directory %s; set PROJECTS_DIR to another directory", statePath, projectsDir)
	}
	return nil
}

// resolveExisting returns path as an absolute path with the symlinks of its
// existing part resolved.
func resolveExisting(path string) (string, error) {
	existing, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	missing := ""
	for {
		resolved, err := filepath.EvalSymlinks(existing)
		if err == nil {
			return filepath.Join(resolved, missing), nil
		}
		parent := filepath.Dir(existing)
		if !errors.Is(err, fs.ErrNotExist) || parent == existing {
			return "", err
		}
		existing, missing = parent, filepath.Join(filepath.Base(existing), missing)
	}
}
