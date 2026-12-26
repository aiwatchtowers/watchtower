package conformance

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"time"

	"watchtower/internal/agentlog"
	"watchtower/internal/agentlogdb"
	"watchtower/internal/db"
	"watchtower/internal/harness"
)

// The analytics cells hold a module whose conversations are exported from its
// CLI (agentlog.AnalyticsPuller) to what the scanner relies on. A module read
// from transcript files has no such cells: the file scanner and its tests
// stay what covers it.
//
// The recorded exports are analytics/<conversation id>.json, the first by
// name the conversation to import and the others its sub-agents'.

// analyticsFolder is the workbench folder the recorded exports ran in.
const analyticsFolder = "/work/acme"

// pulledAnalyticsCells: cell analytics/sessions-to-import, analytics/import (the
// rows analytics/golden/rows.json pins, the cursors moved),
// analytics/import-again (nothing after those cursors) and
// analytics/export-failure (an error, no cursor).
func pulledAnalyticsCells(id harness.ID, p agentlog.AnalyticsPuller, fx Fixtures, tmp string) ([]cell, []golden) {
	pick := cell{id: "analytics/sessions-to-import", status: sessionsToImportStatus(p)}
	first, again, failure := cell{id: "analytics/import"}, cell{id: "analytics/import-again"}, cell{id: "analytics/export-failure"}
	all := func() []cell { return []cell{pick, first, again, failure} }

	exports, err := filepath.Glob(filepath.Join(fx.Dir, "analytics", "*.json"))
	if err == nil && len(exports) == 0 {
		err = fmt.Errorf("no recorded export under %s", filepath.Join(fx.Dir, "analytics"))
	}
	if err == nil {
		tmp, err = filepath.Abs(filepath.Join(tmp, "analytics"))
	}
	if err == nil {
		err = os.MkdirAll(tmp, 0o755)
	}
	var good, bad string
	if err == nil {
		good, err = answering(tmp, exports)
	}
	if err == nil {
		bad = filepath.Join(tmp, "failing")
		err = os.WriteFile(bad, []byte("#!/bin/sh\nexit 1\n"), 0o755)
	}
	if err != nil {
		first.status, again.status, failure.status = err.Error(), err.Error(), err.Error()
		return all(), nil
	}
	session := strings.TrimSuffix(filepath.Base(exports[0]), ".json")
	run := func(bin string, cursors map[string]agentlogdb.AgentLogCursor) (*agentlog.ImportResult, error) {
		return p.Import(context.Background(), agentlog.ImportRequest{
			ImportCandidate: agentlog.ImportCandidate{SessionID: session, RowID: 1, Stamp: analyticsIdle},
			Env:             harness.Env{Overrides: map[harness.ID]harness.Override{id: {Binary: func() (string, error) { return bin, nil }}}},
			Cursors:         cursors, Folder: analyticsFolder,
			Owns:  func(dir string) bool { return dir == analyticsFolder },
			Ended: func() bool { return false }, Stop: func() bool { return false }, Now: func() time.Time { return analyticsIdle },
		})
	}
	var cursors map[string]agentlogdb.AgentLogCursor
	var gs []golden
	first.status, cursors, gs = importStatus(run, good, session, fx)
	again.status = "analytics/import does not pass"
	if first.status == statusPass {
		again.status = importAgainStatus(run, good, cursors)
	}
	failure.status = statusPass
	if res, err := run(bad, nil); err == nil {
		failure.status = fmt.Sprintf("a failed export gives no error, but %d conversation(s)", len(res.Conversations))
	}
	return all(), gs
}

type importRun func(bin string, cursors map[string]agentlogdb.AgentLogCursor) (*agentlog.ImportResult, error)

var analyticsIdle = time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)

// sessionsToImportStatus: a conversation is picked when its idle is newer
// than the one its cursor read, and only then.
func sessionsToImportStatus(p agentlog.AnalyticsPuller) string {
	for _, c := range []struct {
		name, state string
		read        time.Time
		want        bool
	}{
		{"idle, never read", "waiting", time.Time{}, true},
		{"idle after the cursor", "waiting", analyticsIdle.Add(-time.Second), true},
		{"idle, already read", "waiting", analyticsIdle, false},
		{"older than the cursor", "waiting", analyticsIdle.Add(time.Second), false},
		{"working", "working", time.Time{}, false},
	} {
		cursors := map[string]agentlogdb.AgentLogCursor{}
		if !c.read.IsZero() {
			cursors["ses_0000"] = agentlogdb.AgentLogCursor{SessionID: "ses_0000", IdleAt: agentlogdb.CursorStamp(c.read)}
		}
		got := p.SessionsToImport([]db.AgentConversation{{RowID: 1, SessionID: "ses_0000", Current: true, State: c.state,
			StateAt: analyticsIdle, FirstSeen: analyticsIdle.Add(-time.Hour)}}, cursors, analyticsIdle, func(int64) bool { return true })
		switch {
		case (len(got) == 1) != c.want:
			return fmt.Sprintf("%s: %d candidate(s)", c.name, len(got))
		case c.want && !got[0].Stamp.Equal(analyticsIdle):
			return c.name + ": the candidate's stamp is not the idle it was picked for"
		}
	}
	return statusPass
}

// importStatus reads the recorded conversation from its start.
func importStatus(run importRun, bin, session string, fx Fixtures) (string, map[string]agentlogdb.AgentLogCursor, []golden) {
	res, err := run(bin, nil)
	if err != nil {
		return "the import fails on the recorded export: " + err.Error(), nil, nil
	}
	if n := len(res.Conversations); n == 0 || res.Conversations[n-1].Next.SessionID != session {
		return "the imported conversation does not come last", nil, nil
	}
	cursors, events := map[string]agentlogdb.AgentLogCursor{}, 0
	for _, c := range res.Conversations {
		if c.Next.LastMessageID == "" || c.Next.IdleAt == "" {
			return "the cursor of " + c.Next.SessionID + " does not move", nil, nil
		}
		cursors[c.Next.SessionID] = c.Next
		events += len(c.Batch.Events)
	}
	if events == 0 {
		return "the recorded export gives no row", nil, nil
	}
	got, err := json.MarshalIndent(res.Conversations, "", "  ")
	if err != nil {
		return err.Error(), nil, nil
	}
	return statusPass, cursors, []golden{{path: filepath.Join(fx.Dir, "analytics", "golden", "rows.json"), got: append(got, '\n')}}
}

// importAgainStatus: from the cursors an import returned there is nothing
// left, and they do not move.
func importAgainStatus(run importRun, bin string, cursors map[string]agentlogdb.AgentLogCursor) string {
	res, err := run(bin, maps.Clone(cursors))
	if err != nil {
		return "the second import fails: " + err.Error()
	}
	for _, c := range res.Conversations {
		if n := len(c.Batch.Events); n > 0 {
			return fmt.Sprintf("the second import of %s gives %d row(s) again", c.Next.SessionID, n)
		}
		if c.Next.LastMessageID != cursors[c.Next.SessionID].LastMessageID {
			return "the second import moves the cursor of " + c.Next.SessionID
		}
	}
	return statusPass
}

// answering is a program that prints the export its arguments name.
func answering(dir string, exports []string) (string, error) {
	for _, e := range exports {
		raw, err := os.ReadFile(e)
		if err != nil {
			return "", err
		}
		if err := os.WriteFile(filepath.Join(dir, filepath.Base(e)), raw, 0o644); err != nil {
			return "", err
		}
	}
	bin := filepath.Join(dir, "cli")
	quoted := "'" + strings.ReplaceAll(dir, "'", `'\''`) + "'"
	return bin, os.WriteFile(bin, []byte("#!/bin/sh\nfor a in \"$@\"; do\n  [ -f "+quoted+"/\"$a\".json ] && exec /bin/cat "+quoted+"/\"$a\".json\ndone\nexit 1\n"), 0o755)
}
