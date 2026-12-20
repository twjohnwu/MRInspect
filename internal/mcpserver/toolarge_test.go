package mcpserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mrinspect/internal/config"
	"mrinspect/internal/gitlab"
	"mrinspect/internal/interfaces"
	"mrinspect/internal/logger"
)

// TestReviewMR_OversizedGitLabResponseIsTooLarge streams an MR response far
// past the client's byte limit: the client stops reading and the tool returns
// too_large with the fixed message.
func TestReviewMR_OversizedGitLabResponseIsTooLarge(t *testing.T) {
	const chunks, chunkSize = 256, 256 << 10 // 64 MiB offered
	chunk := []byte(strings.Repeat("x", chunkSize))
	var written atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		for range chunks {
			if _, err := w.Write(chunk); err != nil {
				return
			}
			w.(http.Flusher).Flush()
			written.Add(1)
		}
	}))
	defer ts.Close()

	env := newFailureEnv(t)
	env.cfg.GitLabAPIBase = ts.URL
	env.cfg.API.TimeoutMs = 5000
	deps := env.deps()
	deps.GitLabFor = func(c config.Config, l *logger.Logger) interfaces.IGitLabClient {
		return gitlab.NewClient(c, l, gitlab.WithMaxResponseBytes(1<<10))
	}
	srv, err := New(deps)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, stop := context.WithTimeout(context.Background(), 30*time.Second)
	defer stop()

	res, _, err := srv.reviewMR(ctx, reviewMRInput{ProjectID: fixtureProjectID, MRIID: fixtureMRIID})

	if err != nil || res == nil || !res.IsError {
		t.Fatalf("err=%v res=%v, want a tool error", err, res)
	}
	if got, want := resultText(res), "too_large: "+msgTooLarge; got != want {
		t.Errorf("result = %q, want %q", got, want)
	}
	if got := written.Load(); got >= chunks {
		t.Errorf("server wrote all %d chunks; the client should have stopped reading", got)
	}
	if n := srv.store.Len(); n != 0 {
		t.Errorf("store holds %d reviews, want 0", n)
	}
	if recs := completionLogs(env.log); len(recs) != 1 || recs[0]["result"] != "too_large" {
		t.Errorf("completion logs = %v, want one with result too_large", recs)
	}
}

func TestClassify_ResponseTooLarge(t *testing.T) {
	code, msg := classify(gitlab.ErrResponseTooLarge)
	if code != codeTooLarge || msg != msgTooLarge {
		t.Errorf("classify = %q, %q; want %q, %q", code, msg, codeTooLarge, msgTooLarge)
	}
}
