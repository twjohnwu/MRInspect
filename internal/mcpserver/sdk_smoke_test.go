package mcpserver

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const smokeWait = 3 * time.Second

const panicChildEnv = "MCPSERVER_SMOKE_PANIC_CHILD"

type smokeInput struct {
	Name string `json:"name"`
}

type smokeOutput struct {
	Echo string `json:"echo"`
}

// connectSmoke wires a client to a server over in-memory transports and
// registers one tool named "smoke" backed by handler.
func connectSmoke(t *testing.T, handler mcp.ToolHandlerFor[smokeInput, smokeOutput]) *mcp.ClientSession {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	server := mcp.NewServer(&mcp.Implementation{Name: "smoke-server", Version: "0.0.0"}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "smoke", Description: "smoke tool"}, handler)

	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatalf("server connect: %v", err)
	}
	t.Cleanup(func() { _ = serverSession.Close() })

	client := mcp.NewClient(&mcp.Implementation{Name: "smoke-client", Version: "0.0.0"}, nil)
	clientSession, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	t.Cleanup(func() { _ = clientSession.Close() })
	return clientSession
}

func echoHandler(_ context.Context, _ *mcp.CallToolRequest, in smokeInput) (*mcp.CallToolResult, smokeOutput, error) {
	return nil, smokeOutput{Echo: in.Name}, nil
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

func TestSDKSmoke_ListTools(t *testing.T) {
	cs := connectSmoke(t, echoHandler)
	ctx, cancel := context.WithTimeout(context.Background(), smokeWait)
	defer cancel()

	res, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if len(res.Tools) != 1 {
		t.Fatalf("tools: want 1, got %d", len(res.Tools))
	}
}

// TestSDKSmoke_ConcurrentCalls records whether two in-flight calls on one
// session run their handlers at the same time.
func TestSDKSmoke_ConcurrentCalls(t *testing.T) {
	started := make(chan string, 2)
	release := make(chan struct{})
	cs := connectSmoke(t, func(ctx context.Context, _ *mcp.CallToolRequest, in smokeInput) (*mcp.CallToolResult, smokeOutput, error) {
		started <- in.Name
		select {
		case <-release:
		case <-ctx.Done():
		}
		return nil, smokeOutput{Echo: in.Name}, nil
	})

	done := make(chan error, 2)
	for _, name := range []string{"a", "b"} {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 4*smokeWait)
			defer cancel()
			_, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "smoke", Arguments: map[string]any{"name": name}})
			done <- err
		}()
	}

	concurrent := true
	for range 2 {
		select {
		case <-started:
		case <-time.After(smokeWait):
			concurrent = false
		}
		if !concurrent {
			break
		}
	}
	close(release)
	for range 2 {
		select {
		case err := <-done:
			if err != nil {
				t.Logf("call returned error: %v", err)
			}
		case <-time.After(2 * smokeWait):
			t.Log("a call did not return after release")
		}
	}
	t.Logf("RECORDED (b) concurrent handlers on one session: %s", yesNo(concurrent))
}

// TestSDKSmoke_CancelPropagates records whether cancelling the client context
// of an in-flight call cancels the handler's context.
func TestSDKSmoke_CancelPropagates(t *testing.T) {
	started := make(chan struct{})
	handlerCancelled := make(chan struct{})
	cs := connectSmoke(t, func(ctx context.Context, _ *mcp.CallToolRequest, _ smokeInput) (*mcp.CallToolResult, smokeOutput, error) {
		close(started)
		select {
		case <-ctx.Done():
			close(handlerCancelled)
		case <-time.After(2 * smokeWait):
		}
		return nil, smokeOutput{}, nil
	})

	callCtx, cancelCall := context.WithCancel(context.Background())
	defer cancelCall()
	callDone := make(chan error, 1)
	go func() {
		_, err := cs.CallTool(callCtx, &mcp.CallToolParams{Name: "smoke", Arguments: map[string]any{"name": "x"}})
		callDone <- err
	}()

	select {
	case <-started:
	case <-time.After(smokeWait):
		t.Fatal("handler never started")
	}
	cancelCall()

	propagated := false
	select {
	case <-handlerCancelled:
		propagated = true
	case <-time.After(smokeWait):
	}
	select {
	case err := <-callDone:
		t.Logf("RECORDED client call result after cancel: %v", err)
	case <-time.After(2 * smokeWait):
		t.Log("client call did not return after cancel")
	}
	t.Logf("RECORDED (c) client cancel cancels handler ctx: %s", yesNo(propagated))
}

// TestSDKSmoke_PanicRecovery records whether a panicking handler leaves the
// server able to answer the next call. The SDK may not recover panics, which
// would kill the test binary, so the panic runs in a child process.
func TestSDKSmoke_PanicRecovery(t *testing.T) {
	if os.Getenv(panicChildEnv) == "1" {
		runPanicChild(t)
		return
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestSDKSmoke_PanicRecovery$", "-test.v", "-test.count=1")
	cmd.Env = append(os.Environ(), panicChildEnv+"=1")
	out, err := cmd.CombinedOutput()
	text := string(out)
	switch {
	case strings.Contains(text, "CHILD next call answered"):
		t.Logf("RECORDED (d) server answers next call after handler panic: yes")
	case err != nil && strings.Contains(text, "panic"):
		t.Logf("RECORDED (d) server answers next call after handler panic: no (process crashed)")
	default:
		t.Logf("RECORDED (d) server answers next call after handler panic: no (err=%v)", err)
	}
	t.Logf("child output tail: %s", tail(text, 600))
}

func runPanicChild(t *testing.T) {
	cs := connectSmoke(t, func(_ context.Context, _ *mcp.CallToolRequest, in smokeInput) (*mcp.CallToolResult, smokeOutput, error) {
		if in.Name == "boom" {
			panic("smoke panic")
		}
		return nil, smokeOutput{Echo: in.Name}, nil
	})

	ctx, cancel := context.WithTimeout(context.Background(), smokeWait)
	defer cancel()
	_, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "smoke", Arguments: map[string]any{"name": "boom"}})
	t.Logf("CHILD panicking call returned err=%v", err)

	ctx2, cancel2 := context.WithTimeout(context.Background(), smokeWait)
	defer cancel2()
	res, err := cs.CallTool(ctx2, &mcp.CallToolParams{Name: "smoke", Arguments: map[string]any{"name": "ok"}})
	if err != nil || res == nil || res.IsError {
		t.Logf("CHILD next call failed: err=%v", err)
		return
	}
	t.Log("CHILD next call answered")
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}
