package qualityeval

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"mrinspect/internal/gitlab"
)

const (
	gitHeader = "diff --git "
	oldHeader = "--- "
	newHeader = "+++ "
	devNull   = "/dev/null"
)

var hunkRule = regexp.MustCompile(`^@@ -\d+(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

// ignoredHeaders are the git header lines that carry nothing the eval uses.
var ignoredHeaders = []string{
	"index ", "old mode ", "new mode ", "similarity index ",
	"dissimilarity index ",
}

// binaryMarkers start the lines git writes in place of hunks for a binary file.
var binaryMarkers = []string{"Binary files ", "GIT binary patch"}

// LineRange is an inclusive range of new-file line numbers.
type LineRange struct{ Start, End int }

// FileDiff is the change a unified diff makes to one file. As in GitLab's
// changes list, an added file has OldPath equal to NewPath and a deleted file
// has NewPath equal to OldPath.
type FileDiff struct {
	OldPath, NewPath                  string
	NewFile, DeletedFile, RenamedFile bool
	Hunks                             string      // from the first "@@" line on
	Ranges                            []LineRange // new-file lines of each hunk
	Changed                           bool        // a hunk adds or removes a line

	// The header lines as written, which later lines do not overwrite.
	gitNames           string   // the rest of the "diff --git" line, if any
	oldNames, newNames []string // paths of "---", "+++", "rename" and "copy" lines
}

// Changes builds the GitLab change objects of the parsed files.
func Changes(files []FileDiff) []gitlab.Change {
	changes := make([]gitlab.Change, 0, len(files))
	for _, f := range files {
		changes = append(changes, gitlab.Change{
			OldPath:     f.OldPath,
			NewPath:     f.NewPath,
			Diff:        f.Hunks,
			NewFile:     f.NewFile,
			RenamedFile: f.RenamedFile,
			DeletedFile: f.DeletedFile,
		})
	}
	return changes
}

// diffParser walks the lines of a unified diff.
type diffParser struct {
	lines []string // each keeps its line ending
	pos   int
	files []FileDiff
	named bool // the last file has had its "---" and "+++" lines
}

// ParseDiff splits a unified diff into one entry per file. Hunk bodies are read
// by the line counts of their headers, and any line that fits nowhere is an
// error.
func ParseDiff(data []byte) ([]FileDiff, error) {
	p := &diffParser{lines: strings.SplitAfter(string(data), "\n")}
	if p.lines[len(p.lines)-1] == "" {
		p.lines = p.lines[:len(p.lines)-1]
	}
	for p.pos < len(p.lines) {
		if err := p.step(); err != nil {
			return nil, fmt.Errorf("line %d: %w", p.pos+1, err)
		}
	}
	for i := range p.files {
		finishPaths(&p.files[i])
	}
	return p.files, nil
}

// line returns the line at i without its line ending, or "" past the end.
func (p *diffParser) line(i int) string {
	if i >= len(p.lines) {
		return ""
	}
	return strings.TrimRight(p.lines[i], "\r\n")
}

// step consumes the header line or the hunk at the current position.
func (p *diffParser) step() error {
	line := p.line(p.pos)
	switch {
	case strings.HasPrefix(line, gitHeader):
		return p.startGitFile(strings.TrimPrefix(line, gitHeader))
	case strings.HasPrefix(line, oldHeader) && strings.HasPrefix(p.line(p.pos+1), newHeader):
		return p.fileNames(line, p.line(p.pos+1))
	case strings.HasPrefix(line, "@@ "):
		return p.hunk(line)
	case isBinaryMarker(line):
		return fmt.Errorf("%q: binary changes are not supported", line)
	case line != "" && !p.extendedHeader(line):
		return fmt.Errorf("unexpected %q", line)
	}
	p.pos++
	return nil
}

// startGitFile opens the file of a "diff --git" line.
func (p *diffParser) startGitFile(names string) error {
	oldPath, newPath, ok := strings.Cut(names, " ")
	if !ok {
		return fmt.Errorf("unreadable file header %q", names)
	}
	p.files = append(p.files, FileDiff{OldPath: stripSide(oldPath), NewPath: stripSide(newPath), gitNames: names})
	p.named = false
	p.pos++
	return nil
}

// fileNames reads a "---" and "+++" pair. It opens a new file unless a
// "diff --git" line has just done so.
func (p *diffParser) fileNames(oldLine, newLine string) error {
	oldPath := headerPath(strings.TrimPrefix(oldLine, oldHeader))
	newPath := headerPath(strings.TrimPrefix(newLine, newHeader))
	if oldPath == "" && newPath == "" {
		return errors.New("file header names no file")
	}
	if len(p.files) == 0 || p.named {
		p.files = append(p.files, FileDiff{})
	}
	f := &p.files[len(p.files)-1]
	f.OldPath, f.NewPath = oldPath, newPath
	f.NewFile = oldPath == ""
	f.DeletedFile = newPath == ""
	if oldPath != "" {
		f.oldNames = append(f.oldNames, oldPath)
	}
	if newPath != "" {
		f.newNames = append(f.newNames, newPath)
	}
	p.named = true
	p.pos += 2
	return nil
}

// extendedHeader applies a git header line of the current file, and reports
// whether line is one.
func (p *diffParser) extendedHeader(line string) bool {
	if len(p.files) == 0 {
		return false
	}
	f := &p.files[len(p.files)-1]
	switch {
	case strings.HasPrefix(line, "new file mode "):
		f.NewFile = true
	case strings.HasPrefix(line, "deleted file mode "):
		f.DeletedFile = true
	case strings.HasPrefix(line, "rename from "):
		f.OldPath, f.RenamedFile = strings.TrimPrefix(line, "rename from "), true
		f.oldNames = append(f.oldNames, f.OldPath)
	case strings.HasPrefix(line, "rename to "):
		f.NewPath, f.RenamedFile = strings.TrimPrefix(line, "rename to "), true
		f.newNames = append(f.newNames, f.NewPath)
	case strings.HasPrefix(line, "copy from "):
		f.oldNames = append(f.oldNames, strings.TrimPrefix(line, "copy from "))
	case strings.HasPrefix(line, "copy to "):
		f.newNames = append(f.newNames, strings.TrimPrefix(line, "copy to "))
	default:
		for _, prefix := range ignoredHeaders {
			if strings.HasPrefix(line, prefix) {
				return true
			}
		}
		return false
	}
	return true
}

// isBinaryMarker reports whether line announces a binary change.
func isBinaryMarker(line string) bool {
	return slices.ContainsFunc(binaryMarkers, func(marker string) bool {
		return strings.HasPrefix(line, marker)
	})
}

// hunk consumes the hunk that starts with header.
func (p *diffParser) hunk(header string) error {
	if !p.named {
		return errors.New("hunk before any file header")
	}
	oldLeft, newStart, newCount, err := hunkCounts(header)
	if err != nil {
		return err
	}
	f := &p.files[len(p.files)-1]
	start := p.pos
	p.pos++
	if err := p.hunkBody(f, oldLeft, newCount); err != nil {
		return err
	}
	f.Hunks += strings.Join(p.lines[start:p.pos], "")
	if newCount > 0 {
		f.Ranges = append(f.Ranges, LineRange{Start: newStart, End: newStart + newCount - 1})
	}
	return nil
}

// hunkBody consumes the old and new lines a hunk header announced.
func (p *diffParser) hunkBody(f *FileDiff, oldLeft, newLeft int) error {
	// A "\ No newline at end of file" line counts on neither side.
	for oldLeft > 0 || newLeft > 0 || strings.HasPrefix(p.line(p.pos), `\`) {
		if p.pos >= len(p.lines) {
			return errors.New("hunk is shorter than its header says")
		}
		switch line := p.line(p.pos); {
		case line == "" || line[0] == ' ':
			oldLeft, newLeft = oldLeft-1, newLeft-1
		case line[0] == '-':
			oldLeft, f.Changed = oldLeft-1, true
		case line[0] == '+':
			newLeft, f.Changed = newLeft-1, true
		case line[0] != '\\':
			return fmt.Errorf("unexpected %q inside a hunk", line)
		}
		if oldLeft < 0 || newLeft < 0 {
			return errors.New("hunk does not match its header counts")
		}
		p.pos++
	}
	return nil
}

// hunkCounts reads the old line count and the new start and count of a hunk
// header. An omitted count means one line.
func hunkCounts(header string) (oldCount, newStart, newCount int, err error) {
	m := hunkRule.FindStringSubmatch(header)
	if m == nil {
		return 0, 0, 0, fmt.Errorf("malformed hunk header %q", header)
	}
	var values [3]int
	for i, text := range m[1:] {
		if text == "" {
			values[i] = 1
			continue
		}
		if values[i], err = strconv.Atoi(text); err != nil {
			return 0, 0, 0, fmt.Errorf("malformed hunk header %q: %w", header, err)
		}
	}
	return values[0], values[1], values[2], nil
}

// headerPath reads the path of a "---" or "+++" line; "" means /dev/null.
func headerPath(value string) string {
	name, _, _ := strings.Cut(value, "\t")
	if name == devNull {
		return ""
	}
	return stripSide(name)
}

// stripSide removes the one "a/" or "b/" git puts before a path.
func stripSide(name string) string {
	if rest, ok := strings.CutPrefix(name, "a/"); ok {
		return rest
	}
	rest, _ := strings.CutPrefix(name, "b/")
	return rest
}

// finishPaths gives the absent side of an added or deleted file the other path.
func finishPaths(f *FileDiff) {
	if f.NewFile {
		f.OldPath = f.NewPath
	}
	if f.DeletedFile {
		f.NewPath = f.OldPath
	}
	f.RenamedFile = f.OldPath != f.NewPath
}
