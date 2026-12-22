package qualityeval

import (
	"context"
	"errors"
	"fmt"
	"html"
	"maps"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"mrinspect/internal/ai"
	"mrinspect/internal/config"
)

// TestReview_MarkerInBodyIsNotAMarker covers REQ-02: review-unit rules without a
// scenario row. Skip markers count only in the footer of the review text. The
// multi case with the fallback marker is the next test.
func TestReview_MarkerInBodyIsNotAMarker(t *testing.T) {
	clearReviewEnv(t)
	note := "The code prints these lines:\n\n" + markerDroppedForBudget + "x.go_\n\n" +
		markerDiffUnavailable + "y.go_\n\nBoth are its own output."
	reply := structuredReply(note, oneFinding)
	cfg := reviewConfig(oneLane().write(t), t.TempDir())

	// The outcome does not carry the review text, so look at it through the tool:
	// without both markers at a line start the check below would prove nothing.
	srv, err := newReviewServer(reviewSettings(*cfg), plainCase(t), &fakeModel{reply: always(reply, nil)}, 0, 1)
	if err != nil {
		t.Fatalf("newReviewServer: %v", err)
	}
	result, toolError := callReviewTool(t.Context(), srv, modeSingle)
	if toolError != "" {
		t.Fatalf("tool error %q", toolError)
	}
	for _, marker := range []string{markerDroppedForBudget, markerDiffUnavailable} {
		if !strings.Contains(result.ReviewText, "\n"+marker) {
			t.Fatalf("fixture: no line starts with %q in %q", marker, result.ReviewText)
		}
	}

	got := review(t, cfg, &fakeModel{reply: always(reply, nil)}, plainCase(t), modeSingle)
	if !got.Complete || got.Reason != "" {
		t.Errorf("Complete = %t, Reason = %q, want true, empty", got.Complete, got.Reason)
	}
}

// TestReview_LaneTextWithFallbackMarker covers REQ-02: review-unit rules without
// a scenario row. Lane text that quotes the fallback marker on a line of its own
// reaches the review body on one line, and the review stays complete.
func TestReview_LaneTextWithFallbackMarker(t *testing.T) {
	clearReviewEnv(t)
	rationale := "It prints:\n" + html.UnescapeString(markerSingleFallback) + "quoted\nby itself."
	quoting := jsonFence + "json\n" + fmt.Sprintf(
		`{"laneId":"alpha","findings":[{"title":"Quoted line","severity":"high","rationale":%q,"file":"%salpha.go","line":11}]}`,
		rationale, fixtureRoot) + "\n" + jsonFence
	answer := byLane(map[string]func() (string, error){
		"alpha": replies(quoting, nil), "beta": replies(laneReply("beta"), nil)})
	cfg := reviewConfig(twoLanes().write(t), t.TempDir())
	checkLanes(t, cfg, 2)

	srv, err := newReviewServer(reviewSettings(*cfg), plainCase(t), &fakeModel{reply: answer}, 0, 2)
	if err != nil {
		t.Fatalf("newReviewServer: %v", err)
	}
	result, toolError := callReviewTool(t.Context(), srv, modeMulti)
	if toolError != "" {
		t.Fatalf("tool error %q", toolError)
	}
	if !strings.Contains(result.ReviewText, markerSingleFallback) ||
		strings.Contains(result.ReviewText, "\n"+markerSingleFallback) {
		t.Fatalf("fixture: want %q inside a line only in %q", markerSingleFallback, result.ReviewText)
	}

	got := review(t, cfg, &fakeModel{reply: answer}, plainCase(t), modeMulti)
	if !got.Complete || !got.Structured || got.Requests != 2 {
		t.Errorf("Complete = %t (Reason %q), Structured = %t, Requests = %d, want true, true, 2",
			got.Complete, got.Reason, got.Structured, got.Requests)
	}
}

// TestReview_FooterMarkers covers REQ-02: review-unit rules without a scenario
// row. The footer is read from the last line up to the first other line.
func TestReview_FooterMarkers(t *testing.T) {
	dropped := markerDroppedForBudget + "a.go_"
	unavailable := markerDiffUnavailable + "b.go_"
	fallback := markerSingleFallback + "no lanes"
	footer := "\n\n" + footerRule + "\n" + footerProvenance + "store: absent"

	for _, tc := range []struct {
		name, text string
		want       footerMarkers
	}{
		{name: "all in the footer", text: "body\n\n" + fallback + footer + "\n\n" + dropped + "\n\n" + unavailable + "\n",
			want: footerMarkers{dropped: true, unavailable: true, singleFallback: true}},
		{name: "dropped above body text", text: dropped + "\nbody" + footer},
		{name: "unavailable above body text", text: unavailable + "\nbody" + footer},
		{name: "fallback above body text", text: fallback + "\nbody" + footer},
		{name: "marker inside a line", text: "body " + dropped},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := readFooter(tc.text); got != tc.want {
				t.Errorf("readFooter(%q) = %+v, want %+v", tc.text, got, tc.want)
			}
		})
	}
}

// TestReview_EachCompletionConditionAlone covers REQ-02: review-unit rules
// without a scenario row. Each row differs from a complete review in one way.
func TestReview_EachCompletionConditionAlone(t *testing.T) {
	single := reviewFacts{mode: modeSingle, requests: 1, expected: 1, text: "body"}
	reflected := reviewFacts{mode: modeReflect, requests: 2, expected: 2, text: "body"}
	multi := reviewFacts{mode: modeMulti, requests: 2, expected: 2, structured: true, text: "body"}
	with := func(f reviewFacts, change func(*reviewFacts)) reviewFacts {
		change(&f)
		return f
	}

	for _, tc := range []struct {
		name  string
		facts reviewFacts
		want  string // words of the reason; empty = complete
	}{
		{name: "single complete", facts: single},
		{name: "reflect complete", facts: reflected},
		{name: "multi complete", facts: multi},
		{name: "multi fallback marker in the body", facts: with(multi, func(f *reviewFacts) {
			f.text = "lane text\n" + markerSingleFallback + "quoted\nmore lane text"
		})},
		{name: "tool error", want: reasonToolError,
			facts: with(single, func(f *reviewFacts) { f.toolError = "review_failed" })},
		{name: "failed request", want: reasonFailed,
			facts: with(reflected, func(f *reviewFacts) { f.failed = 1 })},
		{name: "too few requests", want: reasonCount,
			facts: with(reflected, func(f *reviewFacts) { f.requests = 1 })},
		{name: "too many requests", want: reasonCount,
			facts: with(single, func(f *reviewFacts) { f.requests = 2 })},
		{name: "multi with nothing expected and nothing sent", want: reasonCount,
			facts: with(multi, func(f *reviewFacts) { f.requests, f.expected = 0, 0 })},
		{name: "partial", want: reasonPartial,
			facts: with(multi, func(f *reviewFacts) { f.partial = true })},
		{name: "multi without structured findings", want: reasonUnstructured,
			facts: with(multi, func(f *reviewFacts) { f.structured = false })},
		{name: "multi ran as single", want: reasonFallback,
			facts: with(multi, func(f *reviewFacts) { f.text = "body\n\n" + markerSingleFallback + "why" })},
		{name: "files dropped", want: reasonDropped,
			facts: with(single, func(f *reviewFacts) { f.text = "body\n\n" + markerDroppedForBudget + "a.go_" })},
		{name: "diff unavailable", want: reasonUnavailable,
			facts: with(single, func(f *reviewFacts) { f.text = "body\n\n" + markerDiffUnavailable + "a.go_" })},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := incompleteReason(tc.facts)
			if tc.want == "" {
				if got != "" {
					t.Errorf("reason = %q, want empty", got)
				}
				return
			}
			// A second reason would mean the row breaks more than one rule.
			if !strings.Contains(got, tc.want) || strings.Contains(got, "; ") {
				t.Errorf("reason = %q, want only one, naming %q", got, tc.want)
			}
		})
	}
}

// TestReview_ResultWithoutRequiredFields covers REQ-02: review-unit rules without
// a scenario row. A result that lacks what every review has is not a clean one.
func TestReview_ResultWithoutRequiredFields(t *testing.T) {
	for _, tc := range []struct {
		name       string
		content    map[string]any
		unreadable bool
	}{
		{name: "control", content: map[string]any{"review_text": "body",
			"findings": map[string]any{"available": true, "partial": false}}},
		{name: "no findings, no partial", content: map[string]any{"review_text": "body",
			"findings": map[string]any{"available": false}}},
		{name: "no review text", unreadable: true, content: map[string]any{
			"findings": map[string]any{"available": false}}},
		{name: "findings without partial", unreadable: true, content: map[string]any{"review_text": "body",
			"findings": map[string]any{"available": true}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, toolError := readToolResult(&mcp.CallToolResult{StructuredContent: tc.content})
			reason := incompleteReason(reviewFacts{
				mode: modeSingle, toolError: toolError, requests: 1, expected: 1, text: result.ReviewText,
			})
			if !tc.unreadable {
				if toolError != "" || reason != "" {
					t.Errorf("toolError = %q, reason = %q, want both empty", toolError, reason)
				}
				return
			}
			if toolError != toolUnreadable || !strings.Contains(reason, toolUnreadable) {
				t.Errorf("toolError = %q, reason = %q, want %q", toolError, reason, toolUnreadable)
			}
		})
	}
}

// TestReview_LongFindingPathIsCut covers REQ-02: review-unit rules without a
// scenario row.
func TestReview_LongFindingPathIsCut(t *testing.T) {
	for _, tc := range []struct{ name, path, want string }{
		{name: "ascii", path: strings.Repeat("a", 600), want: strings.Repeat("a", 512)},
		{name: "exactly the limit", path: strings.Repeat("a", 512), want: strings.Repeat("a", 512)},
		{name: "two-byte character across the limit",
			path: strings.Repeat("a", 511) + "é" + "tail", want: strings.Repeat("a", 511)},
		{name: "three-byte character across the limit",
			path: strings.Repeat("a", 510) + "中" + "tail", want: strings.Repeat("a", 510)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := toolItem{File: tc.path}.finding().File
			if got != tc.want || len(got) > 512 || !utf8.ValidString(got) {
				t.Errorf("path of %d bytes became %d bytes (valid UTF-8: %t), want %d",
					len(tc.path), len(got), utf8.ValidString(got), len(tc.want))
			}
		})
	}
}

// TestReview_PacerSleepsOnlyWhenNeeded covers REQ-02: review-unit rules without a
// scenario row.
func TestReview_PacerSleepsOnlyWhenNeeded(t *testing.T) {
	for _, tc := range []struct {
		name     string
		interval time.Duration
		waits    int
	}{
		{name: "first wait", interval: time.Hour, waits: 1},
		{name: "interval zero", interval: 0, waits: 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := &fakeClock{onSleep: func() { t.Error("the pacer slept") }}
			p := NewPacer(tc.interval, clock.now, clock.sleep)
			for range tc.waits {
				if err := p.wait(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

// TestReview_PacerSpacesConcurrentWaiters covers REQ-02: review-unit rules
// without a scenario row.
func TestReview_PacerSpacesConcurrentWaiters(t *testing.T) {
	const waiters, interval = 8, 13 * time.Second
	clock := &fakeClock{}
	var mu sync.Mutex
	var sleeps []time.Duration
	sleeping, overlapped := 0, false
	p := NewPacer(interval, clock.now, func(ctx context.Context, d time.Duration) error {
		mu.Lock()
		overlapped = overlapped || sleeping > 0
		sleeping++
		sleeps = append(sleeps, d)
		mu.Unlock()
		// Give another waiter the chance to sleep beside this one.
		for range 1_000 {
			runtime.Gosched()
		}
		err := clock.sleep(ctx, d)
		mu.Lock()
		sleeping--
		mu.Unlock()
		return err
	})

	var wg sync.WaitGroup
	for range waiters {
		wg.Go(func() {
			if err := p.wait(t.Context()); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()

	if want := slices.Repeat([]time.Duration{interval}, waiters-1); !slices.Equal(sleeps, want) {
		t.Errorf("sleeps = %v, want %v", sleeps, want)
	}
	if got, want := clock.sinceStart(), (waiters-1)*interval; got != want {
		t.Errorf("last request after %v, want %v", got, want)
	}
	if overlapped {
		t.Error("two waiters slept at the same time")
	}
}

// TestReview_PacerCancellation covers REQ-02: review-unit rules without a
// scenario row.
func TestReview_PacerCancellation(t *testing.T) {
	const interval = 10 * time.Second

	t.Run("sleeping and queued waiters", func(t *testing.T) {
		clock := &fakeClock{}
		entered := make(chan struct{})
		p := NewPacer(interval, clock.now, func(ctx context.Context, _ time.Duration) error {
			close(entered) // a second sleep would panic
			<-ctx.Done()
			return ctx.Err()
		})
		if err := p.wait(t.Context()); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		sleeper := make(chan error, 1)
		go func() { sleeper <- p.wait(ctx) }()
		<-entered

		// The sleeper holds the turn, so this one gives up without sleeping.
		cancelled, stop := context.WithCancel(t.Context())
		stop()
		if err := p.wait(cancelled); !errors.Is(err, context.Canceled) {
			t.Errorf("queued waiter: error = %v, want context.Canceled", err)
		}
		cancel()
		if err := <-sleeper; !errors.Is(err, context.Canceled) {
			t.Errorf("sleeping waiter: error = %v, want context.Canceled", err)
		}
	})

	t.Run("cancelled before the call", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		// The turn is free and the context is done, and select picks either.
		for range 200 {
			clock := &fakeClock{}
			p := NewPacer(interval, clock.now, clock.sleep)
			if err := p.wait(ctx); !errors.Is(err, context.Canceled) {
				t.Fatalf("error = %v, want context.Canceled", err)
			}
			if p.sent {
				t.Fatal("a cancelled wait counts as a sent request")
			}
		}
	})

	t.Run("sleep returns no error", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		clock := &fakeClock{}
		// The timer and the cancel are ready together and the timer wins.
		p := NewPacer(interval, clock.now, func(_ context.Context, d time.Duration) error {
			cancel()
			return clock.sleep(context.Background(), d)
		})
		if err := p.wait(ctx); err != nil {
			t.Fatal(err)
		}
		if err := p.wait(ctx); !errors.Is(err, context.Canceled) {
			t.Errorf("error = %v, want context.Canceled", err)
		}
	})

	t.Run("next waiter sleeps only the rest", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		clock := &fakeClock{}
		var sleeps []time.Duration
		p := NewPacer(interval, clock.now, func(sleepCtx context.Context, d time.Duration) error {
			sleeps = append(sleeps, d)
			if len(sleeps) == 1 { // given up after 4s
				_ = clock.sleep(context.Background(), 4*time.Second)
				cancel()
				return sleepCtx.Err()
			}
			return clock.sleep(sleepCtx, d)
		})
		if err := p.wait(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := p.wait(ctx); !errors.Is(err, context.Canceled) {
			t.Errorf("error = %v, want context.Canceled", err)
		}
		// A cancelled wait does not count as a request: the interval still runs
		// from the last one let through.
		if err := p.wait(t.Context()); err != nil {
			t.Fatal(err)
		}
		if want := []time.Duration{interval, 6 * time.Second}; !slices.Equal(sleeps, want) {
			t.Errorf("sleeps = %v, want %v", sleeps, want)
		}
		if got := clock.sinceStart(); got != interval {
			t.Errorf("next request after %v, want %v", got, interval)
		}
	})
}

// deadlineModel is a fakeModel that also records the deadline of every request.
type deadlineModel struct {
	*fakeModel

	mu        sync.Mutex
	deadlines []time.Time // zero for a request without one
}

func (m *deadlineModel) Generate(ctx context.Context, prompt string, opts ai.GenerateOptions) (string, error) {
	deadline, _ := ctx.Deadline()
	m.mu.Lock()
	m.deadlines = append(m.deadlines, deadline)
	m.mu.Unlock()
	return m.fakeModel.Generate(ctx, prompt, opts)
}

// TestReview_TimeoutIncludesPacing covers REQ-02: review-unit rules without a
// scenario row. The server's review timeout is seen as the deadline of the
// provider requests.
func TestReview_TimeoutIncludesPacing(t *testing.T) {
	clearReviewEnv(t)
	// Far longer than the test, so a missing or wrong term cannot hide.
	const interval = 1000 * time.Hour
	valid := structuredReply("One finding.", oneFinding)

	for _, tc := range []struct {
		mode     string
		projects projectsFixture
		expected int
		reply    func(int, string) (string, error)
	}{
		{mode: modeSingle, projects: oneLane(), expected: 1, reply: always(valid, nil)},
		{mode: modeReflect, projects: oneLane(), expected: 2, reply: func(n int, _ string) (string, error) {
			if n == 1 {
				return valid, nil
			}
			return "REVIEW VALIDATED", nil
		}},
		{mode: modeMulti, projects: twoLanes(), expected: 2, reply: byLane(map[string]func() (string, error){
			"alpha": replies(laneReply("alpha"), nil), "beta": replies(laneReply("beta"), nil)})},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			cfg := reviewConfig(tc.projects.write(t), t.TempDir())
			clock := &fakeClock{}
			model := &deadlineModel{fakeModel: &fakeModel{reply: tc.reply}}
			timeout := 600*time.Second + interval*time.Duration(tc.expected)

			before := time.Now()
			got, err := ReviewOnce(t.Context(), ReviewDeps{
				Cfg: cfg, Provider: model, ProjectsDir: cfg.Projects.Directory,
				Pacer: NewPacer(interval, clock.now, clock.sleep), Logger: discardLogger(),
			}, plainCase(t), tc.mode)
			after := time.Now()
			if err != nil {
				t.Fatalf("ReviewOnce: %v", err)
			}
			if !got.Complete || len(model.deadlines) != tc.expected {
				t.Fatalf("Complete = %t (Reason %q) after %d requests, want true after %d",
					got.Complete, got.Reason, len(model.deadlines), tc.expected)
			}
			for _, deadline := range model.deadlines {
				if deadline.Before(before.Add(timeout)) || deadline.After(after.Add(timeout)) {
					t.Errorf("request deadline is %v after the start, want %v", deadline.Sub(before), timeout)
				}
			}
		})
	}
}

// TestReview_ForcedSettings covers REQ-02: review-unit rules without a scenario
// row. Every forced field starts at another value.
func TestReview_ForcedSettings(t *testing.T) {
	dir := t.TempDir()
	cfg := reviewConfig(dir, dir)
	cfg.API.DisableSDKRetry = false
	cfg.LaneConcurrency, cfg.LaneConcurrencySet = "4", false

	before := *cfg
	before.Providers = maps.Clone(cfg.Providers)
	before.Validation.AllowedExtensions = slices.Clone(cfg.Validation.AllowedExtensions)

	got := reviewSettings(*cfg)

	for name, ok := range map[string]bool{
		"embeddings off":           got.RAGEmbedding == config.RAGEmbeddingConfig{},
		"one API attempt":          got.API.RetryAttempts == 1,
		"SDK retry disabled":       got.API.DisableSDKRetry,
		"one validation attempt":   got.Validation.AIRetryAttempts == 1,
		"one lane at a time":       got.LaneConcurrency == "1",
		"lane concurrency is set":  got.LaneConcurrencySet,
		"no transcript directory":  got.API.AILogDir == "",
		"no review dump":           !got.ReviewDumpEnabled,
		"no metrics file":          got.MetricsFile == "",
		"no review enrichment":     !got.Enrichment.Enabled,
		"input config not changed": reflect.DeepEqual(*cfg, before),
	} {
		if !ok {
			t.Errorf("not true: %s", name)
		}
	}
}
