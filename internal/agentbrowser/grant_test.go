package agentbrowser

import (
	"database/sql"
	"encoding/json"
	"testing"
	"watchtower/internal/browserwire"
	"watchtower/internal/db"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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
// holds for a sign-in answer. The row's end is the Desktop's to write.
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
			for range 2 {
				_, err := f.run(t, VerbOpen, VerbArgs{URL: "https://example.com/"})
				requireWireCode(t, err, browserwire.CodeNoGrant)
				assert.Contains(t, err.Error(), "Watchman")
			}
			g := f.grantOf(t, id)
			assert.Empty(t, g.GrantedAt)
			assert.Empty(t, g.GrantedDomains)
			assert.Equal(t, []string{browserwire.CmdEnsure, browserwire.CmdEnsure}, f.desk.Cmds())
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
		})
	}
}
