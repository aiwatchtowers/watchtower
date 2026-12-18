package db

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The card and its grant row land together: the hook runs only for a card
// that was committed, a failed grant row leaves neither, and a second request
// gets the card that waits.
func TestFileBrowserGrantCard(t *testing.T) {
	d := openTestDB(t)
	var refs []string
	d.SetApprovalHook(func(ref string) {
		require.NoError(t, d.WithTx(func(*sql.Tx) error { return nil }), "the hook runs after the commit")
		refs = append(refs, ref)
	})
	card := AgentAction{ArgsJSON: "{}", Surface: "main", ConversationID: 5}
	grant := BrowserGrant{InstanceKey: "chat:5", InstanceID: "inst-a", Domains: []string{"example.com"},
		CreatedAt: BrowserStamp(time.Now())}

	bad := grant
	bad.Domains = []string{"not a host"}
	_, _, err := d.FileBrowserGrantCard(card, bad)
	require.Error(t, err)
	count := func() (n int) {
		require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM agent_actions`).Scan(&n))
		return n
	}
	assert.Zero(t, count(), "no card without its grant")
	assert.Empty(t, refs)

	got, filed, err := d.FileBrowserGrantCard(card, grant)
	require.NoError(t, err)
	assert.True(t, filed)
	assert.Equal(t, []string{ActionRef(got.ActionID)}, refs)
	a, err := d.GetAgentAction(got.ActionID)
	require.NoError(t, err)
	assert.Equal(t, BrowserGrantCardTool, a.Tool)
	assert.Equal(t, "pending", a.Status)

	grant.Domains = []string{"example.net"}
	again, filed, err := d.FileBrowserGrantCard(card, grant)
	require.NoError(t, err)
	assert.False(t, filed)
	assert.Equal(t, got.ID, again.ID)
	assert.Equal(t, got.ActionID, again.ActionID)
	assert.Equal(t, []string{"example.com"}, again.Domains)
	assert.Equal(t, 1, count())
	assert.Len(t, refs, 1)
}

// Closing a chat's unanswered card ends its grant; a card the owner answered
// first keeps its answer and its grant.
func TestCloseBrowserGrantCard(t *testing.T) {
	d := openTestDB(t)
	at := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	ended := func(card int64) bool {
		var e sql.NullString
		require.NoError(t, d.QueryRow(`SELECT ended_at FROM browser_grants WHERE action_id = ?`, card).Scan(&e))
		return e.Valid
	}
	pending, answered := newBrowserCard(t, d), newBrowserCard(t, d)
	for _, card := range []int64{pending, answered} {
		insertTestGrant(t, d, BrowserGrant{ActionID: card, InstanceKey: "chat:5", InstanceID: "inst-a",
			Domains: []string{"example.com"}, CreatedAt: BrowserStamp(at)})
	}
	_, err := d.Exec(`UPDATE agent_actions SET status = 'approved' WHERE id = ?`, answered)
	require.NoError(t, err)

	_, took, err := d.TakeBrowserGrantCard(answered, at)
	require.NoError(t, err)
	assert.False(t, took, "only a card that waits changes hands")
	first := BrowserStamp(at)
	// At the same instant, and with a clock that went back.
	second, took, err := d.TakeBrowserGrantCard(pending, at)
	require.NoError(t, err)
	assert.True(t, took)
	third, took, err := d.TakeBrowserGrantCard(pending, at.Add(-time.Hour))
	require.NoError(t, err)
	assert.True(t, took)
	assert.Less(t, first, second)
	assert.Less(t, second, third)
	for _, asked := range []string{"", first, second} {
		closed, err := d.CloseBrowserGrantCard(pending, asked, "not answered", at)
		require.NoError(t, err)
		assert.False(t, closed, "another call owns the card")
	}
	assert.False(t, ended(pending))

	closed, err := d.CloseBrowserGrantCard(pending, third, "not answered", at)
	require.NoError(t, err)
	assert.True(t, closed)
	assert.True(t, ended(pending))
	a, err := d.GetAgentAction(pending)
	require.NoError(t, err)
	assert.Equal(t, "failed", a.Status)
	assert.Equal(t, "not answered", a.Error)
	assert.NotEmpty(t, a.DismissedAt, "an expired card waits on nobody")

	closed, err = d.CloseBrowserGrantCard(answered, first, "not answered", at)
	require.NoError(t, err)
	assert.False(t, closed, "the owner's answer landed first")
	assert.False(t, ended(answered))
	a, err = d.GetAgentAction(answered)
	require.NoError(t, err)
	assert.Equal(t, "approved", a.Status)
}

// The question of a browser that is gone is withdrawn with its row; an
// answer that landed first, and a granted row, stay.
func TestCloseBrowserGrantAsk(t *testing.T) {
	d := openTestDB(t)
	at := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	res, err := d.Exec(`INSERT INTO projects (name, folder_path) VALUES ('wb', '/tmp/wb')`)
	require.NoError(t, err)
	wb, err := res.LastInsertId()
	require.NoError(t, err)
	for name, tc := range map[string]struct {
		workbench int64
		status    string
		answer    string
		closed    bool
	}{
		"open":               {wb, "open", "", true},
		"answered":           {wb, "answered", "{}", false},
		"another workbenchs": {wb + 1, "open", "", false},
	} {
		t.Run(name, func(t *testing.T) {
			res, err := d.Exec(`INSERT INTO owner_asks (project_id, kind, title, status, answer, answered_at)
				VALUES (?, 'question', 'q', ?, ?, ?)`, wb, tc.status, tc.answer, tc.answer)
			require.NoError(t, err)
			ask, err := res.LastInsertId()
			require.NoError(t, err)
			insertTestGrant(t, d, BrowserGrant{AskID: ask, InstanceKey: "session:5", InstanceID: "inst-a",
				Domains: []string{"example.com"}, CreatedAt: BrowserStamp(at)})
			closed, err := d.CloseBrowserGrantAsk(tc.workbench, ask, at)
			require.NoError(t, err)
			assert.Equal(t, tc.closed, closed)
			var status string
			var ended sql.NullString
			require.NoError(t, d.QueryRow(`SELECT a.status, g.ended_at FROM owner_asks a JOIN browser_grants g ON g.ask_id = a.id
				WHERE a.id = ?`, ask).Scan(&status, &ended))
			assert.Equal(t, tc.closed, ended.Valid)
			assert.Equal(t, map[bool]string{true: "withdrawn", false: tc.status}[tc.closed], status)
		})
	}
}

func TestInstanceBrowserGrants_NewestFirstOfOneInstance(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	file := func(key, instance string) int64 {
		return insertTestGrant(t, d, BrowserGrant{ActionID: newBrowserCard(t, d), InstanceKey: key, InstanceID: instance,
			Domains: []string{"example.com"}, CreatedAt: BrowserStamp(at)})
	}
	first := file("chat:5", "inst-a")
	_, err := d.SetBrowserGrantDecision(ctx, first, []string{"example.com"}, "none", at)
	require.NoError(t, err)
	ended := file("chat:5", "inst-a")
	require.NoError(t, d.EndUngrantedBrowserGrant(ctx, ended, at))
	last := file("chat:5", "inst-a")
	file("chat:6", "inst-a")
	file("chat:5", "inst-b")

	got, err := d.InstanceBrowserGrants(ctx, "chat:5", "inst-a")
	require.NoError(t, err)
	require.Len(t, got, 2)
	assert.Equal(t, []int64{last, first}, []int64{got[0].ID, got[1].ID})

	require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
		g, ok, err := d.UngrantedBrowserGrantTx(tx, "chat:5", "inst-a")
		require.NoError(t, err)
		require.True(t, ok)
		assert.Equal(t, last, g.ID)
		_, ok, err = d.UngrantedBrowserGrantTx(tx, "chat:7", "inst-a")
		require.NoError(t, err)
		assert.False(t, ok)
		return nil
	}))
}

func TestBrowserSigninCards(t *testing.T) {
	d := openTestDB(t)
	card := func(conv int64, args string) (int64, bool) {
		id, filed, err := d.FileBrowserSigninCard(AgentAction{ArgsJSON: args, Surface: "main", ConversationID: conv})
		require.NoError(t, err)
		return id, filed
	}
	status := func(id int64) string {
		a, err := d.GetAgentAction(id)
		require.NoError(t, err)
		return a.Status
	}
	one, filed := card(5, `{"hosts":["example.com"]}`)
	assert.True(t, filed)
	again, filed := card(5, `{"hosts":["example.com"]}`)
	assert.False(t, filed, "the waiting card is taken over")
	assert.Equal(t, one, again)
	two, _ := card(5, `{"hosts":["example.net"]}`)
	other, _ := card(6, `{"hosts":["example.com"]}`)

	require.NoError(t, d.CloseOtherBrowserSigninCards(5, two, "withdrawn"))
	assert.Equal(t, []string{"failed", "pending", "pending"}, []string{status(one), status(two), status(other)})

	_, err := d.Exec(`UPDATE agent_actions SET status = 'approved' WHERE id = ?`, two)
	require.NoError(t, err)
	require.NoError(t, d.CloseBrowserSigninCard(two, "withdrawn"))
	assert.Equal(t, "approved", status(two), "the owner's answer stays")
	require.NoError(t, d.CloseBrowserSigninCard(other, "withdrawn"))
	assert.Equal(t, "failed", status(other))
}
