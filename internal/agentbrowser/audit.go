package agentbrowser

import (
	"context"
	"errors"

	"watchtower/internal/browserwire"
	"watchtower/internal/db"
)

// The audit (BROWSER-03): one browser_audit row per verb, written here and
// nowhere else in Go — the verb, the host it named (never a path or query
// string), the size of what it returned and whether it succeeded; ids and
// sizes only, never page text (FILES-01). The row of a call that reaches a
// grant is written before the browser is asked, with no outcome, and
// finished after; `watchtower browser log` prints one that never was as
// "unfinished".

// auditRow is the call's row without an outcome.
func (c *call) auditRow(askID int64) db.BrowserAuditRow {
	return db.BrowserAuditRow{SessionID: c.sessionID, ConversationID: c.conversationID, ConnectRun: c.connectRun, AskID: askID,
		Tool: c.verb, Host: c.host, CreatedAt: c.deps.Now()}
}

// auditRefusal writes the whole row of a call refused before it reached a
// grant. A failed write is logged: the refusal stands either way.
func (c *call) auditRefusal(ctx context.Context, askID int64, refusal error) {
	row := c.auditRow(askID)
	row.OK, row.BytesOut = new(false), int64(len(refusal.Error()))
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dbWriteTimeout)
	defer cancel()
	if err := c.deps.DB.InsertBrowserAudit(ctx, row); err != nil {
		c.deps.Logf("agentbrowser: audit row of %s (ask #%d) not written (%s)", c.verb, askID, errKind(err))
	}
}

// startAudit writes the row of a call about to run. A call that cannot be
// audited does not run.
func (c *call) startAudit(ctx context.Context, askID int64) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, dbWriteTimeout)
	defer cancel()
	id, err := c.deps.DB.StartBrowserAudit(ctx, c.auditRow(askID))
	if err != nil {
		c.deps.Logf("agentbrowser: audit row of %s (ask #%d) not written (%s): the call did not run", c.verb, askID, errKind(err))
		return 0, &browserwire.Error{Code: browserwire.CodeFailed, Message: "the call could not be written to the audit log, so it did not run; try again"}
	}
	return id, nil
}

// finishAudit writes the outcome of row id. A call whose process was
// stopped, whose Desktop closed (F2) or that got no answer in time (a connect
// login's cut command too) has none: its row stays unfinished. A timeout or a close before the command ran has one. A
// failed write is logged and leaves the row unfinished too.
func (c *call) finishAudit(ctx context.Context, id int64, res Result, callErr error) {
	if ctx.Err() != nil || c.cut || outcomeUnknown(callErr) {
		return
	}
	out := res.Text
	if callErr != nil {
		out = callErr.Error()
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dbWriteTimeout)
	defer cancel()
	if err := c.deps.DB.FinishBrowserAudit(wctx, id, callErr == nil, int64(len(out))); err != nil {
		c.deps.Logf("agentbrowser: audit row #%d of %s not finished (%s)", id, c.verb, errKind(err))
	}
}

// outcomeUnknown reports a call that may or may not have done its work. A
// closed browser or a timeout leaves it unknown, unless the Desktop says the
// call never ran (an eval whose question Stop withdrew): that is a refusal.
func outcomeUnknown(err error) bool {
	var we *browserwire.Error
	if !errors.As(err, &we) {
		return false
	}
	return (we.Code == browserwire.CodeClosed || we.Code == browserwire.CodeTimeout) && !we.NotRun
}

// codeOf is the *browserwire.Error code in err, "" without one.
func codeOf(err error) string {
	var we *browserwire.Error
	if errors.As(err, &we) {
		return we.Code
	}
	return ""
}
