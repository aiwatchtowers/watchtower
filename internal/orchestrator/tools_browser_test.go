package orchestrator

import (
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/tools"
)

// grantAsk files an open ask of session s and records it as a browser grant.
func (fx *toolFx) grantAsk(s int64) int64 {
	fx.t.Helper()
	ask := newAsk(fx.t, fx.d, fx.wb, s, "Open a browser on example.com?", "pick")
	require.NoError(fx.t, fx.d.WithTx(func(tx *sql.Tx) error {
		_, err := fx.d.InsertBrowserGrantTx(tx, db.BrowserGrant{AskID: ask, InstanceKey: fmt.Sprintf("session:%d", s), InstanceID: "inst-a",
			Domains: []string{"example.com"}, CreatedAt: db.BrowserStamp(time.Now())})
		return err
	}))
	return ask
}

// signinAsk files an open ask of session s and records it as a
// browser_login sign-in ask.
func (fx *toolFx) signinAsk(s int64) int64 {
	fx.t.Helper()
	ask := newAsk(fx.t, fx.d, fx.wb, s, "Sign in to example.com in the window, then press Done", "pick")
	require.NoError(fx.t, fx.d.WithTx(func(tx *sql.Tx) error { return fx.d.InsertBrowserSigninTx(tx, ask, time.Now()) }))
	return ask
}

// wantNothingWritten: the ask is still open with no answer, and no action,
// provenance, queued line or delivery happened.
func (fx *toolFx) wantNothingWritten(ask int64) {
	fx.t.Helper()
	assert.Equal(fx.t, 1, fx.count(`SELECT COUNT(*) FROM owner_asks WHERE id = ? AND status = 'open' AND COALESCE(answer, '') = ''`, ask))
	assert.Zero(fx.t, fx.count(`SELECT COUNT(*) FROM orchestrator_answers`))
	assert.Zero(fx.t, fx.count(`SELECT COUNT(*) FROM agent_actions`))
	assert.Zero(fx.t, fx.count(`SELECT COUNT(*) FROM session_messages`))
	assert.Zero(fx.t, fx.fake.answers, "nothing reached the answerer")
}

// BROWSER-04: the project's Watchman chat never answers a browser grant ask;
// only the owner does, on the Mac or the phone.
func TestBROWSER04_WatchmanChatRefusesGrant(t *testing.T) {
	fx := newToolFx(t)
	s := newSession(t, fx.d, fx.wb, "billing", 0)
	fx.running(s, 1)
	ask := fx.grantAsk(s)

	_, err := fx.call("answer_ask", map[string]any{"ask_id": ask, "answer": map[string]any{"note": "Allow, no cookies"}})
	var verr *tools.ValidationError
	require.ErrorAs(t, err, &verr)
	assert.Equal(t, "Answer this browser grant yourself, on the Mac or the phone.", verr.Msg)
	fx.wantNothingWritten(ask)
}

// BROWSER-04: a grant check that fails is a refusal: answer_ask returns the
// error and writes nothing, never reading it as "not a grant".
func TestBROWSER04_CheckErrorFailsClosed(t *testing.T) {
	fx := newToolFx(t)
	s := newSession(t, fx.d, fx.wb, "billing", 0)
	fx.running(s, 1)
	ask := fx.grantAsk(s)
	exec(t, fx.d, `ALTER TABLE browser_grants RENAME TO browser_grants_gone`)

	_, err := fx.call("answer_ask", map[string]any{"ask_id": ask, "answer": map[string]any{"note": "Allow, no cookies"}})
	require.Error(t, err)
	var verr *tools.ValidationError
	assert.NotErrorAs(t, err, &verr, "a database error, not a refusal sentence")
	assert.Contains(t, err.Error(), "browser grant")
	fx.wantNothingWritten(ask)
}

// BROWSER-04 / final review F6: the sign-in window's ask is owner-only like
// a grant ask (its Done saves a login): the Watchman chat refuses it, and a
// check that fails is a refusal too.
func TestBROWSER04_WatchmanChatRefusesSignin(t *testing.T) {
	fx := newToolFx(t)
	s := newSession(t, fx.d, fx.wb, "billing", 0)
	fx.running(s, 1)
	ask := fx.signinAsk(s)

	_, err := fx.call("answer_ask", map[string]any{"ask_id": ask, "answer": map[string]any{"note": "Done"}})
	var verr *tools.ValidationError
	require.ErrorAs(t, err, &verr)
	assert.Equal(t, "Answer this browser grant yourself, on the Mac or the phone.", verr.Msg)
	fx.wantNothingWritten(ask)

	exec(t, fx.d, `ALTER TABLE browser_sign_ins RENAME TO browser_sign_ins_gone`)
	_, err = fx.call("answer_ask", map[string]any{"ask_id": ask, "answer": map[string]any{"note": "Done"}})
	require.Error(t, err)
	assert.NotErrorAs(t, err, &verr, "a database error, not a refusal sentence")
	fx.wantNothingWritten(ask)
}
