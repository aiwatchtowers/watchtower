package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var recordTestPaths = []string{"ai.provider", "ai.models", "digest", "inbox.enabled"}

func TestRecordKeys_ReadRawValues(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	src := "# owner notes\nactive_workspace: acme\nAI:\n  Provider: codex\n  models:\n    fast: m1\ndigest:\n  enabled: true\n  model: x\n"
	if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := ReadKeys(path, recordTestPaths)
	if err != nil {
		t.Fatal(err)
	}
	if got["ai.provider"] != "codex" {
		t.Fatalf("ai.provider = %q", got["ai.provider"])
	}
	if !strings.Contains(got["ai.models"], "fast: m1") || !strings.Contains(got["digest"], "model: x") {
		t.Fatalf("subtrees not read: %v", got)
	}
	if _, ok := got["inbox.enabled"]; ok {
		t.Fatal("an absent key was read")
	}
	if _, ok := got["active_workspace"]; ok {
		t.Fatal("a key outside paths was read")
	}
}

func TestRecordKeys_MissingFileReadsEmpty(t *testing.T) {
	got, err := ReadKeys(filepath.Join(t.TempDir(), "nope.yaml"), recordTestPaths)
	if err != nil || len(got) != 0 {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestRecordKeys_WriteKeepsOtherKeysAndIsRepeatable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	src := "# keep me\nactive_workspace: acme\nai:\n  provider: claude\n  ollama_url: http://localhost\ninbox:\n  enabled: false\n"
	if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	keys := map[string]string{"ai.provider": "codex\n", "digest": "enabled: true\nmodel: x"}
	changed, err := WriteKeys(path, recordTestPaths, keys)
	if err != nil || !changed {
		t.Fatalf("first write: changed=%v err=%v", changed, err)
	}
	raw, _ := os.ReadFile(path)
	text := string(raw)
	for _, want := range []string{"# keep me", "active_workspace: acme", "ollama_url: http://localhost", "provider: codex"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in:\n%s", want, text)
		}
	}
	if strings.Contains(text, "inbox") {
		t.Fatalf("inbox.enabled absent from the record was kept:\n%s", text)
	}
	back, err := ReadKeys(path, recordTestPaths)
	if err != nil {
		t.Fatal(err)
	}
	if back["ai.provider"] != "codex" || back["digest"] != "enabled: true\nmodel: x" {
		t.Fatalf("read back %v", back)
	}
	info, _ := os.Stat(path)
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", info.Mode())
	}
	changed, err = WriteKeys(path, recordTestPaths, keys)
	if err != nil || changed {
		t.Fatalf("second write: changed=%v err=%v", changed, err)
	}
}

func TestRecordKeys_WriteRefusesKeyOutsidePaths(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if _, err := WriteKeys(path, recordTestPaths, map[string]string{"workspaces": "x: 1\n"}); err == nil {
		t.Fatal("a key outside paths was written")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("the file was created on a refused write")
	}
}

func TestRecordKeys_WriteUnderHeldLockFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	err := WithWriteLock(path, func(*WriteLock) error {
		_, err := WriteKeys(path, recordTestPaths, map[string]string{"ai.provider": "codex\n"})
		return err
	})
	if err == nil {
		t.Fatal("a write under a held lock went through")
	}
}

// A key reached through an alias is written into a copy: the anchored
// node another key shares keeps its value.
func TestRecordKeys_WriteThroughAliasKeepsAnchor(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	src := "base: &b\n  provider: claude\n  enabled: true\nai: *b\n"
	if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteKeys(path, []string{"ai.provider"}, map[string]string{"ai.provider": "codex"}); err != nil {
		t.Fatal(err)
	}
	got, err := ReadKeys(path, []string{"ai.provider", "base.provider", "ai.enabled"})
	if err != nil {
		t.Fatal(err)
	}
	if got["ai.provider"] != "codex" || got["base.provider"] != "claude" || got["ai.enabled"] != "true" {
		t.Fatalf("got %v", got)
	}
}

// A recursive alias or an alias bomb in a hand-edited config.yaml is
// refused, the file left as it was; never a stack overflow or a huge write.
func TestRecordKeys_WriteRefusesBadAliases(t *testing.T) {
	bomb := "a: &a [x0, x1, x2, x3, x4, x5, x6, x7, x8, x9]\n"
	for i, prev := range []string{"a", "b", "c", "d", "e", "f"} {
		next := string(rune('b' + i))
		bomb += next + ": &" + next + " [*" + prev + ", *" + prev + ", *" + prev + ", *" + prev + ", *" + prev + ", *" + prev + ", *" + prev + ", *" + prev + ", *" + prev + ", *" + prev + "]\n"
	}
	for name, text := range map[string]string{
		"recursive": "loop: &l [*l]\nai:\n  provider: claude\n",
		"bomb":      bomb + "ai:\n  provider: claude\n",
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := WriteKeys(path, []string{"ai.provider"}, map[string]string{"ai.provider": "codex"})
			if err == nil {
				t.Fatal("bad aliases were expanded")
			}
			if got, rerr := os.ReadFile(path); rerr != nil || string(got) != text {
				t.Fatalf("the file changed: %v\n%s", rerr, got)
			}
		})
	}
}
