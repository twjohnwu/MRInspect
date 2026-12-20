package gitlab

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"mrinspect/internal/config"
	"mrinspect/internal/logger"
)

// newFastRetryClient builds a client that retries twice with 1ms delays so
// always-500 cases exhaust their retries quickly.
func newFastRetryClient(apiBase string) *Client {
	return NewClient(config.Config{
		GitLabToken:   "test-token",
		GitLabAPIBase: apiBase,
		API: config.APIConfig{
			TimeoutMs:       1_000,
			RetryAttempts:   2,
			RetryDelayMs:    1,
			MaxRetryDelayMs: 1,
		},
	}, logger.New(slog.LevelError, ""))
}

// TestClient_ErrorsExposeHTTPStatus covers REQ-08 / S-19.
func TestClient_ErrorsExposeHTTPStatus(t *testing.T) {
	const mrPath = "/projects/42/merge_requests/7"
	cases := []struct {
		name       string
		status     int
		body       string
		wantMRErr  string
		wantNoteEr string
	}{
		{
			name: "404", status: http.StatusNotFound, body: `{"message":"404 Not found"}`,
			wantMRErr:  `GetMergeRequest: gitlab API error 404: {"message":"404 Not found"}`,
			wantNoteEr: `ListNotes: gitlab API error 404: {"message":"404 Not found"}`,
		},
		{
			name: "403", status: http.StatusForbidden, body: `{"message":"403 Forbidden"}`,
			wantMRErr:  `GetMergeRequest: gitlab API error 403: {"message":"403 Forbidden"}`,
			wantNoteEr: `ListNotes: gitlab API error 403: {"message":"403 Forbidden"}`,
		},
		{
			name: "500 retries exhausted", status: http.StatusInternalServerError, body: `boom`,
			wantMRErr:  "GetMergeRequest: gitlab: exceeded retry attempts for " + mrPath,
			wantNoteEr: "ListNotes: gitlab: exceeded retry attempts for " + mrPath + "/notes",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			client := newFastRetryClient(server.URL)

			_, mrErr := client.GetMergeRequest(context.Background(), "42", "7")
			_, noteErr := client.ListNotes(context.Background(), "42", "7")

			for _, got := range []struct {
				op   string
				err  error
				want string
			}{
				{"GetMergeRequest", mrErr, tc.wantMRErr},
				{"ListNotes", noteErr, tc.wantNoteEr},
			} {
				if got.err == nil {
					t.Fatalf("%s: want error, got nil", got.op)
				}
				var se StatusError
				if !errors.As(got.err, &se) {
					t.Errorf("%s: errors.As StatusError failed for %v", got.op, got.err)
				} else if se.Status != tc.status {
					t.Errorf("%s: status: want %d, got %d", got.op, tc.status, se.Status)
				}
				if got.err.Error() != got.want {
					t.Errorf("%s: Error(): want %q, got %q", got.op, got.want, got.err.Error())
				}
			}
			if tc.status == http.StatusNotFound && !strings.Contains(mrErr.Error(), "gitlab API error 404: ") {
				t.Errorf("GetMergeRequest 404 error %q lacks %q", mrErr.Error(), "gitlab API error 404: ")
			}
		})
	}
}

func noteListServer(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return server
}

// TestClient_ListNotesBoundedStopsAtLimit covers REQ-05 (client side of the
// 64 MiB note response cap) and the REQ-08 error types on the bounded path.
func TestClient_ListNotesBoundedStopsAtLimit(t *testing.T) {
	const page = `[{"id":11,"body":"first","author":{"username":"review-bot"}}]`
	pagedHandler := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("page") == "" {
			w.Header().Set("X-Next-Page", "2")
			_, _ = w.Write([]byte(page))
			return
		}
		_, _ = w.Write([]byte(`[{"id":12,"body":"second","author":{"username":"alice"}}]`))
	}

	t.Run("over limit", func(t *testing.T) {
		server := noteListServer(t, pagedHandler)
		client := newFastRetryClient(server.URL)
		_, err := client.ListNotesBounded(context.Background(), "42", "7", int64(len(page)+10))
		if !errors.Is(err, ErrNotesTooLarge) {
			t.Fatalf("want ErrNotesTooLarge, got %v", err)
		}
	})

	t.Run("under limit equals ListNotes", func(t *testing.T) {
		server := noteListServer(t, pagedHandler)
		client := newFastRetryClient(server.URL)
		want, err := client.ListNotes(context.Background(), "42", "7")
		if err != nil || len(want) != 2 {
			t.Fatalf("ListNotes() = %+v, %v", want, err)
		}
		got, err := client.ListNotesBounded(context.Background(), "42", "7", 1<<20)
		if err != nil {
			t.Fatalf("ListNotesBounded() error: %v", err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("ListNotesBounded() = %+v, want %+v", got, want)
		}
	})

	t.Run("404 carries status", func(t *testing.T) {
		server := noteListServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"404 Not found"}`))
		})
		client := newFastRetryClient(server.URL)
		_, err := client.ListNotesBounded(context.Background(), "42", "7", 1<<20)
		var se StatusError
		if !errors.As(err, &se) || se.Status != http.StatusNotFound {
			t.Fatalf("want StatusError 404, got %v", err)
		}
	})

	requestErrCases := []struct {
		name    string
		handler http.HandlerFunc
		closed  bool
	}{
		{name: "unreachable server", closed: true},
		{name: "non-JSON body", handler: func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("<html>not json</html>"))
		}},
		{name: "page cap exceeded", handler: func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Next-Page", "2")
			_, _ = w.Write([]byte(`[]`))
		}},
	}
	for _, tc := range requestErrCases {
		t.Run(tc.name, func(t *testing.T) {
			handler := tc.handler
			if handler == nil {
				handler = func(w http.ResponseWriter, r *http.Request) {}
			}
			server := httptest.NewServer(handler)
			if tc.closed {
				server.Close()
			} else {
				defer server.Close()
			}
			client := newFastRetryClient(server.URL)
			_, err := client.ListNotesBounded(context.Background(), "42", "7", 1<<20)
			var re RequestError
			if !errors.As(err, &re) {
				t.Fatalf("want RequestError, got %v", fmt.Sprint(err))
			}
		})
	}
}
