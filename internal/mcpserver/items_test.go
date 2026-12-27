package mcpserver

import (
	"fmt"
	"reflect"
	"testing"

	"mrinspect/internal/gitlab"
	"mrinspect/internal/reviewer"
)

func TestStripControl(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"keeps newline and tab", "a\nb\tc", "a\nb\tc"},
		{"drops C0 and C1 controls", "a\x00b\x07c\x1b[31md\u0085e", "ab" + "c[31m" + "de"},
		{"drops bidi embeddings and overrides", "a\u202ab\u202bc\u202cd\u202de\u202ef", "abcdef"},
		{"drops bidi isolates", "a\u2066b\u2067c\u2068d\u2069e", "abcde"},
		{"drops zero-width and BOM", "a\u200bb\u200cc\u200dd\ufeffe", "abcde"},
		{"drops line and paragraph separators", "a\u2028b\u2029c", "abc"},
		{"keeps ordinary non-ASCII text", "日本語 é ñ", "日本語 é ñ"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := stripControl(tc.in); got != tc.want {
				t.Errorf("stripControl(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestStripLineControl(t *testing.T) {
	if got, want := stripLineControl("ab\ncd\te\u202ef\x1b"), "abcdef"; got != want {
		t.Errorf("stripLineControl = %q, want %q", got, want)
	}
}

// TestToItems_CleansEveryStringField is the field-coverage guard: it fills
// every string field of reviewer.BlockFinding (and []string element) with a
// dirty value and fails when ToItems leaves one of them dirty. A string field
// added to BlockFinding is covered without touching this test.
func TestToItems_CleansEveryStringField(t *testing.T) {
	const dirty = "x\x00\u202e\u200b\u2028\n\ty"
	var f reviewer.BlockFinding
	fillStrings(t, reflect.ValueOf(&f).Elem(), dirty)

	out := ToItems([]reviewer.BlockFinding{f})
	if len(out) != 1 {
		t.Fatalf("ToItems returned %d items, want 1", len(out))
	}
	visitStrings(reflect.ValueOf(out[0]), "BlockFinding", func(path, s string) {
		if s != "xy" {
			t.Errorf("%s = %q after ToItems, want %q: the field is not cleaned", path, s, "xy")
		}
	})
	seen := 0
	visitStrings(reflect.ValueOf(out[0]), "BlockFinding", func(string, string) { seen++ })
	if seen == 0 {
		t.Fatalf("BlockFinding has no string fields: the guard checks nothing")
	}
}

// fillStrings sets every string field (and []string element) under v to s.
// Other kinds are left alone; a kind the guard cannot see is reported.
func fillStrings(t *testing.T, v reflect.Value, s string) {
	t.Helper()
	switch v.Kind() {
	case reflect.String:
		v.SetString(s)
	case reflect.Struct:
		for i := range v.NumField() {
			fillStrings(t, v.Field(i), s)
		}
	case reflect.Slice:
		if v.Type().Elem().Kind() == reflect.String {
			v.Set(reflect.ValueOf([]string{s, s}))
		} else if v.Type().Elem().Kind() == reflect.Struct || v.Type().Elem().Kind() == reflect.Slice {
			t.Fatalf("field of type %s holds strings the guard does not fill; extend fillStrings", v.Type())
		}
	case reflect.Pointer:
		if k := v.Type().Elem().Kind(); k != reflect.Int {
			t.Fatalf("field of type %s may hold strings the guard does not visit; extend fillStrings", v.Type())
		}
	case reflect.Map, reflect.Interface, reflect.Array:
		t.Fatalf("field of type %s may hold strings the guard does not visit; extend fillStrings", v.Type())
	}
}

func visitStrings(v reflect.Value, path string, fn func(path, s string)) {
	switch v.Kind() {
	case reflect.String:
		fn(path, v.String())
	case reflect.Struct:
		for i := range v.NumField() {
			visitStrings(v.Field(i), path+"."+v.Type().Field(i).Name, fn)
		}
	case reflect.Slice:
		for i := range v.Len() {
			visitStrings(v.Index(i), fmt.Sprintf("%s[%d]", path, i), fn)
		}
	}
}

// TestHistoryOutput_StringFieldsAreAccountedFor is the field-coverage guard of
// review_history: every string field of historyEntry and historyState has a
// decision. "cleaned" fields carry upstream text and go through stripControl;
// "fixed" fields only ever hold a constant of this package.
func TestHistoryOutput_StringFieldsAreAccountedFor(t *testing.T) {
	decisions := map[string]string{
		"historyEntry.CreatedAt":      "cleaned",
		"historyEntry.UpdatedAt":      "cleaned",
		"historyEntry.FindingsStatus": "fixed",
		"historyState.SHA":            "cleaned",
		"historyState.Base":           "cleaned",
		"historyState.Mode":           "cleaned",
	}
	for _, typ := range []reflect.Type{reflect.TypeFor[historyEntry](), reflect.TypeFor[historyState]()} {
		for i := range typ.NumField() {
			f := typ.Field(i)
			if f.Type.Kind() != reflect.String {
				continue
			}
			if _, ok := decisions[typ.Name()+"."+f.Name]; !ok {
				t.Errorf("string field %s.%s has no decision: clean it with stripLineControl or list it as fixed", typ.Name(), f.Name)
			}
		}
	}

	e := newHistoryEntry(gitlab.Note{ID: 1, CreatedAt: "2026-\u202e01\x00\n", UpdatedAt: "\u200b2026-02\x07\t"})
	if e.CreatedAt != "2026-01" || e.UpdatedAt != "2026-02" {
		t.Errorf("created_at/updated_at = %q/%q, want the cleaned values", e.CreatedAt, e.UpdatedAt)
	}
}
