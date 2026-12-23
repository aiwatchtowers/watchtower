package agentlogdb

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
)

// The daily history (migration 00005, spec
// docs/superpowers/specs/2026-12-15-agent-token-report-design.md §4) keeps a
// workbench's per-day agent spend and its instruction files' sizes for good:
// only the daemon's daily rollup writes agent_log_daily and
// agent_log_disk_snapshots, and nothing deletes from them (AGENTLOG-08).

// DailyRow is one agent_log_daily row: the api calls of one local day
// (YYYY-MM-DD) and agent of a workbench, the sessions that started that day,
// and the day's cost split by category (they sum to CostUSD). Sig is the
// signature the row was computed for (DaySignatures). A row with no calls
// is a marker: the day's events had a signature but no call fell inside the
// day when it was computed, and the marker settles the day until its
// signature changes.
type DailyRow struct {
	ProjectID                                                    int64
	Day, Agent                                                   string
	Sessions, Calls                                              int
	InputTokens, CacheReadTokens, CacheWriteTokens, OutputTokens int64
	CostUSD, CostWork, CostInstructions, CostTooling, CostOutput float64
	CostNotMeasured, CostWTTools, CostWTBrief                    float64
	Sig                                                          Signature
	WrittenAt                                                    string // RFC 3339 UTC
}

// DiskSnapshot is a workbench's CLAUDE.md and .claude/rules sizes on one day.
type DiskSnapshot struct {
	Day               string
	InstructionsBytes int64
	InstructionsLines int
	RulesBytes        int64
}

// DayAgent keys a day's signature.
type DayAgent struct{ Day, Agent string }

// Signature is what a day's api calls add up to: their count, cost and
// token sums (cache write = 5m + 1h), the sessions whose first api call
// falls on the day, and Parser, the sum over the calls of the parser
// version their transcript was read under (0 for a call past the file's
// read offset: a reparse in progress has not re-read it yet). A stored row
// whose signature differs from the events' (a late scan, a reprice, a
// reparse, an earlier call imported late that moves a session's first-call
// day) is recomputed. Parser is what a reparse that keeps the tokens
// changes: the day's category split also reads the tool result sizes,
// context inserts and baseline parts, which only a reparse rewrites for a
// day already read (an incremental read appends), and a file is re-read
// from its start, so a call re-read under the new version has every
// earlier event of its file re-read too. Results is what a later scan
// changes without a reparse: a tool result paired after the day was stored
// (a pending tool whose result arrives in the next slice or scan) fills
// result_bytes, which the growth split reads. It sums, over the tool calls
// whose result feeds one of the day's calls' growth (the session lane's
// first api call after the tool), result_bytes + 1 for a measured result
// and 0 for one not measured yet, so NULL → 0 bytes changes it too.
type Signature struct {
	Calls                                                        int
	Cost                                                         float64
	InputTokens, CacheReadTokens, CacheWriteTokens, OutputTokens int64
	Sessions                                                     int
	Parser                                                       int64
	Results                                                      int64
}

// Same reports whether two signatures match (costs within 1e-9).
func (s Signature) Same(o Signature) bool {
	return s.Calls == o.Calls && math.Abs(s.Cost-o.Cost) < 1e-9 &&
		s.InputTokens == o.InputTokens && s.CacheReadTokens == o.CacheReadTokens &&
		s.CacheWriteTokens == o.CacheWriteTokens && s.OutputTokens == o.OutputTokens && s.Sessions == o.Sessions &&
		s.Parser == o.Parser && s.Results == o.Results
}

// DaySignatures groups the workbench's api_call events by local day in loc
// and agent, for the days earlier than `before` (YYYY-MM-DD, exclusive: today). The
// day comes from ts parsed in Go, so it is the caller's zone; an event whose
// ts does not parse is skipped. A session counts on the day of its earliest
// api call (the rollup's rule), when that day is before before. Read in one
// read-only transaction that stops when ctx is done.
func (d *DB) DaySignatures(ctx context.Context, projectID int64, loc *time.Location, before string) (map[DayAgent]Signature, error) {
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("day signatures: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.QueryContext(ctx, `SELECT e.session_uuid, e.agent_id, e.ts, s.agent, e.cost_usd, e.input_tokens, e.cache_read_tokens,
			e.cache_write_5m_tokens + e.cache_write_1h_tokens, e.output_tokens,
			CASE WHEN e.src_offset < f.read_offset THEN f.parser_version ELSE 0 END
		FROM agent_log_events e JOIN agent_log_sessions s ON s.session_uuid = e.session_uuid
		LEFT JOIN agent_log_files f ON f.path = e.src_path
		WHERE s.project_id = ? AND e.kind = 'api_call'
		ORDER BY e.id`, projectID)
	if err != nil {
		return nil, fmt.Errorf("day signatures: %w", err)
	}
	defer rows.Close()
	out := map[DayAgent]Signature{}
	type first struct {
		at    time.Time
		agent string
	}
	firsts := map[string]first{} // session → its earliest api call
	type lane struct{ session, agentID string }
	type laneCall struct {
		at time.Time
		k  DayAgent
	}
	calls := map[lane][]laneCall{} // the calls of each session lane, for Results
	for rows.Next() {
		var session, agentID, ts, agent string
		var e Signature
		var parser sql.NullInt64 // NULL: the call's file has no row
		if err := rows.Scan(&session, &agentID, &ts, &agent, &e.Cost, &e.InputTokens, &e.CacheReadTokens, &e.CacheWriteTokens,
			&e.OutputTokens, &parser); err != nil {
			return nil, fmt.Errorf("day signatures: %w", err)
		}
		at, err := time.Parse(time.RFC3339Nano, ts)
		if err != nil {
			continue
		}
		if f, ok := firsts[session]; !ok || at.Before(f.at) {
			firsts[session] = first{at, agent}
		}
		day := at.In(loc).Format(time.DateOnly)
		if day >= before {
			continue
		}
		k := DayAgent{day, agent}
		calls[lane{session, agentID}] = append(calls[lane{session, agentID}], laneCall{at, k})
		s := out[k]
		s.Calls++
		s.Cost += e.Cost
		s.InputTokens += e.InputTokens
		s.CacheReadTokens += e.CacheReadTokens
		s.CacheWriteTokens += e.CacheWriteTokens
		s.OutputTokens += e.OutputTokens
		s.Parser += parser.Int64
		out[k] = s
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("day signatures: %w", err)
	}
	for _, f := range firsts {
		if day := f.at.In(loc).Format(time.DateOnly); day < before {
			k := DayAgent{day, f.agent}
			s := out[k]
			s.Sessions++
			out[k] = s
		}
	}
	for _, cs := range calls {
		slices.SortFunc(cs, func(a, b laneCall) int { return a.at.Compare(b.at) })
	}
	tools, err := tx.QueryContext(ctx, `SELECT e.session_uuid, e.agent_id, e.ts, COALESCE(e.result_bytes + 1, 0)
		FROM agent_log_events e JOIN agent_log_sessions s ON s.session_uuid = e.session_uuid
		WHERE s.project_id = ? AND e.kind = 'tool'`, projectID)
	if err != nil {
		return nil, fmt.Errorf("day signatures: %w", err)
	}
	defer tools.Close()
	for tools.Next() {
		var l lane
		var ts string
		var size int64
		if err := tools.Scan(&l.session, &l.agentID, &ts, &size); err != nil {
			return nil, fmt.Errorf("day signatures: %w", err)
		}
		at, err := time.Parse(time.RFC3339Nano, ts)
		if err != nil {
			continue
		}
		cs := calls[l] // the lane's calls before `before`, sorted by instant
		// The first call strictly after the tool: the call that issued it
		// shares its instant, and its result grows the next call's context.
		i, _ := slices.BinarySearchFunc(cs, at, func(c laneCall, t time.Time) int {
			if c.at.After(t) {
				return 1
			}
			return -1
		})
		if i < len(cs) {
			s := out[cs[i].k]
			s.Results += size
			out[cs[i].k] = s
		}
	}
	if err := tools.Err(); err != nil {
		return nil, fmt.Errorf("day signatures: %w", err)
	}
	return out, nil
}

// LocalDay is ts's local calendar day (YYYY-MM-DD) in loc; false when ts
// is not RFC 3339. Every day of the daily history is bucketed by this rule
// (the stored ts keeps the transcript's own spelling: "Z" or "+00:00",
// with or without a fraction).
func LocalDay(ts string, loc *time.Location) (string, bool) {
	t, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return "", false
	}
	return t.In(loc).Format(time.DateOnly), true
}

// StoredSignatures returns the signature every stored row of the workbench
// was computed for.
func (d *DB) StoredSignatures(projectID int64) (map[DayAgent]Signature, error) {
	out := map[DayAgent]Signature{}
	err := d.agentLogRows(`SELECT day, agent, sig_calls, sig_cost, sig_input_tokens, sig_cache_read_tokens,
		sig_cache_write_tokens, sig_output_tokens, sig_sessions, sig_parser, sig_results FROM agent_log_daily WHERE project_id = ?`,
		[]any{projectID}, func(r *sql.Rows) error {
			var k DayAgent
			var s Signature
			if err := r.Scan(&k.Day, &k.Agent, &s.Calls, &s.Cost, &s.InputTokens, &s.CacheReadTokens,
				&s.CacheWriteTokens, &s.OutputTokens, &s.Sessions, &s.Parser, &s.Results); err != nil {
				return err
			}
			out[k] = s
			return nil
		})
	if err != nil {
		return nil, fmt.Errorf("stored day signatures: %w", err)
	}
	return out, nil
}

// UpsertDaily writes rows (one day's, computed beforehand) in one write
// transaction, replacing the stored rows of the same project, day and agent.
// A row of a project that owns no session any more is skipped: an adoption
// that committed after the rollup read the day has moved that project's
// rows and sessions to the adopter, and writing the row back would count
// the day twice (the adopter's next pass recomputes it). The check runs in
// the write transaction, so it is serialised with the adoption's.
func (d *DB) UpsertDaily(rows []DailyRow) error {
	if len(rows) == 0 {
		return nil
	}
	err := d.withTx(func(tx *sql.Tx) error {
		owns := map[int64]bool{}
		for _, r := range rows {
			if _, ok := owns[r.ProjectID]; ok {
				continue
			}
			var has bool
			if err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM agent_log_sessions WHERE project_id = ?)`,
				r.ProjectID).Scan(&has); err != nil {
				return err
			}
			owns[r.ProjectID] = has
		}
		stmt, err := tx.Prepare(`INSERT INTO agent_log_daily (project_id, day, agent, sessions, calls,
			input_tokens, cache_read_tokens, cache_write_tokens, output_tokens,
			cost_usd, cost_work, cost_instructions, cost_tooling, cost_output, cost_not_measured, cost_wt_tools, cost_wt_brief,
			sig_calls, sig_cost, sig_input_tokens, sig_cache_read_tokens, sig_cache_write_tokens, sig_output_tokens, sig_sessions,
			sig_parser, sig_results, written_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(project_id, day, agent) DO UPDATE SET
			sessions = excluded.sessions, calls = excluded.calls,
			input_tokens = excluded.input_tokens, cache_read_tokens = excluded.cache_read_tokens,
			cache_write_tokens = excluded.cache_write_tokens, output_tokens = excluded.output_tokens,
			cost_usd = excluded.cost_usd, cost_work = excluded.cost_work, cost_instructions = excluded.cost_instructions,
			cost_tooling = excluded.cost_tooling, cost_output = excluded.cost_output,
			cost_not_measured = excluded.cost_not_measured, cost_wt_tools = excluded.cost_wt_tools,
			cost_wt_brief = excluded.cost_wt_brief, sig_calls = excluded.sig_calls, sig_cost = excluded.sig_cost,
			sig_input_tokens = excluded.sig_input_tokens, sig_cache_read_tokens = excluded.sig_cache_read_tokens,
			sig_cache_write_tokens = excluded.sig_cache_write_tokens, sig_output_tokens = excluded.sig_output_tokens,
			sig_sessions = excluded.sig_sessions, sig_parser = excluded.sig_parser, sig_results = excluded.sig_results, written_at = excluded.written_at`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, r := range rows {
			if !owns[r.ProjectID] {
				continue
			}
			if _, err := stmt.Exec(r.ProjectID, r.Day, r.Agent, r.Sessions, r.Calls,
				r.InputTokens, r.CacheReadTokens, r.CacheWriteTokens, r.OutputTokens,
				r.CostUSD, r.CostWork, r.CostInstructions, r.CostTooling, r.CostOutput, r.CostNotMeasured, r.CostWTTools, r.CostWTBrief,
				r.Sig.Calls, r.Sig.Cost, r.Sig.InputTokens, r.Sig.CacheReadTokens, r.Sig.CacheWriteTokens, r.Sig.OutputTokens,
				r.Sig.Sessions, r.Sig.Parser, r.Sig.Results, r.WrittenAt); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("upserting daily rows of %s: %w", rows[0].Day, err)
	}
	return nil
}

// SnapshotDisk stores the workbench's disk sizes for day unless that day
// already has one: the first snapshot of a day wins.
func (d *DB) SnapshotDisk(projectID int64, day string, s DiskSnapshot) error {
	_, err := d.Exec(`INSERT INTO agent_log_disk_snapshots (project_id, day, claude_md_bytes, claude_md_lines, rules_bytes)
		VALUES (?, ?, ?, ?, ?) ON CONFLICT(project_id, day) DO NOTHING`,
		projectID, day, s.InstructionsBytes, s.InstructionsLines, s.RulesBytes)
	if err != nil {
		return fmt.Errorf("disk snapshot: %w", err)
	}
	return nil
}

// daySessionsSlack widens AgentDaySessions' text window past any UTC
// offset (at most 14 h) and any spelling of the stored ts.
const daySessionsSlack = 26 * time.Hour

// AgentDaySessions lists, oldest first, the workbench's sessions that may
// have an event in [from, to): every session with one is listed, a session
// that started days earlier included, and a few near the bounds may be
// listed with none. The stored ts keeps the transcript's spelling ("Z",
// "+00:00", any fraction), which text does not order, so the query compares
// against bounds widened by daySessionsSlack; callers bucket the events
// themselves (LocalDay). Stops when ctx is done.
func (d *DB) AgentDaySessions(ctx context.Context, projectID int64, from, to time.Time) ([]AgentReportSession, error) {
	out, err := d.reportSessions(ctx, projectID, `EXISTS (SELECT 1 FROM agent_log_events e
		WHERE e.session_uuid = s.session_uuid AND e.ts >= ? AND e.ts < ?)`,
		from.Add(-daySessionsSlack).UTC().Format(slackBoundLayout), to.Add(daySessionsSlack).UTC().Format(slackBoundLayout))
	if err != nil {
		return nil, fmt.Errorf("agent day sessions: %w", err)
	}
	return out, nil
}

// DailyRows returns the stored rows with from <= day <= to (YYYY-MM-DD) of
// the given workbenches (empty = every workbench), ordered by day, project
// and agent.
func (d *DB) DailyRows(projectIDs []int64, from, to string) ([]DailyRow, error) {
	q := `SELECT project_id, day, agent, sessions, calls, input_tokens, cache_read_tokens, cache_write_tokens, output_tokens,
		cost_usd, cost_work, cost_instructions, cost_tooling, cost_output, cost_not_measured, cost_wt_tools, cost_wt_brief,
		sig_calls, sig_cost, sig_input_tokens, sig_cache_read_tokens, sig_cache_write_tokens, sig_output_tokens,
		sig_sessions, sig_parser, sig_results, written_at FROM agent_log_daily WHERE day >= ? AND day <= ?`
	args := []any{from, to}
	if len(projectIDs) > 0 {
		q += ` AND project_id IN (?` + strings.Repeat(",?", len(projectIDs)-1) + `)`
		for _, id := range projectIDs {
			args = append(args, id)
		}
	}
	out := []DailyRow{}
	err := d.agentLogRows(q+` ORDER BY day, project_id, agent`, args, func(r *sql.Rows) error {
		var x DailyRow
		if err := r.Scan(&x.ProjectID, &x.Day, &x.Agent, &x.Sessions, &x.Calls,
			&x.InputTokens, &x.CacheReadTokens, &x.CacheWriteTokens, &x.OutputTokens,
			&x.CostUSD, &x.CostWork, &x.CostInstructions, &x.CostTooling, &x.CostOutput, &x.CostNotMeasured, &x.CostWTTools, &x.CostWTBrief,
			&x.Sig.Calls, &x.Sig.Cost, &x.Sig.InputTokens, &x.Sig.CacheReadTokens, &x.Sig.CacheWriteTokens, &x.Sig.OutputTokens,
			&x.Sig.Sessions, &x.Sig.Parser, &x.Sig.Results, &x.WrittenAt); err != nil {
			return err
		}
		out = append(out, x)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("daily rows: %w", err)
	}
	return out, nil
}

// DailyProjects lists the workbenches with stored daily rows, ascending; a
// deleted or disabled workbench keeps its rows and stays listed.
func (d *DB) DailyProjects() ([]int64, error) {
	out := []int64{}
	err := d.agentLogRows(`SELECT DISTINCT project_id FROM agent_log_daily ORDER BY project_id`, nil, func(r *sql.Rows) error {
		var id int64
		if err := r.Scan(&id); err != nil {
			return err
		}
		out = append(out, id)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("daily projects: %w", err)
	}
	return out, nil
}

// DiskSnapshots returns the workbench's disk snapshots, oldest day first.
func (d *DB) DiskSnapshots(projectID int64) ([]DiskSnapshot, error) {
	out := []DiskSnapshot{}
	err := d.agentLogRows(`SELECT day, claude_md_bytes, claude_md_lines, rules_bytes FROM agent_log_disk_snapshots
		WHERE project_id = ? ORDER BY day`, []any{projectID}, func(r *sql.Rows) error {
		var s DiskSnapshot
		if err := r.Scan(&s.Day, &s.InstructionsBytes, &s.InstructionsLines, &s.RulesBytes); err != nil {
			return err
		}
		out = append(out, s)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("disk snapshots: %w", err)
	}
	return out, nil
}

// SessionStart is a session's first api call and the cost of all its api
// calls (agents history's before/after medians, spec §5).
type SessionStart struct {
	SessionUUID, Agent string
	FirstCall          time.Time
	CostUSD            float64
}

// SessionStarts lists, oldest first, the sessions of the given workbenches
// (none = none) and agent ("" = every agent) whose first api call falls in
// [from, to], each with the cost of all its api calls, those outside the
// window included. Sessions are picked by a call in a text window
// daySessionsSlack wider (idx_agent_log_events_kind_ts), and the first call
// is the earliest julianday(ts), checked here as an instant; a session whose
// calls have no parseable ts is left out.
func (d *DB) SessionStarts(ctx context.Context, projectIDs []int64, agent string, from, to time.Time) ([]SessionStart, error) {
	out := []SessionStart{}
	if len(projectIDs) == 0 {
		return out, nil
	}
	q, args := sessionStartsQuery(projectIDs, agent, from, to)
	err := d.agentLogRowsContext(ctx, q, args, func(r *sql.Rows) error {
		var x SessionStart
		var ts string
		var jd sql.NullFloat64
		if err := r.Scan(&x.SessionUUID, &x.Agent, &ts, &jd, &x.CostUSD); err != nil {
			return err
		}
		at, ok := parseInstant(ts)
		if !jd.Valid || !ok || at.Before(from) || at.After(to) {
			return nil // no parseable first call, or outside the window: left out
		}
		x.FirstCall = at
		out = append(out, x)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("session starts: %w", err)
	}
	slices.SortFunc(out, func(a, b SessionStart) int {
		if c := a.FirstCall.Compare(b.FirstCall); c != 0 {
			return c
		}
		return strings.Compare(a.SessionUUID, b.SessionUUID)
	})
	return out, nil
}

// sessionStartsQuery is SessionStarts' query, driven from the candidate
// sessions: a range scan of idx_agent_log_events_kind_ts picks the sessions
// with a call in the slack-widened window, and only their calls are then
// read through idx_agent_log_events_session (CROSS JOIN pins that order),
// so the read scales with the window, not with the whole log. SQLite takes
// the bare column e.ts from the row that holds MIN().
func sessionStartsQuery(projectIDs []int64, agent string, from, to time.Time) (string, []any) {
	args := []any{from.Add(-daySessionsSlack).UTC().Format(slackBoundLayout), to.Add(daySessionsSlack).UTC().Format(slackBoundLayout)}
	for _, id := range projectIDs {
		args = append(args, id)
	}
	args = append(args, agent, agent)
	return `SELECT s.session_uuid, s.agent, e.ts, MIN(julianday(e.ts)), SUM(e.cost_usd)
		FROM (SELECT DISTINCT session_uuid FROM agent_log_events WHERE kind = 'api_call' AND ts >= ? AND ts < ?) c
		CROSS JOIN agent_log_sessions s ON s.session_uuid = c.session_uuid
		CROSS JOIN agent_log_events e ON e.session_uuid = c.session_uuid
		WHERE e.kind = 'api_call' AND s.project_id IN (?` + strings.Repeat(",?", len(projectIDs)-1) + `)
		AND (? = '' OR s.agent = ?)
		GROUP BY s.session_uuid`, args
}

// slackBoundLayout spells the slack-widened text bounds of the ts queries.
const slackBoundLayout = "2006-01-02T15:04:05"

// LastListedSessionBefore is the session of projectID and agent ("" =
// every agent) with a skill listing whose first api call is the latest one
// before `before`, looking back to from (a bounded read: calls in [from,
// before), widened by daySessionsSlack, then compared as instants); "" when
// there is none. agents history takes its listing as the skill markers'
// baseline, so a change after a gap in sessions is still marked.
func (d *DB) LastListedSessionBefore(ctx context.Context, projectID int64, agent string, from, before time.Time) (string, error) {
	var uuid string
	err := d.agentLogRowsContext(ctx, `SELECT s.session_uuid, MIN(julianday(e.ts)) AS jd
		FROM agent_log_events e JOIN agent_log_sessions s ON s.session_uuid = e.session_uuid
		WHERE e.kind = 'api_call' AND e.ts >= ? AND e.ts < ?
		AND s.project_id = ? AND (? = '' OR s.agent = ?)
		AND EXISTS (SELECT 1 FROM agent_log_skill_listing l WHERE l.session_uuid = s.session_uuid)
		GROUP BY s.session_uuid
		HAVING jd IS NOT NULL AND jd < julianday(?)
		ORDER BY jd DESC, s.session_uuid DESC LIMIT 1`,
		[]any{from.Add(-daySessionsSlack).UTC().Format(slackBoundLayout), before.Add(daySessionsSlack).UTC().Format(slackBoundLayout),
			projectID, agent, agent, before.UTC().Format(time.RFC3339Nano)},
		func(r *sql.Rows) error {
			var jd float64
			return r.Scan(&uuid, &jd)
		})
	if err != nil {
		return "", fmt.Errorf("last listed session: %w", err)
	}
	return uuid, nil
}

// ProjectsWithCalls lists, ascending, the workbenches with an api call in
// [from, to] (compared as instants), whether their analytics is on, off or
// the workbench is deleted: agents history's All view adds them to the
// workbenches with daily rows for today's live part.
func (d *DB) ProjectsWithCalls(ctx context.Context, from, to time.Time) ([]int64, error) {
	out := []int64{}
	err := d.agentLogRowsContext(ctx, `SELECT DISTINCT s.project_id
		FROM agent_log_events e JOIN agent_log_sessions s ON s.session_uuid = e.session_uuid
		WHERE e.kind = 'api_call' AND e.ts >= ? AND e.ts < ?
		AND julianday(e.ts) >= julianday(?) AND julianday(e.ts) <= julianday(?)
		AND s.project_id IS NOT NULL ORDER BY s.project_id`,
		[]any{from.Add(-daySessionsSlack).UTC().Format(slackBoundLayout), to.Add(daySessionsSlack).UTC().Format(slackBoundLayout),
			from.UTC().Format(time.RFC3339Nano), to.UTC().Format(time.RFC3339Nano)},
		func(r *sql.Rows) error {
			var id int64
			if err := r.Scan(&id); err != nil {
				return err
			}
			out = append(out, id)
			return nil
		})
	if err != nil {
		return nil, fmt.Errorf("projects with calls: %w", err)
	}
	return out, nil
}

// parseInstant parses a stored RFC 3339 ts (any offset and fraction).
func parseInstant(ts string) (time.Time, bool) {
	at, err := time.Parse(time.RFC3339Nano, ts)
	return at, err == nil
}
