package mcpserver

import (
	"reflect"
	"testing"

	"mrinspect/internal/config"
)

// forcedDecisions records, for every top-level field of config.Config, whether
// forceMCPSettings changes it ("forced") or leaves it alone ("kept"), and why.
// A new config field has no entry here and fails TestForceMCPSettings_DecisionTable,
// so adding a field to config.Config forces a decision about the mcp path.
var forcedDecisions = map[string]struct{ decision, reason string }{
	"AIProvider":             {"kept", "the call's own provider choice"},
	"AIProviderKey":          {"kept", "credential the provider needs"},
	"GitLabToken":            {"kept", "credential the read-only GitLab client needs"},
	"GitLabAPIBase":          {"kept", "where the GitLab client connects"},
	"Providers":              {"kept", "model settings of the provider"},
	"SelfReflection":         {"forced", "the tool mode alone picks reflect; off for the other modes"},
	"ReviewMode":             {"forced", "set to the mode the tool call asked for"},
	"ReviewDumpEnabled":      {"forced", "no review dump files are written"},
	"RAGOnNormativeEviction": {"kept", "prompt budget policy, no side effect"},
	"RAGEmbedding":           {"kept", "retrieval for the startup project; key is redacted in logs"},
	"LaneConcurrency":        {"kept", "lane fan-out tuning, no side effect"},
	"LaneConcurrencySet":     {"kept", "lane fan-out tuning, no side effect"},
	"DiffPromptShare":        {"kept", "prompt budget tuning, no side effect"},
	"ModelLimits":            {"kept", "prompt budget tuning, no side effect"},
	"Service":                {"kept", "project profile lookup"},
	"CrossRepo":              {"kept", "unused on the API diff path"},
	"Projects":               {"kept", "project profile lookup"},
	"API":                    {"forced", "AILogDir is cleared so no AI log file is written; the rest is kept"},
	"Validation":             {"kept", "diff validation limits"},
	"MetricsFile":            {"forced", "no metrics file is written"},
	"LogLevel":               {"kept", "log verbosity"},
	"ErrorReporting":         {"forced", "PostToMR is off: error reports never go to the MR; the rest is kept"},
	"Enrichment":             {"forced", "enrichment is off: it reads the repository checkout"},
	"Incremental":            {"forced", "incremental review is off: it reads and writes notes"},
}

// fillNonZero sets every leaf under v to a non-zero value, so a field that
// forceMCPSettings resets to its zero value shows as changed.
func fillNonZero(v reflect.Value) {
	if !v.CanSet() {
		return
	}
	switch v.Kind() {
	case reflect.Bool:
		v.SetBool(true)
	case reflect.String:
		v.SetString("x")
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(3)
	case reflect.Float32, reflect.Float64:
		v.SetFloat(3)
	case reflect.Struct:
		for i := range v.NumField() {
			fillNonZero(v.Field(i))
		}
	case reflect.Map:
		m := reflect.MakeMap(v.Type())
		key := reflect.New(v.Type().Key()).Elem()
		fillNonZero(key)
		elem := reflect.New(v.Type().Elem()).Elem()
		fillNonZero(elem)
		m.SetMapIndex(key, elem)
		v.Set(m)
	case reflect.Slice:
		s := reflect.MakeSlice(v.Type(), 1, 1)
		fillNonZero(s.Index(0))
		v.Set(s)
	}
}

func TestForceMCPSettings_DecisionTable(t *testing.T) {
	var before config.Config
	fillNonZero(reflect.ValueOf(&before).Elem())
	after := forceMCPSettings(before, modeSingle)

	typ := reflect.TypeFor[config.Config]()
	seen := make(map[string]bool, typ.NumField())
	for i := range typ.NumField() {
		name := typ.Field(i).Name
		seen[name] = true
		d, ok := forcedDecisions[name]
		if !ok {
			t.Errorf("config.Config field %s has no entry in forcedDecisions: decide whether the mcp path forces or keeps it", name)
			continue
		}
		changed := !reflect.DeepEqual(reflect.ValueOf(before).Field(i).Interface(), reflect.ValueOf(after).Field(i).Interface())
		switch d.decision {
		case "forced":
			if !changed {
				t.Errorf("field %s is listed as forced (%s) but forceMCPSettings leaves it unchanged", name, d.reason)
			}
		case "kept":
			if changed {
				t.Errorf("field %s is listed as kept (%s) but forceMCPSettings changes it", name, d.reason)
			}
		default:
			t.Errorf("field %s has decision %q, want forced or kept", name, d.decision)
		}
	}
	for name := range forcedDecisions {
		if !seen[name] {
			t.Errorf("forcedDecisions lists %s, which is not a config.Config field", name)
		}
	}
}

func TestForceMCPSettings_ErrorReportingNeverPostsToMR(t *testing.T) {
	cfg := config.Config{ErrorReporting: config.ErrorReportingConfig{Enabled: true, PostToMR: true, MaxErrorMessageLength: 2000}}
	got := forceMCPSettings(cfg, modeSingle)
	if got.ErrorReporting.PostToMR {
		t.Errorf("ErrorReporting.PostToMR = true, want false")
	}
	if !got.ErrorReporting.Enabled || got.ErrorReporting.MaxErrorMessageLength != 2000 {
		t.Errorf("ErrorReporting = %+v, want Enabled and the length kept", got.ErrorReporting)
	}
	if !cfg.ErrorReporting.PostToMR {
		t.Errorf("the input config was modified")
	}
}
