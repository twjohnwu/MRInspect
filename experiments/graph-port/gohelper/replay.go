package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"mrinspect/internal/qualityeval"
)

// The files of a replies directory are named after their lane.
const (
	replyExtension = ".txt"   // the text of the reply
	errorExtension = ".error" // the message of the provider error
)

// replayStdout is the stdout of replay.
type replayStdout struct {
	Complete bool                  `json:"complete"`
	Reason   string                `json:"reason"`
	Line     json.RawMessage       `json:"line"` // the state line; null when none was written
	Findings []qualityeval.Finding `json:"findings"`
}

// runReplay runs the quality eval once on one case against recorded replies.
func runReplay(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	s, err := loadSetup("replay", args, 2, stderr)
	if err != nil {
		return err
	}
	caseID, repliesDir := s.args[0], s.args[1]
	i := slices.IndexFunc(s.cases, func(c qualityeval.Case) bool { return c.ID == caseID })
	if i < 0 {
		return fmt.Errorf("the case set has no case %q", caseID)
	}
	enabled := s.enabledLaneIDs()
	replies, err := readReplies(repliesDir, enabled)
	if err != nil {
		return err
	}
	out, err := replayCase(ctx, s, s.cases[i], &replyPlayer{enabled: enabled, replies: replies})
	if err != nil {
		return err
	}
	return writeOutput(stdout, out)
}

// readReplies reads the recorded reply of every enabled lane.
func readReplies(dir string, enabled []string) (map[string]recordedReply, error) {
	replies := make(map[string]recordedReply, len(enabled))
	for _, id := range enabled {
		reply, err := readReply(dir, id)
		if err != nil {
			return nil, fmt.Errorf("lane %s: %w", id, err)
		}
		replies[id] = reply
	}
	return replies, nil
}

// readReply reads the one file of the lane id: its reply or its error.
func readReply(dir, id string) (recordedReply, error) {
	var found []recordedReply
	for _, extension := range []string{replyExtension, errorExtension} {
		text, err := os.ReadFile(filepath.Join(dir, id+extension))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return recordedReply{}, err
		}
		found = append(found, recordedReply{text: string(text), failed: extension == errorExtension})
	}
	if len(found) != 1 {
		return recordedReply{}, fmt.Errorf("want one of %s%s and %s%s in %s, found %d",
			id, replyExtension, id, errorExtension, dir, len(found))
	}
	return found[0], nil
}

// replayCase runs the quality eval of c with a state file of its own and returns
// what Go made of the replies.
func replayCase(ctx context.Context, s setup, c qualityeval.Case, player *replyPlayer) (_ replayStdout, err error) {
	dir, err := os.MkdirTemp("", "gohelper-replay-*")
	if err != nil {
		return replayStdout{}, err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	statePath := filepath.Join(dir, "state.jsonl")

	// Run drops the findings of an incomplete review, so they are kept here.
	var outcome qualityeval.ReviewOutcome
	review := func(ctx context.Context, c qualityeval.Case, mode string) (qualityeval.ReviewOutcome, error) {
		out, err := s.review(ctx, player, c, mode)
		outcome = out
		return out, err
	}
	if _, err := s.evaluate(ctx, review, statePath, []qualityeval.Case{c}, 1); err != nil {
		return replayStdout{}, err
	}
	if err := checkRequestCount(player.enabled, player.requests); err != nil {
		return replayStdout{}, err
	}
	line, err := os.ReadFile(statePath)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return replayStdout{}, err
	}
	return replayStdout{
		Complete: outcome.Complete,
		Reason:   outcome.Reason,
		Line:     bytes.TrimSpace(line), // empty is encoded as null
		Findings: outcome.Findings,
	}, nil
}
