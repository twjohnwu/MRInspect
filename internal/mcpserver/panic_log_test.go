package mcpserver

import (
	"context"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"mrinspect/internal/config"
	"mrinspect/internal/interfaces"
	"mrinspect/internal/logger"
)

const panicToken = "fake-panic-canary-token"

// TestGuarded_PanicValueIsRedactedInTheLog panics with a message that carries
// the configured GitLab token; the log line must show the marker, not the token.
func TestGuarded_PanicValueIsRedactedInTheLog(t *testing.T) {
	logs := &syncBuffer{}
	deps := newTestDeps()
	deps.Cfg = config.Config{GitLabToken: panicToken}
	deps.LogWriter = logs
	srv, err := New(deps)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	srv.addProbeTool("probe", func(context.Context) (string, error) {
		panic("upstream said: bad token " + panicToken)
	})
	cs := connectServer(t, srv)
	ctx, cancel := context.WithTimeout(context.Background(), serverWait)
	defer cancel()

	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "probe", Arguments: map[string]any{}})
	if err != nil || !res.IsError {
		t.Fatalf("err=%v res=%v, want an internal_error tool result", err, res)
	}

	out := logs.String()
	if strings.Contains(out, panicToken) {
		t.Errorf("log carries the token:\n%s", out)
	}
	if !strings.Contains(out, "tool handler panicked") || !strings.Contains(out, "upstream said: bad token [redacted]") {
		t.Errorf("log lacks the panic line with the redaction marker:\n%s", out)
	}
	if strings.Contains(resultText(res), panicToken) {
		t.Errorf("tool result carries the token: %q", resultText(res))
	}
}

// TestReviewMR_PanicWritesOneInternalErrorCompletionLog: a panic anywhere in
// the review ends in internal_error and exactly one completion line.
func TestReviewMR_PanicWritesOneInternalErrorCompletionLog(t *testing.T) {
	env := newFailureEnv(t)
	deps := env.deps()
	deps.GitLabFor = func(config.Config, *logger.Logger) interfaces.IGitLabClient {
		panic("factory exploded")
	}
	srv, err := New(deps)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	cs := connectServer(t, srv)

	res, _ := callReviewMR(t, cs, map[string]any{"project_id": fixtureProjectID, "mr_iid": fixtureMRIID})

	if !res.IsError || !strings.HasPrefix(resultText(res), "internal_error: ") {
		t.Fatalf("result = %q, want an internal_error tool error", resultText(res))
	}
	recs := completionLogs(env.log)
	if len(recs) != 1 || recs[0]["result"] != "internal_error" {
		t.Errorf("completion logs = %v, want exactly one with result internal_error", recs)
	}
}
