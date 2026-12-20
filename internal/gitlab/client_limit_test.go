package gitlab

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"mrinspect/internal/config"
)

// streamingServer answers every request with a body of up to chunks*chunkSize
// bytes and counts the chunks it managed to write before the client went away.
func streamingServer(t *testing.T, chunks, chunkSize int, written *atomic.Int32) *httptest.Server {
	t.Helper()
	chunk := []byte(strings.Repeat("x", chunkSize))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		flusher, _ := w.(http.Flusher)
		for range chunks {
			if _, err := w.Write(chunk); err != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
			written.Add(1)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestClient_ResponseLimitStopsReading(t *testing.T) {
	const chunks, chunkSize = 256, 256 << 10 // 64 MiB offered
	calls := map[string]func(*Client) error{
		"GetMergeRequest": func(c *Client) error { _, err := c.GetMergeRequest(context.Background(), "1", "2"); return err },
		"GetMRChanges":    func(c *Client) error { _, err := c.GetMRChanges(context.Background(), "1", "2"); return err },
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			var written atomic.Int32
			srv := streamingServer(t, chunks, chunkSize, &written)
			client := newTestClient(srv.URL)
			client.maxResponseBytes = 1 << 10

			err := call(client)
			if !errors.Is(err, ErrResponseTooLarge) {
				t.Fatalf("error = %v, want ErrResponseTooLarge", err)
			}
			if got := written.Load(); got >= chunks {
				t.Errorf("server wrote all %d chunks; the client should stop reading near the limit", got)
			}
		})
	}
}

func TestClient_ResponseLimitDefaultUnlimited(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"title":"` + strings.Repeat("a", 1<<20) + `"}`))
	}))
	defer srv.Close()
	mr, err := newTestClient(srv.URL).GetMergeRequest(context.Background(), "1", "2")
	if err != nil || len(mr.Title) != 1<<20 {
		t.Fatalf("unlimited client: err = %v, title bytes = %d", err, len(mr.Title))
	}
}

func TestClient_WithMaxResponseBytesOption(t *testing.T) {
	c := NewClient(config.Config{}, nil, WithMaxResponseBytes(5))
	if c.maxResponseBytes != 5 {
		t.Fatalf("maxResponseBytes = %d, want 5", c.maxResponseBytes)
	}
}
