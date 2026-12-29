package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeTestConfig(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

func TestLoad_FullConfig(t *testing.T) {
	yaml := `
active_workspace: my-company
workspaces:
  my-company:
    slack_token: "xoxp-test-token"
ai:
  model: "claude-sonnet-4-6"
  context_budget: 100000
sync:
  workers: 10
  initial_history_days: 60
  poll_interval: 30m
  sync_threads: false
  sync_on_wake: false
watch:
  channels:
    - name: "engineering"
      priority: "high"
  users:
    - name: "alice.smith"
      priority: "high"
`
	path := writeTestConfig(t, yaml)
	cfg, err := Load(path)
	require.NoError(t, err)

	assert.Equal(t, "my-company", cfg.ActiveWorkspace)
	assert.Equal(t, "xoxp-test-token", cfg.Workspaces["my-company"].SlackToken)
	assert.Equal(t, "claude-sonnet-4-6", cfg.AI.Model)
	assert.Equal(t, 100000, cfg.AI.ContextBudget)
	assert.Equal(t, 10, cfg.Sync.Workers)
	assert.Equal(t, 60, cfg.Sync.InitialHistoryDays)
	assert.False(t, cfg.Sync.SyncThreads)
	assert.False(t, cfg.Sync.SyncOnWake)
}

func TestLoad_DefaultValues(t *testing.T) {
	path := writeTestConfig(t, "")
	cfg, err := Load(path)
	require.NoError(t, err)

	assert.Equal(t, "", cfg.AI.Model) // legacy key: no live default since the provider registry
	assert.Equal(t, "", cfg.AI.Models.Light)
	assert.Equal(t, "", cfg.AI.Models.Strong)
	assert.Equal(t, DefaultOllamaURL, cfg.AI.OllamaURL)
	assert.Equal(t, DefaultAIContextBudget, cfg.AI.ContextBudget)
	assert.Equal(t, DefaultAIWorkers, cfg.AI.Workers)
	assert.Equal(t, DefaultSyncWorkers, cfg.Sync.Workers)
	assert.Equal(t, DefaultInitialHistDays, cfg.Sync.InitialHistoryDays)
	assert.Equal(t, DefaultSyncThreads, cfg.Sync.SyncThreads)
	assert.Equal(t, DefaultSyncOnWake, cfg.Sync.SyncOnWake)

	// Catch-up gather caps bound how many window items per area feed one
	// absence-recap compose call.
	assert.Equal(t, CatchupCaps{Digests: 150, Streams: 40, Meetings: 20, Decisions: 40, Inbox: 120, Tracks: 80, Targets: 40}, cfg.Catchup.Caps)
	assert.Equal(t, 120000, cfg.Catchup.MaxPromptChars)

	assert.Equal(t, DefaultTranscriptAudioRetentionDays, cfg.Transcripts.AudioRetentionDays)
}

// An install that never picked a language gets English, not a hardcoded
// non-English default.
func TestLoad_DefaultLanguageIsEnglish(t *testing.T) {
	path := writeTestConfig(t, "")
	cfg, err := Load(path)
	require.NoError(t, err)
	assert.Equal(t, "English", cfg.Digest.Language)
}

func TestLoad_MissingFile(t *testing.T) {
	cfg, err := Load("/nonexistent/path/config.yaml")
	require.NoError(t, err)
	assert.Equal(t, "", cfg.AI.Model) // legacy key: no live default since the provider registry
	assert.Equal(t, "", cfg.AI.Models.Light)
	assert.Equal(t, "", cfg.AI.Models.Strong)
	assert.Equal(t, DefaultOllamaURL, cfg.AI.OllamaURL)
}

func TestLoad_EnvVarOverride(t *testing.T) {
	yaml := `
active_workspace: test-ws
workspaces:
  test-ws:
    slack_token: ""
`
	path := writeTestConfig(t, yaml)

	t.Setenv("WATCHTOWER_SLACK_TOKEN", "xoxp-from-env")

	cfg, err := Load(path)
	require.NoError(t, err)

	assert.Equal(t, "xoxp-from-env", cfg.Workspaces["test-ws"].SlackToken)
}

func TestLoad_StreamsDefaults(t *testing.T) {
	path := writeTestConfig(t, "")
	cfg, err := Load(path)
	require.NoError(t, err)

	assert.Equal(t, DefaultStreamsEnabled, cfg.Streams.Enabled)
	assert.Equal(t, DefaultStreamsIntervalHours, cfg.Streams.IntervalHours)
}

// TestLoad_KnowledgeConnectorsDefaults pins knowledge.connectors.enabled:
// on by default (mechanical, inert until a space is selected), and an
// explicit false is honored.
func TestLoad_KnowledgeConnectorsDefaults(t *testing.T) {
	cfg, err := Load(writeTestConfig(t, ""))
	require.NoError(t, err)
	assert.True(t, DefaultKnowledgeConnectorsEnabled)
	assert.Equal(t, DefaultKnowledgeConnectorsEnabled, cfg.Knowledge.Connectors.Enabled)

	off, err := Load(writeTestConfig(t, "knowledge:\n  connectors:\n    enabled: false\n"))
	require.NoError(t, err)
	assert.False(t, off.Knowledge.Connectors.Enabled)
	assert.True(t, off.Knowledge.Enabled, "the connectors switch leaves knowledge.enabled alone")
}

// TestConfig_ClaudeAIDefaultsAndCSV pins the main chat's claude.ai switches
// (#737, ask #236): unset = connectors on, none disabled; a YAML list and a
// comma-separated string (an env value) both read as the disabled list.
func TestConfig_ClaudeAIDefaultsAndCSV(t *testing.T) {
	cfg, err := Load(writeTestConfig(t, ""))
	require.NoError(t, err)
	assert.True(t, cfg.AI.ClaudeAI.Connectors)
	assert.Empty(t, cfg.AI.ClaudeAI.DisabledConnectors)

	set, err := Load(writeTestConfig(t, "ai:\n  claude_ai:\n    connectors: false\n"+
		"    disabled_connectors:\n      - Connector A\n      - Connector B\n"))
	require.NoError(t, err)
	assert.False(t, set.AI.ClaudeAI.Connectors)
	assert.Equal(t, []string{"Connector A", "Connector B"}, set.AI.ClaudeAI.DisabledConnectors)

	csv, err := Load(writeTestConfig(t, "ai:\n  claude_ai:\n    disabled_connectors: \"Connector A,Connector B\"\n"))
	require.NoError(t, err)
	assert.True(t, csv.AI.ClaudeAI.Connectors)
	assert.Equal(t, []string{"Connector A", "Connector B"}, csv.AI.ClaudeAI.DisabledConnectors)
}

// TestLoad_ReactionCommandsDefaults pins the owner's 2026-09-26 call through
// the real load path: a config with no reaction_commands block enables the
// feature and polls every cycle (interval 0 = no throttle).
func TestLoad_ReactionCommandsDefaults(t *testing.T) {
	path := writeTestConfig(t, "")
	cfg, err := Load(path)
	require.NoError(t, err)

	assert.True(t, cfg.ReactionCommands.Enabled, "absent block = on")
	assert.Equal(t, 0, cfg.ReactionCommands.IntervalHours, "absent interval = every cycle")
}

// TestLoad_CalendarAndGmailDefaults pins the owner's 2026-10-14 call (#757):
// a config with no calendar/gmail block syncs both (the per-account
// google_accounts flags still decide which accounts), and an explicit false
// is honored.
func TestLoad_CalendarAndGmailDefaults(t *testing.T) {
	cfg, err := Load(writeTestConfig(t, ""))
	require.NoError(t, err)
	assert.True(t, cfg.Calendar.Enabled, "absent calendar.enabled = on")
	assert.True(t, cfg.Gmail.Enabled, "absent gmail.enabled = on")

	off, err := Load(writeTestConfig(t, "calendar:\n  enabled: false\ngmail:\n  enabled: false\n"))
	require.NoError(t, err)
	assert.False(t, off.Calendar.Enabled)
	assert.False(t, off.Gmail.Enabled)
}

// TestConfig_LeftoverAutomationsKeysLoad pins that the retired automations
// switch (board #671) and daily cap (D25, ask #294) do not break loading
// when a config still carries them.
func TestConfig_LeftoverAutomationsKeysLoad(t *testing.T) {
	_, err := Load(writeTestConfig(t, "automations:\n  enabled: false\n  daily_budget_tokens: 5000\n"))
	require.NoError(t, err)
}

func TestConfig_PlanUsageDefaults(t *testing.T) {
	cfg, err := Load(writeTestConfig(t, ""))
	require.NoError(t, err)
	assert.True(t, cfg.PlanUsage.Enabled, "absent block = on")
	off, err := Load(writeTestConfig(t, "plan_usage:\n  enabled: false\n"))
	require.NoError(t, err)
	assert.False(t, off.PlanUsage.Enabled)
}

func TestConfig_MacLoadDefaults(t *testing.T) {
	cfg, err := Load(writeTestConfig(t, ""))
	require.NoError(t, err)
	assert.True(t, cfg.MacLoad.Enabled, "absent block = on")
	off, err := Load(writeTestConfig(t, "mac_load:\n  enabled: false\n"))
	require.NoError(t, err)
	assert.False(t, off.MacLoad.Enabled)
	on, err := Load(writeTestConfig(t, "mac_load:\n  enabled: true\n"))
	require.NoError(t, err)
	assert.True(t, on.MacLoad.Enabled)
}

func TestLocalOnly_Defaults(t *testing.T) {
	cfg, err := Load(writeTestConfig(t, ""))
	require.NoError(t, err)
	assert.Equal(t, LocalOnlyConfig{}, cfg.AI.LocalOnly)
}

func TestLocalOnly_LoadsEveryField(t *testing.T) {
	cfg, err := Load(writeTestConfig(t,
		"ai:\n  local_only:\n    enabled: true\n    sources: [slack, meetings]\n    model: local-model\n    on_battery: true\n"))
	require.NoError(t, err)
	assert.Equal(t, LocalOnlyConfig{
		Enabled: true, Sources: []string{LocalOnlySlack, LocalOnlyMeetings}, Model: "local-model", OnBattery: true,
	}, cfg.AI.LocalOnly)
}

// Only the exact word sends; anything else waits and is no error.
func TestLocalOnly_WhenUnavailable(t *testing.T) {
	for value, sends := range map[string]bool{
		"": false, "wait": false, "cloud": true, `"cloud"`: true, "Cloud": false, `" cloud"`: false,
		"yes": false, "true": false, "1": false, "[cloud]": false, "[]": false, "{cloud: true}": false,
	} {
		t.Run(value, func(t *testing.T) {
			body := "ai:\n  local_only:\n    enabled: true\n    model: local-model\n    sources: [slack]\n"
			cfg, err := Load(writeTestConfig(t, body+"    when_unavailable: "+value+"\n"))
			require.NoError(t, err)
			assert.Equal(t, sends, cfg.AI.LocalOnly.SendsWhenUnavailable())
			assert.True(t, cfg.AI.LocalOnly.Covers(LocalOnlySlack))
		})
	}
	assert.False(t, LocalOnlyConfig{}.SendsWhenUnavailable(), "absent")
}

func TestLocalOnly_CoversNeedsTheSwitch(t *testing.T) {
	c := LocalOnlyConfig{Sources: []string{LocalOnlySlack}, Model: "local-model"}
	assert.False(t, c.Covers(LocalOnlySlack), "ticked, but the switch is off")
	c.Enabled = true
	assert.True(t, c.Covers(LocalOnlySlack))
	assert.False(t, c.Covers(LocalOnlyEmail), "not ticked")
}

// An invalid value fails the load, so nothing runs on a guess about what may
// leave the Mac.
func TestLoad_InvalidLocalOnlyFails(t *testing.T) {
	_, err := Load(writeTestConfig(t, "ai:\n  local_only:\n    sources: [jira]\n"))
	var invalid *InvalidValueError
	require.ErrorAs(t, err, &invalid)
}

func TestLoad_LocalOnlyIgnoresTheEnvironment(t *testing.T) {
	// Every key is in the file: viper overrides only the keys it knows.
	path := writeTestConfig(t,
		"ai:\n  local_only:\n    enabled: true\n    sources: [slack]\n    model: local-model\n    on_battery: false\n")
	for env, value := range map[string]string{
		"WATCHTOWER_AI_LOCAL_ONLY_ENABLED":    "false",
		"WATCHTOWER_AI_LOCAL_ONLY_SOURCES":    "email",
		"WATCHTOWER_AI_LOCAL_ONLY_MODEL":      "other-model",
		"WATCHTOWER_AI_LOCAL_ONLY_ON_BATTERY": "true",
		"WATCHTOWER_AI_LOCAL_ONLY":            "x",
		"WATCHTOWER_AI":                       "x",
	} {
		t.Run(env, func(t *testing.T) {
			t.Setenv(env, value)
			cfg, err := Load(path)
			require.NoError(t, err)
			assert.Equal(t, LocalOnlyConfig{
				Enabled: true, Sources: []string{LocalOnlySlack}, Model: "local-model",
			}, cfg.AI.LocalOnly)
		})
	}
}

func TestLoad_TheChoiceIgnoresTheEnvironment(t *testing.T) {
	const on = "ai:\n  local_only:\n    enabled: true\n    sources: [slack]\n    model: local-model\n"
	for name, body := range map[string]string{"absent": on, "wait": on + "    when_unavailable: wait\n"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("WATCHTOWER_AI_LOCAL_ONLY_WHEN_UNAVAILABLE", "cloud")
			cfg, err := Load(writeTestConfig(t, body))
			require.NoError(t, err)
			assert.False(t, cfg.AI.LocalOnly.SendsWhenUnavailable())
		})
	}
	t.Setenv("WATCHTOWER_AI_LOCAL_ONLY_WHEN_UNAVAILABLE", "wait")
	cfg, err := Load(writeTestConfig(t, on+"    when_unavailable: cloud\n"))
	require.NoError(t, err)
	assert.True(t, cfg.AI.LocalOnly.SendsWhenUnavailable())
}

func TestLoad_AmbiguousLocalOnlyIsRefused(t *testing.T) {
	const on = "ai:\n  local_only:\n    enabled: true\n    sources: [slack]\n    model: local-model\n"
	for name, tc := range map[string]struct{ body, key string }{
		"key":           {on + "    Enabled: false\n", "ai.local_only.enabled"},
		"section":       {on + "  Local_Only:\n    enabled: false\n", "ai.local_only"},
		"ai section":    {on + "AI:\n  local_only:\n    enabled: false\n", "ai"},
		"no exact case": {"ai:\n  local_only:\n    Model: a\n    MODEL: b\n", "ai.local_only.model"},

		"second ai, section in the first":  {on + "AI:\n  workers: 2\n", "ai"},
		"second ai, section in the second": {"AI:\n  provider: claude\n" + on, "ai"},

		"dotted section beside the nested one":  {on + "ai.local_only:\n  enabled: false\n", "ai.local_only"},
		"dotted root key beside the nested one": {on + "AI.Local_Only.Enabled: false\n", "AI.Local_Only.Enabled"},
		"dotted ai key beside the nested one":   {on + "  Local_Only.enabled: false\n", "ai.Local_Only.enabled"},
		"dotted root key alone":                 {"ai.local_only.enabled: true\n", "ai.local_only.enabled"},
		"dotted ai key alone":                   {"ai:\n  local_only.enabled: true\n", "ai.local_only.enabled"},

		"key beside a non-string key":     {on + "    1: x\n    Enabled: false\n", "ai.local_only.enabled"},
		"section beside a non-string key": {on + "  1: x\n  Local_Only:\n    enabled: false\n", "ai.local_only"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Load(writeTestConfig(t, tc.body))
			var invalid *InvalidValueError
			require.ErrorAs(t, err, &invalid)
			assert.Contains(t, err.Error(), `"`+tc.key+`"`)
			assert.Contains(t, err.Error(), "write it once")
		})
	}
}

func TestLoad_UnambiguousLocalOnlyLoads(t *testing.T) {
	cfg, err := Load(writeTestConfig(t, "AI:\n  Local_Only:\n    Enabled: true\n    Model: local-model\n"))
	require.NoError(t, err, "one spelling, whatever its case")
	assert.True(t, cfg.AI.LocalOnly.Enabled)

	cfg, err = Load(writeTestConfig(t, "AI:\n  provider: claude\nai:\n  workers: 2\n"))
	require.NoError(t, err, "two ai sections without local_only load as before the setting")
	assert.Equal(t, LocalOnlyConfig{}, cfg.AI.LocalOnly)
}

func TestValidate_Valid(t *testing.T) {
	cfg := &Config{
		ActiveWorkspace: "test",
		Workspaces: map[string]*WorkspaceConfig{
			"test": {SlackToken: "xoxp-token"},
		},
	}
	assert.NoError(t, cfg.Validate())
}

func TestValidate_MissingActiveWorkspace(t *testing.T) {
	cfg := &Config{}
	err := cfg.Validate()
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "active_workspace is required")
}

func TestValidate_MissingWorkspaceEntry(t *testing.T) {
	cfg := &Config{
		ActiveWorkspace: "nonexistent",
		Workspaces:      map[string]*WorkspaceConfig{},
	}
	err := cfg.Validate()
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "not found")
}

func TestValidate_MissingSlackToken(t *testing.T) {
	cfg := &Config{
		ActiveWorkspace: "test",
		Workspaces: map[string]*WorkspaceConfig{
			"test": {SlackToken: ""},
		},
	}
	err := cfg.Validate()
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "slack_token is required")
}

func TestGetActiveWorkspace(t *testing.T) {
	cfg := &Config{
		ActiveWorkspace: "prod",
		Workspaces: map[string]*WorkspaceConfig{
			"prod": {SlackToken: "xoxp-prod"},
		},
	}
	ws, err := cfg.GetActiveWorkspace()
	require.NoError(t, err)
	assert.Equal(t, "xoxp-prod", ws.SlackToken)
}

func TestGetActiveWorkspace_NoActive(t *testing.T) {
	cfg := &Config{}
	_, err := cfg.GetActiveWorkspace()
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "no active workspace")
}

// TestGetActiveWorkspace_CaseInsensitiveLookup pins the fallback lookup: an
// exact-case match is preferred, but a lowercased match resolves too — the
// shape viper's Unmarshal always produces for a mixed-case workspaces key
// (insensitiviseMap lowercases nested map keys on read, unconditionally).
func TestGetActiveWorkspace_CaseInsensitiveLookup(t *testing.T) {
	cfg := &Config{
		ActiveWorkspace: "MyTeam",
		Workspaces: map[string]*WorkspaceConfig{
			"myteam": {SlackToken: "xoxp-lowercased"},
		},
	}
	ws, err := cfg.GetActiveWorkspace()
	require.NoError(t, err)
	assert.Equal(t, "xoxp-lowercased", ws.SlackToken)

	// Exact case still wins when both keys happen to exist.
	cfg.Workspaces["MyTeam"] = &WorkspaceConfig{SlackToken: "xoxp-exact"}
	ws, err = cfg.GetActiveWorkspace()
	require.NoError(t, err)
	assert.Equal(t, "xoxp-exact", ws.SlackToken)
}

// TestGetActiveWorkspace_CaseInsensitiveLookup_EndToEnd goes through the
// real Load() path (not a hand-built Config) for a mixed-case
// active_workspace/workspaces pair: viper lowercases the nested workspaces
// key on read regardless of any prior write, so before the fallback this
// case failed with "workspace not found" even on a config file MigrateFeature
// Gates never touched. WorkspaceDir must still use ActiveWorkspace's
// original casing — the lookup fallback must not leak into it.
func TestGetActiveWorkspace_CaseInsensitiveLookup_EndToEnd(t *testing.T) {
	path := writeTestConfig(t, "active_workspace: MyTeam\n"+
		"workspaces:\n"+
		"  MyTeam:\n"+
		"    slack_token: xoxb-test\n")

	cfg, err := Load(path)
	require.NoError(t, err)

	ws, err := cfg.GetActiveWorkspace()
	require.NoError(t, err)
	assert.Equal(t, "xoxb-test", ws.SlackToken)

	assert.True(t, strings.HasSuffix(cfg.WorkspaceDir(), "/MyTeam"),
		"WorkspaceDir must keep ActiveWorkspace's original casing, not the lowercased lookup key")
}

func TestDBPath(t *testing.T) {
	cfg := &Config{ActiveWorkspace: "my-company"}
	path := cfg.DBPath()
	assert.Contains(t, path, filepath.Join(".local", "share", "watchtower", "my-company", "watchtower.db"))
}

func TestLoad_PartialConfig(t *testing.T) {
	yaml := `
active_workspace: test
workspaces:
  test:
    slack_token: "xoxp-partial"
`
	path := writeTestConfig(t, yaml)
	cfg, err := Load(path)
	require.NoError(t, err)

	assert.Equal(t, "test", cfg.ActiveWorkspace)
	assert.Equal(t, "xoxp-partial", cfg.Workspaces["test"].SlackToken)

	// Unspecified values should use defaults
	assert.Equal(t, "", cfg.AI.Model) // legacy key: no live default since the provider registry
	assert.Equal(t, "", cfg.AI.Models.Light)
	assert.Equal(t, "", cfg.AI.Models.Strong)
	assert.Equal(t, DefaultOllamaURL, cfg.AI.OllamaURL)
	assert.Equal(t, DefaultSyncWorkers, cfg.Sync.Workers)
	assert.Equal(t, DefaultSyncThreads, cfg.Sync.SyncThreads)
}

func TestLoad_EnvVarOverride_AIModel(t *testing.T) {
	path := writeTestConfig(t, "")

	t.Setenv("WATCHTOWER_AI_MODEL", "claude-opus-4-6")

	cfg, err := Load(path)
	require.NoError(t, err)
	assert.Equal(t, "claude-opus-4-6", cfg.AI.Model)
}

func TestLoad_EnvVarOverride_AIWorkers(t *testing.T) {
	path := writeTestConfig(t, "")

	t.Setenv("WATCHTOWER_AI_WORKERS", "12")

	cfg, err := Load(path)
	require.NoError(t, err)
	assert.Equal(t, 12, cfg.AI.Workers)
}

func TestLoad_BackwardCompat_DigestWorkersToAIWorkers(t *testing.T) {
	yaml := `
digest:
  workers: 8
`
	path := writeTestConfig(t, yaml)
	cfg, err := Load(path)
	require.NoError(t, err)
	assert.Equal(t, 8, cfg.AI.Workers, "digest.workers should migrate to ai.workers")
}

func TestLoad_AIWorkersOverridesDigestWorkers(t *testing.T) {
	yaml := `
ai:
  workers: 10
digest:
  workers: 8
`
	path := writeTestConfig(t, yaml)
	cfg, err := Load(path)
	require.NoError(t, err)
	assert.Equal(t, 10, cfg.AI.Workers, "explicit ai.workers should take precedence")
}

func TestLoad_EnvVarOverride_Workers(t *testing.T) {
	path := writeTestConfig(t, "")

	t.Setenv("WATCHTOWER_SYNC_WORKERS", "20")

	cfg, err := Load(path)
	require.NoError(t, err)
	assert.Equal(t, 20, cfg.Sync.Workers)
}

func TestValidate_NilWorkspaces(t *testing.T) {
	cfg := &Config{
		ActiveWorkspace: "test",
		Workspaces:      nil,
	}
	err := cfg.Validate()
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "not found")
}

func TestDayPlanConfig_Defaults(t *testing.T) {
	path := writeTestConfig(t, "")
	cfg, err := Load(path)
	require.NoError(t, err)

	assert.Equal(t, DefaultDayPlanEnabled, cfg.DayPlan.Enabled)
	assert.Equal(t, DefaultDayPlanWorkingHoursStart, cfg.DayPlan.WorkingHoursStart)
	assert.Equal(t, DefaultDayPlanWorkingHoursEnd, cfg.DayPlan.WorkingHoursEnd)
	assert.Equal(t, DefaultDayPlanMaxTimeblocks, cfg.DayPlan.MaxTimeblocks)
	assert.Equal(t, DefaultDayPlanMinBacklog, cfg.DayPlan.MinBacklog)
	assert.Equal(t, DefaultDayPlanMaxBacklog, cfg.DayPlan.MaxBacklog)
}

func TestDayPlanConfig_FromYAML(t *testing.T) {
	yaml := `
day_plan:
  enabled: false
  hour: 7
  working_hours_start: "08:00"
  working_hours_end: "18:00"
  max_timeblocks: 5
  min_backlog: 2
  max_backlog: 10
`
	path := writeTestConfig(t, yaml)
	cfg, err := Load(path)
	require.NoError(t, err)

	assert.False(t, cfg.DayPlan.Enabled)
	assert.Equal(t, "08:00", cfg.DayPlan.WorkingHoursStart)
	assert.Equal(t, "18:00", cfg.DayPlan.WorkingHoursEnd)
	assert.Equal(t, 5, cfg.DayPlan.MaxTimeblocks)
	assert.Equal(t, 2, cfg.DayPlan.MinBacklog)
	assert.Equal(t, 10, cfg.DayPlan.MaxBacklog)
}

func TestMemoryConfig_Defaults(t *testing.T) {
	path := writeTestConfig(t, "")
	cfg, err := Load(path)
	require.NoError(t, err)

	assert.False(t, cfg.Memory.Enabled, "memory is off by default until the feature settles")
	assert.Equal(t, 2000, cfg.Memory.MaxChunkMessages)
	assert.Equal(t, 20, cfg.Memory.SeedMinMessages)
	assert.Equal(t, 5, cfg.Memory.MaxEpisodesPerWindow)
	assert.Equal(t, 200, cfg.Memory.MaxWindowMessages)

	// Phase-3 semantic tier: dark by default, with the documented caps.
	assert.False(t, cfg.Memory.Semantic.Enabled, "semantic tier off by default")
	assert.Equal(t, 10, cfg.Memory.Semantic.RewriteMaxEntities)
	assert.Equal(t, 20, cfg.Memory.Semantic.BeliefsMax)
	assert.Equal(t, 20, cfg.Memory.Semantic.DedupeMaxMerges)
	assert.Equal(t, 45, cfg.Memory.Semantic.EvictAfterDays)
	assert.Equal(t, 50, cfg.Memory.Semantic.EvictMax)
	assert.Equal(t, 5, cfg.Memory.Semantic.ConceptMinEpisodes)
	assert.Equal(t, 10, cfg.Memory.Semantic.ConceptMaxCreate)
	assert.Equal(t, 200000, cfg.Memory.Semantic.OutputBudget)

	// Phase-4 surfaces: dark by default, independently gated.
	assert.False(t, cfg.Memory.Surfaces.Chat, "chat surface off by default")
	assert.False(t, cfg.Memory.Surfaces.Briefing, "briefing surface off by default")
	assert.False(t, cfg.Memory.Surfaces.Reflection, "reflection surface off by default")

	// Memory sources: dark by default, independently gated.
	assert.False(t, cfg.Memory.Sources.Gmail, "gmail source off by default")

	// Phase-5 slice-2 sources: dark by default, independently gated.
	assert.False(t, cfg.Memory.Sources.Calendar, "calendar source off by default")
	assert.False(t, cfg.Memory.Sources.Chats, "chats source off by default")

	// Phase-5 slice-3 renders: dark by default.
	assert.False(t, cfg.Memory.Renders.DigestCompare, "digest_compare render off by default")

	// Phase-5 slice-4 gates: dark by default, independently gated.
	assert.False(t, cfg.Memory.Sources.Operational, "operational source off by default")
	assert.False(t, cfg.Memory.Surfaces.DayPlan, "day_plan surface off by default")
	assert.False(t, cfg.Memory.Surfaces.MeetingPrep, "meeting_prep surface off by default")
	assert.False(t, cfg.Memory.Semantic.Preferences, "preferences semantic gate off by default")

	// Slice B dark retrieval-compare: dark by default, independently gated.
	assert.False(t, cfg.Memory.Retrieve.RecallCompare, "recall_compare off by default")
	assert.False(t, cfg.Memory.Retrieve.BriefingCompare, "briefing_compare off by default")
	assert.False(t, cfg.Memory.Retrieve.MeetingPrepCompare, "meeting_prep_compare off by default")
}

func TestMemorySlice4Config_FromYAML(t *testing.T) {
	yaml := `
memory:
  sources:
    operational: true
  surfaces:
    day_plan: true
    meeting_prep: true
  semantic:
    preferences: true
`
	path := writeTestConfig(t, yaml)
	cfg, err := Load(path)
	require.NoError(t, err)

	assert.True(t, cfg.Memory.Sources.Operational)
	assert.True(t, cfg.Memory.Surfaces.DayPlan)
	assert.True(t, cfg.Memory.Surfaces.MeetingPrep)
	assert.True(t, cfg.Memory.Semantic.Preferences)
}

func TestMemorySourcesConfig_FromYAML(t *testing.T) {
	yaml := `
memory:
  sources:
    gmail: true
    calendar: true
    chats: true
`
	path := writeTestConfig(t, yaml)
	cfg, err := Load(path)
	require.NoError(t, err)

	assert.True(t, cfg.Memory.Sources.Gmail)
	assert.True(t, cfg.Memory.Sources.Calendar)
	assert.True(t, cfg.Memory.Sources.Chats)
}

func TestMemorySurfacesConfig_FromYAML(t *testing.T) {
	yaml := `
memory:
  surfaces:
    chat: true
    briefing: true
    reflection: true
`
	path := writeTestConfig(t, yaml)
	cfg, err := Load(path)
	require.NoError(t, err)

	assert.True(t, cfg.Memory.Surfaces.Chat)
	assert.True(t, cfg.Memory.Surfaces.Briefing)
	assert.True(t, cfg.Memory.Surfaces.Reflection)
}

func TestMemoryRendersConfig_FromYAML(t *testing.T) {
	yaml := `
memory:
  renders:
    digest_compare: true
`
	path := writeTestConfig(t, yaml)
	cfg, err := Load(path)
	require.NoError(t, err)

	assert.True(t, cfg.Memory.Renders.DigestCompare)
}

func TestMemoryRetrieveConfig_FromYAML(t *testing.T) {
	yaml := `
memory:
  retrieve:
    recall_compare: true
    briefing_compare: true
    meeting_prep_compare: true
`
	path := writeTestConfig(t, yaml)
	cfg, err := Load(path)
	require.NoError(t, err)

	assert.True(t, cfg.Memory.Retrieve.RecallCompare)
	assert.True(t, cfg.Memory.Retrieve.BriefingCompare)
	assert.True(t, cfg.Memory.Retrieve.MeetingPrepCompare)
}

func TestMemoryConfig_FromYAML(t *testing.T) {
	yaml := `
memory:
  enabled: true
  max_chunk_messages: 500
  seed_min_messages: 3
  max_episodes_per_window: 2
  max_window_messages: 50
  semantic:
    enabled: true
    rewrite_max_entities: 3
    beliefs_max: 4
    dedupe_max_merges: 5
    evict_after_days: 30
    evict_max: 7
    concept_min_episodes: 2
    concept_max_create: 6
    output_budget: 12345
`
	path := writeTestConfig(t, yaml)
	cfg, err := Load(path)
	require.NoError(t, err)

	assert.True(t, cfg.Memory.Enabled)
	assert.Equal(t, 500, cfg.Memory.MaxChunkMessages)
	assert.Equal(t, 3, cfg.Memory.SeedMinMessages)
	assert.Equal(t, 2, cfg.Memory.MaxEpisodesPerWindow)
	assert.Equal(t, 50, cfg.Memory.MaxWindowMessages)

	assert.True(t, cfg.Memory.Semantic.Enabled)
	assert.Equal(t, 3, cfg.Memory.Semantic.RewriteMaxEntities)
	assert.Equal(t, 4, cfg.Memory.Semantic.BeliefsMax)
	assert.Equal(t, 5, cfg.Memory.Semantic.DedupeMaxMerges)
	assert.Equal(t, 30, cfg.Memory.Semantic.EvictAfterDays)
	assert.Equal(t, 7, cfg.Memory.Semantic.EvictMax)
	assert.Equal(t, 2, cfg.Memory.Semantic.ConceptMinEpisodes)
	assert.Equal(t, 6, cfg.Memory.Semantic.ConceptMaxCreate)
	assert.Equal(t, 12345, cfg.Memory.Semantic.OutputBudget)
}

func TestTargetsConfigDefaults(t *testing.T) {
	path := writeTestConfig(t, "")
	cfg, err := Load(path)
	require.NoError(t, err)

	assert.True(t, cfg.Targets.Extract.Enabled)
	assert.Equal(t, DefaultTargetsExtractTimeoutSeconds, cfg.Targets.Extract.TimeoutSeconds)
	assert.Equal(t, DefaultTargetsResolverMCPTimeoutSeconds, cfg.Targets.Resolver.MCPTimeoutSeconds)
	assert.Equal(t, DefaultTargetsResolverActiveSnapshotLimit, cfg.Targets.Resolver.ActiveSnapshotLimit)
}

func TestTargetsConfigOverride(t *testing.T) {
	yaml := `
targets:
  extract:
    enabled: true
    timeout_seconds: 60
  resolver:
    mcp_timeout_seconds: 20
    active_snapshot_limit: 50
`
	path := writeTestConfig(t, yaml)
	cfg, err := Load(path)
	require.NoError(t, err)

	assert.True(t, cfg.Targets.Extract.Enabled)
	assert.Equal(t, 60, cfg.Targets.Extract.TimeoutSeconds)
	assert.Equal(t, 20, cfg.Targets.Resolver.MCPTimeoutSeconds)
	assert.Equal(t, 50, cfg.Targets.Resolver.ActiveSnapshotLimit)
}

// TestTargetsConfigRetiredKeysStillLoad pins that a config.yaml still
// carrying the retired, never-read targets keys (max_per_call, model,
// resolver slack_enabled/jira_enabled) loads without error and leaves the
// live keys intact.
func TestTargetsConfigRetiredKeysStillLoad(t *testing.T) {
	yaml := `
targets:
  extract:
    enabled: false
    max_per_call: 5
    model: "claude-haiku-4-5"
  resolver:
    slack_enabled: false
    jira_enabled: false
    mcp_timeout_seconds: 20
`
	path := writeTestConfig(t, yaml)
	cfg, err := Load(path)
	require.NoError(t, err)

	assert.False(t, cfg.Targets.Extract.Enabled)
	assert.Equal(t, 20, cfg.Targets.Resolver.MCPTimeoutSeconds)
}

// TestRetiredNoReaderKeysStillLoad pins that a config.yaml still carrying
// the retired digest/inbox/tracks/jira keys loads and leaves its live
// siblings intact.
func TestRetiredNoReaderKeysStillLoad(t *testing.T) {
	yaml := `
digest:
  min_messages: 4
  action_items_interval: 30m
  tracks_interval: 2h
inbox:
  max_items_per_run: 10
  initial_lookback_days: 3
tracks:
  enabled: false
  min_messages: 9
jira:
  enabled: true
  selected_boards: [1, 2]
`
	path := writeTestConfig(t, yaml)
	cfg, err := Load(path)
	require.NoError(t, err)

	assert.Equal(t, 4, cfg.Digest.MinMessages)
	assert.Equal(t, 3, cfg.Inbox.InitialLookbackDays)
	assert.False(t, cfg.Tracks.Enabled)
	assert.True(t, cfg.Jira.Enabled)
}

func TestTargetsConfigDisabled(t *testing.T) {
	yaml := `
targets:
  extract:
    enabled: false
`
	path := writeTestConfig(t, yaml)
	cfg, err := Load(path)
	require.NoError(t, err)

	assert.False(t, cfg.Targets.Extract.Enabled)
}

func TestLoad_MultipleWorkspaces(t *testing.T) {
	yaml := `
active_workspace: prod
workspaces:
  prod:
    slack_token: "xoxp-prod"
  staging:
    slack_token: "xoxp-staging"
`
	path := writeTestConfig(t, yaml)
	cfg, err := Load(path)
	require.NoError(t, err)

	assert.Equal(t, "prod", cfg.ActiveWorkspace)
	assert.Len(t, cfg.Workspaces, 2)
	assert.Equal(t, "xoxp-prod", cfg.Workspaces["prod"].SlackToken)
	assert.Equal(t, "xoxp-staging", cfg.Workspaces["staging"].SlackToken)

	ws, err := cfg.GetActiveWorkspace()
	require.NoError(t, err)
	assert.Equal(t, "xoxp-prod", ws.SlackToken)
}

// TestConfigRecordingsDir freezes the cross-language contract with the Swift
// MeetingRecorderCenter.recordingsDirectory(): an explicit transcripts.recordings_dir
// wins verbatim, otherwise the default resolves under the same
// Library/Application Support/Watchtower/recordings location the Desktop recorder
// writes into (so the daemon orphan cleanup scans the right directory).
func TestConfigRecordingsDir(t *testing.T) {
	t.Run("override used verbatim", func(t *testing.T) {
		cfg := &Config{}
		cfg.Transcripts.RecordingsDir = "/custom/recordings/path"
		assert.Equal(t, "/custom/recordings/path", cfg.RecordingsDir())
	})

	t.Run("default under Application Support", func(t *testing.T) {
		cfg := &Config{}
		got := cfg.RecordingsDir()
		require.NotEmpty(t, got, "default recordings dir must resolve when a home directory exists")
		// The Swift recorder runs only on macOS; off darwin the default
		// follows AppSupportDir (<data root>/.support).
		suffix := filepath.Join("Library", "Application Support", "Watchtower", "recordings")
		if runtime.GOOS != "darwin" {
			suffix = filepath.Join(".local", "share", "watchtower", ".support", "recordings")
		}
		assert.True(t, strings.HasSuffix(got, suffix),
			"default must match the Swift MeetingRecorderCenter path, got %q", got)
	})
}

// TestAppSupportDir: the Desktop's Application Support folder, the parent of
// the default recordings folder (BACKUP-01 excludes it from Time Machine).
func TestAppSupportDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	got, err := AppSupportDir()
	require.NoError(t, err)
	root, err := DataRoot()
	require.NoError(t, err)
	assert.Equal(t, appSupportDirFor(runtime.GOOS, home, root), got)
	if runtime.GOOS == "darwin" {
		assert.Equal(t, filepath.Join(home, "Library", "Application Support", "Watchtower"), got)
	}
	assert.Equal(t, filepath.Join(got, "recordings"), (&Config{}).RecordingsDir())
}

// Off darwin the support folder lives under the data root, never in a
// macOS-shaped Library path; darwin is unchanged.
func TestAppSupportDirOffDarwinIsUnderDataRoot(t *testing.T) {
	home, root := "/home/u", "/home/u/.local/share/watchtower"
	for _, goos := range []string{"linux", "freebsd"} {
		got := appSupportDirFor(goos, home, root)
		assert.Equal(t, filepath.Join(root, ".support"), got, goos)
		assert.NotContains(t, got, filepath.Join("Library", "Application Support"), goos)
	}
	assert.Equal(t, filepath.Join(home, "Library", "Application Support", "Watchtower"),
		appSupportDirFor("darwin", home, root))
}

// Without a home folder there is no support folder: never a relative or
// temp path.
func TestAppSupportDirWithoutHomeIsAnError(t *testing.T) {
	t.Setenv("HOME", "")
	got, err := AppSupportDir()
	require.Error(t, err)
	assert.Empty(t, got)
	assert.Empty(t, (&Config{}).RecordingsDir())
}

func TestFeatureGateDefaults(t *testing.T) {
	cfg, err := Load(filepath.Join(t.TempDir(), "absent.yaml"))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if !cfg.Tracks.Enabled {
		t.Error("tracks.enabled should default true")
	}
	if !cfg.People.Enabled {
		t.Error("people.enabled should default true")
	}
	if !cfg.Targets.NextStep.Enabled {
		t.Error("targets.next_step.enabled should default true")
	}
}

func TestConfig_DefaultAgentReadsTheRawValue(t *testing.T) {
	for _, tc := range []struct {
		name, yaml string
		raw        string
	}{
		{"absent key defaults to claude", "", "claude"},
		{"claude", "workbench:\n  default_agent: claude\n", "claude"},
		{"codex", "workbench:\n  default_agent: codex\n", "codex"},
		{"empty", "workbench:\n  default_agent: \"\"\n", ""},
		{"unknown agent", "workbench:\n  default_agent: gemini\n", "gemini"},
		{"wrong case", "workbench:\n  default_agent: Codex\n", "Codex"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := Load(writeTestConfig(t, tc.yaml))
			require.NoError(t, err)
			assert.Equal(t, tc.raw, cfg.Workbench.DefaultAgent)
		})
	}
}

func TestLoad_LinearDefaults(t *testing.T) {
	cfg, err := Load(writeTestConfig(t, ""))
	require.NoError(t, err)
	assert.False(t, cfg.Linear.Enabled)
	assert.Equal(t, 15, cfg.Linear.SyncIntervalMins)
	assert.Equal(t, 90, cfg.Linear.BackfillDays)
}

func TestConfig_BackfillAndCalendarDefaults(t *testing.T) {
	cfg, err := Load(writeTestConfig(t, "active_workspace: acme\n"))
	require.NoError(t, err)
	assert.Equal(t, 30, cfg.Sync.BackfillDays)
	assert.Equal(t, 30, cfg.Calendar.HistoryDays)
}

func TestConfig_BackfillZeroIsKept(t *testing.T) {
	cfg, err := Load(writeTestConfig(t, "active_workspace: acme\nsync:\n  backfill_days: 0\n"))
	require.NoError(t, err)
	assert.Equal(t, 0, cfg.Sync.BackfillDays, "0 turns new backfills off, never re-defaulted")
}

// privacy.purge_revoked_data is tri-state (#601): absent stays nil so the
// default decides; true and false are kept as set.
func TestLoad_PurgeRevokedDataTriState(t *testing.T) {
	cfg, err := Load(writeTestConfig(t, "active_workspace: acme\n"))
	require.NoError(t, err)
	assert.Nil(t, cfg.Privacy.PurgeRevokedData, "absent key must stay nil")

	for _, v := range []bool{true, false} {
		yaml := "active_workspace: acme\nprivacy:\n  purge_revoked_data: " + map[bool]string{true: "true", false: "false"}[v] + "\n"
		cfg, err := Load(writeTestConfig(t, yaml))
		require.NoError(t, err)
		require.NotNil(t, cfg.Privacy.PurgeRevokedData)
		assert.Equal(t, v, *cfg.Privacy.PurgeRevokedData)
	}
}
