package inboxfeed

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/tower/api"
)

// The built-ins whose rows shape the feed (builtin.Entry ids).
const (
	waitingForMeBuiltinID  = "waiting-for-me"
	needsApprovalBuiltinID = "needs-approval"
)

// waitingForMeFeatureID is Waiting for me's feature (builtin.Entry
// FeatureIDs): attention detection, config key inbox.enabled.
const waitingForMeFeatureID = "secretary-inbox"

// openMessageLimit is how many open messages the Messages entry lists and
// counts (InboxQueries.openMessageLimit).
const openMessageLimit = 200

// counts is each folder's own count (InboxFolderCounts.counts): its legacy
// count, plus, outside Needs approval, each artifact's share.
func counts(t tree, artifacts map[int64][]output, refs map[int64][]ref, waits map[ref]bool, legacy map[int64]int) map[int64]int {
	out := map[int64]int{}
	for _, f := range t.folders {
		n := legacy[f.ID]
		if f.Kind != api.FolderApprovals {
			for _, o := range artifacts[f.ID] {
				n += artifactCount(o, refs[o.ID], waits)
			}
		}
		out[f.ID] = n
	}
	return out
}

// waitingCounts is the part of each folder's count that waits on the owner
// (spec §4.2): the open approvals in Needs approval (the root on a tree
// without it), plus, outside Needs approval, the artifacts' rows whose
// record waits. An unread plain artifact, an idea to judge, an unread
// message or briefing and a failed built-in move count but do not wait.
func waitingCounts(t tree, artifacts map[int64][]output, refs map[int64][]ref, waits map[ref]bool, approvals int) map[int64]int {
	out := map[int64]int{}
	for _, f := range t.folders {
		if f.Kind == api.FolderApprovals {
			continue
		}
		for _, o := range artifacts[f.ID] {
			out[f.ID] += waitingRows(refs[o.ID], waits)
		}
	}
	out[t.approvalsID()] += approvals
	return out
}

// waitingOlderCounts is the part of each folder's waiting count that is
// older (waitingCounts over the same inputs): the older open approvals
// (olderApprovals) in Needs approval (the root on a tree without it), plus,
// outside Needs approval, the artifacts' waiting rows whose record is older.
func waitingOlderCounts(t tree, artifacts map[int64][]output, refs map[int64][]ref, waits, older map[ref]bool,
	olderApprovals int,
) map[int64]int {
	out := map[int64]int{}
	for _, f := range t.folders {
		if f.Kind == api.FolderApprovals {
			continue
		}
		for _, o := range artifacts[f.ID] {
			out[f.ID] += olderRows(refs[o.ID], waits, older)
		}
	}
	out[t.approvalsID()] += olderApprovals
	return out
}

// olderRows counts the refs that wait on the owner and are older.
func olderRows(refs []ref, waits, older map[ref]bool) int {
	n := 0
	for _, r := range refs {
		if waits[r] && older[r] {
			n++
		}
	}
	return n
}

// artifactCount is one artifact's share of its folder's count: 1 while
// unread when its document has no row ref, else its rows that wait on the
// owner, whatever its read state.
func artifactCount(o output, refs []ref, waits map[ref]bool) int {
	if len(refs) == 0 {
		if o.Unread {
			return 1
		}
		return 0
	}
	return waitingRows(refs, waits)
}

// waitingRows counts the refs that wait on the owner.
func waitingRows(refs []ref, waits map[ref]bool) int {
	n := 0
	for _, r := range refs {
		if waits[r] {
			n++
		}
	}
	return n
}

// ideaAwaitsVerdict is an idea (a chat-born decision too) that waits for the
// owner's verdict. The root's count subtracts the older ones readIdeas finds,
// so both must ask the same.
const ideaAwaitsVerdict = `(status = 'proposed' OR needs_review = 1) AND (kind != 'decision' OR chat_born = 1)`

// legacyCounts are the badge's terms from before the folders, by the folder
// that shows them now (ActionStripViewModel.legacyCounts): Needs approval
// (the root on a tree without it) counts the actions that wait on the
// owner, the due reminders and the built-in upgrade notices; the root counts
// the ideas awaiting a verdict, the unread open messages while the Messages
// entry stands in for Waiting for me, and 1 while the latest briefing is
// today's (the client's today) and unread: a past unread day never counts
// (plan P7, spec C2). olderIdeas of the ideas awaiting a verdict are older
// than the fresh start (legacy.olderIdeasToJudge) and leave the root's count.
func legacyCounts(ctx context.Context, tx *sql.Tx, t tree, now time.Time, today string, messagesStandIn bool,
	notices, olderIdeas int,
) (map[int64]int, error) {
	nowUTC := now.UTC().Format(stampLayout)
	queries := []struct {
		name string
		sql  string
		args []any
		root bool
	}{
		{"actions", `SELECT COUNT(*) FROM agent_actions WHERE ` + db.AwaitingOwnerClause(), nil, false},
		{"reminders", `SELECT COUNT(*) FROM reminders WHERE status = 'pending' AND remind_at <= ?`, []any{nowUTC}, false},
		{"ideas", `SELECT COUNT(*) FROM ideas WHERE ` + ideaAwaitsVerdict, nil, true},
		{"briefing", `SELECT COUNT(*) FROM (SELECT date, read_at FROM briefings ORDER BY created_at DESC, id DESC LIMIT 1)
			WHERE date = ? AND (read_at IS NULL OR read_at = '')`, []any{today}, true},
	}
	if messagesStandIn {
		queries = append(queries, struct {
			name string
			sql  string
			args []any
			root bool
		}{"messages", `SELECT COUNT(*) FROM (SELECT read_at FROM inbox_items WHERE ` + db.OpenInboxClause() + `
			ORDER BY ` + db.OpenInboxOrder + ` LIMIT ?) WHERE read_at IS NULL OR read_at = ''`,
			[]any{nowUTC, openMessageLimit}, true})
	}
	root, approvals := -olderIdeas, notices
	for _, q := range queries {
		var n int
		if err := tx.QueryRowContext(ctx, q.sql, q.args...).Scan(&n); err != nil {
			return nil, fmt.Errorf("inboxfeed: counting the %s: %w", q.name, err)
		}
		if q.root {
			root += n
		} else {
			approvals += n
		}
	}
	out := map[int64]int{t.root().ID: root}
	out[t.approvalsID()] += approvals
	return out, nil
}

// waitingForMe is the waiting-for-me built-in's place in the root
// (InboxFolderQueries.waitingForMe, WaitingForMeState).
type waitingForMe struct {
	// automationID is its row; 0 before it is indexed.
	automationID int64
	// standIn: the Messages entry stands in for it — before its first
	// successful run and after a failed one, or while the daemon stopped it.
	standIn bool
	// turnedOff: the owner turned it off (its row disabled with no reason):
	// neither its artifacts nor the Messages entry show or count.
	turnedOff bool
}

// hides reports whether automation's artifacts leave the root: Waiting for
// me's own while the Messages entry stands in or it is turned off.
func (w waitingForMe) hides(automation int64) bool {
	return w.automationID != 0 && automation == w.automationID && (w.standIn || w.turnedOff)
}

// readWaitingForMe reads the built-in's state (InboxFolderQueries.waitingForMe).
// featureOn is attention detection's switch. Turned off, nothing is shown
// and nothing counts: the switch off, or the row disabled with no
// disabled_reason. The owner's off wins over a daemon stop (a row with a
// disabled_reason), which SetBuiltinEnabled leaves unchanged. Stopped while
// the switch is on, it is a failed run: the Messages entry stands in.
func readWaitingForMe(ctx context.Context, tx *sql.Tx, featureOn bool) (waitingForMe, error) {
	var id int64
	var enabled bool
	var reason string
	err := tx.QueryRowContext(ctx, `SELECT id, enabled, disabled_reason FROM automations WHERE builtin_id = ?`,
		waitingForMeBuiltinID).Scan(&id, &enabled, &reason)
	if errors.Is(err, sql.ErrNoRows) {
		return waitingForMe{standIn: featureOn, turnedOff: !featureOn}, nil
	}
	if err != nil {
		return waitingForMe{}, fmt.Errorf("inboxfeed: reading Waiting for me: %w", err)
	}
	stopped := reason != ""
	if !featureOn || (!enabled && !stopped) {
		return waitingForMe{automationID: id, turnedOff: true}, nil
	}
	if stopped {
		return waitingForMe{automationID: id, standIn: true}, nil
	}
	var status string
	err = tx.QueryRowContext(ctx, `SELECT status FROM automation_runs
		WHERE automation_id = ? AND trigger != 'dry_run' AND status NOT IN ('queued', 'running', 'waiting')
		ORDER BY id DESC LIMIT 1`, id).Scan(&status)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return waitingForMe{}, fmt.Errorf("inboxfeed: reading Waiting for me's last run: %w", err)
	}
	return waitingForMe{automationID: id, standIn: status != "succeeded"}, nil
}

// ref is a list row's record (InboxRef).
type ref struct {
	Kind api.RefKind
	ID   int64
}

// refKinds are the ref kinds a stored document's row may carry (the Kit's
// ArtifactRefKind as InboxRef reads it).
var refKinds = map[api.RefKind]bool{
	api.RefInboxItem: true, api.RefTrack: true, api.RefIdea: true, api.RefReminder: true, api.RefAction: true,
}

// blockTypes are the block types the Kit's v1 decoder reads.
var blockTypes = map[string]bool{
	"heading": true, "text": true, "list": true, "table": true,
	"person": true, "metrics": true, "link": true, "actions": true,
}

// refsOf is every list row's ref of a stored document, in document order
// (InboxRef.refs): none for a document the Kit marks unreadable — not JSON,
// another version, no blocks array, a block that is not an object or has
// an unknown type, a list without rows, a row that is not an object or has
// no title, a malformed ref.
func refsOf(blocksJSON string) []ref {
	if blocksJSON == "" {
		return nil
	}
	var doc map[string]json.RawMessage
	if json.Unmarshal([]byte(blocksJSON), &doc) != nil {
		return nil
	}
	if v, ok := jsonInt(doc["v"]); !ok || v != 1 {
		return nil
	}
	var blocks []json.RawMessage
	if json.Unmarshal(doc["blocks"], &blocks) != nil || blocks == nil {
		return nil
	}
	var out []ref
	for _, raw := range blocks {
		var block map[string]json.RawMessage
		if json.Unmarshal(raw, &block) != nil || block == nil {
			return nil
		}
		var typ string
		if json.Unmarshal(block["type"], &typ) != nil || !blockTypes[typ] {
			return nil
		}
		if typ != "list" {
			continue
		}
		var rows []json.RawMessage
		if json.Unmarshal(block["rows"], &rows) != nil || rows == nil {
			return nil
		}
		for _, rawRow := range rows {
			r, ok, valid := rowRef(rawRow)
			if !valid {
				return nil
			}
			if ok {
				out = append(out, r)
			}
		}
	}
	return out
}

// rowText is a list row's own words.
type rowText struct{ Title, Subtitle string }

// rowTexts is the title and subtitle of every list row that carries a ref,
// the first row winning for a ref listed twice. It reads leniently: a
// document refsOf calls unreadable has no refs, so none of its texts is
// ever looked up.
func rowTexts(blocksJSON string) map[ref]rowText {
	var doc struct {
		Blocks []struct {
			Type string          `json:"type"`
			Rows json.RawMessage `json:"rows"`
		} `json:"blocks"`
	}
	if blocksJSON == "" || json.Unmarshal([]byte(blocksJSON), &doc) != nil {
		return nil
	}
	out := map[ref]rowText{}
	for _, b := range doc.Blocks {
		if b.Type != "list" {
			continue
		}
		var rows []json.RawMessage
		if json.Unmarshal(b.Rows, &rows) != nil {
			continue
		}
		for _, raw := range rows {
			r, ok, valid := rowRef(raw)
			if !ok || !valid {
				continue
			}
			var words struct {
				Title    string `json:"title"`
				Subtitle string `json:"subtitle"`
			}
			if json.Unmarshal(raw, &words) != nil {
				continue
			}
			if _, dup := out[r]; !dup {
				out[r] = rowText{Title: words.Title, Subtitle: words.Subtitle}
			}
		}
	}
	return out
}

// rowRef reads one list row: its ref (ok false for none) and whether the
// row is readable at all.
func rowRef(raw json.RawMessage) (r ref, ok, valid bool) {
	var row map[string]json.RawMessage
	if json.Unmarshal(raw, &row) != nil || row == nil {
		return ref{}, false, false
	}
	var title string
	if json.Unmarshal(row["title"], &title) != nil || title == "" {
		return ref{}, false, false
	}
	value, has := row["ref"]
	if !has || string(value) == "null" {
		return ref{}, false, true
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(value, &obj) != nil || obj == nil {
		return ref{}, false, false
	}
	var kind string
	if json.Unmarshal(obj["kind"], &kind) != nil || !refKinds[api.RefKind(kind)] {
		return ref{}, false, false
	}
	id, isInt := jsonInt(obj["id"])
	if !isInt || id <= 0 {
		return ref{}, false, false
	}
	return ref{Kind: api.RefKind(kind), ID: id}, true, true
}

// jsonInt reads a JSON integer: a number with no fraction that fits int64,
// never a bool or a string.
func jsonInt(raw json.RawMessage) (int64, bool) {
	s := strings.TrimSpace(string(raw))
	if s == "" || (s[0] != '-' && (s[0] < '0' || s[0] > '9')) {
		return 0, false
	}
	var f float64
	if json.Unmarshal(raw, &f) != nil || f != float64(int64(f)) {
		return 0, false
	}
	return int64(f), true
}

// ideaSnoozedClause is InboxRefState.ideaSnoozed in SQL: snooze_until is ""
// (none), an owner-local yyyy-MM-dd (snoozed while it is after today, the
// first `?`) or an RFC 3339 time (snoozed while after now, the second);
// anything else reads as not snoozed, so the idea is never lost.
const ideaSnoozedClause = `(snooze_until != '' AND (
	(length(snooze_until) = 10 AND date(snooze_until) IS NOT NULL AND snooze_until > ?)
	OR (length(snooze_until) != 10 AND julianday(snooze_until) IS NOT NULL
		AND julianday(snooze_until) > julianday(?))))`
