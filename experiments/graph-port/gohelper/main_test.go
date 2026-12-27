// The tests run the built helper in a child process, so they see what the
// Python side sees: exit code, output and files.
package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// testKey stands for the provider credential. It must not show up anywhere.
const testKey = "gohelper-test-credential"

// helperPath is the executable TestMain builds.
var helperPath string

func TestMain(m *testing.M) {
	os.Exit(buildAndRun(m))
}

func buildAndRun(m *testing.M) int {
	dir, err := os.MkdirTemp("", "gohelper-test-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer func() { _ = os.RemoveAll(dir) }()

	helperPath = filepath.Join(dir, "gohelper")
	if out, err := exec.Command("go", "build", "-o", helperPath, ".").CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "build the helper: %v\n%s", err, out)
		return 1
	}
	return m.Run()
}

// countingProxy is a local server that counts the connections made to it and
// answers none.
type countingProxy struct {
	listener net.Listener
	accepted chan struct{} // one value per connection, in the order accepted

	mu    sync.Mutex
	count int
}

func newCountingProxy(t *testing.T) *countingProxy {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	p := &countingProxy{listener: listener, accepted: make(chan struct{}, 64)}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			p.mu.Lock()
			p.count++
			p.mu.Unlock()
			_ = conn.Close()
			p.accepted <- struct{}{}
		}
	}()
	return p
}

func (p *countingProxy) url() string { return "http://" + p.listener.Addr().String() }

// connections returns how many connections were made before the call. It makes
// one of its own and waits until that one is counted: connections are accepted
// in order, so every earlier one is counted by then.
func (p *countingProxy) connections(t *testing.T) int {
	t.Helper()
	conn, err := net.Dial("tcp", p.listener.Addr().String())
	if err != nil {
		t.Fatalf("dial the proxy: %v", err)
	}
	defer func() { _ = conn.Close() }()
	local := 0
	for {
		select {
		case <-p.accepted:
			local++
		case <-time.After(time.Second):
			if local == 0 {
				t.Fatal("the proxy did not accept the probe connection")
			}
			return local - 1
		}
	}
}

// helperRun is the outcome of one run of the helper.
type helperRun struct {
	code   int
	stdout []byte
	stderr []byte
}

// runHelper runs the built helper in dir with env as its whole environment.
func runHelper(t *testing.T, dir string, env []string, args ...string) helperRun {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), helperPath, args...)
	cmd.Dir = dir
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatalf("run the helper: %v", err)
	}
	return helperRun{code: cmd.ProcessState.ExitCode(), stdout: stdout.Bytes(), stderr: stderr.Bytes()}
}

// writeTree writes files, keyed by slash-separated path, under dir.
func writeTree(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// readTree returns the content of every file under dir, keyed by
// slash-separated path. A directory is a key ending in "/". A missing dir is
// empty.
func readTree(t *testing.T, dir string) map[string]string {
	t.Helper()
	tree := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if path == dir && errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil || path == dir {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		if d.IsDir() {
			tree[filepath.ToSlash(rel)+"/"] = ""
			return nil
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		tree[filepath.ToSlash(rel)] = string(content)
		return nil
	})
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	return tree
}
