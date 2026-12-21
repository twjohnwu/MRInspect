package toolselecteval

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"mrinspect/internal/mcpserver"
)

var questionIDPattern = regexp.MustCompile(`^[a-z0-9-]{1,40}$`)

// jsonKind names the JSON type of a decoded value the way a schema does.
func jsonKind(v any) string {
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

// schemaProperties returns property name to declared type of a tool's input
// schema.
func schemaProperties(t *testing.T, tool mcpserver.ToolDefinition) map[string]string {
	t.Helper()
	var schema struct {
		Properties map[string]struct {
			Type string `json:"type"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
		t.Fatalf("schema of %s: %v", tool.Name, err)
	}
	out := make(map[string]string, len(schema.Properties))
	for name, p := range schema.Properties {
		out[name] = p.Type
	}
	return out
}

// REQ-07 / S-13: the shipped question bank loads and has the stated
// composition; every args entry matches the tool's input schema.
func TestPrompts_ShippedSetComposition(t *testing.T) {
	tools, err := mcpserver.ToolDefinitions(context.Background())
	if err != nil {
		t.Fatalf("ToolDefinitions: %v", err)
	}
	props := map[string]map[string]string{}
	for _, tl := range tools {
		props[tl.Name] = schemaProperties(t, tl)
	}

	qs, err := LoadQuestions(filepath.Join("..", "..", "eval", "tool-prompts.yaml"), tools)
	if err != nil {
		t.Fatalf("LoadQuestions: %v", err)
	}
	if len(qs) != 24 {
		t.Errorf("question count = %d, want 24", len(qs))
	}

	type group struct{ total, zh, en int }
	groups := map[string]*group{}
	ids := map[string]bool{}
	for _, q := range qs {
		g := groups[q.Tool]
		if g == nil {
			g = &group{}
			groups[q.Tool] = g
		}
		g.total++
		switch q.Lang {
		case "zh":
			g.zh++
		case "en":
			g.en++
		default:
			t.Errorf("question %q: lang %q", q.ID, q.Lang)
		}
		if !questionIDPattern.MatchString(q.ID) {
			t.Errorf("question %q: id does not match the pattern", q.ID)
		}
		if ids[q.ID] {
			t.Errorf("question %q: duplicate id", q.ID)
		}
		ids[q.ID] = true

		if q.Tool == "none" {
			if len(q.Args) != 0 {
				t.Errorf("question %q: none must have no args", q.ID)
			}
			continue
		}
		schema, ok := props[q.Tool]
		if !ok {
			t.Errorf("question %q: tool %q is not a server tool", q.ID, q.Tool)
			continue
		}
		for name, val := range q.Args {
			want, ok := schema[name]
			if !ok {
				t.Errorf("question %q: arg %q is not in the %s schema", q.ID, name, q.Tool)
				continue
			}
			raw, err := json.Marshal(val)
			if err != nil {
				t.Errorf("question %q: arg %q: %v", q.ID, name, err)
				continue
			}
			var decoded any
			if err := json.Unmarshal(raw, &decoded); err != nil {
				t.Errorf("question %q: arg %q: %v", q.ID, name, err)
				continue
			}
			got := jsonKind(decoded)
			if got != want && (want != "number" || got != "integer") {
				t.Errorf("question %q: arg %q is %s, schema says %s", q.ID, name, got, want)
			}
		}
	}

	wantGroups := []string{"none"}
	for _, tl := range tools {
		wantGroups = append(wantGroups, tl.Name)
	}
	for _, name := range wantGroups {
		g := groups[name]
		if g == nil {
			t.Errorf("group %s: no questions", name)
			continue
		}
		if g.total != 6 || g.zh != 3 || g.en != 3 {
			t.Errorf("group %s: total %d zh %d en %d, want 6/3/3", name, g.total, g.zh, g.en)
		}
	}
	if len(groups) != len(wantGroups) {
		t.Errorf("groups = %d, want %d (three tools plus none)", len(groups), len(wantGroups))
	}
}

// loadThenRun is the command's order: load the bank, and only on success
// run it. It returns the load error and how many requests the provider got.
func loadThenRun(t *testing.T, path string, tools []mcpserver.ToolDefinition) (int, error) {
	t.Helper()
	qs, err := LoadQuestions(path, tools)
	prov := &fakeProvider{}
	if err != nil {
		return len(prov.requests), err
	}
	deps, _ := newRunDeps(t, prov, tools, qs, 1)
	if _, err := Run(context.Background(), Options{}, deps); err != nil {
		t.Errorf("Run after a successful load: %v", err)
	}
	return len(prov.requests), nil
}

// REQ-07 / S-14: each kind of invalid bank is refused, the message names the
// bad question, and no request reaches the provider.
func TestPrompts_InvalidSetsAreRejected(t *testing.T) {
	tools, err := mcpserver.ToolDefinitions(context.Background())
	if err != nil {
		t.Fatalf("ToolDefinitions: %v", err)
	}

	good := `- id: good-one
  lang: en
  prompt: Show the findings of review abc.
  tool: list_findings
  args:
    review_id: abc
`
	cases := []struct {
		name string
		yaml string
		want string // the question the error must point at; empty = no check
	}{
		{"duplicate id", good + `- id: good-one
  lang: zh
  prompt: another request
  tool: none
`, "good-one"},
		{"bad id", good + `- id: Bad_ID
  lang: en
  prompt: a request
  tool: none
`, "Bad_ID"},
		{"unknown tool", good + `- id: ghost-tool
  lang: en
  prompt: a request
  tool: no_such_tool
`, "ghost-tool"},
		{"none with args", good + `- id: none-args
  lang: en
  prompt: merge the MR
  tool: none
  args:
    mr_iid: 7
`, "none-args"},
		{"unknown lang", good + `- id: bad-lang
  lang: jp
  prompt: a request
  tool: none
`, "bad-lang"},
		{"missing prompt", good + `- id: no-prompt
  lang: en
  tool: none
`, "no-prompt"},
		{"unknown field", good + `- id: has-note
  lang: en
  prompt: a request
  tool: none
  note: extra
`, "has-note"},
		{"oversize file", good + "# " + strings.Repeat("x", 1<<20) + "\n", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "q.yaml")
			if err := os.WriteFile(path, []byte(tc.yaml), 0o600); err != nil {
				t.Fatal(err)
			}
			calls, loadErr := loadThenRun(t, path, tools)
			if loadErr == nil {
				t.Fatal("LoadQuestions accepted an invalid set")
			}
			if tc.want != "" && !strings.Contains(loadErr.Error(), tc.want) {
				t.Errorf("error %q does not name %q", loadErr, tc.want)
			}
			if calls != 0 {
				t.Errorf("provider calls = %d, want 0", calls)
			}
		})
	}
}
