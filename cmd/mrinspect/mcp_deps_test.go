package main

import (
	"io"
	"log/slog"
	"strings"
	"testing"

	"mrinspect/internal/config"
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
