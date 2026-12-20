package ragwire

import (
	"errors"
	"io/fs"
	"log/slog"
	"path/filepath"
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
	case errors.Is(err, fs.ErrNotExist):
		return "not found"
	default:
		return "not readable"
	}
}
