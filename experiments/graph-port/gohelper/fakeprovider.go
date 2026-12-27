package main

import (
	"context"
	"errors"
	"sync"

	"mrinspect/internal/ai"
)

// errNotSent is what the prompt recorder answers every request with.
var errNotSent = errors.New("the request was recorded and not sent")

// request is one request a review made.
type request struct{ prompt, model string }

// promptRecorder is a provider that records every request and sends nothing.
type promptRecorder struct {
	mu       sync.Mutex
	requests []request // in the order made
}

func (p *promptRecorder) Name() string { return "recording" }

func (p *promptRecorder) Generate(_ context.Context, prompt string, opts ai.GenerateOptions) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.requests = append(p.requests, request{prompt: prompt, model: opts.Model})
	return "", errNotSent
}
