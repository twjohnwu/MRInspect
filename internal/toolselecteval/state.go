package toolselecteval

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"time"

	"mrinspect/internal/mcpserver"
)

// Record is one line of the state file: the raw response of one completed run.
type Record struct {
	Provider    string    `json:"provider"`
	Model       string    `json:"model"`
	RequestHash string    `json:"request_hash"`
	Run         int       `json:"run"`
	Variant     string    `json:"variant"`
	QuestionID  string    `json:"question_id"`
	Tool        string    `json:"tool"`      // name of the first call; empty when no call was made
	ArgsText    string    `json:"args_text"` // raw argument text, at most 8 KiB
	CallCount   int       `json:"call_count"`
	At          time.Time `json:"at"`
}

// hashedTool is the canonical form of one tool definition for hashing.
type hashedTool struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	InputSchema any    `json:"input_schema"`
}

// canonicalTools sorts the definitions by name and decodes every schema so
// that re-encoding orders object keys alphabetically. A schema that is not
// valid JSON is hashed as its raw text.
func canonicalTools(tools []mcpserver.ToolDefinition) []hashedTool {
	out := make([]hashedTool, len(tools))
	for i, t := range tools {
		var schema any
		if err := json.Unmarshal(t.InputSchema, &schema); err != nil {
			schema = string(t.InputSchema)
		}
		out[i] = hashedTool{Name: t.Name, Description: t.Description, InputSchema: schema}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// sha256JSON returns the hex SHA-256 of v's JSON encoding.
func sha256JSON(v any) string {
	// v is built from strings and decoded JSON values, which always encode.
	data, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("toolselecteval: hash input does not encode: %v", err))
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// requestHash is the state key of one request: a hash of what the model
// actually receives (the intro, the prompt and the tool definitions).
func requestHash(prompt string, tools []mcpserver.ToolDefinition) string {
	return sha256JSON(struct {
		Intro  string       `json:"intro"`
		Prompt string       `json:"prompt"`
		Tools  []hashedTool `json:"tools"`
	}{intro, prompt, canonicalTools(tools)})
}

// appendRecord appends one record as a line of the state file, creating the
// file and its directory when needed. A file that does not end with a
// newline gets one first, so the new line stands alone.
func appendRecord(path string, rec Record) error {
	line, err := json.Marshal(rec)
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

// ToolsHash hashes the tool definitions; Run's state key and the report
// header share it.
func ToolsHash(tools []mcpserver.ToolDefinition) string {
	return sha256JSON(canonicalTools(tools))
}

// stateKey identifies one completed run in the state file: the request hash
// already covers the prompt and the tool definitions sent.
type stateKey struct {
	Provider    string
	Model       string
	RequestHash string
	Run         int
}

// key returns the state key of the record.
func (rec Record) key() stateKey {
	return stateKey{Provider: rec.Provider, Model: rec.Model, RequestHash: rec.RequestHash, Run: rec.Run}
}

// loadState reads the state file into a map from key to the last record
// carrying it, writing a Warn for every line it cannot read. A missing file
// is an empty state. A Warn names the line number only, never its content.
func loadState(path string, log *slog.Logger) map[stateKey]Record {
	state := map[stateKey]Record{}
	f, err := os.Open(path)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			log.Warn("state file unreadable", "error", err)
		}
		return state
	}
	defer func() { _ = f.Close() }()

	// ReadBytes has no line length limit, unlike a default-sized Scanner.
	reader := bufio.NewReader(f)
	for n := 1; ; n++ {
		line, readErr := reader.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			var rec Record
			if err := json.Unmarshal(line, &rec); err != nil || rec.RequestHash == "" {
				log.Warn("state line skipped", "line", n)
			} else {
				state[rec.key()] = rec
			}
		}
		if readErr != nil {
			if !errors.Is(readErr, io.EOF) {
				log.Warn("state file read stopped", "line", n, "error", readErr)
			}
			return state
		}
	}
}
