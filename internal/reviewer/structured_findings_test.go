package reviewer

import (
	"context"
	"errors"
	"strings"
	"testing"

	"mrinspect/internal/ai"
	"mrinspect/internal/gitlab"
)

type structuredFindingsProvider struct {
	prompts []string
}

func (p *structuredFindingsProvider) Generate(_ context.Context, prompt string, _ ai.GenerateOptions) (string, error) {
	p.prompts = append(p.prompts, prompt)
	if strings.HasPrefix(prompt, "reflection") {
		return "REVIEW VALIDATED", nil
	}
	return "## Code Review\n## Findings\nNo findings.\n## Verdict\nApproved", nil
}

func (*structuredFindingsProvider) Name() string { return "structured-findings-fake" }

// TestStructuredFindings_ContractOnlyOnSinglePrompt verifies REQ-01 / S-01.
func TestStructuredFindings_ContractOnlyOnSinglePrompt(t *testing.T) {
	ctx := context.Background()
	mr := gitlab.MergeRequest{IID: 7, Title: "Structured findings"}

	t.Run("single first attempt", func(t *testing.T) {
		const composerOutput = "COMPOSER-FULL-OUTPUT\nwith all review context"
		r, _ := newReviewerFixture(t, fakeComposer{prompt: composerOutput})
		provider := &fakeProvider{}
		r.ai = provider

		if _, err := r.generateReview(ctx, "diff --git a/a.go b/a.go", mr); err != nil {
			t.Fatalf("generateReview: %v", err)
		}
		if len(provider.prompts) != 1 {
			t.Fatalf("provider prompt count = %d, want 1", len(provider.prompts))
		}
		if !strings.HasPrefix(provider.prompts[0], composerOutput) {
			t.Errorf("first single prompt does not start with the full composer output: %q", provider.prompts[0])
		}
		if !strings.HasSuffix(provider.prompts[0], singleFindingsContract) {
			t.Errorf("first single prompt does not end with singleFindingsContract")
		}
	})

	t.Run("single retry attempt", func(t *testing.T) {
		provider := &sequencedProvider{responses: []string{
			"## Code Review\n## Findings\nFirst attempt.\n## Verdict\nRejected",
			"## Code Review\n## Findings\nSecond attempt.\n## Verdict\nApproved",
		}}
		validationCalls := 0
		v := configurableValidator{validateReviewContent: func(string) error {
			validationCalls++
			if validationCalls == 1 {
				return errors.New("reject first reply")
			}
			return nil
		}}
		r, _ := newReviewerFixture(t, fakeComposer{prompt: "single prompt"})
		r.ai = provider
		r.validator = v
		r.cfg.Validation.AIRetryAttempts = 2

		if _, err := r.generateReview(ctx, "diff --git a/a.go b/a.go", mr); err != nil {
			t.Fatalf("generateReview: %v", err)
		}
		if len(provider.prompts) != 2 {
			t.Fatalf("provider prompt count = %d, want 2", len(provider.prompts))
		}
		if !strings.HasSuffix(provider.prompts[1], singleFindingsContract) {
			t.Errorf("second single prompt does not end with singleFindingsContract")
		}
	})

	t.Run("reflect prompt", func(t *testing.T) {
		provider := &structuredFindingsProvider{}
		r, _ := newReviewerFixture(t, fakeComposer{prompt: "single prompt"})
		r.ai = provider

		if _, _, err := r.generateReviewForExplicitMode(ctx, EvalModeReflect, "diff --git a/a.go b/a.go", nil, mr); err != nil {
			t.Fatalf("generate reflect review: %v", err)
		}
		if len(provider.prompts) != 2 {
			t.Fatalf("provider prompt count = %d, want 2 including reflection", len(provider.prompts))
		}
		if !strings.HasPrefix(provider.prompts[1], "reflection") {
			t.Fatalf("second provider prompt is not the reflection prompt: %q", provider.prompts[1])
		}
		if !strings.HasSuffix(provider.prompts[1], singleFindingsContract) {
			t.Errorf("reflection prompt does not end with singleFindingsContract")
		}
	})

	t.Run("multi lane prompts omit contract", func(t *testing.T) {
		root := writeLaneFixture(t, []laneFixture{
			{id: "spec-conformance", enabled: true},
			{id: "code-diff", enabled: true},
		})
		provider := newModeRoutingProvider()
		r, _ := newReviewerFixture(t, fakeComposer{prompt: "single prompt"})
		r.ai = provider
		r.SetMultiLaneReviewPath(MultiLaneReviewPath{RepoRoot: root, ModelLimits: reviewerModelLimits()})

		if _, _, err := r.generateReviewForExplicitMode(ctx, EvalModeMulti, "diff --git a/a.go b/a.go", nil, mr); err != nil {
			t.Fatalf("generate multi review: %v", err)
		}
		provider.mu.Lock()
		prompts := append([]string(nil), provider.prompts...)
		provider.mu.Unlock()
		if len(prompts) < 2 {
			t.Fatalf("lane prompt count = %d, want at least 2", len(prompts))
		}
		for i, prompt := range prompts {
			if strings.Contains(prompt, findingsSeparator) {
				t.Errorf("lane prompt %d unexpectedly contains %q", i, findingsSeparator)
			}
		}
	})
}
