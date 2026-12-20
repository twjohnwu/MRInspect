package main

import (
	"io"
	"log/slog"

	"mrinspect/internal/config"
	"mrinspect/internal/logger"
	"mrinspect/internal/rag"
	"mrinspect/internal/rag/resources"
	"mrinspect/internal/ragwire"
	"mrinspect/internal/reviewer"
)

// logLevel maps the configured log level to a slog level.
func logLevel(cfg config.Config) slog.Level {
	if cfg.LogLevel == "debug" {
		return slog.LevelDebug
	}
	return slog.LevelInfo
}

// registerRAGSources registers the built-in RAG sources and storage backends
// for one project and artifact ref. The review, eval and mcp paths share it.
func registerRAGSources(cfg config.Config, projectID, artifactRef string) {
	rag.RegisterBuiltinSources(rag.BuiltinSourcesConfig{GitLab: rag.GitLabSourceConfig{
		APIBase: cfg.GitLabAPIBase, Token: cfg.GitLabToken, ProjectID: projectID,
		PackageName: "rag-index", ArtifactRef: artifactRef, ArtifactJob: "rag-index",
		StoreName: "mrinspect-rag.sqlite",
	}})
	ragwire.RegisterBuiltinBackends()
}

// loadResourceRegistry loads the RAG resource sets under repoRoot, or from the
// absolute projectsDir when the operator set one. A failure is logged and
// leaves an empty registry, as the review path always did.
func loadResourceRegistry(repoRoot, projectsDir string, log *logger.Logger) resources.Registry {
	registry, err := resources.LoadWithProjectsDir(repoRoot, projectsDir, "")
	if err != nil {
		log.Warn("failed to load RAG resource sets", "error", err)
	}
	return registry
}

// newReviewRAG builds the production RAG dependencies and the multi-lane path
// that shares their retriever. The caller closes deps.Retriever.
func newReviewRAG(repoRoot, projectsDir string, registry resources.Registry, modelLimits map[string]int) (ragwire.ProductionReviewDependencies, reviewer.MultiLaneReviewPath) {
	deps := ragwire.NewProductionReviewDependencies(ragwire.ReviewPathConfig{
		ResolverConfig: rag.DefaultResolverConfig(),
		ResourceSets:   registry.Sets,
	})
	return deps, reviewer.MultiLaneReviewPath{
		RepoRoot:         repoRoot,
		ProjectsDir:      projectsDir,
		ResourceRegistry: registry,
		Retriever:        deps.Retriever,
		FullLoader:       deps.FullLoader,
		ModelLimits:      modelLimits,
	}
}

// newCILogger builds the logger of the review and eval paths, writing to w.
// It redacts the same credentials as the mcp logger: lane failure detail goes
// to this log, and upstream error text can echo a credential.
func newCILogger(cfg config.Config, w io.Writer) *logger.Logger {
	return logger.NewRedactingWithWriter(logLevel(cfg), cfg.MetricsFile, w, config.CredentialSecrets(cfg))
}

// installDefaultLogger makes log the process default slog logger, so records
// from packages that log through the default (the project loader, ragwire)
// get the same level, format, stream and credential redaction. It runs before
// any loader does.
func installDefaultLogger(log *logger.Logger) {
	slog.SetDefault(log.Slog())
}
