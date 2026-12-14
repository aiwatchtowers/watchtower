package agentlog

import (
	"errors"
	"io"

	"watchtower/internal/agentkind"
	"watchtower/internal/harness"
)

// The agent column of a transcript's file and session rows: Claude Code, or a
// Codex rollout (ask #507, decision D).
const (
	AgentClaude = "claude"
	AgentCodex  = "codex"
)

// CodexRollouts is the Codex rollout dialect the importer reads a workbench's
// Codex sessions with. It lives in the Codex harness module
// (internal/harness/codex), which imports this package, so the importer finds
// it through the harness registry instead of importing it.
type CodexRollouts interface {
	// ParseAnalytics reads complete lines of a rollout from r (positioned at
	// startOffset) into rows, as TranscriptParser does for a Claude transcript.
	ParseAnalytics(r io.Reader, startOffset int64, o ParseOptions) (*ParseResult, error)
	// RolloutHead reads a rollout's head from r: the cwd of session id's own
	// session_meta and the rollout's lineage (ParseOptions.CodexLineage).
	RolloutHead(r io.Reader, id string) (cwd, lineage string, err error)
	// RolloutPriorModel is the model of the last turn_context in r.
	RolloutPriorModel(r io.Reader) (string, error)
}

// ErrNoCodexModule is a Codex rollout read in a binary without the Codex
// harness module registered: the read fails as an unreadable rollout does,
// never guessing the dialect.
var ErrNoCodexModule = errors.New("agentlog: the codex harness module is not registered")

// codexRollouts is the registered Codex module's dialect.
func codexRollouts() (CodexRollouts, error) {
	h, err := harness.Lookup(harness.ID(agentkind.Codex))
	if err != nil {
		return nil, ErrNoCodexModule
	}
	d, ok := harness.As[CodexRollouts](h)
	if !ok {
		return nil, ErrNoCodexModule
	}
	return d, nil
}

// ParseCodex reads a Codex rollout through the registered Codex module
// (CodexRollouts.ParseAnalytics); ErrNoCodexModule without one.
func ParseCodex(r io.Reader, startOffset int64, o ParseOptions) (*ParseResult, error) {
	d, err := codexRollouts()
	if err != nil {
		return nil, err
	}
	return d.ParseAnalytics(r, startOffset, o)
}

// TranscriptParser is the transcript dialect of a harness whose files the
// scanner reads in slices (Claude Code's JSONL transcripts). It lives in that
// harness's module, which imports this package, so the scanner finds it
// through the harness registry by the agent id the file's row carries.
type TranscriptParser interface {
	// ParseAnalytics reads complete lines of a transcript from r (positioned
	// at startOffset) into rows; a final line without '\n' is left for the
	// next scan and a bad line never fails the file.
	ParseAnalytics(r io.Reader, startOffset int64, o ParseOptions) (*ParseResult, error)
}

// ErrNoTranscriptModule is a transcript read in a binary without the module
// of its agent registered: the file fails as an unreadable one does (nothing
// stored, its offset unchanged), never guessing the dialect.
var ErrNoTranscriptModule = errors.New("agentlog: no harness module is registered for the transcript's agent")

// parseTranscript reads a transcript through the module registered for agent
// (TranscriptParser.ParseAnalytics); ErrNoTranscriptModule without one.
func parseTranscript(agent string, r io.Reader, startOffset int64, o ParseOptions) (*ParseResult, error) {
	h, err := harness.Lookup(harness.ID(agent))
	if err != nil {
		return nil, ErrNoTranscriptModule
	}
	d, ok := harness.As[TranscriptParser](h)
	if !ok {
		return nil, ErrNoTranscriptModule
	}
	return d.ParseAnalytics(r, startOffset, o)
}
