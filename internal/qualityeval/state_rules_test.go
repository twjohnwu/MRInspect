package qualityeval

import (
	"errors"
	"io"
	"testing"

	"mrinspect/internal/evalfile"
)

// REQ-05: state rules without a scenario row. A read error after valid lines
// refuses the run, and nothing read before it is used.
func TestState_ReadErrorPartway(t *testing.T) {
	f := storedFixture(t)
	lines := stateLines(t, f.deps.StatePath)

	read := readStateLines
	t.Cleanup(func() { readStateLines = read })
	readStateLines = func(path string, fn func(n int, line []byte)) error {
		if path != f.deps.StatePath {
			t.Errorf("read %q, want the state file", path)
		}
		fn(1, []byte(lines[0]))
		fn(2, []byte(lines[1]))
		return &evalfile.ReadError{Line: 3, Err: io.ErrUnexpectedEOF}
	}

	inv := f.run(t.Context(), completes)
	checkRefused(t, inv, f.deps.StatePath)
	var readErr *evalfile.ReadError
	if !errors.As(inv.err, &readErr) {
		t.Errorf("error = %v, want the *evalfile.ReadError", inv.err)
	}
}
