package lane

import (
	"context"
	"errors"
	"strings"
	"testing"

	"mrinspect/internal/ai"
	"mrinspect/internal/prompt"
	"mrinspect/internal/rag"
	"mrinspect/internal/rag/chunk"
	"mrinspect/internal/testfake"
)

func normativeEvictionInput(t *testing.T) ComposeInput {
	t.Helper()
	registry := loadComposeResourceRegistry(t, `  - name: binding-standards
    mode: full
    paths: []
`)
	largeDoc := strings.Repeat("OVERSIZED-BINDING-STANDARD-", 4_000)
	declaration := Lane{ID: "budgeted-normative", Intent: "review binding standards", Resources: Resources{Sets: []string{"binding-standards"}}}
	input := composeTestInput(t, declaration, []string{"budget"}, registry, "NORMATIVE-EVICTION-DIFF")
	input.FullLoader = &testfake.FakeFullLoader{DefaultResponse: testfake.FullLoaderResponse{
		Result: rag.FullResult{Docs: []rag.FullDoc{{
			Source: "binding-standards", ResourceSet: "binding-standards",
			Bytes: []byte(largeDoc), TokenEst: chunk.TokenEst(largeDoc),
		}}},
	}}
	input.Budget = 4_000
	input.NormativeEvictionPolicy = "fail"
	return input
}

func TestNormativeEvictionIsASentinelAndATypedFlag(t *testing.T) {
	input := normativeEvictionInput(t)
	if _, err := Compose(context.Background(), input); !errors.Is(err, prompt.ErrNormativeEvicted) {
		t.Fatalf("Compose error = %v, want errors.Is prompt.ErrNormativeEvicted", err)
	}

	got := executeLaneWithOptions(context.Background(), input, nil, 1, ai.GenerateOptions{}, nil, nil)
	if got.Failure == nil || got.Failure.Kind != FailureKindCompose {
		t.Fatalf("want compose failure, got %+v", got.Failure)
	}
	if !got.Failure.NormativeEvicted {
		t.Errorf("LaneFailure.NormativeEvicted = false, want true")
	}
	if want := "compose lane prompt failed: normative section evicted"; got.Failure.Reason != want {
		t.Errorf("Reason = %q, want %q", got.Failure.Reason, want)
	}
}
