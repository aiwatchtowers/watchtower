package providers

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

const testKey = "sk-test-0123456789" // leak-check:allow (fake key)

func TestAPIKeyEnvMapsProviders(t *testing.T) {
	for _, tc := range []struct {
		provider, env string
		ok            bool
	}{
		{"claude", "ANTHROPIC_API_KEY", true},
		{"codex", "CODEX_API_KEY", true},
		{"ollama", "", false},
		{"", "", false},
		{"../claude", "", false},
	} {
		env, ok := APIKeyEnv(tc.provider)
		if env != tc.env || ok != tc.ok {
			t.Errorf("APIKeyEnv(%q) = %q, %v; want %q, %v", tc.provider, env, ok, tc.env, tc.ok)
		}
	}
}

func TestWriteAPIKeyThenLoad(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".aoh", "llm")
	if err := WriteAPIKey(dir, "claude", []byte("  "+testKey+"\n")); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(APIKeyPath(dir, "claude"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("key file mode %v, want 0600", fi.Mode().Perm())
	}
	di, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if di.Mode().Perm() != 0o700 {
		t.Errorf("key dir mode %v, want 0700", di.Mode().Perm())
	}
	env, problems := LoadAPIKeys(dir)
	if len(problems) != 0 {
		t.Fatalf("problems %v", problems)
	}
	if !slices.Equal(env, []string{"ANTHROPIC_API_KEY=" + testKey}) {
		t.Fatalf("env %q", env)
	}
	// A second write replaces the key (rotation; the last writer wins).
	if err := WriteAPIKey(dir, "claude", []byte(testKey+"-2")); err != nil {
		t.Fatal(err)
	}
	if env, _ := LoadAPIKeys(dir); !slices.Equal(env, []string{"ANTHROPIC_API_KEY=" + testKey + "-2"}) {
		t.Fatalf("after rotation env %q", env)
	}
}

func TestWriteAPIKeyRefuses(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		name, provider, key string
		want                error
	}{
		{"no key provider", "ollama", testKey, ErrNoAPIKeyProvider},
		{"unknown provider", "nope", testKey, ErrNoAPIKeyProvider},
		{"empty", "claude", " \n", ErrBadAPIKey},
		{"inner space", "claude", "sk a", ErrBadAPIKey},
		{"two lines", "claude", "sk-a\nsk-b", ErrBadAPIKey},
		{"too long", "claude", string(make([]byte, maxAPIKeyBytes+1)), ErrBadAPIKey},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := WriteAPIKey(dir, tc.provider, []byte(tc.key)); !errors.Is(err, tc.want) {
				t.Fatalf("err %v, want %v", err, tc.want)
			}
		})
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("a refused key left files: %v", entries)
	}
}

func TestLoadAPIKeysProblems(t *testing.T) {
	dir := t.TempDir()
	write := func(provider, body string, mode os.FileMode) {
		t.Helper()
		p := APIKeyPath(dir, provider)
		if err := os.WriteFile(p, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
	}
	write("claude", testKey, 0o644)
	write("codex", "", 0o600)
	// A file of a provider with no key and a stray file are ignored.
	write("ollama", testKey, 0o600)
	env, problems := LoadAPIKeys(dir)
	if len(env) != 0 {
		t.Fatalf("env %q, want none", env)
	}
	want := []KeyProblem{{Provider: "claude", Class: KeyWrongMode}, {Provider: "codex", Class: KeyMalformed}}
	if !slices.Equal(problems, want) {
		t.Fatalf("problems %v, want %v", problems, want)
	}
	for _, p := range problems {
		if p.String() == "" || containsKey(p.String()) {
			t.Fatalf("problem text %q", p.String())
		}
	}

	// A missing directory or file is no problem: the child keeps the login.
	if env, problems := LoadAPIKeys(filepath.Join(dir, "absent")); env != nil || problems != nil {
		t.Fatalf("absent dir: %q %v", env, problems)
	}

	// An unreadable file (a directory in its place) is reported by class.
	dir2 := t.TempDir()
	if err := os.Mkdir(APIKeyPath(dir2, "claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, problems := LoadAPIKeys(dir2); !slices.Equal(problems, []KeyProblem{{Provider: "claude", Class: KeyUnreadable}}) {
		t.Fatalf("dir in place: %v", problems)
	}
}

func containsKey(s string) bool { return strings.Contains(s, testKey) }

// TestLoadAPIKeysFIFODoesNotBlock: a FIFO in place of a key file is refused
// as unreadable at once; opening it would block the daemon's start and every
// provider spawn until a writer showed up.
func TestLoadAPIKeysFIFODoesNotBlock(t *testing.T) {
	dir := t.TempDir()
	if err := syscall.Mkfifo(APIKeyPath(dir, "claude"), 0o600); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	done := make(chan []KeyProblem, 1)
	go func() { _, p := LoadAPIKeys(dir); done <- p }()
	select {
	case p := <-done:
		if len(p) != 1 || p[0].Class != KeyUnreadable {
			t.Fatalf("problems %v", p)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("LoadAPIKeys blocked on a FIFO")
	}
}

// TestChildAPIKeyEnvReadsAtSpawn: the key is read at each spawn, so a new
// key (set-key while the daemon runs) or a removed one applies to the next
// run; a refused file (wrong mode) adds nothing, so the run keeps the
// sign-in; an unknown provider adds nothing.
func TestChildAPIKeyEnvReadsAtSpawn(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir, err := APIKeyDir()
	if err != nil {
		t.Fatal(err)
	}
	if env := ChildAPIKeyEnv("claude"); env != nil {
		t.Fatalf("no key file, env %q", env)
	}
	if err := WriteAPIKey(dir, "claude", []byte(testKey)); err != nil {
		t.Fatal(err)
	}
	if env := ChildAPIKeyEnv("claude"); len(env) != 1 || env[0] != "ANTHROPIC_API_KEY="+testKey {
		t.Fatalf("env %q", env)
	}
	if err := WriteAPIKey(dir, "claude", []byte(testKey+"2")); err != nil {
		t.Fatal(err)
	}
	if env := ChildAPIKeyEnv("claude"); len(env) != 1 || env[0] != "ANTHROPIC_API_KEY="+testKey+"2" {
		t.Fatal("a rotated key did not reach the next spawn")
	}
	if err := os.Chmod(APIKeyPath(dir, "claude"), 0o644); err != nil {
		t.Fatal(err)
	}
	if env := ChildAPIKeyEnv("claude"); env != nil {
		t.Fatal("a wrong-mode key file reached the child")
	}
	if env := ChildAPIKeyEnv("ollama"); env != nil {
		t.Fatalf("ollama env %q", env)
	}
}
