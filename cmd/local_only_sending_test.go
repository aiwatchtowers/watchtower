package cmd

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/link"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/hub"
	"watchtower/internal/localonly"
	"watchtower/internal/policy"
	"watchtower/internal/policy/policytest"
	"watchtower/internal/tower"
)

// openOutage records that the model the settings name has been missing for 31
// minutes.
func openOutage(t *testing.T, d *db.DB) db.LocalOutage {
	t.Helper()
	ai, err := localOnlySettings()
	require.NoError(t, err)
	now := time.Now()
	require.NoError(t, d.SaveLocalOutage(db.LocalOutage{Since: now.Add(-31 * time.Minute), Seen: now, Server: ai.OllamaURL, Model: ai.LocalOnly.Model}))
	o, ok, err := d.LocalOutage()
	require.NoError(t, err)
	require.True(t, ok)
	return o
}

// sendingFixture is a workspace that sends Slack data now: its server is
// stopped, and the provider's command answers "ok".
func sendingFixture(t *testing.T) (*db.DB, *config.Config) {
	t.Helper()
	d, _ := aiLocalFixture(t, stoppedOllama(t)+"  provider: claude\n"+sendingSection("slack")+"    on_battery: true\n")
	t.Setenv(hub.EnvHubDir, t.TempDir())
	cfg, err := config.Load(flagConfig)
	require.NoError(t, err)
	cfg.ClaudePath = routingCLI(t, "claude", false)
	openOutage(t, d)
	return d, cfg
}

func sentCalls(t *testing.T, d *db.DB) []db.LocalSent {
	t.Helper()
	sent, err := d.ListLocalSent(time.Time{})
	require.NoError(t, err)
	return sent
}

// Every factory's guard knows the host, reads the outage and writes the list.
func TestLocalOnlySending_EveryFactory(t *testing.T) {
	d, cfg := sendingFixture(t)
	routing := newDaemonRouting(cfg)
	t.Cleanup(routing.pool.Close)
	pooled, closePool := cliPooledGenerator(cfg)
	t.Cleanup(closePool)
	reserve := *cfg
	reserve.AI.Fallback = config.AIFallbackConfig{Enabled: true, Provider: "codex"}
	reserve.CodexPath = cfg.ClaudePath
	calls := 0
	for name, gen := range map[string]digest.Generator{
		"one-off": cliGenerator(cfg), "bounded": cliBoundedGenerator(cfg), "pooled": pooled,
		"one-off, reserve on": cliGenerator(&reserve),
		"daemon":              routing, "daemon job": digest.ResolveGenerator(routing.bind(context.Background()), routing),
	} {
		text, _, _, err := gen.Generate(slackCall(), "s", "u", "")
		require.NoError(t, err, name)
		assert.Equal(t, "ok", text, name)
		calls++
		assert.Len(t, sentCalls(t, d), calls, name)
	}

	aoh := aohHubDir(t, "")
	t.Setenv(hub.EnvHubDir, aoh)
	path := filepath.Join(aoh, link.StateFileName)
	state, err := os.ReadFile(path)
	require.NoError(t, err)
	host := strings.Replace(string(state), `"role":"`+link.RolePrimary+`"`, `"role":"`+link.RoleAOH+`"`, 1)
	require.NoError(t, os.WriteFile(path, []byte(host), 0o600))
	_, _, _, err = cliGenerator(cfg).Generate(slackCall(), "s", "u", "")
	requireLocalWait(t, err)
	assert.Len(t, sentCalls(t, d), calls, "the always-on host waits")
}

// The app tells about an outage by comparing the two columns as text.
func TestLocalOnlySending_EntryHoldsTheOutagesOwnText(t *testing.T) {
	d, cfg := sendingFixture(t)
	_, _, _, err := cliGenerator(cfg).Generate(slackCall(), "s", "u", "")
	require.NoError(t, err)
	var since, outage string
	require.NoError(t, d.QueryRow(`SELECT since FROM ai_local_outage`).Scan(&since))
	require.NoError(t, d.QueryRow(`SELECT outage FROM ai_local_sent`).Scan(&outage))
	assert.Equal(t, since, outage)
	at, err := time.Parse("2006-01-02T15:04:05Z", outage)
	require.NoError(t, err, "UTC, whole seconds")
	assert.WithinDuration(t, time.Now().Add(-31*time.Minute), at, time.Minute)

	sent := sentCalls(t, d)
	require.Len(t, sent, 1)
	assert.WithinDuration(t, time.Now(), sent[0].At, time.Minute)
	sent[0].ID, sent[0].At = 0, time.Time{}
	assert.Equal(t, db.LocalSent{Tag: "digest.channel", Sources: []string{"slack"}, Provider: "claude", Outage: since, Reason: "server_down"}, sent[0])
}

// ownCheck is a wrapper that puts its own check in place of the guard's.
type ownCheck struct{ digest.Generator }

func (g ownCheck) Generate(ctx context.Context, system, user, session string) (string, *digest.Usage, string, error) {
	return g.Generator.Generate(digest.WithSendCheck(ctx, func() error { return nil }), system, user, session)
}

// The one-off commands' leaf sends ticked data only when the guard's last check
// is still there to be asked.
func TestLocalOnlySending_OneOffLeafNeedsTheGuardsCheck(t *testing.T) {
	d, cfg := sendingFixture(t)
	leaf := &sendLeaf{}
	oneOff := sendingGenerator{inner: leaf, provider: "claude"}

	_, _, _, err := localGuard(cfg, ownCheck{oneOff}).Generate(slackCall(), "s", "u", "")
	requireNotSent(t, leaf, err)
	assert.Empty(t, sentCalls(t, d))

	_, _, _, err = localGuard(cfg, oneOff).Generate(slackCall(), "s", "u", "")
	require.NoError(t, err)
	assert.Equal(t, 1, leaf.sent)
	assert.Len(t, sentCalls(t, d), 1)
}

func TestLocalOnlySending_WithoutTheTablesItWaits(t *testing.T) {
	for name, tc := range map[string]struct{ drop string }{
		"an old database": {`DROP TABLE ai_local_outage`},
		"no list":         {`DROP TABLE ai_local_sent`},
	} {
		t.Run(name, func(t *testing.T) {
			d, cfg := sendingFixture(t)
			_, err := d.Exec(tc.drop)
			require.NoError(t, err)
			_, _, _, err = cliGenerator(cfg).Generate(slackCall(), "s", "u", "")
			requireLocalWait(t, err)
			assert.True(t, localonly.NotSent(err))
		})
	}
	t.Run("no file", func(t *testing.T) {
		_, cfg := sendingFixture(t)
		cfg.ActiveWorkspace = "other"
		require.NoError(t, os.MkdirAll(cfg.WorkspaceDir(), 0o700))
		_, _, _, err := cliGenerator(cfg).Generate(slackCall(), "s", "u", "")
		requireLocalWait(t, err)
		assert.NoFileExists(t, cfg.DBPath(), "reading creates and migrates nothing")
	})
}

// The file names Claude, the command another provider: what counts is who is
// asked.
func TestLocalOnlySending_ProviderOfTheCommand(t *testing.T) {
	d, cfg := sendingFixture(t)
	old := flagProvider
	t.Cleanup(func() { flagProvider = old })
	flagProvider = "ollama"
	require.NoError(t, applyProviderOverride(cfg))
	require.Equal(t, "ollama", cfg.AI.Provider)
	_, _, _, err := cliGenerator(cfg).Generate(slackCall(), "s", "u", "")
	requireLocalWait(t, err)
	assert.Empty(t, sentCalls(t, d))
}

// Pause Sync stops new background work, not a pressed button (F20).
func TestSend_ButtonWhileSyncIsPaused(t *testing.T) {
	w := newWaitCLI(t)
	t.Setenv(hub.EnvHubDir, t.TempDir())
	body, err := os.ReadFile(flagConfig)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(flagConfig, []byte(strings.Replace(string(body),
		"local_only: {enabled: true,", "local_only: {enabled: true, when_unavailable: cloud,", 1)), 0o600))
	openOutage(t, w.d)
	w.messages(t, 5)
	require.NoError(t, tower.SetPaused(w.ws, true))
	require.True(t, tower.IsPaused(w.ws))

	code, stdout, stderr := execKeyCLI(t, []*cobra.Command{profileStyleSampleCmd}, "", "profile", "style-sample")
	require.Equal(t, 0, code, "%s\n%s", stdout, stderr)
	assert.FileExists(t, w.cloudMark)
	sent := sentCalls(t, w.d)
	require.Len(t, sent, 1)
	assert.Equal(t, "inbox.style_sample", sent[0].Tag)
}

// Only the main provider decides, as in the router, which never goes from a
// forbidden one to its reserve.
func TestLocalOnlySending_OneOfTwoProvidersForbidden(t *testing.T) {
	for name, tc := range map[string]struct {
		allowed string
		quota   bool     // Claude, the main provider, has none left
		gets    []string // the providers that get the text, for each call
	}{
		"the main one":                           {allowed: "codex"},
		"the reserve":                            {allowed: "claude", gets: []string{"claude"}},
		"the reserve, the main one out of quota": {allowed: "claude", quota: true, gets: []string{"claude"}},
	} {
		for _, factory := range []string{"one-off", "daemon"} {
			t.Run(name+"/"+factory, func(t *testing.T) {
				e := newSendingEnv(t, proofRun{provider: "claude", ticked: proofSources, server: serverDown}, nil, longEnough)
				require.True(t, e.cfg.AI.Fallback.Enabled)
				if tc.quota {
					e.cloud.outOfQuota(t, "claude")
				}
				policytest.Set(t, map[string]any{policy.KeyAllowedAIProviders: []any{"ollama", tc.allowed}})
				_, status := e.cli(t, "ai", "local", "status")
				var gen digest.Generator
				if factory == "daemon" {
					routing := newDaemonRouting(e.cfg)
					t.Cleanup(routing.pool.Close)
					gen = routing
				} else {
					gen = cliGenerator(e.cfg)
				}
				_, _, _, err := gen.Generate(slackCall(), "s", "u "+mark("slack", "text"), "")

				var got, listed []string
				for _, s := range e.cloud.starts(t) {
					got = append(got, s.kind)
				}
				for _, s := range sentCalls(t, e.d) {
					listed = append(listed, s.Provider)
				}
				assert.Equal(t, tc.gets, got)
				assert.Equal(t, tc.gets, listed)
				if tc.gets == nil {
					requireLocalWait(t, err)
					assert.NotContains(t, status, "Claude or Codex")
					return
				}
				assert.Contains(t, status, "Claude or Codex")
				if tc.quota {
					requireLocalWait(t, err)
					return
				}
				require.NoError(t, err)
			})
		}
	}
}
