package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var tickedSlack = LocalOnlyConfig{Enabled: true, Sources: []string{LocalOnlySlack}, Model: "local-model"}

func TestRewriteLocalOnly_KeepsEverythingElse(t *testing.T) {
	const before = `# mine
active_workspace: Acme
workspaces:
  Acme: # the team
    slack_token: x
AI:
  provider: claude
  background_runs: allowed
  Local_Only:
    Enabled: false # for now
    later_key: 7
digest:
  enabled: true
`
	out, err := RewriteLocalOnly([]byte(before), tickedSlack, true, nil)
	require.NoError(t, err)
	assert.Equal(t, `# mine
active_workspace: Acme
workspaces:
  Acme: # the team
    slack_token: x
AI:
  provider: claude
  background_runs: allowed
  local_only:
    enabled: true # for now
    later_key: 7
    sources:
      - slack
    model: local-model
    on_battery: false
digest:
  enabled: true
`, string(out))
}

func TestRewriteLocalOnly_AlwaysSpellsBothKeys(t *testing.T) {
	for name, before := range map[string]string{
		"no file": "", "comments only": "# mine\n", "null": "null\n", "no section": "sync:\n  workers: 1\n",
		"empty ai": "ai:\n", "empty section": "ai:\n  local_only:\n",
	} {
		t.Run(name, func(t *testing.T) {
			out, err := RewriteLocalOnly([]byte(before), LocalOnlyConfig{}, true, nil)
			require.NoError(t, err)
			enabled, sources := LocalOnlySpelled(out)
			assert.True(t, enabled)
			assert.True(t, sources)
			cfg, err := LoadBytes(out)
			require.NoError(t, err)
			assert.False(t, cfg.AI.LocalOnly.Enabled)
			if name == "comments only" {
				assert.Contains(t, string(out), "# mine")
			}
		})
	}
}

func TestRewriteLocalOnly_KeepsWhenUnavailable(t *testing.T) {
	const cloud = "ai:\n  local_only:\n    enabled: true\n    sources: [slack]\n    model: local-model\n    when_unavailable: cloud # mine\n"
	load := func(t *testing.T, data []byte) LocalOnlyConfig {
		t.Helper()
		cfg, err := LoadBytes(data)
		require.NoError(t, err)
		return cfg.AI.LocalOnly
	}
	t.Run("the switch off and on", func(t *testing.T) {
		data := []byte(cloud)
		for _, on := range []bool{false, true} {
			c := load(t, data)
			c.Enabled = on
			var err error
			data, err = RewriteLocalOnly(data, c, true, nil)
			require.NoError(t, err)
			assert.True(t, load(t, data).SendsWhenUnavailable())
			assert.Contains(t, string(data), "when_unavailable: cloud # mine")
		}
	})
	t.Run("a version that knows only the keys before it", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		require.NoError(t, os.WriteFile(path, []byte(cloud), 0o600))
		// The always-on copy still writes its keys one by one and no others.
		_, err := WriteLocalOnlyCopy(path, &LocalOnlyCopy{State: LocalOnlyOff, Sources: []string{LocalOnlyEmail}, Model: "other-model"})
		require.NoError(t, err)
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, LocalOnlyConfig{Sources: []string{LocalOnlyEmail}, Model: "other-model", WhenUnavailable: LocalOnlyCloud}, load(t, data))
	})
	t.Run("a word of a later version", func(t *testing.T) {
		data := []byte(strings.Replace(cloud, "cloud", "later", 1))
		data, err := RewriteLocalOnly(data, load(t, data), true, nil)
		require.NoError(t, err)
		assert.Contains(t, string(data), "when_unavailable: later")
	})
	t.Run("absent stays absent", func(t *testing.T) {
		data, err := RewriteLocalOnly(nil, tickedSlack, true, nil)
		require.NoError(t, err)
		assert.NotContains(t, string(data), "when_unavailable")
	})
	t.Run("no word becomes absent", func(t *testing.T) {
		data := []byte(strings.Replace(cloud, "cloud", "[cloud]", 1))
		data, err := RewriteLocalOnly(data, load(t, data), true, nil)
		require.NoError(t, err)
		assert.NotContains(t, string(data), "when_unavailable")
	})
}

// A repair keeps the choice only when every spelling agrees on it.
func TestSalvageLocalOnly_WhenUnavailable(t *testing.T) {
	const section = "ai:\n  local_only:\n    enabled: true\n    sources: [jira]\n"
	for name, tc := range map[string]struct {
		yaml  string
		sends bool
	}{
		"cloud":            {section + "    when_unavailable: cloud\n", true},
		"cloud, dotted":    {section + "ai.local_only.when_unavailable: cloud\n", true},
		"cloud and wait":   {section + "    when_unavailable: cloud\nai.local_only.when_unavailable: wait\n", false},
		"a list":           {section + "    when_unavailable: [cloud]\n", false},
		"cloud, but Cloud": {section + "    when_unavailable: Cloud\n", false},
		"absent":           {section, false},
	} {
		t.Run(name, func(t *testing.T) {
			got, _, _ := SalvageLocalOnly([]byte(tc.yaml))
			assert.Equal(t, tc.sends, got.SendsWhenUnavailable())
		})
	}
}

// The always-on host never sends, so it is not told of the choice.
func TestLocalOnlyCopy_LeavesOutTheChoice(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	const on = "ai:\n  local_only:\n    enabled: true\n    sources: [slack]\n    model: local-model\n"
	require.NoError(t, os.WriteFile(path, []byte(on), 0o600))
	before := ReadLocalOnlyCopy(path)
	require.NoError(t, os.WriteFile(path, []byte(on+"    when_unavailable: cloud\n"), 0o600))
	assert.Equal(t, before, ReadLocalOnlyCopy(path))

	host := filepath.Join(t.TempDir(), "config.yaml")
	_, err := WriteLocalOnlyCopy(host, ReadLocalOnlyCopy(path))
	require.NoError(t, err)
	written, err := os.ReadFile(host)
	require.NoError(t, err)
	assert.NotContains(t, string(written), "when_unavailable")
}

func TestRewriteLocalOnly_CanLeaveTheSwitchUnsaid(t *testing.T) {
	for _, before := range []string{"", "ai:\n  local_only:\n    Enabled:\n    model: m\n"} {
		out, err := RewriteLocalOnly([]byte(before), LocalOnlyConfig{Model: "local-model"}, false, nil)
		require.NoError(t, err)
		assert.NotContains(t, strings.ToLower(string(out)), "enabled")
		assert.Contains(t, string(out), "model: local-model")
	}
}

// Each file is one config.Load refuses, or one whose second spelling could
// leave the switch off after a rewrite.
func TestRewriteLocalOnly_RepairsTheSection(t *testing.T) {
	const on = "ai:\n  local_only:\n    enabled: true\n    model: local-model\n    sources: [slack]\n"
	for name, before := range map[string]string{
		"dotted root key":      on + "ai.local_only.enabled: false\n",
		"only a dotted key":    "ai.local_only.enabled: false\n",
		"dotted section":       "AI.Local_Only:\n  enabled: false\n" + on,
		"dotted key under ai":  on + "  local_only.enabled: false\n",
		"two cases of a key":   on + "    Enabled: false\n",
		"two cases of section": on + "  Local_Only:\n    enabled: false\n",
		"not a mapping":        "ai:\n  local_only: off\n",
		"unknown source":       "ai:\n  local_only:\n    enabled: true\n    model: m\n    sources: [jira]\n",
		"no model":             "ai:\n  local_only:\n    enabled: true\n",
		"not a bool":           "ai:\n  local_only:\n    enabled: [x]\n",
	} {
		t.Run(name, func(t *testing.T) {
			out, err := RewriteLocalOnly([]byte(before), tickedSlack, true, nil)
			require.NoError(t, err)
			cfg, err := LoadBytes(out)
			require.NoError(t, err)
			assert.Equal(t, tickedSlack, cfg.AI.LocalOnly)
		})
	}
}

func TestRewriteLocalOnly_RefusesWhatItCannotCarryOver(t *testing.T) {
	for name, before := range map[string]string{
		"not YAML": "ai: [broken\n", "two documents": "a: 1\n---\nb: 2\n", "ai twice": "AI:\n  provider: claude\nai:\n  workers: 1\n",
		"ai is a word": "ai: claude\n", "a list": "- a\n", "ai by reference": "x: &x\n  provider: claude\nai: *x\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := RewriteLocalOnly([]byte(before), tickedSlack, true, nil)
			require.Error(t, err)
		})
	}
}

func TestRewriteLocalOnly_SetsTheServerInOnePlace(t *testing.T) {
	url := "http://127.0.0.1:1234"
	out, err := RewriteLocalOnly([]byte("ai.ollama_url: http://a\nai:\n  Ollama_URL: http://b\n"), LocalOnlyConfig{}, true, &url)
	require.NoError(t, err)
	cfg, err := LoadBytes(out)
	require.NoError(t, err)
	assert.Equal(t, url, cfg.AI.OllamaURL)
	assert.NotContains(t, string(out), "http://a")
	assert.NotContains(t, string(out), "http://b")

	empty := ""
	out, err = RewriteLocalOnly(out, LocalOnlyConfig{}, true, &empty)
	require.NoError(t, err)
	cfg, err = LoadBytes(out)
	require.NoError(t, err)
	assert.Equal(t, DefaultOllamaURL, cfg.AI.OllamaURL, "an empty address is the default again")
}

func TestSalvageLocalOnly(t *testing.T) {
	for name, tc := range map[string]struct {
		yaml  string
		want  LocalOnlyConfig
		known bool
	}{
		"never set":         {"sync:\n  workers: 1\n", LocalOnlyConfig{}, true},
		"unknown source":    {"ai:\n  local_only:\n    enabled: true\n    model: m\n    sources: [slack, jira]\n", LocalOnlyConfig{Enabled: true, Model: "m", Sources: []string{"slack"}}, true},
		"no model":          {"ai:\n  local_only:\n    enabled: true\n    sources: [email]\n", LocalOnlyConfig{Enabled: true, Sources: []string{"email"}}, true},
		"ticks as text":     {"ai:\n  local_only:\n    enabled: true\n    sources: slack,email\n", LocalOnlyConfig{Enabled: true, Sources: []string{"slack", "email"}}, true},
		"on and off":        {"ai:\n  local_only:\n    enabled: true\n    sources: [slack]\nai.local_only.enabled: false\n", LocalOnlyConfig{Sources: []string{"slack"}}, false},
		"not a bool":        {"ai:\n  local_only:\n    enabled: maybe\n", LocalOnlyConfig{}, false},
		"ticks add up":      {"ai:\n  local_only:\n    enabled: true\n    sources: [email]\n  Local_Only:\n    enabled: true\n    sources: [slack]\n", LocalOnlyConfig{Enabled: true, Sources: []string{"slack", "email"}}, true},
		"section is a word": {"ai:\n  local_only: off\n", LocalOnlyConfig{}, false},
		"not YAML":          {"ai: [broken\n", LocalOnlyConfig{}, false},
	} {
		t.Run(name, func(t *testing.T) {
			got, said, clean := SalvageLocalOnly([]byte(tc.yaml))
			assert.Equal(t, tc.known, clean)
			assert.Equal(t, tc.known && name != "never set", said)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestSaveLocalOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "new", "config.yaml")
	ok := func() error { return nil }
	require.NoError(t, SaveLocalOnly(path, nil, []byte("a: 1\n"), ok), "a missing file is an empty one")

	require.ErrorIs(t, SaveLocalOnly(path, []byte("a: 0\n"), []byte("a: 2\n"), ok), ErrConfigChanged)
	stop := errors.New("stop")
	require.ErrorIs(t, SaveLocalOnly(path, []byte("a: 1\n"), []byte("a: 2\n"), func() error { return stop }), stop)
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "a: 1\n", string(got))
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}
