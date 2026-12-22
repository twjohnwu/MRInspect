package qualityeval

import (
	"bytes"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mrinspect/internal/logger"
)

// loggedRun runs f with every review completing and returns what Run logged.
func loggedRun(t *testing.T, f *stateFixture) string {
	t.Helper()
	var log bytes.Buffer
	f.deps.Logger = logger.NewWithWriter(slog.LevelInfo, "", &log)
	checkFinished(t, f.run(t.Context(), completes))
	return log.String()
}

// TestRun_LogsThePlanBeforeTheFirstReview reads the log from inside the first
// review, which an operator has to be able to do with a run still going.
func TestRun_LogsThePlanBeforeTheFirstReview(t *testing.T) {
	f := newStateFixture(t, 1, 1)
	var log bytes.Buffer
	f.deps.Logger = logger.NewWithWriter(slog.LevelInfo, "", &log)
	reviews := 0
	checkFinished(t, f.run(t.Context(), func(n int) (ReviewOutcome, error) {
		reviews++
		if !strings.Contains(log.String(), "quality reviews planned") {
			t.Errorf("review %d was sent before the counts were logged: %q", n, log.String())
		}
		return completes(n)
	}))
	if reviews != 1 {
		t.Errorf("%d reviews, want 1", reviews)
	}
}

// checkReuseLines checks the counts line and, when stale is not zero, the one
// warning about stored results that no longer match.
func checkReuseLines(t *testing.T, log string, requested, reused, toSend, stale int) {
	t.Helper()
	counts := fmt.Sprintf(`"level":"INFO","msg":"quality reviews planned","requested":%d,"reused":%d,"to_send":%d}`,
		requested, reused, toSend)
	if !strings.Contains(log, counts) {
		t.Errorf("log lacks %s:\n%s", counts, log)
	}
	warnings := 0
	if stale > 0 {
		warnings = 1
		warn := fmt.Sprintf(`"msg":"stored quality results do not match the current inputs; their reviews will be sent again",`+
			`"records":%d,"changed":"settings, case content, or files under the projects directory"`, stale)
		if !strings.Contains(log, warn) {
			t.Errorf("log lacks %s:\n%s", warn, log)
		}
	}
	if n := strings.Count(log, `"level":"WARN"`); n != warnings {
		t.Errorf("%d warnings, want %d:\n%s", n, warnings, log)
	}
}

func TestRun_LogsWhatIsReused(t *testing.T) {
	f := newStateFixture(t, 2, 3)
	checkReuseLines(t, loggedRun(t, f), 6, 0, 6, 0)
	checkReuseLines(t, loggedRun(t, f), 6, 6, 0, 0)

	registry := filepath.Join(f.deps.ProjectsDir, "registry.yaml")
	content, err := os.ReadFile(registry)
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, registry, string(content)+"# edited\n")
	checkReuseLines(t, loggedRun(t, f), 6, 0, 6, 6)

	// The old lines are still in the state file, but nothing is sent again.
	checkReuseLines(t, loggedRun(t, f), 6, 6, 0, 0)
}

// TestRun_OtherRequestsAreNotStale changes what the run asks for, not the
// inputs: results of another model or mode are not warned about.
func TestRun_OtherRequestsAreNotStale(t *testing.T) {
	f := newStateFixture(t, 1, 1)
	loggedRun(t, f)

	f.deps.Model, f.deps.Settings.ServiceName = "other-model", "other-service"
	checkReuseLines(t, loggedRun(t, f), 1, 0, 1, 0)

	f.modes, f.deps.Settings.ServiceType = []string{modeReflect}, "frontend"
	checkReuseLines(t, loggedRun(t, f), 1, 0, 1, 0)
}
