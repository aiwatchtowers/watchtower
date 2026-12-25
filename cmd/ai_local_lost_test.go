package cmd

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/ollama"
)

// The file lost the setting. The marker is the trace that tells it from one
// where the feature was never used.
func TestAILocal_ALostSectionIsDamaged(t *testing.T) {
	for name, ai := range map[string]string{
		"no section": "", "section without enabled": "  local_only:\n    sources: [slack, meetings]\n    model: qwen\n",
	} {
		t.Run(name, func(t *testing.T) {
			d, _ := aiLocalFixture(t, ai)
			localOllama(t, "OK")
			require.NoError(t, d.MarkLocalWaiting("meeting.recap", "1", time.Now()))
			markOn(t)
			st := aiLocalStatus(t)
			assert.Equal(t, "settings_unread", st.State)
			assert.True(t, st.Enabled, "everything is held back")
			assert.Contains(t, st.Text, "Watchtower's settings can't be read. ")
			assert.Contains(t, st.Sources, "meetings")

			before := fileText(t)
			for _, args := range [][]string{{"--model", "qwen"}, {"--server", "http://localhost:1"}, {"--add-source", "email"}, {"--on-battery=true"}} {
				_, err := runAILocal(t, append([]string{"set"}, args...)...)
				require.ErrorContains(t, err, "Watchtower's settings can't be read", "%v", args)
				assert.Equal(t, before, fileText(t))
			}

			assert.Equal(t, aiLocalSetJSON{NeedsConfirmation: true, Waiting: 1}, aiLocalSet(t, "--enabled=false"))
			assert.Equal(t, before, fileText(t))

			require.True(t, aiLocalSet(t, "--enabled=true", "--model", "qwen").Saved, "keeping everything here lets nothing go")
			assert.True(t, savedLocalOnly(t).Covers("meetings"))
			assert.Equal(t, "ready", aiLocalStatus(t).State)
		})
	}
}

func TestAILocalSet_NeverWritesAnOffNobodyAskedFor(t *testing.T) {
	aiLocalFixture(t, "")
	localOllama(t, "OK")
	assert.Equal(t, "off", aiLocalStatus(t).State, "no trace of earlier use")
	for _, args := range [][]string{{"--model", "qwen"}, {"--server", os.Getenv("WATCHTOWER_AI_OLLAMA_URL")}} {
		require.True(t, aiLocalSet(t, args...).Saved)
		enabled, _ := config.LocalOnlySpelled([]byte(fileText(t)))
		assert.False(t, enabled, "%v", args)
	}
	require.True(t, aiLocalSet(t, "--enabled=true").Saved)
	require.True(t, aiLocalSet(t, "--model", "qwen").Saved)
	assert.True(t, savedLocalOnly(t).Enabled)
}

// An image waiting for its description is no trace of the feature: such rows
// are ordinary. They still count once somebody says off.
func TestAILocal_WaitingImagesAloneAreNoTrace(t *testing.T) {
	d, _ := aiLocalFixture(t, "")
	localOllama(t, "OK")
	holdImage(t, d)
	assert.Equal(t, "off", aiLocalStatus(t).State)
	require.True(t, aiLocalSet(t, "--model", "qwen").Saved)
	enabled, _ := config.LocalOnlySpelled([]byte(fileText(t)))
	assert.False(t, enabled)
	assert.True(t, aiLocalSet(t, "--enabled=false").NeedsConfirmation)
	assert.True(t, aiLocalSet(t, "--enabled=true").Saved, "turning it on asks nothing")
}

func TestAILocalStatus_AnEmptyModelMenuIsExplained(t *testing.T) {
	empty := func(t *testing.T) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"models":[]}`)) }))
		t.Cleanup(srv.Close)
		return srv.URL
	}
	other := func(t *testing.T) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<html>")) }))
		t.Cleanup(srv.Close)
		return srv.URL
	}
	at := func(url string) func(*testing.T) string { return func(*testing.T) string { return url } }
	for name, tc := range map[string]struct {
		server func(*testing.T) string
		ai     string
		want   string
	}{
		"server stopped":  {at("http://127.0.0.1:1"), "", "Set up a local model to turn this on"},
		"another program": {other, "", "Set up a local model to turn this on"},
		"remote address":  {at("http://192.0.2.1:11434"), "", "Set up a local model to turn this on"},
		"no model":        {empty, "", "Set up a local model to turn this on"},
		"a model chosen":  {empty, section(false), ""},
	} {
		t.Run(name, func(t *testing.T) {
			aiLocalFixture(t, tc.ai)
			t.Setenv("WATCHTOWER_AI_OLLAMA_URL", tc.server(t))
			st := aiLocalStatus(t)
			assert.Equal(t, "off", st.State)
			assert.Equal(t, tc.want, st.Text)
		})
	}
	t.Run("models to choose from", func(t *testing.T) {
		aiLocalFixture(t, "")
		localOllama(t, "OK")
		assert.Equal(t, "Choose a local model to turn this on", aiLocalStatus(t).Text)
	})
}

func TestAILocalStatus_WaitingSinceAnotherDayNamesTheDay(t *testing.T) {
	zone := time.FixedZone("test", 5*3600)
	now := time.Date(2030, 3, 10, 9, 0, 0, 0, zone)
	for name, tc := range map[string]struct {
		at   time.Time
		want string
	}{
		"today":           {time.Date(2030, 3, 10, 0, 5, 0, 0, zone), "00:05"}, // still the 9th in UTC
		"yesterday":       {time.Date(2030, 3, 9, 23, 55, 0, 0, zone), "Mar 9, 23:55"},
		"over a week ago": {time.Date(2030, 2, 28, 14, 20, 0, 0, zone), "Feb 28, 14:20"},
		"a year ago":      {time.Date(2029, 3, 10, 14, 20, 0, 0, zone), "Mar 10, 14:20"},
	} {
		t.Run(name, func(t *testing.T) {
			d, _ := aiLocalFixture(t, section(true, "slack"))
			emptyOllama(t)
			aiLocalNow = func() time.Time { return now }
			require.NoError(t, d.MarkLocalWaiting("digest.channel", "", tc.at))
			assert.Equal(t, "Local server gives no valid answer · work has been waiting since "+tc.want, aiLocalStatus(t).Text)
		})
	}
}

// "Ready" is what the server says without loading the model. Work that a whole
// cycle did not get through says otherwise.
func TestAILocalStatus_ReadyNamesWorkThatWaitedLongerThanACycle(t *testing.T) {
	now := time.Date(2030, 3, 10, 15, 0, 0, 0, time.FixedZone("test", 5*3600))
	for name, tc := range map[string]struct {
		waited time.Duration
		want   string
	}{
		"within a cycle":      {config.DefaultPollInterval, ""},
		"longer than a cycle": {2 * time.Hour, "work has been waiting since 13:00"},
	} {
		t.Run(name, func(t *testing.T) {
			d, _ := aiLocalFixture(t, section(true, "slack"))
			localOllama(t, "OK")
			aiLocalNow = func() time.Time { return now }
			require.NoError(t, d.MarkLocalWaiting("digest.channel", "", now.Add(-tc.waited)))
			st := aiLocalStatus(t)
			assert.Equal(t, localReady, st.State)
			assert.Equal(t, tc.want, st.WaitingText)
			assert.NotEmpty(t, st.WaitingSince)
			out, err := runAILocal(t, "status")
			require.NoError(t, err)
			assert.Equal(t, tc.want != "", strings.Contains(out, "Ready · work has been waiting since 13:00"), out)
		})
	}
}

// A row stays until its kind of work succeeds again, so one of a source that
// is not ticked any more may be old.
func TestAILocal_WorkNoTickedSourceCoversDoesNotWait(t *testing.T) {
	now := time.Date(2030, 3, 10, 15, 0, 0, 0, time.FixedZone("test", 5*3600))
	d, _ := aiLocalFixture(t, section(true, "slack"))
	emptyOllama(t)
	aiLocalNow = func() time.Time { return now }
	require.NoError(t, d.MarkLocalWaiting("meeting.recap", "1", now.AddDate(0, 0, -30)))
	st := aiLocalStatus(t)
	assert.Equal(t, "Local server gives no valid answer", st.Text)
	assert.Empty(t, st.WaitingSince)

	require.NoError(t, d.MarkLocalWaiting("digest.channel", "", now.Add(-time.Hour)))
	require.NoError(t, d.MarkLocalWaiting("briefing.daily", "", now.Add(-2*time.Hour))) // slack is one of its sources
	assert.Equal(t, "Local server gives no valid answer · work has been waiting since 13:00", aiLocalStatus(t).Text)
	assert.Equal(t, 2, aiLocalSet(t, "--enabled=false").Waiting, "the kinds covered before the change")
}

func TestAILocalSet_HelpCountsKindsOfWork(t *testing.T) {
	usage := aiLocalSetCmd.Flags().Lookup("confirm-waiting").Usage
	assert.Contains(t, usage, "kinds of waiting work")
	assert.NotContains(t, usage, "items")
}

func TestAILocalSet_AsksWhenTheWorkCannotBeCounted(t *testing.T) {
	writeFile := func(t *testing.T, path, text string) { require.NoError(t, os.WriteFile(path, []byte(text), 0o600)) }
	for name, prepare := range map[string]func(*testing.T, *db.DB){
		"no schema format in the file": func(t *testing.T, d *db.DB) {
			require.NoError(t, d.MarkLocalWaiting("meeting.recap", "1", time.Now()))
			writeFile(t, flagConfig, "active_workspace: acme\nai:\n"+section(true, "meetings"))
		},
		"two workspaces, none named": func(t *testing.T, _ *db.DB) {
			other := &config.Config{ActiveWorkspace: "example"}
			require.NoError(t, os.MkdirAll(other.WorkspaceDir(), 0o700))
			writeFile(t, other.DBPath(), "")
			writeFile(t, flagConfig, "ai:\n"+section(true, "meetings"))
		},
		"a database without the table": func(t *testing.T, d *db.DB) {
			_, err := d.Exec(`DROP TABLE ai_local_state`)
			require.NoError(t, err)
		},
		"a file that is no database": func(t *testing.T, d *db.DB) {
			require.NoError(t, d.Close())
			path := (&config.Config{ActiveWorkspace: "acme"}).DBPath()
			for _, f := range []string{path, path + "-wal", path + "-shm"} {
				_ = os.Remove(f)
			}
			writeFile(t, path, strings.Repeat("not a database ", 400))
		},
	} {
		t.Run(name, func(t *testing.T) {
			d, _ := aiLocalFixture(t, section(true, "meetings"))
			prepare(t, d)
			before := fileText(t)
			assert.Equal(t, aiLocalSetJSON{NeedsConfirmation: true, Waiting: 1}, aiLocalSet(t, "--enabled=false"))
			assert.Equal(t, before, fileText(t))
			assert.True(t, aiLocalSet(t, "--enabled=false", "--confirm-waiting", "1").Saved)
		})
	}
}

func TestAILocal_AFreshInstallHasNothingToAskAbout(t *testing.T) {
	aiLocalFixture(t, "")
	t.Setenv("HOME", t.TempDir()) // no workspace there
	localOllama(t, "OK")
	require.NoError(t, os.WriteFile(flagConfig, []byte("ai:\n"+section(true, "meetings")), 0o600))
	assert.Empty(t, aiLocalStatus(t).WorkError)
	assert.True(t, aiLocalSet(t, "--enabled=false").Saved)
}

func TestAILocalStatus_RunsNoMigration(t *testing.T) {
	d, _ := aiLocalFixture(t, section(true, "slack"))
	localOllama(t, "OK")
	// The newest migration counts as not applied, so an open that migrates
	// would run it again.
	_, err := d.Exec(`DELETE FROM goose_db_version WHERE version_id = (SELECT MAX(version_id) FROM goose_db_version)`)
	require.NoError(t, err)
	version := func() (v int) {
		require.NoError(t, d.QueryRow(`SELECT MAX(version_id) FROM goose_db_version`).Scan(&v))
		return v
	}
	before := version()
	st := aiLocalStatus(t)
	assert.Equal(t, "ready", st.State)
	assert.Empty(t, st.WorkError)
	assert.Equal(t, before, version())
}

// hangingServer accepts a request and does not answer it.
func hangingServer(t *testing.T) {
	t.Helper()
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })
	t.Setenv("WATCHTOWER_AI_OLLAMA_URL", srv.URL)
}

func TestAILocal_AHangingServerIsGivenUpAsAWhole(t *testing.T) {
	assert.Equal(t, 5*time.Second, aiLocalLookLimit)
	aiLocalFixture(t, section(true, "slack"))
	hangingServer(t)
	aiLocalLookLimit = 50 * time.Millisecond
	started := time.Now()
	st := aiLocalStatus(t)
	assert.Equal(t, "server_slow", st.State)
	assert.Equal(t, "Local server is slow to answer", st.Text)
	require.True(t, aiLocalSet(t, "--model", "other").Saved)
	assert.Less(t, time.Since(started), 5*time.Second)
}

func TestAILocalTest_EndsAfterItsLimit(t *testing.T) {
	assert.Equal(t, 5*time.Minute, aiLocalTestLimit)
	aiLocalFixture(t, section(true, "slack"))
	aiLocalTestLimit = 50 * time.Millisecond
	aiLocalDeps.CheckLocal = func(ctx context.Context, _, _ string) (ollama.State, error) {
		select {
		case <-ctx.Done():
			return ollama.State{}, ctx.Err()
		case <-time.After(10 * time.Second):
			return ollama.State{}, context.DeadlineExceeded
		}
	}
	assert.Equal(t, aiLocalTestJSON{Text: "The test took too long and was stopped", Reason: "timed_out"}, aiLocalTest(context.Background()))
}
