package toolselecteval

import (
	"strings"
	"testing"
	"time"
)

// TestOptions_FlagRules covers REQ-01 / S-01: the flag rules of
// `mrinspect eval -tools`.
func TestOptions_FlagRules(t *testing.T) {
	toolNames := []string{"list_findings", "review_history", "review_mr"}
	const defaultReport = "eval/TOOLS.md"

	tests := []struct {
		name         string
		args         []string
		wantTools    bool
		wantErr      []string // substrings the error must contain; nil means no error
		wantReport   string
		wantDegrade  string
		wantInterval time.Duration
	}{
		{name: "tools alone uses defaults", args: []string{"-tools"}, wantTools: true,
			wantReport: defaultReport, wantInterval: 13 * time.Second},
		{name: "degrade list_findings", args: []string{"-tools", "-degrade", "list_findings"}, wantTools: true,
			wantReport: defaultReport, wantDegrade: "list_findings", wantInterval: 13 * time.Second},
		{name: "degrade review_history", args: []string{"-tools", "-degrade", "review_history"}, wantTools: true,
			wantReport: defaultReport, wantDegrade: "review_history", wantInterval: 13 * time.Second},
		{name: "degrade review_mr", args: []string{"-tools", "-degrade", "review_mr"}, wantTools: true,
			wantReport: defaultReport, wantDegrade: "review_mr", wantInterval: 13 * time.Second},
		{name: "degrade unknown tool", args: []string{"-tools", "-degrade", "nope"},
			wantErr: []string{"degrade", "list_findings", "review_history", "review_mr"}},
		{name: "degrade without tools", args: []string{"-degrade", "review_mr"}, wantErr: []string{"degrade"}},
		{name: "interval without tools", args: []string{"-interval", "5s"}, wantErr: []string{"interval"}},
		{name: "tools with retrieval", args: []string{"-tools", "-retrieval"}, wantErr: []string{"tools", "retrieval"}},
		{name: "negative interval", args: []string{"-tools", "-interval", "-1s"}, wantErr: []string{"interval"}},
		{name: "zero interval accepted", args: []string{"-tools", "-interval", "0"}, wantTools: true,
			wantReport: defaultReport, wantInterval: 0},
		{name: "custom interval", args: []string{"-tools", "-interval", "5s"}, wantTools: true,
			wantReport: defaultReport, wantInterval: 5 * time.Second},
		{name: "custom report path", args: []string{"-tools", "-report", "out/custom.md"}, wantTools: true,
			wantReport: "out/custom.md", wantInterval: 13 * time.Second},
		{name: "ignored existing flags", args: []string{"-tools", "-fixtures", "x", "-modes", "single", "-store", "y"},
			wantTools: true, wantReport: defaultReport, wantInterval: 13 * time.Second},
		{name: "no tools no flags", args: nil},
		{name: "no tools existing flags only", args: []string{"-retrieval", "-report", "r.md"}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			opts, isTools, err := ParseOptions(tc.args, toolNames)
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
			if isTools != tc.wantTools {
				t.Fatalf("tools run = %v, want %v", isTools, tc.wantTools)
			}
			if !tc.wantTools {
				return
			}
			if opts.ReportPath != tc.wantReport {
				t.Errorf("ReportPath = %q, want %q", opts.ReportPath, tc.wantReport)
			}
			if opts.Degrade != tc.wantDegrade {
				t.Errorf("Degrade = %q, want %q", opts.Degrade, tc.wantDegrade)
			}
			if opts.Interval != tc.wantInterval {
				t.Errorf("Interval = %v, want %v", opts.Interval, tc.wantInterval)
			}
		})
	}
}
