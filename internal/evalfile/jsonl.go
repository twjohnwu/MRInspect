// Package evalfile holds the file helpers the eval packages share: JSON-lines
// state files, size-limited reads and atomically written reports.
package evalfile

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// AppendJSONLine appends v as one JSON line of the state file, creating the
// file and its directory when needed. A file that does not end with a
// newline gets one first, so the new line stands alone.
func AppendJSONLine(path string, v any) error {
	line, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("encode state record: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create state directory: %w", err)
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_APPEND|os.O_CREATE, 0o644)
	if err != nil {
		return fmt.Errorf("open state file: %w", err)
	}
	prefix, err := newlinePrefix(f)
	if err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(append([]byte(prefix), append(line, '\n')...)); err != nil {
		_ = f.Close()
		return fmt.Errorf("write state file: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("sync state file: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close state file: %w", err)
	}
	return nil
}

// newlinePrefix returns "\n" when f is non-empty and its last byte is not a
// newline, otherwise "".
func newlinePrefix(f *os.File) (string, error) {
	info, err := f.Stat()
	if err != nil {
		return "", fmt.Errorf("stat state file: %w", err)
	}
	if info.Size() == 0 {
		return "", nil
	}
	last := make([]byte, 1)
	if _, err := f.ReadAt(last, info.Size()-1); err != nil {
		return "", fmt.Errorf("read state file: %w", err)
	}
	if last[0] == '\n' {
		return "", nil
	}
	return "\n", nil
}

// lineError is a failure to read a file that was already opened. Its Line
// method tells a caller, through errors.As, where the reading stopped.
type lineError struct {
	line int
	err  error
}

func (e *lineError) Error() string { return fmt.Sprintf("line %d: %v", e.line, e.err) }

// Unwrap returns the underlying read error.
func (e *lineError) Unwrap() error { return e.err }

// Line returns the 1-based number of the line being read.
func (e *lineError) Line() int { return e.line }

// ReadJSONLines calls fn for every non-blank line of the file at path, in
// order; n is the 1-based line number, counting blank lines. A missing file
// is not an error. An open error is returned as is; a read error is returned
// with a Line() int method, after fn has seen everything read before it.
func ReadJSONLines(path string, fn func(n int, line []byte)) error {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	defer func() { _ = f.Close() }()

	// ReadBytes has no line length limit, unlike a default-sized Scanner.
	reader := bufio.NewReader(f)
	for n := 1; ; n++ {
		line, readErr := reader.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			fn(n, line)
		}
		if readErr != nil {
			if !errors.Is(readErr, io.EOF) {
				return &lineError{line: n, err: readErr}
			}
			return nil
		}
	}
}
