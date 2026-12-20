package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	mcpFakeToken = "test-token-s01-gitlab"
	mcpFakeAIKey = "test-ai-key-s01-provider"
	mcpWait      = 20 * time.Second
	mcpExitWait  = 5 * time.Second
)

// TestMCP_StdoutCarriesOnlyProtocolFrames runs the real binary as
// `mrinspect mcp` against a fake GitLab that answers 404 to everything and
// checks that stdout holds only JSON-RPC frames (REQ-01 / S-01).
func TestMCP_StdoutCarriesOnlyProtocolFrames(t *testing.T) {
	bin := buildMrinspect(t)

	var mu sync.Mutex
	var gitlabPaths []string
	gitlab := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gitlabPaths = append(gitlabPaths, r.URL.Path)
		mu.Unlock()
		http.NotFound(w, r)
	}))
	defer gitlab.Close()

	ctx, cancel := context.WithTimeout(context.Background(), mcpWait)
	defer cancel()

	cmd := exec.CommandContext(ctx, bin, "mcp")
	cmd.Dir = t.TempDir() // empty: no .env can be picked up
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + t.TempDir(),
		"GITLAB_TOKEN=" + mcpFakeToken,
		"GITLAB_API_BASE=" + gitlab.URL,
		"AI_PROVIDER_KEY=" + mcpFakeAIKey,
		"MRI_MCP_BOT_USER_IDS=7",
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("stdin pipe: %v", err)
	}
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start child: %v", err)
	}
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
	})

	// Read every stdout line; the channel closes when stdout does.
	var stdoutAll bytes.Buffer
	lines := make(chan string, 64)
	go func() {
		defer close(lines)
		sc := bufio.NewScanner(stdoutPipe)
		sc.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
		for sc.Scan() {
			mu.Lock()
			stdoutAll.WriteString(sc.Text() + "\n")
			mu.Unlock()
			lines <- sc.Text()
		}
	}()

	send := func(msg string) {
		t.Helper()
		if _, err := stdin.Write([]byte(msg + "\n")); err != nil {
			t.Fatalf("write to child stdin (child likely exited): %v", err)
		}
	}
	// recvID returns the response frame for the given request id.
	recvID := func(id int) map[string]any {
		t.Helper()
		for {
			select {
			case line, ok := <-lines:
				if !ok {
					t.Fatalf("stdout closed before response id=%d; stderr=%q", id, stderr.String())
				}
				var m map[string]any
				if err := json.Unmarshal([]byte(line), &m); err != nil {
					continue // asserted on below, over the full capture
				}
				if got, ok := m["id"].(float64); ok && int(got) == id {
					return m
				}
			case <-ctx.Done():
				t.Fatalf("timed out waiting for response id=%d", id)
			}
		}
	}

	send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"s01-test","version":"0"}}}`)
	recvID(1)
	send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)

	send(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	list := recvID(2)
	var names []string
	if res, ok := list["result"].(map[string]any); ok {
		tools, _ := res["tools"].([]any)
		for _, tl := range tools {
			if m, ok := tl.(map[string]any); ok {
				n, _ := m["name"].(string)
				names = append(names, n)
			}
		}
	}
	sort.Strings(names)
	if got, want := strings.Join(names, ","), "list_findings,review_history,review_mr"; got != want {
		t.Errorf("tools/list names = %q, want %q", got, want)
	}

	send(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"review_mr","arguments":{"project_id":"123","mr_iid":1}}}`)
	call := recvID(3)
	res, _ := call["result"].(map[string]any)
	if isErr, _ := res["isError"].(bool); !isErr {
		t.Errorf("review_mr result isError = false, want true: %v", call)
	}
	if text := toolResultText(res); !strings.HasPrefix(text, "not_found: ") {
		t.Errorf("review_mr error text = %q, want prefix %q", text, "not_found: ")
	}

	// Close stdin only after the review_mr response arrived.
	_ = stdin.Close()
	waitErr := make(chan error, 1)
	go func() {
		for range lines { // drain until stdout closes
		}
		waitErr <- cmd.Wait()
	}()
	select {
	case err := <-waitErr:
		if err != nil {
			t.Errorf("child exit after stdin close: %v, want exit 0", err)
		}
	case <-time.After(mcpExitWait):
		t.Fatalf("child still running %s after stdin closed", mcpExitWait)
	}

	// Every stdout line is a JSON-RPC 2.0 frame.
	mu.Lock()
	out := stdoutAll.String()
	paths := append([]string(nil), gitlabPaths...)
	mu.Unlock()
	if strings.TrimSpace(out) == "" {
		t.Error("stdout is empty, want protocol frames")
	}
	for _, line := range strings.Split(out, "\n") {
		if line == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil || m["jsonrpc"] != "2.0" {
			t.Errorf("stdout line is not a JSON-RPC 2.0 frame: %q", line)
		}
	}

	// stderr carries log output; neither stream leaks the fake secrets.
	if strings.TrimSpace(stderr.String()) == "" {
		t.Error("stderr is empty, want at least one log line")
	}
	for name, stream := range map[string]string{"stdout": out, "stderr": stderr.String()} {
		for _, secret := range []string{mcpFakeToken, mcpFakeAIKey} {
			if strings.Contains(stream, secret) {
				t.Errorf("%s contains secret value %q", name, secret)
			}
		}
	}

	// MRI_MCP_BOT_USER_IDS is set, so no token-user lookup may happen (REQ-01).
	for _, p := range paths {
		if strings.HasSuffix(p, "/user") {
			t.Errorf("unexpected token-user lookup: %s", p)
		}
	}
}

// toolResultText joins the text content items of a tools/call result.
func toolResultText(res map[string]any) string {
	var b strings.Builder
	items, _ := res["content"].([]any)
	for _, it := range items {
		if m, ok := it.(map[string]any); ok {
			s, _ := m["text"].(string)
			b.WriteString(s)
		}
	}
	return b.String()
}

// buildMrinspect compiles the real binary into a temp dir.
func buildMrinspect(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	root := wd
	for {
		if _, err := os.Stat(filepath.Join(root, "go.mod")); err == nil {
			break
		}
		parent := filepath.Dir(root)
		if parent == root {
			t.Fatalf("go.mod not found above %s", wd)
		}
		root = parent
	}
	bin := filepath.Join(t.TempDir(), "mrinspect")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	build := exec.CommandContext(ctx, "go", "build", "-o", bin, "./cmd/mrinspect")
	build.Dir = root
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	return bin
}
