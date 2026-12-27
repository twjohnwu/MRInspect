package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"mrinspect/internal/qualityeval"
)

const (
	multiMode        = "multi"
	promptDateLayout = "2006-01-02"
)

// Parts of qualityeval.ReviewOutcome.Reason (internal/qualityeval/completion.go)
// that say the prompts do not hold the whole diff. A tool error is one too: the
// footer that names the files left out was then not read.
var partialDiffReasons = []string{
	"tool error: ",
	"files dropped for the diff size budget",
	"diff unavailable for some files",
}

// promptDir is the content of a prompt directory before it is written.
type promptDir struct {
	manifest manifest
	prompts  map[string]string // manifestPrompt.File to the prompt
}

// runDump writes the prompt of every enabled lane of every case, and the
// manifest, to a directory that does not exist yet.
func runDump(ctx context.Context, args []string, stderr io.Writer) error {
	s, err := loadSetup("dump", args, 1, stderr)
	if err != nil {
		return err
	}
	dir := filepath.Clean(s.args[0])
	if err := checkAbsent(dir); err != nil {
		return err
	}
	content, err := collectPrompts(ctx, s, time.Now)
	if err != nil {
		return err
	}
	return writePromptDir(dir, content)
}

// checkAbsent refuses a path that already names something.
func checkAbsent(dir string) error {
	_, err := os.Lstat(dir)
	switch {
	case err == nil:
		return fmt.Errorf("%s already exists", dir)
	case errors.Is(err, fs.ErrNotExist):
		return nil
	}
	return err
}

// collectPrompts reviews every case once and keeps the prompts. It fails when
// the date changed meanwhile, because the prompts carry the date.
func collectPrompts(ctx context.Context, s setup, now func() time.Time) (promptDir, error) {
	inputs, err := qualityeval.CaseInputs(s.cases, qualityeval.SettingsFromConfig(s.cfg), s.cfg.Projects.Directory)
	if err != nil {
		return promptDir{}, err
	}
	content := newPromptDir(s, now())
	for i, c := range s.cases {
		requests, err := recordRequests(ctx, s, c)
		if err != nil {
			return promptDir{}, fmt.Errorf("case %s: %w", c.ID, err)
		}
		if err := content.add(c.ID, inputs[i], requests); err != nil {
			return promptDir{}, fmt.Errorf("case %s: %w", c.ID, err)
		}
	}
	if now().Format(promptDateLayout) != content.manifest.PromptDate {
		return promptDir{}, errors.New("the date changed during the run; run it again")
	}
	return content, nil
}

// newPromptDir returns a prompt directory with no case yet, generated at
// started.
func newPromptDir(s setup, started time.Time) promptDir {
	content := promptDir{
		manifest: manifest{
			Format:      manifestFormat,
			GeneratedAt: started.Format(time.RFC3339),
			PromptDate:  started.Format(promptDateLayout),
			Provider:    string(s.cfg.AIProvider),
			Model:       s.cfg.Providers[s.cfg.AIProvider].Model,
			LaneOrder:   []string{},
		},
		prompts: map[string]string{},
	}
	for _, l := range s.lanes {
		content.manifest.LaneOrder = append(content.manifest.LaneOrder, l.ID)
		if l.Enabled {
			content.manifest.EnabledLanes = append(content.manifest.EnabledLanes, l.ID)
		}
	}
	return content
}

// recordRequests runs the multi review of c against a provider that only
// records, and returns the requests the review made.
func recordRequests(ctx context.Context, s setup, c qualityeval.Case) ([]request, error) {
	provider := &promptRecorder{}
	out, err := qualityeval.ReviewOnce(ctx, qualityeval.ReviewDeps{
		Cfg:         &s.cfg,
		Provider:    provider,
		ProjectsDir: s.cfg.Projects.Directory,
		// No interval: nothing is sent, so there is nothing to pace.
		Pacer: qualityeval.NewPacer(0, time.Now, func(ctx context.Context, _ time.Duration) error {
			return ctx.Err()
		}),
		Logger: s.log,
	}, c, multiMode)
	if err != nil {
		return nil, err
	}
	for _, reason := range partialDiffReasons {
		if strings.Contains(out.Reason, reason) {
			return nil, fmt.Errorf("the prompts may not hold the whole diff: %s", out.Reason)
		}
	}
	return provider.requests, nil
}

// add takes the requests of one case. The provider is not told the lane: the
// review runs one lane at a time, once each and in declared order, so the nth
// request is that of the nth enabled lane. That holds only when there is one
// request per enabled lane.
func (d *promptDir) add(caseID, input string, requests []request) error {
	enabled := d.manifest.EnabledLanes
	if len(requests) != len(enabled) {
		return fmt.Errorf("the review made %d requests for %d enabled lanes", len(requests), len(enabled))
	}
	entry := manifestCase{ID: caseID, Input: input}
	for i, r := range requests {
		if !utf8.ValidString(r.prompt) {
			return fmt.Errorf("the prompt of lane %s is not valid UTF-8", enabled[i])
		}
		// Case and lane IDs are plain tokens; their loaders refuse any other.
		file := path.Join(caseID, enabled[i]+".txt")
		sum := sha256.Sum256([]byte(r.prompt))
		d.prompts[file] = r.prompt
		entry.Prompts = append(entry.Prompts, manifestPrompt{
			Lane: enabled[i], Model: r.model, File: file, SHA256: hex.EncodeToString(sum[:]),
		})
	}
	d.manifest.Cases = append(d.manifest.Cases, entry)
	return nil
}

// writePromptDir writes content to a temporary directory next to dir and then
// renames it, so that dir appears whole or not at all.
func writePromptDir(dir string, content promptDir) (err error) {
	parent := filepath.Dir(dir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	temp, err := os.MkdirTemp(parent, "."+filepath.Base(dir)+".tmp-*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.RemoveAll(temp))
		}
	}()

	for name, prompt := range content.prompts {
		if err := writeFile(temp, name, []byte(prompt)); err != nil {
			return err
		}
	}
	encoded, err := json.MarshalIndent(content.manifest, "", "  ")
	if err != nil {
		return fmt.Errorf("encode the manifest: %w", err)
	}
	if err := writeFile(temp, manifestFile, append(encoded, '\n')); err != nil {
		return err
	}
	return os.Rename(temp, dir)
}

// writeFile writes data to the slash-separated name under dir, readable by the
// current user only: a prompt holds the code under review.
func writeFile(dir, name string, data []byte) error {
	target := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return err
	}
	return os.WriteFile(target, data, 0o600)
}
