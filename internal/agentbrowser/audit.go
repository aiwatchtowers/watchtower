package agentbrowser

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"watchtower/internal/db"
)

// The audit: one browser_audit row per tool call — the tool, the host it
// worked on (never a path or query string), the size of what it returned
// and whether it succeeded — ids and sizes only, never page text
// (FILES-01). `watchtower browser log --session N` prints it.

// audit appends the row of one call. A failed write is logged by id and
// the call's result still goes back: the audit must not take the browser
// down with a busy database.
func (s *Server) audit(tool string, args map[string]any, askID int64, res *mcp.CallToolResult) {
	row := db.BrowserAuditRow{
		SessionID: s.cfg.SessionID, AskID: askID, Tool: tool,
		Host: s.auditHost(tool, args), BytesOut: int64(resultSize(res)), OK: new(!res.IsError), CreatedAt: s.now(),
	}
	ctx, cancel := context.WithTimeout(context.Background(), dbWriteTimeout)
	defer cancel()
	if err := s.cfg.DB.InsertBrowserAudit(ctx, row); err != nil {
		s.logf("audit row of %s (ask #%d) not written: %v", tool, askID, err)
	}
}

// auditHost is where a call worked: the requested host for a navigation
// or a sign-in, else the page's host after the call ("" without one).
func (s *Server) auditHost(tool string, args map[string]any) string {
	switch tool {
	case NavigateTool:
		return hostOf(navigateURL(argString(args, "url")))
	case toolLogin:
		if d, err := grantDomain(argString(args, "domain")); err == nil {
			return d
		}
		return ""
	}
	if g := s.current(); g != nil {
		return hostOf(g.l.PageURL())
	}
	return ""
}

// resultSize is the bytes of a result's content: its text, an image's
// data.
func resultSize(res *mcp.CallToolResult) int {
	n := 0
	for _, c := range res.Content {
		switch c := c.(type) {
		case *mcp.TextContent:
			n += len(c.Text)
		case *mcp.ImageContent:
			n += len(c.Data)
		}
	}
	return n
}
