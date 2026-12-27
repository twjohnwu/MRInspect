package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"time"

	"mrinspect/internal/ai"
	"mrinspect/internal/config"
	"mrinspect/internal/lane"
	"mrinspect/internal/logger"
	"mrinspect/internal/project"
	"mrinspect/internal/qualityeval"
)

const (
	// defaultCasesPath and defaultDiffDir are the case set `mrinspect eval
	// -quality` reads.
	defaultCasesPath = "eval/quality-cases.yaml"
	defaultDiffDir   = "eval/quality-cases"
	// repoRoot is where the review itself loads the lanes from; the helper runs
	// in the repository root, as the quality eval does.
	repoRoot = "."
)

// setup is what a subcommand that reads the case set starts from.
type setup struct {
	cfg   config.Config
	cases []qualityeval.Case
	lanes []lane.Lane // every declared lane, in declared order
	log   *logger.Logger
	args  []string // the arguments after the options
}

// loadSetup parses the -cases and -diffs options of the subcommand name and
// loads the config, the case set and the lanes. It wants exactly positional
// arguments after the options. It reads no .env.
func loadSetup(name string, args []string, positional int, stderr io.Writer) (setup, error) {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(stderr)
	casesPath := flags.String("cases", defaultCasesPath, "case list file")
	diffDir := flags.String("diffs", defaultDiffDir, "directory of the case diffs")
	if err := flags.Parse(args); err != nil {
		return setup{}, fmt.Errorf("%w: %w", errUsage, err)
	}
	if flags.NArg() != positional {
		return setup{}, errUsage
	}

	cfg, err := config.LoadForEval()
	if err != nil {
		return setup{}, fmt.Errorf("configuration: %w", err)
	}
	// Installed before any loader runs, so that what the loaders log through the
	// default logger goes to stderr too.
	log := logger.NewWithWriter(slog.LevelWarn, "", stderr)
	slog.SetDefault(log.Slog())

	cases, err := qualityeval.LoadCasesWithConfig(&cfg, *casesPath, *diffDir)
	if err != nil {
		return setup{}, fmt.Errorf("case set: %w", err)
	}
	lanes, err := loadLanes(cfg)
	if err != nil {
		return setup{}, fmt.Errorf("lanes: %w", err)
	}
	return setup{cfg: cfg, cases: cases, lanes: lanes, log: log, args: flags.Args()}, nil
}

// enabledLaneIDs returns the ids of the enabled lanes in declared order.
func (s setup) enabledLaneIDs() []string {
	var ids []string
	for _, l := range s.lanes {
		if l.Enabled {
			ids = append(ids, l.ID)
		}
	}
	return ids
}

// review runs one review of c in mode against provider, which is one of the
// fake providers of this command.
func (s setup) review(ctx context.Context, provider ai.Provider, c qualityeval.Case, mode string) (qualityeval.ReviewOutcome, error) {
	return qualityeval.ReviewOnce(ctx, qualityeval.ReviewDeps{
		Cfg:         &s.cfg,
		Provider:    provider,
		ProjectsDir: s.cfg.Projects.Directory,
		// No interval: nothing is sent, so there is nothing to pace.
		Pacer: qualityeval.NewPacer(0, time.Now, func(ctx context.Context, _ time.Duration) error {
			return ctx.Err()
		}),
		Logger: s.log,
	}, c, mode)
}

// evaluate runs the quality eval in multi mode on cases, runs times each, with
// review in place of a provider and the results of statePath reused.
func (s setup) evaluate(ctx context.Context, review qualityeval.ReviewFunc, statePath string, cases []qualityeval.Case, runs int) (qualityeval.RunResult, error) {
	return qualityeval.Run(ctx, qualityeval.RunDeps{
		Review:      review,
		StatePath:   statePath,
		Provider:    string(s.cfg.AIProvider),
		Model:       s.cfg.Providers[s.cfg.AIProvider].Model,
		Settings:    qualityeval.SettingsFromConfig(s.cfg),
		ProjectsDir: s.cfg.Projects.Directory,
		Runs:        runs,
		Now:         time.Now,
		Logger:      s.log,
	}, cases, []string{multiMode})
}

// loadLanes loads the lanes as the multi review does: those of the service's
// system, with that system's overlay.
func loadLanes(cfg config.Config) ([]lane.Lane, error) {
	profile, err := project.NewLoaderInRoot(cfg.Projects, repoRoot).LoadProfile(cfg.Service.Name, cfg.Service.Type)
	if err != nil {
		return nil, err
	}
	registry, err := lane.LoadWithProjectsDir(repoRoot, cfg.Projects.Directory, profile.SystemDirectory)
	if err != nil {
		return nil, err
	}
	return registry.Lanes, nil
}
