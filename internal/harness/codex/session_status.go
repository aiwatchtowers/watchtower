package codex

import (
	"bytes"

	"watchtower/internal/sessionagent"
)

func (adapter) NewProgramStatus() sessionagent.ProgramStatus { return &codexProgramStatus{} }

func (s *codexProgramStatus) PermissionPrompt() *bool { return s.permissionPrompt }

// codexProgramStatus observes the TUI's OSC 7501 status independently of
// the PermissionRequest hook. The hook precedes routing to the automatic
// reviewer or to the owner. Only the TUI knows a dialog is on screen.
type codexProgramStatus struct {
	permissionPrompt *bool
	pending          []byte
	reportedError    bool
}

const codexStatusPrefix = "\x1b]7501;state="

// Observe retains at most one unfinished report across PTY reads. Snapshot
// pointers handed to a concurrent List caller are immutable.
func (s *codexProgramStatus) Observe(chunk []byte) {
	if len(s.pending) > 0 {
		chunk = append(s.pending, chunk...)
		s.pending = nil
	}
	for len(chunk) > 0 {
		i := bytes.IndexByte(chunk, '\x1b')
		if i < 0 {
			return
		}
		chunk = chunk[i:]
		if len(chunk) < len(codexStatusPrefix) && bytes.HasPrefix([]byte(codexStatusPrefix), chunk) {
			s.pending = bytes.Clone(chunk)
			return
		}
		if !bytes.HasPrefix(chunk, []byte(codexStatusPrefix)) {
			chunk = chunk[1:]
			continue
		}
		payload := chunk[len(codexStatusPrefix):]
		end := bytes.IndexAny(payload, "\a\x1b")
		if end < 0 || (payload[end] == '\x1b' && end+1 == len(payload)) {
			// Even the longest known status fits in 64 bytes.
			if len(chunk) <= 64 {
				s.pending = bytes.Clone(chunk)
			} else if end >= 0 {
				s.pending = []byte{'\x1b'}
			}
			return
		}
		if payload[end] == '\a' || payload[end+1] == '\\' {
			s.set(payload[:end])
			chunk = payload[end+1:]
		} else {
			// Another escape cancelled this report.
			chunk = payload[end:]
		}
	}
}

func (s *codexProgramStatus) ReportedError() bool { return s.reportedError }

func (s *codexProgramStatus) set(payload []byte) {
	switch string(payload) {
	case "blocked:app=codex:kind=permission":
		s.permissionPrompt = new(true)
	case "working:app=codex":
		s.permissionPrompt = new(false)
	case "error:app=codex":
		s.permissionPrompt = nil
		s.reportedError = true
		return
	case "idle:app=codex":
		// Acknowledging a failed turn changes error to idle. The watcher may
		// still need its next tick to see the committed rollout completion.
		s.permissionPrompt = nil
		return
	case "done:app=codex", "blocked:app=codex:kind=question",
		"blocked:app=codex:kind=auth", "clear":
		s.permissionPrompt = nil
	default:
		return
	}
	s.reportedError = false
}
