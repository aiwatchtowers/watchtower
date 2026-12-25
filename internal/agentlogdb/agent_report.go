package agentlogdb

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"time"
)

// agentReportMinParserVersion is the first agentlog parser version that stores
// owner-turn triggers and Agent-call links: a floor, not the current version
// (agentlogdb cannot import agentlog).
const agentReportMinParserVersion = 2

// agentReportFactsParserVersion is the first parser version that stores the v2
// facts (result sizes, thinking tokens, context parts, skill listing, sub-agent
// meta); rows below it are "not measured".
const agentReportFactsParserVersion = 3

// AgentReportEvent is the slice of one agent_log_events row the #298 report reads.
type AgentReportEvent struct {
	SessionUUID, Kind, TS, AgentID, Name, Target, Trigger, Outcome, SpawnedAgentID, Model string
	Background                                                                            bool
	DurationMS                                                                            *int64
	CostUSD                                                                               float64
	CostEstimated                                                                         bool
	InputTokens, OutputTokens, CacheReadTokens, CacheWrite5mTokens, CacheWrite1hTokens    int64
	SrcPath                                                                               string
	SrcOffset                                                                             int64
	ErrorClass                                                                            string
	ResultBytes                                                                           *int64 // nil = not measured
	ThinkingTokens                                                                        int64
	PreTokens, PostTokens                                                                 *int64           // compaction context size before and after; nil = not measured
	Skill                                                                                 string           // api_call/tool: the skill it ran under (attributionSkill)
	ThinkingKept                                                                          bool             // api_call: the previous call's thinking stayed in this call's context
	Inserts                                                                               map[string]int64 // api_call: bytes per class that entered since the lane's previous call; nil = none
}

// AgentReportSession is one session of the report window.
type AgentReportSession struct {
	SessionUUID, StartedAt, EndedAt, Model, GitBranch string
	Agent                                             string // the agent kind (the row's agent_kind)
	OldFormat                                         bool   // some source file has parser_version < 2 (a present one clears on its next scan)
	Facts                                             bool   // every source file has parser_version >= 3, or the session was pulled (it has a cursor): the v2 facts were measured
	// ReportedNanoAIU is AgentLogSession's; nil when the agent reported none.
	ReportedNanoAIU *int64
}

// AgentReportSessions lists a workbench's sessions of agent ("" = every agent)
// that started or ended at or after since, or have an event in [since,
// until] ("" = open), oldest first. The event test keeps a Codex root whose
// own lines ended before since while a sub-agent read under it still made
// calls (a child's lines never move the root's ended_at); its upper bound
// keeps such a root out of a past window its child only reached later. ts
// keeps the transcript's spelling, so the exact test is julianday, behind a
// text range daySessionsSlack wider that lets idx_agent_log_events_session
// seek.
func (d *DB) AgentReportSessions(projectID int64, since, until, agent string) ([]AgentReportSession, error) {
	coarse := func(bound string, by time.Duration) string {
		if t, err := time.Parse(time.RFC3339Nano, bound); err == nil {
			return t.Add(by).UTC().Format("2006-01-02T15:04:05")
		}
		return bound
	}
	lo, hi := coarse(since, -daySessionsSlack), coarse(until, daySessionsSlack)
	out, err := d.reportSessions(context.Background(), projectID, `(s.started_at >= ? OR s.ended_at >= ?
		OR EXISTS (SELECT 1 FROM agent_log_events e WHERE e.session_uuid = s.session_uuid
			AND e.ts >= ? AND julianday(e.ts) >= julianday(?)
			AND (? = '' OR e.ts <= ? AND julianday(e.ts) <= julianday(?))))
		AND (? = '' OR s.agent = ?)`,
		since, since, lo, since, until, hi, until, agent, agent)
	if err != nil {
		return nil, fmt.Errorf("agent report sessions: %w", err)
	}
	return out, nil
}

// reportSessions lists a workbench's sessions matching where (over
// agent_log_sessions s), oldest first, with their format flags.
func (d *DB) reportSessions(ctx context.Context, projectID int64, where string, whereArgs ...any) ([]AgentReportSession, error) {
	out := []AgentReportSession{}
	args := append([]any{projectID, projectID, agentReportMinParserVersion, agentReportFactsParserVersion, projectID}, whereArgs...)
	err := d.agentLogRowsContext(ctx, `WITH files AS (
			SELECT s.session_uuid, f.parser_version
			FROM agent_log_sessions s JOIN agent_log_files f ON f.path = s.source_path
			WHERE s.project_id = ?
			UNION
			SELECT e.session_uuid, f.parser_version
			FROM agent_log_events e JOIN agent_log_sessions s ON s.session_uuid = e.session_uuid
			JOIN agent_log_files f ON f.path = e.src_path
			WHERE s.project_id = ?)
		SELECT s.session_uuid, s.started_at, s.ended_at, s.model, s.git_branch, s.agent,
			EXISTS (SELECT 1 FROM files WHERE files.session_uuid = s.session_uuid
				AND files.parser_version < ?),
			EXISTS (SELECT 1 FROM files WHERE files.session_uuid = s.session_uuid)
				AND NOT EXISTS (SELECT 1 FROM files WHERE files.session_uuid = s.session_uuid
				AND files.parser_version < ?)
				OR EXISTS (SELECT 1 FROM agent_log_cursors c WHERE c.agent = s.agent AND c.session_id = s.session_uuid),
			s.reported_nano_aiu
		FROM agent_log_sessions s
		WHERE s.project_id = ? AND `+where+`
		ORDER BY s.started_at, s.session_uuid`, args,
		func(r *sql.Rows) error {
			var s AgentReportSession
			if err := r.Scan(&s.SessionUUID, &s.StartedAt, &s.EndedAt, &s.Model, &s.GitBranch, &s.Agent, &s.OldFormat, &s.Facts, &s.ReportedNanoAIU); err != nil {
				return err
			}
			out = append(out, s)
			return nil
		})
	return out, err
}

// agentReportChunk bounds the IN list of one events query.
const agentReportChunk = 500

// AgentReportEvents returns the events of the given sessions, ordered by
// session, then by ts as an instant (sortByInstant), then src_path,
// src_offset, key.
func (d *DB) AgentReportEvents(sessionUUIDs []string) ([]AgentReportEvent, error) {
	return d.AgentReportEventsContext(context.Background(), sessionUUIDs)
}

// AgentReportEventsContext is AgentReportEvents with reads that stop when
// ctx is done.
func (d *DB) AgentReportEventsContext(ctx context.Context, sessionUUIDs []string) ([]AgentReportEvent, error) {
	out := []AgentReportEvent{}
	ids := slices.Clone(sessionUUIDs)
	slices.Sort(ids) // chunks keep the overall order only when the ids are sorted
	for len(ids) > 0 {
		n := min(len(ids), agentReportChunk)
		chunk := ids[:n]
		ids = ids[n:]
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		err := d.agentLogRowsContext(ctx, `SELECT session_uuid, kind, ts, agent_id, name, target, trigger, outcome,
			spawned_agent_id, background, duration_ms, cost_usd, cost_estimated,
			input_tokens, output_tokens, cache_read_tokens, cache_write_5m_tokens, cache_write_1h_tokens,
			src_path, src_offset, error_class, result_bytes, thinking_tokens, pre_tokens, post_tokens, skill, thinking_kept, inserts
			FROM agent_log_events WHERE session_uuid IN (?`+strings.Repeat(",?", len(chunk)-1)+`)
			ORDER BY session_uuid, ts, src_path, src_offset, key`, args,
			func(r *sql.Rows) error {
				var e AgentReportEvent
				var dur, resultBytes, pre, post sql.NullInt64
				var inserts string
				if err := r.Scan(&e.SessionUUID, &e.Kind, &e.TS, &e.AgentID, &e.Name, &e.Target, &e.Trigger, &e.Outcome,
					&e.SpawnedAgentID, &e.Background, &dur, &e.CostUSD, &e.CostEstimated,
					&e.InputTokens, &e.OutputTokens, &e.CacheReadTokens, &e.CacheWrite5mTokens, &e.CacheWrite1hTokens,
					&e.SrcPath, &e.SrcOffset, &e.ErrorClass, &resultBytes, &e.ThinkingTokens, &pre, &post, &e.Skill, &e.ThinkingKept, &inserts); err != nil {
					return err
				}
				if dur.Valid {
					e.DurationMS = &dur.Int64
				}
				if resultBytes.Valid {
					e.ResultBytes = &resultBytes.Int64
				}
				if pre.Valid {
					e.PreTokens = &pre.Int64
				}
				if post.Valid {
					e.PostTokens = &post.Int64
				}
				e.Inserts = DecodeInserts(inserts)
				if e.Kind == "api_call" {
					e.Model = e.Name
				}
				out = append(out, e)
				return nil
			})
		if err != nil {
			return nil, fmt.Errorf("agent report events: %w", err)
		}
	}
	sortByInstant(out)
	return out, nil
}

// sortByInstant orders each session's run of events (out is grouped by
// session) by ts as an instant. The stored ts keeps the transcript's
// spelling ("Z" or "+00:00", with or without a fraction), so the query's
// text order can put "10:00:00.500Z" before "10:00:00Z". The sort is
// stable, so equal instants keep the query's src_path, src_offset, key
// order; an event whose ts does not parse takes the instant of the event
// before it and stays after it.
func sortByInstant(out []AgentReportEvent) {
	type keyed struct {
		at time.Time
		e  AgentReportEvent
	}
	var run []keyed
	for i := 0; i < len(out); {
		j := i
		for j < len(out) && out[j].SessionUUID == out[i].SessionUUID {
			j++
		}
		run = run[:0]
		var prev time.Time
		for _, e := range out[i:j] {
			if at, ok := parseInstant(e.TS); ok {
				prev = at
			}
			run = append(run, keyed{prev, e})
		}
		slices.SortStableFunc(run, func(a, b keyed) int { return a.at.Compare(b.at) })
		for k, x := range run {
			out[i+k] = x.e
		}
		i = j
	}
}

// agentReportByUUIDs runs query (which must end with "session_uuid IN (%s)" and
// carry its own ORDER BY) per chunk of the sorted ids, so the overall order
// holds.
func (d *DB) agentReportByUUIDs(ctx context.Context, uuids []string, query string, scan func(*sql.Rows) error) error {
	ids := slices.Clone(uuids)
	slices.Sort(ids)
	for len(ids) > 0 {
		n := min(len(ids), agentReportChunk)
		args := make([]any, n)
		for i, id := range ids[:n] {
			args[i] = id
		}
		ids = ids[n:]
		if err := d.agentLogRowsContext(ctx, fmt.Sprintf(query, "?"+strings.Repeat(",?", n-1)), args, scan); err != nil {
			return err
		}
	}
	return nil
}

// AgentCostAll sums the cost_usd of the API calls made in [since, until]
// (a zero bound is open) over every stored session: every workbench,
// analytics on or off, deleted ones included. A call is in by InWindow, the
// rule the report's spend walk uses, so both sides of the own-AI share count
// the same calls to the nanosecond (julianday keeps only milliseconds). The
// coarse text range in SQL only narrows the rows read.
func (d *DB) AgentCostAll(ctx context.Context, since, until time.Time) (float64, error) {
	q, args := agentCostAllQuery(since, until)
	var usd float64
	err := d.agentLogRowsContext(ctx, q, args, func(r *sql.Rows) error {
		var ts string
		var cost float64
		if err := r.Scan(&ts, &cost); err != nil {
			return err
		}
		if InWindow(ts, since, until) {
			usd += cost
		}
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("agent cost all: %w", err)
	}
	return usd, nil
}

// agentCostAllQuery reads the API calls AgentCostAll weighs: ts keeps the
// transcript's spelling (any offset, any fraction), which text does not
// order, so the range here is a day wider on each side (no offset moves an
// instant by a day); it lets idx_agent_log_events_kind_ts narrow the scan,
// and InWindow decides.
func agentCostAllQuery(since, until time.Time) (string, []any) {
	q := `SELECT ts, cost_usd FROM agent_log_events WHERE kind = 'api_call'`
	var args []any
	if !since.IsZero() {
		q += ` AND ts >= ?`
		args = append(args, since.UTC().AddDate(0, 0, -1).Format(time.RFC3339))
	}
	if !until.IsZero() {
		q += ` AND ts <= ?`
		args = append(args, until.UTC().AddDate(0, 0, 1).Format(time.RFC3339))
	}
	return q, args
}

// InWindow reports whether an event at ts (RFC 3339, any offset and
// fraction) is in [from, to], compared as exact instants; a zero bound is
// open, and a ts that does not parse is inside. The report's spend walk and
// AgentCostAll both use it, so they count the same calls.
func InWindow(ts string, from, to time.Time) bool {
	at, err := time.Parse(time.RFC3339Nano, ts)
	return err != nil || (from.IsZero() || !at.Before(from)) && (to.IsZero() || !at.After(to))
}

// AgentReportContextParts returns the baseline parts of the given sessions,
// ordered by session, agent id, part.
func (d *DB) AgentReportContextParts(uuids []string) ([]AgentContextPart, error) {
	return d.AgentReportContextPartsContext(context.Background(), uuids)
}

// AgentReportContextPartsContext is AgentReportContextParts with reads that
// stop when ctx is done.
func (d *DB) AgentReportContextPartsContext(ctx context.Context, uuids []string) ([]AgentContextPart, error) {
	out := []AgentContextPart{}
	err := d.agentReportByUUIDs(ctx, uuids, `SELECT session_uuid, agent_id, part, bytes FROM agent_log_context_parts
		WHERE session_uuid IN (%s) ORDER BY session_uuid, agent_id, part`, func(r *sql.Rows) error {
		var p AgentContextPart
		if err := r.Scan(&p.SessionUUID, &p.AgentID, &p.Part, &p.Bytes); err != nil {
			return err
		}
		out = append(out, p)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("agent report context parts: %w", err)
	}
	return out, nil
}

// AgentReportSkillListing returns the skills listed in the given sessions'
// context, ordered by session, skill.
func (d *DB) AgentReportSkillListing(uuids []string) ([]AgentSkillListed, error) {
	return d.AgentReportSkillListingContext(context.Background(), uuids)
}

// AgentReportSkillListingContext is AgentReportSkillListing with reads that
// stop when ctx is done.
func (d *DB) AgentReportSkillListingContext(ctx context.Context, uuids []string) ([]AgentSkillListed, error) {
	out := []AgentSkillListed{}
	err := d.agentReportByUUIDs(ctx, uuids, `SELECT session_uuid, skill, bytes FROM agent_log_skill_listing
		WHERE session_uuid IN (%s) ORDER BY session_uuid, skill`, func(r *sql.Rows) error {
		var k AgentSkillListed
		if err := r.Scan(&k.SessionUUID, &k.Skill, &k.Bytes); err != nil {
			return err
		}
		out = append(out, k)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("agent report skill listing: %w", err)
	}
	return out, nil
}

// AgentReportSubagents returns the sub-agent lanes of the given sessions,
// ordered by session, agent id.
func (d *DB) AgentReportSubagents(uuids []string) ([]AgentSubagent, error) {
	out := []AgentSubagent{}
	err := d.agentReportByUUIDs(context.Background(), uuids, `SELECT session_uuid, agent_id, agent_type, depth, finished FROM agent_log_subagents
		WHERE session_uuid IN (%s) ORDER BY session_uuid, agent_id`, func(r *sql.Rows) error {
		var a AgentSubagent
		var fin sql.NullBool
		if err := r.Scan(&a.SessionUUID, &a.AgentID, &a.AgentType, &a.Depth, &fin); err != nil {
			return err
		}
		if fin.Valid {
			a.Finished = &fin.Bool
		}
		out = append(out, a)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("agent report subagents: %w", err)
	}
	return out, nil
}
