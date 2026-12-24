package ideas

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aiconsent"
	"watchtower/internal/digest"
	"watchtower/internal/localonly"
	"watchtower/internal/providerrouting"
)

type errOrReply struct {
	err   error
	reply string
}

func (g *errOrReply) Generate(context.Context, string, string, string) (string, *digest.Usage, string, error) {
	return g.reply, nil, "", g.err
}

// A mailbox whose digest has to wait, for the local model or for a provider's
// quota, keeps its floor. Only the local model's wait has a waiting row, until a
// call of that tag reaches the model, also one whose answer is refused.
func TestEmailDigest_WaitKeepsTheFloor(t *testing.T) {
	for name, tc := range map[string]struct {
		wait error
		row  bool
	}{
		"local model":    {&localonly.Waiting{Reason: localonly.ServerDown}, true},
		"provider quota": {&providerrouting.Deferred{Provider: "claude"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			d := newTestDB(t)
			base := time.Now().UTC().Truncate(time.Second).Add(-24 * time.Hour)
			acct := seedGoogleAccount(t, d, float64(time.Now().Unix()))
			setIdeasEmailFloorRaw(t, d, acct, float64(base.Unix()))
			seedGmailMessageIdeas(t, d, acct, "m1", "t1", "a@example.com", "A", "subject", "body", base.Add(time.Hour).Format(time.RFC3339))
			floor := func() (f float64) {
				require.NoError(t, d.QueryRow(`SELECT ideas_email_floor FROM google_accounts WHERE id = ?`, acct).Scan(&f))
				return f
			}
			waits := func() bool {
				rows, err := d.LocalWaiting("ideas.digest_email")
				require.NoError(t, err)
				return len(rows) > 0
			}
			ctx := aiconsent.WithAdmitted(context.Background(), "phase:ideas")
			g := &errOrReply{err: tc.wait}
			p := New(d, testCfg(), g, testLogger())

			require.True(t, digest.ProviderDeferred(p.runEmailDigests(ctx)))
			assert.InDelta(t, float64(base.Unix()), floor(), 0)
			assert.Equal(t, tc.row, waits())

			g.err = &localonly.ItemError{Kind: localonly.BadReply}
			err := p.runEmailDigests(ctx)
			require.Error(t, err)
			assert.False(t, digest.ProviderDeferred(err), "an ordinary failure")
			assert.InDelta(t, float64(base.Unix()), floor(), 0)
			assert.False(t, waits(), "the model answered: nothing waits for it")

			g.err, g.reply = nil, `{"topics":[]}`
			require.NoError(t, p.runEmailDigests(ctx))
			assert.Greater(t, floor(), float64(base.Unix()))
		})
	}
}
