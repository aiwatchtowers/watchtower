package opencode

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"regexp"
	"strings"

	"watchtower/internal/harness"
	"watchtower/internal/sessionagent"
)

// The names the plugin's hook input carries (plugin/watchtower/index.ts,
// whose header fixes the wire): OpenCode's own events, and the row's state
// as the plugin decided it.
const (
	eventStarted    = "session.execution.started"
	eventSucceeded  = "session.execution.succeeded"
	eventFailed     = "session.execution.failed"
	eventToolBefore = "tool.execute.before"
	eventPermission = "permission.evaluate"

	stateWorking  = "working"
	stateApproval = "approval"
	stateIdle     = "idle"
	stateLost     = "lost" // the plugin's event stream is gone for good

	// shellTool is both the tool and the permission action of a command, the
	// one pair whose fields the L0 captures show.
	shellTool = "shell"
)

// hookSpecs is every call the plugin makes, in the order of a turn. No
// folder is written for them: the plugin in the session's own config folder
// (PrepareSession) runs these command lines.
var hookSpecs = []sessionagent.HookSpec{
	{Event: "UserPromptSubmit", Subcommand: hookCommand(harness.HookSessionState), TimeoutSec: 5},
	{Event: "PostToolUse", Subcommand: hookCommand(harness.HookSessionState), TimeoutSec: 5},
	{Event: "Interrupt", Subcommand: hookCommand(harness.HookSessionState), TimeoutSec: 5},
	{Event: "PreToolUse", Subcommand: hookCommand(harness.HookWatchmanGuard), TimeoutSec: 5},
	{Event: "PreToolUse", Subcommand: hookCommand(harness.HookAskGuardPreToolUse), TimeoutSec: 5},
	{Event: "PermissionRequest", Subcommand: hookCommand(harness.HookPermissionEvaluate), TimeoutSec: 5},
	{Event: "PermissionRequest", Subcommand: hookCommand(harness.HookSessionState), TimeoutSec: 5},
	{Event: "Stop", Subcommand: hookCommand(harness.HookAskGuardStop), TimeoutSec: 30},
	{Event: "StopFailure", Subcommand: hookCommand(harness.HookAskGuardStop), TimeoutSec: 30},
	{Event: "StopFailure", Subcommand: hookCommand(harness.HookSessionState), TimeoutSec: 5},
}

func hookCommand(hook string) string { return "workbench hook --agent " + string(ID) + " " + hook }

// normalize reads one hook input of the plugin as the event the shared
// handlers know. An event or a state this version does not know keeps the
// session and the folder and names no event, so it records no state.
//
// Every object is read by its exact keys: OpenCode is JavaScript, where
// "Command" is not "command", while a Go struct would take either and show
// the guard another command than the one that runs.
func normalize(raw []byte) (harness.Event, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return harness.Event{}, io.EOF
	}
	in, err := exactObject(raw)
	if err != nil {
		return harness.Event{}, err
	}
	var event, state string
	var ev harness.Event
	for _, f := range []struct {
		key string
		to  any
	}{
		{"event", &event}, {"state", &state}, {"session_id", &ev.SessionID}, {"cwd", &ev.Cwd},
		{"stop_hook_active", &ev.StopHookActive}, {"last_assistant_message", &ev.LastAssistantMessage},
	} {
		if v, ok := in[f.key]; ok {
			if err := json.Unmarshal(v, f.to); err != nil {
				return harness.Event{}, errors.New("OpenCode hook input: field " + f.key + " does not decode")
			}
		}
	}
	// Only a literal true: anything else is a plugin without its guard, and
	// never an error, so the state is still recorded.
	ev.ToolGuard = string(bytes.TrimSpace(in["tool_guard"])) == "true"
	payload, _ := exactObject(in["payload"]) // nil when it is no object: each reader below refuses it

	switch {
	case event == eventToolBefore:
		ev.Event = "PreToolUse"
		toolCall(&ev, payload)
	case event == eventPermission:
		ev.Event = "PermissionRequest"
		permissionCall(&ev, payload)
	case state == stateLost:
		ev.StateLost = true
	case state == stateApproval:
		ev.Event = "PermissionRequest"
	case event == eventFailed && (state == "" || state == stateIdle) && ownPayload(payload, ev.SessionID):
		// Both ends of a failed turn: the stop hook, and the plugin's own idle
		// when that hook recorded nothing or its re-prompt failed.
		ev.Event = "StopFailure"
		ev.Error = failureReason(payload)
	case state == stateIdle:
		// A turn that ended with no Stop: interrupted, or a stop hook that
		// recorded nothing.
		ev.Event = "Interrupt"
	case state == stateWorking && event == eventStarted && ownPayload(payload, ev.SessionID):
		ev.Event = "UserPromptSubmit"
	case state == stateWorking:
		// Work goes on: an answered permission, a child that started or
		// ended, a turn that ended with a child still running.
		ev.Event = "PostToolUse"
	case state == "" && (event == eventSucceeded || event == eventFailed):
		ev.Event = "Stop"
	}
	return ev, nil
}

// exactObject is raw as a JSON object with its keys as written.
func exactObject(raw json.RawMessage) (map[string]json.RawMessage, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	if m == nil {
		return nil, errors.New("OpenCode hook input: not an object")
	}
	return m, nil
}

// text is m[key] when it is a string.
func text(m map[string]json.RawMessage, key string) (string, bool) {
	var s *string
	if json.Unmarshal(m[key], &s) != nil || s == nil {
		return "", false
	}
	return *s, true
}

// ownPayload says the event is the session's own, not a subagent's: the
// envelope's session_id is always the row's, the payload's sessionID the one
// that spoke.
func ownPayload(payload map[string]json.RawMessage, session string) bool {
	id, ok := text(payload, "sessionID")
	return !ok || id == session
}

// plainType is a plain type name; anything else could be the provider's text.
var plainType = regexp.MustCompile(`^[a-z]+([._-][a-z]+)*$`)

// failureReason is a failed turn's error type in the form of Claude Code's
// StopFailure ("provider.free-limit" is "free_limit"), nil when the event
// names none. The message and the response body are never read.
func failureReason(payload map[string]json.RawMessage) json.RawMessage {
	failure, err := exactObject(payload["error"])
	if err != nil {
		return nil
	}
	name, _ := text(failure, "type")
	if len(name) > 60 || !plainType.MatchString(name) {
		return nil
	}
	name = strings.ReplaceAll(strings.TrimPrefix(name, "provider."), "-", "_")
	return json.RawMessage(`"` + name + `"`)
}

// toolCall fills a tool call's fields. A tool whose input the captures do not
// show, or a command that does not read, leaves ToolName empty: an armed
// session's guard refuses it as unreadable, never lets it through.
func toolCall(ev *harness.Event, payload map[string]json.RawMessage) {
	tool, _ := text(payload, "tool")
	ev.UnreadTool = tool
	ev.ToolUseID, _ = text(payload, "id")
	if tool != shellTool {
		return
	}
	input, err := exactObject(payload["input"])
	if err != nil {
		return
	}
	command, ok := text(input, "command")
	if !ok || strings.TrimSpace(command) == "" {
		return
	}
	cwd := ev.Cwd
	if _, given := input["workdir"]; given {
		dir, ok := text(input, "workdir")
		if !ok || strings.HasPrefix(dir, "~") {
			return
		}
		switch {
		case filepath.IsAbs(dir):
			cwd = filepath.Clean(dir)
		case dir != "" && cwd == "":
			return
		case dir != "":
			cwd = filepath.Join(cwd, dir)
		}
	}
	ev.Cwd = cwd
	setCommand(ev, command)
}

// permissionCall fills a permission question's fields: one command, or
// nothing (no opinion).
func permissionCall(ev *harness.Event, payload map[string]json.RawMessage) {
	action, _ := text(payload, "action")
	ev.UnreadTool = action
	var resources []*string
	if action != shellTool || json.Unmarshal(payload["resources"], &resources) != nil ||
		len(resources) != 1 || resources[0] == nil || strings.TrimSpace(*resources[0]) == "" {
		return
	}
	setCommand(ev, *resources[0])
}

// setCommand names the call the way the guard reads a command.
func setCommand(ev *harness.Event, command string) {
	raw, err := json.Marshal(map[string]string{"command": command})
	if err != nil {
		return
	}
	ev.ToolName, ev.ToolInput, ev.UnreadTool = "Bash", raw, ""
}
