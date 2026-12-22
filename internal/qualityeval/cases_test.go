package qualityeval

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const fixtureRoot = "testdata/quality-fixture/"

// caseSet is a case list and its diff files before they are written to disk.
type caseSet struct {
	cases []map[string]any
	diffs map[string]string
}

// fixtureDiff is a git diff that adds line 11 to the fixture file name; its
// only hunk covers new-file lines 10 to 13. path is relative to the repo.
func fixtureDiff(path, added string) string {
	return fmt.Sprintf(`diff --git a/%[1]s b/%[1]s
--- a/%[1]s
+++ b/%[1]s
@@ -10,3 +10,4 @@
 first := 1
+%[2]s
 second := 2
 third := 3
`, path, added)
}

func fixtureCase(id, kind, diffName, file string) map[string]any {
	return map[string]any{
		"id":    id,
		"kind":  kind,
		"diff":  diffName,
		"title": "change " + id,
		"regions": []map[string]any{
			{"file": file, "start_line": 11, "end_line": 11, "note": "the added line"},
		},
	}
}

// validCaseSet is one planted case and the control paired with it.
func validCaseSet() *caseSet {
	control := fixtureCase("case-bravo", "control", "bravo.diff", fixtureRoot+"bravo.go")
	control["pairs_with"] = "case-alpha"
	return &caseSet{
		cases: []map[string]any{
			fixtureCase("case-alpha", "planted", "alpha.diff", fixtureRoot+"alpha.go"),
			control,
		},
		diffs: map[string]string{
			"alpha.diff": fixtureDiff(fixtureRoot+"alpha.go", "alpha := 1"),
			"bravo.diff": fixtureDiff(fixtureRoot+"bravo.go", "bravo := 1"),
		},
	}
}

// region returns the single region of the case at index i.
func (s *caseSet) region(i int) map[string]any {
	return s.cases[i]["regions"].([]map[string]any)[0]
}

// write puts the set under dir and returns the case list path and diff
// directory. dir also gets x.diff, a readable diff outside the diff directory.
func (s *caseSet) write(t *testing.T, dir string) (string, string) {
	t.Helper()
	list, err := yaml.Marshal(s.cases)
	if err != nil {
		t.Fatalf("marshal cases: %v", err)
	}
	diffDir := filepath.Join(dir, "diffs")
	if err := os.Mkdir(diffDir, 0o700); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		filepath.Join(dir, "cases.yaml"): string(list),
		filepath.Join(dir, "x.diff"):     s.diffs["alpha.diff"],
	}
	for name, body := range s.diffs {
		files[filepath.Join(diffDir, name)] = body
	}
	for path, body := range files {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return filepath.Join(dir, "cases.yaml"), diffDir
}

// REQ-04 / S-06: each kind of invalid case set is refused, and the message
// names the bad case and the broken rule.
func TestCases_InvalidSetsAreRejected(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(s *caseSet) // nil = the valid base set, which must load
		caseID string           // the case the error must name; empty = none
		reason string           // the field, rule or value the error must name
	}{
		{name: "valid base set"},
		{"duplicate id", func(s *caseSet) {
			s.cases = append(s.cases, fixtureCase("case-alpha", "planted", "charlie.diff", fixtureRoot+"charlie.go"))
			s.diffs["charlie.diff"] = fixtureDiff(fixtureRoot+"charlie.go", "charlie := 1")
		}, "case-alpha", "duplicate"},
		{"kind other", func(s *caseSet) {
			s.cases[0]["kind"] = "other"
		}, "case-alpha", "kind"},
		{"no regions", func(s *caseSet) {
			delete(s.cases[0], "regions")
		}, "case-alpha", "regions"},
		{"end before start", func(s *caseSet) {
			s.region(0)["start_line"] = 12
		}, "case-alpha", "end_line"},
		{"region file not in diff", func(s *caseSet) {
			s.region(0)["file"] = fixtureRoot + "elsewhere.go"
		}, "case-alpha", "elsewhere.go"},
		{"diff name leaves directory", func(s *caseSet) {
			s.cases[0]["diff"] = "../x.diff"
		}, "case-alpha", "../x.diff"},
		{"diff file missing", func(s *caseSet) {
			s.cases[0]["diff"] = "absent.diff"
		}, "case-alpha", "absent.diff"},
		{"blank title", func(s *caseSet) {
			s.cases[0]["title"] = "   "
		}, "case-alpha", "title"},
		{"unknown field", func(s *caseSet) {
			s.cases[0]["severity_hint"] = "high"
		}, "case-alpha", "severity_hint"},
		{"region outside every hunk", func(s *caseSet) {
			s.region(0)["start_line"] = 100
			s.region(0)["end_line"] = 101
		}, "case-alpha", "hunk"},
		{"diff path outside fixture root", func(s *caseSet) {
			s.diffs["alpha.diff"] += fixtureDiff("internal/stray.go", "stray := 1")
		}, "case-alpha", "stray.go"},
		{"empty list", func(s *caseSet) {
			s.cases = []map[string]any{}
		}, "", "no cases"},
		{"unsupported files only", func(s *caseSet) {
			s.diffs["alpha.diff"] = fixtureDiff(fixtureRoot+"alpha.txt", "alpha")
			s.region(0)["file"] = fixtureRoot + "alpha.txt"
		}, "case-alpha", "extension"},
		{"control without pair", func(s *caseSet) {
			delete(s.cases[1], "pairs_with")
		}, "case-bravo", "pairs_with"},
		{"control paired with control", func(s *caseSet) {
			c := fixtureCase("case-charlie", "control", "charlie.diff", fixtureRoot+"charlie.go")
			c["pairs_with"] = "case-bravo"
			s.cases = append(s.cases, c)
			s.diffs["charlie.diff"] = fixtureDiff(fixtureRoot+"charlie.go", "charlie := 1")
		}, "case-charlie", "pairs_with"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			set := validCaseSet()
			if tc.mutate != nil {
				tc.mutate(set)
			}
			dir := t.TempDir()
			casesPath, diffDir := set.write(t, dir)

			_, err := LoadCases(casesPath, diffDir)
			if tc.mutate == nil {
				if err != nil {
					t.Fatalf("LoadCases refused the valid base set: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("LoadCases accepted an invalid set")
			}
			// The temp directory carries the subtest name; drop it so a
			// quoted path cannot satisfy the checks below.
			msg := strings.ReplaceAll(err.Error(), dir, "")
			if tc.caseID != "" && !strings.Contains(msg, tc.caseID) {
				t.Errorf("error %q does not name case %q", msg, tc.caseID)
			}
			if !strings.Contains(msg, tc.reason) {
				t.Errorf("error %q does not name %q", msg, tc.reason)
			}
		})
	}
}

// REQ-04 / S-05: the case set shipped with the repo loads and has 4 cases of
// each kind, with the 4 controls paired to 4 different defective cases.
func TestCases_ShippedSetComposition(t *testing.T) {
	evalDir := filepath.Join("..", "..", "eval")
	casesPath := filepath.Join(evalDir, "quality-cases.yaml")
	diffDir := filepath.Join(evalDir, "quality-cases")

	readme, err := os.ReadFile(filepath.Join(diffDir, "README.txt"))
	if err != nil {
		t.Errorf("read the case set README: %v", err)
	} else if strings.TrimSpace(string(readme)) == "" {
		t.Error("the case set README is empty")
	}

	cases, err := LoadCases(casesPath, diffDir)
	if err != nil {
		t.Fatalf("load the shipped case list %s: %v", casesPath, err)
	}
	if len(cases) != 12 {
		t.Errorf("shipped set holds %d cases, want 12", len(cases))
	}

	kinds := make(map[string]string, len(cases))
	counts := map[string]int{}
	for _, c := range cases {
		kinds[c.ID] = c.Kind
		counts[c.Kind]++
	}
	for _, kind := range []string{"planted", "reverted", "control"} {
		if counts[kind] != 4 {
			t.Errorf("shipped set holds %d %s cases, want 4", counts[kind], kind)
		}
	}

	paired := map[string]bool{}
	pairedKinds := map[string]int{}
	for _, c := range cases {
		if c.Kind != "control" {
			continue
		}
		if !paired[c.PairsWith] {
			pairedKinds[kinds[c.PairsWith]]++
		}
		paired[c.PairsWith] = true
	}
	if len(paired) != 4 {
		t.Errorf("controls pair with %d different cases, want 4", len(paired))
	}
	for _, kind := range []string{"planted", "reverted"} {
		if pairedKinds[kind] == 0 {
			t.Errorf("no control pairs with a %s case", kind)
		}
	}
}
