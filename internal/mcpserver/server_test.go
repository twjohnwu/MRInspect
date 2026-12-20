package mcpserver

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"mrinspect/internal/gitlab"
	"mrinspect/internal/testfake"
)

const serverWait = 5 * time.Second

// newTestDeps returns the smallest Deps that New accepts; later tasks extend it.
func newTestDeps() Deps {
	return Deps{ReviewTimeout: time.Second, NoteByteLimit: 1 << 20}
}

// connectServer runs srv over in-memory transports and returns a client session.
func connectServer(t *testing.T, srv *Server) *mcp.ClientSession {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	go func() { _ = srv.Run(ctx, serverTransport) }()

	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0.0.0"}, nil)
	cs, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func newTestSession(t *testing.T) (*Server, *mcp.ClientSession) {
	t.Helper()
	srv, err := New(newTestDeps())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return srv, connectServer(t, srv)
}

// resultText joins the text content of a tool result.
func resultText(res *mcp.CallToolResult) string {
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}

// TestServer_ListsThreeReadOnlyTools covers REQ-02 / S-05.
func TestServer_ListsThreeReadOnlyTools(t *testing.T) {
	_, cs := newTestSession(t)
	ctx, cancel := context.WithTimeout(context.Background(), serverWait)
	defer cancel()

	res, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}

	// THEN the set of tool names is exactly the three tools
	var names []string
	byName := map[string]*mcp.Tool{}
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
		byName[tool.Name] = tool
	}
	slices.Sort(names)
	want := []string{"list_findings", "review_history", "review_mr"}
	if !slices.Equal(names, want) {
		t.Fatalf("tool names: want %v, got %v", want, names)
	}

	for _, name := range want {
		tool := byName[name]
		ann := tool.Annotations
		if ann == nil {
			t.Errorf("%s: annotations missing", name)
			continue
		}
		// AND readOnlyHint is true and destructiveHint is false
		if !ann.ReadOnlyHint {
			t.Errorf("%s: readOnlyHint want true", name)
		}
		if ann.DestructiveHint == nil || *ann.DestructiveHint {
			t.Errorf("%s: destructiveHint want explicit false, got %v", name, ann.DestructiveHint)
		}
		// AND every description contains `untrusted`
		if !strings.Contains(tool.Description, "untrusted") {
			t.Errorf("%s: description lacks %q: %q", name, "untrusted", tool.Description)
		}
	}

	// REQ-02: review_mr is marked openWorldHint=true
	if tool := byName["review_mr"]; tool != nil {
		if tool.Annotations == nil || tool.Annotations.OpenWorldHint == nil || !*tool.Annotations.OpenWorldHint {
			t.Errorf("review_mr: openWorldHint want true")
		}
	}

	// AND review_mr requires project_id and mr_iid, but not mode
	tool := byName["review_mr"]
	if tool == nil || tool.InputSchema == nil {
		t.Fatalf("review_mr: input schema missing")
	}
	raw, err := json.Marshal(tool.InputSchema)
	if err != nil {
		t.Fatalf("marshal review_mr schema: %v", err)
	}
	var schema struct {
		Required []string `json:"required"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatalf("decode review_mr schema: %v", err)
	}
	required := schema.Required
	for _, field := range []string{"project_id", "mr_iid"} {
		if !slices.Contains(required, field) {
			t.Errorf("review_mr: %s must be required, required=%v", field, required)
		}
	}
	if slices.Contains(required, "mode") {
		t.Errorf("review_mr: mode must not be required, required=%v", required)
	}
}

// TestServer_HandlerPanicReturnsInternalError checks that a panicking tool
// handler yields an internal_error tool error and the session keeps answering.
func TestServer_HandlerPanicReturnsInternalError(t *testing.T) {
	logs := &syncBuffer{}
	deps := newTestDeps()
	deps.LogWriter = logs
	srv, err := New(deps)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	calls := 0
	srv.addProbeTool("probe", func(context.Context) (string, error) {
		calls++
		if calls == 1 {
			panic("probe boom")
		}
		return "ok", nil
	})
	cs := connectServer(t, srv)

	ctx, cancel := context.WithTimeout(context.Background(), serverWait)
	defer cancel()

	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "probe", Arguments: map[string]any{}})
	if err != nil {
		t.Fatalf("panicking call: want a tool error result, got protocol error %v", err)
	}
	if !res.IsError {
		t.Fatalf("panicking call: want IsError, got %q", resultText(res))
	}
	if text := resultText(res); !strings.HasPrefix(text, "internal_error") {
		t.Errorf("panicking call: text want prefix internal_error, got %q", text)
	}
	// the panic is logged on one Error line with the value and a stack trace
	// that names the panicking function
	var panicLines int
	for _, line := range strings.Split(logs.String(), "\n") {
		var rec map[string]any
		if json.Unmarshal([]byte(line), &rec) != nil || rec["msg"] != "tool handler panicked" {
			continue
		}
		panicLines++
		if rec["level"] != "ERROR" || rec["panic"] != "probe boom" {
			t.Errorf("panic log level/panic = %v/%v, want ERROR/probe boom", rec["level"], rec["panic"])
		}
		if stack, _ := rec["stack"].(string); !strings.Contains(stack, "TestServer_HandlerPanicReturnsInternalError") {
			t.Errorf("panic log stack = %q, want a non-empty trace naming the probe function", rec["stack"])
		}
	}
	if panicLines != 1 {
		t.Errorf("panic log lines = %d, want 1; log:\n%s", panicLines, logs.String())
	}

	res, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "probe", Arguments: map[string]any{}})
	if err != nil {
		t.Fatalf("next call: %v", err)
	}
	if res.IsError || resultText(res) != "ok" {
		t.Errorf("next call: want ok result, got isError=%v text=%q", res.IsError, resultText(res))
	}
}

// callTool calls tool with args under a deadline of wait and fails the test on
// a protocol error.
func callTool(t *testing.T, cs *mcp.ClientSession, tool string, args map[string]any, wait time.Duration) *mcp.CallToolResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatalf("%s: protocol error %v", tool, err)
	}
	return res
}

// TestServer_SuccessfulReviewWritesNothingToStdout covers REQ-01 / S-02.
// It swaps the process's os.Stdout, so it must not run in parallel.
func TestServer_SuccessfulReviewWritesNothingToStdout(t *testing.T) {
	// GIVEN an empty working directory and an empty AI log directory
	workDir := t.TempDir()
	aiLogDir := t.TempDir()
	t.Chdir(workDir)
	cfg := fixtureConfig(t)
	cfg.API.AILogDir = aiLogDir

	rec := &factoryRecorder{gl: newFixtureGitLab(), reply: fixtureReply}
	rec.gl.DefaultListNotesResponse = testfake.ListNotesResponse{
		Notes: []gitlab.Note{botNote(1, findingsBotID, threeFindings())},
	}
	logs := &syncBuffer{}
	deps := newTestDeps()
	deps.Cfg = cfg
	deps.MCP = Config{BotUserIDs: []int{findingsBotID}}
	deps.GitLabFor = rec.gitLabFor
	deps.ProviderFor = rec.providerFor
	deps.LogWriter = logs
	srv, err := New(deps)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	cs := connectServer(t, srv)

	// AND os.Stdout replaced by a pipe that a goroutine drains
	orig := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	t.Cleanup(func() {
		os.Stdout = orig
		_ = w.Close()
		_ = r.Close()
	})
	drained := make(chan []byte, 1)
	go func() {
		b, _ := io.ReadAll(r)
		drained <- b
	}()
	os.Stdout = w

	// WHEN a successful review_mr, a list_findings and a review_history run
	res, out := callReviewMR(t, cs, map[string]any{"project_id": fixtureProjectID, "mr_iid": fixtureMRIID})
	listRes := callTool(t, cs, "list_findings",
		map[string]any{"project_id": fixtureProjectID, "mr_iid": fixtureMRIID}, serverWait)
	histRes := callTool(t, cs, "review_history",
		map[string]any{"project_id": fixtureProjectID, "mr_iid": fixtureMRIID}, serverWait)

	os.Stdout = orig
	_ = w.Close()
	var wrote []byte
	select {
	case wrote = <-drained:
	case <-time.After(serverWait):
		t.Fatalf("stdout pipe did not drain")
	}

	// the calls really were successful, so the silence below means something
	if res.IsError || out.ReviewID == "" {
		t.Fatalf("review_mr did not succeed: %q", resultText(res))
	}
	if listRes.IsError {
		t.Fatalf("list_findings did not succeed: %q", resultText(listRes))
	}
	if histRes.IsError {
		t.Fatalf("review_history did not succeed: %q", resultText(histRes))
	}

	// THEN the pipe read 0 bytes
	if len(wrote) != 0 {
		t.Errorf("stdout got %d bytes, want 0: %q", len(wrote), wrote)
	}
	// AND neither temp directory holds a new file
	for name, dir := range map[string]string{"working directory": workDir, "AI log directory": aiLogDir} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if len(entries) != 0 {
			names := make([]string, 0, len(entries))
			for _, e := range entries {
				names = append(names, filepath.Join(dir, e.Name()))
			}
			t.Errorf("%s holds new files: %v", name, names)
		}
	}
	// the logs went to the log writer, not nowhere
	if logs.String() == "" {
		t.Errorf("Deps.LogWriter received no log lines")
	}
}

// allowlistEnv is a server with an allowlist and recorders on every outside
// call: the GitLab and provider factories, and the fake GitLab itself.
type allowlistEnv struct {
	rec *factoryRecorder
	srv *Server
	cs  *mcp.ClientSession
}

func newAllowlistEnv(t *testing.T, mcpCfg Config) *allowlistEnv {
	t.Helper()
	rec := &factoryRecorder{gl: newFixtureGitLab(), reply: fixtureReply}
	rec.gl.DefaultListNotesResponse = testfake.ListNotesResponse{
		Notes: []gitlab.Note{botNote(1, findingsBotID, threeFindings())},
	}
	deps := newTestDeps()
	deps.Cfg = fixtureConfig(t)
	deps.MCP = mcpCfg
	deps.GitLabFor = rec.gitLabFor
	deps.ProviderFor = rec.providerFor
	srv, err := New(deps)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return &allowlistEnv{rec: rec, srv: srv, cs: connectServer(t, srv)}
}

// outsideCalls counts every factory call and every call that reached the fake
// GitLab or a fake provider.
func (e *allowlistEnv) outsideCalls() (factories, gitlabCalls, providerCalls int) {
	e.rec.mu.Lock()
	factories = len(e.rec.glCfgs) + len(e.rec.providerCfg)
	for _, p := range e.rec.providers {
		providerCalls += p.GenerateCallCount()
	}
	e.rec.mu.Unlock()
	gl := e.rec.gl
	gitlabCalls = gl.HealthCheckCallCount() + gl.CurrentUserCallCount() + gl.GetMergeRequestCallCount() +
		gl.GetMRChangesCallCount() + gl.ListNotesCallCount() + gl.PostNoteCallCount() +
		gl.UpdateNoteCallCount() + gl.GetMergeBaseCallCount() + gl.CompareCallCount()
	return factories, gitlabCalls, providerCalls
}

// storedCount is the number of reviews held in memory.
func (e *allowlistEnv) storedCount() int {
	e.srv.store.mu.Lock()
	defer e.srv.store.mu.Unlock()
	return len(e.srv.store.order)
}

// requireToolError fails unless res is a tool error whose text is
// "<code>: <non-empty message>".
func requireToolError(t *testing.T, label string, res *mcp.CallToolResult, code string) {
	t.Helper()
	text := resultText(res)
	if !res.IsError || !strings.HasPrefix(text, code+": ") || len(text) <= len(code)+2 {
		t.Errorf("%s: want tool error %q with a message, got isError=%v text=%q", label, code, res.IsError, text)
	}
}

// requireNotError fails when res is a tool error.
func requireNotError(t *testing.T, label string, res *mcp.CallToolResult) {
	t.Helper()
	if res.IsError {
		t.Errorf("%s: want success, got tool error %q", label, resultText(res))
	}
}

// TestServer_AllowlistGatesEveryTool covers REQ-07 / S-18.
func TestServer_AllowlistGatesEveryTool(t *testing.T) {
	const (
		allowedA = "100" // allowed, and the startup project
		allowedB = "101" // allowed, not the startup project
		blocked  = "200"
	)
	mcpCfg := Config{
		ProjectID:       allowedA,
		AllowedProjects: []string{allowedA, allowedB},
		BotUserIDs:      []int{findingsBotID},
	}
	mr := func(project string) map[string]any {
		return map[string]any{"project_id": project, "mr_iid": fixtureMRIID}
	}

	t.Run("blocked project is refused with no outside call", func(t *testing.T) {
		env := newAllowlistEnv(t, mcpCfg)
		// hold the one review permit: review_mr must return without waiting for it
		env.srv.permit <- struct{}{}
		t.Cleanup(func() { <-env.srv.permit })

		// WHEN project_id=200 is used with each tool
		start := time.Now()
		reviewCtx, cancelReview := context.WithTimeout(context.Background(), 2*time.Second)
		reviewRes, reviewErr := env.cs.CallTool(reviewCtx, &mcp.CallToolParams{Name: "review_mr", Arguments: mr(blocked)})
		cancelReview()
		reviewTook := time.Since(start)
		findingsRes := callTool(t, env.cs, "list_findings", mr(blocked), serverWait)
		historyRes := callTool(t, env.cs, "review_history", mr(blocked), serverWait)

		// THEN all three are tool errors project_not_allowed
		if reviewErr != nil {
			t.Errorf("review_mr: no answer while the permit is held: %v", reviewErr)
		} else {
			requireToolError(t, "review_mr", reviewRes, codeProjectNotAllowed)
		}
		requireToolError(t, "list_findings", findingsRes, codeProjectNotAllowed)
		requireToolError(t, "review_history", historyRes, codeProjectNotAllowed)
		// AND review_mr did not wait for the review permit
		if reviewTook > time.Second {
			t.Errorf("review_mr took %v with the permit held, want a prompt return", reviewTook)
		}
		// AND no factory, GitLab or provider call happened, and nothing was stored
		factories, gitlabCalls, providerCalls := env.outsideCalls()
		if factories != 0 || gitlabCalls != 0 || providerCalls != 0 {
			t.Errorf("outside calls factories=%d gitlab=%d provider=%d, want all 0", factories, gitlabCalls, providerCalls)
		}
		if n := env.storedCount(); n != 0 {
			t.Errorf("store holds %d reviews, want 0", n)
		}
	})

	t.Run("the comparison is by string", func(t *testing.T) {
		env := newAllowlistEnv(t, mcpCfg)
		// "0100" is numerically 100 but is not the string "100"
		requireToolError(t, "review_history 0100", callTool(t, env.cs, "review_history", mr("0100"), serverWait), codeProjectNotAllowed)
		requireToolError(t, "list_findings 0100", callTool(t, env.cs, "list_findings", mr("0100"), serverWait), codeProjectNotAllowed)
		if factories, gitlabCalls, providerCalls := env.outsideCalls(); factories+gitlabCalls+providerCalls != 0 {
			t.Errorf("outside calls factories=%d gitlab=%d provider=%d, want all 0", factories, gitlabCalls, providerCalls)
		}
	})

	t.Run("an allowed project works with every tool", func(t *testing.T) {
		env := newAllowlistEnv(t, mcpCfg)
		// the fourth call of S-18 and its two siblings are not tool errors
		requireNotError(t, "review_history 101", callTool(t, env.cs, "review_history", mr(allowedB), serverWait))
		requireNotError(t, "list_findings 101", callTool(t, env.cs, "list_findings", mr(allowedB), serverWait))
		res, out := callReviewMR(t, env.cs, map[string]any{"project_id": allowedB, "mr_iid": fixtureMRIID})
		requireNotError(t, "review_mr 101", res)
		if out.ReviewID == "" {
			t.Errorf("review_mr 101: no review_id in the output")
		}
	})

	t.Run("invalid arguments for a blocked project still give invalid_argument", func(t *testing.T) {
		env := newAllowlistEnv(t, mcpCfg)
		cases := []struct {
			tool string
			args map[string]any
		}{
			{"review_mr", map[string]any{"project_id": blocked, "mr_iid": 0}},
			{"review_mr", map[string]any{"project_id": "20x", "mr_iid": fixtureMRIID}},
			{"review_mr", map[string]any{"project_id": blocked, "mr_iid": fixtureMRIID, "mode": "bogus"}},
			{"list_findings", map[string]any{"project_id": blocked, "mr_iid": 0}},
			{"list_findings", map[string]any{"project_id": blocked, "mr_iid": fixtureMRIID, "severity": "bogus"}},
			{"review_history", map[string]any{"project_id": blocked, "mr_iid": 0}},
			{"review_history", map[string]any{"project_id": "20x", "mr_iid": fixtureMRIID}},
		}
		for _, c := range cases {
			label := c.tool + " " + fmtArgs(c.args)
			requireToolError(t, label, callTool(t, env.cs, c.tool, c.args, serverWait), codeInvalidArgument)
		}
	})

	t.Run("allowlist is checked before the multi rule", func(t *testing.T) {
		env := newAllowlistEnv(t, mcpCfg)
		// blocked and not the startup project: project_not_allowed, not invalid_argument
		res := callTool(t, env.cs, "review_mr", map[string]any{"project_id": blocked, "mr_iid": fixtureMRIID, "mode": "multi"}, serverWait)
		requireToolError(t, "review_mr multi 200", res, codeProjectNotAllowed)
		// allowed but not the startup project: the multi rule still applies
		res = callTool(t, env.cs, "review_mr", map[string]any{"project_id": allowedB, "mr_iid": fixtureMRIID, "mode": "multi"}, serverWait)
		requireToolError(t, "review_mr multi 101", res, codeInvalidArgument)
	})

	t.Run("list_findings by review_id is not gated", func(t *testing.T) {
		env := newAllowlistEnv(t, mcpCfg)
		// a stored review of a project outside the list: it can only have got
		// there before the check existed, so the lookup must still answer it
		id := env.srv.store.Put(storedReview{
			ProjectID: blocked, MRIID: fixtureMRIID, HeadSHA: fixtureHeadSHA, Mode: modeSingle,
			Findings: availableResult(threeFindings()),
		})
		res := callTool(t, env.cs, "list_findings", map[string]any{"review_id": id}, serverWait)
		requireNotError(t, "list_findings review_id", res)
		if factories, gitlabCalls, providerCalls := env.outsideCalls(); factories+gitlabCalls+providerCalls != 0 {
			t.Errorf("outside calls factories=%d gitlab=%d provider=%d, want all 0", factories, gitlabCalls, providerCalls)
		}
	})

	t.Run("an unset allowlist gates nothing", func(t *testing.T) {
		env := newAllowlistEnv(t, Config{BotUserIDs: []int{findingsBotID}})
		requireNotError(t, "review_history", callTool(t, env.cs, "review_history", mr(blocked), serverWait))
		requireNotError(t, "list_findings", callTool(t, env.cs, "list_findings", mr(blocked), serverWait))
		res, out := callReviewMR(t, env.cs, map[string]any{"project_id": blocked, "mr_iid": fixtureMRIID})
		requireNotError(t, "review_mr", res)
		if out.ReviewID == "" {
			t.Errorf("review_mr: no review_id in the output")
		}
	})
}

// fmtArgs renders args as JSON for a failure label.
func fmtArgs(args map[string]any) string {
	b, err := json.Marshal(args)
	if err != nil {
		return "?"
	}
	return string(b)
}
