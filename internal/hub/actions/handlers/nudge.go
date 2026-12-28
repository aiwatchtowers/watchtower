package handlers

import "watchtower/internal/hub/slices"

// The board kinds (BoardHandlers.kinds).
var boardKinds = []string{
	"board_target_status", "board_target_priority", "board_comment_add", "board_comment_reply", "board_target_create",
}

// boardSlices are the records a board write changes: its targets and
// comments, and the workbench's counts (BoardHandlers.publishedKinds).
var boardSlices = []slices.Kind{"workbench", "workbench_target", "workbench_comment"}

// NudgeTable maps each action kind to the slice kinds the runtime refreshes
// after it is applied (spec §9: one table, nudge after every applied action).
// Every registered kind has an entry; Tasks 3–5 add theirs here.
var NudgeTable = map[string][]slices.Kind{
	"ask_answer":            {"owner_ask", slices.KindAskAlert},
	"board_target_status":   boardSlices,
	"board_target_priority": boardSlices,
	"board_comment_add":     boardSlices,
	"board_comment_reply":   boardSlices,
	"board_target_create":   boardSlices,
	// The workbench record carries the automation buttons and their runs
	// (AutomationRunHandler's publishSoon([.workbench])).
	"automation_run": {"workbench"},
	// PROJ-21: an answer changes the request and the session's state; an
	// Esc changes the state the hooks report next. The request kinds feed
	// the runner-fed slices (the runner publishes them itself).
	"permission_answer":      {"permission_request", "terminal_session"},
	"session_interrupt":      {"terminal_session"},
	"session_report_request": {"session_report"},
	"session_chat_request":   {"session_chat"},
	// A phone line, its cancel, a start or a stop moves the session's row
	// and its timeline.
	"session_input":          sessionSlices,
	"session_finish_request": sessionSlices,
	"session_input_cancel":   sessionSlices,
	"session_start":          sessionSlices,
	"session_stop":           sessionSlices,
	"session_close":          sessionSlices,
	// The AI chat from the phone (iPhone chat §4.5): a write moves the list
	// and the open feed; a request publishes what it asked for (a
	// chat_feed_request for conversation 0 is the list's Retry).
	"chat_new":           {slices.KindChatList},
	"chat_turn":          chatSlices,
	"chat_cancel":        chatSlices,
	"chat_feed_request":  chatSlices,
	"chat_page":          {slices.KindChatPage},
	"chat_search":        {slices.KindChatSearch},
	"chat_read":          {slices.KindChatList},
	"chat_branch_select": chatSlices,
	"chat_manage":        chatSlices,
	"chat_action_answer": chatSlices,
	// The phone Inbox (mobile Inbox spec §6): a write moves its cards, its
	// folders' counts and a past brief day's read state.
	"inbox_act": {slices.KindInboxCard, slices.KindInboxFolder, slices.KindInboxBriefDay},
	// Watchman's journal card in the Inbox reads the items a gesture moves;
	// a settings change or a merge moves the setup and feed records.
	"watchman_act": {slices.KindInboxCard, slices.KindInboxFolder,
		slices.KindOrchestratorFeed, slices.KindOrchestratorSetup},
	// A settings write moves the one notification_settings record.
	"notifications_act": {slices.KindNotificationSettings},
	// The hub's timer publishes what the phone asked for.
	macLoadRequestKind: {slices.KindMacLoad},
	// The composer's pickers answer in the echo: nothing to republish
	// (EchoOnlyKinds).
	"chat_entity_search": {},
	"chat_skills_list":   {},
	// The Inbox Tune chat (#2427): every kind moves the sheet's record.
	"tune_start": {slices.KindTuneFeed},
	"tune_turn": {slices.KindTuneFeed,
		slices.KindOrchestratorFeed, slices.KindOrchestratorSetup},
	"tune_cancel":        {slices.KindTuneFeed},
	"tune_feed_request":  {slices.KindTuneFeed},
	"tune_branch_select": {slices.KindTuneFeed},
	// Watchman mode: a hand-over, or a goal edit of a session armed on no
	// target, may also make a target and bind the session to it.
	"watchman_hand_over":        {slices.KindWatchmanSession, "terminal_session", "workbench", "workbench_target"},
	"watchman_goal_edit":        {slices.KindWatchmanSession, "terminal_session", "workbench", "workbench_target"},
	"watchman_instruction_edit": {slices.KindWatchmanSession},
	"watchman_take_back":        {slices.KindWatchmanSession},
	"watchman_undo_take_back":   {slices.KindWatchmanSession},
	"watchman_goal_set":         {slices.KindWatchmanSession},
	"watchman_chat_start":       {slices.KindTuneFeed},
	// The owner's OK or correction moves the decision's state on the goal.
	"watchman_feedback": {slices.KindWatchmanSession},
	// The draft answers in the echo (EchoOnlyKinds).
	"watchman_goal_draft": {},
	// A start with Watchman: the start's records and the hand-over's. The
	// handler publishes them at the launch too (Deps.NudgeSlices).
	"watchman_start":       {slices.KindWatchmanSession, "terminal_session", "workbench", "workbench_target", "session_timeline"},
	"watchman_start_draft": {}, // EchoOnlyKinds
}

// EchoOnlyKinds are the kinds whose whole result is the applied echo's
// result (the composer's pickers, a goal's draft): their NudgeTable entry is empty on
// purpose, so a keystroke republishes no slice and the phone times no
// effect for them (ActionEffectKinds.swift mirrors it with empty lists).
// Every other kind has a non-empty nudge.
var EchoOnlyKinds = map[string]bool{"chat_entity_search": true, "chat_skills_list": true, "watchman_goal_draft": true,
	"watchman_start_draft": true}

// chatSlices are the records a chat write changes: the conversation's feed
// and the chat list's row.
var chatSlices = []slices.Kind{slices.KindChatFeed, slices.KindChatList}

// sessionSlices are the records a session action changes.
var sessionSlices = []slices.Kind{"terminal_session", "session_timeline"}
