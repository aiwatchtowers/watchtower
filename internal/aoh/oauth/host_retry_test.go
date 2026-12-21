package oauth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/accounts"
)

// openFlowWithCode starts a Google flow on the AOH and sends the code.
func openFlowWithCode(t *testing.T, w *world) string {
	t.Helper()
	ctx := t.Context()
	buf, _ := json.Marshal(googleStart().withFormat())
	n, _ := NewFlowID()
	require.NoError(t, w.mac.Put(ctx, ClientName(n), buf))
	require.NoError(t, w.host.Tick(ctx))
	var req RequestRecord
	require.NoError(t, json.Unmarshal(w.allRecords(t)[RequestName(n)], &req))
	code, _ := json.Marshal(CodeRecord{Format: Format, Code: "code-1", State: req.State})
	require.NoError(t, w.mac.Put(ctx, CodeName(n), code))
	return n
}

// TestAOHOAuthVerifyRetryDoesNotRedeemAgain: Verify failing after the
// grant was stored (a busy database) leaves the flow pending with the
// stored account; the next tick maps it and never sends the code again.
func TestAOHOAuthVerifyRetryDoesNotRedeemAgain(t *testing.T) {
	w := newWorld(t)
	calls := 0
	orig := verifyAccount
	verifyAccount = func(ctx context.Context, d *sql.DB, source string, id int64, identity string) error {
		calls++
		if calls == 1 {
			return errors.New("database is locked")
		}
		return accounts.Verify(ctx, d, source, id, identity)
	}
	t.Cleanup(func() { verifyAccount = orig })

	n := openFlowWithCode(t, w)
	require.Error(t, w.host.Tick(t.Context()))
	p, ok, err := newPendingStore(w.host.Env.HubDir).load(n)
	require.NoError(t, err)
	require.True(t, ok)
	require.NotNil(t, p.Stored)
	assert.Empty(t, p.Verifier, "the verifier goes once the grant is stored")
	assert.Equal(t, StatusPending, p.Status)

	require.NoError(t, w.host.Tick(t.Context()))
	var req RequestRecord
	require.NoError(t, json.Unmarshal(w.allRecords(t)[RequestName(n)], &req))
	assert.Equal(t, StatusRedeemed, req.Status)
	assert.Equal(t, "owner@example.com", req.Account)
	assert.Len(t, w.prov.redeemed, 1, "the code went to the provider once")
	assert.Equal(t, 2, calls)
}

// TestAOHOAuthInterruptedRedeemNotRetried: a flow whose file says a redeem
// started (the AOH crashed during it) ends code_rejected; the code is not
// sent again.
func TestAOHOAuthInterruptedRedeemNotRetried(t *testing.T) {
	w := newWorld(t)
	n := openFlowWithCode(t, w)
	store := newPendingStore(w.host.Env.HubDir)
	p, ok, err := store.load(n)
	require.NoError(t, err)
	require.True(t, ok)
	p.Redeeming = true // as the crash left it
	require.NoError(t, store.save(n, p))

	require.NoError(t, w.host.Tick(t.Context()))
	var req RequestRecord
	require.NoError(t, json.Unmarshal(w.allRecords(t)[RequestName(n)], &req))
	assert.Equal(t, StatusFailed, req.Status)
	assert.Equal(t, ReasonCodeRejected, req.Reason)
	assert.Empty(t, w.prov.redeemed)
	assert.NotContains(t, string(w.allRecords(t)[RequestName(n)]), "code-1")
}

// TestAOHOAuthClosedBrowserEndsOnExpiry: the owner closes the browser (no
// callback ever comes); the flow passes FlowTTL in relay time and the Mac
// ends with expired instead of waiting on the browser forever.
func TestAOHOAuthClosedBrowserEndsOnExpiry(t *testing.T) {
	w := newWorld(t)
	browsing := make(chan struct{})
	closed := func(ctx context.Context, _ RequestRecord) (CodeRecord, error) {
		close(browsing)
		<-ctx.Done()
		return CodeRecord{}, ctx.Err()
	}
	go func() {
		<-browsing
		w.advance(FlowTTL + time.Minute)
	}()
	_, events, err := w.runSignin(t, googleStart(), closed)
	require.ErrorIs(t, err, ErrFlowExpired)
	require.NotEmpty(t, events)
	assert.Equal(t, "expired", events[len(events)-1].Step)
}

// TestAOHOAuthEmptyAllowlistSurvivesTheWire: an explicit empty allowlist
// (no tool allowed) reaches the AOH as empty, not as "no allowlist".
func TestAOHOAuthEmptyAllowlistSurvivesTheWire(t *testing.T) {
	for _, in := range [][]string{{}, nil, {"search"}} {
		buf, err := json.Marshal(MCPServer{URL: "https://mcp.example.com", AllowedTools: in})
		require.NoError(t, err)
		var out MCPServer
		require.NoError(t, json.Unmarshal(buf, &out))
		assert.Equal(t, in == nil, out.AllowedTools == nil, string(buf))
		assert.Len(t, out.AllowedTools, len(in))
	}
}

type fakeICSGrant struct{ stores *int }

func (g fakeICSGrant) Key() string     { return "" }
func (g fakeICSGrant) Display() string { return "Team" }
func (g fakeICSGrant) Store(context.Context, Env) (string, int64, string, error) {
	*g.stores++
	return "calendar", 7, "ics-identity", nil
}

type fakeICS struct{ stores int }

func (f *fakeICS) Add(context.Context, Env, ICSFeed) (Grant, error) {
	return fakeICSGrant{stores: &f.stores}, nil
}

// TestAOHOAuthICSVerifyRetryMapsWithoutACode: an ICS flow (no browser, no
// code) whose Verify fails after the feed was stored is mapped on the next
// tick; it never waits for a code that never comes.
func TestAOHOAuthICSVerifyRetryMapsWithoutACode(t *testing.T) {
	w := newWorld(t)
	ics := &fakeICS{}
	w.host.ICS = ics
	calls := 0
	orig := verifyAccount
	verifyAccount = func(context.Context, *sql.DB, string, int64, string) error {
		calls++
		if calls == 1 {
			return errors.New("database is locked")
		}
		return nil
	}
	t.Cleanup(func() { verifyAccount = orig })

	ctx := t.Context()
	buf, _ := json.Marshal(ClientRecord{Kind: KindICS, ICS: &ICSFeed{URL: "https://cal.example.com/f.ics", Name: "Team"}}.withFormat())
	n, _ := NewFlowID()
	require.NoError(t, w.mac.Put(ctx, ClientName(n), buf))
	require.Error(t, w.host.Tick(ctx))
	require.NoError(t, w.host.Tick(ctx))
	var req RequestRecord
	require.NoError(t, json.Unmarshal(w.allRecords(t)[RequestName(n)], &req))
	assert.Equal(t, StatusRedeemed, req.Status)
	assert.Equal(t, "Team", req.Account)
	assert.Equal(t, 1, ics.stores, "the feed is stored once")
	assert.Equal(t, 2, calls)
}
