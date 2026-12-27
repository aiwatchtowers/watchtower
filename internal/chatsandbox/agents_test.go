package chatsandbox

import (
	"path/filepath"
	"testing"
)

// The agents' sign-ins are the folder tools' list only: the chat's gate and
// sandbox go on deciding without them.
func TestAgentSignIns_AreNotTheChats(t *testing.T) {
	home, moved := t.TempDir(), t.TempDir()
	list := AgentSignIns([]string{home, "relative"}, func(name string) string {
		return map[string]string{"CODEX_HOME": moved, "COPILOT_HOME": "relative"}[name]
	})
	for _, p := range []string{
		filepath.Join(home, ".copilot/config.json"), filepath.Join(home, ".gemini/oauth_creds.json"),
		filepath.Join(home, ".local/share/opencode/auth.json"), filepath.Join(home, ".codex/auth.json"),
		filepath.Join(moved, "auth.json"),
	} {
		if kind, ok := MatchSecret(list, p); !ok || kind != GateDenied {
			t.Errorf("%s: got %v, %v; want %v", p, kind, ok, GateDenied)
		}
	}
	for _, s := range list {
		if !filepath.IsAbs(s.Path) {
			t.Errorf("a relative folder made the entry %s", s.Path)
		}
	}
	chat := ExpandSecrets([]string{home})
	for _, p := range []string{".copilot/config.json", ".gemini/oauth_creds.json", ".local/share/opencode/auth.json", ".codex/config.toml"} {
		if _, ok := MatchSecret(chat, filepath.Join(home, p)); ok {
			t.Errorf("the chat's list holds %s", p)
		}
	}
}
