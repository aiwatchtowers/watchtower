package agentlogdb

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"
)

// AgentLogFile is one agent_log_files row: a transcript's scan state.
type AgentLogFile struct {
	Path, Agent   string
	Size          int64
	MTime         string
	ReadOffset    int64
	ParserVersion int
	MissingAt     string // "" = present
	// Carry is the parser's state at ReadOffset that the next read needs
	// (opaque here; the agentlog parser encodes it). It is written with the
	// offset in one transaction, so the two never disagree.
	Carry string
}

// AgentLogSession is one agent_log_sessions row (upserted per batch).
// TerminalSessionID is resolved by the caller from watchtower.db (the column
// has no foreign key across the two files; a stale id after a terminal
// session delete is accepted).
type AgentLogSession struct {
	SessionUUID, Agent, FolderPath, HomeCWD, SourcePath, GitBranch, Model, StartedAt, EndedAt string
	ProjectID, TerminalSessionID                                                              *int64
	ReportedCostUSD                                                                           *float64
	// ReportedNanoAIU is the session's billed AI units in nano-AIU as its
	// agent's log last reported them (a running total, latest wins; nil =
	// none). Not USD: no price converts it.
	ReportedNanoAIU *int64
}

// AgentLogEvent is one agent_log_events row, unique by Key.
type AgentLogEvent struct {
	SessionUUID, Key, Kind, TS, UUID, ParentUUID, PromptID, AgentID                    string
	IsSidechain                                                                        bool
	Name, Target, Trigger, Outcome, ErrorClass, Skill                                  string
	InputTokens, OutputTokens, CacheReadTokens, CacheWrite5mTokens, CacheWrite1hTokens int64
	Speed, ServiceTier                                                                 string
	CostUSD                                                                            float64
	PriceVersion                                                                       int
	CostEstimated                                                                      bool
	LinesAdded, LinesRemoved                                                           int
	SrcPath                                                                            string
	SrcOffset                                                                          int64
	MessageID                                                                          string // api_call only, not stored
	SpawnedAgentID                                                                     string // Agent tool call: the sub-agent's id, set when the result pairs
	Background                                                                         bool
	SubagentReplayCheck                                                                bool   // skip when the session already has this message.id under another key
	ResultBytes                                                                        *int64 // tool: size of the result, nil = not measured
	ThinkingTokens                                                                     int64
	PreTokens, PostTokens                                                              *int64 // compaction: context size before and after
	ThinkingKept                                                                       bool   // api_call: its request keeps every earlier thinking block
	Inserts                                                                            string // api_call: JSON class -> bytes that entered since the lane's previous call
}

// AgentToolResult pairs a tool_result with its stored `tool:<ToolUseID>` event.
type AgentToolResult struct {
	ToolUseID, TS, Outcome, ErrorClass string
	LinesAdded, LinesRemoved           int
	SpawnedAgentID                     string
	Background                         bool
	ResultBytes                        *int64
	// KeepDenied leaves a row already settled "denied" as it is: the
	// result of a call whose denial an earlier slice or scan stored (a
	// dialect that writes the denial and the failed completion as two
	// records sets it on the completion).
	KeepDenied bool
}

// AgentContextPart is the size of one baseline part of a lane's first API call.
type AgentContextPart struct {
	SessionUUID, AgentID, Part string
	Bytes                      int64
}

// AgentSkillListed is one skill in the session's context listing.
type AgentSkillListed struct {
	SessionUUID, Skill string
	Bytes              int64
}

// AgentSubagent is one sub-agent lane of a session; Finished nil = unknown.
type AgentSubagent struct {
	SessionUUID, AgentID, AgentType string
	Depth                           int // 0 = unknown (no meta file or no spawnDepth)
	Finished                        *bool
	// SpawnLink: the row is a spawn link read from the parent's transcript
	// (a Codex collab_agent_spawn_end), not meta; an existing row keeps the
	// smaller depth, so a forked child replaying its parent's spawn events
	// never pushes an earlier link deeper.
	SpawnLink bool
}

// AgentLogBatch is what one parse of one file writes in one transaction.
type AgentLogBatch struct {
	File         AgentLogFile // Path, Agent, Size, MTime, ParserVersion; ReadOffset = the new offset
	ExpectOffset int64        // compare-and-set: the offset the caller read from; -1 = file row must not exist
	Sessions     []AgentLogSession
	Events       []AgentLogEvent
	ToolResults  []AgentToolResult
	ContextParts []AgentContextPart
	SkillListing []AgentSkillListed
	Subagents    []AgentSubagent
	// Lane is a Codex sub-agent batch's agent id: its tool results time and
	// settle only that lane's rows, so a forked child's replay of its
	// parent's results (under the same root session) never re-times the
	// parent's call; a pending row of another lane is still filled untimed.
	Lane string
	// Spawns set spawned_agent_id on stored spawn tool rows (an update only:
	// a spawn whose call was never stored writes nothing).
	Spawns []AgentSpawn
}

// AgentSpawn links a stored tool row (Key) to the sub-agent it spawned.
type AgentSpawn struct{ Key, AgentID string }

// AgentLogStats is a workbench's totals for `agents stats --json` (pinned keys).
type AgentLogStats struct {
	Sessions           int                   `json:"sessions"`
	Tokens             AgentLogTokens        `json:"tokens"`
	CostUSD            float64               `json:"cost_usd"`
	CostEstimatedCalls int                   `json:"cost_estimated_calls"`
	ReportedCostUSD    float64               `json:"reported_cost_usd"`
	OwnerTurns         int                   `json:"owner_turns"`
	Tools              []AgentLogCount       `json:"tools"`
	Outcomes           map[string]int        `json:"outcomes"`
	Skills             []AgentLogSkill       `json:"skills"`
	PerSession         []AgentLogSessionStat `json:"per_session"`
}

// AgentLogTokens sums the token buckets of api_call events.
type AgentLogTokens struct {
	Input        int64 `json:"input"`
	Output       int64 `json:"output"`
	CacheRead    int64 `json:"cache_read"`
	CacheWrite5m int64 `json:"cache_write_5m"`
	CacheWrite1h int64 `json:"cache_write_1h"`
}

// AgentLogCount is a name and how often it occurred.
type AgentLogCount struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

// AgentLogSkill counts one skill's activations per trigger.
type AgentLogSkill struct {
	Name      string `json:"name"`
	Proactive int    `json:"proactive"`
	Slash     int    `json:"slash"`
	Read      int    `json:"read"`
}

// AgentLogSessionStat is one session's line in AgentLogStats.PerSession.
type AgentLogSessionStat struct {
	SessionUUID     string   `json:"session_uuid"`
	StartedAt       string   `json:"started_at"`
	EndedAt         string   `json:"ended_at"`
	Model           string   `json:"model"`
	APICalls        int      `json:"api_calls"`
	CostUSD         float64  `json:"cost_usd"`
	ReportedCostUSD *float64 `json:"reported_cost_usd"`
	ToolErrors      int      `json:"tool_errors"`
}

const agentLogFileCols = `path, agent, size, mtime, read_offset, parser_version, COALESCE(missing_at, ''), carry`

func scanAgentLogFile(row interface{ Scan(...any) error }) (*AgentLogFile, error) {
	var f AgentLogFile
	if err := row.Scan(&f.Path, &f.Agent, &f.Size, &f.MTime, &f.ReadOffset, &f.ParserVersion, &f.MissingAt, &f.Carry); err != nil {
		return nil, err
	}
	return &f, nil
}

// GetAgentLogFile returns the stored scan state of path, or nil when the file
// was never scanned.
func (d *DB) GetAgentLogFile(path string) (*AgentLogFile, error) {
	f, err := scanAgentLogFile(d.QueryRow(`SELECT `+agentLogFileCols+` FROM agent_log_files WHERE path = ?`, path))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("getting agent log file: %w", err)
	}
	return f, nil
}

// AgentLogFilesUnder lists stored files whose path lies under one of dirs.
func (d *DB) AgentLogFilesUnder(dirs []string) ([]AgentLogFile, error) {
	var out []AgentLogFile
	for _, dir := range dirs {
		prefix := strings.TrimSuffix(dir, "/") + "/"
		err := d.agentLogRows(`SELECT `+agentLogFileCols+` FROM agent_log_files WHERE path >= ? AND path < ?`,
			[]any{prefix, prefix + "\uffff"}, func(r *sql.Rows) error {
				f, err := scanAgentLogFile(r)
				if err != nil {
					return err
				}
				out = append(out, *f)
				return nil
			})
		if err != nil {
			return nil, fmt.Errorf("listing agent log files: %w", err)
		}
	}
	return out, nil
}

// MarkAgentLogFileMissing records that path is gone; its rows stay (AGENTLOG-03).
func (d *DB) MarkAgentLogFileMissing(path, at string) error {
	_, err := d.Exec(`UPDATE agent_log_files SET missing_at = ? WHERE path = ? AND missing_at IS NULL`, at, path)
	return err
}

// ApplyAgentLogBatch writes one parsed slice of a transcript (the scanner
// keeps slices small, see agentlog.batchRows) in a single short transaction and advances the file's offset with a compare-and-set. It
// returns applied=false (nothing written) when another writer moved the
// offset first.
func (d *DB) ApplyAgentLogBatch(b AgentLogBatch) (bool, error) {
	applied := false
	err := d.withTx(func(tx *sql.Tx) error {
		var res sql.Result
		var err error
		if b.ExpectOffset < 0 {
			res, err = tx.Exec(`INSERT INTO agent_log_files (path, agent, size, mtime, read_offset, parser_version, carry, scanned_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, strftime('%Y-%m-%dT%H:%M:%SZ','now')) ON CONFLICT(path) DO NOTHING`,
				b.File.Path, b.File.Agent, b.File.Size, b.File.MTime, b.File.ReadOffset, b.File.ParserVersion, b.File.Carry)
		} else {
			res, err = tx.Exec(`UPDATE agent_log_files SET size = ?, mtime = ?, read_offset = ?, parser_version = ?, carry = ?,
				missing_at = NULL, scanned_at = strftime('%Y-%m-%dT%H:%M:%SZ','now') WHERE path = ? AND read_offset = ?`,
				b.File.Size, b.File.MTime, b.File.ReadOffset, b.File.ParserVersion, b.File.Carry, b.File.Path, b.ExpectOffset)
		}
		if err != nil {
			return fmt.Errorf("advancing agent log file: %w", err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return errCASLost
		}
		if err := applyBatchRows(tx, b); err != nil {
			return err
		}
		applied = true
		return nil
	})
	if errors.Is(err, errCASLost) {
		return false, nil
	}
	return applied, err
}

// applyBatchRows writes a batch's rows, whatever moved its cursor (a file's
// offset or an agent_log_cursors row) in the same transaction.
func applyBatchRows(tx *sql.Tx, b AgentLogBatch) error {
	for _, s := range b.Sessions {
		if err := upsertAgentLogSession(tx, s); err != nil {
			return err
		}
	}
	for _, e := range b.Events {
		if err := upsertAgentLogEvent(tx, e); err != nil {
			return err
		}
	}
	owners, err := batchOwners(b.Sessions)
	if err != nil {
		return err
	}
	for _, r := range b.ToolResults {
		if _, err := tx.Exec(`UPDATE agent_log_events SET outcome = ?, error_class = ?,
			lines_added = ?, lines_removed = ?, result_bytes = ?,
			duration_ms = CAST(ROUND((julianday(?) - julianday(ts)) * 86400000) AS INTEGER)
			WHERE key = ? AND (? IS NULL OR session_uuid IN (SELECT value FROM json_each(?))) AND (? = '' OR agent_id = ?)
			AND NOT (? AND outcome = 'denied')`,
			r.Outcome, r.ErrorClass, r.LinesAdded, r.LinesRemoved, r.ResultBytes, r.TS,
			"tool:"+r.ToolUseID, owners, owners, b.Lane, b.Lane, r.KeepDenied); err != nil {
			return fmt.Errorf("pairing tool result: %w", err)
		}
		// A result only a replayed copy carries (the owner's transcript
		// ends before it) still fills a pending row, but never times it.
		if _, err := tx.Exec(`UPDATE agent_log_events SET outcome = ?, error_class = ?,
			lines_added = ?, lines_removed = ?, result_bytes = ?
			WHERE key = ? AND outcome IN ('', 'pending')`, r.Outcome, r.ErrorClass, r.LinesAdded, r.LinesRemoved, r.ResultBytes,
			"tool:"+r.ToolUseID); err != nil {
			return fmt.Errorf("filling a replayed tool result: %w", err)
		}
		if r.SpawnedAgentID != "" {
			if _, err := tx.Exec(`UPDATE agent_log_events SET spawned_agent_id = ?, background = ? WHERE key = ?`,
				r.SpawnedAgentID, r.Background, "tool:"+r.ToolUseID); err != nil {
				return fmt.Errorf("pairing spawned agent: %w", err)
			}
		} else if r.Background {
			if _, err := tx.Exec(`UPDATE agent_log_events SET background = 1 WHERE key = ?`, "tool:"+r.ToolUseID); err != nil {
				return fmt.Errorf("pairing background flag: %w", err)
			}
		}
	}
	for _, sp := range b.Spawns {
		if _, err := tx.Exec(`UPDATE agent_log_events SET spawned_agent_id = ? WHERE key = ? AND kind = 'tool'`, sp.AgentID, sp.Key); err != nil {
			return fmt.Errorf("linking spawned agent: %w", err)
		}
	}
	for _, p := range b.ContextParts {
		if _, err := tx.Exec(`INSERT INTO agent_log_context_parts (session_uuid, agent_id, part, bytes) VALUES (?, ?, ?, ?)
			ON CONFLICT(session_uuid, agent_id, part) DO UPDATE SET bytes = MAX(bytes, excluded.bytes)`,
			p.SessionUUID, p.AgentID, p.Part, p.Bytes); err != nil {
			return fmt.Errorf("upserting context part: %w", err)
		}
	}
	for _, k := range b.SkillListing {
		if _, err := tx.Exec(`INSERT INTO agent_log_skill_listing (session_uuid, skill, bytes) VALUES (?, ?, ?)
			ON CONFLICT(session_uuid, skill) DO UPDATE SET bytes = MAX(bytes, excluded.bytes)`,
			k.SessionUUID, k.Skill, k.Bytes); err != nil {
			return fmt.Errorf("upserting skill listing: %w", err)
		}
	}
	const subagentInsert = `INSERT INTO agent_log_subagents (session_uuid, agent_id, agent_type, depth, finished)
			SELECT ?, ?, ?, ?, ? WHERE EXISTS (SELECT 1 FROM agent_log_sessions WHERE session_uuid = ?)
			ON CONFLICT(session_uuid, agent_id) DO UPDATE SET `
	for _, a := range b.Subagents { // a link whose session row does not exist is skipped (UpsertAgentSubagent's rule)
		set := `agent_type = excluded.agent_type, depth = excluded.depth, finished = excluded.finished`
		if a.SpawnLink {
			set = `depth = MIN(agent_log_subagents.depth, excluded.depth)`
		}
		if _, err := tx.Exec(subagentInsert+set,
			a.SessionUUID, a.AgentID, a.AgentType, a.Depth, a.Finished, a.SessionUUID); err != nil {
			return fmt.Errorf("upserting subagent: %w", err)
		}
	}
	return nil
}

var errCASLost = errors.New("agent log cursor moved by another writer")

// batchOwners is the JSON array of the batch's session uuids that limits a
// tool result's full pairing to a row one of those sessions owns: a fork's
// replay of a call another session owns must not recompute that row's
// duration from the copy's times (it may only fill a row still pending). No
// sessions: nil, which the query reads as no limit.
func batchOwners(sessions []AgentLogSession) (any, error) {
	if len(sessions) == 0 {
		return nil, nil
	}
	uuids := make([]string, len(sessions))
	for i, s := range sessions {
		uuids[i] = s.SessionUUID
	}
	b, err := json.Marshal(uuids)
	if err != nil {
		return nil, fmt.Errorf("encoding batch owners: %w", err)
	}
	return string(b), nil
}

// excludedOwns is true in the events upsert when the incoming row's session
// takes a replayed key over: it started earlier (tie: the smaller uuid).
const excludedOwns = `(SELECT started_at FROM agent_log_sessions WHERE session_uuid = excluded.session_uuid)
		                           < (SELECT started_at FROM agent_log_sessions WHERE session_uuid = agent_log_events.session_uuid)
		                      OR ((SELECT started_at FROM agent_log_sessions WHERE session_uuid = excluded.session_uuid)
		                           = (SELECT started_at FROM agent_log_sessions WHERE session_uuid = agent_log_events.session_uuid)
		                          AND excluded.session_uuid < agent_log_events.session_uuid)`

func upsertAgentLogSession(tx *sql.Tx, s AgentLogSession) error {
	_, err := tx.Exec(`INSERT INTO agent_log_sessions (session_uuid, agent, project_id, folder_path, home_cwd,
		terminal_session_id, source_path, git_branch, model, started_at, ended_at, reported_cost_usd)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(session_uuid) DO UPDATE SET
		  model = CASE WHEN excluded.model <> '' AND excluded.ended_at >= agent_log_sessions.ended_at
		               THEN excluded.model ELSE agent_log_sessions.model END,
		  started_at = CASE WHEN excluded.started_at = '' THEN agent_log_sessions.started_at
		                    WHEN agent_log_sessions.started_at = '' THEN excluded.started_at
		                    ELSE MIN(agent_log_sessions.started_at, excluded.started_at) END,
		  ended_at = MAX(agent_log_sessions.ended_at, excluded.ended_at),
		  git_branch = CASE WHEN agent_log_sessions.git_branch = '' THEN excluded.git_branch ELSE agent_log_sessions.git_branch END,
		  project_id = COALESCE(agent_log_sessions.project_id, excluded.project_id),
		  terminal_session_id = COALESCE(agent_log_sessions.terminal_session_id, excluded.terminal_session_id),
		  reported_cost_usd = COALESCE(excluded.reported_cost_usd, agent_log_sessions.reported_cost_usd)`,
		s.SessionUUID, s.Agent, s.ProjectID, s.FolderPath, s.HomeCWD, s.TerminalSessionID,
		s.SourcePath, s.GitBranch, s.Model, s.StartedAt, s.EndedAt, s.ReportedCostUSD)
	if err != nil {
		return fmt.Errorf("upserting agent log session: %w", err)
	}
	if s.ReportedNanoAIU != nil { // a running total: the batch's figure replaces the stored one (slices commit in file order)
		if _, err := tx.Exec(`UPDATE agent_log_sessions SET reported_nano_aiu = ? WHERE session_uuid = ?`,
			*s.ReportedNanoAIU, s.SessionUUID); err != nil {
			return fmt.Errorf("storing the session's reported AI units: %w", err)
		}
	}
	return nil
}

// agentLogReplayCheckQuery counts the session's api_calls already stored under
// a message id. The unary + keeps session_uuid and kind off their indexes so
// the planner seeks the narrow unique key range: through idx_agent_log_events_kind
// it walked every api_call per subagent row, holding the import's write lock
// for seconds per batch.
const agentLogReplayCheckQuery = `SELECT COUNT(*) FROM agent_log_events WHERE +session_uuid = ? AND +kind = 'api_call'
	AND key >= ? AND key < ? AND key <> ?`

func upsertAgentLogEvent(tx *sql.Tx, e AgentLogEvent) error {
	if e.SubagentReplayCheck && e.MessageID != "" {
		var n int
		prefix := e.MessageID + ":"
		if err := tx.QueryRow(agentLogReplayCheckQuery, e.SessionUUID, prefix, prefix+"￿", e.Key).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return nil
		}
	}
	// Ownership: the earliest session (tie → smaller uuid) keeps a replayed
	// key, with its own time and source line, so a copy re-stamped when it was
	// written never times the owner's call.
	_, err := tx.Exec(`INSERT INTO agent_log_events (session_uuid, key, kind, ts, uuid, parent_uuid, prompt_id, agent_id,
		is_sidechain, name, target, trigger, outcome, error_class, skill, input_tokens, output_tokens, cache_read_tokens,
		cache_write_5m_tokens, cache_write_1h_tokens, speed, service_tier, cost_usd, price_version, cost_estimated,
		lines_added, lines_removed, src_path, src_offset, spawned_agent_id, background,
		result_bytes, thinking_tokens, pre_tokens, post_tokens, thinking_kept, inserts)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(key) DO UPDATE SET
		  session_uuid = CASE WHEN `+excludedOwns+` THEN excluded.session_uuid ELSE agent_log_events.session_uuid END,
		  ts = CASE WHEN `+excludedOwns+` THEN excluded.ts ELSE agent_log_events.ts END,
		  src_path = CASE WHEN `+excludedOwns+` THEN excluded.src_path ELSE agent_log_events.src_path END,
		  src_offset = CASE WHEN `+excludedOwns+` THEN excluded.src_offset ELSE agent_log_events.src_offset END,
		  input_tokens = CASE WHEN excluded.output_tokens >= agent_log_events.output_tokens THEN excluded.input_tokens ELSE agent_log_events.input_tokens END,
		  cache_read_tokens = CASE WHEN excluded.output_tokens >= agent_log_events.output_tokens THEN excluded.cache_read_tokens ELSE agent_log_events.cache_read_tokens END,
		  cache_write_5m_tokens = CASE WHEN excluded.output_tokens >= agent_log_events.output_tokens THEN excluded.cache_write_5m_tokens ELSE agent_log_events.cache_write_5m_tokens END,
		  cache_write_1h_tokens = CASE WHEN excluded.output_tokens >= agent_log_events.output_tokens THEN excluded.cache_write_1h_tokens ELSE agent_log_events.cache_write_1h_tokens END,
		  cost_usd = CASE WHEN excluded.output_tokens >= agent_log_events.output_tokens THEN excluded.cost_usd ELSE agent_log_events.cost_usd END,
		  thinking_tokens = CASE WHEN excluded.output_tokens >= agent_log_events.output_tokens THEN excluded.thinking_tokens ELSE agent_log_events.thinking_tokens END,
		  output_tokens = MAX(agent_log_events.output_tokens, excluded.output_tokens),
		  thinking_kept = MAX(agent_log_events.thinking_kept, excluded.thinking_kept),
		  inserts = CASE WHEN `+excludedOwns+` THEN excluded.inserts
		                 WHEN excluded.session_uuid = agent_log_events.session_uuid AND excluded.inserts <> '' THEN excluded.inserts
		                 ELSE agent_log_events.inserts END,
		  pre_tokens = COALESCE(excluded.pre_tokens, agent_log_events.pre_tokens),
		  post_tokens = COALESCE(excluded.post_tokens, agent_log_events.post_tokens),
		  error_class = CASE WHEN excluded.error_class <> '' THEN excluded.error_class ELSE agent_log_events.error_class END,
		  trigger = CASE WHEN excluded.trigger <> '' THEN excluded.trigger ELSE agent_log_events.trigger END,
		  target = CASE WHEN excluded.target <> '' THEN excluded.target ELSE agent_log_events.target END,
		  background = MAX(agent_log_events.background, excluded.background),
		  outcome = CASE WHEN agent_log_events.outcome IN ('', 'pending') THEN excluded.outcome ELSE agent_log_events.outcome END`,
		e.SessionUUID, e.Key, e.Kind, e.TS, e.UUID, e.ParentUUID, e.PromptID, e.AgentID, e.IsSidechain,
		e.Name, e.Target, e.Trigger, e.Outcome, e.ErrorClass, e.Skill, e.InputTokens, e.OutputTokens, e.CacheReadTokens,
		e.CacheWrite5mTokens, e.CacheWrite1hTokens, e.Speed, e.ServiceTier, e.CostUSD, e.PriceVersion, e.CostEstimated,
		e.LinesAdded, e.LinesRemoved, e.SrcPath, e.SrcOffset, e.SpawnedAgentID, e.Background,
		e.ResultBytes, e.ThinkingTokens, e.PreTokens, e.PostTokens, e.ThinkingKept, e.Inserts)
	if err != nil {
		return fmt.Errorf("upserting agent log event: %w", err)
	}
	return nil
}

// AdoptAgentLogSessions links orphaned sessions to a workbench bound to the
// same folder (PROJ-02 exception: the rows outlive their workbench). A
// session is orphaned when its project_id is NULL or not among liveIDs, the
// workbench ids watchtower.db holds now: no foreign key reaches across the
// two files, and projects ids are never reused (AUTOINCREMENT). liveIDs is
// the caller's snapshot: a second workbench on the same folder created
// between that snapshot and this update looks orphaned here, so its rows
// change owner to projectID. Nothing is lost: the rows stay, counted under
// projectID instead.
//
// The daily history follows its sessions in the same transaction
// (AGENTLOG-08): when a former owner is left with no session, its
// agent_log_daily rows move to projectID, summed into a row projectID
// already has for that day and agent, so the adopted calls are counted once
// and no day of spend is lost. A former owner that keeps sessions (bound to
// another folder) keeps its rows. Disk snapshots stay with the former owner:
// they describe its folder on its days.
func (d *DB) AdoptAgentLogSessions(projectID int64, folder string, liveIDs []int64) (int64, error) {
	live, err := json.Marshal(append([]int64{}, liveIDs...)) // never "null"
	if err != nil {
		return 0, err
	}
	var n int64
	err = d.withTx(func(tx *sql.Tx) error {
		const orphaned = `folder_path = ? COLLATE NOCASE
		  AND (project_id IS NULL OR project_id NOT IN (SELECT value FROM json_each(?)))`
		former, err := formerOwners(tx, `SELECT DISTINCT project_id FROM agent_log_sessions
			WHERE project_id IS NOT NULL AND project_id != ? AND `+orphaned, projectID, folder, string(live))
		if err != nil {
			return err
		}
		res, err := tx.Exec(`UPDATE agent_log_sessions SET project_id = ? WHERE `+orphaned, projectID, folder, string(live))
		if err != nil {
			return err
		}
		if n, err = res.RowsAffected(); err != nil {
			return err
		}
		for _, id := range former {
			if err := moveDailyRows(tx, id, projectID); err != nil {
				return fmt.Errorf("moving the daily history of workbench %d: %w", id, err)
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}

// formerOwners runs query, which selects one project_id column, and returns
// the ids; its rows are closed before the caller's next statement.
func formerOwners(tx *sql.Tx, query string, args ...any) ([]int64, error) {
	rows, err := tx.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// moveDailyRows moves the agent_log_daily rows of workbench `from` to workbench
// `to` (summed into a row `to` has for the same day and agent) once `from` has no session
// left. Runs inside AdoptAgentLogSessions' transaction.
func moveDailyRows(tx *sql.Tx, from, to int64) error {
	var left bool
	if err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM agent_log_sessions WHERE project_id = ?)`, from).Scan(&left); err != nil {
		return err
	}
	if left {
		return nil
	}
	if _, err := tx.Exec(`INSERT INTO agent_log_daily (project_id, day, agent, sessions, calls,
			input_tokens, cache_read_tokens, cache_write_tokens, output_tokens,
			cost_usd, cost_work, cost_instructions, cost_tooling, cost_output, cost_not_measured, cost_wt_tools, cost_wt_brief,
			sig_calls, sig_cost, sig_input_tokens, sig_cache_read_tokens, sig_cache_write_tokens, sig_output_tokens, sig_sessions, sig_parser, sig_results, written_at)
		SELECT ?, day, agent, sessions, calls,
			input_tokens, cache_read_tokens, cache_write_tokens, output_tokens,
			cost_usd, cost_work, cost_instructions, cost_tooling, cost_output, cost_not_measured, cost_wt_tools, cost_wt_brief,
			sig_calls, sig_cost, sig_input_tokens, sig_cache_read_tokens, sig_cache_write_tokens, sig_output_tokens, sig_sessions, sig_parser, sig_results, written_at
		FROM agent_log_daily WHERE project_id = ?
		ON CONFLICT(project_id, day, agent) DO UPDATE SET
			sessions = sessions + excluded.sessions, calls = calls + excluded.calls,
			input_tokens = input_tokens + excluded.input_tokens, cache_read_tokens = cache_read_tokens + excluded.cache_read_tokens,
			cache_write_tokens = cache_write_tokens + excluded.cache_write_tokens, output_tokens = output_tokens + excluded.output_tokens,
			cost_usd = cost_usd + excluded.cost_usd, cost_work = cost_work + excluded.cost_work,
			cost_instructions = cost_instructions + excluded.cost_instructions, cost_tooling = cost_tooling + excluded.cost_tooling,
			cost_output = cost_output + excluded.cost_output, cost_not_measured = cost_not_measured + excluded.cost_not_measured,
			cost_wt_tools = cost_wt_tools + excluded.cost_wt_tools, cost_wt_brief = cost_wt_brief + excluded.cost_wt_brief,
			sig_calls = sig_calls + excluded.sig_calls, sig_cost = sig_cost + excluded.sig_cost,
			sig_input_tokens = sig_input_tokens + excluded.sig_input_tokens,
			sig_cache_read_tokens = sig_cache_read_tokens + excluded.sig_cache_read_tokens,
			sig_cache_write_tokens = sig_cache_write_tokens + excluded.sig_cache_write_tokens,
			sig_output_tokens = sig_output_tokens + excluded.sig_output_tokens,
			sig_sessions = sig_sessions + excluded.sig_sessions, sig_parser = sig_parser + excluded.sig_parser,
			sig_results = sig_results + excluded.sig_results,
			written_at = max(written_at, excluded.written_at)`, to, from); err != nil {
		return err
	}
	// The rows now live under to: this removes the moved copies only.
	_, err := tx.Exec(`DELETE FROM agent_log_daily WHERE project_id = ?`, from)
	return err
}

// AgentLogSessionFolder returns the folder a stored session was matched to.
func (d *DB) AgentLogSessionFolder(sessionUUID string) (string, bool, error) {
	var folder string
	err := d.QueryRow(`SELECT folder_path FROM agent_log_sessions WHERE session_uuid = ?`, sessionUUID).Scan(&folder)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return folder, err == nil, err
}

// AgentLogSessionFolders returns the folder each stored one of agent's
// sessions was matched to, by session id.
func (d *DB) AgentLogSessionFolders(agent string, sessions []string) (map[string]string, error) {
	ids, err := json.Marshal(sessions) // one argument, however many there are
	if err != nil {
		return nil, fmt.Errorf("listing the folders of %s sessions: %w", agent, err)
	}
	out := map[string]string{}
	err = d.agentLogRows(`SELECT session_uuid, folder_path FROM agent_log_sessions
		WHERE agent = ? AND session_uuid IN (SELECT value FROM json_each(?))`, []any{agent, string(ids)},
		func(r *sql.Rows) error {
			var session, folder string
			if err := r.Scan(&session, &folder); err != nil {
				return err
			}
			out[session] = folder
			return nil
		})
	if err != nil {
		return nil, fmt.Errorf("listing the folders of %s sessions: %w", agent, err)
	}
	return out, nil
}

// SessionHomeCWD is the stored session's home working directory ("" when
// the session is not stored): a SessionLogs read that starts past offset 0
// resolves relative paths against it.
func (d *DB) SessionHomeCWD(sessionUUID string) (string, error) {
	var cwd string
	err := d.QueryRow(`SELECT home_cwd FROM agent_log_sessions WHERE session_uuid = ?`, sessionUUID).Scan(&cwd)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("reading session %s: %w", sessionUUID, err)
	}
	return cwd, nil
}

// CodexResumeState is what a codex rollout read that starts past offset 0
// needs from the stored session: its model and its home working directory
// ("" for both when the session is not stored).
func (d *DB) CodexResumeState(sessionUUID string) (model, homeCWD string, err error) {
	err = d.QueryRow(`SELECT model, home_cwd FROM agent_log_sessions WHERE session_uuid = ?`, sessionUUID).Scan(&model, &homeCWD)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	if err != nil {
		return "", "", fmt.Errorf("reading codex session %s: %w", sessionUUID, err)
	}
	return model, homeCWD, nil
}

// CodexSubagents lists the Codex sub-agent links stored under a root
// session, by depth, then id.
func (d *DB) CodexSubagents(sessionUUID string) ([]AgentSubagent, error) {
	var out []AgentSubagent
	err := d.agentLogRows(`SELECT agent_id, depth FROM agent_log_subagents WHERE session_uuid = ? ORDER BY depth, agent_id`,
		[]any{sessionUUID}, func(rs *sql.Rows) error {
			a := AgentSubagent{SessionUUID: sessionUUID}
			if err := rs.Scan(&a.AgentID, &a.Depth); err != nil {
				return err
			}
			out = append(out, a)
			return nil
		})
	if err != nil {
		return nil, fmt.Errorf("codex subagents of %s: %w", sessionUUID, err)
	}
	return out, nil
}

// AgentLaneBaseline reports whether a lane (a session's agent id, "" for the
// main agent) already has a stored api_call, and, when it has none, the
// baseline part bytes stored for it so far, so a later read can continue them.
// "+kind" keeps the planner on the session index: the kind index would walk
// every api_call when the lane has none.
func (d *DB) AgentLaneBaseline(sessionUUID, agentID string) (bool, map[string]int64, error) {
	var called bool
	if err := d.QueryRow(`SELECT EXISTS (SELECT 1 FROM agent_log_events
		WHERE session_uuid = ? AND agent_id = ? AND +kind = 'api_call')`, sessionUUID, agentID).Scan(&called); err != nil {
		return false, nil, fmt.Errorf("lane baseline: %w", err)
	}
	parts := map[string]int64{}
	if called {
		return true, parts, nil
	}
	err := d.agentLogRows(`SELECT part, bytes FROM agent_log_context_parts WHERE session_uuid = ? AND agent_id = ?`,
		[]any{sessionUUID, agentID}, func(r *sql.Rows) error {
			var part string
			var n int64
			if err := r.Scan(&part, &n); err != nil {
				return err
			}
			parts[part] = n
			return nil
		})
	if err != nil {
		return false, nil, fmt.Errorf("lane baseline parts: %w", err)
	}
	return false, parts, nil
}

// RepriceAgentLogEvents recomputes cost for api_call rows priced with an
// older table version, from their stored tokens, by the agent of the row's
// session (an event whose session row is missing is priced as Claude).
func (d *DB) RepriceAgentLogEvents(version int, price func(agent, model, speed string, in, out, cacheRead, cw5m, cw1h int64) (float64, bool)) (int, error) {
	type row struct {
		id                     int64
		agent, model, speed    string
		in, out, cr, cw5, cw1h int64
	}
	var todo []row
	err := d.agentLogRows(`SELECT e.id, COALESCE(s.agent, 'claude'), e.name, e.speed, e.input_tokens, e.output_tokens,
		e.cache_read_tokens, e.cache_write_5m_tokens, e.cache_write_1h_tokens
		FROM agent_log_events e LEFT JOIN agent_log_sessions s ON s.session_uuid = e.session_uuid
		WHERE e.kind = 'api_call' AND e.price_version < ?`, []any{version},
		func(rs *sql.Rows) error {
			var r row
			if err := rs.Scan(&r.id, &r.agent, &r.model, &r.speed, &r.in, &r.out, &r.cr, &r.cw5, &r.cw1h); err != nil {
				return err
			}
			todo = append(todo, r)
			return nil
		})
	if err != nil {
		return 0, err
	}
	// One short transaction per slice, so a price bump never holds the write
	// lock for every outdated row at once; a failed slice leaves its rows at
	// the old version for the next scan.
	done := 0
	for len(todo) > 0 {
		n := min(len(todo), agentLogRepriceSlice)
		err = d.withTx(func(tx *sql.Tx) error {
			for _, r := range todo[:n] {
				usd, known := price(r.agent, r.model, r.speed, r.in, r.out, r.cr, r.cw5, r.cw1h)
				if _, err := tx.Exec(`UPDATE agent_log_events SET cost_usd = ?, cost_estimated = ?, price_version = ? WHERE id = ?`,
					usd, !known, version, r.id); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return done, err
		}
		done += n
		todo = todo[n:]
	}
	return done, nil
}

// agentLogRepriceSlice is how many rows one reprice transaction updates
// (a variable so tests can force several slices).
var agentLogRepriceSlice = 1000

// AgentLogStats aggregates the stored analytics of one workbench.
func (d *DB) AgentLogStats(projectID int64) (*AgentLogStats, error) {
	st := &AgentLogStats{Tools: []AgentLogCount{}, Outcomes: map[string]int{}, Skills: []AgentLogSkill{}, PerSession: []AgentLogSessionStat{}}
	err := d.QueryRow(`SELECT COUNT(*), COALESCE(SUM(t.input_tokens),0), COALESCE(SUM(t.output_tokens),0),
		COALESCE(SUM(t.cache_read_tokens),0), COALESCE(SUM(t.cache_write_5m_tokens),0), COALESCE(SUM(t.cache_write_1h_tokens),0),
		COALESCE(SUM(t.cost_usd),0), COALESCE(SUM(t.cost_estimated_calls),0), COALESCE(SUM(t.owner_turns),0),
		COALESCE(SUM(s.reported_cost_usd),0)
		FROM agent_log_sessions s LEFT JOIN agent_log_session_totals t ON t.session_uuid = s.session_uuid
		WHERE s.project_id = ?`, projectID).Scan(&st.Sessions, &st.Tokens.Input, &st.Tokens.Output, &st.Tokens.CacheRead,
		&st.Tokens.CacheWrite5m, &st.Tokens.CacheWrite1h, &st.CostUSD, &st.CostEstimatedCalls, &st.OwnerTurns, &st.ReportedCostUSD)
	if err != nil {
		return nil, fmt.Errorf("agent log totals: %w", err)
	}
	if err := d.agentLogRows(`SELECT e.name, COUNT(*) FROM agent_log_events e JOIN agent_log_sessions s ON s.session_uuid = e.session_uuid
		WHERE s.project_id = ? AND e.kind = 'tool' GROUP BY e.name ORDER BY COUNT(*) DESC, e.name LIMIT 20`, []any{projectID},
		func(r *sql.Rows) error {
			var c AgentLogCount
			if err := r.Scan(&c.Name, &c.Count); err != nil {
				return err
			}
			st.Tools = append(st.Tools, c)
			return nil
		}); err != nil {
		return nil, fmt.Errorf("agent log tools: %w", err)
	}
	if err := d.agentLogRows(`SELECT e.outcome, COUNT(*) FROM agent_log_events e JOIN agent_log_sessions s ON s.session_uuid = e.session_uuid
		WHERE s.project_id = ? AND e.kind = 'tool' GROUP BY e.outcome`, []any{projectID},
		func(r *sql.Rows) error {
			var o string
			var n int
			if err := r.Scan(&o, &n); err != nil {
				return err
			}
			st.Outcomes[o] = n
			return nil
		}); err != nil {
		return nil, fmt.Errorf("agent log outcomes: %w", err)
	}
	if err := d.agentLogRows(`SELECT e.name, COALESCE(SUM(e.trigger = 'proactive'),0), COALESCE(SUM(e.trigger = 'slash'),0),
		COALESCE(SUM(e.trigger = 'read'),0)
		FROM agent_log_events e JOIN agent_log_sessions s ON s.session_uuid = e.session_uuid
		WHERE s.project_id = ? AND e.kind = 'skill' GROUP BY e.name ORDER BY COUNT(*) DESC, e.name`, []any{projectID},
		func(r *sql.Rows) error {
			var k AgentLogSkill
			if err := r.Scan(&k.Name, &k.Proactive, &k.Slash, &k.Read); err != nil {
				return err
			}
			st.Skills = append(st.Skills, k)
			return nil
		}); err != nil {
		return nil, fmt.Errorf("agent log skills: %w", err)
	}
	if err := d.agentLogRows(`SELECT s.session_uuid, s.started_at, s.ended_at, s.model, COALESCE(t.api_calls,0),
		COALESCE(t.cost_usd,0), s.reported_cost_usd, COALESCE(t.tool_errors,0)
		FROM agent_log_sessions s LEFT JOIN agent_log_session_totals t ON t.session_uuid = s.session_uuid
		WHERE s.project_id = ? ORDER BY s.started_at DESC LIMIT 50`, []any{projectID},
		func(r *sql.Rows) error {
			var p AgentLogSessionStat
			if err := r.Scan(&p.SessionUUID, &p.StartedAt, &p.EndedAt, &p.Model, &p.APICalls, &p.CostUSD, &p.ReportedCostUSD, &p.ToolErrors); err != nil {
				return err
			}
			st.PerSession = append(st.PerSession, p)
			return nil
		}); err != nil {
		return nil, fmt.Errorf("agent log sessions: %w", err)
	}
	return st, nil
}

func (d *DB) agentLogRows(q string, args []any, each func(*sql.Rows) error) error {
	return d.agentLogRowsContext(context.Background(), q, args, each)
}

// agentLogRowsContext is agentLogRows stopping when ctx is done.
func (d *DB) agentLogRowsContext(ctx context.Context, q string, args []any, each func(*sql.Rows) error) error {
	rows, err := d.QueryContext(ctx, q, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := each(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

// ImportProgress is a workbench's agent_log_import row: how far its history
// import got as of its last scan (spec D6).
type ImportProgress struct {
	Complete    bool   // the last scan finished its listing without a budget stop
	FilesStored int    // the workbench's transcripts stored so far
	UpdatedAt   string // RFC 3339 UTC
}

// SetImportProgress upserts the workbench's import progress row.
func (d *DB) SetImportProgress(projectID int64, complete bool, filesStored int, now time.Time) error {
	_, err := d.Exec(`INSERT INTO agent_log_import (project_id, complete, files_stored, updated_at) VALUES (?, ?, ?, ?)
		ON CONFLICT (project_id) DO UPDATE SET complete = excluded.complete, files_stored = excluded.files_stored,
		updated_at = excluded.updated_at`, projectID, complete, filesStored, now.UTC().Format(time.RFC3339))
	if err != nil {
		return fmt.Errorf("upserting agent_log_import: %w", err)
	}
	return nil
}

// ImportProgress returns the workbench's import progress, nil when no scan
// recorded any yet.
func (d *DB) ImportProgress(projectID int64) (*ImportProgress, error) {
	var p ImportProgress
	err := d.QueryRow(`SELECT complete, files_stored, updated_at FROM agent_log_import WHERE project_id = ?`, projectID).
		Scan(&p.Complete, &p.FilesStored, &p.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading import progress: %w", err)
	}
	return &p, nil
}

// StoredTranscripts counts the workbench's stored main transcripts: the
// distinct source files of its sessions (a subagent's session row points at
// its parent's transcript).
func (d *DB) StoredTranscripts(projectID int64) (int, error) {
	var n int
	if err := d.QueryRow(`SELECT COUNT(DISTINCT source_path) FROM agent_log_sessions WHERE project_id = ?`, projectID).Scan(&n); err != nil {
		return 0, fmt.Errorf("counting stored transcripts: %w", err)
	}
	return n, nil
}

// UpsertAgentSubagent stores one subagent's meta row on its own, for a
// transcript that did not change but whose meta file might have. It reads
// first and writes only when the row differs from the stored one; it does
// nothing when the session row is absent (the row references it). Reports
// whether it wrote.
func (d *DB) UpsertAgentSubagent(a AgentSubagent) (bool, error) {
	var sessions int
	if err := d.QueryRow(`SELECT COUNT(*) FROM agent_log_sessions WHERE session_uuid = ?`, a.SessionUUID).Scan(&sessions); err != nil {
		return false, fmt.Errorf("reading session for subagent: %w", err)
	}
	if sessions == 0 {
		return false, nil
	}
	var typ string
	var depth int
	var finished sql.NullBool
	err := d.QueryRow(`SELECT agent_type, depth, finished FROM agent_log_subagents WHERE session_uuid = ? AND agent_id = ?`,
		a.SessionUUID, a.AgentID).Scan(&typ, &depth, &finished)
	if err == nil && typ == a.AgentType && depth == a.Depth && finished.Valid == (a.Finished != nil) &&
		(a.Finished == nil || finished.Bool == *a.Finished) {
		return false, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("reading subagent: %w", err)
	}
	if _, err := d.Exec(`INSERT INTO agent_log_subagents (session_uuid, agent_id, agent_type, depth, finished) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(session_uuid, agent_id) DO UPDATE SET agent_type = excluded.agent_type,
		depth = excluded.depth, finished = excluded.finished`,
		a.SessionUUID, a.AgentID, a.AgentType, a.Depth, a.Finished); err != nil {
		return false, fmt.Errorf("upserting subagent: %w", err)
	}
	return true, nil
}

// OwnerTurnTimes returns when the owner typed a turn (kind owner_turn,
// trigger owner) in the sessions of a workbench, at or after since, in no
// particular order. Rows whose ts does not parse are left out.
func (d *DB) OwnerTurnTimes(projectID int64, since time.Time) ([]time.Time, error) {
	rows, err := d.Query(`SELECT e.ts FROM agent_log_events e
		JOIN agent_log_sessions s ON s.session_uuid = e.session_uuid
		WHERE s.project_id = ? AND e.kind = 'owner_turn' AND e.trigger = 'owner'
			AND julianday(e.ts) >= julianday(?)`, projectID, since.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return nil, fmt.Errorf("reading owner turns of workbench %d: %w", projectID, err)
	}
	defer rows.Close()
	var out []time.Time
	for rows.Next() {
		var ts string
		if err := rows.Scan(&ts); err != nil {
			return nil, fmt.Errorf("scanning owner turn: %w", err)
		}
		if t, err := time.Parse(time.RFC3339Nano, ts); err == nil {
			out = append(out, t)
		}
	}
	return out, rows.Err()
}

// EncodeInserts is an api_call's inserts column: the positive byte counts per
// class as a JSON object (keys sorted by encoding/json), "" when none.
func EncodeInserts(m map[string]int64) string {
	out := make(map[string]int64, len(m))
	for k, v := range m {
		if v > 0 {
			out[k] = v
		}
	}
	if len(out) == 0 {
		return ""
	}
	b, err := json.Marshal(out)
	if err != nil {
		return ""
	}
	return string(b)
}

// DecodeInserts reads an inserts column; "" or a value that does not parse
// is nil, and a non-positive count is dropped.
func DecodeInserts(s string) map[string]int64 {
	if s == "" {
		return nil
	}
	var m map[string]int64
	if json.Unmarshal([]byte(s), &m) != nil {
		return nil
	}
	maps.DeleteFunc(m, func(_ string, v int64) bool { return v <= 0 })
	if len(m) == 0 {
		return nil
	}
	return m
}
