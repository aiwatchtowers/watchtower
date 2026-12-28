package daemon

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/automations/automationstest"
	"watchtower/internal/config"
	"watchtower/internal/digest"
	"watchtower/internal/fsutil"
	"watchtower/internal/harness/localserver"
	"watchtower/internal/localonly"
)

// slowReply is a model that works until its call is ended. asked runs when it
// gets the prompt.
type slowReply struct{ asked func() }

func (g slowReply) Generate(ctx context.Context, _, _, _ string) (string, *digest.Usage, string, error) {
	g.asked()
	<-ctx.Done()
	return "", nil, "", ctx.Err()
}

// The Reactions recipe has two minutes, a local call may take ten. A run cut
// off while the model works at the reaction is an attempt, so the third one
// ends it. A daemon that stops, a wait behind other work and a cloud model
// count nothing.
func TestReact03_RunCutOffByItsBudgetIsAnAttempt(t *testing.T) {
	for _, tc := range []struct {
		name   string
		local  bool
		stop   bool // the daemon stops, not the budget
		busy   bool // another call holds the model
		asked  int
		ledger []string
	}{
		{name: "budget", local: true, asked: 3, ledger: []string{"failed"}},
		{name: "daemon stop", local: true, stop: true, asked: 4},
		{name: "waiting for the model", local: true, busy: true},
		{name: "cloud model", asked: 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := automationstest.NewFakeClock(time.Now())
			asked := 0
			var end func() // ends the run at hand
			model := slowReply{func() { asked++; end() }}
			f := newReactionsFixtureWith(t, clock, func(cfg *config.Config, _ *reactionsGen) digest.Generator {
				cfg.AI.LocalOnly = config.LocalOnlyConfig{Enabled: tc.local, Model: "local-model", Sources: []string{config.LocalOnlySlack}}
				check := func(context.Context, string, string) (localserver.State, error) {
					if tc.busy {
						end() // the wait for the lock comes next
					}
					return localserver.State{Reachable: true, Installed: true, OnThisMac: true, ContextTokens: 64_000}, nil
				}
				return localonly.Wrap(cfg, model, localonly.Deps{
					Settings:   func() (config.AIConfig, error) { return cfg.AI, nil },
					Schema:     func(string) *jsonschema.Schema { return nil },
					Consent:    func(context.Context) error { return nil },
					Allowed:    func() error { return nil },
					OnBattery:  func() (bool, error) { return false, nil },
					CheckLocal: check, CheckOnThisMac: check,
					NewLocal: func(string, string) digest.Generator { return model },
				})
			})
			if tc.busy {
				unlock, err := fsutil.LockFile(context.Background(), filepath.Join(filepath.Dir(f.cfg.WorkspaceDir()), "ai-local.lock"))
				require.NoError(t, err)
				defer unlock()
			}
			f.lister.set(ownerReaction("111.1", "white_check_mark"))
			for range 4 {
				ctx, cancel := context.WithCancel(context.Background())
				end = func() { clock.Advance(2 * time.Minute) }
				if tc.stop {
					end = cancel
				}
				f.d.phaseReactionCommands(ctx)
				cancel()
			}
			assert.Equal(t, tc.asked, asked)
			assert.Equal(t, tc.ledger, f.ledger(t))
			assert.Zero(t, countRows(t, f.db, `SELECT COUNT(*) FROM ai_local_state WHERE kind = 'failing'`))
			assert.Zero(t, countRows(t, f.db, `SELECT COUNT(*) FROM agent_actions`))
			if tc.ledger != nil {
				var detail string
				require.NoError(t, f.db.QueryRow(`SELECT error FROM reaction_commands`).Scan(&detail))
				assert.Equal(t, "compose: the local model failed 3 times: The local model took too long to answer", detail)
			}
		})
	}
}
