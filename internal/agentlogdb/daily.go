package agentlogdb

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"strings"
	"time"
)

// The daily history (migration 00004, spec
// docs/superpowers/specs/2026-12-15-agent-token-report-design.md §4) keeps a
// workbench's per-day agent spend and its instruction files' sizes for good:
// only the daemon's daily rollup writes agent_log_daily and
// agent_log_disk_snapshots, and nothing deletes from them (AGENTLOG-08).

// DailyRow is one agent_log_daily row: the api calls of one local day
// (YYYY-MM-DD) and agent of a workbench, the sessions that started that day,
// and the day's cost split by category (they sum to CostUSD). SigCalls and
// SigCost are the signature the row was computed for (DaySignatures).
type DailyRow struct {
	ProjectID                                                    int64
	Day, Agent                                                   string
	Sessions, Calls                                              int
	InputTokens, CacheReadTokens, CacheWriteTokens, OutputTokens int64
	CostUSD, CostWork, CostInstructions, CostTooling, CostOutput float64
	CostNotMeasured, CostWTTools, CostWTBrief                    float64
	SigCalls                                                     int
	SigCost                                                      float64
	WrittenAt                                                    string // RFC 3339 UTC
}

// DiskSnapshot is a workbench's CLAUDE.md and .claude/rules sizes on one day.
type DiskSnapshot struct {
	Day           string
	ClaudeMDBytes int64
	ClaudeMDLines int
	RulesBytes    int64
}

// DayAgent keys a day's signature.
type DayAgent struct{ Day, Agent string }

// Signature is what a day's api calls add up to: a stored row whose
// signature differs from the events' is recomputed.
type Signature struct {
	Calls int
	Cost  float64
}

// Same reports whether two signatures match (costs within 1e-9).
func (s Signature) Same(o Signature) bool {
	return s.Calls == o.Calls && math.Abs(s.Cost-o.Cost) < 1e-9
}

// DaySignatures groups the workbench's api_call events by local day in loc
// and agent, for the days before before (YYYY-MM-DD, exclusive: today). The
// day comes from ts parsed in Go, so it is the caller's zone; an event whose
// ts does not parse is skipped. Read in one read-only transaction.
func (d *DB) DaySignatures(projectID int64, loc *time.Location, before string) (map[DayAgent]Signature, error) {
	tx, err := d.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("day signatures: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.Query(`SELECT e.ts, s.agent, e.cost_usd
		FROM agent_log_events e JOIN agent_log_sessions s ON s.session_uuid = e.session_uuid
		WHERE s.project_id = ? AND e.kind = 'api_call'
		ORDER BY e.id`, projectID)
	if err != nil {
		return nil, fmt.Errorf("day signatures: %w", err)
	}
	defer rows.Close()
	out := map[DayAgent]Signature{}
	for rows.Next() {
		var ts, agent string
		var cost float64
		if err := rows.Scan(&ts, &agent, &cost); err != nil {
			return nil, fmt.Errorf("day signatures: %w", err)
		}
		day, ok := LocalDay(ts, loc)
		if !ok || day >= before {
			continue
		}
		k := DayAgent{day, agent}
		s := out[k]
		s.Calls++
		s.Cost += cost
		out[k] = s
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("day signatures: %w", err)
	}
	return out, nil
}

// LocalDay is ts's local calendar day (YYYY-MM-DD) in loc; false when ts
// is not RFC 3339.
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
	err := d.agentLogRows(`SELECT day, agent, sig_calls, sig_cost FROM agent_log_daily WHERE project_id = ?`,
		[]any{projectID}, func(r *sql.Rows) error {
			var k DayAgent
			var s Signature
			if err := r.Scan(&k.Day, &k.Agent, &s.Calls, &s.Cost); err != nil {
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
func (d *DB) UpsertDaily(rows []DailyRow) error {
	if len(rows) == 0 {
		return nil
	}
	err := d.withTx(func(tx *sql.Tx) error {
		stmt, err := tx.Prepare(`INSERT INTO agent_log_daily (project_id, day, agent, sessions, calls,
			input_tokens, cache_read_tokens, cache_write_tokens, output_tokens,
			cost_usd, cost_work, cost_instructions, cost_tooling, cost_output, cost_not_measured, cost_wt_tools, cost_wt_brief,
			sig_calls, sig_cost, written_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(project_id, day, agent) DO UPDATE SET
			sessions = excluded.sessions, calls = excluded.calls,
			input_tokens = excluded.input_tokens, cache_read_tokens = excluded.cache_read_tokens,
			cache_write_tokens = excluded.cache_write_tokens, output_tokens = excluded.output_tokens,
			cost_usd = excluded.cost_usd, cost_work = excluded.cost_work, cost_instructions = excluded.cost_instructions,
			cost_tooling = excluded.cost_tooling, cost_output = excluded.cost_output,
			cost_not_measured = excluded.cost_not_measured, cost_wt_tools = excluded.cost_wt_tools,
			cost_wt_brief = excluded.cost_wt_brief, sig_calls = excluded.sig_calls, sig_cost = excluded.sig_cost,
			written_at = excluded.written_at`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, r := range rows {
			if _, err := stmt.Exec(r.ProjectID, r.Day, r.Agent, r.Sessions, r.Calls,
				r.InputTokens, r.CacheReadTokens, r.CacheWriteTokens, r.OutputTokens,
				r.CostUSD, r.CostWork, r.CostInstructions, r.CostTooling, r.CostOutput, r.CostNotMeasured, r.CostWTTools, r.CostWTBrief,
				r.SigCalls, r.SigCost, r.WrittenAt); err != nil {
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
		projectID, day, s.ClaudeMDBytes, s.ClaudeMDLines, s.RulesBytes)
	if err != nil {
		return fmt.Errorf("disk snapshot: %w", err)
	}
	return nil
}

// AgentDaySessions lists the workbench's sessions with at least one event
// whose ts is in [from, to) (stored ts strings, UTC), oldest first: unlike
// AgentReportSessions both bounds hold, and a session that started days
// earlier is listed when one of its events falls inside.
func (d *DB) AgentDaySessions(projectID int64, from, to string) ([]AgentReportSession, error) {
	out, err := d.reportSessions(projectID, `EXISTS (SELECT 1 FROM agent_log_events e
		WHERE e.session_uuid = s.session_uuid AND e.ts >= ? AND e.ts < ?)`, from, to)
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
		sig_calls, sig_cost, written_at FROM agent_log_daily WHERE day >= ? AND day <= ?`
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
			&x.SigCalls, &x.SigCost, &x.WrittenAt); err != nil {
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
		if err := r.Scan(&s.Day, &s.ClaudeMDBytes, &s.ClaudeMDLines, &s.RulesBytes); err != nil {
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
