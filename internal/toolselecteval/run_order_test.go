package toolselecteval

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"mrinspect/internal/ai"
)

// promptFailingProvider answers with a tool call, except for the prompts that
// end with one of failOn, which get an error. It records every prompt.
type promptFailingProvider struct {
	failOn  []string
	prompts []string
}

func (p *promptFailingProvider) GenerateTurn(_ context.Context, req ai.TurnRequest) (ai.TurnResult, error) {
	p.prompts = append(p.prompts, req.Prompt)
	for _, suffix := range p.failOn {
		if strings.HasSuffix(req.Prompt, suffix) {
			return ai.TurnResult{}, errors.New("provider failure")
		}
	}
	return toolCall("review_mr", `{"mr_iid":1}`), nil
}

// REQ-04, REQ-06 / S-17: requests go out round by round, so one question that
// always fails cannot trip the stop rule; the degraded round only sends the
// questions labelled with the degraded tool.
func TestRun_FailingQuestionDoesNotBlockOthers(t *testing.T) {
	tools := failureTestTools(t)

	t.Run("round by round order", func(t *testing.T) {
		prov := &promptFailingProvider{failOn: []string{"question two"}}
		qs := []Question{
			{ID: "q1", Lang: "en", Prompt: "question one", Tool: "review_mr"},
			{ID: "q2", Lang: "en", Prompt: "question two", Tool: "review_mr"},
			{ID: "q3", Lang: "en", Prompt: "question three", Tool: "review_mr"},
		}
		deps, _ := newRunDeps(t, &fakeProvider{}, tools, qs, 2)
		deps.Provider = prov

		res, err := Run(context.Background(), Options{}, deps)
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		var order []string
		for _, p := range prov.prompts {
			order = append(order, p[strings.LastIndex(p, "question "):])
		}
		wantOrder := []string{
			"question one", "question two", "question three",
			"question one", "question two", "question three",
		}
		if !reflect.DeepEqual(order, wantOrder) {
			t.Errorf("provider received %v, want %v", order, wantOrder)
		}
		if got := res.Incomplete(); got != 2 {
			t.Errorf("Incomplete() = %d, want 2", got)
		}
		if got := len(res.Slots) - res.Incomplete(); got != 4 {
			t.Errorf("completed = %d, want 4", got)
		}
		type key struct {
			id  string
			run int
		}
		var gotSlots []key
		for _, s := range res.Slots {
			gotSlots = append(gotSlots, key{s.Question.ID, s.Run})
		}
		wantSlots := []key{{"q1", 1}, {"q1", 2}, {"q2", 1}, {"q2", 2}, {"q3", 1}, {"q3", 2}}
		if !reflect.DeepEqual(gotSlots, wantSlots) {
			t.Errorf("slots = %v, want %v", gotSlots, wantSlots)
		}
	})

	t.Run("degraded round only sends the degraded tool's questions", func(t *testing.T) {
		prov := &promptFailingProvider{}
		qs := []Question{
			{ID: "q1", Lang: "en", Prompt: "question one", Tool: "review_mr"},
			{ID: "q2", Lang: "en", Prompt: "question two", Tool: "list_findings"},
			{ID: "q3", Lang: "en", Prompt: "question three", Tool: "review_history"},
		}
		deps, _ := newRunDeps(t, &fakeProvider{}, tools, qs, 1)
		deps.Provider = prov

		res, err := Run(context.Background(), Options{Degrade: "review_mr"}, deps)
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if got := len(prov.prompts); got != 4 {
			t.Errorf("provider called %d times, want 4", got)
		}
		if got := len(res.Slots); got != 4 {
			t.Fatalf("len(Slots) = %d, want 4", got)
		}
		var degraded []Slot
		for _, s := range res.Slots {
			if s.Variant == degradedPrefix+"review_mr" {
				degraded = append(degraded, s)
			}
		}
		if len(degraded) != 1 {
			t.Fatalf("degraded slots = %d, want 1", len(degraded))
		}
		if degraded[0].Question.Tool != "review_mr" {
			t.Errorf("degraded slot belongs to a question labelled %q, want review_mr", degraded[0].Question.Tool)
		}
	})
}
