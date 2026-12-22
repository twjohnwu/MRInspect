package qualityeval

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"mrinspect/internal/config"
	"mrinspect/internal/diff"
	"mrinspect/internal/evalfile"
	"mrinspect/internal/validator"
)

const (
	// maxCasesBytes is the largest case list LoadCases accepts.
	maxCasesBytes = 1 << 20
	// maxDiffBytes is the largest diff file of one case.
	maxDiffBytes = 64 << 10
	diffExt      = ".diff"
	// fixturePathPrefix holds every path a case diff may name. The repo has
	// no such files, and Go does not compile what is under testdata.
	fixturePathPrefix = "testdata/quality-fixture/"

	kindPlanted  = "planted"
	kindReverted = "reverted"
	kindControl  = "control"
)

var caseIDRule = regexp.MustCompile(`^[a-z0-9-]{1,40}$`)

// Case is one labelled diff of the quality case set.
type Case struct {
	ID, Kind, Title, Description string
	Diff                         string // file name under the diff directory
	PairsWith                    string // control cases only
	Regions                      []Region

	Files   []FileDiff // the parsed diff
	RawDiff []byte     // the diff file as read
}

// Region is a labelled line range of the file after the diff is applied.
type Region struct {
	File      string `yaml:"file"`
	StartLine int    `yaml:"start_line"`
	EndLine   int    `yaml:"end_line"`
	Note      string `yaml:"note"`
}

// caseFields is the on-disk shape of a case; unknown fields are refused when
// it is decoded.
type caseFields struct {
	ID          string   `yaml:"id"`
	Kind        string   `yaml:"kind"`
	Diff        string   `yaml:"diff"`
	Title       string   `yaml:"title"`
	Description string   `yaml:"description"`
	PairsWith   string   `yaml:"pairs_with"`
	Regions     []Region `yaml:"regions"`
}

// LoadCases is LoadCasesWithConfig under the default validation settings.
func LoadCases(casesPath, diffDir string) ([]Case, error) {
	return LoadCasesWithConfig(&config.Config{Validation: config.DefaultValidation()}, casesPath, diffDir)
}

// LoadCasesWithConfig reads the case list at casesPath and each case's diff
// file from diffDir. Each diff must pass the diff checks a review under cfg
// applies. It refuses the whole set on the first broken case.
func LoadCasesWithConfig(cfg *config.Config, casesPath, diffDir string) ([]Case, error) {
	nodes, err := readCaseList(casesPath)
	if err != nil {
		return nil, fmt.Errorf("qualityeval: %w", err)
	}
	checker := validator.New(*cfg)
	cases := make([]Case, 0, len(nodes))
	for i := range nodes {
		c, err := loadCase(&nodes[i], diffDir, checker)
		if err != nil {
			return nil, fmt.Errorf("qualityeval: case %s: %w", caseLabel(&nodes[i], i+1), err)
		}
		cases = append(cases, c)
	}
	if err := checkCaseSet(cases); err != nil {
		return nil, fmt.Errorf("qualityeval: %w", err)
	}
	return cases, nil
}

// readCaseList reads the case list and splits it into one node per case.
func readCaseList(casesPath string) ([]yaml.Node, error) {
	data, err := evalfile.ReadBounded(casesPath, maxCasesBytes)
	if err != nil {
		return nil, fmt.Errorf("case list: %w", err)
	}
	var nodes []yaml.Node
	dec := yaml.NewDecoder(bytes.NewReader(data))
	// io.EOF means there is no document at all, which holds no cases.
	if err := dec.Decode(&nodes); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("parse %s: %w", casesPath, err)
	}
	if err := checkNoMoreDocuments(dec); err != nil {
		return nil, fmt.Errorf("parse %s: %w", casesPath, err)
	}
	if len(nodes) == 0 {
		return nil, fmt.Errorf("%s holds no cases", casesPath)
	}
	return nodes, nil
}

// checkNoMoreDocuments refuses any content after the first YAML document, which
// would otherwise be dropped unread. An empty trailing document is no content.
func checkNoMoreDocuments(dec *yaml.Decoder) error {
	const rule = "the case list must be a single document"
	for {
		var doc yaml.Node
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("%s: %w", rule, err)
		}
		for _, n := range doc.Content {
			if n.ShortTag() != "!!null" || n.Value != "" {
				return errors.New(rule)
			}
		}
	}
}

// caseLabel names a case by its id, or by its 1-based position when the id is
// missing or unreadable.
func caseLabel(n *yaml.Node, pos int) string {
	var f struct {
		ID string `yaml:"id"`
	}
	if err := n.Decode(&f); err == nil && f.ID != "" {
		return fmt.Sprintf("%q", f.ID)
	}
	return fmt.Sprintf("#%d", pos)
}

// loadCase decodes one case, reads its diff and applies the per-case rules.
func loadCase(n *yaml.Node, diffDir string, checker *validator.Validator) (Case, error) {
	f, err := decodeCase(n)
	if err != nil {
		return Case{}, err
	}
	if err := checkFields(f); err != nil {
		return Case{}, err
	}
	raw, err := evalfile.ReadBounded(filepath.Join(diffDir, f.Diff), maxDiffBytes)
	if err != nil {
		return Case{}, fmt.Errorf("diff %q: %w", f.Diff, err)
	}
	files, err := checkDiff(raw, f.Regions, checker)
	if err != nil {
		return Case{}, fmt.Errorf("diff %q: %w", f.Diff, err)
	}
	return Case{
		ID: f.ID, Kind: f.Kind, Title: f.Title, Description: f.Description,
		Diff: f.Diff, PairsWith: f.PairsWith, Regions: f.Regions,
		Files: files, RawDiff: raw,
	}, nil
}

// decodeCase decodes one case strictly.
func decodeCase(n *yaml.Node) (caseFields, error) {
	var f caseFields
	raw, err := yaml.Marshal(n)
	if err != nil {
		return f, fmt.Errorf("re-encode: %w", err)
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil {
		return f, fmt.Errorf("decode: %w", err)
	}
	return f, nil
}

// checkFields applies the rules that need neither the diff nor other cases.
func checkFields(f caseFields) error {
	if !caseIDRule.MatchString(f.ID) {
		return fmt.Errorf("id %q does not match %s", f.ID, caseIDRule)
	}
	if !slices.Contains([]string{kindPlanted, kindReverted, kindControl}, f.Kind) {
		return fmt.Errorf("kind %q must be %s, %s or %s", f.Kind, kindPlanted, kindReverted, kindControl)
	}
	if strings.TrimSpace(f.Title) == "" {
		return errors.New("title is empty")
	}
	if !isDiffName(f.Diff) {
		return fmt.Errorf("diff %q must be a bare file name ending in %s", f.Diff, diffExt)
	}
	if f.Kind == kindControl && f.PairsWith == "" {
		return errors.New("pairs_with is required on a control case")
	}
	if f.Kind != kindControl && f.PairsWith != "" {
		return errors.New("pairs_with is only allowed on a control case")
	}
	return checkLineRanges(f.Regions)
}

// isDiffName reports whether name is a diff file name that cannot leave the
// diff directory.
func isDiffName(name string) bool {
	return strings.HasSuffix(name, diffExt) &&
		!strings.ContainsAny(name, `/\`) && !strings.Contains(name, "..")
}

// checkLineRanges requires at least one region, each with a forward range of
// 1-based lines.
func checkLineRanges(regions []Region) error {
	if len(regions) == 0 {
		return errors.New("regions is empty")
	}
	for _, r := range regions {
		if r.StartLine < 1 {
			return fmt.Errorf("region %q: start_line %d is below 1", r.File, r.StartLine)
		}
		if r.EndLine < r.StartLine {
			return fmt.Errorf("region %q: end_line %d is below start_line %d", r.File, r.EndLine, r.StartLine)
		}
	}
	return nil
}

// checkDiff parses a case diff and checks its files, the regions against them,
// and then what a review would check.
func checkDiff(raw []byte, regions []Region, checker *validator.Validator) ([]FileDiff, error) {
	files, err := ParseDiff(raw)
	if err != nil {
		return nil, err
	}
	if err := checkFiles(files); err != nil {
		return nil, err
	}
	for _, r := range regions {
		if err := checkRegion(r, files); err != nil {
			return nil, err
		}
	}
	text, err := diff.ConvertChangesToDiff(Changes(files))
	if err != nil {
		return nil, err
	}
	if _, err := checker.ValidateDiff(text); err != nil {
		return nil, err
	}
	return files, nil
}

// checkFiles requires fixture paths, a change in every file, and something
// other than deletions.
func checkFiles(files []FileDiff) error {
	for _, f := range files {
		if err := checkPaths(f); err != nil {
			return err
		}
		if !f.Changed {
			return fmt.Errorf("file %q has an empty change", f.NewPath)
		}
	}
	if len(files) > 0 && !slices.ContainsFunc(files, func(f FileDiff) bool { return !f.DeletedFile }) {
		return errors.New("diff only deletes files")
	}
	return nil
}

// checkPaths applies the path rules to every header line of a file, not only to
// the pair that ends up in OldPath and NewPath: no quoted name, every path a
// fixture path, and, under a "diff --git" line, all lines naming the same pair.
func checkPaths(f FileDiff) error {
	// The paths of a "diff --git" line cannot be told apart reliably, so the
	// line is compared as a whole further down.
	if strings.HasPrefix(f.gitNames, `"`) || strings.Contains(f.gitNames, ` "`) {
		return fmt.Errorf("diff --git header %q has a quoted path, which is not supported", f.gitNames)
	}
	names := []string{f.OldPath, f.NewPath}
	names = append(append(names, f.oldNames...), f.newNames...)
	for _, name := range names {
		if strings.HasPrefix(name, `"`) {
			return fmt.Errorf("path %s is quoted, which is not supported", name)
		}
	}
	for _, name := range names {
		if !isFixturePath(name) {
			return fmt.Errorf("path %q is not under %s", name, fixturePathPrefix)
		}
	}
	if f.gitNames == "" {
		return nil
	}
	differs := func(want string) func(string) bool {
		return func(name string) bool { return name != want }
	}
	if !isGitHeaderOf(f.gitNames, f.OldPath, f.NewPath) ||
		slices.ContainsFunc(f.oldNames, differs(f.OldPath)) ||
		slices.ContainsFunc(f.newNames, differs(f.NewPath)) {
		return fmt.Errorf("diff --git header %q disagrees with the other header lines of %q to %q",
			f.gitNames, f.OldPath, f.NewPath)
	}
	return nil
}

// isGitHeaderOf reports whether names, the rest of a "diff --git" line, names
// exactly oldPath and newPath, with or without git's side prefixes.
func isGitHeaderOf(names, oldPath, newPath string) bool {
	rest, ok := strings.CutSuffix(names, " b/"+newPath)
	if !ok {
		rest, ok = strings.CutSuffix(names, " "+newPath)
	}
	return ok && (rest == "a/"+oldPath || rest == oldPath)
}

// isFixturePath also refuses an unclean path, whose ".." elements could climb
// back out of the prefix.
func isFixturePath(name string) bool {
	return strings.HasPrefix(name, fixturePathPrefix) && path.Clean(name) == name
}

// checkRegion requires the region's file to be changed by the diff and its
// lines to overlap one of that file's hunks.
func checkRegion(r Region, files []FileDiff) error {
	found, deleted := false, false
	for _, f := range files {
		if f.NewPath != r.File {
			continue
		}
		if f.DeletedFile {
			deleted = true
			continue
		}
		found = true
		for _, h := range f.Ranges {
			if r.StartLine <= h.End && r.EndLine >= h.Start {
				return nil
			}
		}
	}
	switch {
	case found:
		return fmt.Errorf("region %q lines %d-%d do not overlap any hunk", r.File, r.StartLine, r.EndLine)
	case deleted:
		return fmt.Errorf("region %q is on a deleted file", r.File)
	default:
		return fmt.Errorf("region file %q is not in the diff", r.File)
	}
}

// checkCaseSet applies the rules that span cases: unique ids, and each control
// paired with an existing case that is not a control.
func checkCaseSet(cases []Case) error {
	kinds := make(map[string]string, len(cases))
	for _, c := range cases {
		if _, ok := kinds[c.ID]; ok {
			return fmt.Errorf("case %q: duplicate id", c.ID)
		}
		kinds[c.ID] = c.Kind
	}
	for _, c := range cases {
		if c.Kind != kindControl {
			continue
		}
		if c.PairsWith == c.ID {
			return fmt.Errorf("case %q: pairs_with %q pairs with itself", c.ID, c.PairsWith)
		}
		kind, ok := kinds[c.PairsWith]
		if !ok {
			return fmt.Errorf("case %q: pairs_with %q names no case", c.ID, c.PairsWith)
		}
		if kind == kindControl {
			return fmt.Errorf("case %q: pairs_with %q is a control case", c.ID, c.PairsWith)
		}
	}
	return nil
}
