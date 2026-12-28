package meeting

import (
	"context"
	"os"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/harness/localserver"
	_ "watchtower/internal/harness/ollama" // the server localserver.Registered finds
	"watchtower/internal/localonly"
	"watchtower/internal/policy/policytest"
	"watchtower/internal/sessions"
)

// hangingCloud asks what cmd's leaf asks, sends, and never answers.
type hangingCloud struct{ sent int }

func (g *hangingCloud) Generate(ctx context.Context, _, _, _ string) (string, *digest.Usage, string, error) {
	digest.NoteProvider(ctx, "claude")
	if err := digest.CheckSend(ctx); err != nil {
		return "", nil, "", err
	}
	g.sent++
	<-ctx.Done()
	return "", nil, "", ctx.Err()
}

// sendingRig puts the real guard in front of cloud while the local model has
// been missing for long enough and the owner allowed sending. entries counts
// the lines of the list.
func sendingRig(t *testing.T, cloud digest.Generator) (r *savedRig, entries *int) {
	t.Helper()
	policytest.Set(t, nil)
	r = newSavedRig(t)
	cfg := &config.Config{ActiveWorkspace: "acme"}
	cfg.AI = config.AIConfig{
		Provider: "claude", OllamaURL: "http://localhost:11434", InFile: &config.AIConfig{Provider: "claude"},
		LocalOnly: config.LocalOnlyConfig{Enabled: true, Sources: []string{config.LocalOnlyMeetings},
			Model: "m", WhenUnavailable: config.LocalOnlyCloud},
	}
	require.NoError(t, os.MkdirAll(cfg.WorkspaceDir(), 0o700))
	missing := func(context.Context, string, string) (localserver.State, error) {
		return localserver.State{Reachable: true}, nil
	}
	entries = new(int)
	r.pipe = New(r.db, cfg, localonly.Wrap(cfg, cloud, localonly.Deps{
		Settings:   func() (config.AIConfig, error) { return cfg.AI, nil },
		Schema:     func(string) *jsonschema.Schema { return &jsonschema.Schema{Type: "object"} },
		Consent:    func(context.Context) error { return nil },
		Allowed:    func() error { return nil },
		OnBattery:  func() (bool, error) { return false, nil },
		CheckLocal: missing, CheckLoaded: missing, CheckOnThisMac: missing,
		NewLocal:  func(string, string) digest.Generator { return r.gen },
		HostWaits: func() bool { return false },
		Outage: func(context.Context) (localonly.Outage, bool, error) {
			now := time.Now().Round(0)
			return localonly.Outage{Since: now.Add(-time.Hour), Seen: now, Server: "http://localhost:11434", Model: "m"}, true, nil
		},
		RecordSent: func(context.Context, localonly.SentEntry) error { *entries++; return nil },
		Logf:       t.Logf,
	}), nil)
	return r, entries
}

// The cloud got the recording and gave no answer in ten minutes, three cycles
// in a row: it is given up on, as after any three timeouts of the cloud.
func TestRecap_CloudHangsThreeTimes(t *testing.T) {
	for _, tag := range bothTags {
		t.Run(tag, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				cloud := &hangingCloud{}
				r, entries := sendingRig(t, cloud)
				for i := range 3 {
					require.True(t, r.waits(t, tag), "cycle %d", i+1)
					assert.Equal(t, -1, r.skipped(t, tag))
					err := r.pipe.RetryWaiting(daemonCtx, tag, r.id)
					require.True(t, digest.HitCallCap(err), "%v", err)
				}
				assert.False(t, r.waits(t, tag))
				assert.Equal(t, db.TranscriptNoAnswer, r.skipped(t, tag), "no answer")
				assert.Equal(t, 3, cloud.sent)
				assert.Equal(t, 3, *entries)

				rows, err := r.pipe.WaitingResults(daemonCtx)
				require.NoError(t, err)
				for _, row := range rows {
					assert.NotEqual(t, tag, row.Tag, "the fourth cycle has nothing to send")
				}
			})
		})
	}
}

// A recording that never got a worker was sent to nobody: it only waits.
func TestRecap_NotSentInTenMinutesIsNotCounted(t *testing.T) {
	for _, tag := range bothTags {
		t.Run(tag, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pool := sessions.NewSessionPool(1)
				_, err := pool.Acquire(t.Context())
				require.NoError(t, err)
				cloud := &hangingCloud{}
				r, entries := sendingRig(t, digest.NewPooledGenerator(cloud, pool))
				for range 4 {
					err := r.pipe.RetryWaiting(daemonCtx, tag, r.id)
					require.NotNil(t, localonly.AsWait(err), "%v", err)
				}
				assert.True(t, r.waits(t, tag))
				assert.Equal(t, -1, r.skipped(t, tag))
				failing, err := r.db.LocalFailing(tag)
				require.NoError(t, err)
				assert.Empty(t, failing)
				assert.Zero(t, cloud.sent)
				assert.Zero(t, *entries)
			})
		})
	}
}
