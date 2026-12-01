// Package inboxtune holds the tools of the Inbox's Tune chat (spec
// 2026-11-28-inbox-redesign-design §4), served on the
// tools.SurfaceInboxTuning surface. Its reads only read: inbox_overview over
// inboxfeed.Build's read-only transaction, inbox_presses one SELECT outside
// any transaction. The chat changes nothing itself; an automation change is
// save_automation and a folder route propose_inbox_route (tools_route.go,
// FOLDER-02), each a pending proposal the owner approves (plan P8).
//
// Writers of what the reads see: automation_outputs rows are inserted and
// upserted by the automations executor (internal/db automation_runs.go, in
// the daemon or `automations run`); read_at, done_at and dismissed_at by the
// Desktop and the tower's inbox.act (internal/db inbox_writes.go);
// pressed_* by `automations reply`; folder_id by the executor and by
// inboxfolders.Store.Delete. The inbox_folders, inbox_folder_routes and
// inbox_folder_state tables are written by inboxfolders.Store (the
// `inbox folders` CLI the Desktop calls, and an approved propose_inbox_route
// applied in the owner's process) and the built-in indexer's route seed.
package inboxtune

import (
	"time"
)

// ContextType is chat_conversations.context_type of an inbox Tune chat; its
// context id is the id of the Inbox folder open when the conversation
// started.
const ContextType = "inbox_tuning"

// ChatPurpose is the llm_calls purpose of every inbox Tune chat turn (`ai
// query --purpose`), its own Usage line as Analytics' tuning.chat is.
const ChatPurpose = "inbox_tune.chat"

// Deps are what the reads need beyond the database. cmd fills them; tests
// pass a fixed clock.
type Deps struct {
	// Now is the clock of the presses window and the feed's today; required.
	Now func() time.Time
	// DisabledFeatures are the feature ids the config has off (the feed
	// leaves out what they turn off); nil = none.
	DisabledFeatures func() []string
}
