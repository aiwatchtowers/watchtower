package claude

import (
	"encoding/json"

	"watchtower/internal/peerorigin"
	"watchtower/internal/sessionfeed"
)

// OwnerPart implements sessionfeed.OwnerRecords for the transcript, by the rules
// of sessionfeed's handleUser and queuedPromptEntry.
func (module) OwnerPart(_ sessionfeed.Conversation, rec sessionfeed.Part) (sessionfeed.Part, bool) {
	none := sessionfeed.Part{}
	if rec.Get("isSidechain").Yes() || rec.Get("isMeta").Yes() || rec.Get("isCompactSummary").Yes() || rec.Get("message", "role").Not("user") {
		return none, false
	}
	typ, typed := rec.Get("type").Text()
	att := rec.Get("attachment")
	switch {
	case typ == "attachment", !typed && att.Found():
		kind, known := att.Get("origin", "kind").Text()
		if att.Get("type").Not("queued_command") || att.Get("commandMode").Not("prompt") || att.Get("isMeta").Yes() || known && kind != "human" {
			return none, false
		}
		return att.Get("prompt"), true
	case typ == "queue-operation":
		return rec.Get("content"), !rec.Get("operation").Not("enqueue")
	case typed && typ != "user":
		return none, false
	}
	origin, err := json.Marshal(rec.Get("origin"))
	if err != nil || peerorigin.IsPeer(origin) {
		return none, err != nil
	}
	return rec.Get("message", "content"), true
}
