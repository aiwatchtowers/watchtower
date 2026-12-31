package db

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// seedLiveConversation makes a "target" conversation of four user/assistant
// pairs at 2026-10-24 10:00 + n minutes. The third pair is the Live turn:
// live_slack_since is that turn's assistant message id. The Live turn's owner
// prompt precedes it and stays readable; the Live answer and every later
// message (the fourth pair, which has no Slack step of its own) are excluded.
func seedLiveConversation(t *testing.T, d *DB) (conv int64, users, assistants []int64, base time.Time) {
	t.Helper()
	base = time.Date(2026, 10, 24, 10, 0, 0, 0, time.UTC)
	conv = insertChatConversation(t, d, "target", "7")
	for i, q := range []string{"question one", "question two", "question three live", "question four after live"} {
		at := float64(base.Add(time.Duration(i) * time.Minute).Unix())
		users = append(users, insertChatMessage(t, d, conv, "user", q, at))
		assistants = append(assistants, insertChatMessage(t, d, conv, "assistant", "answer "+q, at))
	}
	_, err := d.Exec(`UPDATE chat_conversations SET live_slack_since = ? WHERE id = ?`, assistants[2], conv)
	require.NoError(t, err)
	return conv, users, assistants, base
}

func TestLIVE01_MarkedTurnsStayOutOfStores(t *testing.T) {
	d := openTestDB(t)
	conv, users, assistants, base := seedLiveConversation(t, d)
	kept := []int64{users[0], assistants[0], users[1], assistants[1], users[2]}

	ideas, err := d.ListChatTurnsForIdeas(0, base.Add(time.Hour).Format(time.RFC3339), 50)
	require.NoError(t, err)
	var got []int64
	for _, x := range ideas {
		got = append(got, x.ID)
	}
	assert.Equal(t, kept, got, "ideas")

	mem, err := d.ListOwnerChatTurns(0, []string{"target"})
	require.NoError(t, err)
	got = nil
	for _, x := range mem {
		got = append(got, x.ID)
	}
	assert.Equal(t, []int64{users[0], users[1], users[2]}, got, "memory")

	since, err := d.ListOwnerChatTurnsSince(base.Add(-time.Hour))
	require.NoError(t, err)
	require.Len(t, since, 3, "instructions miner / coach")

	recent, err := d.ListRecentChatTurns("target", "7", 20)
	require.NoError(t, err)
	got = nil
	for _, x := range recent {
		got = append(got, x.ID)
	}
	assert.Equal(t, kept, got, "next step")

	ok, err := d.OwnerChatTurnExists(conv, base.Add(2*time.Minute).Unix(), []string{"target"})
	require.NoError(t, err)
	assert.True(t, ok, "the Live turn's owner prompt is the owner's own words")
	ok, err = d.OwnerChatTurnExists(conv, base.Add(3*time.Minute).Unix(), []string{"target"})
	require.NoError(t, err)
	assert.False(t, ok, "a later owner turn is not an evidence turn")
}

func TestLIVE01_LaterTurnsMarked(t *testing.T) {
	d := openTestDB(t)
	conv, users, assistants, base := seedLiveConversation(t, d)
	rows, err := d.ListOwnerChatTurns(assistants[2]-1, []string{"target"})
	require.NoError(t, err)
	assert.Empty(t, rows, "nothing from the Live answer on")
	_ = users

	// An unmarked conversation is read in full.
	other := insertChatConversation(t, d, "target", "8")
	insertChatMessage(t, d, other, "user", "plain", float64(base.Unix()))
	rows, err = d.ListOwnerChatTurns(0, []string{"target"})
	require.NoError(t, err)
	require.Len(t, rows, 4)
	assert.Equal(t, other, rows[3].ConversationID)

	// A message added later is still hidden.
	late := insertChatMessage(t, d, conv, "user", "turn five", float64(base.Add(time.Hour).Unix()))
	rows, err = d.ListOwnerChatTurns(0, []string{"target"})
	require.NoError(t, err)
	for _, r := range rows {
		assert.NotEqual(t, late, r.ID)
	}
}

func TestLIVE01_LiveSlackOwnerLineOK(t *testing.T) {
	d := openTestDB(t)
	conv, users, _, _ := seedLiveConversation(t, d)
	_, err := d.Exec(`UPDATE chat_messages SET text = ? WHERE id = ?`, "remember:  keep it\n  short   and clear", users[3])
	require.NoError(t, err)
	ok, err := d.LiveSlackOwnerLineOK(conv, users[3], "keep it short and clear")
	require.NoError(t, err)
	assert.True(t, ok, "a multi-line, double-spaced owner message passes")
	ok, err = d.LiveSlackOwnerLineOK(conv, users[3], "text a Live answer wrote")
	require.NoError(t, err)
	assert.False(t, ok)
	unmarked := insertChatConversation(t, d, "target", "9")
	ok, err = d.LiveSlackOwnerLineOK(unmarked, 1, "anything")
	require.NoError(t, err)
	assert.True(t, ok)
}

// liveCheckedReaders read chat text into a lasting store and apply the mark.
var liveCheckedReaders = map[string]bool{
	"ListChatTurnsForIdeas":   true, // ideas
	"ListOwnerChatTurns":      true, // memory
	"OwnerChatTurnExists":     true, // memory evidence
	"ListOwnerChatTurnsSince": true, // instructions miner / coach
	"ListRecentChatTurns":     true, // target next step
	"LiveSlackOwnerLineOK":    true, // remember:
	"CheckinDigestData":       true, // check-in digest
	"checkOwnerSaid":          true, // the owner's decision from the Watchman chat
}

// displayOnlyReaders touch the chat tables without feeding a lasting store.
var displayOnlyReaders = map[string]string{
	"activeBranchCTE":                  "SQL fragment of the chat engine's own branch walk",
	"onActiveBranch":                   "SQL fragment of the chat engine's own branch walk",
	"ChatNotLiveSlack":                 "the predicate itself",
	"ChatNotPrivateMeeting":            "the private-meeting predicate",
	"GetChatConversation":              "the chat engine reads its own conversation row (title, session, routing)",
	"SetChatRouting":                   "routing columns only",
	"ChatTablesPresent":                "table existence probe",
	"ActiveChatPath":                   "the chat engine's own history for its next turn",
	"SetChatTitle":                     "writes a title",
	"SetChatActual":                    "routing columns only",
	"normalizeLegacyChatTables":        "schema repair of old chat tables",
	"MeetingChatArtifactKeys":          "keys for a private-recording drop, no text",
	"OwnerThreadLines":                 "spec review thread only, never a chat that can use the Slack connector",
	"ImportDraftCache":                 "existence count of a conversation id, no text",
	"InsertChatCoachProposal":          "existence check of a conversation id, no text",
	"IdeasChatFloorTop":                "MAX(id), a number with no text",
	"deleteWorkbenchCodeQuestions":     "delete only",
	"deleteWorkbenchSpecReviewThreads": "delete only",
	"deleteWorkbenchAskExplainChats":   "delete only",
	"keptJoin":                         "the knowledge source's join: it skips a marked conversation (internal/kb TestLIVE01_KeptArtifactSkipped)",
}

// displayOnlyReadersAt is displayOnlyReaders for functions added since the
// iPhone chat (#1791): each key names one function in one file
// ("<path under internal/>:<name>"), so a generic name such as Delete or
// send never covers a same-named function elsewhere. New entries go here,
// never into the bare-name list above; a key whose function the scan no
// longer sees fails the test.
var displayOnlyReadersAt = map[string]string{
	"workbenchfolders/merge.go:reKeyChats":       "a bench merge rewrites the moved chats' context_id prefix; reads no text",
	"workbenchfolders/merge.go:chatContextsStep": "the merge step that runs reKeyChats; reads no text",
	"tools/chat_history.go:boundConversation":    "reads the bound conversation's context_type to refuse isolated threads; no text. The chat-history tools hand a chat its own rows for its next answer, like ActiveChatPath",
	"db/chat_brainstorm.go:ChatBrainstormOpen":   "reads a conversation's brainstorm mark by id for the trust order; no text",
	"db/chat_lease.go:MarkChatTurnSessionLost":   "writes the error code of a dead hub turn's reply and closes its helpers; reads no text",
	"db/chat_lease.go:CloseChatHelpersTx":        "closes the running helpers of one answer (status, reason, end); reads no text",
	"db/workspace.go:ensureWorkspaceRowSQL":      "MAX(id) for a new workspace row's ideas chat floor, a number with no text (as IdeasChatFloorTop)",
	"db/ask_explain.go:askExplainDraftKeyTx":     "reads an ask explain chat's or a session decision Discuss chat's context_id by id to route its queued draft's key; no text",
	// Which helper asked for the browser (#3301).
	"db/chat_helper_asker.go:ChatCaller":                "a helper's description and its step's id, for the owner's browser card; reads no text of the chat",
	"db/chat_helper_asker.go:MarkChatHelperStepWaiting": "marks one open helper step as waiting by id; reads no text",
	// A deleted workbench's session decision Discuss chats.
	"db/session_decision_discuss.go:deleteWorkbenchSessionDecisionDiscussChats": "delete only",
	// The Watchman chats' tree (#3014 D1b-D3b).
	"db/local_turns.go:localTurnIDs":              "the ids of the turns the local model answered, which the readers above leave out while a source is kept on this Mac; ids, roles and providers, no text",
	"db/local_turns.go:LocalChatReplies":          "which of a chat's messages the local model wrote, for its artifact tools and the owner's artifact edit; ids, roles and providers, no text",
	"kb/source_chat_artifact.go:notLocalArtifact": "a condition that leaves out kept artifacts the local model wrote; over keptJoin, which skips Live Slack chats, and reads no text",

	"db/chat_tree.go:LinkChatRowTx":      "links a just-inserted Watchman chat row under its parent (or the leaf) and moves the leaf; reads ids and context_type, no text",
	"db/chat_tree.go:OnChatPathSQL":      "a constant path clause the Watchman replays add to their own reads; reads nothing itself",
	"db/chat_tree.go:ChatPathFrom":       "the root-to-row walk ActiveChatPath reads: the chat engine's own history for its next turn",
	"db/chat_tree.go:chatTreeTx":         "ids only: a Watchman chat's leaf, newest linked row and unlinked tail, the effective path every reader and LinkChatRowTx share",
	"db/chat_tree.go:chainUnlinkedTx":    "ids only: chains a Watchman chat's unlinked tail under its base, in id order",
	"db/chat_tree.go:unlinkedRowsTx":     "ids only: the rows chainUnlinkedTx chains (the unlinked tail)",
	"db/chat_tree.go:ChainChatTailTx":    "ids only: chains a Watchman chat's unlinked tail before the retention sweep freezes a console chat's roots or a branch select reads the tree",
	"db/chat_tree.go:pathOfTree":         "ids only: the effective path's bounds and the tail's first row",
	"db/chat.go:watchmanChatPath":        "ActiveChatPath for a Watchman chat (its effective path): the chat engine's own history for its next turn",
	"db/orchestrator.go:sweptConsolesTx": "ids only: the console chats the retention sweep touches",
	// An artifact's current version (chat finish): the artifact reads need the
	// visible branch, never the messages on it.
	"db/chat.go:activeBranchLeaf":                 "SQL fragment of the chat engine's own branch walk (activeBranchCTE, conversationBranchCTE); ids only",
	"db/chat.go:activeBranchWalk":                 "SQL fragment of the chat engine's own branch walk (activeBranchCTE, conversationBranchCTE); ids only",
	"db/chat_artifacts.go:visibleArtifacts":       "SQL fragment of CurrentChatArtifacts and CurrentChatArtifact: which artifact versions' messages are on the visible branch; message ids only, no message text. The chat's tools and feed hand a chat its own artifacts and store nothing",
	"db/chat_artifacts.go:MessageOnVisibleBranch": "whether a message id is on its chat's visible branch; no text",
	"db/chat_artifacts.go:ReadChatAnswer":         "artifact_edit's answer: the chat's context_type and Live Slack mark, the answer's id and whether it runs; no text",
	"db/chat_tree.go:ChatLeafUnderTx":             "ids only: whether a Watchman chat's leaf is still under the row a turn was composed from (branch_moved)",
	// internal/hub chat_answer push: ids, status and the conversation title only.
	"hub/chat_turn_watch.go:send":           "the chat_answer push reads a conversation title, never message text into a store",
	"hub/chat_turn_watch.go:pendingActions": "the chat_answer push: pending action ids of main chats, no text",
	// The tower's ideas.delete (plan Task 9): IdeaQueries.delete's Go twin.
	"db/screen_writes.go:DeleteIdeaTx": "deletes a deleted idea's Discuss chat by id; reads no text",
	"inboxfeed/screens.go:tablesIdeas": "the ideas commands' ChangeTables, table names only",
	// internal/chatstore: the hub's chat turn store, the Swift write path's
	// twin. It writes the chat rows and reads its own tree for the next turn;
	// stepStarted and markIfUsedTx write the mark itself (LIVE-01 mechanism).
	"chatstore/store.go:readConversationTx": "the turn store reads its own conversation row (routing, leaf, title)",
	"chatstore/store.go:loadMessagesTx":     "the turn store's own branch walk for the next turn",
	"chatstore/store.go:insertMessageTx":    "writes a turn's message rows",
	"chatstore/store.go:duplicateKey":       "matches an insert error naming the client-key index; reads nothing",
	"chatstore/store.go:setPrefixTitleTx":   "writes the prefix title",
	"chatstore/store.go:writeRoutingTx":     "routing columns only",
	"chatstore/store.go:SelectBranch":       "moves the active leaf",
	"chatstore/store.go:MarkRead":           "read_at from a created_at, no text",
	"chatstore/turn.go:recordActual":        "routing columns of the turn's own rows",
	"chatstore/turn.go:recordSession":       "session id only",
	"chatstore/turn.go:requireMessageTx":    "existence probe of the turn's own row",
	"chatstore/turn.go:updateAssistantTx":   "writes the turn's assistant row",
	"chatstore/turn.go:setModelTx":          "writes the turn's model",
	"chatstore/turn.go:stepStarted":         "writes a step and the LIVE-01 mark",
	"chatstore/turn.go:markIfUsedTx":        "writes the LIVE-01 mark",
	"chatstore/turn.go:titleIfNeeded":       "a count of complete answers, no text",
	"chatstore/turn.go:usedSlackConnector":  "the LIVE-01 check at an answer's end: whether one of its helpers used the Slack connector; no text",
	// internal/chatstore/turn_helpers.go: the writes of an answer's helpers.
	"chatstore/turn_helpers.go:upsertHelperTx":   "writes a helper's row of the running answer; reads its id and status",
	"chatstore/turn_helpers.go:describe":         "writes a helper's type, description and task",
	"chatstore/turn_helpers.go:insertEvent":      "inserts a text or a step of a helper",
	"chatstore/turn_helpers.go:startStep":        "writes a helper step's name and reduced arguments",
	"chatstore/turn_helpers.go:waitStep":         "a helper step's waiting flag",
	"chatstore/turn_helpers.go:waitHelperStepTx": "a helper step's waiting flag, found by its call's id",
	"chatstore/turn_helpers.go:endStep":          "writes a helper step's result; reads whether the step is stored",
	"chatstore/turn_helpers.go:addSources":       "reads and writes a helper's own list of sources, shown with its answer",
	"chatstore/turn_helpers.go:markLiveSlack":    "writes the LIVE-01 marks, the helper's and the chat's",
	"chatstore/turn_helpers.go:end":              "writes a helper's end",
	// internal/chatstore/embedded.go: an embedded chat's own `ai query
	// --persist` turn (the DatabaseEmbeddedChatStore twin). It writes that
	// turn's rows and reads no chat text; embedded chats never carry Slack
	// connectors (main surface only).
	"chatstore/embedded.go:beginEmbedded":   "an existence probe of the conversation, then inserts the turn's owner row and empty reply, linked into a Watchman chat's tree (LinkChatRowTx)",
	"chatstore/embedded.go:writeOwnerRowTx": "inserts the turn's owner row (beginEmbedded's split), linked into a Watchman chat's tree, with its files; reads an edited message's file rows, no text",
	"chatstore/embedded.go:Apply":           "writes the turn's own reply text and steps",
	"chatstore/embedded.go:saveActual":      "routing columns of the turn's own reply",
	"chatstore/embedded.go:Finalize":        "writes the turn's own reply (text, status, tokens) and the conversation's updated_at",
	// A composed Tune turn (`ai query --compose inbox_tuning`, Inbox
	// redesign "Phone Tune over the hub"): the same process, its own turn.
	"chatstore/embedded.go:NewestEmbeddedReply":          "a composed chat's context type and the ids of its newest reply, for a composed Retry's --expect-reply check; ids only, no text",
	"chatstore/embedded.go:setTitleIfEmptyTx":            "the end of a composed turn (Inbox Tune, Watchman) reads its chat's first owner message (role 'user', the owner's own words, never a reply) and stores its first line as the untitled chat's title (TuningChatSurface.setTitleIfEmpty's rule)",
	"chatstore/embedded.go:EmbeddedTurnExists":           "an existence probe of a turn id in the conversation (turn_exists); no text",
	"chatstore/embedded.go:newestOwnerTx":                "a Watchman Retry reads the id of its chat's newest owner row (role 'user') to resend that message's files; ids only, no text",
	"chatstore/embedded.go:goalRetryOwnerTx":             "a Watchman goal chat's Retry reads its newest reply's id to find the owner row that reply answers (#3014 D4b); ids only, no text",
	"chatstore/embedded.go:pathRowsTx":                   "an edit's, regenerate's or Retry's check reads the ids, roles, Watchman-note marks and error codes of the chat's path rows (#3014 D4b; the error code refuses a quota-stopped regenerate); no text",
	"chatstore/embedded.go:retryWithoutTextTx":           "a Watchman Retry with no text asks whether the owner row it reruns has blank text (a yes/no, #3014 A1); no text is read",
	"chatstore/embedded.go:checkinTriggerQ":              "a Watchman check-in reads its slot's trigger row by client_key (id, turn_id) and whether a complete reply sits under it (#3048 §3); ids only, no text",
	"chatstore/embedded.go:checkinKeyOfQ":                "an owner's Retry or Regenerate reads whether the owner row it reruns is a Watchman check-in trigger (its client_key, #3048 §3); no text",
	"chatstore/embedded.go:insertCheckinTriggerTx":       "a Watchman check-in inserts its slot's trigger row (a Watchman note) into its goal chat and links it into the tree (LinkChatRowTx)",
	"chatstore/embedded.go:claimTakenTurnTx":             "the goal id of the Watchman chat whose taken message (chat_taken_turns) becomes an owner row; no text",
	"chatstore/taken_turn.go:TakeTurn":                   "the model pick (provider, model) of the Watchman chat a phone's message is taken into; no text",
	"chatstore/embedded.go:removeOrphanConversationDirs": "after a Watchman turn: an existence probe per chat files folder's id (gone chat → its folder removed); no text",
	"chatstore/model.go:SetEmbeddedModel":                "writes a Watchman chat's model pick (provider and model columns); no text",
	"chatstore/model.go:ReadModelPick":                   "reads a Watchman chat's context_type and model pick (provider and model columns); no text",
	"chatstore/select_branch.go:selectEmbeddedBranchTx":  "a Watchman goal chat's branch select: an existence probe of the picked message, then the chat's leaf moves (the tree read is loadMessagesTx's); no text",
	"inboxtune/compose.go:tuneHistory":                   "a Tune turn's own conversation rows replayed into its next turn (the embedded replay), like ActiveChatPath; a Tune chat mounts no Slack connector",
	"inboxtune/compose.go:Folder":                        "reads a Tune chat's context_type and context_id (its folder); no text",
	// The Inbox Tune chat from the phone (#2427, ask #1997): the hub's Tune
	// kinds and its tune_feed record.
	"hub/actions/handlers/tune.go:tuneChatFolder":   "reads a Tune chat's context_type and context_id (its folder) before a Tune kind acts on it; no text",
	"hub/actions/handlers/tune.go:newestTuneChat":   "reads the id of the newest Tune chat (tune_start's reuse); no text",
	"hub/actions/handlers/tune.go:tuneTurnOwner":    "an existence probe of a turn id's first row (tune_turn's resend and start lookups); reads its id and role (a Watchman regenerate's reply then finds its owner through chatstore.ReplyOwner's path read), no text",
	"chatengine/tune_feed.go:tuneWindowTx":          "reads the ids of a Tune chat's newest messages for the phone's Tune sheet (display only); no text",
	"chatengine/tune_feed.go:goalNotesTx":           "reads which of a Watchman goal chat's shown rows are Watchman notes (client_key prefix) for the phone sheet's row actions (display only, #3014); ids only, no text",
	"chatengine/tune_feed.go:goalPathNodesTx":       "reads the ids and parent ids of a Watchman goal chat's newest active-path rows for the phone's sheet (display only, #3014 D6b); no text",
	"chatengine/tune_feed.go:RunningReply":          "reads the id of the partial reply of the turn that holds a composed chat's turn lock, to name the running reply for the phone's sheet (display only, #3014 F-485-1); no text",
	"chatengine/tune_feed.go:goalSiblingsSQL":       "goalSiblingsTx's read: the ids and parent ids of the children of a Watchman goal chat's active-path parents (and its roots), one read for the phone sheet's branch arrows (display only, #3014 D6b); no text",
	"hub/actions/handlers/tune.go:tuneFormPrecheck": "a phone regenerate of a Watchman goal chat reads its owner row's text as that same chat's turn prompt (the child's own Retry check requires it, #3014 D8b); feeds no lasting store, and a goal chat mounts no Slack connector",
	"chatengine/tune_feed.go:tuneProposalsTx":       "maps a Tune chat's proposals to the reply ids of their turns for the phone's Tune sheet (display only); reads ids, no text. A Tune chat mounts no Slack connector",
	// The phone's chat actions (iPhone chat §4.5): conversation rows the
	// Mac's Chats panel writes too, and the attachment intake's row.
	"chatstore/conversations.go:NewConversation":        "inserts an empty conversation row",
	"chatstore/conversations.go:ConversationExists":     "an existence count, no text",
	"chatstore/conversations.go:Pin":                    "the pinned flag",
	"chatstore/conversations.go:Rename":                 "writes the owner's title",
	"chatstore/conversations.go:Delete":                 "delete only",
	"chatstore/conversations.go:Archive":                "the archived_at column, no text",
	"chatstore/conversations.go:DeleteIfUntouched":      "delete only, existence checks, no text",
	"chatstore/conversations.go:Move":                   "the project column, an existence count, no text",
	"chatstore/conversations.go:UsePreferred":           "routing columns only (Use preferred, #1822 T17), no text",
	"chatstore/attachments.go:SaveAttachment":           "inserts an attachment row of an existing conversation, no text read",
	"chatstore/conversations.go:ConversationAttachable": "reads a conversation's context_type by id (a main or Watchman chat takes files); no text",
	// The chat.* tower commands (mobile-inbox spec §8): the embedded chats'
	// writes, ported from the Desktop's GRDB writers. They write rows and
	// read ids, flags and counts, never text into a store.
	"chatstore/commands.go:tConversations":                "table names of a command's ChangeTables, no read",
	"chatstore/commands.go:RegisterCommands":              "registration: ChangeTables names",
	"chatstore/commands.go:refuseMainChatTx":              "reads a conversation's context_type by id (main chat or not), no text",
	"chatstore/commands.go:chatDelete":                    "deletes an embedded chat of a context type, no read",
	"chatstore/commands.go:requireEmbeddedTx":             "reads a conversation's context_type by id (embedded or not), no text",
	"chatstore/commands.go:chatMessageAppend":             "inserts an embedded chat's notice row, linked under a Watchman chat's leaf; reads no chat text",
	"chatstore/commands.go:chatReplyFinish":               "writes an embedded chat's reply end and updated_at; reads no chat text",
	"chatstore/commands.go:chatNew":                       "finds a context's chat id and inserts a conversation row",
	"chatstore/commands.go:insertContextChatTx":           "inserts an empty conversation row",
	"chatstore/commands.go:chatSetTitle":                  "writes an automatic title",
	"chatstore/commands.go:chatSetModel":                  "provider and model columns only",
	"chatstore/commands.go:chatSetBrainstorm":             "writes a target chat's brainstorm mark; reads its context_type and whether it has a message, no text",
	"chatstore/commands.go:chatContext":                   "moves a draft chat to its context (existence checks only)",
	"chatstore/commands.go:chatDeleteEmptyCodeQuestions":  "deletes empty code questions",
	"chatstore/commands.go:emptyCodeQuestionsTx":          "ids of code questions with no message, no text",
	"db/meeting_transcripts.go:DeleteMeetingTranscriptTx": "deletes a recording's meeting chat (meetings.delete), no text read",
	"db/workbenches.go:workbenchChatsTx":                  "ids of the workbench's chats it deletes, no text read",
	// The encrypted copy's check (database encryption, Stage 3 seam).
	"db/export.go:verifyCountTables":                 "VerifyCopy compares count(*) of a copy and its source, no text read",
	"db/targets_personal.go:deleteTargetOn":          "ids of the target's Watchman chats its delete takes, no text read",
	"db/targets_personal.go:TargetWatchmanChatCount": "count(*) of the target's Watchman chats for the delete card, no text read",
	// The orchestrator chat's retention and its workbench delete/merge (#2731): deletes and
	// existence checks on conversation rows, no text read.
	"db/orchestrator.go:DeleteOrchestratorHistoryBefore": "retention: deletes old messages of orchestrator chats, no text read",
	"db/orchestrator.go:deleteWorkbenchOrchestratorTx":   "deletes a workbench's orchestrator chat, no text read",
	"db/orchestrator.go:MergeOrchestratorChatTx":         "re-keys or drops the merged workbench's orchestrator chat, existence check only",
	// The Watchman goal chat's turn (the console went in #3058).
	"chatstore/embedded.go:contextTypeTx":           "reads the turn's conversation context_type (Watchman goal chat, a retired console); no text",
	"hub/slices/sources/work_alert.go:checkinGoals": "a Watchman goal chat's check-in reply by id, scoped to that goal's conversation and blanked after a Live Slack turn (ChatNotLiveSlack); shown once in a push, stored nowhere (the work_alerts ledger holds keys and times only)",
	"watchmangoal/goal.go:ClearTx":                  "a cleared goal deletes its chat (messages cascade) and reads chat ids to keep the older chats' drafts; no text read",
	"watchmangoal/goal.go:deleteGoalChatsTx":        "deletes a cleared goal's chats and reads their ids (RETURNING id); no text read",
	// The phone's chat (iPhone chat spec §4.6): the hub's chat slices and the
	// Go port of the Mac's ⌘K search show chat text on the phone and store
	// nothing (the slices live in memory and the sealed relay records only).
	"db/chat_search.go:chatTitleMatches":   "the ⌘K search port: title hits shown on the phone",
	"db/chat_search.go:chatMessageMatches": "the ⌘K search port: message hits shown on the phone",
	// The chat engine's reads (unified chat #1822): the feed, list and page
	// every client shows, built in memory and never stored.
	"chatengine/list.go:chatListSQL":                "the chat list's query (titles, states, last lines, artifact and helper counts, the oldest pending approval); moved out of chatListRows so the plan test can read it",
	"chatengine/feed.go:chatFeedConversationTx":     "the chat feed: the conversation's meta",
	"chatengine/feed.go:chatBranchTx":               "the chat feed: the active branch's ids",
	"chatengine/feed.go:chatFeedMessageRowsTx":      "the chat feed: the messages shown",
	"chatengine/feed.go:chatFeedActionsTx":          "the chat feed: the actions of the turns shown",
	"chatengine/feed.go:chatFeedEditedArtifactsTx":  "the chat feed: key, kind, title, version and passage count of the versions the shown answers edited (display only); no artifact text",
	"chatengine/helpers.go:chatFeedHelperRowsTx":    "the chat feed: the helpers of the answers shown (display only): description, status, open step's label and the sources of steps past the limit",
	"chatengine/helper_waits.go:helperWaitStepsTx":  "the ids of the shown helpers' open browser_request steps; no text",
	"chatengine/helper_waits.go:checkHelperWaits":   "whether those steps are marked as waiting, by id; no text",
	"chatengine/helpers.go:chatFeedHelperSourcesTx": "the chat feed: the sources the shown answers' helpers read (display only)",
	"chatengine/helpers.go:helperRowTx":             "chat_helper: one helper's task, status and result for the Mac's helper panel (display only, never on the relay)",
	"chatengine/helpers.go:helperEventsTx":          "chat_helper: one helper's texts and steps for the Mac's helper panel (display only, never on the relay)",
	"chatengine/engine.go:clientKeyEcho":            "ids and the turn id of the row a client key started, no text",
	"chatengine/engine.go:SelectBranch":             "the selected message's conversation id, no text",
	"chatengine/reattach.go:heldTurnOf":             "a reattached turn's reply id, parent id and project id, no text",
	"chatstore/resend.go:Resend":                    "the owner's own turn text, resent to that turn's own session (no lasting store)",
	// The engine's Mac operations (unified chat #1822 T2): project and
	// artifact panel writes.
	"chatengine/artifacts.go:artifactWriteTx":            "keep reads the conversation's LIVE-01 mark to refuse a marked chat; no text",
	"chatengine/projects.go:deleteProject":               "the deleted project's conversation ids, no text",
	"chatengine/projects.go:dropSessionsTx":              "clears the session id of a project's chats",
	"chatstore/attachments.go:SaveProjectAttachment":     "inserts a project file row and clears the project chats' session ids, no text read",
	"watchmangoal/owner_words.go:answeredCard":           "reads the reply before the owner's message for its card's questions, to tell the owner's answers from them; the reply is not stored, and checkOwnerSaid has refused a marked chat before",
	"watchmangoal/conversation.go:ConversationFor":       "finds or inserts a goal's conversation row and returns its id, no chat text read",
	"watchmangoal/conversation.go:ConversationOf":        "finds a goal's conversation row and returns its id, no chat text read",
	"db/watchman_feed.go:watchmanGuardCursor":            "the highest client_key of a goal chat's command lines, the minute pass's cursor; no chat text",
	"db/watchman_feed.go:watchmanStatusLines":            "asks which status changes already have their line, by client_key; no chat text",
	"db/watchman_feed.go:watchmanSessionLines":           "asks which stops of a session already have their line, by client_key; no chat text",
	"watchmanact/close_merged.go:keptNote":               "asks which line about a kept session was said last, by client_key; no chat text",
	"db/watchman_chat_note.go:InsertWatchmanChatNoteTx":  "inserts a decision line, a goal's report, the hand-over line or a line's delivery note into the goal's chat under its leaf, no chat text read",
	"sessionmsg/delivery/goal_notes.go:goalLines":        "finds a goal line's chat and which of its notes are there, by client_key; no chat text",
	"watchmangoal/criterion_tasks.go:rewriteProposed":    "finds a goal's conversation to read its goal cards' args from agent_actions, only to compare them with the criteria (a yes/no per criterion); no chat text",
	"watchmangoal/criterion_tasks.go:RewriteCardMissing": "counts a goal chat's check-in triggers by client_key; no chat text",
	"watchmangoal/compose_lines.go:latestLines":          "reads the client_key of a goal line's waiting note; no chat text",
	"watchmangoal/compose.go:ContextID":                  "reads a Watchman chat's context_type and context_id (its target); no text",
	"watchmangoal/detail.go:DecisionsTx":                 "reads the ids and client_key of a goal's Watchman decision lines to join their items; no chat text",
	"watchmangoal/compose.go:loadChat":                   "reads a Watchman chat's context_type and context_id (its target); no text",
	"watchmangoal/compose.go:chatHistory":                "a Watchman turn's own conversation rows (its active path) replayed into its next turn (the embedded replay), like tuneHistory",
	"watchmangoal/compose_proposals.go:latestProposals":  "asks which model answered the turn a proposal came from; no chat text",
}

// TestLIVE01_ReaderList fails when a non-test function in internal/ mentions
// chat_messages or chat_conversations without being on one of the lists, or
// when a displayOnlyReadersAt key names no such function.
func TestLIVE01_ReaderList(t *testing.T) {
	root := filepath.Join("..", "..", "internal")
	re := regexp.MustCompile(`chat_messages|chat_conversations|chat_turn_helper`)
	var unknown []string
	seenAt := map[string]bool{}
	fset := token.NewFileSet()
	require.NoError(t, filepath.WalkDir(root, func(p string, de fs.DirEntry, err error) error {
		if err != nil || de.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return err
		}
		src, err := os.ReadFile(p) //nolint:gosec // the test reads the repo's own source tree
		if err != nil {
			return err
		}
		f, err := parser.ParseFile(fset, p, src, parser.ParseComments)
		if err != nil {
			return nil //nolint:nilerr // a file that does not parse is not a reader
		}
		check := func(name string, from, to token.Pos) {
			body := string(src[fset.Position(from).Offset:fset.Position(to).Offset])
			if !re.MatchString(body) || liveCheckedReaders[name] {
				return
			}
			rel, err := filepath.Rel(root, p)
			require.NoError(t, err)
			key := filepath.ToSlash(rel) + ":" + name
			if _, ok := displayOnlyReadersAt[key]; ok {
				seenAt[key] = true
				return
			}
			if _, ok := displayOnlyReaders[name]; !ok {
				unknown = append(unknown, key)
			}
		}
		for _, decl := range f.Decls {
			switch x := decl.(type) {
			case *ast.FuncDecl:
				if x.Body != nil {
					check(x.Name.Name, x.Body.Pos(), x.Body.End())
				}
			case *ast.GenDecl:
				for _, sp := range x.Specs {
					if vs, ok := sp.(*ast.ValueSpec); ok {
						check(vs.Names[0].Name, vs.Pos(), vs.End())
					}
				}
			}
		}
		return nil
	}))
	assert.Empty(t, unknown, "a function reads the chat tables: apply db.ChatNotLiveSlack and list it in liveCheckedReaders, or list it in displayOnlyReaders with its reason (LIVE-01)")
	for name := range liveCheckedReaders {
		assert.NotContains(t, displayOnlyReaders, name)
	}
	for key := range displayOnlyReadersAt {
		assert.True(t, seenAt[key], "%s: no such function reads the chat tables any more; remove the stale key (LIVE-01)", key)
	}
}
