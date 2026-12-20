package mcpserver

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestReviewMR_WaitQueueIsBounded holds the review permit and starts six
// calls: four may wait, the other two return busy at once.
func TestReviewMR_WaitQueueIsBounded(t *testing.T) {
	env := newFailureEnv(t)
	srv, err := New(env.deps())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	srv.permit <- struct{}{} // another review is running

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	const calls = 6
	type outcome struct {
		code, text string
	}
	results := make(chan outcome, calls)
	var wg sync.WaitGroup
	for range calls {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, _, err := srv.reviewMR(ctx, reviewMRInput{ProjectID: fixtureProjectID, MRIID: fixtureMRIID})
			if err != nil || res == nil {
				t.Errorf("reviewMR err=%v res=%v, want a tool error", err, res)
				return
			}
			text := resultText(res)
			code, _, _ := strings.Cut(text, ":")
			results <- outcome{code, text}
		}()
	}

	// The two calls beyond the queue return without the permit being freed.
	var busy []outcome
	deadline := time.After(5 * time.Second)
	for len(busy) < calls-maxQueuedReviews {
		select {
		case o := <-results:
			if o.code != "busy" {
				t.Fatalf("a call ended with %q before the queue was cancelled, want only busy", o.text)
			}
			busy = append(busy, o)
		case <-deadline:
			t.Fatalf("only %d calls returned busy within 5s, want %d", len(busy), calls-maxQueuedReviews)
		}
	}
	for _, o := range busy {
		if o.text != "busy: another review is running and the wait queue is full" {
			t.Errorf("busy text = %q", o.text)
		}
	}
	if n := srv.waiting(); n != maxQueuedReviews {
		t.Errorf("waiting = %d, want %d", n, maxQueuedReviews)
	}

	// Cancelling releases the four waiters; none of them ever got the permit.
	cancel()
	wg.Wait()
	close(results)
	for o := range results {
		if o.code != "cancelled" {
			t.Errorf("a waiting call ended with %q, want cancelled", o.text)
		}
	}
	got := map[string]int{}
	for _, rec := range completionLogs(env.log) {
		got[rec["result"].(string)]++
	}
	if got["busy"] != 2 || got["cancelled"] != 4 || len(completionLogs(env.log)) != calls {
		t.Errorf("completion logs by result = %v, want busy=2 cancelled=4 and one line per call", got)
	}
}
