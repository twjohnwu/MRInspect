package main

import (
	"context"
	"errors"
	"fmt"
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

// requestLane returns the lane of request n, counted from 0, of one multi
// review. The provider is not told the lane: the review runs one lane at a time,
// once each and in declared order, so the nth request is that of the nth enabled
// lane. That holds only when there is one request per enabled lane, which
// checkRequestCount asserts after the review. ok is false past the last lane.
func requestLane(enabled []string, n int) (id string, ok bool) {
	if n < 0 || n >= len(enabled) {
		return "", false
	}
	return enabled[n], true
}

// checkRequestCount refuses a review whose requests cannot be told apart by
// requestLane.
func checkRequestCount(enabled []string, requests int) error {
	if requests != len(enabled) {
		return fmt.Errorf("the review made %d requests for %d enabled lanes", requests, len(enabled))
	}
	return nil
}

// recordedReply is what the provider gave one lane: a text, or an error.
type recordedReply struct {
	text   string
	failed bool // text is the message of the error
}

// replyPlayer is a provider that answers from recorded replies and sends
// nothing.
type replyPlayer struct {
	enabled []string
	replies map[string]recordedReply // one per enabled lane

	mu       sync.Mutex
	requests int
}

func (p *replyPlayer) Name() string { return "replaying" }

func (p *replyPlayer) Generate(context.Context, string, ai.GenerateOptions) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	id, ok := requestLane(p.enabled, p.requests)
	p.requests++
	if !ok {
		return "", errors.New("the request belongs to no enabled lane")
	}
	reply := p.replies[id]
	if reply.failed {
		return "", errors.New(reply.text)
	}
	return reply.text, nil
}
