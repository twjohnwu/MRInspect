package evalfile

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func writeFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

func TestAppendJSONLine(t *testing.T) {
	for _, tc := range []struct{ name, before, want string }{
		{"empty file", "", `{"a":1}` + "\n"},
		{"no trailing newline", "junk", "junk\n" + `{"a":1}` + "\n"},
		{"trailing newline", "junk\n", "junk\n" + `{"a":1}` + "\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "state.jsonl")
			writeFile(t, path, tc.before)
			if err := AppendJSONLine(path, map[string]int{"a": 1}); err != nil {
				t.Fatalf("AppendJSONLine: %v", err)
			}
			if got := readFile(t, path); got != tc.want {
				t.Errorf("file = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestReadJSONLines(t *testing.T) {
	dir := t.TempDir()
	three := filepath.Join(dir, "three.jsonl")
	writeFile(t, three, "1\n2\n3\n")
	for _, tc := range []struct {
		name, path string
		want       []int
		wantErr    bool
	}{
		{"missing file", filepath.Join(dir, "missing.jsonl"), nil, false},
		{"three lines", three, []int{1, 2, 3}, false},
		{"directory", dir, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got []int
			err := ReadJSONLines(tc.path, func(n int, _ []byte) { got = append(got, n) })
			if (err != nil) != tc.wantErr {
				t.Errorf("err = %v, want error %v", err, tc.wantErr)
			}
			var stopped *ReadError
			if tc.wantErr && (!errors.As(err, &stopped) || stopped.Line != 1 || stopped.Err == nil) {
				t.Errorf("err = %v, want a read error at line 1", err)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("line numbers = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestReadBounded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data")
	writeFile(t, path, "abcd")
	for _, tc := range []struct {
		name    string
		limit   int64
		want    string
		wantErr bool
	}{
		{"at limit", 4, "abcd", false},
		{"over limit", 3, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data, err := ReadBounded(path, tc.limit)
			if (err != nil) != tc.wantErr {
				t.Errorf("err = %v, want error %v", err, tc.wantErr)
			}
			if string(data) != tc.want {
				t.Errorf("data = %q, want %q", data, tc.want)
			}
		})
	}
}

func TestWriteReport(t *testing.T) {
	for _, tc := range []struct {
		name     string
		complete bool
		file     string
	}{
		{"complete", true, "report.md"},
		{"incomplete", false, "report.incomplete.md"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "report.md")
			if err := WriteReport(path, "text", tc.complete); err != nil {
				t.Fatalf("WriteReport: %v", err)
			}
			want := filepath.Join(dir, tc.file)
			if got := ReportFilePath(path, tc.complete); got != want {
				t.Errorf("ReportFilePath = %q, want %q", got, want)
			}
			if got := readFile(t, want); got != "text" {
				t.Errorf("report = %q, want %q", got, "text")
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatalf("read dir: %v", err)
			}
			if len(entries) != 1 {
				t.Errorf("directory holds %d files, want 1", len(entries))
			}
		})
	}
}
