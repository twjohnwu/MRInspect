package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"mrinspect/internal/ai"
	"mrinspect/internal/config"
	"mrinspect/internal/gitlab"
	"mrinspect/internal/interfaces"
	"mrinspect/internal/logger"
	"mrinspect/internal/mcpserver"
	"mrinspect/internal/prompt"
)

const (
	mcpReviewTimeout = 600 * time.Second
	mcpNoteByteLimit = 64 << 20
	// mcpResponseByteLimit caps one GitLab MR details or changes response.
	mcpResponseByteLimit = 32 << 20
)

// runMCP starts the stdio MCP server and returns the process exit code. Every
// log line goes to stderr; stdout carries only what the SDK transport writes
// (REQ-01). It returns 0 once stdin closes or ctx ends.
func runMCP(ctx context.Context, stderr io.Writer) int {
	cfg, err := config.Load()
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "mcp: configuration error: %v\n", err)
		return 1
	}
	log := logger.NewRedactingWithWriter(logLevel(cfg), "", stderr, config.CredentialSecrets(cfg))
	installDefaultLogger(log)

	mcpCfg, warns, err := mcpserver.LoadConfig(os.LookupEnv, func() (int, error) {
		return lookupTokenUser(ctx, cfg)
	})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "mcp: invalid configuration: %v\n", err)
		return 1
	}
	for _, w := range warns {
		log.Warn(w)
	}

	mcpserver.RegisterRAGSources(mcpCfg, func(projectID, ref string) {
		registerRAGSources(cfg, projectID, ref)
	})
	deps, cleanup, err := buildMCPDeps(cfg, mcpCfg, log, stderr)
	defer cleanup()
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "mcp: %v\n", err)
		return 1
	}

	srv, err := mcpserver.New(deps)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "mcp: failed to create server: %v\n", err)
		return 1
	}
	log.Info("mcp server starting", "transport", "stdio", "startup_project", mcpCfg.ProjectID != "")
	if err := srv.Run(ctx, &mcp.StdioTransport{}); err != nil && ctx.Err() == nil && !errors.Is(err, io.EOF) {
		_, _ = fmt.Fprintf(stderr, "mcp: server error: %v\n", err)
		return 1
	}
	return 0
}

// buildMCPDeps builds the server dependencies from the loaded configuration.
// The returned cleanup func is never nil and must be called once the server is
// done. RAG and multi-lane wiring exist only for the startup project (REQ-03);
// without one both stay nil and no review installs them. With one, the
// retriever is always set, and the reviewer itself falls back to a single
// review when no lane configuration is found.
func buildMCPDeps(cfg config.Config, mcpCfg mcpserver.Config, log *logger.Logger, stderr io.Writer) (mcpserver.Deps, func(), error) {
	deps := mcpserver.Deps{
		Cfg: cfg,
		MCP: mcpCfg,
		GitLabFor: func(c config.Config, l *logger.Logger) interfaces.IGitLabClient {
			return gitlab.NewClient(c, l, gitlab.WithMaxResponseBytes(mcpResponseByteLimit))
		},
		ProviderFor:   ai.NewProvider,
		LogWriter:     stderr,
		ReviewTimeout: mcpReviewTimeout,
		NoteByteLimit: mcpNoteByteLimit,
	}
	cleanup := func() {}
	if mcpCfg.ProjectID == "" {
		return deps, cleanup, nil
	}
	modelLimits, err := prompt.ModelLimitsFromEnv(cfg.ModelLimits)
	if err != nil {
		return deps, cleanup, fmt.Errorf("model limits configuration error: %w", err)
	}
	const repoRoot = "."
	ragDeps, multi := newReviewRAG(repoRoot, cfg.Projects.Directory, loadResourceRegistry(repoRoot, cfg.Projects.Directory, log), modelLimits)
	cleanup = func() {
		if err := ragDeps.Retriever.Close(); err != nil {
			log.Warn("failed to clean up resolved RAG store", "error", err)
		}
	}
	deps.RAGPath = ragDeps.ReviewPath
	deps.MultiLane = &multi
	return deps, cleanup, nil
}

// lookupTokenUser asks GitLab for the token owner's ID. Its error carries only
// the HTTP status or a generic text: the client's own error can quote the
// request URL and the response body, so neither is passed on. The client logs
// to io.Discard for the same reason.
func lookupTokenUser(ctx context.Context, cfg config.Config) (int, error) {
	client := gitlab.NewClient(cfg, logger.NewWithWriter(slog.LevelError, "", io.Discard))
	author, err := client.CurrentUser(ctx)
	if err != nil {
		var statusErr gitlab.StatusError
		if errors.As(err, &statusErr) {
			return 0, fmt.Errorf("GitLab answered status %d", statusErr.Status)
		}
		return 0, errors.New("GitLab request failed")
	}
	return author.ID, nil
}
