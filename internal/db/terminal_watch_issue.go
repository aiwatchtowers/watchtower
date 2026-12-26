package db

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"watchtower/internal/agentkind"
)

// Watch issues (migration 00175): why the session host's codex rollout watch
// cannot read a working codex row's rollout (spec 2026-11-05 §3.5). The class
// only; never a path (FILES-01).
const (
	WatchIssueMissing    = "missing"
	WatchIssuePermission = "permission"
	WatchIssueCompressed = "compressed"
	WatchIssueUnreadable = "unreadable"
)

// WatchIssueLost is what a session whose plugin lost its events shows
// (EventsLost) on every surface and to an automation. It is never stored.
const WatchIssueLost = "lost"

// EventsLost reports whether a session of kind with the stored
// agent_watch_issue issue lost its events in this run: its plugin no longer
// hears the agent, so whether it works, is idle or waits at a dialog is not
// known, and no line may go in (sessionstate.MayShowDialog). It is the one
// reader of the stored pair; everything else asks WatchIssueCode or
// sessionstate.EventsLost.
//
// The stored code is `unreadable` because the column's CHECK takes only the
// rollout watch's four, and the pair is free: SetAgentWatchIssue never
// writes a kind whose hooks a plugin of ours runs. MarkHookPluginLost sets
// it, and only a new run (StartHookPluginRun) clears it. The Swift twin is
// SessionAgentStateRow.eventsLost.
func EventsLost(kind, issue string) bool {
	return issue == WatchIssueUnreadable && agentkind.Kind(kind).HookPlugin()
}

// WatchIssueSilent is what a hook-plugin session shows for a stored `missing`:
// it has no log to miss, the session host stopped the run because its plugin
// did not answer (RecordPluginStop, the pair's one writer). Never stored.
const WatchIssueSilent = "silent"

// WatchIssueCode is the code a session of kind with the stored issue shows:
// WatchIssueLost when its events are lost, WatchIssueSilent when its plugin
// did not answer, else issue itself. The Swift twin is
// SessionAgentStateRow.watchIssueCode.
func WatchIssueCode(kind, issue string) string {
	if EventsLost(kind, issue) {
		return WatchIssueLost
	}
	if issue == WatchIssueMissing && agentkind.Kind(kind).HookPlugin() {
		return WatchIssueSilent
	}
	return issue
}

// validWatchIssue says issue is one of the four classes.
func validWatchIssue(issue string) bool {
	switch issue {
	case WatchIssueMissing, WatchIssuePermission, WatchIssueCompressed, WatchIssueUnreadable:
		return true
	}
	return false
}

// SetAgentWatchIssue marks terminal row seen.ID as not watched for issue,
// stamped at: only over a row of one of kinds (the rollout-watched agents,
// sessionagent.RolloutWatchKinds: the db package names no agent) that
// reads `working`, is not finished
// and carries no failure (a failure the pull read wins), only while the row
// still holds the session id, transcript path and state stamp the verdict
// was read off (a hook that moved the row in between re-arms the watch, so
// an old verdict never lands on the new snapshot), and only when the stored
// issue differs, so a repeat is false and a caller logs one line per row and
// issue. A kind whose hooks a plugin of ours runs is never written, whatever
// kinds holds: a stored issue of it means its events are lost (EventsLost).
func (db *DB) SetAgentWatchIssue(seen CodexWatchRow, issue string, at time.Time, kinds []string) (bool, error) {
	id := seen.ID
	if !validWatchIssue(issue) {
		return false, fmt.Errorf("terminal session %d: unknown watch issue %q", id, issue)
	}
	if len(kinds) == 0 {
		return false, nil
	}
	var stateAt any
	if !seen.StateAt.IsZero() {
		stateAt = AgentStateStamp(seen.StateAt)
	}
	args := []any{issue, AgentStateStamp(at), id}
	for _, k := range kinds {
		args = append(args, k)
	}
	args = append(args, issue, nullRunText(seen.SessionID), nullRunText(seen.TranscriptPath), stateAt)
	res, err := db.Exec(`UPDATE terminal_sessions SET agent_watch_issue = ?, agent_watch_issue_at = ?
		WHERE id = ? AND kind IN (?`+strings.Repeat(", ?", len(kinds)-1)+`) AND agent_state = 'working' AND finished_at IS NULL
		  AND kind NOT IN `+agentkind.SQLHookPlugins()+` AND agent_failed_at IS NULL AND agent_watch_issue IS NOT ?
		  AND agent_session_id IS ? AND agent_transcript_path IS ? AND agent_state_at IS ?`, args...)
	if err != nil {
		return false, fmt.Errorf("setting terminal session %d watch issue: %w", id, err)
	}
	return rowsChanged(res, fmt.Sprintf("setting terminal session %d watch issue", id))
}

// ClearAgentWatchIssue clears row id's watch issue: the next hook event of
// the row says the agent is heard again, and the watch re-arms. false when
// there was none. Every codex hook calls it and the issue is almost always
// unset, so it reads first and takes the write lock only to clear one. Never
// the mark of lost events (EventsLost): a hook under way when the plugin gave
// up says nothing about the ones after it, so only a new run clears that.
func (db *DB) ClearAgentWatchIssue(id int64) (bool, error) {
	var set bool
	err := db.QueryRow(`SELECT agent_watch_issue IS NOT NULL AND kind NOT IN `+agentkind.SQLHookPlugins()+`
		FROM terminal_sessions WHERE id = ?`, id).Scan(&set)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !set) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading terminal session %d watch issue: %w", id, err)
	}
	res, err := db.Exec(`UPDATE terminal_sessions SET agent_watch_issue = NULL, agent_watch_issue_at = NULL
		WHERE id = ? AND agent_watch_issue IS NOT NULL AND kind NOT IN `+agentkind.SQLHookPlugins(), id)
	if err != nil {
		return false, fmt.Errorf("clearing terminal session %d watch issue: %w", id, err)
	}
	return rowsChanged(res, fmt.Sprintf("clearing terminal session %d watch issue", id))
}

// CodexWatchRow is what the session host's rollout watch reads of a row on
// each tick.
type CodexWatchRow struct {
	ID             int64
	WorkbenchID    int64
	Kind           string // terminal_sessions.kind
	State          string // agent_state; "" = none
	StateAt        time.Time
	ApprovalTurnID string // Codex turn recorded by the PermissionRequest hook in this run
	Finished       bool
	Failed         bool // agent_failed_at is set
	SessionID      string
	TranscriptPath string
	WatchIssue     string // "" = none
}

// GetCodexWatchRow reads row id for the rollout watch;
// ErrTerminalSessionNotFound when it is gone.
func (db *DB) GetCodexWatchRow(id int64) (CodexWatchRow, error) {
	var (
		r                                CodexWatchRow
		wb                               sql.NullInt64
		state, stateAt, sid, path, issue sql.NullString
	)
	err := db.QueryRow(`SELECT project_id, kind, agent_state, agent_state_at, finished_at IS NOT NULL,
		agent_failed_at IS NOT NULL, agent_session_id, agent_transcript_path, agent_watch_issue,
		COALESCE(`+approvalTurnExpr+`, '')
		FROM terminal_sessions WHERE id = ?`, id).
		Scan(&wb, &r.Kind, &state, &stateAt, &r.Finished, &r.Failed, &sid, &path, &issue, &r.ApprovalTurnID)
	if errors.Is(err, sql.ErrNoRows) {
		return r, ErrTerminalSessionNotFound
	}
	if err != nil {
		return r, fmt.Errorf("reading terminal session %d for the watch: %w", id, err)
	}
	r.ID, r.WorkbenchID = id, wb.Int64
	r.State, r.SessionID, r.TranscriptPath, r.WatchIssue = state.String, sid.String, path.String, issue.String
	r.StateAt = parsedStampOrZero(stateAt)
	return r, nil
}
