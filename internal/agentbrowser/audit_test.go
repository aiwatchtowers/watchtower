package agentbrowser

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/browserwire"
	"watchtower/internal/browserwire/wiretest"
	"watchtower/internal/logcanary"
)

// BROWSER-03 and FILES-01: one audit row per verb, carrying the host and
// sizes only; neither rows nor logs carry page text, a script, the typed
// text or a query string.
func TestBROWSER03_OneAuditRowPerCallNoContent(t *testing.T) {
	c := logcanary.Text
	f := newCLI(t)
	grant := f.granted(t, optNone, "example.com")
	f.desk.Answer(browserwire.CmdOpen, map[string]string{"url": "https://example.com/" + c("url.path"), "title": c("page.title")})
	f.desk.Answer(browserwire.CmdRead, map[string]any{"text": c("page.text"), "total_chars": 9})
	f.desk.Answer(browserwire.CmdAct, map[string]any{"url": "https://example.com/" + c("url.path"), "title": c("page.title"), "changed": true})
	f.desk.Answer(browserwire.CmdEval, map[string]string{"json": c("page.value")})
	f.desk.On(browserwire.CmdScreenshot, func(json.RawMessage) (any, *browserwire.Error) {
		return nil, &browserwire.Error{Code: browserwire.CodeFailed, Message: c("shot.error")}
	})
	f.signinPanel(t)
	text := c("typed.text")
	calls := []struct {
		verb, host string
		args       VerbArgs
		ok         bool
	}{
		{VerbOpen, "example.com", VerbArgs{URL: "https://example.com/p?q=" + c("url.query")}, true},
		{VerbOpen, "notexample.com", VerbArgs{URL: "https://notexample.com/?q=" + c("url.query")}, false},
		{VerbRead, "", VerbArgs{Find: c("find")}, true},
		{VerbAct, "", VerbArgs{Ref: "o1", Action: "type", Text: &text}, true},
		{VerbEval, "", VerbArgs{JS: c("eval.js")}, true},
		{VerbScreenshot, "", VerbArgs{}, false},
		{VerbLogin, "example.com", VerbArgs{Host: "example.com"}, true},
	}
	for _, call := range calls {
		res, err := f.run(t, call.verb, call.args)
		require.Equal(t, call.ok, err == nil, "%s: %v", call.verb, err)
		if call.verb == VerbRead {
			require.Contains(t, res.Text, c("page.text"), "the page text reached the agent, so the checks below test it")
		}
	}
	rows := f.audit(t)
	require.Len(t, rows, len(calls))
	for i, r := range rows {
		assert.Equal(t, calls[i].verb, r.Tool)
		assert.Equal(t, calls[i].host, r.Host)
		assert.Equal(t, new(calls[i].ok), r.OK, r.Tool)
		assert.Equal(t, f.session, r.SessionID)
		assert.Equal(t, grant, r.AskID)
		assert.Positive(t, r.BytesOut, r.Tool)
	}
	var leaks int
	require.NoError(t, f.d.QueryRow(`SELECT COUNT(*) FROM browser_audit WHERE tool LIKE '%' || ? || '%' OR host LIKE '%' || ? || '%'`,
		logcanary.Marker, logcanary.Marker).Scan(&leaks))
	assert.Zero(t, leaks)
	f.sink.AssertClean(t)
}

// F5 and F2: the row is there, unfinished, while the call runs, and stays so
// when the call ends with its process or its Desktop.
func TestBrowserAudit_UnfinishedRow(t *testing.T) {
	for name, drop := range map[string]bool{"the CLI is stopped": false, "Watchtower closes": true} {
		t.Run(name, func(t *testing.T) {
			f := newCLI(t)
			f.granted(t, optNone, "example.com")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			f.desk.On(browserwire.CmdRead, func(json.RawMessage) (any, *browserwire.Error) {
				rows := f.audit(t)
				if assert.Len(t, rows, 1, "the row is written before the browser is asked") {
					assert.Nil(t, rows[0].OK)
				}
				if drop {
					return nil, wiretest.Drop
				}
				cancel()
				<-ctx.Done()
				return nil, wiretest.Drop
			})
			_, err := Run(ctx, f.deps, f.key(), VerbRead, VerbArgs{})
			require.Error(t, err)
			rows := f.audit(t)
			require.Len(t, rows, 1)
			assert.Nil(t, rows[0].OK)
			assert.Zero(t, rows[0].BytesOut)
		})
	}
}

// A call that got no answer in time has no known outcome: the page may have
// done it. One the Desktop says it never ran has one.
func TestBrowserAudit_TimeoutHasNoOutcome(t *testing.T) {
	for name, tc := range map[string]struct {
		refusal browserwire.Error
		known   bool
	}{
		"the outcome is unknown": {browserwire.Error{Code: browserwire.CodeTimeout, Message: "the page did not answer in time"}, false},
		"it never ran":           {browserwire.Error{Code: browserwire.CodeTimeout, Message: "this one did not run", NotRun: true}, true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newCLI(t)
			f.granted(t, optNone, "example.com")
			f.desk.On(browserwire.CmdAct, func(json.RawMessage) (any, *browserwire.Error) { return nil, &tc.refusal })
			_, err := f.run(t, VerbAct, VerbArgs{Ref: "o1", Action: "click"})
			requireWireCode(t, err, browserwire.CodeTimeout)
			rows := f.audit(t)
			require.Len(t, rows, 1)
			if !tc.known {
				assert.Nil(t, rows[0].OK)
				return
			}
			if assert.NotNil(t, rows[0].OK) {
				assert.False(t, *rows[0].OK)
			}
		})
	}
}

// A call whose row cannot be written does not run.
func TestBrowserAudit_NoRowNoCall(t *testing.T) {
	f := newCLI(t)
	f.granted(t, optNone, "example.com")
	f.desk.Answer(browserwire.CmdRead, map[string]any{"text": "hi", "total_chars": 2})
	_, err := f.d.Exec(`CREATE TRIGGER no_audit BEFORE INSERT ON browser_audit BEGIN SELECT RAISE(ABORT, 'no'); END`)
	require.NoError(t, err)
	_, err = f.run(t, VerbRead, VerbArgs{})
	requireWireCode(t, err, browserwire.CodeFailed)
	assert.Contains(t, err.Error(), "audit")
	assert.NotContains(t, f.desk.Cmds(), browserwire.CmdRead)
}
