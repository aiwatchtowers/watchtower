package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aiconsent"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/harness/localserver"
	"watchtower/internal/localonly"
	"watchtower/internal/policy"
	"watchtower/internal/policy/policytest"
)

// aiLocalFixture is a workspace with a config file holding ai (YAML under
// "ai:") and an empty database, on mains power and without a policy.
func aiLocalFixture(t *testing.T, ai string) (*db.DB, string) {
	t.Helper()
	policytest.Set(t, nil)
	clearAgentMarkers(t)
	t.Setenv("HOME", t.TempDir())
	oldConfig, oldDeps := flagConfig, aiLocalDeps
	oldNow, oldLook, oldTest := aiLocalNow, aiLocalLookLimit, aiLocalTestLimit
	t.Cleanup(func() { aiLocalNow, aiLocalLookLimit, aiLocalTestLimit = oldNow, oldLook, oldTest })
	t.Cleanup(func() { flagConfig, aiLocalDeps = oldConfig, oldDeps })
	aiLocalDeps = localonly.Deps{OnBattery: func() (bool, error) { return false, nil }}
	flagConfig = filepath.Join(t.TempDir(), "config.yaml")
	writeAILocalConfig(t, ai)
	cfg := &config.Config{ActiveWorkspace: "acme"}
	require.NoError(t, os.MkdirAll(cfg.WorkspaceDir(), 0o700))
	d, err := db.Open(cfg.DBPath())
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	return d, flagConfig
}

func writeAILocalConfig(t *testing.T, ai string) {
	t.Helper()
	body := fmt.Sprintf("active_workspace: acme\ndb:\n  schema_format: %d\n", db.CurrentSchemaFormat)
	if ai != "" {
		body += "ai:\n" + ai
	}
	require.NoError(t, os.WriteFile(flagConfig, []byte(body), 0o600))
}

// section is ai.local_only with the model "qwen" (localOllama's).
func section(enabled bool, sources ...string) string {
	return fmt.Sprintf("  local_only:\n    enabled: %v\n    model: qwen\n    sources: [%s]\n", enabled, strings.Join(sources, ", "))
}

var aiLocalCmds = []*cobra.Command{aiLocalStatusCmd, aiLocalTestCmd, aiLocalSetCmd, aiLocalModelsCmd, aiLocalPullCmd, aiLocalSentCmd}

func runAILocal(t *testing.T, args ...string) (string, error) {
	t.Helper()
	out, _, err := runRootCmd(t, aiLocalCmds, append([]string{"ai", "local"}, args...)...)
	return out, err
}

func aiLocalStatus(t *testing.T) aiLocalStatusJSON {
	t.Helper()
	out, err := runAILocal(t, "status", "--json")
	require.NoError(t, err)
	var st aiLocalStatusJSON
	require.NoError(t, json.Unmarshal([]byte(out), &st), out)
	return st
}

func aiLocalSet(t *testing.T, args ...string) aiLocalSetJSON {
	t.Helper()
	out, err := runAILocal(t, append([]string{"set", "--json"}, args...)...)
	require.NoError(t, err)
	var got aiLocalSetJSON
	require.NoError(t, json.Unmarshal([]byte(out), &got), out)
	return got
}

func savedLocalOnly(t *testing.T) config.LocalOnlyConfig {
	t.Helper()
	cfg, err := config.Load(flagConfig)
	require.NoError(t, err)
	return cfg.AI.LocalOnly
}

func configText(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(flagConfig)
	require.NoError(t, err)
	return string(b)
}

func holdImage(t *testing.T, d *db.DB) {
	t.Helper()
	require.NoError(t, d.SetMediaStartAt(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)))
	_, err := d.Exec(`INSERT INTO messages (channel_id, ts, user_id, text) VALUES ('C1', '1.1', 'U1', '')`)
	require.NoError(t, err)
	_, err = d.Exec(`INSERT INTO media_items (kind, parent_kind, parent_key, locator, scope, content_at, slack_channel_id, slack_ts)
		VALUES ('image', 'slack', 'slack:1:C1:1.1', 'file:1', 'slack:1', '2026-03-01T00:00:00Z', 'C1', '1.1')`)
	require.NoError(t, err)
}

func TestAILocalStatus_EveryState(t *testing.T) {
	now := time.Date(2030, 3, 10, 15, 20, 0, 0, time.FixedZone("test", 5*3600))
	at := now.Add(-time.Hour)
	const since = " · work has been waiting since 14:20"
	forbid := map[string]any{policy.KeyAllowedAIProviders: []any{"claude"}}
	server := func(state localserver.State, err error) func() {
		return func() {
			aiLocalDeps.CheckLoaded = func(context.Context, string, string) (localserver.State, error) { return state, err }
		}
	}
	for name, tc := range map[string]struct {
		ai          string
		prepare     func()
		policy      map[string]any
		state, text string
	}{
		"off":                {section(false), nil, nil, "off", ""},
		"ready":              {section(true, "slack"), nil, nil, "ready", "Ready"},
		"no source":          {section(true), nil, nil, "no_source", "Choose at least one source: nothing is protected yet"},
		"server stopped":     {section(true, "slack"), server(localserver.State{}, errors.New("refused")), nil, "server_down", "Local server isn't running" + since},
		"model missing":      {section(true, "slack"), server(localserver.State{Reachable: true}, nil), nil, "model_missing", "Model isn't installed" + since},
		"not on this Mac":    {section(true, "slack"), server(localserver.State{}, nil), nil, "not_this_mac", "Server or model isn't on this Mac" + since},
		"context too small":  {section(true, "slack"), server(localserver.State{Reachable: true, Installed: true, OnThisMac: true, ContextTokens: 4096}, nil), nil, "context_too_small", "Local model's context is too small" + since},
		"on battery":         {section(true, "slack"), func() { aiLocalDeps.OnBattery = func() (bool, error) { return true, nil } }, nil, "on_battery", "Waiting for power" + since},
		"forbidden, was on":  {section(true, "slack"), nil, forbid, "policy", "Local AI is turned off by your organization" + since},
		"forbidden, was off": {section(false, "slack"), nil, forbid, "managed", "Managed by your organization"},
	} {
		t.Run(name, func(t *testing.T) {
			d, _ := aiLocalFixture(t, tc.ai)
			localOllama(t, "OK")
			aiLocalNow = func() time.Time { return now }
			policytest.Set(t, tc.policy)
			require.NoError(t, d.MarkLocalWaiting("digest.channel", "", at))
			if tc.prepare != nil {
				tc.prepare()
			}
			st := aiLocalStatus(t)
			assert.Equal(t, tc.state, st.State)
			assert.Equal(t, tc.text, st.Text)
			assert.Equal(t, tc.policy == nil, st.Allowed)
		})
	}
}

func TestAILocalStatus_NamesALockFileThatDoesNotOpen(t *testing.T) {
	aiLocalFixture(t, section(true, "slack"))
	localOllama(t, "OK")
	root, err := config.DataRoot()
	require.NoError(t, err)
	require.NoError(t, os.Mkdir(filepath.Join(root, "ai-local.lock"), 0o700))
	const text = "Watchtower can't open the local model's lock file"
	st := aiLocalStatus(t)
	assert.Equal(t, "lock_file", st.State)
	assert.Equal(t, text, st.Text)

	out, err := runAILocal(t, "test", "--json")
	require.NoError(t, err)
	assert.Contains(t, out, text)
}

func TestAILocalTest_NamesAModelThatDoesNotLoad(t *testing.T) {
	aiLocalFixture(t, section(true, "slack"))
	aiLocalDeps.CheckLocal = func(context.Context, string, string) (localserver.State, error) {
		return localserver.State{Reachable: true, Installed: true, OnThisMac: true}, errors.New("out of memory")
	}
	out, err := runAILocal(t, "test", "--json")
	require.NoError(t, err)
	assert.Contains(t, out, "The local model couldn't be loaded")
}

func TestAILocalStatus_WithNothingWaitingHasNoTime(t *testing.T) {
	aiLocalFixture(t, section(true, "slack"))
	emptyOllama(t)
	st := aiLocalStatus(t)
	assert.Equal(t, "Local server gives no valid answer", st.Text)
	assert.Empty(t, st.WaitingSince)
}

func TestAILocalStatus_TellsAStoppedServerFromABrokenOne(t *testing.T) {
	now := time.Date(2030, 3, 10, 15, 20, 0, 0, time.UTC)
	const since = " · work has been waiting since 14:20"
	for name, tc := range map[string]struct {
		server      func(*testing.T)
		state, text string
	}{
		"stopped":         {func(t *testing.T) { t.Setenv("WATCHTOWER_AI_OLLAMA_URL", "http://127.0.0.1:1") }, "server_down", "Local server isn't running" + since},
		"no valid answer": {func(t *testing.T) { emptyOllama(t) }, "server_invalid", "Local server gives no valid answer" + since},
	} {
		t.Run(name, func(t *testing.T) {
			d, _ := aiLocalFixture(t, section(true, "slack"))
			tc.server(t)
			aiLocalNow = func() time.Time { return now }
			require.NoError(t, d.MarkLocalWaiting("digest.channel", "", now.Add(-time.Hour)))
			st := aiLocalStatus(t)
			assert.Equal(t, tc.state, st.State)
			assert.Equal(t, tc.text, st.Text)
		})
	}
}

func TestAILocalStatus_Wire(t *testing.T) {
	d, _ := aiLocalFixture(t, "")
	out, err := runAILocal(t, "status", "--json")
	require.NoError(t, err)
	assert.Contains(t, out, `"models":[]`)
	assert.Contains(t, out, `"sources":[]`)

	writeAILocalConfig(t, section(true, "slack", "email"))
	localOllama(t, "OK")
	holdImage(t, d)
	for range 3 {
		_, _, err := d.RecordLocalFailure("ideas.digest_email", "7", time.Now())
		require.NoError(t, err)
	}
	for range 3 {
		_, _, err := d.RecordLocalFailure("ideas.digest_email", "old", time.Now().AddDate(0, 0, -8))
		require.NoError(t, err)
	}
	st := aiLocalStatus(t)
	assert.True(t, st.Enabled)
	assert.Equal(t, []string{"slack", "email"}, st.Sources)
	assert.Equal(t, "qwen", st.Model)
	assert.Equal(t, os.Getenv("WATCHTOWER_AI_OLLAMA_URL"), st.Server)
	assert.Equal(t, []string{"qwen:latest"}, st.Models)
	assert.Equal(t, 1, st.HeldImages)
	assert.Equal(t, 1, st.SkippedWeek)
	assert.Equal(t, "Ready", st.Text, "a held image does not wait for the model")
}

// The app finds the chosen model among the installed ones, and its name, by the
// very text.
func TestAILocalStatus_OneSpellingOfAModel(t *testing.T) {
	const respelled = "Muse-Glimmer-1.5:30B"
	for name, tc := range map[string]struct {
		saved, listed string
		model         string
		models        []string
		state         string
	}{
		"a tested one, the setting differs":     {respelled, museTag, museTag, []string{museTag}, "ready"},
		"a tested one, the server's differs":    {museTag, respelled, museTag, []string{museTag}, "ready"},
		"a tested one that is not installed":    {respelled, "acme:1b", museTag, []string{"acme:1b"}, "model_missing"},
		"another one, as the server writes it":  {"ACME:1b", "Acme:1B", "Acme:1B", []string{"Acme:1B"}, "ready"},
		"another one, not installed, as it was": {"Other:1B", "acme:1b", "Other:1B", []string{"acme:1b"}, "model_missing"},
	} {
		t.Run(name, func(t *testing.T) {
			aiLocalFixture(t, strings.Replace(section(true, "slack"), "model: qwen", "model: "+tc.saved, 1))
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/show" && tc.state == "model_missing" {
					noSuchModel(w)
					return
				}
				answers := map[string]string{"/api/tags": `{"models":[{"name":"` + tc.listed + `"}]}`, "/api/show": `{"model_info":{"a":1}}`, "/api/ps": `{"models":[]}`}
				_, _ = w.Write([]byte(answers[r.URL.Path]))
			}))
			t.Cleanup(srv.Close)
			t.Setenv("WATCHTOWER_AI_OLLAMA_URL", srv.URL)
			st := aiLocalStatus(t)
			assert.Equal(t, tc.model, st.Model)
			assert.Equal(t, tc.models, st.Models)
			assert.Equal(t, tc.state, st.State)
			assert.Equal(t, tc.saved, savedLocalOnly(t).Model, "the file is not touched")
		})
	}
}

func TestAILocalStatus_DoesNotLoadTheModel(t *testing.T) {
	aiLocalFixture(t, section(true, "slack"))
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		answers := map[string]string{"/api/tags": `{"models":[{"name":"qwen:latest"}]}`, "/api/show": `{"model_info":{"a":1}}`, "/api/ps": `{"models":[]}`}
		_, _ = w.Write([]byte(answers[r.URL.Path]))
	}))
	t.Cleanup(srv.Close)
	t.Setenv("WATCHTOWER_AI_OLLAMA_URL", srv.URL)
	assert.Equal(t, "ready", aiLocalStatus(t).State)
	assert.NotContains(t, paths, "/api/generate")
	assert.NotContains(t, paths, "/v1/chat/completions")
}

func TestAILocalStatus_UnreadableSettingsSayWhatToDo(t *testing.T) {
	aiLocalFixture(t, "  local_only:\n    enabled: true\n    model: qwen\n    sources: [slack, jira]\n")
	localOllama(t, "OK")
	st := aiLocalStatus(t)
	assert.Equal(t, "settings_unread", st.State)
	assert.Equal(t, "Watchtower's settings can't be read. Change any setting below the switch to repair them. All sources stay on this Mac.", st.Text)
	assert.True(t, st.Enabled, "everything is held back")
	assert.Equal(t, []string{"slack"}, st.Sources)

	require.True(t, aiLocalSet(t, "--enabled=false").Saved)
	require.True(t, aiLocalSet(t, "--enabled=true").Saved)
	assert.Equal(t, "ready", aiLocalStatus(t).State)

	require.NoError(t, os.WriteFile(flagConfig, []byte("ai: [broken\nlocal_only: x\n"), 0o600))
	st = aiLocalStatus(t)
	assert.Equal(t, "settings_unread", st.State)
	assert.Equal(t, "Watchtower's settings can't be read. Open config.yaml and correct it. All sources stay on this Mac.", st.Text)
}

// With the switch off the battery choice can be set and is shown; the switch
// stays off.
func TestAILocalSet_BatteryWithTheSwitchOff(t *testing.T) {
	for name, ai := range map[string]string{"off": section(false, "slack"), "never used": ""} {
		t.Run(name, func(t *testing.T) {
			aiLocalFixture(t, ai)
			localOllama(t, "OK")
			for _, on := range []bool{true, false} {
				require.True(t, aiLocalSet(t, fmt.Sprintf("--on-battery=%v", on)).Saved)
				st := aiLocalStatus(t)
				assert.Equal(t, on, st.OnBattery)
				assert.Equal(t, "off", st.State)
				assert.False(t, savedLocalOnly(t).Enabled)
			}
		})
	}
}

func TestAILocalSet_WritesBothKeysAndKeepsTheRest(t *testing.T) {
	aiLocalFixture(t, "  provider: claude # mine\n  background_runs: allowed\n")
	localOllama(t, "OK")
	require.True(t, aiLocalSet(t, "--enabled=false", "--model", "qwen").Saved)
	assert.Contains(t, configText(t), "enabled: false")
	assert.Contains(t, configText(t), "sources: []")
	require.True(t, aiLocalSet(t, "--enabled=true").Saved)
	require.True(t, aiLocalSet(t, "--add-source", "slack").Saved)
	require.True(t, aiLocalSet(t, "--add-source", "email", "--on-battery=true").Saved)
	assert.Equal(t, config.LocalOnlyConfig{Enabled: true, Model: "qwen", Sources: []string{"slack", "email"}, OnBattery: true}, savedLocalOnly(t))
	assert.Contains(t, configText(t), "provider: claude # mine")
	assert.Contains(t, configText(t), "background_runs: allowed")
}

func TestAILocalSet_RepairsADottedKey(t *testing.T) {
	_, path := aiLocalFixture(t, section(true, "slack"))
	localOllama(t, "OK")
	require.NoError(t, os.WriteFile(path, []byte(configText(t)+"ai.local_only.enabled: false\n"), 0o600))

	before := configText(t)
	_, err := runAILocal(t, "set", "--add-source", "email")
	require.ErrorContains(t, err, "Add --enabled=true to repair them", "the file says both on and off")
	assert.Equal(t, before, configText(t))

	require.True(t, aiLocalSet(t, "--enabled=true").Saved)
	assert.True(t, savedLocalOnly(t).Covers("slack"))
}

// Work that waits goes to the cloud once nothing keeps it here, so the owner
// is asked first; until then the file stays as it is.
func TestAILocalSet_AsksBeforeWaitingWorkGoesToTheCloud(t *testing.T) {
	recap := func(t *testing.T, d *db.DB) {
		require.NoError(t, d.MarkLocalWaiting("meeting.recap", "1", time.Now()))
	}
	for name, tc := range map[string]struct {
		wait func(*testing.T, *db.DB)
		args []string
		asks bool
	}{
		"switch off, a recap waits":    {recap, []string{"--enabled=false"}, true},
		"its source off":               {recap, []string{"--remove-source", "meetings"}, true},
		"another source off":           {recap, []string{"--remove-source", "slack"}, false},
		"switch off, an image is held": {holdImage, []string{"--enabled=false"}, true},
		"its source off, image":        {holdImage, []string{"--remove-source", "slack"}, true},
		"nothing waits":                {func(*testing.T, *db.DB) {}, []string{"--enabled=false"}, false},
		"a tick only adds":             {recap, []string{"--add-source", "email"}, false},
		"a brief other sources keep here": {func(t *testing.T, d *db.DB) {
			require.NoError(t, d.MarkLocalWaiting("briefing.daily", "", time.Now()))
		}, []string{"--remove-source", "slack"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			d, _ := aiLocalFixture(t, section(true, "slack", "meetings"))
			tc.wait(t, d)
			before := configText(t)
			got := aiLocalSet(t, tc.args...)
			assert.Equal(t, tc.asks, got.NeedsConfirmation)
			assert.Equal(t, !tc.asks, got.Saved)
			if !tc.asks {
				return
			}
			assert.Equal(t, 1, got.Waiting)
			assert.Equal(t, before, configText(t))

			_, err := runAILocal(t, append([]string{"set"}, tc.args...)...)
			require.ErrorContains(t, err, "Waiting work will go to Claude or Codex.")
			assert.Equal(t, before, configText(t))

			assert.True(t, aiLocalSet(t, append(tc.args, "--confirm-waiting", "1")...).Saved)
			assert.NotEqual(t, before, configText(t))
		})
	}
}

func TestAILocalSet_AsksAgainWhenMoreWaitsThanWasConfirmed(t *testing.T) {
	d, _ := aiLocalFixture(t, section(true, "slack", "meetings"))
	require.NoError(t, d.MarkLocalWaiting("meeting.recap", "1", time.Now()))
	require.Equal(t, 1, aiLocalSet(t, "--enabled=false").Waiting)
	require.NoError(t, d.MarkLocalWaiting("meeting.recap", "2", time.Now()))
	got := aiLocalSet(t, "--enabled=false", "--confirm-waiting", "1")
	assert.Equal(t, aiLocalSetJSON{NeedsConfirmation: true, Waiting: 2}, got)
	assert.True(t, savedLocalOnly(t).Enabled)
	assert.True(t, aiLocalSet(t, "--enabled=false", "--confirm-waiting", "2").Saved)
}

// A choice to send whose 30 minutes can't be started anew would send at once by
// an old count, so it is not saved. Any other change is.
func TestAILocalSet_CountThatCannotBeRestarted(t *testing.T) {
	setup := func(t *testing.T) *db.DB {
		d, _ := aiLocalFixture(t, section(true, "slack"))
		now := time.Now()
		saveOutage(t, d, now.Add(-time.Hour), now)
		return d
	}
	t.Run("the database is busy", func(t *testing.T) {
		d := setup(t)
		tx, err := d.Begin() // takes the write lock
		require.NoError(t, err)
		defer tx.Rollback()
		before := configText(t)
		_, err = runAILocal(t, "set", "--when-unavailable", "cloud")
		require.EqualError(t, err, "Couldn't save this setting.")
		assert.Equal(t, before, configText(t))
		assert.True(t, aiLocalSet(t, "--when-unavailable", "wait").Saved)
		assert.True(t, aiLocalSet(t, "--on-battery").Saved)
	})
	// Text of a source that is not ticked goes to the cloud anyway, so a tick
	// only protects and must not be refused.
	t.Run("busy, and a tick is saved", func(t *testing.T) {
		d, _ := aiLocalFixture(t, stoppedOllama(t)+section(false, "slack")+"    when_unavailable: cloud\n")
		now := time.Now()
		saveOutage(t, d, now.Add(-time.Hour), now)
		tx, err := d.Begin()
		require.NoError(t, err)
		defer tx.Rollback()
		assert.True(t, aiLocalSet(t, "--enabled=true").Saved)
		assert.True(t, aiLocalSet(t, "--add-source", "email").Saved)
		assert.Equal(t, []string{"slack", "email"}, savedLocalOnly(t).Sources)
	})
	t.Run("free", func(t *testing.T) {
		d := setup(t)
		require.True(t, aiLocalSet(t, "--when-unavailable", "cloud").Saved)
		_, ok, err := d.LocalOutage()
		require.NoError(t, err)
		assert.False(t, ok)
	})
	t.Run("a database without the table has no count", func(t *testing.T) {
		d := setup(t)
		_, err := d.Exec(`DROP TABLE ai_local_outage`)
		require.NoError(t, err)
		require.True(t, aiLocalSet(t, "--when-unavailable", "cloud").Saved)
		assert.True(t, savedLocalOnly(t).SendsWhenUnavailable())
	})
}

func TestAILocalSet_Refusals(t *testing.T) {
	const remote = "http://192.0.2.1:11434"
	for name, tc := range map[string]struct {
		ai   string
		args []string
		want string
	}{
		"on without a model":        {"", []string{"--enabled=true"}, "Choose a local model first"},
		"model taken away while on": {section(true), []string{"--model", ""}, "Choose a local model first"},
		"unknown source":            {"", []string{"--add-source", "jira"}, `"jira"`},
		"nothing to change":         {"", nil, "nothing to change"},
		"not an address":            {"", []string{"--server", "localhost:11434"}, "http://"},
		"remote server while on":    {section(true), []string{"--server", remote}, "isn't on this Mac"},
		"on with a remote server":   {section(false) + "  ollama_url: " + remote + "\n", []string{"--enabled=true"}, "isn't on this Mac"},
		"cloud model while on":      {section(true), []string{"--model", "big:cloud"}, "isn't on this Mac"},
	} {
		t.Run(name, func(t *testing.T) {
			aiLocalFixture(t, tc.ai)
			before := configText(t)
			_, err := runAILocal(t, append([]string{"set"}, tc.args...)...)
			require.ErrorContains(t, err, tc.want)
			assert.Equal(t, before, configText(t))
		})
	}
}

// The ordinary Ollama provider may use a server elsewhere.
func TestAILocalSet_RemoteServerIsFineWithTheSwitchOff(t *testing.T) {
	aiLocalFixture(t, section(false, "slack"))
	require.True(t, aiLocalSet(t, "--server", "http://192.0.2.1:11434").Saved)
	cfg, err := config.Load(flagConfig)
	require.NoError(t, err)
	assert.Equal(t, "http://192.0.2.1:11434", cfg.AI.OllamaURL)
}

func TestAILocalSet_ModelProxiedToTheCloudIsRefused(t *testing.T) {
	aiLocalFixture(t, section(false, "slack"))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"models":[{"name":"qwen:latest","remote_host":"https://example.com"}]}`))
	}))
	t.Cleanup(srv.Close)
	t.Setenv("WATCHTOWER_AI_OLLAMA_URL", srv.URL)
	_, err := runAILocal(t, "set", "--enabled=true")
	require.ErrorContains(t, err, "isn't on this Mac")
	assert.False(t, savedLocalOnly(t).Enabled)
}

func TestAILocalSet_ForbiddingPolicyAllowsOnlyOff(t *testing.T) {
	aiLocalFixture(t, section(true, "slack", "email"))
	policytest.Set(t, map[string]any{policy.KeyAllowedAIProviders: []any{"claude"}})
	for _, args := range [][]string{{"--add-source", "meetings"}, {"--enabled=true"}, {"--on-battery=true"}, {"--model", "x"},
		{"--server", "http://localhost:1"}, {"--enabled=false", "--model", "x"}} {
		before := configText(t)
		_, err := runAILocal(t, append([]string{"set"}, args...)...)
		require.ErrorContains(t, err, "Local AI is turned off by your organization", "%v", args)
		assert.Equal(t, before, configText(t))
	}
	require.True(t, aiLocalSet(t, "--remove-source", "email").Saved)
	require.True(t, aiLocalSet(t, "--enabled=false").Saved)
	assert.Equal(t, []string{"slack"}, savedLocalOnly(t).Sources)
}

const (
	sendingNeedsClaudeOrCodex = "Sending needs Claude or Codex as your AI provider.\n"
	managedByOrganization     = "Managed by your organization"
)

func canLeave(sources string) string {
	return "Ticked data can leave this Mac: raw text from " + sources +
		" goes to Claude or Codex when the local model has been missing for 30 minutes.\n"
}

func TestAILocalSet_WhenUnavailable(t *testing.T) {
	for name, tc := range map[string]struct {
		sources []string
		want    string
	}{
		"nothing ticked": {nil, "Saved.\n"},
		"one":            {[]string{"email"}, "Saved.\n" + canLeave("Email")},
		"two":            {[]string{"slack", "email"}, "Saved.\n" + canLeave("Slack and Email")},
		"three":          {[]string{"slack", "email", "meetings"}, "Saved.\n" + canLeave("Slack, Email and Meetings")},
	} {
		t.Run(name, func(t *testing.T) {
			aiLocalFixture(t, section(true, tc.sources...))
			out, err := runAILocal(t, "set", "--when-unavailable", "cloud")
			require.NoError(t, err)
			assert.Equal(t, tc.want, out)
			assert.True(t, savedLocalOnly(t).SendsWhenUnavailable())

			out, err = runAILocal(t, "set", "--when-unavailable", "wait")
			require.NoError(t, err)
			assert.Equal(t, "Saved.\n", out)
			assert.Equal(t, config.LocalOnlyWait, savedLocalOnly(t).WhenUnavailable)
		})
	}

	t.Run("the names are those after the change", func(t *testing.T) {
		aiLocalFixture(t, section(true, "slack"))
		out, err := runAILocal(t, "set", "--when-unavailable", "cloud", "--add-source", "meetings", "--remove-source", "slack")
		require.NoError(t, err)
		assert.Equal(t, "Saved.\n"+canLeave("Meetings"), out)
	})
	t.Run("another change keeps the choice and says nothing of it", func(t *testing.T) {
		aiLocalFixture(t, section(true, "slack")+"    when_unavailable: cloud\n")
		out, err := runAILocal(t, "set", "--on-battery=true")
		require.NoError(t, err)
		assert.Equal(t, "Saved.\n", out)
		assert.True(t, savedLocalOnly(t).SendsWhenUnavailable())
	})
	t.Run("without the choice the file does not name it", func(t *testing.T) {
		aiLocalFixture(t, section(true, "slack"))
		require.True(t, aiLocalSet(t, "--on-battery=true").Saved)
		assert.NotContains(t, configText(t), "when_unavailable")
	})
	t.Run("JSON has no text", func(t *testing.T) {
		aiLocalFixture(t, section(true, "slack"))
		out, err := runAILocal(t, "set", "--json", "--when-unavailable", "cloud")
		require.NoError(t, err)
		assert.Equal(t, `{"saved":true,"needs_confirmation":false,"waiting":0}`+"\n", out)
	})
	t.Run("another word", func(t *testing.T) {
		for _, word := range []string{"Cloud", "yes", ""} {
			aiLocalFixture(t, section(true, "slack"))
			before := configText(t)
			_, err := runAILocal(t, "set", "--when-unavailable", word)
			require.ErrorContains(t, err, "use wait or cloud")
			assert.Equal(t, before, configText(t))
		}
	})
	t.Run("settings of which nobody knows where they send", func(t *testing.T) {
		aiLocalFixture(t, "  provider: nobody\n"+section(false, "slack"))
		before := configText(t)
		_, err := runAILocal(t, "set", "--when-unavailable", "cloud")
		require.ErrorContains(t, err, "nobody")
		assert.Equal(t, before, configText(t))
	})
}

func TestAILocalSet_WhenUnavailableUnderPolicy(t *testing.T) {
	allow := func(ids ...any) map[string]any { return map[string]any{policy.KeyAllowedAIProviders: ids} }
	const reserve = "  fallback: {provider: codex, enabled: true}\n"
	for name, tc := range map[string]struct {
		ai      string
		policy  map[string]any
		allowed bool
	}{
		"the key forbids":                              {"", map[string]any{policy.KeyAllowCloudWhenLocalUnavailable: false}, false},
		"the key has a wrong type":                     {"", map[string]any{policy.KeyAllowCloudWhenLocalUnavailable: 1}, false},
		"the key allows":                               {"", map[string]any{policy.KeyAllowCloudWhenLocalUnavailable: true}, true},
		"local AI forbidden":                           {"", allow("claude", "codex"), false},
		"Claude and Codex forbidden":                   {reserve, allow("ollama"), false},
		"the only provider forbidden":                  {"", allow("ollama", "codex"), false},
		"the reserve allowed, but off":                 {"  fallback: {provider: codex, enabled: false}\n", allow("ollama", "codex"), false},
		"the main provider forbidden, not the reserve": {reserve, allow("ollama", "codex"), false},
		"the reserve forbidden, not the main provider": {reserve, allow("ollama", "claude"), true},
	} {
		t.Run(name, func(t *testing.T) {
			aiLocalFixture(t, tc.ai+section(true, "slack"))
			policytest.Set(t, tc.policy)
			before := configText(t)
			out, err := runAILocal(t, "set", "--when-unavailable", "cloud")
			if tc.allowed {
				require.NoError(t, err)
				assert.Equal(t, "Saved.\n"+canLeave("Slack"), out)
				return
			}
			require.EqualError(t, err, managedByOrganization)
			assert.Equal(t, before, configText(t))

			require.True(t, aiLocalSet(t, "--when-unavailable", "wait").Saved)
			assert.False(t, savedLocalOnly(t).SendsWhenUnavailable())
		})
	}
}

// Only the main provider decides: a reserve that is on is the other one of
// Claude and Codex.
func TestAILocalSet_CloudWithAnotherProvider(t *testing.T) {
	for name, tc := range map[string]struct {
		ai   string
		want string
	}{
		"Ollama":                    {"  provider: ollama\n" + section(true, "slack"), "Saved.\n" + sendingNeedsClaudeOrCodex},
		"Ollama, nothing ticked":    {"  provider: ollama\n" + section(true), "Saved.\n" + sendingNeedsClaudeOrCodex},
		"Claude":                    {"  provider: claude\n" + section(true, "slack"), "Saved.\n" + canLeave("Slack")},
		"Codex":                     {"  provider: codex\n" + section(true, "slack"), "Saved.\n" + canLeave("Slack")},
		"Claude, reserve Codex":     {"  provider: claude\n  fallback: {provider: codex, enabled: true}\n" + section(true, "slack"), "Saved.\n" + canLeave("Slack")},
		"Codex, reserve Claude":     {"  provider: codex\n  fallback: {provider: claude, enabled: true}\n" + section(true, "slack"), "Saved.\n" + canLeave("Slack")},
		"Claude, reserve Codex off": {"  provider: claude\n  fallback: {provider: codex, enabled: false}\n" + section(true, "slack"), "Saved.\n" + canLeave("Slack")},
		"Codex, reserve Claude off": {"  provider: codex\n  fallback: {provider: claude, enabled: false}\n" + section(true, "slack"), "Saved.\n" + canLeave("Slack")},
	} {
		t.Run(name, func(t *testing.T) {
			aiLocalFixture(t, tc.ai)
			out, err := runAILocal(t, "set", "--when-unavailable", "cloud")
			require.NoError(t, err)
			assert.Equal(t, tc.want, out)
			assert.True(t, savedLocalOnly(t).SendsWhenUnavailable())

			out, err = runAILocal(t, "set", "--when-unavailable", "wait")
			require.NoError(t, err)
			assert.Equal(t, "Saved.\n", out)
		})
	}
}

// The daemon may run without the terminal's environment, and the other way
// round: sending is promised only if it holds for both.
func TestAILocalSet_CloudJudgesTheFileAndTheEnvironment(t *testing.T) {
	const line = "Saved.\n" + sendingNeedsClaudeOrCodex
	for name, tc := range map[string]struct {
		file, env string
		allowed   []any
		want      string // "" is the organization's refusal
	}{
		"file ollama, env claude":              {"ollama", "claude", nil, line},
		"file claude, env ollama":              {"claude", "ollama", nil, line},
		"file claude, env codex":               {"claude", "codex", nil, "Saved.\n" + canLeave("Slack")},
		"file forbidden, env allowed":          {"claude", "codex", []any{"ollama", "codex"}, ""},
		"file allowed, env forbidden":          {"codex", "claude", []any{"ollama", "codex"}, ""},
		"both forbidden":                       {"claude", "codex", []any{"ollama"}, ""},
		"file ollama, env claude is forbidden": {"ollama", "claude", []any{"ollama"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			aiLocalFixture(t, "  provider: "+tc.file+"\n"+section(true, "slack"))
			t.Setenv("WATCHTOWER_AI_PROVIDER", tc.env)
			if tc.allowed != nil {
				policytest.Set(t, map[string]any{policy.KeyAllowedAIProviders: tc.allowed})
			}
			before := configText(t)
			out, err := runAILocal(t, "set", "--when-unavailable", "cloud")
			if tc.want == "" {
				require.EqualError(t, err, managedByOrganization)
				assert.Equal(t, before, configText(t))
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, out)
		})
	}
	t.Run("the file names nobody", func(t *testing.T) {
		aiLocalFixture(t, "  provider: nobody\n"+section(true, "slack"))
		t.Setenv("WATCHTOWER_AI_PROVIDER", "claude")
		before := configText(t)
		_, err := runAILocal(t, "set", "--when-unavailable", "cloud")
		require.ErrorContains(t, err, "nobody")
		assert.Equal(t, before, configText(t))
	})
}

// While the file was damaged nothing was sent, so a repair does not start it.
func TestAILocalSet_ARepairDoesNotSwitchSendingOn(t *testing.T) {
	const on = "  local_only:\n    enabled: true\n    model: qwen\n"
	const ticked = on + "    sources: [slack]\n"
	const all = "Slack, Email and Meetings"
	for name, tc := range map[string]struct {
		ai, root string // YAML under "ai:" and after it
		repair   string
		sources  string // the ticked ones after the repair
	}{
		"the list of sources is lost": {on + "    when_unavailable: cloud\n", "", "--on-battery=true", all},
		"a dotted choice":             {ticked, "ai.local_only.when_unavailable: cloud\n", "--enabled=true", "Slack"},
		"a dotted switch":             {ticked + "    when_unavailable: cloud\n", "ai.local_only.enabled: true\n", "--enabled=true", "Slack"},
		"the choice twice":            {ticked + "    when_unavailable: cloud\n    When_Unavailable: cloud\n", "", "--enabled=true", "Slack"},
	} {
		t.Run(name, func(t *testing.T) {
			damage := func(t *testing.T) {
				_, path := aiLocalFixture(t, tc.ai)
				localOllama(t, "OK")
				require.NoError(t, os.WriteFile(path, []byte(configText(t)+tc.root), 0o600))
			}
			damage(t)
			out, err := runAILocal(t, "set", tc.repair)
			require.NoError(t, err)
			assert.Equal(t, "Saved.\n", out)
			assert.True(t, savedLocalOnly(t).Covers("slack"))
			assert.False(t, savedLocalOnly(t).SendsWhenUnavailable())

			damage(t)
			out, err = runAILocal(t, "set", tc.repair, "--when-unavailable", "cloud")
			require.NoError(t, err)
			assert.Equal(t, "Saved.\n"+canLeave(tc.sources), out)
			assert.True(t, savedLocalOnly(t).SendsWhenUnavailable())
		})
	}
}

// The file changes after it was read, while the server is asked.
func TestAILocalSet_TheChoiceIsNotSavedOverAnotherWrite(t *testing.T) {
	aiLocalFixture(t, section(false, "slack"))
	other := ""
	aiLocalDeps.CheckOnThisMac = func(context.Context, string, string) (localserver.State, error) {
		other = strings.Replace(configText(t), "[slack]", "[email]", 1)
		require.NoError(t, os.WriteFile(flagConfig, []byte(other), 0o600))
		return localserver.State{Installed: true, OnThisMac: true}, nil
	}
	_, err := runAILocal(t, "set", "--when-unavailable", "cloud", "--enabled=true")
	require.ErrorIs(t, err, config.ErrConfigChanged)
	require.NotEmpty(t, other)
	assert.Equal(t, other, configText(t))
}

func TestAILocalSet_RefusedUnderAnAgent(t *testing.T) {
	aiLocalFixture(t, section(true, "slack"))
	before := configText(t)
	for _, marker := range aiconsent.AgentEnvMarkers {
		t.Run(marker, func(t *testing.T) {
			t.Setenv(marker, "1")
			for _, args := range [][]string{{"--enabled=false"}, {"--remove-source", "slack"}, {"--server", "http://localhost:1"},
				{"--when-unavailable", "cloud"}, {"--when-unavailable", "wait"}} {
				_, err := runAILocal(t, append([]string{"set"}, args...)...)
				require.ErrorContains(t, err, marker)
			}
			assert.Equal(t, before, configText(t))
		})
	}
}

func TestAILocalTest(t *testing.T) {
	run := func(t *testing.T) aiLocalTestJSON {
		out, err := runAILocal(t, "test", "--json")
		require.NoError(t, err)
		var got aiLocalTestJSON
		require.NoError(t, json.Unmarshal([]byte(out), &got), out)
		return got
	}
	t.Run("works", func(t *testing.T) {
		aiLocalFixture(t, section(true, "slack"))
		chats := localOllama(t, "OK")
		assert.Equal(t, aiLocalTestJSON{OK: true, Text: "Ready", ContextTokens: 131072}, run(t))
		assert.Equal(t, int64(1), chats.Load())
	})
	t.Run("server without the model", func(t *testing.T) {
		aiLocalFixture(t, section(true, "slack"))
		pullOllama(t, "", "")
		assert.Equal(t, aiLocalTestJSON{Text: "Model isn't installed", Reason: "model_missing"}, run(t))
	})
	t.Run("a server elsewhere gets nothing", func(t *testing.T) {
		aiLocalFixture(t, section(true, "slack")+"  ollama_url: http://192.0.2.1:11434\n")
		assert.Equal(t, aiLocalTestJSON{Text: "Server or model isn't on this Mac", Reason: "not_this_mac"}, run(t))
	})
	t.Run("no model", func(t *testing.T) {
		aiLocalFixture(t, "")
		assert.Equal(t, aiLocalTestJSON{Text: "Choose a local model first"}, run(t))
	})
}
