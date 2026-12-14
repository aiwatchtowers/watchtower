package copilot

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"watchtower/internal/agentfiles"
	"watchtower/internal/harness"
	"watchtower/internal/sessionfeed"
)

// The feed reader of a Copilot session: <home>/session-state/<id>/events.jsonl
// (no published schema; shapes from capture 1.0.125, CAPTURE.md row 0.1) read
// into the same chat entries the Codex rollout reader produces — the owner's
// prompts (brief and ask answers classified by sessionfeed) and the agent's
// text. Read-only: Copilot is the file's only writer.

// eventsFormat is the events.jsonl format this reader knows: session.start's
// data.version as capture 1.0.125 wrote it.
const eventsFormat = 1

// eventsFile is the transcript's name inside its session folder.
const eventsFile = "events.jsonl"

// eventUnsupportedFormat is the EventType of the notice a transcript in
// another format gets, once per session.start.
const eventUnsupportedFormat = "unsupported_format"

// eventLine is one line of events.jsonl: every line is
// {type, data, id, parentId, timestamp}.
type eventLine struct {
	Type      string          `json:"type"`
	Data      json.RawMessage `json:"data"`
	ID        string          `json:"id"`
	Timestamp string          `json:"timestamp"`
}

// knownEvents are the event types capture 1.0.125 recorded. Only
// user.message and assistant.message become entries; the rest are read and
// passed over. A type outside the list is counted (ParseStats.Unknown).
// hook.start, hook.end, session.context_changed and session.shutdown were
// seen in the capture's hook-file runs and carry nothing the feed shows.
var knownEvents = map[string]bool{
	"session.start": true, "session.model_change": true, "session.auto_mode_resolved": true,
	"session.info": true, "instruction.update": true, "user.message": true, "system.message": true,
	"assistant.turn_start": true, "session.tool_baseline": true, "session.usage_record": true,
	"assistant.message": true, "assistant.turn_end": true, "session.usage_checkpoint": true,
	"tool.execution_start": true, "permission.requested": true, "permission.completed": true,
	"tool.execution_complete": true, "abort": true,
	"hook.start": true, "hook.end": true, "session.context_changed": true, "session.shutdown": true,
}

// ParseStats is what a read saw beside its entries: Unknown counts the lines
// it could not read (an event type it does not know, a known message whose
// text field is gone, a line that is no JSON); Version is the CLI version
// the read's session.start names ("" when the read did not reach one).
type ParseStats struct {
	Unknown int
	Version string
}

// parseEvents reads the complete lines of events.jsonl from r (positioned at
// start) into chat entries. The cursor (Result.Offset) stops after the last
// newline: a line Copilot is still writing is read whole by the next call
// from that cursor. An over-long line is skipped (Result.Skipped).
func parseEvents(r io.Reader, start int64, conv string) (*sessionfeed.Result, ParseStats, error) {
	res := &sessionfeed.Result{Offset: start, Unknown: map[string]int{}}
	var stats ParseStats
	br := bufio.NewReaderSize(r, 64<<10)
	for {
		raw, n, complete, err := agentfiles.NextLine(br, sessionfeed.MaxLineBytes)
		if !complete {
			if err != nil && !errors.Is(err, io.EOF) {
				return nil, stats, fmt.Errorf("reading copilot events: %w", err)
			}
			break
		}
		res.Offset += n
		if raw == nil {
			res.Skipped++
			continue
		}
		var l eventLine
		if json.Unmarshal(raw, &l) != nil {
			res.Unknown["<invalid>"]++
			stats.Unknown++
			continue
		}
		e, ok, readable := eventEntry(l, &stats)
		if !readable {
			res.Unknown[l.Type]++
			stats.Unknown++
			continue
		}
		if ok {
			e.At, e.Conversation = stampOf(l.Timestamp), conv
			res.Entries = append(res.Entries, e)
		}
	}
	return res, stats, nil
}

// eventEntry maps one line to a chat entry (ok), or to none; readable is
// false for a line this reader cannot read: an unknown type, or a known
// message whose text field is missing (a renamed field of a newer CLI).
func eventEntry(l eventLine, stats *ParseStats) (e sessionfeed.Entry, ok, readable bool) {
	if !knownEvents[l.Type] {
		return sessionfeed.Entry{}, false, false
	}
	switch l.Type {
	case "session.start":
		e, ok := formatNotice(l, stats)
		return e, ok, true
	case "user.message", "assistant.message":
		var d struct {
			Content *string `json:"content"`
		}
		if json.Unmarshal(l.Data, &d) != nil || d.Content == nil {
			return sessionfeed.Entry{}, false, false
		}
		if l.Type == "user.message" {
			e, ok := ownerEntry(l.ID, *d.Content)
			return e, ok, true
		}
		text := strings.TrimSpace(*d.Content)
		if text == "" {
			// A message that only calls tools.
			return sessionfeed.Entry{}, false, true
		}
		return sessionfeed.Entry{ID: l.ID, Kind: sessionfeed.KindAgent, Text: text}, true, true
	}
	return sessionfeed.Entry{}, false, true
}

// formatNotice records session.start's CLI version and, when its format is
// not the one this reader knows, the notice that says so: the feed shows
// what it can read, and the owner sees why lines may be missing. The
// notice's id is the session.start line's, so every re-read upserts the
// same entry.
func formatNotice(l eventLine, stats *ParseStats) (sessionfeed.Entry, bool) {
	var d struct {
		Version        *int   `json:"version"`
		CopilotVersion string `json:"copilotVersion"`
	}
	if json.Unmarshal(l.Data, &d) != nil {
		return sessionfeed.Entry{}, false
	}
	stats.Version = d.CopilotVersion
	if d.Version != nil && *d.Version == eventsFormat {
		return sessionfeed.Entry{}, false
	}
	format := "an unnamed format"
	if d.Version != nil {
		format = "format " + strconv.Itoa(*d.Version)
	}
	cli := "This Copilot CLI"
	if d.CopilotVersion != "" {
		cli = "Copilot CLI " + d.CopilotVersion
	}
	return sessionfeed.Entry{
		ID: l.ID, Kind: sessionfeed.KindEvent, EventType: eventUnsupportedFormat,
		Title: "Session log format changed",
		Text: cli + " writes its session log in " + format + "; Watchtower reads format " +
			strconv.Itoa(eventsFormat) + ", so some lines may be missing from this chat.",
	}, true
}

// ownerEntry classifies an owner prompt the way every dialect does, the
// workbench brief included.
func ownerEntry(id, text string) (sessionfeed.Entry, bool) {
	e, ok := sessionfeed.ClassifyUserText(id, text)
	if ok && e.Kind == sessionfeed.KindOwner && strings.HasPrefix(e.Text, sessionfeed.BriefPrefix) {
		e.Kind = sessionfeed.KindBrief
	}
	return e, ok
}

// stampOf parses a line's timestamp; zero when it does not parse.
func stampOf(timestamp string) time.Time {
	if at, err := time.Parse(time.RFC3339Nano, timestamp); err == nil {
		return at.UTC()
	}
	return time.Time{}
}

// sessionIDRe is a Copilot session id: a UUID (--session-id).
var sessionIDRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// LocateEvents finds a Copilot session's events.jsonl: the stored path when
// it is an absolute regular file <…>/<sessionID>/events.jsonl, else
// home/session-state/<sessionID>/events.jsonl, which must resolve inside
// home's session-state folder. ok is false when none exists or sessionID is
// no session id.
func LocateEvents(home, sessionID, storedPath string) (string, bool) {
	if !sessionIDRe.MatchString(sessionID) {
		return "", false
	}
	if filepath.IsAbs(storedPath) && filepath.Base(storedPath) == eventsFile &&
		filepath.Base(filepath.Dir(storedPath)) == sessionID {
		if st, err := os.Stat(storedPath); err == nil && st.Mode().IsRegular() {
			return storedPath, true
		}
	}
	if home == "" {
		return "", false
	}
	root, err := filepath.EvalSymlinks(filepath.Join(home, "session-state"))
	if err != nil {
		return "", false
	}
	p, err := filepath.EvalSymlinks(filepath.Join(root, sessionID, eventsFile))
	if err != nil || !strings.HasPrefix(p, root+string(filepath.Separator)) {
		return "", false
	}
	if st, err := os.Stat(p); err != nil || !st.Mode().IsRegular() {
		return "", false
	}
	return p, true
}

// The feed (sessionfeed.Rollouts): the session feed reads a conversation
// whose Harness is Copilot through these.

// ParseRollout implements sessionfeed.Rollouts.
func (Module) ParseRollout(r io.Reader, startOffset int64, conv string) (*sessionfeed.Result, error) {
	res, _, err := parseEvents(r, startOffset, conv)
	return res, err
}

// LocateRollout implements sessionfeed.Rollouts; home is the Copilot home.
func (Module) LocateRollout(home, sessionID, storedPath string) (string, bool) {
	return LocateEvents(home, sessionID, storedPath)
}

// TranscriptDir implements harness.Feed: the session-state folder under the
// Copilot home ("" when the home is unknown).
func (Module) TranscriptDir(e harness.Env) string {
	h := homeDir(e)
	if h == "" {
		return ""
	}
	return filepath.Join(h, "session-state")
}

var (
	_ harness.Feed         = Module{}
	_ sessionfeed.Rollouts = Module{}
)
