package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"mrinspect/internal/ai"
	"mrinspect/internal/config"
	"mrinspect/internal/diff"
	"mrinspect/internal/enrich"
	mrerrors "mrinspect/internal/errors"
	"mrinspect/internal/evalrun"
	"mrinspect/internal/gitlab"
	"mrinspect/internal/interfaces"
	"mrinspect/internal/mcpserver"
	"mrinspect/internal/project"
	"mrinspect/internal/prompt"
	"mrinspect/internal/ragcmd"
	"mrinspect/internal/retrievaleval"
	"mrinspect/internal/reviewer"
	"mrinspect/internal/toolselecteval"
	"mrinspect/internal/validator"
)

func main() {
	ctx := context.Background()
	path, args := ragcmd.Dispatch(os.Args[1:])
	if path == ragcmd.PathMCP {
		// mcp takes its settings from the process environment only: a .env in
		// the working directory may belong to an untrusted checkout.
		mcpCtx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
		code := runMCP(mcpCtx, os.Stderr)
		stop()
		os.Exit(code)
	}
	for _, n := range config.LoadDotenv(".env") {
		fmt.Fprintf(os.Stderr, "warning: malformed .env line %d (content withheld)\n", n)
	}
	if path == ragcmd.PathIndex {
		cfg, err := config.LoadForIndex()
		if err != nil {
			slog.Error("index configuration error", "error", err)
			os.Exit(1)
		}
		system, err := ragcmd.SystemDirectory(cfg)
		if err != nil {
			slog.Error("index project load failed", "error", err)
			os.Exit(1)
		}
		opts, err := ragcmd.ParseOptions(args, system, os.Stdout)
		if err != nil {
			if errors.Is(err, flag.ErrHelp) {
				os.Exit(0)
			}
			slog.Error("index arguments error", "error", err)
			os.Exit(1)
		}
		exitCode, _, err := ragcmd.RunIndex(ctx, opts)
		if err != nil {
			slog.Error("index error", "error", err)
		}
		os.Exit(exitCode)
	}
	if path == ragcmd.PathEval {
		if err := evalrun.CIGuard(); err != nil {
			slog.Error("evaluation refused", "error", err)
			os.Exit(1)
		}
		toolDefs, err := mcpserver.ToolDefinitions(ctx)
		if err != nil {
			slog.Error("evaluation failed to list tools", "error", err)
			os.Exit(1)
		}
		toolNames := make([]string, len(toolDefs))
		for i, d := range toolDefs {
			toolNames[i] = d.Name
		}
		toolOpts, isToolsRun, err := toolselecteval.ParseOptions(args, toolNames)
		if err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return
			}
			slog.Error("evaluation arguments error", "error", err)
			os.Exit(1)
		}
		if isToolsRun {
			// Ctrl-C cancels the run so the incomplete report is still written.
			toolsCtx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
			code := runToolSelectionEval(toolsCtx, toolOpts, toolDefs)
			stop()
			os.Exit(code)
		}
		if toolOpts.Quality {
			// Ctrl-C cancels the run so the incomplete report is still written.
			qualityCtx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
			code := runQualityEval(qualityCtx, args, toolNames)
			stop()
			os.Exit(code)
		}
		flags := flag.NewFlagSet("eval", flag.ContinueOnError)
		fixturesDir := flags.String("fixtures", "eval/fixtures", "directory containing evaluation fixtures")
		reportPath := flags.String("report", "eval/REPORT.md", "evaluation report output path")
		retrieval := flags.Bool("retrieval", false, "run the offline retrieval-quality check instead of the review evaluation")
		storePath := flags.String("store", ".rag/mrinspect-rag.sqlite", "sqlite store used by the retrieval check")
		modes := flags.String("modes", "", "comma-separated review modes to run: single,multi,reflect (default all)")
		if err := flags.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return
			}
			slog.Error("evaluation arguments error", "error", err)
			os.Exit(1)
		}
		parsedModes, err := evalrun.ParseModes(*modes)
		if err != nil {
			slog.Error("evaluation arguments error", "error", err)
			os.Exit(1)
		}
		if *retrieval {
			report := *reportPath
			reportPassed := false
			fixturesPassed := false
			flags.Visit(func(f *flag.Flag) {
				if f.Name == "report" {
					reportPassed = true
				}
				if f.Name == "fixtures" {
					fixturesPassed = true
				}
			})
			if !reportPassed {
				report = "eval/RETRIEVAL.md"
			}
			cfg, err := config.LoadForIndex()
			if err != nil {
				slog.Error("retrieval evaluation configuration error", "error", err)
				os.Exit(1)
			}
			if err := retrievaleval.Run(ctx, retrievaleval.Options{
				RepoRoot:    ".",
				FixturesDir: ragcmd.EvalFixturesDir(*retrieval, fixturesPassed, *fixturesDir),
				GoldenPath:  "eval/retrieval-golden.yaml",
				StorePath:   *storePath,
				ReportPath:  report,
				Embedding:   cfg.RAGEmbedding,
				Progress:    os.Stdout,
			}); err != nil {
				slog.Error("retrieval evaluation failed", "error", err)
				os.Exit(1)
			}
			slog.Info("retrieval evaluation report written", "path", report)
			return
		}

		cfg, err := config.LoadForEval()
		if err != nil {
			slog.Error("evaluation configuration error", "error", err)
			os.Exit(1)
		}
		log := newCILogger(cfg, os.Stdout)
		installDefaultLogger(log)
		v := validator.New(cfg)
		registerRAGSources(cfg, v.GetProjectID(), v.GetTargetBranch())
		runOpts := []evalrun.RunOption{}
		if len(parsedModes) > 0 {
			runOpts = append(runOpts, evalrun.WithModes(parsedModes...))
		}
		if err := evalrun.RunWithConfig(ctx, *fixturesDir, *reportPath, cfg, log, runOpts...); err != nil {
			log.Error("evaluation failed", "error", err)
			os.Exit(1)
		}
		return
	}

	cfg, err := config.Load()
	if err != nil {
		slog.Error("configuration error", "error", err)
		os.Exit(1)
	}

	log := newCILogger(cfg, os.Stdout)
	installDefaultLogger(log)

	aiProvider, err := ai.NewProvider(cfg, log)
	if err != nil {
		log.Error("failed to initialize AI provider", "provider", cfg.AIProvider, "error", err)
		os.Exit(1)
	}

	v := validator.New(cfg)
	registerRAGSources(cfg, v.GetProjectID(), v.GetTargetBranch())
	repoRoot := "."
	resourceRegistry := loadResourceRegistry(repoRoot, cfg.Projects.Directory, log)
	gitlabClient := gitlab.NewClient(cfg, log)

	localFetcher := diff.NewLocalDiffFetcher(log)
	apiFetcher := diff.NewAPIDiffFetcher(gitlabClient, v.GetProjectID(), v.GetMRIID(), log)

	var diffFetcher interfaces.IDiffFetcher
	if cfg.CrossRepo.Enabled {
		diffFetcher = apiFetcher
	} else {
		diffFetcher = diff.NewFallbackDiffFetcher(localFetcher, apiFetcher, log)
	}

	modelLimits, err := prompt.ModelLimitsFromEnv(cfg.ModelLimits)
	if err != nil {
		log.Error("model limits configuration error", "error", err)
		os.Exit(1)
	}

	projectLoader := project.NewLoaderInRoot(cfg.Projects, repoRoot)
	promptComposer := prompt.NewComposer()
	errHandler := mrerrors.NewHandler(cfg, log)

	r := reviewer.New(cfg, gitlabClient, aiProvider, diffFetcher,
		projectLoader, promptComposer, v, errHandler, log)
	productionRAG, multiLane := newReviewRAG(repoRoot, cfg.Projects.Directory, resourceRegistry, modelLimits)
	defer func() {
		if err := productionRAG.Retriever.Close(); err != nil {
			log.Warn("failed to clean up resolved RAG store", "error", err)
		}
	}()
	r.SetRAGReviewPath(productionRAG.ReviewPath)
	r.SetMultiLaneReviewPath(multiLane)

	if cfg.Enrichment.Enabled && !cfg.CrossRepo.Enabled {
		exec, err := enrich.NewForRoot(repoRoot, enrich.Limits{
			MaxCalls:    cfg.Enrichment.MaxCalls,
			ResultBytes: cfg.Enrichment.ResultBytes,
			ToolTimeout: cfg.Enrichment.ToolTimeout,
		})
		if err != nil {
			log.Error("failed to resolve enrichment repo root", "error", err)
			os.Exit(1)
		}
		r.SetEnrichment(exec)
		if cfg.Enrichment.RemoteState == "enabled" {
			log.Info("enrichment: remote state enabled; OpenAI retains stored responses per its data policy (documented 30 days)")
		}
	} else if cfg.Enrichment.Enabled {
		log.Warn("enrichment: disabled in cross-repo trigger mode (working directory is not the reviewed checkout)")
	}

	r.Run(ctx)
}
