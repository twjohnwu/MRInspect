// Package toolselecteval measures how often a model picks the right MCP tool
// and fills its key arguments, scoring recorded responses against labelled
// questions.
package toolselecteval

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"

	"mrinspect/internal/mcpserver"
)

const (
	// maxQuestionsBytes is the largest question file LoadQuestions accepts.
	maxQuestionsBytes = 1 << 20
	// noneTool labels a question that none of the server's tools can serve.
	noneTool = "none"
	langZH   = "zh"
	langEN   = "en"
)

var idRule = regexp.MustCompile(`^[a-z0-9-]{1,40}$`)

// Question is one labelled request of the tool-selection question bank.
type Question struct {
	ID, Lang, Prompt, Tool string
	Args                   map[string]any // converted to JSON values at load time
}

// questionFields is the on-disk shape of a question; unknown fields are
// refused when it is decoded.
type questionFields struct {
	ID     string         `yaml:"id"`
	Lang   string         `yaml:"lang"`
	Prompt string         `yaml:"prompt"`
	Tool   string         `yaml:"tool"`
	Args   map[string]any `yaml:"args"`
}

// LoadQuestions reads and checks the question bank at path against the
// server's tool definitions. It refuses the whole bank on the first broken
// question, so no request is sent for a malformed set.
func LoadQuestions(path string, tools []mcpserver.ToolDefinition) ([]Question, error) {
	data, err := readBounded(path)
	if err != nil {
		return nil, err
	}
	var nodes []yaml.Node
	if err := yaml.Unmarshal(data, &nodes); err != nil {
		return nil, fmt.Errorf("toolselecteval: parse %s: %w", path, err)
	}
	if len(nodes) == 0 {
		return nil, fmt.Errorf("toolselecteval: %s holds no questions", path)
	}
	schemas, err := argTypesByTool(tools)
	if err != nil {
		return nil, err
	}

	seen := make(map[string]bool, len(nodes))
	questions := make([]Question, 0, len(nodes))
	for i := range nodes {
		q, err := checkQuestion(&nodes[i], schemas)
		if err != nil {
			return nil, fmt.Errorf("toolselecteval: question %s: %w", questionLabel(&nodes[i], i+1), err)
		}
		if seen[q.ID] {
			return nil, fmt.Errorf("toolselecteval: question %q: duplicate id", q.ID)
		}
		seen[q.ID] = true
		questions = append(questions, q)
	}
	return questions, nil
}

// readBounded reads path, refusing a file larger than maxQuestionsBytes
// without holding more than one byte past the limit.
func readBounded(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("toolselecteval: open questions: %w", err)
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxQuestionsBytes+1))
	if err != nil {
		return nil, fmt.Errorf("toolselecteval: read questions: %w", err)
	}
	if len(data) > maxQuestionsBytes {
		return nil, fmt.Errorf("toolselecteval: %s is larger than %d bytes", path, maxQuestionsBytes)
	}
	return data, nil
}

// argTypesByTool maps each tool name to its input schema's property types.
func argTypesByTool(tools []mcpserver.ToolDefinition) (map[string]map[string]string, error) {
	out := make(map[string]map[string]string, len(tools))
	for _, t := range tools {
		var schema struct {
			Properties map[string]struct {
				Type string `json:"type"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(t.InputSchema, &schema); err != nil {
			return nil, fmt.Errorf("toolselecteval: input schema of %s: %w", t.Name, err)
		}
		types := make(map[string]string, len(schema.Properties))
		for name, p := range schema.Properties {
			types[name] = p.Type
		}
		out[t.Name] = types
	}
	return out, nil
}

// questionLabel names a question by its id, or by its 1-based position when
// the id is missing or unreadable.
func questionLabel(n *yaml.Node, pos int) string {
	var f struct {
		ID string `yaml:"id"`
	}
	if err := n.Decode(&f); err == nil && f.ID != "" {
		return fmt.Sprintf("%q", f.ID)
	}
	return fmt.Sprintf("#%d", pos)
}

// checkQuestion decodes one question strictly and applies the field rules.
func checkQuestion(n *yaml.Node, schemas map[string]map[string]string) (Question, error) {
	raw, err := yaml.Marshal(n)
	if err != nil {
		return Question{}, fmt.Errorf("re-encode: %w", err)
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	var f questionFields
	if err := dec.Decode(&f); err != nil {
		return Question{}, fmt.Errorf("decode: %w", err)
	}

	if !idRule.MatchString(f.ID) {
		return Question{}, fmt.Errorf("id %q does not match %s", f.ID, idRule)
	}
	if f.Lang != langZH && f.Lang != langEN {
		return Question{}, fmt.Errorf("lang %q must be %s or %s", f.Lang, langZH, langEN)
	}
	if strings.TrimSpace(f.Prompt) == "" {
		return Question{}, errors.New("prompt is empty")
	}
	args, err := checkArgs(f, schemas)
	if err != nil {
		return Question{}, err
	}
	return Question{ID: f.ID, Lang: f.Lang, Prompt: f.Prompt, Tool: f.Tool, Args: args}, nil
}

// checkArgs checks the tool label and its args, and returns the args as
// plain JSON values.
func checkArgs(f questionFields, schemas map[string]map[string]string) (map[string]any, error) {
	if f.Tool == noneTool {
		if len(f.Args) != 0 {
			return nil, errors.New("tool none must not carry args")
		}
		return nil, nil
	}
	types, ok := schemas[f.Tool]
	if !ok {
		return nil, fmt.Errorf("tool %q is not a server tool", f.Tool)
	}
	args := make(map[string]any, len(f.Args))
	for name, val := range f.Args {
		want, ok := types[name]
		if !ok {
			return nil, fmt.Errorf("arg %q is not in the %s input schema", name, f.Tool)
		}
		jv, err := toJSONValue(val)
		if err != nil {
			return nil, fmt.Errorf("arg %q: %w", name, err)
		}
		if got := schemaKind(jv); got != want && (want != "number" || got != "integer") {
			return nil, fmt.Errorf("arg %q is %s, the %s schema says %s", name, got, f.Tool, want)
		}
		args[name] = jv
	}
	return args, nil
}

// toJSONValue round-trips v through JSON so it holds only plain JSON values
// (numbers become float64), the form a model's arguments decode to.
func toJSONValue(v any) (any, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// schemaKind names the JSON type of a decoded value the way a schema does.
func schemaKind(v any) string {
	switch x := v.(type) {
	case string:
		return "string"
	case bool:
		return "boolean"
	case float64:
		if x == float64(int64(x)) {
			return "integer"
		}
		return "number"
	case nil:
		return "null"
	case []any:
		return "array"
	default:
		return "object"
	}
}
