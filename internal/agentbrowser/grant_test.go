package agentbrowser

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/browserwire"
	"watchtower/internal/db"
)

// grantAnswer is the stored answer to a grant ask.
func grantAnswer(label, other string) string {
	labels := []string{}
	if label != "" {
		labels = append(labels, label)
	}
	raw, _ := json.Marshal(map[string]any{"answers": []map[string]any{{"id": grantQuestionID, "labels": labels, "other": other}}})
	return string(raw)
}

func TestParseGrantAnswer(t *testing.T) {
	req := []string{"example.com"}
	cases := []struct {
		name    string
		raw     string
		refused bool
		domains []string
		cookies cookieSource
	}{
		{"saved", grantAnswer(optSaved, ""), false, req, cookiesSaved},
		{"chrome", grantAnswer(optChrome, ""), false, req, cookiesChrome},
		{"firefox", grantAnswer(optFirefox, ""), false, req, cookiesFirefox},
		{"none", grantAnswer(optNone, ""), false, req, cookiesNone},
		{"other replaces the domains", grantAnswer(optSaved, "docs.example.com\nexample.org, acme.example.net"), false,
			[]string{"docs.example.com", "example.org", "acme.example.net"}, cookiesSaved},
		{"other alone: no cookies", grantAnswer("", "example.org"), false, []string{"example.org"}, cookiesNone},
		{"dismissed", `{"answers":[],"dismissed":true}`, true, nil, 0},
		{"no option", grantAnswer("", ""), true, nil, 0},
		{"unknown option", grantAnswer("Allow everything", ""), true, nil, 0},
		{"other not a domain", grantAnswer(optSaved, "please do not"), true, nil, 0},
		{"other a public suffix", grantAnswer(optSaved, "co.uk"), true, nil, 0},
		{"two options", `{"answers":[{"id":"access","labels":["` + optSaved + `","` + optNone + `"]}]}`, true, nil, 0},
		{"garbage", `not json`, true, nil, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d, _ := parseGrantAnswer(c.raw, req)
			assert.Equal(t, c.refused, d.refused)
			if !c.refused {
				assert.Equal(t, c.domains, d.domains)
				assert.Equal(t, c.cookies, d.cookies)
			}
		})
	}
}

// BROWSER-04 at the verbs: a grant ask answered by Watchman (its chat's
// stored answer, or the twin's claim) is refused on every call and never
// becomes a grant, and no cookie or command reaches the browser; the same
// holds for a sign-in answer. The refused grant's row ends with the first
// refusal, so a later call finds no grant and asks the owner anew. The same
// promise for the Chrome engine is TestBROWSER04_ReaderRejectsWatchmanAnswer
// (session_test.go).
func TestBROWSER04_VerbsRejectWatchmanAnswer(t *testing.T) {
	watchman := map[string]func(t *testing.T, f *cli, id int64){
		"orchestrator answer": func(t *testing.T, f *cli, id int64) {
			require.NoError(t, f.d.WithTx(func(tx *sql.Tx) error { return db.RecordOrchestratorAnswerTx(tx, id, 1, "2026-12-12T00:00:00Z") }))
		},
		"twin claim": func(t *testing.T, f *cli, id int64) {
			_, err := f.d.Exec(`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, outcome, created_at)
				VALUES (?, ?, 'ask', 'ask', ?, 'done', 'answered', '2026-12-12T00:00:00Z')`, f.wb, f.session, id)
			require.NoError(t, err)
		},
	}
	for name, mark := range watchman {
		t.Run("grant/"+name, func(t *testing.T) {
			f := newCLI(t)
			id := f.file(t, "example.com")
			f.answer(t, id, grantAnswer(optSaved, ""))
			mark(t, f, id)
			_, err := f.run(t, VerbOpen, VerbArgs{URL: "https://example.com/"})
			requireWireCode(t, err, browserwire.CodeNoGrant)
			assert.Contains(t, err.Error(), "Watchman")
			g := f.grantOf(t, id)
			assert.True(t, g.EndedAt.Valid, "the refused grant has ended")
			assert.Empty(t, g.GrantedAt)
			assert.Empty(t, g.GrantedDomains)
			_, err = f.run(t, VerbOpen, VerbArgs{URL: "https://example.com/"})
			requireWireCode(t, err, browserwire.CodeNoGrant)
			assert.Equal(t, g, f.grantOf(t, id))
			assert.Zero(t, f.logins(t))
			assert.Equal(t, []string{browserwire.CmdEnsure, browserwire.CmdEnsure}, f.desk.Cmds(), "nothing installed, no verb ran")
		})
		t.Run("signin/"+name, func(t *testing.T) {
			f := newCLI(t)
			f.granted(t, optNone, "example.com")
			f.signinPanel(t)
			_, err := f.run(t, VerbLogin, VerbArgs{Host: "example.com"})
			require.NoError(t, err)
			id := f.lastAsk(t)
			f.answer(t, id, `{"answers":[{"id":"signin","labels":["Done"]}]}`)
			mark(t, f, id)
			_, err = f.run(t, VerbLogin, VerbArgs{Host: "example.com"})
			require.Error(t, err)
			assert.Contains(t, err.Error(), "not answered by the owner")
			assert.Zero(t, f.logins(t))
			assert.NotContains(t, f.desk.Cmds(), browserwire.CmdCookies)
			installs := 0
			for _, cmd := range f.desk.Cmds() {
				if cmd == browserwire.CmdInstallGrant {
					installs++
				}
			}
			assert.Equal(t, 1, installs, "the browser is not set up again")
		})
	}
}

// Every dead answer ends the row of a grant that never was; one that still
// waits, or cannot be checked now, leaves it for the next call.
func TestBrowserGrant_DeadAnswerEndsTheRow(t *testing.T) {
	for name, tc := range map[string]struct {
		answer func(t *testing.T, f *cli, id int64)
		says   string
		ended  bool
	}{
		"refused":     {func(t *testing.T, f *cli, id int64) { f.answer(t, id, `{"answers":[],"dismissed":true}`) }, "the owner refused", true},
		"not a grant": {func(t *testing.T, f *cli, id int64) { f.answer(t, id, grantAnswer("Maybe", "")) }, "is not a grant", true},
		"withdrawn": {func(t *testing.T, f *cli, id int64) {
			require.NoError(t, f.d.WithdrawOwnerAsk(f.wb, id, db.WithdrawnByAgent))
		}, "was withdrawn", true},
		"waits": {func(*testing.T, *cli, int64) {}, "still waits", false},
		"unchecked": {func(t *testing.T, f *cli, id int64) {
			f.answer(t, id, grantAnswer(optNone, ""))
			_, err := f.d.Exec(`ALTER TABLE watchman_items RENAME TO watchman_items_away`)
			require.NoError(t, err)
		}, "could not be checked", false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newCLI(t)
			id := f.file(t, "example.com")
			tc.answer(t, f, id)
			_, err := f.run(t, VerbRead, VerbArgs{})
			requireWireCode(t, err, browserwire.CodeNoGrant)
			assert.Contains(t, err.Error(), tc.says)
			g := f.grantOf(t, id)
			assert.Equal(t, tc.ended, g.EndedAt.Valid)
			assert.Empty(t, g.GrantedAt)
			assert.Equal(t, []string{browserwire.CmdEnsure}, f.desk.Cmds())
		})
	}
}

// The end cannot be written: the call refuses all the same, and the next
// one reads the answer again and ends the row.
func TestBrowserGrant_DeadAnswerEndWriteFails(t *testing.T) {
	f := newCLI(t)
	id := f.file(t, "example.com")
	f.answer(t, id, `{"answers":[],"dismissed":true}`)
	_, err := f.d.Exec(`CREATE TRIGGER no_end BEFORE UPDATE OF ended_at ON browser_grants BEGIN SELECT RAISE(ABORT, 'no'); END`)
	require.NoError(t, err)
	_, err = f.run(t, VerbRead, VerbArgs{})
	requireWireCode(t, err, browserwire.CodeNoGrant)
	assert.Contains(t, err.Error(), "the owner refused")
	assert.False(t, f.grantOf(t, id).EndedAt.Valid)

	_, err = f.d.Exec(`DROP TRIGGER no_end`)
	require.NoError(t, err)
	_, err = f.run(t, VerbRead, VerbArgs{})
	requireWireCode(t, err, browserwire.CodeNoGrant)
	assert.Contains(t, err.Error(), "the owner refused")
	assert.True(t, f.grantOf(t, id).EndedAt.Valid)
	assert.Equal(t, []string{browserwire.CmdEnsure, browserwire.CmdEnsure}, f.desk.Cmds())
}

// The row changed after this call read it: an end the Desktop wrote first
// stays, and a row granted meanwhile is the Desktop's to end.
func TestBrowserGrant_DeadAnswerLosesToOtherWriters(t *testing.T) {
	at := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	for name, write := range map[string]func(t *testing.T, f *cli, g db.BrowserGrant){
		"ended by the Desktop": func(t *testing.T, f *cli, g db.BrowserGrant) {
			require.NoError(t, f.d.EndBrowserGrant(context.Background(), g.ID, at))
		},
		"granted": func(t *testing.T, f *cli, g db.BrowserGrant) {
			won, err := f.d.SetBrowserGrantDecision(context.Background(), g.ID, []string{"example.com"}, "none", at)
			require.NoError(t, err)
			require.True(t, won)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newCLI(t)
			id := f.file(t, "example.com")
			f.answer(t, id, `{"answers":[],"dismissed":true}`)
			stale := f.grantOf(t, id)
			write(t, f, stale)
			before := f.grantOf(t, id)
			_, err := (&call{deps: f.deps.withDefaults(), key: f.key()}).ownersAnswer(context.Background(), stale)
			requireWireCode(t, err, browserwire.CodeNoGrant)
			assert.Equal(t, before, f.grantOf(t, id))
		})
	}
}

// An answer that turns dead after the grant (a late Watchman mark) is not
// read again: the granted row stays and the verb runs.
func TestBrowserGrant_GrantedRowIsNotEndedByTheReader(t *testing.T) {
	f := newCLI(t)
	id := f.granted(t, optNone, "example.com")
	require.NoError(t, f.d.WithTx(func(tx *sql.Tx) error { return db.RecordOrchestratorAnswerTx(tx, id, 1, "2026-12-12T00:00:00Z") }))
	f.desk.Answer(browserwire.CmdRead, map[string]any{"text": "hi", "total_chars": 2})
	_, err := f.run(t, VerbRead, VerbArgs{})
	require.NoError(t, err)
	assert.False(t, f.grantOf(t, id).EndedAt.Valid)
}
