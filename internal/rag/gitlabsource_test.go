package rag_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"mrinspect/internal/rag"
)

func TestPackageSource_DownloadsPinnedVersion(t *testing.T) {
	const version = "2026.08.29"
	bytes := []byte("package store")
	config := testGitLabConfig("", t.TempDir())
	source := rag.NewPackageSource(&config)
	server := newIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("PRIVATE-TOKEN") != "test-token" {
			t.Errorf("PRIVATE-TOKEN = %q", r.Header.Get("PRIVATE-TOKEN"))
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		want := "/projects/42/packages/generic/rag-index/" + version + "/mrinspect-rag.sqlite"
		if r.URL.Path != want {
			t.Errorf("path = %q, want %q", r.URL.Path, want)
		}
		_, _ = w.Write(bytes)
	}))
	defer server.Close()
	config.APIBase = server.URL

	got, err := source.Resolve(context.Background(), rag.SourceRequest{PackageVersion: version, MaxBytes: 1024})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	written, err := os.ReadFile(got.Path)
	if err != nil {
		t.Fatalf("read downloaded candidate: %v", err)
	}
	if string(written) != string(bytes) || got.SHA256 != gitLabDigest(bytes) || got.Version != version {
		t.Fatalf("candidate = %#v, bytes = %q", got, written)
	}
	if got.PublisherProjectID != "42" {
		t.Fatalf("PublisherProjectID = %q, want project ID", got.PublisherProjectID)
	}
}

func TestArtifactSource_DownloadsLatest(t *testing.T) {
	bytes := []byte("artifact store")
	config := testGitLabConfig("", t.TempDir())
	source := rag.NewArtifactSource(&config)
	server := newIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("PRIVATE-TOKEN") != "test-token" {
			t.Errorf("PRIVATE-TOKEN = %q", r.Header.Get("PRIVATE-TOKEN"))
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path != "/projects/42/jobs/artifacts/main/raw/mrinspect-rag.sqlite" || r.URL.Query().Get("job") != "rag-index" {
			t.Errorf("artifact request = %s", r.URL.String())
		}
		_, _ = w.Write(bytes)
	}))
	defer server.Close()
	config.APIBase = server.URL

	got, err := source.Resolve(context.Background(), rag.SourceRequest{MaxBytes: 1024})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	written, err := os.ReadFile(got.Path)
	if err != nil {
		t.Fatalf("read downloaded candidate: %v", err)
	}
	if string(written) != string(bytes) || got.SHA256 != gitLabDigest(bytes) {
		t.Fatalf("candidate = %#v, bytes = %q", got, written)
	}
}

func TestGitLabSources_RespectByteCapAndTimeout(t *testing.T) {
	t.Run("package honors context deadline", func(t *testing.T) {
		config := testGitLabConfig("", t.TempDir())
		source := rag.NewPackageSource(&config)
		server := newIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
		}))
		defer server.Close()
		config.APIBase = server.URL
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
		defer cancel()
		_, err := source.Resolve(ctx, rag.SourceRequest{MaxBytes: 1024})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Resolve error = %v, want context deadline", err)
		}
	})

	t.Run("artifact streams no more than MaxBytes", func(t *testing.T) {
		config := testGitLabConfig("", t.TempDir())
		source := rag.NewArtifactSource(&config)
		server := newIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(strings.Repeat("x", 1025)))
		}))
		defer server.Close()
		config.APIBase = server.URL
		_, err := source.Resolve(context.Background(), rag.SourceRequest{MaxBytes: 1024})
		if err == nil || !strings.Contains(strings.ToLower(err.Error()), "byte") {
			t.Fatalf("Resolve error = %v, want source byte-cap failure", err)
		}
	})
}

func testGitLabConfig(apiBase, dir string) rag.GitLabSourceConfig {
	return rag.GitLabSourceConfig{
		APIBase: apiBase, Token: "test-token", ProjectID: "42", PackageName: "rag-index",
		ArtifactRef: "main", ArtifactJob: "rag-index", StoreName: "mrinspect-rag.sqlite",
		DownloadDir: dir,
	}
}

func newIPv4Server(t *testing.T, handler http.Handler) *httptest.Server {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &httptest.Server{Config: &http.Server{Handler: handler}, Listener: listener}
	server.Start()
	return server
}

func gitLabDigest(bytes []byte) string {
	sum := sha256.Sum256(bytes)
	return fmt.Sprintf("%x", sum)
}

// redirectTargets starts server A, which redirects every request to server B
// (or, when sameHost, to its own /final path). The returned func reports the
// PRIVATE-TOKEN header the final server saw and whether it was reached.
func redirectTargets(t *testing.T, sameHost bool) (apiBase string, received func() (string, bool)) {
	t.Helper()
	var got string
	var hit bool
	final := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, hit = r.Header.Get("PRIVATE-TOKEN"), true
		_, _ = w.Write([]byte("store-bytes"))
	})
	b := newIPv4Server(t, final)
	t.Cleanup(b.Close)
	var a *httptest.Server
	a = newIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !sameHost {
			http.Redirect(w, r, b.URL+"/final", http.StatusFound)
			return
		}
		if r.URL.Path == "/final" {
			final.ServeHTTP(w, r)
			return
		}
		http.Redirect(w, r, a.URL+"/final", http.StatusFound)
	}))
	t.Cleanup(a.Close)
	return a.URL, func() (string, bool) { return got, hit }
}

func TestGitLabSources_RedirectTokenPolicy(t *testing.T) {
	for _, tc := range []struct {
		name      string
		sameHost  bool
		wantToken string
	}{
		{"cross-host redirect drops the token", false, ""},
		{"same-host redirect keeps the token", true, "test-token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			apiBase, received := redirectTargets(t, tc.sameHost)
			config := testGitLabConfig(apiBase, t.TempDir())
			if _, err := rag.NewArtifactSource(&config).Resolve(context.Background(), rag.SourceRequest{MaxBytes: 1024}); err != nil {
				t.Fatalf("Resolve: %v", err)
			}
			tok, hit := received()
			if !hit {
				t.Fatal("final server was never reached")
			}
			if tok != tc.wantToken {
				t.Errorf("final server PRIVATE-TOKEN = %q, want %q", tok, tc.wantToken)
			}
		})
	}
}
