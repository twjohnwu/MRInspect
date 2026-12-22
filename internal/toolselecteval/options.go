package toolselecteval

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"
)

const (
	defaultReportPath = "eval/TOOLS.md"
	defaultInterval   = 13 * time.Second
)

// Options are the parsed flags of the tool-selection eval. When Quality is set
// they are instead the flags of the review-quality eval, not yet defaulted or
// checked except for Interval.
type Options struct {
	ReportPath string        // default eval/TOOLS.md; the -report value as given when Quality
	Degrade    string        // empty means no degraded variant
	Interval   time.Duration // default 13s

	Quality   bool   // -quality was given
	Modes     string // the -modes value as given, set only when Quality
	ModesSet  bool   // -modes was given, set only when Quality
	ReportSet bool   // -report was given, set only when Quality
}

// ParseOptions parses the eval arguments. The bool reports whether -tools was
// given; toolNames are the allowed values of -degrade. It registers every
// flag of `mrinspect eval`, the existing ones included, so that -tools and
// -quality can be rejected next to -retrieval; the existing path keeps its own
// parsing. It returns flag.ErrHelp after printing the usage when -h is given.
func ParseOptions(args []string, toolNames []string) (Options, bool, error) {
	fs := flag.NewFlagSet("eval", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.String("fixtures", "eval/fixtures", "directory containing evaluation fixtures (ignored with -tools)")
	report := fs.String("report", "", "evaluation report output path (default eval/REPORT.md, eval/TOOLS.md with -tools, eval/QUALITY.md with -quality)")
	retrieval := fs.Bool("retrieval", false, "run the offline retrieval-quality check instead of the review evaluation")
	fs.String("store", ".rag/mrinspect-rag.sqlite", "sqlite store used by the retrieval check (ignored with -tools)")
	modes := fs.String("modes", "", "comma-separated review modes to run: single,multi,reflect (ignored with -tools; default single with -quality)")
	tools := fs.Bool("tools", false, "measure whether the model picks the right MCP tool")
	quality := fs.Bool("quality", false, "measure how well the review_mr tool finds known defects")
	degrade := fs.String("degrade", "", "with -tools: also run a variant whose description of this tool is blanked")
	interval := fs.Duration("interval", defaultInterval, "with -tools or -quality: minimum time between two requests")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fs.SetOutput(os.Stderr)
			fmt.Fprintln(os.Stderr, "Usage of eval:")
			fs.PrintDefaults()
		}
		return Options{}, false, err
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })

	if *quality && *tools {
		return Options{}, false, errors.New("-quality and -tools cannot be combined")
	}
	if *quality && *retrieval {
		return Options{}, false, errors.New("-quality and -retrieval cannot be combined")
	}
	if !*tools {
		if set["degrade"] {
			return Options{}, false, errors.New("-degrade needs -tools")
		}
		if !*quality {
			if set["interval"] {
				return Options{}, false, errors.New("-interval needs -tools or -quality")
			}
			return Options{}, false, nil
		}
	}
	if *tools && *retrieval {
		return Options{}, false, errors.New("-tools and -retrieval cannot be combined")
	}
	if *interval < 0 {
		return Options{}, false, fmt.Errorf("-interval must not be negative, got %s", *interval)
	}
	if *quality {
		return Options{
			ReportPath: *report,
			Interval:   *interval,
			Quality:    true,
			Modes:      *modes,
			ModesSet:   set["modes"],
			ReportSet:  set["report"],
		}, false, nil
	}
	if set["degrade"] && !slices.Contains(toolNames, *degrade) {
		return Options{}, false, fmt.Errorf("-degrade %q is not a tool; allowed: %s", *degrade, strings.Join(toolNames, ", "))
	}
	opts := Options{ReportPath: defaultReportPath, Degrade: *degrade, Interval: *interval}
	if set["report"] {
		opts.ReportPath = *report
	}
	return opts, true, nil
}
