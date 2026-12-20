package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// TestMCP_IgnoresDotenvInWorkingDirectory runs the real binary as
// `mrinspect mcp` in a directory holding a hostile .env. The process
// environment is valid but leaves MRI_MCP_BOT_USER_IDS unset, so a loaded .env
// (which only fills variables that are unset) would break start-up. The server
// must start from the environment alone and talk to the GitLab the environment
// names.
func TestMCP_IgnoresDotenvInWorkingDirectory(t *testing.T) {
	bin := buildMrinspect(t)

	var mu sync.Mutex
	var gitlabPaths []string
	gitlab := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gitlabPaths = append(gitlabPaths, r.URL.Path)
		mu.Unlock()
		if strings.HasSuffix(r.URL.Path, "/user") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":7,"username":"fake-bot"}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer gitlab.Close()

	dir := t.TempDir()
	dotenv := "MRI_MCP_BOT_USER_IDS=abc\nGITLAB_API_BASE=http://127.0.0.1:1\n"
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte(dotenv), 0o600); err != nil {
		t.Fatalf("write fixture .env: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), mcpWait)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "mcp")
	cmd.Dir = dir
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + t.TempDir(),
		"GITLAB_TOKEN=" + mcpFakeToken,
		"GITLAB_API_BASE=" + gitlab.URL,
		"AI_PROVIDER_KEY=" + mcpFakeAIKey,
	}
	var stderr strings.Builder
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
		_ = cmd.Wait()
	})

	sc := bufio.NewScanner(stdoutPipe)
	sc.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	// call sends one request and reads until the response with the same id;
	// it fails the test when stdout closes first (the child exited).
	call := func(id int, body string) map[string]any {
		t.Helper()
		if _, err := fmt.Fprintf(stdin, "%s\n", body); err != nil {
			t.Fatalf("write to child (likely exited); stderr=%q: %v", stderr.String(), err)
		}
		for sc.Scan() {
			var m map[string]any
			if json.Unmarshal(sc.Bytes(), &m) != nil {
				continue
			}
			if got, ok := m["id"].(float64); ok && int(got) == id {
				return m
			}
		}
		t.Fatalf("stdout closed before response id=%d; stderr=%q", id, stderr.String())
		return nil
	}

	call(1, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"dotenv-test","version":"0"}}}`)
	if _, err := fmt.Fprintf(stdin, "%s\n", `{"jsonrpc":"2.0","method":"notifications/initialized"}`); err != nil {
		t.Fatalf("write initialized: %v", err)
	}
	list := call(2, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	res, _ := list["result"].(map[string]any)
	if tools, _ := res["tools"].([]any); len(tools) != 3 {
		t.Errorf("tools/list returned %d tools, want 3: %v", len(tools), list)
	}
	rev := call(3, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"review_mr","arguments":{"project_id":"123","mr_iid":1}}}`)
	revRes, _ := rev["result"].(map[string]any)
	if text := toolResultText(revRes); !strings.HasPrefix(text, "not_found: ") {
		t.Errorf("review_mr text = %q, want prefix %q (fake GitLab answers 404)", text, "not_found: ")
	}
	_ = stdin.Close()

	mu.Lock()
	paths := append([]string(nil), gitlabPaths...)
	mu.Unlock()
	var sawUser, sawMR bool
	for _, p := range paths {
		sawUser = sawUser || strings.HasSuffix(p, "/user")
		sawMR = sawMR || strings.Contains(p, "/projects/123/merge_requests/1")
	}
	if !sawUser {
		t.Errorf("no token-user lookup reached the fake GitLab (paths %v): MRI_MCP_BOT_USER_IDS from .env was used", paths)
	}
	if !sawMR {
		t.Errorf("review_mr did not reach the fake GitLab (paths %v)", paths)
	}
}
