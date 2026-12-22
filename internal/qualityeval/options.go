// Package qualityeval measures how well the review_mr tool finds known defects.
package qualityeval

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"mrinspect/internal/toolselecteval"
)

const (
	modeSingle  = "single"
	modeReflect = "reflect"
	modeMulti   = "multi"

	defaultReportPath = "eval/QUALITY.md"
	// reportExt keeps the report from overwriting the state file, the case
	// set or a diff file, none of which ends in it.
	reportExt = ".md"
)

// Options are the parsed flags of the review-quality eval.
type Options struct {
	Modes      []string      // default single
	ReportPath string        // default eval/QUALITY.md
	Interval   time.Duration // default 13s
}

// ParseOptions parses the eval arguments. The bool reports whether -quality
// was given; toolNames are passed on to the tool-selection flag parsing.
func ParseOptions(args []string, toolNames []string) (Options, bool, error) {
	parsed, _, err := toolselecteval.ParseOptions(args, toolNames)
	if err != nil || !parsed.Quality {
		return Options{}, false, err
	}

	opts := Options{Modes: []string{modeSingle}, ReportPath: defaultReportPath, Interval: parsed.Interval}
	if parsed.ModesSet {
		if opts.Modes, err = parseModes(parsed.Modes); err != nil {
			return Options{}, false, err
		}
	}
	if parsed.ReportSet {
		if !strings.EqualFold(filepath.Ext(parsed.ReportPath), reportExt) {
			return Options{}, false, fmt.Errorf("-report %q must end in %s", parsed.ReportPath, reportExt)
		}
		opts.ReportPath = parsed.ReportPath
	}
	return opts, true, nil
}

// parseModes splits the -modes value, rejecting empty, unknown and repeated
// elements.
func parseModes(value string) ([]string, error) {
	allowed := []string{modeSingle, modeReflect, modeMulti}
	var modes []string
	for _, mode := range strings.Split(value, ",") {
		if !slices.Contains(allowed, mode) {
			return nil, fmt.Errorf("-modes %q is not a review mode; allowed: %s", mode, strings.Join(allowed, ", "))
		}
		if slices.Contains(modes, mode) {
			return nil, fmt.Errorf("-modes lists %q twice", mode)
		}
		modes = append(modes, mode)
	}
	return modes, nil
}
