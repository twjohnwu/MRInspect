package toolselecteval

import "time"

// Options are the parsed flags of the tool-selection eval.
type Options struct {
	ReportPath string        // default eval/TOOLS.md
	Degrade    string        // empty means no degraded variant
	Interval   time.Duration // default 13s
}
