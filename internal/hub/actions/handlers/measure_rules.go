package handlers

import (
	"strconv"

	"watchtower/internal/hub/actions"
	"watchtower/internal/hub/wire"
)

// measureRules are the kinds whose latency wait is not their nudged slices:
// both session actions are answered by the session's chat feed. A phone line
// waits for a written feed (the first read after it often comes before the
// agent logged the line); a chat request is shown by any read of its feed.
var measureRules = map[string]*actions.Measure{
	"session_input": {
		Kinds:      []string{"session_chat"},
		Item:       sessionFeedItem,
		NeedsWrite: true,
	},
	"session_chat_request": {
		Kinds: []string{"session_chat"},
		Item:  chatRequestItem,
	},
}

// sessionFeedItem is the record id of the own feed of a's session (its
// entity), "" without one.
func sessionFeedItem(a wire.ActionRequest) string {
	id, ok := entityID(actions.Request{Action: a})
	if !ok || id <= 0 {
		return ""
	}
	return strconv.FormatInt(id, 10)
}

// chatRequestItem is the record id of the feed a session_chat_request asks
// for: "<session>", or "<session>-<agent>" when it names a subagent (the
// session_chat source's ids). "" when either does not parse.
func chatRequestItem(a wire.ActionRequest) string {
	r := actions.Request{Action: a}
	item := sessionFeedItem(a)
	agent, ok := optionalText(r, "subagent_id")
	if item == "" || !ok {
		return ""
	}
	if agent != "" {
		item += "-" + agent
	}
	return item
}
