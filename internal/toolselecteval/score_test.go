package toolselecteval

import "testing"

// TestScore_DecisionTable covers REQ-03 / S-06: the twelve scoring cases.
func TestScore_DecisionTable(t *testing.T) {
	both := Outcome{ToolHit: true, StrictHit: true}
	toolOnly := Outcome{ToolHit: true}
	miss := Outcome{}

	args34 := map[string]any{"mr_iid": float64(34)}
	argsProject := map[string]any{"project_id": "12"}
	labelled := func(tool string, args map[string]any) Question {
		return Question{ID: "q", Lang: "en", Prompt: "p", Tool: tool, Args: args}
	}
	resp := func(tool, argsText string, calls int) Record {
		return Record{Tool: tool, ArgsText: argsText, CallCount: calls}
	}

	tests := []struct {
		name string
		q    Question
		r    Record
		want Outcome
	}{
		{"1 same tool, all args match", labelled("get_review", args34), resp("get_review", `{"mr_iid":34}`, 1), both},
		{"2 same tool, an arg differs", labelled("get_review", args34), resp("get_review", `{"mr_iid":35}`, 1), toolOnly},
		{"3 different (unknown) tool", labelled("get_review", args34), resp("no_such_tool", `{"mr_iid":34}`, 1), miss},
		{"4 tool expected, no call", labelled("get_review", args34), resp("", "", 0), miss},
		{"5 none expected, no call", labelled("none", nil), resp("", "", 0), both},
		{"6 none expected, a call", labelled("none", nil), resp("get_review", `{}`, 1), miss},
		{"7 expected 34, model gave string \"34\"", labelled("get_review", args34), resp("get_review", `{"mr_iid":"34"}`, 1), toolOnly},
		{"8 expected 34, model gave 34.0", labelled("get_review", args34), resp("get_review", `{"mr_iid":34.0}`, 1), both},
		{"9 expected string \"12\", model gave number 12", labelled("get_review", argsProject), resp("get_review", `{"project_id":12}`, 1), toolOnly},
		{"10 model adds an extra arg", labelled("get_review", args34), resp("get_review", `{"mr_iid":34,"extra":"x"}`, 1), both},
		{"11 model args are not a JSON object", labelled("get_review", args34), resp("get_review", `[34]`, 1), toolOnly},
		{"12 two calls, first matches", labelled("get_review", args34), resp("get_review", `{"mr_iid":34}`, 2), both},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Score(tt.q, tt.r); got != tt.want {
				t.Errorf("Score() = %+v, want %+v", got, tt.want)
			}
		})
	}
}
