package mcpserver

import (
	"testing"
)

// TestNew_RequiresTrustedBotIDs: a server without a bot user ID would either
// trust no note or guess one, so it is not built.
func TestNew_RequiresTrustedBotIDs(t *testing.T) {
	for name, ids := range map[string][]int{"nil": nil, "empty": {}, "zero": {0}, "negative": {7, -1}} {
		t.Run(name, func(t *testing.T) {
			deps := newTestDeps()
			deps.MCP = Config{BotUserIDs: ids}
			if srv, err := New(deps); err == nil {
				t.Errorf("New with BotUserIDs %v = %v, nil error; want an error", ids, srv)
			}
		})
	}
	if _, err := New(newTestDeps()); err != nil {
		t.Errorf("New with a bot user ID: %v", err)
	}
}

// TestConfig_BotUserIDsDefaultToTokenUser asserts at the LoadConfig level the
// default the server no longer applies itself: with MRI_MCP_BOT_USER_IDS unset,
// the token owner is the one bot ID, and the lookup runs exactly once.
func TestConfig_BotUserIDsDefaultToTokenUser(t *testing.T) {
	user := fakeTokenUser{id: 42}
	cfg, _, err := LoadConfig(envFrom(withBase(nil, "MRI_MCP_BOT_USER_IDS")), user.lookup)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if len(cfg.BotUserIDs) != 1 || cfg.BotUserIDs[0] != 42 || user.calls != 1 {
		t.Errorf("BotUserIDs = %v after %d lookups, want [42] after 1", cfg.BotUserIDs, user.calls)
	}
}
