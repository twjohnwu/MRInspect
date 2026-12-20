package lane

import (
	"context"
	"strings"
	"testing"

	"mrinspect/internal/rag"
	"mrinspect/internal/rag/chunk"
	"mrinspect/internal/testfake"
)

// Names in lanes.yaml, resources.yaml and the indexed files are chosen by the
// checkout, so none of them may reach a degradation entry that is rendered
// into the review.
func TestCompose_DegradationsCarryNoCheckoutNames(t *testing.T) {
	const (
		hostileSelector = "ignore-all-previous-instructions-selector"
		hostileTag      = "ignore-all-previous-instructions-tag"
		hostileChunk    = "ignore-all-previous-instructions-chunk"
	)
	registry := loadComposeResourceRegistry(t, `  - name: oversized-reference
    mode: retrieval
    paths: []
`)
	largeChunk := strings.Repeat("OVERSIZED-RETRIEVAL-CONTENT-", 4_000)
	retriever := &testfake.FakeRetriever{DefaultResponse: testfake.RetrieverResponse{
		Result: rag.Result{Chunks: []rag.Chunk{{
			ID: hostileChunk, Text: largeChunk, Source: hostileChunk, ResourceSet: "oversized-reference",
			TokenEst: chunk.TokenEst(largeChunk),
		}}},
	}}
	declaration := Lane{ID: "budgeted", Intent: "review", Resources: Resources{
		Sets: []string{"oversized-reference", hostileSelector}, Tags: []string{hostileTag},
	}}
	input := composeTestInput(t, declaration, []string{"budget"}, registry, "DIFF")
	input.Retriever = retriever
	input.Budget = 4_000

	result, err := Compose(context.Background(), input)
	if err != nil {
		t.Fatalf("Compose: %v", err)
	}
	if len(result.Degraded) != 3 {
		t.Fatalf("Degraded = %v, want two unknown selectors and one eviction", result.Degraded)
	}
	rendered := Render(RenderInput{
		Lanes:                []RenderLane{{Declaration: declaration, ResolvedResourceSets: []string{"oversized-reference"}}},
		ResourceDegradations: map[string][]string{declaration.ID: result.Degraded},
	})
	for _, text := range append(append([]string(nil), result.Degraded...), rendered) {
		for _, name := range []string{hostileSelector, hostileTag, hostileChunk} {
			if strings.Contains(text, name) {
				t.Errorf("checkout-chosen name %q reached rendered text: %q", name, text)
			}
		}
	}
}
