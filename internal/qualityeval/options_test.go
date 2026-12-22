package qualityeval

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// TestOptions_FlagRules covers REQ-01 / S-01: the flag rules of
// `mrinspect eval -quality`.
func TestOptions_FlagRules(t *testing.T) {
	toolNames := []string{"list_findings", "review_history", "review_mr"}

	tests := []struct {
		name         string
		args         []string
		wantErr      []string // substrings the error must contain; nil means no error
		wantModes    []string
		wantReport   string
		wantInterval time.Duration
	}{
		{name: "quality with tools", args: []string{"-quality", "-tools"}, wantErr: []string{"-quality", "-tools"}},
		{name: "quality with retrieval", args: []string{"-quality", "-retrieval"}, wantErr: []string{"-quality", "-retrieval"}},
		{name: "unknown mode", args: []string{"-quality", "-modes", "fast"}, wantErr: []string{"-modes"}},
		{name: "duplicate mode", args: []string{"-quality", "-modes", "single,single"}, wantErr: []string{"-modes"}},
		{name: "empty modes", args: []string{"-quality", "-modes", ""}, wantErr: []string{"-modes"}},
		{name: "negative interval", args: []string{"-quality", "-interval", "-1s"}, wantErr: []string{"-interval"}},
		{name: "interval without tools or quality", args: []string{"-interval", "5s"}, wantErr: []string{"-interval"}},
		{name: "report is the state file", args: []string{"-quality", "-report", ".mrinspect-eval/quality.jsonl"},
			wantErr: []string{"-report"}},
		{name: "report is a text file", args: []string{"-quality", "-report", "out/q.txt"}, wantErr: []string{"-report"}},
		{name: "quality alone uses defaults", args: []string{"-quality"},
			wantModes: []string{"single"}, wantReport: "eval/QUALITY.md", wantInterval: 13 * time.Second},
		{name: "explicit values", args: []string{"-quality", "-modes", "reflect,multi", "-interval", "0", "-report", "out/q.md"},
			wantModes: []string{"reflect", "multi"}, wantReport: "out/q.md", wantInterval: 0},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			opts, isQuality, err := ParseOptions(tc.args, toolNames)
			if tc.wantErr != nil {
				if err == nil {
					t.Fatalf("expected an error containing %v, got nil", tc.wantErr)
				}
				for _, sub := range tc.wantErr {
					if !strings.Contains(err.Error(), sub) {
						t.Errorf("error %q does not contain %q", err.Error(), sub)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !isQuality {
				t.Fatalf("quality run = false, want true")
			}
			if !slices.Equal(opts.Modes, tc.wantModes) {
				t.Errorf("Modes = %v, want %v", opts.Modes, tc.wantModes)
			}
			if opts.ReportPath != tc.wantReport {
				t.Errorf("ReportPath = %q, want %q", opts.ReportPath, tc.wantReport)
			}
			if opts.Interval != tc.wantInterval {
				t.Errorf("Interval = %v, want %v", opts.Interval, tc.wantInterval)
			}
		})
	}
}
