package opencode

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"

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
	// fetchTool is no tool of OpenCode: the plugin's own name for a fetch(…)
	// in an execute call's code, which only the permission check sees.
	fetchTool = "execute.fetch"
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
	// Never an error either: the hook also carries the heartbeat.
	ev.SentPrompt, _ = text(in, "prompt")
	payload, _ := exactObject(in["payload"]) // nil when it is no object: each reader below refuses it

	switch {
	case event == eventToolBefore:
		ev.Event = "PreToolUse"
		toolCall(&ev, payload)
		if !uniqueKeys(raw) {
			unread(&ev, payload)
		}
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

// uniqueKeys reports that no object in raw names a key twice. Go keeps the
// last of two; which one OpenCode's hook meant cannot be told.
func uniqueKeys(raw []byte) bool {
	d := json.NewDecoder(bytes.NewReader(raw))
	var value func() bool
	value = func() bool {
		tok, err := d.Token()
		if err != nil {
			return false
		}
		if tok != json.Delim('{') && tok != json.Delim('[') {
			return true
		}
		keys := map[string]bool{}
		for d.More() {
			if tok == json.Delim('{') {
				key, err := d.Token()
				name, ok := key.(string)
				if err != nil || !ok || keys[name] {
					return false
				}
				keys[name] = true
			}
			if !value() {
				return false
			}
		}
		_, err = d.Token() // the closing bracket
		return err == nil
	}
	return value()
}

// unread makes ev a call that cannot be read: only its name and id are left.
func unread(ev *harness.Event, payload map[string]json.RawMessage) {
	ev.ToolName, ev.ToolInput, ev.Files, ev.FlatTool, ev.RawInput, ev.UnreadHint, ev.OwnTool = "", nil, nil, "", nil, "", false
	ev.UnreadTool, _ = text(payload, "tool")
	ev.ToolUseID, _ = text(payload, "id")
}

// toolCall fills a tool call's fields in the words the hard limits know
// (spec 2026-12-26-opencode-watchman-design §1). A tool the captures do not
// show, or a field that does not read, leaves ToolName empty: an armed
// session's guard refuses it as unreadable, never lets it through.
func toolCall(ev *harness.Event, payload map[string]json.RawMessage) {
	unread(ev, payload)
	tool := ev.UnreadTool
	readCall(ev, payload)
	if ev.ToolName != "" {
		ev.RawInput, ev.FlatTool = payload["input"], tool
	}
}

// readCall names the call and its input when all of it reads.
func readCall(ev *harness.Event, payload map[string]json.RawMessage) {
	tool := ev.UnreadTool
	if tool == fetchTool {
		ev.UnreadHint = "use `shell` for a request that is not a GET"
	}
	input, err := exactObject(payload["input"])
	if err != nil {
		return
	}
	// A plain name with codemode is a tool that was not offered (FINDINGS,
	// "a tool that is not offered"), so only a server's tool reads then.
	codemode := string(bytes.TrimSpace(payload["codemode"])) == "true"
	if name := mcpToolName(tool, codemode); name != "" {
		setCall(ev, name, payload["input"])
		return
	}
	if codemode {
		ev.OwnTool = ownTool(tool)
		return
	}
	switch tool {
	case "question": // the ask guard refuses it by name, whatever it asks
		setCall(ev, harness.LaunchRowAskTool, payload["input"])
	case shellTool:
		shellCall(ev, input)
	case "patch":
		patchCall(ev, input)
	case fetchTool:
		if method, _ := text(input, "method"); method == "GET" {
			fieldCall(ev, "WebFetch", input, field{from: "url", to: "url"})
		}
	default:
		if t, ok := readTools[tool]; ok {
			fieldCall(ev, t.name, input, t.fields...)
		}
	}
}

// field is one input field of a tool: OpenCode's name and the name the limits
// read. A plain one is a string that is not empty.
type field struct {
	from, to string
	path     bool // a path, made absolute
	folder   bool // a path that may be left out: the session's folder
	empty    bool // may be ""
	optional bool
	any      bool // an array or a boolean, passed on
}

// readTools are OpenCode's own tools whose input is read field by field.
var readTools = map[string]struct {
	name   string
	fields []field
}{
	"read":  {"Read", []field{{from: "path", to: "file_path", path: true}}},
	"write": {"Write", []field{{from: "path", to: "file_path", path: true}, {from: "content", to: "content", empty: true}}},
	"edit": {"Edit", []field{{from: "path", to: "file_path", path: true}, {from: "oldString", to: "old_string", empty: true},
		{from: "newString", to: "new_string", empty: true}, {from: "replaceAll", to: "replace_all", any: true, optional: true}}},
	"glob": {"Glob", []field{{from: "pattern", to: "pattern"}, {from: "path", to: "path", folder: true}}},
	"grep": {"Grep", []field{{from: "pattern", to: "pattern"}, {from: "path", to: "path", folder: true},
		{from: "include", to: "glob", optional: true}}},
	"webfetch":  {"WebFetch", []field{{from: "url", to: "url"}}},
	"websearch": {"WebSearch", []field{{from: "query", to: "query"}}},
	"subagent": {"Task", []field{{from: "agent", to: "subagent_type"}, {from: "description", to: "description", empty: true},
		{from: "prompt", to: "prompt"}}},
	"skill":     {"Skill", []field{{from: "id", to: "skill"}}},
	"todowrite": {"TodoWrite", []field{{from: "todos", to: "todos", any: true}}},
	"execute":   {"execute", []field{{from: "code", to: "code"}}},
}

// fieldCall names the call when every field reads.
func fieldCall(ev *harness.Event, name string, input map[string]json.RawMessage, fields ...field) {
	out := map[string]any{}
	for _, f := range fields {
		raw, given := input[f.from]
		value, isText := text(input, f.from)
		switch {
		case !given && f.folder:
			value = "."
		case !given && f.optional:
			continue
		case f.any:
			if len(raw) == 0 || !strings.ContainsRune("[tf", rune(raw[0])) {
				return
			}
			out[f.to] = raw
			continue
		case !isText, !f.empty && strings.TrimSpace(value) == "":
			return
		}
		if f.path || f.folder {
			var ok bool
			if value, ok = absPath(value, ev.Cwd); !ok {
				return
			}
		}
		out[f.to] = value
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return
	}
	setCall(ev, name, raw)
}

// trim cuts what JavaScript's trim cuts, and more.
func trim(s string) string {
	return strings.TrimFunc(s, func(r rune) bool { return unicode.IsSpace(r) || r == '\uFEFF' })
}

// otherPlace reports a path with a place before it, local:/etc/hosts or
// gpu:~/x: with OpenCode's machines flag it is not below the session's folder.
// Any : before the first / counts; ./a:b names such a file of the folder.
func otherPlace(p string) bool {
	first, _, _ := strings.Cut(p, "/")
	return strings.Contains(first, ":")
}

// absPath is the file OpenCode means by p: ~ and ~/ are the user's home,
// anything else that is not absolute starts in the session's folder cwd. ok is
// false when there is no such folder, for a path in another place, and for one
// another reader could cut at another place (a space at an end, a control
// character).
func absPath(p, cwd string) (abs string, ok bool) {
	if p == "" || otherPlace(p) || trim(p) != p || strings.ContainsFunc(p, unicode.IsControl) {
		return "", false
	}
	if rest, home := strings.CutPrefix(p, "~"); home && (rest == "" || rest[0] == '/') {
		dir, err := os.UserHomeDir()
		return filepath.Join(dir, rest), err == nil && filepath.IsAbs(dir)
	}
	if filepath.IsAbs(p) {
		return filepath.Clean(p), true
	}
	return filepath.Join(cwd, p), filepath.IsAbs(cwd)
}

// patchHeaders are the lines of a patch that name a file.
var patchHeaders = []string{"*** Add File: ", "*** Update File: ", patchMove, patchDelete}

const (
	patchMove   = "*** Move to: "
	patchDelete = "*** Delete File: "
)

// patchCall reads a patch as one Edit that names every file it touches, both
// names of a move, whose old one is a delete. A *** line that is none of the
// known ones, an indented one too, may name a file this reader does not see:
// the call stays unread.
func patchCall(ev *harness.Event, input map[string]json.RawMessage) {
	patch, ok := text(input, "patchText")
	if !ok {
		return
	}
	var files []harness.FileChange
	last := -1 // the file of the header before
	for line := range strings.SplitSeq(patch, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if !strings.HasPrefix(trim(line), "***") {
			continue
		}
		i := slices.IndexFunc(patchHeaders, func(h string) bool { return strings.HasPrefix(line, h) })
		if i < 0 {
			switch trim(line) {
			case "*** Begin Patch", "*** End Patch", "*** End of File": // they name no file
				continue
			}
			// Only a context line can be meant: one after - or + is not read as
			// a header. A model with patch has no edit and no write.
			ev.UnreadHint = "a line of this patch starts with *** and is no file header: write that context line as a - line and a + line with the same text"
			return
		}
		file, ok := absPath(trim(line[len(patchHeaders[i]):]), ev.Cwd)
		if !ok {
			return
		}
		if patchHeaders[i] == patchMove {
			if last < 0 { // moves nothing
				return
			}
			files[last].Delete = true
		}
		last = slices.IndexFunc(files, func(f harness.FileChange) bool { return f.Path == file })
		if last < 0 {
			last = len(files)
			files = append(files, harness.FileChange{Path: file})
		}
		if patchHeaders[i] == patchDelete {
			files[last].Delete = true
		}
	}
	if len(files) == 0 {
		return
	}
	raw, err := json.Marshal(map[string]string{"file_path": files[0].Path, "patch": patch})
	if err != nil {
		return
	}
	setCall(ev, "Edit", raw)
	ev.Files = files
}

// ownTool reports a name that OpenCode's own tools have with codemode.
func ownTool(tool string) bool {
	return slices.ContainsFunc([]string{"opencode_", "automation_", "browser_"}, func(p string) bool { return strings.HasPrefix(tool, p) }) ||
		slices.Contains([]string{"browser", "generate_image", "generate_video", "classify"}, tool)
}

// mcpToolName is an MCP tool in the form the limits read, mcp__<server>__<tool>,
// "" for any other tool. OpenCode joins the two with _, which both may hold:
// the server ends after the first part that names a tracker, else at the first
// _. A name with an empty part cannot be split. Our own server's tools read
// without codemode too: from a plugin of an older build, or with execute off.
func mcpToolName(tool string, codemode bool) string {
	if name, ok := strings.CutPrefix(tool, mcpName+"_"); ok && name != "" && !strings.Contains("_"+name+"_", "__") {
		return "mcp__" + mcpName + "__" + name
	}
	parts := strings.Split(tool, "_")
	if !codemode || len(parts) < 2 || slices.Contains(parts, "") || ownTool(tool) {
		return ""
	}
	end := 1
	if i := slices.IndexFunc(parts[:len(parts)-1], harness.TrackerServer); i >= 0 {
		end = i + 1
	}
	return "mcp__" + strings.Join(parts[:end], "_") + "__" + strings.Join(parts[end:], "_")
}

// shellCall reads a command and the folder it starts in.
func shellCall(ev *harness.Event, input map[string]json.RawMessage) {
	command, ok := text(input, "command")
	if !ok || strings.TrimSpace(command) == "" {
		return
	}
	cwd := ev.Cwd
	if _, given := input["workdir"]; given {
		dir, ok := text(input, "workdir")
		if !ok || strings.HasPrefix(dir, "~") || otherPlace(dir) {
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
	setCall(ev, "Bash", raw)
}

// setCall names a call that was read.
func setCall(ev *harness.Event, name string, input json.RawMessage) {
	ev.ToolName, ev.ToolInput, ev.UnreadTool, ev.UnreadHint = name, input, "", ""
}
