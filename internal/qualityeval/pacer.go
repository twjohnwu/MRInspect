package qualityeval

import (
	"context"
	"sync"
	"time"

	"mrinspect/internal/ai"
)

// Pacer spaces the provider requests of every review that shares it. It is
// safe for concurrent use.
type Pacer struct {
	interval time.Duration
	now      func() time.Time
	sleep    func(context.Context, time.Duration) error

	// turn is held while waiting, so waiting callers go one by one and each
	// can still give up when its context ends. It guards the fields below.
	turn chan struct{}
	sent bool
	last time.Time // when the previous request was let through
}

// NewPacer spaces provider requests at least interval apart, across reviews.
func NewPacer(interval time.Duration, now func() time.Time, sleep func(context.Context, time.Duration) error) *Pacer {
	return &Pacer{interval: interval, now: now, sleep: sleep, turn: make(chan struct{}, 1)}
}

// wait returns once interval has passed since the previous request. The
// request that follows counts as sent now. On an error nothing may be sent.
func (p *Pacer) wait(ctx context.Context) error {
	select {
	case p.turn <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-p.turn }()

	if p.sent {
		if left := p.interval - p.now().Sub(p.last); left > 0 {
			if err := p.sleep(ctx, left); err != nil {
				return err
			}
		}
	}
	// select picks at random when both channels are ready, and sleep may not
	// have run, so the context is checked before the request is let through.
	if err := ctx.Err(); err != nil {
		return err
	}
	p.sent, p.last = true, p.now()
	return nil
}

// countingProvider paces and counts the requests of one review. It implements
// only ai.Provider, so no tool-calling round can go around the count.
type countingProvider struct {
	next  ai.Provider
	pacer *Pacer

	mu       sync.Mutex
	requests int // sent to next
	failed   int // of those, returned an error
}

func (p *countingProvider) Name() string { return p.next.Name() }

func (p *countingProvider) Generate(ctx context.Context, prompt string, opts ai.GenerateOptions) (string, error) {
	if err := p.pacer.wait(ctx); err != nil {
		return "", err
	}
	p.mu.Lock()
	p.requests++
	p.mu.Unlock()

	text, err := p.next.Generate(ctx, prompt, opts)
	if err != nil {
		p.mu.Lock()
		p.failed++
		p.mu.Unlock()
	}
	return text, err
}

// counts returns how many requests were sent and how many of them failed.
func (p *countingProvider) counts() (requests, failed int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.requests, p.failed
}
