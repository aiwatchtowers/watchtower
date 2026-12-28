package providers

import (
	"strings"
	"testing"

	"watchtower/internal/config"

	"github.com/spf13/viper"
)

func TestFallbackModelBuckets(t *testing.T) {
	for _, preferred := range []string{"claude", "codex", "ollama"} {
		t.Run(preferred, func(t *testing.T) {
			v := viper.New()
			v.SetConfigType("yaml")
			if err := v.ReadConfig(strings.NewReader("ai:\n  provider: " + preferred + "\n  model: custom-model\n  unrelated: keep\n")); err != nil {
				t.Fatal(err)
			}
			var before config.Config
			if err := v.Unmarshal(&before); err != nil {
				t.Fatal(err)
			}
			revision := RoutingRevision(&before)
			if err := MigrateModelBuckets(v); err != nil {
				t.Fatal(err)
			}
			var after config.Config
			if err := v.Unmarshal(&after); err != nil {
				t.Fatal(err)
			}
			if revision != RoutingRevision(&after) {
				t.Fatal("migration changed routing revision")
			}
			if len(after.AI.Providers) != 1 || after.AI.Providers[preferred].Models.Strong != "custom-model" {
				t.Fatalf("wrong migration: %+v", after.AI)
			}
			for _, other := range []string{"claude", "codex", "ollama"} {
				_, strong := ResolveModelsFor(&after, other)
				if other != preferred && strong == "custom-model" {
					t.Fatal("model leaked")
				}
			}
			if err := MigrateModelBuckets(v); err != nil {
				t.Fatal(err)
			}
			if v.GetString("ai.unrelated") != "keep" || v.GetString("ai.model") != "custom-model" {
				t.Fatal("lost legacy/unknown field")
			}
		})
	}
}

func TestExplicitEmptyBucketWinsLegacy(t *testing.T) {
	for _, bucket := range []string{"{}", "{models: {light: '', strong: ''}}"} {
		v := viper.New()
		v.SetConfigType("yaml")
		if err := v.ReadConfig(strings.NewReader("ai:\n  provider: claude\n  model: sonnet\n  providers:\n    claude: " + bucket + "\n")); err != nil {
			t.Fatal(err)
		}
		if err := MigrateModelBuckets(v); err != nil {
			t.Fatal(err)
		}
		var cfg config.Config
		if err := v.Unmarshal(&cfg); err != nil {
			t.Fatal(err)
		}
		l, s := ResolveModelsFor(&cfg, "claude")
		if l != ByID("claude").DefaultLight || s != ByID("claude").DefaultStrong {
			t.Fatalf("empty bucket inherited legacy: %q %q", l, s)
		}
	}
}

func TestFallbackValidation(t *testing.T) {
	for _, tc := range []struct {
		preferred, reserve string
		enabled, valid     bool
	}{
		{"claude", "codex", true, true}, {"codex", "claude", true, true}, {"ollama", "", false, true},
		{"ollama", "claude", true, false}, {"claude", "claude", false, false}, {"claude", "unknown", false, false},
		{"unknown", "", false, false}, {"codex", "", true, false}, {"claude", "ollama", true, false},
	} {
		a := config.AIConfig{Provider: tc.preferred, Fallback: config.AIFallbackConfig{Provider: tc.reserve, Enabled: tc.enabled}}
		if (a.Validate() == nil) != tc.valid {
			t.Errorf("unexpected validation: %+v", tc)
		}
	}
	if Allowed("unknown") == nil {
		t.Fatal("unknown provider silently accepted")
	}
}

func TestRoutingRevisionTracksInputs(t *testing.T) {
	cfg := config.Config{AI: config.AIConfig{Provider: "claude"}}
	before := RoutingRevision(&cfg)
	cfg.AI.Fallback = config.AIFallbackConfig{Provider: "codex", Enabled: true}
	enabled := RoutingRevision(&cfg)
	if before == enabled {
		t.Fatal("reserve enable omitted from revision")
	}
	cfg.AI.Providers = map[string]config.AIProviderConfig{"codex": {Models: config.AIModels{Strong: "custom-model"}}}
	if RoutingRevision(&cfg) == enabled {
		t.Fatal("reserve model omitted from revision")
	}
}

// pinnedRevisionConfig pins every bucket's models, so its revision does not move
// with the registry defaults.
func pinnedRevisionConfig() *config.Config {
	pinned := config.AIProviderConfig{Models: config.AIModels{Light: "light-model", Strong: "strong-model"}}
	return &config.Config{AI: config.AIConfig{
		Provider:  "claude",
		Providers: map[string]config.AIProviderConfig{"claude": pinned, "codex": pinned, "ollama": pinned},
	}}
}

// An upgrade alone must not republish the daemon's routing: with
// ai.local_only untouched the revision is the one computed before the setting
// existed.
func TestRoutingRevision_UnchangedWithLocalOnlyAtDefaults(t *testing.T) {
	const beforeLocalOnly = "5228f3d1d7eafac57bcb4066dfed2af65c9c5cb443eac30bbe6f589d4b2c5aa1"
	if got := RoutingRevision(pinnedRevisionConfig()); got != beforeLocalOnly {
		t.Fatalf("revision = %s, want %s", got, beforeLocalOnly)
	}
	unticked := pinnedRevisionConfig()
	unticked.AI.LocalOnly.Sources = []string{} // "sources: []" in the file
	if got := RoutingRevision(unticked); got != beforeLocalOnly {
		t.Fatalf("revision with an empty source list = %s, want %s", got, beforeLocalOnly)
	}
}

// The same for a setting in use before when_unavailable existed.
func TestRoutingRevision_UnchangedWhileTheChoiceIsToWait(t *testing.T) {
	const (
		beforeLocalOnly = "5228f3d1d7eafac57bcb4066dfed2af65c9c5cb443eac30bbe6f589d4b2c5aa1"
		beforeTheChoice = "048e6f79e0f2e4e51fba66c3c00ba391c9a23f9429ad17568cd127aa95300105"
	)
	for _, choice := range []string{"", config.LocalOnlyWait, "Cloud"} {
		cfg := pinnedRevisionConfig()
		cfg.AI.LocalOnly.WhenUnavailable = choice
		if got := RoutingRevision(cfg); got != beforeLocalOnly {
			t.Fatalf("%q alone: revision = %s, want %s", choice, got, beforeLocalOnly)
		}
		cfg.AI.LocalOnly = config.LocalOnlyConfig{
			Enabled: true, Sources: []string{config.LocalOnlySlack}, Model: "local-model", WhenUnavailable: choice,
		}
		if got := RoutingRevision(cfg); got != beforeTheChoice {
			t.Fatalf("%q: revision = %s, want %s", choice, got, beforeTheChoice)
		}
	}
}

func TestRoutingRevision_ChangesWithLocalOnly(t *testing.T) {
	base := config.LocalOnlyConfig{Enabled: true, Sources: []string{config.LocalOnlySlack}, Model: "local-model"}
	revision := func(c config.LocalOnlyConfig) string {
		cfg := pinnedRevisionConfig()
		cfg.AI.LocalOnly = c
		return RoutingRevision(cfg)
	}
	for name, change := range map[string]func(*config.LocalOnlyConfig){
		"enabled":    func(c *config.LocalOnlyConfig) { c.Enabled = false },
		"sources":    func(c *config.LocalOnlyConfig) { c.Sources = []string{config.LocalOnlySlack, config.LocalOnlyEmail} },
		"model":      func(c *config.LocalOnlyConfig) { c.Model = "other-model" },
		"on_battery": func(c *config.LocalOnlyConfig) { c.OnBattery = true },

		"when_unavailable": func(c *config.LocalOnlyConfig) { c.WhenUnavailable = config.LocalOnlyCloud },
	} {
		t.Run(name, func(t *testing.T) {
			changed := base
			change(&changed)
			if revision(changed) == revision(base) {
				t.Fatalf("ai.local_only.%s omitted from revision", name)
			}
		})
	}
}
