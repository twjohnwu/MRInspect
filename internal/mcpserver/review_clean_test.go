package mcpserver

import (
	"context"
	"strings"
	"testing"
	"time"

	"mrinspect/internal/testfake"
)

// dirtyTail is control and format characters that must not reach the client.
const dirtyTail = "\x07\x1b\u202e\u2066\u200b\ufeff\u2028"

// TestReviewMR_CleansReviewTextAndHeadSHA covers the output cleaning of
// review_text (keeps \n and \t) and head_sha (keeps neither).
func TestReviewMR_CleansReviewTextAndHeadSHA(t *testing.T) {
	env := newFailureEnv(t)
	env.gl.DefaultMergeRequestResponse.MergeRequest.SHA = "abc\x1b[31m\u202edef\u200b\n"
	env.response = testfake.ProviderResponse{Output: "## Code Review\n## Findings\n## Verdict\n" +
		"tab\there" + dirtyTail + " end\nnext line\nLooks fine overall, nothing blocks merging this change at all.\n"}
	srv, err := New(env.deps())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, stop := context.WithTimeout(context.Background(), time.Minute)
	defer stop()

	res, out, err := srv.reviewMR(ctx, reviewMRInput{ProjectID: fixtureProjectID, MRIID: fixtureMRIID})

	if err != nil || res != nil {
		t.Fatalf("err=%v result=%q, want a success", err, resultText(res))
	}
	if out.HeadSHA != "abc[31mdef" {
		t.Errorf("head_sha = %q, want %q", out.HeadSHA, "abc[31mdef")
	}
	if !strings.Contains(out.ReviewText, "tab\there end\nnext line") {
		t.Errorf("review_text = %q, want the text with \\t and \\n kept and the dirty characters gone", out.ReviewText)
	}
	for _, r := range out.ReviewText {
		if r != '\n' && r != '\t' && (r < 0x20 || r == 0x7f || (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069) ||
			(r >= 0x200b && r <= 0x200d) || r == 0xfeff || r == 0x2028 || r == 0x2029) {
			t.Errorf("review_text still holds U+%04X", r)
		}
	}
	stored, _ := srv.store.Get(out.ReviewID)
	if stored.HeadSHA != out.HeadSHA || stored.ReviewText != out.ReviewText {
		t.Errorf("the stored review differs from the returned one: store holds uncleaned data")
	}
}

// TestReviewMR_SizeCapAppliesAfterCleaning: a review of exactly the cap plus
// stripped characters is within the cap once cleaned, and is returned.
func TestReviewMR_SizeCapAppliesAfterCleaning(t *testing.T) {
	env := newFailureEnv(t)
	env.timeout = 30 * time.Second // the 900000-byte path is slow under -race
	env.response = testfake.ProviderResponse{Output: reviewTextOfLen(maxReviewTextBytes) + "\x07\x07\x07\x07"}
	srv, err := New(env.deps())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, stop := context.WithTimeout(context.Background(), time.Minute)
	defer stop()

	res, out, err := srv.reviewMR(ctx, reviewMRInput{ProjectID: fixtureProjectID, MRIID: fixtureMRIID})

	if err != nil || res != nil {
		t.Fatalf("err=%v result=%v, want a success once the control characters are stripped", err, res)
	}
	if len(out.ReviewText) > maxReviewTextBytes {
		t.Errorf("review text = %d bytes, want at most %d", len(out.ReviewText), maxReviewTextBytes)
	}
}
