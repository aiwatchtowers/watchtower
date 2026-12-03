package chatsandbox

import (
	"os"
	"path/filepath"
	"testing"
)

// fakeHome is a temp home with a few secret folders on disk, and its list.
func fakeHome(t *testing.T) (string, []SecretPath) {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{".ssh", ".config/watchtower", ".local/share/watchtower/chat-work/1"} {
		if err := os.MkdirAll(filepath.Join(home, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return home, ExpandSecrets([]string{home})
}

func TestSecrets_Kinds(t *testing.T) {
	home, list := fakeHome(t)
	want := map[string]SecretKind{
		".ssh": SandboxDenied, ".aws": SandboxDenied, ".gnupg": SandboxDenied,
		".netrc": SandboxDenied, ".config/gh": SandboxDenied,
		".docker/config.json": SandboxDenied, ".kube": SandboxDenied,
		".config/watchtower": GateDenied, ".local/share/watchtower": GateDenied,
		"Library/Application Support/Watchtower": GateDenied,
		".claude/.credentials.json":              GateDenied, ".claude.json": GateDenied,
		".codex/auth.json": GateDenied, "Library/Keychains": GateDenied,
	}
	if len(list) != len(want) {
		t.Fatalf("list has %d entries, spec has %d: %+v", len(list), len(want), list)
	}
	for rel, kind := range want {
		p := filepath.Join(home, rel)
		if got, ok := MatchSecret(list, p); !ok || got != kind {
			t.Errorf("%s: got %v, %v; want %v", rel, got, ok, kind)
		}
		if got, ok := MatchSecret(list, filepath.Join(p, "inner")); !ok || got != kind {
			t.Errorf("%s/inner: got %v, %v; want %v", rel, got, ok, kind)
		}
	}
	for _, p := range []string{home, filepath.Join(home, ".config"), filepath.Join(home, ".claude"),
		filepath.Join(home, "src/acme"), filepath.Join(home, ".sshx"), "/etc/hosts"} {
		if k, ok := MatchSecret(list, p); ok {
			t.Errorf("%s is not secret, got %v", p, k)
		}
	}
}

func TestSecrets_Spellings(t *testing.T) {
	home, list := fakeHome(t)
	chat := filepath.Join(home, ".local/share/watchtower/chat-work/1")
	if err := os.Symlink(filepath.Join(home, ".ssh"), filepath.Join(chat, "link")); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{
		filepath.Join(home, ".ssh") + "/",
		home + "/src/../.ssh/id_ed25519",
		home + "/.SSH/id_ed25519",
		filepath.Join(chat, "link", "id_ed25519"),
		filepath.Join(chat, "link") + "/",
	} {
		if k, ok := MatchSecret(list, p); !ok || k != SandboxDenied {
			t.Errorf("%s: got %v, %v; want sandbox", p, k, ok)
		}
	}
	if k, ok := MatchSecret(list, "../../.config/watchtower/config.yaml"); !ok || k != GateDenied {
		t.Errorf("relative spelling: got %v, %v", k, ok)
	}
	if got := ExpandHome("~/.ssh", home); got != filepath.Join(home, ".ssh") {
		t.Errorf("ExpandHome = %s", got)
	}
	if got := ExpandHome("~other/.ssh", home); got != "~other/.ssh" {
		t.Errorf("ExpandHome(~other) = %s", got)
	}
	if k, ok := ContainsSecret(list, home); !ok || k == 0 {
		t.Error("home holds secrets")
	}
	if _, ok := ContainsSecret(list, filepath.Join(home, "src")); ok {
		t.Error("src holds no secret")
	}
}

// IsSecret reads the account's own list: ~ spellings of the spec paths.
func TestSecrets_IsSecretAccountHome(t *testing.T) {
	for p, want := range map[string]SecretKind{
		"~/.ssh/id_ed25519":                SandboxDenied,
		"~/.config/watchtower/config.yaml": GateDenied,
		"~/.claude.json":                   GateDenied,
	} {
		if k, ok := IsSecret(p); !ok || k != want {
			t.Errorf("IsSecret(%s) = %v, %v; want %v", p, k, ok, want)
		}
	}
	if _, ok := IsSecret("/usr/bin/true"); ok {
		t.Error("/usr/bin/true is not secret")
	}
}

func TestSecrets_MentionsSecret(t *testing.T) {
	for _, s := range []string{"cat $HOME/.ssh/id_rsa", "cat ${X}/.config/watchtower/config.yaml", "CAT ~/.CLAUDE.JSON",
		"ls ~/Library/Keychains"} {
		if !MentionsSecret(s) {
			t.Errorf("MentionsSecret(%q) = false", s)
		}
	}
	if MentionsSecret("git log --oneline") {
		t.Error("git log mentions no secret")
	}
}
