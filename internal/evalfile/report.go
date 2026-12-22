package evalfile

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// incompleteSuffix replaces the report file's extension for an incomplete report.
const incompleteSuffix = ".incomplete.md"

// incompletePath is the .incomplete.md sibling of the report path.
func incompletePath(path string) string {
	return strings.TrimSuffix(path, filepath.Ext(path)) + incompleteSuffix
}

// ReportFilePath returns the path WriteReport writes for (path, complete):
// path itself for a complete report, the .incomplete.md sibling otherwise.
func ReportFilePath(path string, complete bool) string {
	if complete {
		return path
	}
	return incompletePath(path)
}

// WriteReport writes a complete report to path and removes the sibling
// .incomplete.md; an incomplete one goes only to the .incomplete.md path.
func WriteReport(path, text string, complete bool) error {
	sidecar := incompletePath(path)
	if !complete {
		return writeAtomic(sidecar, text)
	}
	if err := writeAtomic(path, text); err != nil {
		return err
	}
	if err := os.Remove(sidecar); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove %s: %w", sidecar, err)
	}
	return nil
}

// writeAtomic writes text to a temp file in path's directory, then renames it.
func writeAtomic(path, text string) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("create temp report: %w", err)
	}
	tmpName := tmp.Name()
	if _, err := tmp.WriteString(text); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return fmt.Errorf("write temp report: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("close temp report: %w", err)
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("chmod temp report: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("rename report to %s: %w", path, err)
	}
	return nil
}
