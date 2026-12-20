package mcpserver

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"mrinspect/internal/reviewer"
)

// TestStore_KeepsNewest32 covers REQ-04 / S-12.
func TestStore_KeepsNewest32(t *testing.T) {
	srv, cs := newTestSession(t)

	// GIVEN 33 review results stored in a row
	var ids []string
	var stored []storedReview
	for i := 0; i < 33; i++ {
		r := storedReview{
			ProjectID:  "42",
			MRIID:      i + 1,
			HeadSHA:    fmt.Sprintf("sha%02d", i),
			Mode:       "single",
			ReviewText: fmt.Sprintf("review text %d", i),
			Findings:   reviewer.FindingsResult{Available: true, Partial: i%2 == 0},
		}
		stored = append(stored, r)
		ids = append(ids, srv.store.Put(r))
	}

	// WHEN the first and second review ids are looked up
	_, firstFound := srv.store.Get(ids[0])
	second, secondFound := srv.store.Get(ids[1])

	// THEN the first is gone
	if firstFound {
		t.Errorf("first review: want evicted, still found")
	}
	// AND the second is found, equal to what was stored
	if !secondFound {
		t.Errorf("second review: want found, not found")
	} else if !reflect.DeepEqual(second, stored[1]) {
		t.Errorf("second review: want %+v, got %+v", stored[1], second)
	}
	// AND the 33 review ids are pairwise distinct (and non-empty)
	seen := map[string]bool{}
	for _, id := range ids {
		if id == "" || seen[id] {
			t.Errorf("review id %q: want unique and non-empty", id)
		}
		seen[id] = true
	}
	if got := srv.store.Len(); got != 32 {
		t.Errorf("Len: want 32, got %d", got)
	}

	// AND list_findings with the first review id returns tool error review_not_found
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "list_findings",
		Arguments: map[string]any{"review_id": ids[0]},
	})
	if err != nil {
		t.Fatalf("list_findings: want a tool error result, got protocol error %v", err)
	}
	if !res.IsError {
		t.Errorf("list_findings: want IsError, got %q", resultText(res))
	}
	if text := resultText(res); !strings.HasPrefix(text, "review_not_found") {
		t.Errorf("list_findings: text want prefix review_not_found, got %q", text)
	}
}

func TestReviewStore_Delete(t *testing.T) {
	st := newReviewStore()
	id := st.Put(storedReview{ProjectID: "1"})
	other := st.Put(storedReview{ProjectID: "2"})
	st.Delete(id)
	st.Delete("unknown")
	if _, ok := st.Get(id); ok {
		t.Errorf("review %s still stored after Delete", id)
	}
	if _, ok := st.Get(other); !ok || st.Len() != 1 {
		t.Errorf("Delete removed another review: len = %d", st.Len())
	}
}
