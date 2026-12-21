package toolselecteval

import (
	"encoding/json"
	"reflect"
)

// noTool is the question label meaning "the model should not call any tool".
const noTool = "none"

// Outcome is the score of one completed run against its question.
type Outcome struct{ ToolHit, StrictHit bool }

// Score scores a recorded response against a labelled question. Only the
// first tool call counts. A "none" question is right only when no call was
// made. Labelled arguments are compared by decoded JSON value; extra
// arguments from the model are ignored and a missing one is a strict miss.
func Score(q Question, r Record) Outcome {
	if q.Tool == noTool {
		hit := r.Tool == ""
		return Outcome{ToolHit: hit, StrictHit: hit}
	}
	if r.Tool == "" || r.Tool != q.Tool {
		return Outcome{}
	}
	return Outcome{ToolHit: true, StrictHit: argsMatch(q.Args, r.ArgsText)}
}

// argsMatch reports whether every labelled argument equals the model's
// argument of the same name. Text that is not a JSON object counts as no
// arguments at all.
func argsMatch(want map[string]any, argsText string) bool {
	var got map[string]any
	if err := json.Unmarshal([]byte(argsText), &got); err != nil {
		got = nil
	}
	for key, w := range want {
		g, ok := got[key]
		if !ok || !reflect.DeepEqual(w, g) {
			return false
		}
	}
	return true
}
