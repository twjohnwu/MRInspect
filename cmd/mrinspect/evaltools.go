package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"mrinspect/internal/ai"
	"mrinspect/internal/config"
	"mrinspect/internal/mcpserver"
	"mrinspect/internal/toolselecteval"
)

const (
	// toolQuestionsPath is the question set shipped with the repository.
	toolQuestionsPath = "eval/tool-prompts.yaml"
	// toolStatePath holds the raw model answers between invocations.
	toolStatePath = ".mrinspect-eval/tool-selection.jsonl"
	// toolRunsPerQuestion is how many times each question is asked.
	toolRunsPerQuestion = 3
)

// runToolSelectionEval runs `mrinspect eval -tools` and returns the process
// exit code: 0 only when every requested run completed and the report was
// written. It sends at most one request per run and writes no conversation
// log; the question set is loaded before any provider exists.
func runToolSelectionEval(ctx context.Context, opts toolselecteval.Options, tools []mcpserver.ToolDefinition) int {
	cfg, err := config.LoadForEval()
	if err != nil {
		fmt.Fprintln(os.Stderr, "evaluation configuration error:", err)
		return 1
	}
	cfg.API.RetryAttempts = 1
	cfg.API.DisableSDKRetry = true
	cfg.API.AILogDir = ""
	log := newCILogger(cfg, os.Stdout)
	installDefaultLogger(log)

	questions, err := toolselecteval.LoadQuestions(toolQuestionsPath, tools)
	if err != nil {
		log.Error("tool-selection question set invalid", "error", err)
		return 1
	}
	provider, err := ai.NewProvider(cfg, log)
	if err != nil {
		log.Error("failed to initialize AI provider", "provider", cfg.AIProvider, "error", err)
		return 1
	}
	turnProvider, ok := provider.(ai.TurnProvider)
	if !ok {
		log.Error("AI provider does not support tool calling", "provider", cfg.AIProvider)
		return 1
	}

	model := cfg.Providers[cfg.AIProvider].Model
	result, runErr := toolselecteval.Run(ctx, opts, toolselecteval.Deps{
		Provider:     turnProvider,
		ProviderName: string(cfg.AIProvider),
		Model:        model,
		Tools:        tools,
		Questions:    questions,
		Runs:         toolRunsPerQuestion,
		StatePath:    toolStatePath,
		Now:          time.Now,
		Sleep:        sleepContext,
		Log:          log.Slog(),
	})
	if runErr != nil {
		log.Error("tool-selection evaluation stopped", "error", runErr)
	}

	names := make([]string, len(tools))
	for i, t := range tools {
		names[i] = t.Name
	}
	text, complete := toolselecteval.BuildReport(toolselecteval.Header{
		GeneratedAt:     time.Now().UTC(),
		Provider:        string(cfg.AIProvider),
		Model:           model,
		RunsPerQuestion: toolRunsPerQuestion,
		ToolsHash:       toolselecteval.ToolsHash(tools),
		ToolNames:       names,
		Questions:       len(questions),
	}, result, opts)
	if err := os.MkdirAll(filepath.Dir(opts.ReportPath), 0o755); err != nil {
		log.Error("cannot create report directory", "error", err)
		return 1
	}
	if err := toolselecteval.WriteReport(opts.ReportPath, text, complete); err != nil {
		log.Error("cannot write report", "error", err)
		return 1
	}
	log.Info("tool-selection report written", "path", toolselecteval.ReportFilePath(opts.ReportPath, complete), "complete", complete, "incomplete_runs", result.Incomplete())

	if runErr != nil || result.Incomplete() > 0 {
		return 1
	}
	return 0
}

// sleepContext waits for d or until ctx ends, whichever comes first.
func sleepContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
