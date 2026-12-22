package qualityeval

import (
	"os"
	"strings"
	"testing"
)

const (
	alphaPath = fixtureRoot + "alpha.go"
	otherPath = fixtureRoot + "other.go"
	strayPath = "internal/stray.go"
)

// editedDiff is fixtureDiff of alpha.go with old replaced by new, once.
func editedDiff(old, new string) string {
	return strings.Replace(fixtureDiff(alphaPath, "alpha := 1"), old, new, 1)
}

// renameDiff renames from to to and adds line 11.
func renameDiff(from, to string) string {
	d := fixtureDiff(to, "alpha := 1")
	d = strings.Replace(d, "a/"+to+" ", "a/"+from+" ", 1)
	return strings.Replace(d, "--- a/"+to,
		"rename from "+from+"\nrename to "+to+"\n--- a/"+from, 1)
}

func newFileDiff(path string) string {
	return "diff --git a/" + path + " b/" + path + "\nnew file mode 100644\n" +
		"--- /dev/null\n+++ b/" + path + "\n@@ -0,0 +1 @@\n+package fixture\n"
}

func deletedFileDiff(path string) string {
	return "diff --git a/" + path + " b/" + path + "\ndeleted file mode 100644\n" +
		"--- a/" + path + "\n+++ /dev/null\n@@ -1 +0,0 @@\n-package fixture\n"
}

// REQ-04: loader rules not listed in S-06.
func TestCases_RulesWithoutScenarioRows(t *testing.T) {
	// alpha replaces the diff of case-alpha.
	alpha := func(body string) func(*caseSet) {
		return func(s *caseSet) { s.diffs["alpha.diff"] = body }
	}
	header := "diff --git a/" + alphaPath + " b/" + alphaPath
	quoted := fixtureRoot + `\303\251.go`
	const single = "single document"
	const binary = "binary changes are not supported"

	tests := []struct {
		name   string
		mutate func(s *caseSet)
		suffix string // appended to the written case list
		reason string // empty = the set must load
		empty  bool   // write an empty case list instead
	}{
		{name: "empty file", empty: true, reason: "holds no cases"},
		{name: "second document list", suffix: "---\n- id: case-delta\n", reason: single},
		{name: "second document unknown field", suffix: "---\n- severity_hint: high\n", reason: single},
		{name: "second document unparseable", suffix: "---\n{ [\n", reason: single},
		{name: "third document after empty one", suffix: "---\n---\n- id: case-delta\n", reason: single},
		{name: "second document explicit null", suffix: "--- null\n", reason: single},
		{name: "content after end marker", suffix: "...\n- id: case-delta\n", reason: single},
		{name: "trailing document start", suffix: "---\n"},
		{name: "trailing document end", suffix: "...\n"},
		{name: "trailing comment document", suffix: "---\n# nothing\n"},

		{name: "git header outside prefix", mutate: alpha(editedDiff(header,
			"diff --git a/"+strayPath+" b/"+strayPath)), reason: "disagrees"},
		{name: "git header disagrees inside prefix", mutate: alpha(editedDiff(header,
			"diff --git a/"+otherPath+" b/"+otherPath)), reason: "disagrees"},
		{name: "git header old side disagrees", mutate: alpha(editedDiff(header,
			"diff --git a/"+otherPath+" b/"+alphaPath)), reason: "disagrees"},
		{name: "rename from outside prefix", mutate: alpha(editedDiff("--- ",
			"rename from "+strayPath+"\n--- ")), reason: `"` + strayPath + `" is not under`},
		{name: "rename to outside prefix", mutate: alpha(editedDiff("--- ",
			"rename to "+strayPath+"\n--- ")), reason: `"` + strayPath + `" is not under`},
		{name: "copy from outside prefix", mutate: alpha(editedDiff("--- ",
			"copy from "+strayPath+"\n--- ")), reason: `"` + strayPath + `" is not under`},
		{name: "copy to outside prefix", mutate: alpha(editedDiff("--- ",
			"copy to "+strayPath+"\n--- ")), reason: `"` + strayPath + `" is not under`},
		{name: "rename after hunk hides both paths", mutate: alpha(
			strings.ReplaceAll(fixtureDiff(strayPath, "a := 1"), "diff --git a/"+strayPath+" b/"+strayPath+"\n", "") +
				"rename from " + alphaPath + "\nrename to " + alphaPath + "\n"), reason: `"` + strayPath + `" is not under`},
		{name: "new file mode hides old path", mutate: alpha(
			"--- a/" + strayPath + "\n+++ b/" + alphaPath + "\nnew file mode 100644\n@@ -0,0 +11 @@\n+a := 1\n"),
			reason: `"` + strayPath + `" is not under`},
		{name: "rename lines disagree with header", mutate: alpha(editedDiff("--- ",
			"rename from "+otherPath+"\nrename to "+alphaPath+"\n--- ")), reason: "disagrees"},
		{name: "consistent rename", mutate: alpha(renameDiff(otherPath, alphaPath))},

		{name: "quoted git header", mutate: alpha(editedDiff(header,
			`diff --git "a/`+quoted+`" "b/`+quoted+`"`)), reason: "quoted"},
		{name: "quoted old and new paths", mutate: alpha(
			"--- \"a/" + quoted + "\"\n+++ \"b/" + quoted + "\"\n@@ -0,0 +11 @@\n+a := 1\n"), reason: "quoted"},
		{name: "quoted rename path", mutate: alpha(editedDiff("--- ",
			`rename from "`+quoted+"\"\n--- ")), reason: "quoted"},

		{name: "control paired with itself", mutate: func(s *caseSet) {
			s.cases[1]["pairs_with"] = "case-bravo"
		}, reason: "pairs with itself"},
		{name: "id pattern", mutate: func(s *caseSet) {
			s.cases[0]["id"] = "Case_Alpha"
		}, reason: "does not match"},
		{name: "start line zero", mutate: func(s *caseSet) {
			s.region(0)["start_line"] = 0
		}, reason: "start_line 0"},
		{name: "diff name suffix", mutate: func(s *caseSet) {
			s.cases[0]["diff"] = "alpha.patch"
		}, reason: "ending in .diff"},
		{name: "diff too large", mutate: alpha(fixtureDiff(alphaPath, strings.Repeat("x", 64<<10))),
			reason: "larger than 65536"},
		{name: "case list too large", mutate: func(s *caseSet) {
			s.cases[0]["description"] = strings.Repeat("x", 1<<20)
		}, reason: "larger than 1048576"},
		{name: "pairs_with names no case", mutate: func(s *caseSet) {
			s.cases[1]["pairs_with"] = "case-missing"
		}, reason: "names no case"},
		{name: "pairs_with on planted case", mutate: func(s *caseSet) {
			s.cases[0]["pairs_with"] = "case-bravo"
		}, reason: "only allowed on a control case"},
		{name: "region on deleted file", mutate: func(s *caseSet) {
			s.diffs["alpha.diff"] += deletedFileDiff(otherPath)
			s.region(0)["file"] = otherPath
		}, reason: "on a deleted file"},
		{name: "deletion only diff", mutate: alpha(deletedFileDiff(alphaPath)), reason: "only deletes"},
		{name: "file without changed lines", mutate: func(s *caseSet) {
			s.diffs["alpha.diff"] += "diff --git a/" + otherPath + " b/" + otherPath +
				"\nold mode 100644\nnew mode 100755\n"
		}, reason: "empty change"},

		{name: "binary files line", mutate: alpha(editedDiff("--- ",
			"Binary files a/"+strayPath+" and b/"+strayPath+" differ\n--- ")), reason: binary},
		{name: "binary files line after hunk", mutate: alpha(fixtureDiff(alphaPath, "alpha := 1") +
			"Binary files a/" + strayPath + " and b/" + strayPath + " differ\n"), reason: binary},
		{name: "git binary patch", mutate: alpha(editedDiff("--- ",
			"GIT binary patch\n--- ")), reason: binary},
		{name: "added line reads like a binary line", mutate: alpha(
			fixtureDiff(alphaPath, "Binary files a and b differ"))},

		{name: "region overlaps hunk by one line", mutate: func(s *caseSet) {
			s.region(0)["start_line"] = 13
			s.region(0)["end_line"] = 20
		}},
		{name: "new file and added line starting with at signs", mutate: func(s *caseSet) {
			s.diffs["alpha.diff"] = fixtureDiff(alphaPath, "@@ not a header") + newFileDiff(otherPath)
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			set := validCaseSet()
			if tc.mutate != nil {
				tc.mutate(set)
			}
			dir := t.TempDir()
			casesPath, diffDir := set.write(t, dir)
			list, err := os.ReadFile(casesPath)
			if err != nil {
				t.Fatal(err)
			}
			if tc.empty {
				list = nil
			}
			if err := os.WriteFile(casesPath, append(list, tc.suffix...), 0o600); err != nil {
				t.Fatal(err)
			}

			_, err = LoadCases(casesPath, diffDir)
			if tc.reason == "" {
				if err != nil {
					t.Fatalf("LoadCases refused a valid set: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("LoadCases accepted an invalid set")
			}
			// As in the S-06 test, drop the temp directory, which carries
			// the subtest name.
			if msg := strings.ReplaceAll(err.Error(), dir, ""); !strings.Contains(msg, tc.reason) {
				t.Errorf("error %q does not name %q", msg, tc.reason)
			}
		})
	}
}
