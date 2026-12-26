package chat

import "encoding/json"

// artifactEditTool is tools.ArtifactEditTool (internal/tools is above this
// package).
const artifactEditTool = "artifact_edit"

// StepArgs is what may be kept of a tool call's arguments in a step
// (chat_turn_steps.args_json and the live turn): an artifact_edit keeps the
// key, the base version and the number of passages, never the passages, the
// title, the attributes or the reason — the same numbers its settled
// agent_actions row keeps (BEHAVIOR LIVE-01). Arguments of it that do not
// parse are {}. Another tool's arguments come back unchanged. Every writer of
// steps calls it.
func StepArgs(name string, args json.RawMessage) json.RawMessage {
	if displayToolName(name) != artifactEditTool {
		return args
	}
	var call struct {
		Key         string            `json:"key"`
		BaseVersion int               `json:"base_version"`
		Edits       []json.RawMessage `json:"edits"`
	}
	if json.Unmarshal(args, &call) != nil || call.Key == "" {
		return json.RawMessage("{}")
	}
	out, err := json.Marshal(struct {
		Key         string `json:"key"`
		BaseVersion int    `json:"base_version"`
		EditCount   int    `json:"edit_count"`
	}{call.Key, call.BaseVersion, max(len(call.Edits), 1)})
	if err != nil {
		return json.RawMessage("{}")
	}
	return out
}
