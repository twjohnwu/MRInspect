package mcpserver

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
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
	srv, err := New(newTestDeps())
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

	res, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "probe", Arguments: map[string]any{}})
	if err != nil {
		t.Fatalf("next call: %v", err)
	}
	if res.IsError || resultText(res) != "ok" {
		t.Errorf("next call: want ok result, got isError=%v text=%q", res.IsError, resultText(res))
	}
}
