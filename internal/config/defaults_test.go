package config

import (
	"reflect"
	"testing"
)

func TestDefaultValidation_MatchesLoadWithoutOverrides(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("MAX_FILES_CHANGED", "")
	t.Setenv("AI_RETRY_ATTEMPTS", "")
	t.Setenv("AI_PROVIDER_KEY", "key")

	cfg, err := LoadForEval()
	if err != nil {
		t.Fatalf("LoadForEval: %v", err)
	}
	if got := DefaultValidation(); !reflect.DeepEqual(got, cfg.Validation) {
		t.Errorf("DefaultValidation() = %+v, load gives %+v", got, cfg.Validation)
	}
}
