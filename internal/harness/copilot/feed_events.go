package copilot

import (
	"bufio"
	"bytes"
	"cmp"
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

// knownEvents are the event types Copilot writes: every type of the
// session-event schema of @github/copilot-sdk 1.0.34
// (dist/generated/session-events.d.ts, Copilot runtime 1.0.112), plus
// session.tool_baseline and session.usage_record, which capture 1.0.125
// recorded and the schema does not list. Only user.message,
// assistant.message and session.start are read for the feed (abort by
// LastTurn); the rest are passed over. A type outside the list is counted
// (ParseStats.Unknown).
var knownEvents = map[string]bool{
	"abort": true, "assistant.fusion_phase_activity": true, "assistant.fusion_phase_completed": true,
	"assistant.fusion_phase_failed": true, "assistant.fusion_phase_started": true, "assistant.idle": true,
	"assistant.intent": true, "assistant.message_delta": true, "assistant.message_start": true,
	"assistant.message": true, "assistant.reasoning_delta": true, "assistant.reasoning": true,
	"assistant.server_tool_progress": true, "assistant.streaming_delta": true,
	"assistant.tool_call_delta": true, "assistant.turn_end": true, "assistant.turn_start": true,
	"assistant.usage": true, "auto_mode_recovery_consent.completed": true,
	"auto_mode_recovery_consent.requested": true, "auto_mode_recovery.outcome": true,
	"auto_mode_switch.completed": true, "auto_mode_switch.requested": true, "capabilities.changed": true,
	"command.completed": true, "command.execute": true, "command.queued": true, "commands.changed": true,
	"elicitation.completed": true, "elicitation.requested": true, "exit_plan_mode.completed": true,
	"exit_plan_mode.requested": true, "external_tool.completed": true, "external_tool.requested": true,
	"hook.end": true, "hook.progress": true, "hook.start": true, "human_response.recorded": true,
	"ide.add_file_reference": true, "ide.connection_changed": true, "ide.elicitation_complete": true,
	"ide.selection_changed": true, "instruction.update": true, "mcp_app.tool_call_complete": true,
	"mcp.headers_refresh_completed": true, "mcp.headers_refresh_required": true, "mcp.oauth_completed": true,
	"mcp.oauth_recovery_completed": true, "mcp.oauth_required": true, "mcp.prompts.list_changed": true,
	"mcp.resources.list_changed": true, "mcp.tools.list_changed": true, "model.call_failure": true,
	"model.call_finished": true, "pending_messages.modified": true, "permission.assentDetected": true,
	"permission.carriedForward": true, "permission.completed": true, "permission.contextualAuthorization": true,
	"permission.messageAuthorization": true, "permission.messageAuthorizationDegraded": true,
	"permission.messageAuthorizationRead": true, "permission.requested": true, "sampling.completed": true,
	"sampling.requested": true, "session_limits_exhausted.completed": true,
	"session_limits_exhausted.requested": true, "session.auto_mode_resolved": true,
	"session.auto_tier_recommendation": true, "session.auto_tier_switch_failed": true,
	"session.autopilot_objective_changed": true, "session.autopilot_stopped": true,
	"session.background_tasks_changed": true, "session.binary_asset": true, "session.canvas.closed": true,
	"session.canvas.opened": true, "session.canvas.recorded": true, "session.canvas.registry_changed": true,
	"session.canvas.removed": true, "session.canvas.unavailable": true, "session.compaction_complete": true,
	"session.compaction_start": true, "session.compaction_summarized": true, "session.completion_receipt": true,
	"session.context_changed": true, "session.context_cleared": true, "session.custom_agents_updated": true,
	"session.custom_notification": true, "session.error": true, "session.extensions_loaded": true,
	"session.extensions.attachments_pushed": true, "session.fusion_completed": true,
	"session.fusion_resolved": true, "session.fusion_route_failed": true, "session.fusion_route_started": true,
	"session.handoff": true, "session.idle": true, "session.indexed_search": true, "session.info": true,
	"session.journal_link": true, "session.managed_plugin_progress": true,
	"session.managed_settings_enforced": true, "session.managed_settings_resolved": true,
	"session.mcp_server_needs_reconnect": true, "session.mcp_server_removed": true,
	"session.mcp_server_status_changed": true, "session.mcp_server_tools_loaded": true,
	"session.mcp_servers_loaded": true, "session.mode_changed": true, "session.mode_notice_delivered": true,
	"session.model_change": true, "session.model_deselected": true, "session.permission_recovery": true,
	"session.permissions_changed": true, "session.plan_changed": true, "session.quota_observation": true,
	"session.remote_steerable_changed": true, "session.resume": true, "session.schedule_cancelled": true,
	"session.schedule_created": true, "session.schedule_rearmed": true, "session.session_limits_changed": true,
	"session.shutdown": true, "session.skills_loaded": true, "session.snapshot_rewind": true,
	"session.start": true, "session.task_complete": true, "session.title_changed": true,
	"session.todos_changed": true, "session.tool_baseline": true, "session.tools_updated": true,
	"session.truncation": true, "session.usage_checkpoint": true, "session.usage_info": true,
	"session.usage_record": true, "session.warning": true, "session.workspace_file_changed": true,
	"skill.invoked": true, "subagent.completed": true, "subagent.configured": true, "subagent.deselected": true,
	"subagent.failed": true, "subagent.selected": true, "subagent.started": true, "system.message": true,
	"system.notification": true, "tool_search.activated": true, "tool.execution_complete": true,
	"tool.execution_partial_result": true, "tool.execution_progress": true, "tool.execution_start": true,
	"tool.shell_output": true, "tool.user_requested": true, "ui.ephemeral_query": true,
	"user_input.completed": true, "user_input.requested": true, "user.message": true,
	"workflow.run_settled": true, "workflow.run_started": true, "workflow.run_updated": true,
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
		lineStart := res.Offset
		res.Offset += n
		if raw == nil {
			res.Skipped++
			res.PassOver(lineStart, nil)
			continue
		}
		var l eventLine
		if json.Unmarshal(raw, &l) != nil {
			res.Unknown["<invalid>"]++
			res.PassOver(lineStart, raw)
			stats.Unknown++
			continue
		}
		if l.ID == "" {
			// A stable id for a line without one: every re-read of the
			// file finds the line at the same offset.
			l.ID = conv + "@" + strconv.FormatInt(lineStart, 10)
		}
		e, ok, readable := eventEntry(l, &stats)
		if !readable {
			res.Unknown[l.Type]++
			res.PassOver(lineStart, raw)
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
		Version        json.RawMessage `json:"version"`
		CopilotVersion string          `json:"copilotVersion"`
	}
	if json.Unmarshal(l.Data, &d) != nil {
		return sessionfeed.Entry{}, false
	}
	stats.Version = d.CopilotVersion
	format := "an unnamed format"
	if len(d.Version) > 0 && string(d.Version) != "null" {
		var v int
		if json.Unmarshal(d.Version, &v) != nil {
			format = "a format it does not number"
		} else if v == eventsFormat {
			return sessionfeed.Entry{}, false
		} else {
			format = "format " + strconv.Itoa(v)
		}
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

// OwnerPart implements sessionfeed.OwnerRecords.
func (Module) OwnerPart(_ sessionfeed.Conversation, rec sessionfeed.Part) (sessionfeed.Part, bool) {
	return rec.Get("data", "content"), !rec.Get("type").Not("user.message")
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
// it is an absolute <…>/<sessionID>/events.jsonl, else
// home/session-state/<sessionID>/events.jsonl, which must resolve inside
// home's session-state folder. Either is returned resolved, and only when
// the resolved file is a regular events.jsonl in a folder named sessionID:
// a session folder linked to another session's is not this session's. ok
// is false when none exists or sessionID is no session id.
func LocateEvents(home, sessionID, storedPath string) (string, bool) {
	if !sessionIDRe.MatchString(sessionID) {
		return "", false
	}
	if filepath.IsAbs(storedPath) && filepath.Base(storedPath) == eventsFile &&
		filepath.Base(filepath.Dir(storedPath)) == sessionID {
		if p, ok := sessionEvents(storedPath, sessionID); ok {
			return p, true
		}
	}
	if home == "" {
		return "", false
	}
	root, err := filepath.EvalSymlinks(filepath.Join(home, "session-state"))
	if err != nil {
		return "", false
	}
	p, ok := sessionEvents(filepath.Join(root, sessionID, eventsFile), sessionID)
	if !ok || !strings.HasPrefix(p, root+string(filepath.Separator)) {
		return "", false
	}
	return p, true
}

// sessionEvents resolves path and reports it when it is a regular
// events.jsonl inside a folder named sessionID.
func sessionEvents(path, sessionID string) (string, bool) {
	p, err := filepath.EvalSymlinks(path)
	if err != nil || filepath.Base(p) != eventsFile || filepath.Base(filepath.Dir(p)) != sessionID {
		return "", false
	}
	if st, err := os.Stat(p); err != nil || !st.Mode().IsRegular() || compressed(p) {
		return "", false
	}
	return p, true
}

// compressed says a file starts as zstd does. Copilot writes plain lines
// only, so such a file is not its transcript.
func compressed(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false // the reader reports it
	}
	defer f.Close()
	magic := make([]byte, 4)
	_, err = io.ReadFull(f, magic)
	return err == nil && bytes.Equal(magic, []byte{0x28, 0xb5, 0x2f, 0xfd})
}

// The feed (sessionfeed.Rollouts): the session feed reads a conversation
// whose Harness is Copilot through these.

// LiveStep implements sessionfeed.LiveRollouts. assistant.turn_end ends one
// model step; when more follow, the next line sets the turn working again.
func (Module) LiveStep(line []byte) (sessionfeed.LiveEvent, bool) {
	var l eventLine
	if json.Unmarshal(line, &l) != nil {
		return sessionfeed.LiveEvent{}, false
	}
	step := sessionfeed.LiveEvent{Known: true, At: stampOf(l.Timestamp)}
	switch l.Type {
	case "user.message":
		step.TurnStart = true
	case "assistant.turn_start", "assistant.message":
		step.Working = true
	case "assistant.turn_end", "abort":
		step.TurnEnd = true
	case "tool.execution_start", "tool.execution_complete":
		var d struct {
			ID   string          `json:"toolCallId"`
			Tool string          `json:"toolName"`
			Args json.RawMessage `json:"arguments"`
		}
		if json.Unmarshal(l.Data, &d) != nil || d.ID == "" {
			return sessionfeed.LiveEvent{}, false
		}
		if l.Type == "tool.execution_complete" {
			step.Done = d.ID
			break
		}
		step.Start = &sessionfeed.LiveAction{ID: d.ID, Tool: d.Tool, StartedAt: step.At,
			Summary: sessionfeed.ClipSummary(cmp.Or(argString(d.Args, "command"), argString(d.Args, "path"), d.Tool))}
	default:
		return sessionfeed.LiveEvent{}, false
	}
	return step, true
}

// ParseRollout implements sessionfeed.Rollouts.
func (Module) ParseRollout(r io.Reader, startOffset int64, conv string) (*sessionfeed.Result, error) {
	res, _, err := parseEvents(r, startOffset, conv)
	return res, err
}

// LocateRollout implements sessionfeed.Rollouts; home is the Copilot home.
func (Module) LocateRollout(home, sessionID, storedPath string) (string, bool) {
	return LocateEvents(home, sessionID, storedPath)
}

// TranscriptDir implements harness.Feed: the Copilot home ("" when it is
// unknown), the root LocateRollout searches (session-state/<id>), as the
// session feed passes it.
func (Module) TranscriptDir(e harness.Env) string { return homeDir(e) }

var (
	_ harness.Feed             = Module{}
	_ sessionfeed.Rollouts     = Module{}
	_ sessionfeed.LiveRollouts = Module{}
)
