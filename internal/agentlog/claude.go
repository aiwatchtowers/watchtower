package agentlog

import (
	"bufio"

	"watchtower/internal/agentfiles"
	"watchtower/internal/agentlogdb"
)

// ParserVersion is stamped on a Claude transcript's agent_log_files row;
// bump it when parsing changes so present files are reparsed from 0
// (idempotent keys, AGENTLOG-03). CodexParserVersion is a Codex rollout's
// (spec 2026-11-03 §4.7, D56): 5 corrects the stored fresh-input and
// cache-write split once without rereading Claude transcripts.
const (
	ParserVersion      = 4
	CodexParserVersion = 5
)

// parserVersionFor is the parser version a file row of agent must carry to
// count as read by this build. Every comparison with or stamp of a stored
// file's version goes through it (TestParserVersionComparedOnlyThroughHelper).
func parserVersionFor(agent string) int {
	if agent == AgentCodex {
		return CodexParserVersion
	}
	return ParserVersion
}

// MaxLineBytes is the longest transcript line a parser reads; a longer one
// is skipped and counted.
const MaxLineBytes = 8 << 20

type ParseOptions struct {
	Path     string
	Folder   string
	Subagent bool
	AgentID  string
	// KnownSkills seeds the slash-skill set: names from skill_listing
	// attachments before the parse's start offset (Claude Code writes the
	// listing once near the start of a session).
	KnownSkills []string
	// PriorSkills, when set, returns the skill_listing names before the
	// parse's start offset. It is called at most once, on the first slash
	// command whose name is not already known, so an incremental read does
	// not reread the file's prefix every scan.
	PriorSkills func() ([]string, error)
	// LaneBaseline, when set, is asked once per lane (session uuid) of a read
	// that does not start at offset 0, on the lane's first baseline record:
	// called says the lane's first API call is already stored (its baseline
	// is complete); otherwise parts are the bytes stored so far, which this
	// read continues until the lane's first call.
	LaneBaseline func(sid string) (called bool, parts map[string]int64, err error)
	// MaxRows stops the parse after the line that brings the produced events
	// plus tool results to MaxRows (0 = read to the end); More then says the
	// input may hold further complete lines.
	MaxRows int
	// SessionUUID is the codex session a rollout belongs to (ParseCodex
	// only): the terminal session row's id, known before the read, so a read
	// that starts past session_meta still knows its session.
	SessionUUID string
	// CodexModel and CodexCWD seed a codex read that does not start at
	// offset 0: the stored session's model and working directory (ParseCodex
	// only).
	CodexModel, CodexCWD string
	// CodexLineage seeds the same read with the rollout's lineage
	// (codexLineage, read from its head by codexHead): the session_meta lines
	// it comes from sit before the read's offset (ParseCodex only).
	CodexLineage string
	// CodexPriorModel, when set, returns the model of the last turn_context
	// before a sub-agent read's start offset. It is called at most once, on
	// a token line read before any turn_context of this read (the root's
	// model is seeded from its session row; a sub-agent has none).
	CodexPriorModel func() (string, error)
	// Depth is a Codex sub-agent rollout's depth below its root (1 = a
	// child of the root; 0 = the root). ParseCodex reads a rollout with
	// AgentID set as that sub-agent of SessionUUID (ParseCodex only).
	Depth int
}

type ParseResult struct {
	Sessions    map[string]*agentlogdb.AgentLogSession
	Events      []agentlogdb.AgentLogEvent
	ToolResults []agentlogdb.AgentToolResult
	// ContextParts are the baseline parts of each lane's first API call, as
	// far as they are known (a lane still before its first call stores what
	// it has; the next read continues it); SkillListing is every listed skill.
	ContextParts []agentlogdb.AgentContextPart
	SkillListing []agentlogdb.AgentSkillListed
	Unknown      map[string]int
	LongLines    int
	Consumed     int64
	More         bool     // stopped at MaxRows, not at the end of the input
	Skills       []string // every skill name known at the end of the parse (seed for the next slice)
	PriorLoaded  bool     // PriorSkills was called: Skills includes the listings before the start
	CodexLineage string   // the rollout's lineage at the end of the parse (seed for the next slice; ParseCodex only)
	// CodexUsageMismatch counts the token lines of this parse whose fresh
	// input came out negative (input − cached − cache write < 0): stored as
	// 0 and counted, never floored silently (ParseCodex only).
	CodexUsageMismatch int
	// CodexModel and CodexCWD are the model and working directory at the end
	// of the parse (seed for the next slice; ParseCodex only).
	CodexModel, CodexCWD string
	// CodexModelSeen: the parse read a turn_context or asked CodexPriorModel,
	// so the next slice needs no prior model (ParseCodex only).
	CodexModelSeen bool
	// Subagents are the Codex sub-agent links of this parse's spawn events
	// (collab_agent_spawn_end), stored with the slice, and CodexSpawns the
	// spawn tool rows they link (ParseCodex only).
	Subagents   []agentlogdb.AgentSubagent
	CodexSpawns []agentlogdb.AgentSpawn
}

// NextLine returns one '\n'-terminated line (agentfiles.NextLine).
func NextLine(br *bufio.Reader, limit int) ([]byte, int64, bool, error) {
	return agentfiles.NextLine(br, limit)
}
