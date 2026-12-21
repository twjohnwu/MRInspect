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

// Options are the parsed flags of the tool-selection eval.
type Options struct {
	ReportPath string        // default eval/TOOLS.md
	Degrade    string        // empty means no degraded variant
	Interval   time.Duration // default 13s
}

// ParseOptions parses the eval arguments. The bool reports whether -tools was
// given; toolNames are the allowed values of -degrade. It registers every
// flag of `mrinspect eval`, the existing ones included, so that -tools can be
// rejected next to -retrieval; the existing path keeps its own parsing. It
// returns flag.ErrHelp after printing the usage when -h is given.
func ParseOptions(args []string, toolNames []string) (Options, bool, error) {
	fs := flag.NewFlagSet("eval", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.String("fixtures", "eval/fixtures", "directory containing evaluation fixtures (ignored with -tools)")
	report := fs.String("report", "", "evaluation report output path (default eval/REPORT.md, eval/TOOLS.md with -tools)")
	retrieval := fs.Bool("retrieval", false, "run the offline retrieval-quality check instead of the review evaluation")
	fs.String("store", ".rag/mrinspect-rag.sqlite", "sqlite store used by the retrieval check (ignored with -tools)")
	fs.String("modes", "", "comma-separated review modes to run: single,multi,reflect (ignored with -tools)")
	tools := fs.Bool("tools", false, "measure whether the model picks the right MCP tool")
	degrade := fs.String("degrade", "", "with -tools: also run a variant whose description of this tool is blanked")
	interval := fs.Duration("interval", defaultInterval, "with -tools: minimum time between two requests")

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

	if !*tools {
		for _, name := range []string{"degrade", "interval"} {
			if set[name] {
				return Options{}, false, fmt.Errorf("-%s needs -tools", name)
			}
		}
		return Options{}, false, nil
	}
	if *retrieval {
		return Options{}, false, errors.New("-tools and -retrieval cannot be combined")
	}
	if *interval < 0 {
		return Options{}, false, fmt.Errorf("-interval must not be negative, got %s", *interval)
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
