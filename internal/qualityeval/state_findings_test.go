package qualityeval

import (
	"reflect"
	"strings"
	"testing"

	"mrinspect/internal/lane"
)

func TestStateFindings(t *testing.T) {
	if got := StateFindings(nil); got == nil || len(got) != 0 {
		t.Errorf("StateFindings(nil) = %#v, want an empty slice", got)
	}

	line, end := 3, 5
	long := strings.Repeat("a", maxFindingPathBytes+1)
	got := StateFindings([]lane.MergedFinding{
		{Finding: lane.Finding{File: "src/\x01a\n.go", Line: &line, EndLine: &end, Severity: lane.SeverityHigh}},
		{Finding: lane.Finding{File: long, Severity: lane.SeverityLow}},
	})
	want := []Finding{
		{File: "src/a.go", Line: &line, EndLine: &end, Severity: "high"},
		{File: long[:maxFindingPathBytes], Severity: "low"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("StateFindings = %+v, want %+v", got, want)
	}
}
