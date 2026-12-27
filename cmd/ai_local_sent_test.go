package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/harness/localserver"
	"watchtower/internal/localonly"
	"watchtower/internal/policy"
	"watchtower/internal/policy/policytest"
)

// todayAt is a time of today for an owner whose zone is not this machine's.
func todayAt(hour, minute int) time.Time {
	y, m, d := time.Now().Date()
	return time.Date(y, m, d, hour, minute, 0, 0, time.FixedZone("test", 5*3600+1800))
}

// saveOutage records that the model the settings name has been missing since
// then, last seen so at seen.
func saveOutage(t *testing.T, d *db.DB, since, seen time.Time) {
	t.Helper()
	ai, err := localOnlySettings()
	require.NoError(t, err)
	require.NoError(t, d.SaveLocalOutage(db.LocalOutage{Since: since, Seen: seen, Server: ai.OllamaURL, Model: ai.LocalOnly.Model}))
}

// addSent lists a call sent at the given time in the outage since then.
func addSent(t *testing.T, d *db.DB, at, since time.Time) {
	t.Helper()
	require.NoError(t, d.AddLocalSent(db.LocalSent{
		At: at, Tag: "digest.channel", Sources: []string{"slack"}, Provider: "claude",
		Outage: since.UTC().Format(time.RFC3339), Reason: "server_down",
	}))
}

const (
	workWaits        = " · work waits"
	waitingSince1420 = " · work has been waiting since 14:20"
	goesFrom1450     = " · work goes to Claude or Codex from 14:50"
	canGoSince1450   = " · since 14:50 work can go to Claude or Codex"
)

func TestAILocalStatus_SendingTexts(t *testing.T) {
	since := todayAt(14, 20)
	for name, tc := range map[string]struct {
		now     time.Time
		prepare func(t *testing.T, d *db.DB, now time.Time)
		// The endings with nothing waiting and with work waiting since 14:20.
		idle, waiting string
		sending       bool
	}{
		"no row": {todayAt(15, 20), func(*testing.T, *db.DB, time.Time) {}, workWaits, waitingSince1420, false},
		"the first 30 minutes": {todayAt(14, 30), func(t *testing.T, d *db.DB, now time.Time) {
			saveOutage(t, d, since, now)
		}, goesFrom1450, goesFrom1450, false},
		"open, nothing sent yet": {todayAt(15, 20), func(t *testing.T, d *db.DB, now time.Time) {
			saveOutage(t, d, since, now)
			addSent(t, d, now.Add(-24*time.Hour), since.Add(-24*time.Hour)) // of another outage
		}, canGoSince1450, canGoSince1450, false},
		"the count ends this second": {todayAt(14, 50), func(t *testing.T, d *db.DB, now time.Time) {
			saveOutage(t, d, since, now)
		}, canGoSince1450, canGoSince1450, false},
		"sending": {todayAt(15, 20), func(t *testing.T, d *db.DB, now time.Time) {
			saveOutage(t, d, since, now.Add(-2*time.Minute))
			addSent(t, d, now.Add(-20*time.Minute), since)
		}, canGoSince1450, canGoSince1450, true},
		"seen too long ago": {todayAt(15, 20), func(t *testing.T, d *db.DB, now time.Time) {
			saveOutage(t, d, since, now.Add(-2*time.Minute-time.Second))
			addSent(t, d, now.Add(-20*time.Minute), since)
		}, workWaits, waitingSince1420, false},
		"another model was looked for": {todayAt(15, 20), func(t *testing.T, d *db.DB, now time.Time) {
			ai, err := localOnlySettings()
			require.NoError(t, err)
			require.NoError(t, d.SaveLocalOutage(db.LocalOutage{Since: since, Seen: now, Server: ai.OllamaURL, Model: "other"}))
		}, workWaits, waitingSince1420, false},
		// The daemon may be sending: nothing says that work waits.
		"the row can't be read": {todayAt(15, 20), func(t *testing.T, d *db.DB, now time.Time) {
			saveOutage(t, d, since, now)
			_, err := d.Exec(`UPDATE ai_local_outage SET since = 'then'`)
			require.NoError(t, err)
		}, "", "", false},
		"the list can't be read": {todayAt(15, 20), func(t *testing.T, d *db.DB, now time.Time) {
			saveOutage(t, d, since, now)
			_, err := d.Exec(`ALTER TABLE ai_local_sent RENAME COLUMN at TO sent_at`)
			require.NoError(t, err)
		}, "", "", false},
	} {
		for reason, server := range map[string]func(t *testing.T){
			"Local server isn't running": func(t *testing.T) { t.Setenv("WATCHTOWER_AI_OLLAMA_URL", "http://127.0.0.1:1") },
			"Model isn't installed":      func(t *testing.T) { pullOllama(t, "", "") },
		} {
			t.Run(name+", "+reason, func(t *testing.T) {
				d, _ := aiLocalFixture(t, sendingSection("slack"))
				server(t)
				aiLocalNow = func() time.Time { return tc.now }
				tc.prepare(t, d, tc.now)
				check := func(ending string) {
					t.Helper()
					st := aiLocalStatus(t)
					assert.Equal(t, reason+ending, st.Text)
					assert.Equal(t, tc.sending, st.Sending)
					from := ""
					if ending == goesFrom1450 || ending == canGoSince1450 {
						from = todayAt(14, 50).UTC().Format(time.RFC3339)
					}
					assert.Equal(t, from, st.CloudFrom)
					assert.Equal(t, "cloud", st.WhenUnavailable)
					assert.True(t, st.CloudAllowed)
					assert.True(t, st.CloudCapable)
				}
				check(tc.idle)
				require.NoError(t, d.MarkLocalWaiting("digest.channel", "", since))
				check(tc.waiting)
			})
		}
	}
}

// A reason that never leads to sending says that the work waits, also while an
// open outage of a moment ago is still recorded.
func TestAILocalStatus_OtherReasonsWaitWhileSendingIsAllowed(t *testing.T) {
	answers := func(state localserver.State, err error) func(*testing.T) {
		return func(*testing.T) {
			aiLocalDeps.CheckLoaded = func(context.Context, string, string) (localserver.State, error) { return state, err }
		}
	}
	const lockTrouble = "Watchtower can't open the local model's lock file"
	badLock := func(server func(*testing.T)) func(*testing.T) {
		return func(t *testing.T) {
			server(t)
			root, err := config.DataRoot()
			require.NoError(t, err)
			require.NoError(t, os.Mkdir(filepath.Join(root, "ai-local.lock"), 0o700))
		}
	}
	for name, tc := range map[string]struct {
		prepare func(*testing.T)
		text    string
	}{
		"slow": {func(t *testing.T) {
			slowOllama(t, "/api/tags")
			aiLocalLookLimit = 50 * time.Millisecond
		}, "Local server is slow to answer"},
		"no valid answer":   {func(t *testing.T) { emptyOllama(t) }, "Local server gives no valid answer"},
		"not on this Mac":   {answers(localserver.State{}, nil), "Server or model isn't on this Mac"},
		"context too small": {answers(localserver.State{Reachable: true, Installed: true, OnThisMac: true, ContextTokens: 4096}, nil), "Local model's context is too small"},
		"unknown error":     {answers(localserver.State{}, errors.New("unknown")), "Local server isn't running"},
		"on battery": {func(*testing.T) {
			aiLocalDeps.OnBattery = func() (bool, error) { return true, nil }
		}, "Waiting for power"},
		"lock file":                 {badLock(func(t *testing.T) { localOllama(t, "OK") }), lockTrouble},
		"lock file, model missing":  {badLock(func(t *testing.T) { pullOllama(t, "", "") }), lockTrouble},
		"lock file, server stopped": {badLock(func(t *testing.T) { t.Setenv("WATCHTOWER_AI_OLLAMA_URL", "http://127.0.0.1:1") }), lockTrouble},
	} {
		t.Run(name, func(t *testing.T) {
			d, _ := aiLocalFixture(t, sendingSection("slack"))
			tc.prepare(t)
			now, since := todayAt(15, 20), todayAt(14, 20)
			aiLocalNow = func() time.Time { return now }
			saveOutage(t, d, since, now)
			addSent(t, d, now, since)
			for _, ending := range []string{workWaits, waitingSince1420} {
				st := aiLocalStatus(t)
				assert.Equal(t, tc.text+ending, st.Text)
				assert.Empty(t, st.CloudFrom)
				assert.False(t, st.Sending)
				require.NoError(t, d.MarkLocalWaiting("digest.channel", "", since))
			}
		})
	}
	// Only waiting work can tell of this one, so it always has a time.
	t.Run("model does not load", func(t *testing.T) {
		d, _ := aiLocalFixture(t, sendingSection("slack"))
		localOllama(t, "OK")
		now, since := todayAt(15, 20), todayAt(14, 20)
		aiLocalNow = func() time.Time { return now }
		saveOutage(t, d, since, now)
		addSent(t, d, now, since)
		require.NoError(t, d.MarkLocalWaiting("digest.channel", "", since))
		require.NoError(t, d.NoteLocalWait("digest.channel", "", string(localonly.ModelNotLoaded), now))
		st := aiLocalStatus(t)
		assert.Equal(t, "The local model couldn't be loaded"+waitingSince1420, st.Text)
		assert.Empty(t, st.CloudFrom)
		assert.False(t, st.Sending)
	})
	t.Run("ready", func(t *testing.T) {
		d, _ := aiLocalFixture(t, sendingSection("slack"))
		localOllama(t, "OK")
		now, since := todayAt(15, 20), todayAt(14, 20)
		aiLocalNow = func() time.Time { return now }
		saveOutage(t, d, since, now)
		addSent(t, d, now, since)
		require.NoError(t, d.MarkLocalWaiting("digest.channel", "", since))
		st := aiLocalStatus(t)
		assert.Equal(t, "Ready", st.Text)
		assert.Equal(t, "work has been waiting since 14:20", st.WaitingText)
		assert.Empty(t, st.CloudFrom)
		assert.False(t, st.Sending)
		require.NotNil(t, st.SentWeek)
		assert.Equal(t, 1, *st.SentWeek)
	})
}

// requireTextsOfWait checks that the status says what it says without the
// choice to send, although an outage is open and calls were sent in it.
func requireTextsOfWait(t *testing.T, d *db.DB, want func(t *testing.T, st aiLocalStatusJSON)) {
	t.Helper()
	now, since := todayAt(15, 20), todayAt(14, 20)
	aiLocalNow = func() time.Time { return now }
	for name, tc := range map[string]struct {
		server        func(*testing.T)
		idle, waiting string
	}{
		"stopped": {func(t *testing.T) { t.Setenv("WATCHTOWER_AI_OLLAMA_URL", "http://127.0.0.1:1") },
			"Local server isn't running", "Local server isn't running" + waitingSince1420},
		"model missing": {func(t *testing.T) { pullOllama(t, "", "") },
			"Model isn't installed", "Model isn't installed" + waitingSince1420},
		"no valid answer": {func(t *testing.T) { emptyOllama(t) },
			"Local server gives no valid answer", "Local server gives no valid answer" + waitingSince1420},
		"slow": {func(t *testing.T) {
			slowOllama(t, "/api/tags")
			old := aiLocalLookLimit
			aiLocalLookLimit = 50 * time.Millisecond
			t.Cleanup(func() { aiLocalLookLimit = old })
		}, "Local server is slow to answer", "Local server is slow to answer"},
		"ready": {func(t *testing.T) { localOllama(t, "OK") }, "Ready", "Ready"},
	} {
		t.Run(name, func(t *testing.T) {
			tc.server(t)
			_, err := d.Exec(`DELETE FROM ai_local_state`)
			require.NoError(t, err)
			_, err = d.Exec(`DELETE FROM ai_local_sent`)
			require.NoError(t, err)
			saveOutage(t, d, since, now)
			addSent(t, d, now, since)
			for _, text := range []string{tc.idle, tc.waiting} {
				st := aiLocalStatus(t)
				assert.Equal(t, text, st.Text)
				assert.Empty(t, st.CloudFrom)
				assert.False(t, st.Sending)
				want(t, st)
				require.NoError(t, d.MarkLocalWaiting("digest.channel", "", since))
			}
		})
	}
}

func TestAILocalStatus_DefaultIsUnchanged(t *testing.T) {
	for name, line := range map[string]string{
		"nothing chosen": "",
		"wait":           "    when_unavailable: wait\n",
		"unknown word":   "    when_unavailable: Cloud\n",
	} {
		t.Run(name, func(t *testing.T) {
			d, _ := aiLocalFixture(t, section(true, "slack")+line)
			requireTextsOfWait(t, d, func(t *testing.T, st aiLocalStatusJSON) {
				assert.Equal(t, "wait", st.WhenUnavailable)
				assert.False(t, st.HostWaits)
				assert.True(t, st.CloudAllowed)
				assert.True(t, st.CloudCapable)
			})
		})
	}
	t.Run("cloud on the always-on host", func(t *testing.T) {
		d, _ := aiLocalFixture(t, sendingSection("slack"))
		onAlwaysOnHost(t)
		requireTextsOfWait(t, d, func(t *testing.T, st aiLocalStatusJSON) {
			assert.Equal(t, "cloud", st.WhenUnavailable)
			assert.True(t, st.HostWaits)
			assert.True(t, st.CloudAllowed, "the organization forbids nothing")
		})
	})
	t.Run("cloud with the switch off or nothing ticked", func(t *testing.T) {
		for ai, text := range map[string]string{
			section(false, "slack") + "    when_unavailable: cloud\n": "",
			sendingSection(): "Choose at least one source: nothing is protected yet",
		} {
			d, _ := aiLocalFixture(t, stoppedOllama(t)+ai)
			saveOutage(t, d, time.Now().Add(-time.Hour), time.Now())
			addSent(t, d, time.Now(), time.Now().Add(-time.Hour))
			st := aiLocalStatus(t)
			assert.Equal(t, text, st.Text)
			assert.Empty(t, st.CloudFrom)
			assert.False(t, st.Sending)
			assert.Equal(t, "cloud", st.WhenUnavailable)
			require.NotNil(t, st.SentWeek)
			assert.Equal(t, 1, *st.SentWeek, "what was sent stays on the screen")
		}
	})
}

func TestAILocalStatus_ProvidersForbidden(t *testing.T) {
	const reserve = "  fallback: {provider: codex, enabled: true}\n"
	only := func(ids ...any) map[string]any { return map[string]any{policy.KeyAllowedAIProviders: ids} }
	for name, tc := range map[string]struct {
		ai     string
		policy map[string]any
	}{
		"main and reserve":  {reserve, only("ollama")},
		"main, no reserve":  {"", only("ollama", "codex")},
		"main, reserve on":  {reserve, only("ollama", "codex")},
		"the choice itself": {"", map[string]any{policy.KeyAllowCloudWhenLocalUnavailable: false}},
	} {
		t.Run(name, func(t *testing.T) {
			d, _ := aiLocalFixture(t, tc.ai+sendingSection("slack"))
			policytest.Set(t, tc.policy)
			requireTextsOfWait(t, d, func(t *testing.T, st aiLocalStatusJSON) {
				assert.False(t, st.CloudAllowed)
				assert.True(t, st.CloudCapable)
				assert.Equal(t, "cloud", st.WhenUnavailable, "the saved choice")
			})
		})
	}
	for name, providers := range map[string]struct{ file, env string }{
		"the file's":        {"claude", "codex"},
		"the environment's": {"codex", "claude"},
	} {
		t.Run(name, func(t *testing.T) {
			d, _ := aiLocalFixture(t, "  provider: "+providers.file+"\n"+sendingSection("slack"))
			t.Setenv("WATCHTOWER_AI_PROVIDER", providers.env)
			policytest.Set(t, only("ollama", "codex"))
			requireTextsOfWait(t, d, func(t *testing.T, st aiLocalStatusJSON) {
				assert.False(t, st.CloudAllowed)
				assert.True(t, st.CloudCapable)
			})
		})
	}
	t.Run("only the reserve is forbidden", func(t *testing.T) {
		d, _ := aiLocalFixture(t, stoppedOllama(t)+reserve+sendingSection("slack"))
		policytest.Set(t, only("ollama", "claude"))
		now := todayAt(14, 30)
		aiLocalNow = func() time.Time { return now }
		saveOutage(t, d, todayAt(14, 20), now)
		st := aiLocalStatus(t)
		assert.True(t, st.CloudAllowed)
		assert.Equal(t, "Local server isn't running"+goesFrom1450, st.Text)
	})
}

func TestAILocalStatus_AnotherProvider(t *testing.T) {
	notCapable := func(t *testing.T, st aiLocalStatusJSON) {
		assert.False(t, st.CloudCapable)
		assert.True(t, st.CloudAllowed)
		assert.Equal(t, "cloud", st.WhenUnavailable, "the saved choice")
	}
	t.Run("Ollama", func(t *testing.T) {
		d, _ := aiLocalFixture(t, "  provider: ollama\n"+sendingSection("slack"))
		requireTextsOfWait(t, d, notCapable)
	})
	// The daemon may run without the terminal's environment.
	t.Run("Ollama in the environment", func(t *testing.T) {
		d, _ := aiLocalFixture(t, "  provider: claude\n"+sendingSection("slack"))
		t.Setenv("WATCHTOWER_AI_PROVIDER", "ollama")
		requireTextsOfWait(t, d, notCapable)
	})
	t.Run("Ollama in the file only", func(t *testing.T) {
		d, _ := aiLocalFixture(t, "  provider: ollama\n"+sendingSection("slack"))
		t.Setenv("WATCHTOWER_AI_PROVIDER", "claude")
		requireTextsOfWait(t, d, notCapable)
	})
	for name, ai := range map[string]string{
		"Claude, reserve Codex": "  provider: claude\n  fallback: {provider: codex, enabled: true}\n",
		"Codex, reserve Claude": "  provider: codex\n  fallback: {provider: claude, enabled: true}\n",
	} {
		t.Run(name, func(t *testing.T) {
			d, _ := aiLocalFixture(t, stoppedOllama(t)+ai+sendingSection("slack"))
			now := todayAt(15, 20)
			aiLocalNow = func() time.Time { return now }
			saveOutage(t, d, todayAt(14, 20), now)
			addSent(t, d, now, todayAt(14, 20))
			st := aiLocalStatus(t)
			assert.True(t, st.CloudCapable)
			assert.True(t, st.Sending)
			assert.Equal(t, "Local server isn't running"+canGoSince1450, st.Text)
		})
	}
}

func TestAILocalStatus_OutageFromYesterday(t *testing.T) {
	d, _ := aiLocalFixture(t, stoppedOllama(t)+sendingSection("slack"))
	now, since := todayAt(9, 0), todayAt(14, 20).AddDate(0, 0, -1)
	aiLocalNow = func() time.Time { return now }
	saveOutage(t, d, since, now)
	from := since.Format("Jan 2") + ", 14:50"
	assert.Equal(t, "Local server isn't running · since "+from+" work can go to Claude or Codex", aiLocalStatus(t).Text)
}

func TestAILocalStatus_OpensAfterMidnight(t *testing.T) {
	d, _ := aiLocalFixture(t, stoppedOllama(t)+sendingSection("slack"))
	now, since := todayAt(23, 50), todayAt(23, 45)
	aiLocalNow = func() time.Time { return now }
	saveOutage(t, d, since, now)
	from := since.AddDate(0, 0, 1).Format("Jan 2") + ", 00:15"
	assert.Equal(t, "Local server isn't running · work goes to Claude or Codex from "+from, aiLocalStatus(t).Text)
}

func TestAILocalStatus_SentWeek(t *testing.T) {
	d, _ := aiLocalFixture(t, "")
	now := time.Now()
	aiLocalNow = func() time.Time { return now }
	out, err := runAILocal(t, "status", "--json")
	require.NoError(t, err)
	assert.Contains(t, out, `"sent_week":0`)
	assert.Contains(t, out, `"when_unavailable":"wait"`)
	for _, at := range []time.Time{now, now.AddDate(0, 0, -6), now.AddDate(0, 0, -8)} {
		addSent(t, d, at, at.Add(-time.Hour))
	}
	out, err = runAILocal(t, "status", "--json")
	require.NoError(t, err)
	assert.Contains(t, out, `"sent_week":2`, "also with the switch off")
}

// stderrOf returns what run writes to the process's stderr.
func stderrOf(t *testing.T, run func()) string {
	t.Helper()
	log, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	require.NoError(t, err)
	defer log.Close()
	old := os.Stderr
	defer func() { os.Stderr = old }()
	os.Stderr = log
	run()
	text, err := os.ReadFile(log.Name())
	require.NoError(t, err)
	return string(text)
}

func TestAILocalStatus_SentWeekUnreadable(t *testing.T) {
	d, _ := aiLocalFixture(t, stoppedOllama(t)+sendingSection("slack"))
	now := todayAt(15, 20)
	aiLocalNow = func() time.Time { return now }
	saveOutage(t, d, todayAt(14, 20), now)
	require.NoError(t, d.MarkLocalWaiting("digest.channel", "", todayAt(14, 20)))
	status := func() (st aiLocalStatusJSON, stderr string) {
		stderr = stderrOf(t, func() { st = aiLocalStatus(t) })
		assert.Nil(t, st.SentWeek)
		assert.Empty(t, st.WorkError, "the waiting work was read")
		return st, stderr
	}
	_, err := d.Exec(`ALTER TABLE ai_local_sent RENAME COLUMN at TO sent_at`)
	require.NoError(t, err)
	st, stderr := status()
	assert.Equal(t, "Local server isn't running", st.Text)
	assert.Contains(t, stderr, "counting sent calls")

	// The app is newer than the daemon, which has not made the tables yet:
	// nothing can be sent, and nothing is wrong.
	for _, table := range []string{"ai_local_outage", "ai_local_sent"} {
		_, err = d.Exec(`DROP TABLE ` + table)
		require.NoError(t, err)
		if table == "ai_local_outage" {
			_, err = d.Exec(`ALTER TABLE ai_local_sent RENAME COLUMN sent_at TO at`)
			require.NoError(t, err)
			var st aiLocalStatusJSON
			assert.Empty(t, stderrOf(t, func() { st = aiLocalStatus(t) }))
			assert.Equal(t, "Local server isn't running"+waitingSince1420, st.Text)
		}
	}
	st, stderr = status()
	assert.Empty(t, stderr)
	assert.Equal(t, "Local server isn't running"+waitingSince1420, st.Text)
}

func TestAILocalStatus_UnreadableDatabaseClaimsNothing(t *testing.T) {
	d, _ := aiLocalFixture(t, stoppedOllama(t)+sendingSection("slack"))
	require.NoError(t, d.Close())
	path := (&config.Config{ActiveWorkspace: "acme"}).DBPath()
	require.NoError(t, os.WriteFile(path, []byte(strings.Repeat("no database ", 1000)), 0o600))
	st := aiLocalStatus(t)
	assert.Equal(t, "Local server isn't running", st.Text)
	assert.NotEmpty(t, st.WorkError)
	assert.Nil(t, st.SentWeek)
	aiLocalDeps.OnBattery = func() (bool, error) { return true, nil }
	assert.Equal(t, "Waiting for power"+workWaits, aiLocalStatus(t).Text, "this never leads to sending")
}

func TestAILocal_HelpNamesTheChoiceToSend(t *testing.T) {
	assert.Equal(t, "Raw text of the sources chosen here goes only to a model on this Mac. While that model cannot run, "+
		"the work waits, unless you allowed sending it to Claude or Codex.", aiLocalCmd.Long)
}

// A setting that cannot be read promises nothing, and its choice is not known.
func TestAILocalStatus_SendingWithUnreadableSettings(t *testing.T) {
	d, _ := aiLocalFixture(t, stoppedOllama(t)+"  provider: ollama\n"+sendingSection("jira"))
	require.NoError(t, d.SaveLocalOutage(db.LocalOutage{Since: time.Now().Add(-time.Hour), Seen: time.Now(), Server: "http://localhost:1", Model: "qwen"}))
	addSent(t, d, time.Now(), time.Now().Add(-time.Hour))
	st := aiLocalStatus(t)
	assert.Equal(t, string(localonly.SettingsUnread), st.State)
	assert.Equal(t, "wait", st.WhenUnavailable)
	assert.False(t, st.CloudCapable)
	assert.Empty(t, st.CloudFrom)
	assert.False(t, st.Sending)
	require.NotNil(t, st.SentWeek)
	assert.Equal(t, 1, *st.SentWeek)
}

func TestAILocalSent(t *testing.T) {
	now := todayAt(15, 20)
	sent := func(at time.Time, tag, provider string, sources ...string) db.LocalSent {
		return db.LocalSent{At: at, Tag: tag, Sources: sources, Provider: provider,
			Outage: now.UTC().Format(time.RFC3339), Reason: "server_down"}
	}
	t.Run("empty", func(t *testing.T) {
		aiLocalFixture(t, "")
		out, err := runAILocal(t, "sent", "--json")
		require.NoError(t, err)
		assert.Equal(t, `{"items":[]}`+"\n", out)
		out, err = runAILocal(t, "sent")
		require.NoError(t, err)
		assert.Equal(t, "Nothing was sent to Claude or Codex in the last 30 days.\n", out)
	})
	t.Run("no workspace database yet", func(t *testing.T) {
		aiLocalFixture(t, "")
		old := flagWorkspace
		t.Cleanup(func() { flagWorkspace = old })
		flagWorkspace = "other"
		out, err := runAILocal(t, "sent", "--json")
		require.NoError(t, err)
		assert.Equal(t, `{"items":[]}`+"\n", out)
	})
	t.Run("a database without the table", func(t *testing.T) {
		d, _ := aiLocalFixture(t, "")
		_, err := d.Exec(`DROP TABLE ai_local_sent`)
		require.NoError(t, err)
		out, err := runAILocal(t, "sent", "--json")
		require.NoError(t, err)
		assert.Equal(t, `{"items":[]}`+"\n", out)
		out, err = runAILocal(t, "sent")
		require.NoError(t, err)
		assert.Equal(t, "Nothing was sent to Claude or Codex in the last 30 days.\n", out)
	})
	t.Run("newest first, 30 days", func(t *testing.T) {
		d, _ := aiLocalFixture(t, section(false))
		aiLocalNow = func() time.Time { return now }
		for _, s := range []db.LocalSent{
			sent(now.AddDate(0, 0, -31), "too.old", "claude", "slack"),
			sent(now.AddDate(0, 0, -29), "digest.channel", "codex", "slack"),
			sent(now.Add(-10*time.Minute), "ideas.digest_email", "claude", "slack", "email"),
		} {
			require.NoError(t, d.AddLocalSent(s))
		}
		out, err := runAILocal(t, "sent", "--json")
		require.NoError(t, err)
		first, second := now.Add(-10*time.Minute), now.AddDate(0, 0, -29)
		assert.Equal(t, `{"items":[`+
			`{"at":"`+first.UTC().Format(time.RFC3339)+`","tag":"ideas.digest_email","sources":["slack","email"],"provider":"claude"},`+
			`{"at":"`+second.UTC().Format(time.RFC3339)+`","tag":"digest.channel","sources":["slack"],"provider":"codex"}]}`+"\n", out)

		out, err = runAILocal(t, "sent")
		require.NoError(t, err)
		assert.Equal(t, first.Format("Jan 2")+", 15:10 · ideas.digest_email · Slack, Email · Claude\n"+
			second.Format("Jan 2")+", 15:20 · digest.channel · Slack · Codex\n", out)
	})
	t.Run("unreadable", func(t *testing.T) {
		for name, damage := range map[string]func(t *testing.T, d *db.DB){
			"another table of that name": func(t *testing.T, d *db.DB) {
				_, err := d.Exec(`ALTER TABLE ai_local_sent RENAME COLUMN at TO sent_at`)
				require.NoError(t, err)
			},
			"a damaged row": func(t *testing.T, d *db.DB) {
				addSent(t, d, time.Now(), time.Now())
				_, err := d.Exec(`UPDATE ai_local_sent SET sources = '['`)
				require.NoError(t, err)
			},
			"broken settings": func(t *testing.T, _ *db.DB) { writeAILocalConfig(t, "  - [broken\n") },
		} {
			t.Run(name, func(t *testing.T) {
				d, _ := aiLocalFixture(t, "")
				damage(t, d)
				for _, args := range [][]string{{"sent"}, {"sent", "--json"}} {
					out, err := runAILocal(t, args...)
					require.EqualError(t, err, "Couldn't read the list.")
					assert.NotContains(t, out, "items")
				}
			})
		}
	})
	t.Run("the shape", func(t *testing.T) {
		d, _ := aiLocalFixture(t, "")
		require.NoError(t, d.AddLocalSent(sent(time.Now(), "digest.channel", "claude")))
		out, err := runAILocal(t, "sent", "--json")
		require.NoError(t, err)
		var got struct{ Items []map[string]json.RawMessage }
		require.NoError(t, json.Unmarshal([]byte(out), &got))
		require.Len(t, got.Items, 1)
		assert.Len(t, got.Items[0], 4, "nothing else leaves the table")
		assert.JSONEq(t, `[]`, string(got.Items[0]["sources"]))
	})
}
