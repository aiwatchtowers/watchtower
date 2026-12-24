package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/spf13/viper"
	"gopkg.in/yaml.v3"
)

func writeAgentConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func readFileString(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// fileKeys reads path with a fresh viper (file only).
func fileKeys(t *testing.T, path string) *viper.Viper {
	t.Helper()
	v := viper.New()
	v.SetConfigFile(path)
	v.SetConfigType("yaml")
	if err := v.ReadInConfig(); err != nil {
		t.Fatal(err)
	}
	return v
}

func mustLoad(t *testing.T, path string) *Config {
	t.Helper()
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return cfg
}

// holdFlock takes the config write lock the way another process (the
// Desktop's ConfigFileLock) does: flock on <config>.lock through its own
// open file. release drops it.
func holdFlock(t *testing.T, path string) (release func()) {
	t.Helper()
	f, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	release = func() {
		once.Do(func() {
			_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
			_ = f.Close()
		})
	}
	t.Cleanup(release)
	return release
}

// claude_path → agents.claude.path, codex too: the new key wins when both
// are present, the old key is read only when the new one is absent and
// stays in the file (P3). Load never writes (a read-only command keeps
// config.yaml byte-identical); MigrateAgentPaths (daemon start) writes
// through the config write lock, and concurrent writers lose nothing.
func TestConfigAgentPathMigration(t *testing.T) {
	t.Run("read folds the legacy keys and writes nothing", func(t *testing.T) {
		body := "claude_path: /opt/old-claude\ncodex_path: /opt/old-codex\nactive_workspace: acme\n"
		path := writeAgentConfig(t, body)
		cfg := mustLoad(t, path)
		if cfg.ClaudePath != "/opt/old-claude" || cfg.AgentPath("claude") != "/opt/old-claude" {
			t.Fatalf("claude path = %q / %q", cfg.ClaudePath, cfg.AgentPath("claude"))
		}
		if cfg.CodexPath != "/opt/old-codex" || cfg.AgentPath("codex") != "/opt/old-codex" {
			t.Fatalf("codex path = %q / %q", cfg.CodexPath, cfg.AgentPath("codex"))
		}
		if got := readFileString(t, path); got != body {
			t.Fatalf("Load wrote the file:\n%s", got)
		}
	})

	t.Run("migration copies the legacy keys and keeps them", func(t *testing.T) {
		path := writeAgentConfig(t, "claude_path: /opt/old-claude\ncodex_path: /opt/old-codex\nactive_workspace: acme\n")
		if wrote, err := MigrateAgentPaths(path); err != nil || !wrote {
			t.Fatalf("migration = %v, %v; want a write", wrote, err)
		}
		v := fileKeys(t, path)
		for key, want := range map[string]string{
			"agents.claude.path": "/opt/old-claude", "agents.codex.path": "/opt/old-codex",
			"claude_path": "/opt/old-claude", "codex_path": "/opt/old-codex", "active_workspace": "acme",
		} {
			if got := v.GetString(key); got != want {
				t.Errorf("file %s = %q, want %q", key, got, want)
			}
		}
		if got := mustLoad(t, path).AgentPath("codex"); got != "/opt/old-codex" {
			t.Fatalf("codex path after migration = %q", got)
		}
		before := readFileString(t, path)
		if wrote, err := MigrateAgentPaths(path); err != nil || wrote {
			t.Fatalf("second migration = %v, %v; want nothing to do", wrote, err)
		}
		if readFileString(t, path) != before {
			t.Fatal("a migrated file was written again")
		}
	})

	t.Run("both present: the new key wins and nothing is written", func(t *testing.T) {
		body := "claude_path: /opt/old-claude\nagents:\n  claude:\n    path: /opt/new-claude\n"
		path := writeAgentConfig(t, body)
		cfg := mustLoad(t, path)
		if cfg.ClaudePath != "/opt/new-claude" || cfg.AgentPath("claude") != "/opt/new-claude" {
			t.Fatalf("claude path = %q / %q, want the new key", cfg.ClaudePath, cfg.AgentPath("claude"))
		}
		if wrote, err := MigrateAgentPaths(path); err != nil || wrote {
			t.Fatalf("migration = %v, %v; want nothing to do", wrote, err)
		}
		if got := readFileString(t, path); got != body {
			t.Fatalf("file changed:\n%s", got)
		}
	})

	t.Run("new key alone", func(t *testing.T) {
		path := writeAgentConfig(t, "agents:\n  codex:\n    path: /opt/new-codex\n")
		cfg := mustLoad(t, path)
		if cfg.CodexPath != "/opt/new-codex" || cfg.AgentPath("claude") != "" {
			t.Fatalf("codex %q, claude %q", cfg.CodexPath, cfg.AgentPath("claude"))
		}
	})

	t.Run("lock held by this process: the migration refuses and writes nothing", func(t *testing.T) {
		body := "claude_path: /opt/old-claude\n"
		path := writeAgentConfig(t, body)
		err := WithWriteLock(path, func(*WriteLock) error {
			if _, err := MigrateAgentPaths(path); !errors.Is(err, ErrWriteLockHeld) {
				t.Errorf("err = %v, want ErrWriteLockHeld", err)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if got := readFileString(t, path); got != body {
			t.Fatalf("file written inside the caller's lock:\n%s", got)
		}
	})

	t.Run("a writer holding the lock: the migration waits for it, then both keys land", func(t *testing.T) {
		path := writeAgentConfig(t, "claude_path: /opt/old-claude\n")
		release := holdFlock(t, path)
		var released atomic.Bool
		var sawDesktopKey atomic.Bool
		agentPathsBeforeWrite = func() error {
			// Inside the lock: the other writer's flock must be gone and its
			// write already visible to the re-read.
			if !released.Load() {
				return errors.New("the migration got the lock while another writer held it")
			}
			sawDesktopKey.Store(fileKeys(t, path).GetBool("digest.enabled"))
			return nil
		}
		t.Cleanup(func() { agentPathsBeforeWrite = nil })
		started := make(chan struct{})
		done := make(chan error, 1)
		go func() {
			close(started)
			_, err := MigrateAgentPaths(path)
			done <- err
		}()
		<-started
		// The other writer (the Desktop) changes its own key under its lock.
		tmp := path + ".desktop"
		if err := os.WriteFile(tmp, []byte("claude_path: /opt/old-claude\ndigest:\n  enabled: true\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, path); err != nil {
			t.Fatal(err)
		}
		released.Store(true)
		release()
		if err := <-done; err != nil {
			t.Fatalf("MigrateAgentPaths: %v", err)
		}
		if !sawDesktopKey.Load() {
			t.Fatal("the re-read inside the lock missed the other writer's key")
		}
		v := fileKeys(t, path)
		if !v.GetBool("digest.enabled") || v.GetString("agents.claude.path") != "/opt/old-claude" {
			t.Fatalf("a write was lost:\n%s", readFileString(t, path))
		}
	})
}

// TestConfigAgentPathPresence: the new key counts when present in the file,
// whatever its value or the order the keys were written in.
func TestConfigAgentPathPresence(t *testing.T) {
	t.Run("explicit empty new key is present: it wins and nothing migrates", func(t *testing.T) {
		body := "claude_path: /opt/old-claude\nagents:\n  claude:\n    path: \"\"\n"
		path := writeAgentConfig(t, body)
		cfg := mustLoad(t, path)
		if got := cfg.AgentPath("claude"); got != "" {
			t.Fatalf("AgentPath = %q, want \"\" (auto-detect)", got)
		}
		if cfg.ClaudePath != "" {
			t.Fatalf("folded ClaudePath = %q, want \"\"", cfg.ClaudePath)
		}
		wrote, err := MigrateAgentPaths(path)
		if err != nil || wrote {
			t.Fatalf("MigrateAgentPaths = %v, %v; want false, nil", wrote, err)
		}
		if got := readFileString(t, path); got != body {
			t.Fatalf("file changed:\n%s", got)
		}
	})

	t.Run("null agents node becomes a mapping", func(t *testing.T) {
		path := writeAgentConfig(t, "claude_path: /opt/old-claude\nagents:\n")
		wrote, err := MigrateAgentPaths(path)
		if err != nil || !wrote {
			t.Fatalf("MigrateAgentPaths = %v, %v; want true, nil", wrote, err)
		}
		if got := fileKeys(t, path).GetString("agents.claude.path"); got != "/opt/old-claude" {
			t.Fatalf("agents.claude.path = %q:\n%s", got, readFileString(t, path))
		}
	})

	t.Run("agents not a mapping: no write, no success", func(t *testing.T) {
		for _, body := range []string{
			"claude_path: /opt/old-claude\nagents: 5\n",
			"claude_path: /opt/old-claude\nagents:\n  claude: /opt/x\n",
		} {
			path := writeAgentConfig(t, body)
			wrote, err := MigrateAgentPaths(path)
			if err != nil || wrote {
				t.Fatalf("%q: MigrateAgentPaths = %v, %v; want false, nil", body, wrote, err)
			}
			if got := readFileString(t, path); got != body {
				t.Fatalf("file changed:\n%s", got)
			}
		}
	})

	t.Run("legacy key written after the new key: the new key still wins", func(t *testing.T) {
		path := writeAgentConfig(t, "agents:\n  claude:\n    path: /opt/pinned\n")
		// The Desktop (legacy writer until Task 10) saves claude_path later.
		if err := os.WriteFile(path, []byte("agents:\n  claude:\n    path: /opt/pinned\nclaude_path: /opt/desktop-later\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg := mustLoad(t, path)
		if got := cfg.AgentPath("claude"); got != "/opt/pinned" {
			t.Fatalf("AgentPath = %q, want the new key", got)
		}
		if cfg.ClaudePath != "/opt/pinned" {
			t.Fatalf("folded ClaudePath = %q", cfg.ClaudePath)
		}
	})
}

// TestConfigAgentPathMigrationConcurrency covers concurrent writers, a
// killed run and an unreadable file.
func TestConfigAgentPathMigrationConcurrency(t *testing.T) {
	t.Run("concurrent writers in this process lose nothing", func(t *testing.T) {
		path := writeAgentConfig(t, "claude_path: /opt/old-claude\ncodex_path: /opt/old-codex\n")
		keys := []string{"features.a", "features.b", "features.c"}
		var wg sync.WaitGroup
		errs := make(chan error, len(keys)+1)
		retry := func(f func() error) error {
			for {
				if err := f(); !errors.Is(err, ErrWriteLockHeld) {
					return err
				}
			}
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- retry(func() error { _, err := MigrateAgentPaths(path); return err })
		}()
		for _, key := range keys {
			wg.Add(1)
			go func() {
				defer wg.Done()
				errs <- retry(func() error {
					return WithWriteLock(path, func(lk *WriteLock) error {
						return patchConfigYAML(lk, path, map[string]bool{key: true}, nil)
					})
				})
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatal(err)
			}
		}
		v := fileKeys(t, path)
		for _, key := range keys {
			if !v.GetBool(key) {
				t.Errorf("%s lost:\n%s", key, readFileString(t, path))
			}
		}
		if v.GetString("agents.claude.path") != "/opt/old-claude" || v.GetString("agents.codex.path") != "/opt/old-codex" {
			t.Errorf("migration lost:\n%s", readFileString(t, path))
		}
	})

	t.Run("killed between read and write: the file stays whole, the next run migrates", func(t *testing.T) {
		body := "claude_path: /opt/old-claude\n"
		path := writeAgentConfig(t, body)
		killed := errors.New("killed")
		agentPathsBeforeWrite = func() error { return killed }
		_, err := MigrateAgentPaths(path)
		agentPathsBeforeWrite = nil
		if !errors.Is(err, killed) {
			t.Fatalf("err = %v, want the injected stop", err)
		}
		if got := readFileString(t, path); got != body {
			t.Fatalf("a stopped migration changed the file:\n%s", got)
		}
		if got := mustLoad(t, path).AgentPath("claude"); got != "/opt/old-claude" {
			t.Fatalf("claude path = %q", got)
		}
		if wrote, err := MigrateAgentPaths(path); err != nil || !wrote {
			t.Fatalf("the next run = %v, %v; want a write", wrote, err)
		}
		if got := fileKeys(t, path).GetString("agents.claude.path"); got != "/opt/old-claude" {
			t.Fatalf("the next run did not migrate: %q", got)
		}
	})

	t.Run("unreadable file: Load fails as before, the migration reports it", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root reads any file")
		}
		path := writeAgentConfig(t, "claude_path: /opt/old-claude\n")
		if err := os.Chmod(path, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(path, 0o600) })
		if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "reading config") {
			t.Fatalf("Load err = %v, want a read error", err)
		}
		if _, err := MigrateAgentPaths(path); err == nil {
			t.Fatal("MigrateAgentPaths on an unreadable file returned no error")
		}
	})

	t.Run("no legacy key, no file: nothing to do", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		if wrote, err := MigrateAgentPaths(path); err != nil || wrote {
			t.Fatalf("missing file: %v, %v", wrote, err)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatal("the migration created a config file")
		}
	})
}

func TestIsAgentPathKey(t *testing.T) {
	if !IsAgentPathKey("agents.newagent.path") || !IsAgentPathKey("AGENTS.claude.PATH") ||
		IsAgentPathKey("agents.path") || IsAgentPathKey("claude_path") {
		t.Error("IsAgentPathKey")
	}
}

func TestSetYAMLScalarRefusesNonMapping(t *testing.T) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte("agents: 5\n"), &doc); err != nil {
		t.Fatal(err)
	}
	if setYAMLScalar(doc.Content[0], []string{"agents", "claude", "path"}, "!!str", "/x") {
		t.Fatal("wrote into a scalar")
	}
}

// A YAML merge key, alias or anchor on the way to agents.<id>.path can
// supply or share the agents map: a literal agents map written there would
// shadow the inherited one. The migration writes nothing and says why; the
// legacy key is still read (#2850).
func TestConfigAgentPathMigrationSkipsMergeKeys(t *testing.T) {
	for name, body := range map[string]string{
		"root merge supplies agents": "base: &base\n  agents:\n    claude:\n      path: /opt/inherited\n<<: *base\ncodex_path: /opt/old-codex\n",
		"agents merges a map":        "base: &base\n  claude:\n    path: /opt/inherited\nagents:\n  <<: *base\ncodex_path: /opt/old-codex\n",
		"agents is an alias":         "base: &base\n  claude:\n    path: /opt/inherited\nagents: *base\ncodex_path: /opt/old-codex\n",
		"agents is anchored":         "agents: &base\n  claude:\n    path: /opt/inherited\nother: *base\ncodex_path: /opt/old-codex\n",
		// yaml.v3 resolves a plain << under the non-specific ! tag as a merge too.
		"agents merges through a ! <<": "base: &base\n  claude:\n    path: /opt/inherited\nagents:\n  ! <<: *base\ncodex_path: /opt/old-codex\n",
	} {
		t.Run(name, func(t *testing.T) {
			path := writeAgentConfig(t, body)
			wrote, err := MigrateAgentPaths(path)
			if wrote || !errors.Is(err, ErrAgentPathsShared) {
				t.Fatalf("migration = %v, %v; want ErrAgentPathsShared", wrote, err)
			}
			if got := readFileString(t, path); got != body {
				t.Fatalf("file changed:\n%s", got)
			}
			cfg := mustLoad(t, path)
			if cfg.AgentPath("codex") != "/opt/old-codex" || cfg.AgentPath("claude") != "/opt/inherited" {
				t.Fatalf("codex %q, claude %q", cfg.AgentPath("codex"), cfg.AgentPath("claude"))
			}
		})
	}
	// An anchor or alias off the agents path does not stop the migration,
	// nor does a quoted "<<" key: a plain string (yaml.v3 tags only a plain
	// << as !!merge).
	for name, body := range map[string]string{
		"migrates: anchor and alias elsewhere": "base: &b {x: 1}\nother: *b\ncodex_path: /opt/old-codex\n",
		"migrates: quoted << at the root":      "\"<<\": {x: 1}\ncodex_path: /opt/old-codex\n",
		"migrates: quoted << in agents":        "agents:\n  '<<': {x: 1}\ncodex_path: /opt/old-codex\n",
	} {
		t.Run(name, func(t *testing.T) {
			path := writeAgentConfig(t, body)
			if wrote, err := MigrateAgentPaths(path); err != nil || !wrote {
				t.Fatalf("migration = %v, %v; want a write", wrote, err)
			}
			if got := fileKeys(t, path).GetString(AgentPathKey("codex")); got != "/opt/old-codex" {
				t.Fatalf("agents.codex.path = %q\n%s", got, readFileString(t, path))
			}
		})
	}
}
