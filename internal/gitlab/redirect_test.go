package gitlab

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"mrinspect/internal/config"
	"mrinspect/internal/logger"
)

const redirectFakeToken = "fake-token-for-redirect-test"

// redirectPair starts server A (the GitLab API base) and server B. A answers
// every request with a redirect to target(B). B records the PRIVATE-TOKEN
// header it receives and answers with an empty merge request.
func redirectPair(t *testing.T, sameHost bool) (apiBase string, received func() (string, bool)) {
	t.Helper()
	var got string
	var hit bool
	b := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, hit = r.Header.Get("PRIVATE-TOKEN"), true
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"iid":7}`))
	}))
	t.Cleanup(b.Close)
	var a *httptest.Server
	a = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if sameHost && r.URL.Path != "/final" {
			http.Redirect(w, r, a.URL+"/final", http.StatusFound)
			return
		}
		if sameHost {
			got, hit = r.Header.Get("PRIVATE-TOKEN"), true
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"iid":7}`))
			return
		}
		http.Redirect(w, r, b.URL+"/final", http.StatusFound)
	}))
	t.Cleanup(a.Close)
	return a.URL, func() (string, bool) { return got, hit }
}

func redirectClient(apiBase string) *Client {
	cfg := config.Config{GitLabToken: redirectFakeToken, GitLabAPIBase: apiBase}
	return NewClient(cfg, logger.NewWithWriter(slog.LevelError, "", nopWriter{}))
}

type nopWriter struct{}

func (nopWriter) Write(p []byte) (int, error) { return len(p), nil }

func TestClient_CrossHostRedirectDropsToken(t *testing.T) {
	apiBase, received := redirectPair(t, false)
	if _, err := redirectClient(apiBase).GetMergeRequest(context.Background(), "42", "7"); err != nil {
		t.Fatalf("GetMergeRequest: %v", err)
	}
	tok, hit := received()
	if !hit {
		t.Fatal("redirect target was never reached")
	}
	if tok != "" {
		t.Errorf("redirect target received PRIVATE-TOKEN %q, want none", tok)
	}
}

func TestClient_SameHostRedirectKeepsToken(t *testing.T) {
	apiBase, received := redirectPair(t, true)
	if _, err := redirectClient(apiBase).GetMergeRequest(context.Background(), "42", "7"); err != nil {
		t.Fatalf("GetMergeRequest: %v", err)
	}
	tok, hit := received()
	if !hit {
		t.Fatal("same-host target was never reached")
	}
	if tok != redirectFakeToken {
		t.Errorf("same-host redirect PRIVATE-TOKEN = %q, want it kept", tok)
	}
}

func TestRedirectPolicy(t *testing.T) {
	newReq := func(rawURL string) *http.Request {
		r, err := http.NewRequest(http.MethodGet, rawURL, nil)
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("PRIVATE-TOKEN", redirectFakeToken)
		return r
	}
	for _, tc := range []struct {
		name, from, to string
		wantKept       bool
	}{
		{"same origin", "https://gl.example/a", "https://gl.example/b", true},
		{"other host", "https://gl.example/a", "https://files.example/b", false},
		{"other port", "https://gl.example/a", "https://gl.example:8443/b", false},
		{"https to http downgrade", "https://gl.example/a", "http://gl.example/b", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := newReq(tc.to)
			if err := RedirectPolicy(req, []*http.Request{newReq(tc.from)}); err != nil {
				t.Fatalf("RedirectPolicy: %v", err)
			}
			if kept := req.Header.Get("PRIVATE-TOKEN") != ""; kept != tc.wantKept {
				t.Errorf("token kept = %v, want %v", kept, tc.wantKept)
			}
		})
	}
	via := make([]*http.Request, 10)
	for i := range via {
		via[i] = newReq("https://gl.example/a")
	}
	if err := RedirectPolicy(newReq("https://gl.example/b"), via); err == nil {
		t.Error("want an error after 10 redirects")
	}
}
