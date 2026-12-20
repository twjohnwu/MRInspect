package ragwire

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"path/filepath"
	"sort"
	"strings"

	"mrinspect/internal/pathconfine"
	"mrinspect/internal/rag"
	"mrinspect/internal/rag/resources"
)

// Degradation strings reach the review body and footer (and the MCP review
// text), so they are fixed text per cause. Wrapped errors can carry store
// paths and driver text; the detail goes to the log, where the logger redacts
// secrets.
const (
	storeUnavailableText          = "store unavailable"
	storeRetrievalUnavailableText = "store retrieval unavailable"
)

// storeUnavailable logs the resolver or retriever error and returns the fixed
// footer text.
func storeUnavailable(err error) string {
	slog.Warn("RAG store unavailable", "error", err.Error())
	return storeUnavailableText
}

// sanitizeRetrieverDegraded replaces the retriever's error-carrying entries
// ("store unavailable: <err>", "store retrieval unavailable: <err>") with
// their fixed cause text and passes every other entry through unchanged.
func sanitizeRetrieverDegraded(entries []string) []string {
	if entries == nil {
		return nil
	}
	cleaned := make([]string, len(entries))
	for i, entry := range entries {
		cleaned[i] = entry
		for _, fixed := range []string{storeRetrievalUnavailableText, storeUnavailableText} {
			if strings.HasPrefix(entry, fixed+":") {
				slog.Warn("RAG retriever degraded", "detail", entry)
				cleaned[i] = fixed
				break
			}
		}
	}
	return cleaned
}

// sourceDegraded renders one failed store source as fixed text; the source
// name is a registry constant, the error goes to the log.
func sourceDegraded(entry rag.DegradedEntry) string {
	slog.Warn("RAG store source failed", "source", entry.Source, "status", entry.StatusCode, "error", errText(entry.Err))
	return entry.Source + ": source unavailable"
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// resourceName renders a declared path relative to its set root, never the
// absolute path.
func resourceName(set resources.Set, path string) string {
	rel, err := filepath.Rel(set.Root, path)
	if err != nil || !filepath.IsLocal(rel) {
		return "<outside resource root>"
	}
	return rel
}

// resourceCause maps a read or confinement error to a fixed cause.
func resourceCause(err error) string {
	switch {
	case errors.Is(err, pathconfine.ErrEscapesRoot):
		return "outside the resource root"
	case errors.Is(err, pathconfine.ErrSensitivePath):
		return "hidden or secret file"
	case errors.Is(err, pathconfine.ErrNonCanonicalName):
		return "name differs from the name on disk"
	case errors.Is(err, fs.ErrNotExist):
		return "not found"
	default:
		return "not readable"
	}
}

// resourceTally counts full-mode resource problems by fixed text. The rendered
// degradation carries the count and the cause, never a file name: names come
// from files a checkout can create, so they go to the log only.
type resourceTally struct {
	counts map[resourceProblem]int
}

type resourceProblem struct {
	noun  string // singular: "resource" or "resource path"
	cause string
}

func (t *resourceTally) add(noun, cause string) {
	if t.counts == nil {
		t.counts = map[resourceProblem]int{}
	}
	t.counts[resourceProblem{noun: noun, cause: cause}]++
}

// entries renders the tally as "N resource(s) <cause>" lines in a stable order.
func (t *resourceTally) entries() []string {
	problems := make([]resourceProblem, 0, len(t.counts))
	for problem := range t.counts {
		problems = append(problems, problem)
	}
	sort.Slice(problems, func(i, j int) bool {
		if problems[i].noun != problems[j].noun {
			return problems[i].noun < problems[j].noun
		}
		return problems[i].cause < problems[j].cause
	})
	entries := make([]string, 0, len(problems))
	for _, problem := range problems {
		count := t.counts[problem]
		noun := problem.noun
		if count != 1 {
			noun += "s"
		}
		entries = append(entries, fmt.Sprintf("%d %s %s", count, noun, problem.cause))
	}
	return entries
}
