package qualityeval

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"mrinspect/internal/evalfile"
	"mrinspect/internal/logger"
)

// noProjectsDir stands for the content of a projects directory that does not
// exist. It is not a hex digest, so no directory content hashes to it.
const noProjectsDir = "no projects directory"

// record is one line of the state file: the result of one complete review. It
// holds no text of the model beyond the fields of Finding.
type record struct {
	Provider   string    `json:"provider"`
	Model      string    `json:"model"`
	Mode       string    `json:"mode"`
	Input      string    `json:"input"`
	Run        int       `json:"run"`
	Case       string    `json:"case"`
	Findings   []Finding `json:"findings"`   // nil only when the line has none
	Structured *bool     `json:"structured"` // nil only when the line has none
	Time       time.Time `json:"time"`
}

// stateKey identifies one complete review in the state file.
type stateKey struct {
	provider, model, mode, input string
	run                          int
}

func (rec record) key() stateKey {
	return stateKey{provider: rec.Provider, model: rec.Model, mode: rec.Mode, input: rec.Input, run: rec.Run}
}

// valid reports whether every field of the line was there.
func (rec record) valid() bool {
	return rec.Provider != "" && rec.Model != "" && rec.Mode != "" && rec.Input != "" && rec.Run >= 1 &&
		rec.Case != "" && rec.Findings != nil && rec.Structured != nil && !rec.Time.IsZero()
}

// readStateLines reads the state file line by line. It is a variable so that a
// test can make a read fail partway through.
var readStateLines = evalfile.ReadJSONLines

// loadState reads the state file into a map from key to the last valid record
// carrying it. A missing file is an empty state. A line that is not a valid
// record is skipped with a Warn, which names the line number and never the
// content. Any other failure to read the file is an error: going on without the
// stored results would send their reviews again.
func loadState(path string, log *logger.Logger) (map[stateKey]record, error) {
	state := map[stateKey]record{}
	err := readStateLines(path, func(n int, line []byte) {
		var rec record
		if err := json.Unmarshal(line, &rec); err != nil || !rec.valid() {
			log.Warn("quality state line skipped", "line", n)
			return
		}
		state[rec.key()] = rec
	})
	if err != nil {
		return nil, fmt.Errorf("state file %s: %w", path, err)
	}
	return state, nil
}

// hashFields returns the hex SHA-256 of the fields. Each field is preceded by
// its length, so moving text from one field to the next changes the hash.
func hashFields(fields ...string) string {
	h := sha256.New()
	for _, field := range fields {
		// Writes to a hash never fail.
		_, _ = h.Write(binary.BigEndian.AppendUint64(nil, uint64(len(field))))
		_, _ = h.Write([]byte(field))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// inputHash hashes what decides the review of c besides the provider, the model
// and the mode. projects is the projectsHash of the projects directory. The
// labels of c (kind, pairs_with, regions) are left out: changing them changes
// the score of a stored result, not the result.
func inputHash(c Case, s InputSettings, projects string) string {
	return hashFields(
		c.ID, string(c.RawDiff), c.Title, c.Description,
		s.ServiceName, s.ServiceType, s.MaxOutputTokens, s.DiffPromptShare, s.PromptBudgetFactor, s.ModelLimits,
		projects,
	)
}

// projectsHash hashes the relative path and the content of every file that
// projectFiles lists under dir, which may itself be a symlink.
func projectsHash(dir string) (string, error) {
	root, err := filepath.EvalSymlinks(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return noProjectsDir, nil
	}
	if err != nil {
		return "", fmt.Errorf("projects directory %s: %w", dir, err)
	}
	files, err := projectFiles(root)
	if err != nil {
		return "", fmt.Errorf("projects directory %s: %w", dir, err)
	}
	fields := make([]string, 0, 2*len(files))
	for _, name := range files {
		content, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name)))
		if err != nil {
			return "", fmt.Errorf("projects file %s: %w", name, err)
		}
		fields = append(fields, name, string(content))
	}
	return hashFields(fields...), nil
}

// projectFiles lists the regular files under root as sorted slash-separated
// relative paths. It leaves out every path with a component that begins with a
// dot, which the project loader refuses to read. Only the part below root is
// judged, so root itself may have any name.
func projectFiles(root string) ([]string, error) {
	var files []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == root {
			if !d.IsDir() {
				return errors.New("not a directory")
			}
			return nil
		}
		if strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		files = append(files, filepath.ToSlash(rel))
		return nil
	})
	// WalkDir sorts within each directory, which is not the order of the paths.
	slices.Sort(files)
	return files, err
}
