package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mrinspect/internal/config"
	"mrinspect/internal/gitlab"
	"mrinspect/internal/logger"
	"mrinspect/internal/mcpserver"
)

func newMCPDepsForTest(t *testing.T, cfg config.Config, mcpCfg mcpserver.Config) (mcpserver.Deps, error) {
	t.Helper()
	t.Chdir(t.TempDir()) // no resource sets, no stray files in the package directory
	log := logger.NewWithWriter(slog.LevelError, "", io.Discard)
	deps, cleanup, err := buildMCPDeps(cfg, mcpCfg, log, io.Discard)
	if cleanup == nil {
		t.Fatal("cleanup func is nil, want a callable func even on error")
	}
	t.Cleanup(cleanup)
	return deps, err
}

func TestBuildMCPDeps_StartupProjectWiresRAGAndMultiLane(t *testing.T) {
	deps, err := newMCPDepsForTest(t, config.Config{}, mcpserver.Config{ProjectID: "123", RAGRef: "main"})
	if err != nil {
		t.Fatalf("buildMCPDeps: %v", err)
	}
	if deps.RAGPath == nil {
		t.Error("RAGPath is nil with a startup project, want set")
	}
	if deps.MultiLane == nil {
		t.Fatal("MultiLane is nil with a startup project, want set")
	}
	if deps.MultiLane.Retriever == nil {
		t.Error("MultiLane.Retriever is nil, want set")
	}
	if deps.MultiLane.FullLoader == nil {
		t.Error("MultiLane.FullLoader is nil, want set")
	}
	if deps.MultiLane.ModelLimits == nil {
		t.Error("MultiLane.ModelLimits is nil, want the merged defaults")
	}
}

func TestBuildMCPDeps_NoStartupProjectLeavesRAGAndMultiLaneNil(t *testing.T) {
	deps, err := newMCPDepsForTest(t, config.Config{}, mcpserver.Config{})
	if err != nil {
		t.Fatalf("buildMCPDeps: %v", err)
	}
	if deps.RAGPath != nil {
		t.Errorf("RAGPath = %#v without a startup project, want true nil", deps.RAGPath)
	}
	if deps.MultiLane != nil {
		t.Errorf("MultiLane = %#v without a startup project, want nil", deps.MultiLane)
	}
}

func TestBuildMCPDeps_InvalidModelLimitsFailOnlyWithStartupProject(t *testing.T) {
	cfg := config.Config{ModelLimits: "not-a-valid-pair"}

	if _, err := newMCPDepsForTest(t, cfg, mcpserver.Config{ProjectID: "123"}); err == nil {
		t.Error("invalid model limits with a startup project returned nil error, want an error")
	} else if !strings.Contains(err.Error(), "model limits configuration error") {
		t.Errorf("error = %q, want it to name the model limits configuration", err)
	}

	if _, err := newMCPDepsForTest(t, cfg, mcpserver.Config{}); err != nil {
		t.Errorf("invalid model limits without a startup project returned %v, want nil (setting unused)", err)
	}
}

// TestBuildMCPDeps_GitLabClientHasResponseLimit streams an MR response past
// the 32 MiB limit through the client the mcp subcommand builds.
func TestBuildMCPDeps_GitLabClientHasResponseLimit(t *testing.T) {
	chunk := []byte(strings.Repeat("x", 1<<20))
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for range 64 { // 64 MiB offered
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
	}))
	defer ts.Close()

	cfg := config.Config{GitLabAPIBase: ts.URL, GitLabToken: "fake-token"}
	cfg.API.TimeoutMs = 10_000
	deps, err := newMCPDepsForTest(t, cfg, mcpserver.Config{})
	if err != nil {
		t.Fatalf("buildMCPDeps: %v", err)
	}
	gc := deps.GitLabFor(cfg, logger.NewWithWriter(slog.LevelError, "", io.Discard))

	_, err = gc.GetMergeRequest(context.Background(), "1", "2")

	if !errors.Is(err, gitlab.ErrResponseTooLarge) {
		t.Errorf("GetMergeRequest error = %v, want ErrResponseTooLarge", err)
	}
}
