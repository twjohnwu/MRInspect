package mcpserver

import (
	"context"
	"io"
	"log/slog"
	"reflect"
	"testing"

	"mrinspect/internal/config"
	"mrinspect/internal/interfaces"
	"mrinspect/internal/logger"
)

// TestReadOnlyGitLab_WritesNeverReachTheClient calls every write method of the
// GitLab interface through the wrapper and counts what reaches the fake.
func TestReadOnlyGitLab_WritesNeverReachTheClient(t *testing.T) {
	fake := newFixtureGitLab()
	var gl interfaces.IGitLabClient = readOnlyGitLab{IGitLabClient: fake}
	ctx := context.Background()

	if _, err := gl.PostNote(ctx, fixtureProjectID, "7", "body"); err == nil {
		t.Errorf("PostNote error = nil, want the read-only error")
	}
	if _, err := gl.UpdateNote(ctx, fixtureProjectID, "7", 1, "body"); err == nil {
		t.Errorf("UpdateNote error = nil, want the read-only error")
	}
	if n := fake.PostNoteCallCount(); n != 0 {
		t.Errorf("fake PostNote calls = %d, want 0", n)
	}
	if n := fake.UpdateNoteCallCount(); n != 0 {
		t.Errorf("fake UpdateNote calls = %d, want 0", n)
	}
	// Reads still pass through.
	if _, err := gl.GetMergeRequest(ctx, fixtureProjectID, "7"); err != nil {
		t.Errorf("GetMergeRequest through the wrapper: %v", err)
	}
	if n := fake.GetMergeRequestCallCount(); n != 1 {
		t.Errorf("fake GetMergeRequest calls = %d, want 1", n)
	}
}

// TestReadOnlyGitLab_EveryWriteMethodIsWrapped fails when IGitLabClient gains a
// method that looks like a write and the wrapper does not override it.
func TestReadOnlyGitLab_EveryWriteMethodIsWrapped(t *testing.T) {
	// The write methods of interfaces.IGitLabClient; a new interface method
	// must be added here or to the read list, which forces a decision.
	writes := map[string]bool{"PostNote": true, "UpdateNote": true}
	reads := map[string]bool{
		"HealthCheck": true, "CurrentUser": true, "GetMergeRequest": true, "GetMRChanges": true,
		"GetMergeBase": true, "Compare": true, "ListNotes": true, "ListNotesBounded": true,
	}
	typ := reflect.TypeFor[interfaces.IGitLabClient]()
	for i := range typ.NumMethod() {
		name := typ.Method(i).Name
		if !writes[name] && !reads[name] {
			t.Errorf("IGitLabClient method %s is neither in the write nor in the read list", name)
		}
	}
}

// TestNewCallGitLab_ReturnsTheReadOnlyWrapper checks that the client a call
// receives from the factory cannot write.
func TestNewCallGitLab_ReturnsTheReadOnlyWrapper(t *testing.T) {
	fake := newFixtureGitLab()
	deps := newTestDeps()
	deps.GitLabFor = func(config.Config, *logger.Logger) interfaces.IGitLabClient { return fake }
	gl := newCallGitLab(deps, config.Config{}, logger.NewWithWriter(slog.LevelError, "", io.Discard))
	if _, err := gl.PostNote(context.Background(), fixtureProjectID, "7", "body"); err == nil {
		t.Errorf("PostNote error = nil, want the read-only error")
	}
	if n := fake.PostNoteCallCount(); n != 0 {
		t.Errorf("fake PostNote calls = %d, want 0", n)
	}
}
