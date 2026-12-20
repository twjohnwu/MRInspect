package mcpserver

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

const fakeToken = "fake-gitlab-token-value"

// envFrom builds a lookupEnv from a map; a key present with value "" is
// "set to empty", an absent key is "unset".
func envFrom(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		v, ok := m[k]
		return v, ok
	}
}

// withBase returns a valid environment overlaid with extra settings; a nil
// value in drop removes the key.
func withBase(extra map[string]string, drop ...string) map[string]string {
	m := map[string]string{
		"GITLAB_TOKEN":         fakeToken,
		"MRI_MCP_PROJECT_ID":   "100",
		"MRI_MCP_RAG_REF":      "release",
		"MRI_MCP_BOT_USER_IDS": "7",
	}
	for k, v := range extra {
		m[k] = v
	}
	for _, k := range drop {
		delete(m, k)
	}
	return m
}

// fakeTokenUser records calls and returns a fixed result.
type fakeTokenUser struct {
	calls int
	id    int
	err   error
}

func (f *fakeTokenUser) lookup() (int, error) {
	f.calls++
	return f.id, f.err
}

// TestConfig_InvalidStartupIsRejected covers REQ-01 / S-03.
func TestConfig_InvalidStartupIsRejected(t *testing.T) {
	rejected := []struct {
		name    string
		env     map[string]string
		user    fakeTokenUser
		wantVar string // empty: no variable name required in the error
	}{
		{"project id not digits", withBase(map[string]string{"MRI_MCP_PROJECT_ID": "abc"}), fakeTokenUser{}, "MRI_MCP_PROJECT_ID"},
		{"project id empty", withBase(map[string]string{"MRI_MCP_PROJECT_ID": ""}), fakeTokenUser{}, "MRI_MCP_PROJECT_ID"},
		{"rag ref empty", withBase(map[string]string{"MRI_MCP_RAG_REF": ""}), fakeTokenUser{}, "MRI_MCP_RAG_REF"},
		{"allowed projects with non-digit", withBase(map[string]string{"MRI_MCP_ALLOWED_PROJECTS": "12,x"}), fakeTokenUser{}, "MRI_MCP_ALLOWED_PROJECTS"},
		{"allowed projects empty", withBase(map[string]string{"MRI_MCP_ALLOWED_PROJECTS": ""}), fakeTokenUser{}, "MRI_MCP_ALLOWED_PROJECTS"},
		{"bot ids zero", withBase(map[string]string{"MRI_MCP_BOT_USER_IDS": "0"}), fakeTokenUser{}, "MRI_MCP_BOT_USER_IDS"},
		{"bot ids with empty item", withBase(map[string]string{"MRI_MCP_BOT_USER_IDS": "7,,8"}), fakeTokenUser{}, "MRI_MCP_BOT_USER_IDS"},
		{"token user lookup fails", withBase(nil, "MRI_MCP_BOT_USER_IDS"), fakeTokenUser{err: errors.New("lookup failed")}, ""},
		{"token user id zero", withBase(nil, "MRI_MCP_BOT_USER_IDS"), fakeTokenUser{id: 0}, ""},
	}
	for _, tc := range rejected {
		t.Run(tc.name, func(t *testing.T) {
			user := tc.user
			_, _, err := LoadConfig(envFrom(tc.env), user.lookup)
			if err == nil {
				t.Fatal("LoadConfig returned nil error, want a startup error")
			}
			if tc.wantVar != "" && !strings.Contains(err.Error(), tc.wantVar) {
				t.Errorf("error %q does not name %s", err, tc.wantVar)
			}
			if strings.Contains(err.Error(), fakeToken) {
				t.Errorf("error %q leaks the GITLAB_TOKEN value", err)
			}
		})
	}

	t.Run("bot ids set skips the token user lookup", func(t *testing.T) {
		user := fakeTokenUser{id: 99}
		cfg, _, err := LoadConfig(envFrom(withBase(nil)), user.lookup)
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		if user.calls != 0 {
			t.Errorf("token user lookups = %d, want 0", user.calls)
		}
		if !reflect.DeepEqual(cfg.BotUserIDs, []int{7}) {
			t.Errorf("BotUserIDs = %v, want [7]", cfg.BotUserIDs)
		}
	})

	t.Run("ineffective settings yield four warns each naming one variable", func(t *testing.T) {
		names := []string{"MRI_REVIEW_ENRICHMENT", "MRI_INCREMENTAL_REVIEW", "MRI_REVIEW_DUMP_ENABLED", "MRI_AI_LOG_DIR"}
		env := withBase(map[string]string{
			"MRI_REVIEW_ENRICHMENT":   "true",
			"MRI_INCREMENTAL_REVIEW":  "true",
			"MRI_REVIEW_DUMP_ENABLED": "true",
			"MRI_AI_LOG_DIR":          "/some/dir",
		})
		user := fakeTokenUser{}
		_, warns, err := LoadConfig(envFrom(env), user.lookup)
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		if len(warns) != 4 {
			t.Fatalf("warns = %d (%q), want 4", len(warns), warns)
		}
		for _, name := range names {
			n := 0
			for _, w := range warns {
				if strings.Contains(w, name) {
					n++
				}
			}
			if n != 1 {
				t.Errorf("%d warns name %s, want exactly 1 (warns: %q)", n, name, warns)
			}
		}
	})
}

// TestConfig_RAGSourcesUseMCPSettings covers REQ-01 / S-04.
func TestConfig_RAGSourcesUseMCPSettings(t *testing.T) {
	type call struct{ projectID, ref string }
	load := func(t *testing.T, env map[string]string) []call {
		t.Helper()
		user := fakeTokenUser{}
		cfg, _, err := LoadConfig(envFrom(env), user.lookup)
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		var calls []call
		RegisterRAGSources(cfg, func(projectID, ref string) {
			calls = append(calls, call{projectID, ref})
		})
		return calls
	}

	ci := map[string]string{
		"CI_PROJECT_ID":                       "999",
		"CI_MERGE_REQUEST_TARGET_BRANCH_NAME": "develop",
	}
	env := withBase(ci)
	got := load(t, env)
	if len(got) != 1 {
		t.Fatalf("register calls = %d, want 1", len(got))
	}
	if got[0].projectID != "100" {
		t.Errorf("registered project ID = %q, want 100", got[0].projectID)
	}
	if got[0].ref != "release" {
		t.Errorf("registered ref = %q, want release", got[0].ref)
	}

	delete(env, "MRI_MCP_PROJECT_ID")
	if got := load(t, env); len(got) != 0 {
		t.Errorf("register calls without MRI_MCP_PROJECT_ID = %d, want 0", len(got))
	}
}
