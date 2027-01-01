package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"watchtower/internal/chat"
	"watchtower/internal/chatstore"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/diagnostics"
	"watchtower/internal/fsutil"
	"watchtower/internal/inboxtune"
	"watchtower/internal/orchestrator"
	"watchtower/internal/providers"
	"watchtower/internal/tools"
	"watchtower/internal/watchmangoal"

	"github.com/spf13/cobra"
)

// `ai query --persist --compose <kind>` (Inbox redesign spec, "Phone Tune
// over the hub", ask #1997; Watchman mode spec §4): a turn whose prompts Go
// builds from the database (composeKinds) — the client sends the owner's
// text only. Only a composed child takes the conversation's
// turn lock (chat_turns/<conversation>.lock, held until it exits), ignores
// SIGPIPE, titles an untitled chat and, in a Tune chat, runs the remember line
// in-process; every other embedded surface's --persist turn is unchanged.

// composeKind is one chat whose turns Go composes.
type composeKind struct {
	// Surface is the only tool surface its turns may mount.
	Surface string
	// ContextID is the conversation's context_id, or NotThisKind for a
	// conversation that is gone or of another kind.
	ContextID   func(ctx context.Context, d *db.DB, conv int64) (string, error)
	NotThisKind error
	// Compose builds the turn's prompts and writes nothing. ownerRow: the
	// turn has an owner row (false = a Retry); withTools: Surface is mounted.
	Compose func(ctx context.Context, d *db.DB, conv int64, turnID, text string, ownerRow, withTools bool,
		logf func(string, ...any)) (system, prompt string, err error)
}

// composeKinds are the composed chats by context_type, which is also the
// value of --compose.
var composeKinds = map[string]composeKind{
	inboxtune.ContextType: {Surface: tools.SurfaceInboxTuning, ContextID: inboxtune.Folder,
		NotThisKind: inboxtune.ErrNotATuneChat, Compose: inboxtune.Compose},
	db.WatchmanGoalContextType: {Surface: watchmangoal.ChatSurface, ContextID: watchmanChatTarget,
		NotThisKind: watchmangoal.ErrNotAGoalChat, Compose: composeWatchmanGoal},
}

// The origin of a Watchman goal turn (--turn-origin,
// --turn-grants, --turn-sent-at): what its tools may write
// (orchestrator.ParseAccess).
var aiFlagTurnOrigin, aiFlagTurnGrants, aiFlagTurnSentAt string

// aiFlagCheckin is --checkin: the slot (RFC 3339) of the Watchman check-in
// this turn is (#3048 §3); checkQueryCompose parses it into checkinSlot.
var aiFlagCheckin string

// checkinSlot is --checkin's slot; zero for any other turn.
var checkinSlot time.Time

// checkinGoal is a check-in's goal: its chat's target (beginCompose).
var checkinGoal int64

// checkinTrigger is the slot's trigger row a check-in's compose found under
// the turn lock (chatstore.CheckinTrigger); 0 = the turn writes it.
var checkinTrigger int64

// checkinShown is how many of the owner's lines the composed check-in read in
// each session, or that it could not (watchmangoal.CheckinOwnerLines.Shown); its key keeps them.
var checkinShown map[int64]int

// aiFlagTaken is --taken: the turn is a phone's message the Mac took
// (chat_taken_turns, by --turn). It runs on the row's own model pick, and
// the message's write deletes the row (chatstore.WithTakenTurn).
var aiFlagTaken bool

// composedPickDropped says the turn runs Auto because its picked provider is
// no longer offered (applyModelPick); the turn's key records it.
var composedPickDropped bool

// checkinYieldsFor is how far back a waiting message of the owner's makes a
// check-in yield (composeLocked): an older one only reads, or is stuck.
const checkinYieldsFor = 30 * time.Minute

// ownerTurnCompose reports whether a --compose kind's turns are keyed with
// the owner's access (orchestrator_turns): a Watchman goal chat's, whose
// session tools pass its gate (spec
// 2026-12-13-watchman-chat-session-control §4). Its turn takes the --turn-*
// flags, records its key and gives its MCP child the turn in
// orchestrator.TurnEnv.
func ownerTurnCompose(kind string) bool {
	return kind == db.WatchmanGoalContextType
}

// turnFlagsRefused is the refusal of --turn-* outside ownerTurnCompose.
func turnFlagsRefused() error {
	return fmt.Errorf("--turn-origin, --turn-grants and --turn-sent-at need --compose %s", db.WatchmanGoalContextType)
}

// orchestratorTurnAccess is the access `ai query --persist --compose
// watchman_goal` stores with its turn's key, where its MCP child reads it.
// A check-in takes no --turn-grants: its own say what its prompt shows of the
// owner's lines.
func orchestratorTurnAccess() db.OrchestratorTurnAccess {
	grants := aiFlagTurnGrants
	if aiFlagCheckin != "" {
		grants = orchestrator.CheckinGrants(checkinShown)
	}
	return db.OrchestratorTurnAccess{Origin: aiFlagTurnOrigin, Grants: grants, SentAt: aiFlagTurnSentAt, PickDropped: composedPickDropped}
}

// composeLive is the session host's view a goal chat turn's prompt reads
// (checkinRuns on the run's config, as the check-in digest reads it);
// runAIQuery sets it. nil, or a host that does not answer: the prompt says
// the session states are unknown.
var composeLive func(context.Context) (map[int64]bool, error)

// composeStarts is when each of those runs started (checkinRunStarts), for
// liveActivity; nil, or a host that does not answer: no call counts as open.
var composeStarts func(context.Context) (map[int64]time.Time, error)

// composeReplies is how a start turn's prompt reads what the goal's sessions
// answered (watchmangoal.SessionReplyText, which has no database handle);
// runAIQuery sets it. nil: the prompt has no reply, and no turn's data has a
// last_reply (watchmangoal.SessionReplies).
var composeReplies func(*db.DB) func(context.Context, int64, time.Time) (string, bool, error)

// orchestratorTurnClock is the one clock reading a goal chat turn's age is
// judged on: the turn's row records it as created_at (beginQueryPersist),
// and the MCP child judges the stored access at that time. A check-in's is the
// time before its owner lines were read (composeCheckin). Zero until a
// goal chat turn is composed.
var orchestratorTurnClock time.Time

// orchestratorTurnNow is the clock orchestratorTurnClock is read from (a
// test sets it to stand for a compose that took minutes).
var orchestratorTurnNow = time.Now

// composeWatchmanGoal composes a goal chat turn. Its key records
// orchestratorTurnClock, the time its MCP child judges a phone turn's age
// at (the session tools of a phone turn sent over ten minutes before only
// read). With tools, the MCP child is pinned to the workbench the target is
// on now (--chat-workbench): a target moved before a tool runs leaves that
// turn with no workbench (tools.ResolveChatWorkbench).
func composeWatchmanGoal(ctx context.Context, d *db.DB, conv int64, turnID, text string, ownerRow, withTools bool,
	logf func(string, ...any)) (system, prompt string, err error) {
	if composeReplies != nil {
		watchmangoal.SessionReplies = sessionReplyList(d) // last_reply, in every turn
	}
	if aiFlagCheckin != "" {
		return composeCheckin(ctx, d, conv, turnID, checkinTrigger, checkinGoal, checkinSlot, withTools, false, logf)
	}
	from, formAnchor, err := composeFrom(ctx, d, conv, ownerRow)
	if err != nil {
		return "", "", err
	}
	if from > 0 {
		// An owner's Retry or Regenerate of a check-in's reply reruns that
		// check-in (#3048 §3): its owner is the trigger.
		key, err := chatstore.CheckinKeyOf(ctx, d, conv, from)
		if err != nil {
			return "", "", err
		}
		if goal, slot, ok := db.ParseCheckinTriggerKey(key); ok {
			// It never hides a newer row (any, a note included); the start
			// checks again in its transaction.
			reply := aiFlagRegenerate
			if reply == 0 {
				reply = aiFlagExpectReply
			}
			if err := chatstore.CheckinRerunStale(ctx, d, conv, from, reply); err != nil {
				return "", "", err
			}
			system, prompt, err = composeCheckin(ctx, d, conv, turnID, from, goal, slot, withTools, true, logf)
			if err == nil && formAnchor.Row != 0 {
				composedAnchor = formAnchor
			}
			return system, prompt, err
		}
	}
	system, prompt, workbench, anchor, err := watchmangoal.Compose(ctx, d, conv, turnID, text, from, !ownerRow, withTools,
		liveActivity(ctx, d, os.Stderr, composeStarts), composeLive, logf)
	if err != nil {
		return system, prompt, err
	}
	composedAnchor = anchor
	if formAnchor.Row != 0 {
		composedAnchor = formAnchor
	}
	pinGoalTurn(withTools, workbench)
	return system, prompt, nil
}

// pinGoalTurn is what a composed goal chat turn fixes for its MCP child and
// its key: with tools, the workbench its target is on now (--chat-workbench;
// the pin comes from the snapshot the prompt was built from, so the prompt
// and the MCP child's workbench never disagree, and a target moved after it
// resolves to no workbench there, ResolveChatWorkbench), and the clock its
// key records (orchestratorTurnClock).
func pinGoalTurn(withTools bool, workbench int64) {
	if withTools {
		aiFlagChatWorkbench = workbench
	}
	orchestratorTurnClock = orchestratorTurnNow()
}

// composeCheckin composes goal's check-in for slot (#3048 §3): the trigger
// row is the turn's owner message (db.CheckinTriggerText; a Watchman note,
// so no replay reads it), the replay walks from trigger (a rerun of the slot,
// the daemon's or an owner's Retry or Regenerate of its reply: the earlier
// replies stay out) or from the leaf (0, the slot's first run), and the
// system prompt gets the check-in section with the digest since the slot's
// last report. ownerRerun: an owner's Retry or Regenerate, whose prompt asks
// in plain text (nothing files the owner-ask fence on that path). The daemon's
// run also reads what the owner wrote in the sessions; its key records the time
// before that read, so a line that comes during the compose counts as written
// after it (orchestrator.CheckinOwner).
func composeCheckin(ctx context.Context, d *db.DB, conv int64, turnID string, trigger, goal int64, slot time.Time, withTools, ownerRerun bool,
	logf func(string, ...any)) (system, prompt string, err error) {
	began := orchestratorTurnNow()
	section, err := watchmangoal.CheckinSection(ctx, d, goal, slot, withTools, ownerRerun)
	if err != nil {
		return "", "", fmt.Errorf("check-in: %w", err)
	}
	// The daemon's run composes with the check-in's tool rules; an owner's
	// rerun is the owner's turn and keeps theirs.
	var workbench int64
	var anchor db.ChatAnchor
	activity := liveActivity(ctx, d, os.Stderr, composeStarts)
	owner := &watchmangoal.CheckinOwnerLines{Read: ownerLinesReader(d, composeStarts).Session}
	if ownerRerun {
		system, prompt, workbench, anchor, err = watchmangoal.ComposeCheckinRerun(ctx, d, conv, turnID, trigger,
			withTools, activity, composeLive, logf)
	} else {
		if composeReplies != nil {
			watchmangoal.SessionReplyText = composeReplies(d)
		}
		system, prompt, workbench, anchor, err = watchmangoal.ComposeCheckin(ctx, d, conv, turnID, trigger, withTools,
			activity, composeLive, owner, logf)
	}
	if err != nil {
		return "", "", err
	}
	composedAnchor = anchor
	pinGoalTurn(withTools, workbench)
	if !ownerRerun {
		orchestratorTurnClock, checkinShown = began, owner.Shown
	}
	return system + "\n\n" + section, prompt, nil
}

// composedAnchor is what a composed turn's replay read: the tree row it
// walked from (the leaf, or a Retry's rerun owner) and the base of the
// unlinked tail that row may sit in; the start refuses the turn when the
// chat no longer reads that way (chatstore.WithTreeAnchor, #3014 D3b). Zero
// until a Watchman chat's turn is composed.
var composedAnchor db.ChatAnchor

// composeFrom is the row a Watchman chat's replay walks from: a Retry's
// rerun owner (chatstore.RetryOwner), so the answer it reruns stays out of
// the prompt; 0 (the leaf) for a new turn. An edit walks from the edited
// message's parent and a regenerate from the replaced reply's owner
// (chatstore.FormStart, #3014 D4b); their anchor is the edited or replaced
// message's own, so the start refuses when it left the branch meanwhile,
// and the start gets the row they walked from back (composedFormFrom), so
// it refuses when retention moved it.
func composeFrom(ctx context.Context, d *db.DB, conv int64, ownerRow bool) (int64, db.ChatAnchor, error) {
	if form := composeTurnForm(); form != (chatstore.TurnForm{}) {
		from, anchor, err := chatstore.FormStart(ctx, d, conv, form, aiQueryOwnerText, len(aiFlagAttachments))
		composedFormFrom = from
		return from, anchor, err
	}
	if ownerRow {
		return 0, db.ChatAnchor{}, nil
	}
	owner, err := chatstore.RetryOwner(ctx, d, conv)
	return owner, db.ChatAnchor{}, err
}

// composedFormFrom is the row an edit's or a regenerate's compose replayed
// from (chatstore.FormStart); the start refuses when it changed
// (chatstore.WithTurnForm). Zero until such a turn is composed.
var composedFormFrom int64

// composeTurnForm is --edit's or --regenerate's form; zero for a send or a
// Retry.
func composeTurnForm() chatstore.TurnForm {
	return chatstore.TurnForm{EditOf: aiFlagEdit, RegenerateOf: aiFlagRegenerate}
}

func composeKindNames() string {
	return strings.Join(slices.Sorted(maps.Keys(composeKinds)), ", ")
}

// aiFlagCompose names the chat whose prompts Go composes: a composeKinds
// key.
var aiFlagCompose string

// aiFlagExpectReply is a composed Retry's reply (--expect-reply): checked
// under the turn lock, a newer reply in the conversation refuses the turn
// (chat.ReasonStaleRetry), so a Retry never reruns old text over another
// device's newer turn. 0 = no check.
var aiFlagExpectReply int64

// newestTuneReply reads a Tune chat's newest reply for the --expect-reply
// check; tests swap it to fail the lookup.
var newestTuneReply = chatstore.NewestTuneReply

func newestComposedReply(ctx context.Context, d *db.DB) (chatstore.TuneNewestReply, bool, error) {
	if aiFlagCompose == inboxtune.ContextType {
		return newestTuneReply(ctx, d, aiFlagConversation)
	}
	return chatstore.NewestEmbeddedReply(ctx, d, aiFlagConversation, aiFlagCompose)
}

// composeLockWait is how long a composed turn waits for its conversation's
// turn lock before it answers conversation_busy: a probe holds the lock for
// microseconds. Tests set it through composeLockWaitEnv.
var composeLockWait = 2 * time.Second

// composeBusyMessage is the conversation_busy line's message.
const composeBusyMessage = "A reply is already running in this chat. Wait for it or stop it."

// checkQueryCompose validates --compose before stdin is read: a known
// kind, a --persist turn whose text rides --prompt-stdin (a positional
// prompt carries no owner_text and would run as a Retry), its tools only on
// its own surface, and no folder to read.
func checkQueryCompose(cmd *cobra.Command) error {
	forms := 0
	for _, name := range []string{"edit", "regenerate", "expect-reply"} {
		if cmd.Flags().Changed(name) {
			forms++
		}
	}
	if forms > 1 {
		return errors.New("--edit, --regenerate and --expect-reply are mutually exclusive")
	}
	if aiFlagTaken && (aiFlagCompose != db.WatchmanGoalContextType || forms > 0 || cmd.Flags().Changed("checkin")) {
		return fmt.Errorf("--taken is a send of its own and needs --compose %s", db.WatchmanGoalContextType)
	}
	if aiFlagCompose == "" {
		if cmd.Flags().Changed("expect-reply") {
			return errors.New("--expect-reply needs --compose")
		}
		if cmd.Flags().Changed("edit") || cmd.Flags().Changed("regenerate") {
			return fmt.Errorf("--edit and --regenerate need --compose %s", db.WatchmanGoalContextType)
		}
		if err := checkQueryCheckin(cmd); err != nil {
			return err
		}
		if turnFlagsChanged(cmd) {
			return turnFlagsRefused()
		}
		return nil
	}
	if err := checkQueryCheckin(cmd); err != nil {
		return err
	}
	kind, known := composeKinds[aiFlagCompose]
	switch {
	case !known:
		return fmt.Errorf("--compose takes only %s, got %q", composeKindNames(), aiFlagCompose)
	case !aiFlagPersist:
		return errors.New("--compose needs --persist")
	case !aiFlagPromptStdin:
		return errors.New("--compose needs --prompt-stdin")
	case aiFlagTools != "" && (aiFlagTools != "chat" || aiFlagSurface != kind.Surface):
		return fmt.Errorf("--compose %s mounts only --tools chat --surface %s", aiFlagCompose, kind.Surface)
	case aiFlagContextType != "" && aiFlagContextType != aiFlagCompose:
		return fmt.Errorf("--compose %s needs --context-type %s, got %q", aiFlagCompose, aiFlagCompose, aiFlagContextType)
	case !ownerTurnCompose(aiFlagCompose) && turnFlagsChanged(cmd):
		return turnFlagsRefused()
	case cmd.Flags().Changed("read-folder") || cmd.Flags().Changed("read-folder-ask") || cmd.Flags().Changed("read-folder-round"):
		return fmt.Errorf("--compose %s reads no folder: --read-folder, --read-folder-ask and --read-folder-round are refused", aiFlagCompose)
	case (cmd.Flags().Changed("edit") || cmd.Flags().Changed("regenerate")) && !db.ChatBranches(aiFlagCompose):
		return fmt.Errorf("--edit and --regenerate need --compose %s", db.WatchmanGoalContextType)
	case aiFlagEdit < 0 || aiFlagRegenerate < 0 || (cmd.Flags().Changed("edit") && aiFlagEdit == 0) ||
		(cmd.Flags().Changed("regenerate") && aiFlagRegenerate == 0):
		return errors.New("--edit and --regenerate take a message id")
	}
	return nil
}

// checkQueryCheckin checks --checkin and --turn-origin watchman, which come
// together and only in a Watchman goal chat (#3048 §3, §6): only the
// daemon's check-in passes them. A check-in is a new turn of its own, never
// an edit, a regenerate, a Retry or a send of files. It parses the slot into
// checkinSlot.
func checkQueryCheckin(cmd *cobra.Command) error {
	checkinSlot = time.Time{}
	checkin := cmd.Flags().Changed("checkin")
	switch {
	case !checkin && aiFlagTurnOrigin == orchestrator.OriginWatchman:
		return errors.New("--turn-origin watchman needs --checkin")
	case !checkin:
		return nil
	case aiFlagCompose != db.WatchmanGoalContextType:
		return fmt.Errorf("--checkin needs --compose %s", db.WatchmanGoalContextType)
	case aiFlagTurnOrigin != orchestrator.OriginWatchman:
		return errors.New("--checkin needs --turn-origin watchman")
	case cmd.Flags().Changed("turn-grants") || cmd.Flags().Changed("turn-sent-at"):
		return errors.New("--checkin takes no --turn-grants or --turn-sent-at: the check-in turn is limited to the three proposal tools, always filed as cards")
	case cmd.Flags().Changed("edit") || cmd.Flags().Changed("regenerate") || cmd.Flags().Changed("expect-reply") ||
		len(aiFlagAttachments) > 0:
		return errors.New("--checkin is a turn of its own: --edit, --regenerate, --expect-reply and --attachment are refused")
	}
	slot, err := time.Parse(time.RFC3339, aiFlagCheckin)
	if err != nil {
		return fmt.Errorf("--checkin takes the slot as an RFC 3339 time, got %q", aiFlagCheckin)
	}
	checkinSlot = slot.UTC()
	return nil
}

// checkinKey is the check-in's trigger key.
func checkinKey() string { return db.CheckinTriggerKey(checkinGoal, checkinSlot) }

func turnFlagsChanged(cmd *cobra.Command) bool {
	return cmd.Flags().Changed("turn-origin") || cmd.Flags().Changed("turn-grants") || cmd.Flags().Changed("turn-sent-at")
}

// composedTurn is a composed turn that holds its conversation's turn lock.
type composedTurn struct {
	system, prompt string
	unlock         func()
}

// composeRefusal is a composed start refused before anything was written:
// the error line it answers.
type composeRefusal struct{ event chat.Event }

func (r *composeRefusal) Error() string { return r.event.Message }

// beginCompose checks the conversation is of --compose's kind, takes its turn lock
// (waiting at most composeLockWait), checks the turn id is new, and
// composes the turn's prompts from the database. It writes nothing (no lock
// file for any other chat); the caller's BeginEmbedded runs under the lock,
// which the returned turn holds until release. ctx ending (a Stop) ends the
// wait and the composing, and lets go of the lock.
func beginCompose(ctx context.Context, cfg *config.Config, dbPath, text string) (*composedTurn, error) {
	database, err := db.Open(dbPath)
	if err != nil {
		return nil, fmt.Errorf("--compose: opening the database: %w", err)
	}
	defer func() { _ = database.Close() }()
	// The goal chat's settle below closes approvals
	// (db.SettleAgentActionsTx): the hook fires for them after its commit.
	installApprovalHook(cfg, database)
	kind := composeKinds[aiFlagCompose]
	contextID, err := kind.ContextID(ctx, database, aiFlagConversation)
	if err != nil {
		return nil, composeNotFound(fmt.Errorf("--compose: %w", err))
	}
	if aiFlagCheckin != "" {
		if checkinGoal, err = strconv.ParseInt(contextID, 10, 64); err != nil {
			return nil, fmt.Errorf("--compose: the check-in's goal %q: %w", contextID, err)
		}
	}
	// The tools act on the context they are bound to: it is the
	// conversation's.
	if (aiFlagTools == "chat" || aiFlagContextID != "") && contextID != aiFlagContextID {
		return nil, fmt.Errorf("--compose: --context-id %q is not the conversation's", aiFlagContextID)
	}
	lockPath, err := chatstore.TurnLockPathFor(dbPath, aiFlagConversation)
	if err != nil {
		return nil, fmt.Errorf("--compose: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o700); err != nil {
		return nil, fmt.Errorf("--compose: creating the turn lock folder: %w", err)
	}
	if composeWaitHook != nil {
		composeWaitHook()
	}
	lockCtx, cancel := context.WithTimeout(ctx, composeLockWait)
	defer cancel()
	unlock, err := fsutil.LockFile(lockCtx, lockPath)
	if errors.Is(err, context.DeadlineExceeded) {
		// A chat deleted while this child waited is gone, not busy: its
		// delete removed the lock file another holder still has.
		if _, gone := kind.ContextID(ctx, database, aiFlagConversation); errors.Is(gone, kind.NotThisKind) {
			return nil, composeNotFound(fmt.Errorf("--compose: %w", gone))
		}
		return nil, &composeRefusal{chat.Event{Type: chat.EventError, TurnID: v2TurnID(), Code: chat.CodeInternal,
			Reason: chat.ReasonConversationBusy, Message: composeBusyMessage, Retryable: true}}
	}
	if err != nil {
		return nil, fmt.Errorf("--compose: taking the turn lock: %w", err)
	}
	// A killed holder never cleared its name: it is cleared before
	// anything else, so a reused pid cannot make it look live.
	if err := chatstore.ClearTurnLockHolder(lockPath); err != nil {
		stderrLogf("compose: conversation %d: %s", aiFlagConversation, diagnostics.ErrorClass(err.Error()))
	}
	if ownerTurnCompose(aiFlagCompose) {
		// The previous turn's process is gone (this one holds its lock):
		// its writes left executing are settled before the new turn reads
		// the chat. A running Confirm holds the apply lock and is left.
		if _, err := orchestrator.SettleConversation(ctx, database, filepath.Dir(filepath.Dir(lockPath)), aiFlagConversation); err != nil {
			stderrLogf("compose: conversation %d: settling interrupted actions: %s", aiFlagConversation, diagnostics.ErrorClass(err.Error()))
		}
	}
	// The pick is read before the prompt is built: it decides the turn's
	// provider and so its tools, which the prompt names (D-M4).
	if err := applyModelPick(ctx, cfg, database); err != nil {
		unlock()
		return nil, err
	}
	decideQueryLocalTurns(ctx, cfg)
	turn, err := composeLocked(ctx, database, kind, text)
	if err != nil {
		unlock()
		// The chat can be deleted while this child waited for the lock.
		return nil, composeNotFound(err)
	}
	// The lock names its holder only now, past the turn-id dedupe: a
	// refused resend never names a stopped reply of its key as running.
	if err := chatstore.WriteTurnLockHolder(lockPath, aiFlagTurn); err != nil {
		stderrLogf("compose: conversation %d: %s", aiFlagConversation, diagnostics.ErrorClass(err.Error()))
	}
	turn.unlock = func() {
		if err := chatstore.ClearTurnLockHolder(lockPath); err != nil {
			stderrLogf("compose: conversation %d: %s", aiFlagConversation, diagnostics.ErrorClass(err.Error()))
		}
		unlock()
	}
	return turn, nil
}

// composeLocked is beginCompose's work under the lock: the turn-id dedupe
// (a second child for one key waits on the first) and the prompts.
func composeLocked(ctx context.Context, database *db.DB, kind composeKind, text string) (*composedTurn, error) {
	composedAnchor, composedFormFrom, checkinTrigger, checkinShown = db.ChatAnchor{}, 0, 0, nil
	if aiFlagCheckin != "" {
		// A message the owner waits with goes first; the daemon defers the
		// slot, as when a reply runs.
		waits, err := db.TakenTurnWaitsSince(ctx, database, aiFlagConversation, orchestratorTurnNow().Add(-checkinYieldsFor))
		if err != nil {
			return nil, fmt.Errorf("--compose: %w", err)
		}
		if waits {
			return nil, &composeRefusal{chat.Event{Type: chat.EventError, TurnID: v2TurnID(), Code: chat.CodeInternal,
				Reason: chat.ReasonConversationBusy, Message: composeBusyMessage, Retryable: true}}
		}
		// The slot's trigger row carries the turn id a rerun reuses: a
		// rerun is found by it, a slot with its reply takes no turn.
		checkinTrigger, err = chatstore.CheckinTrigger(ctx, database, aiFlagConversation, checkinKey(), aiFlagTurn)
		if err != nil {
			return nil, composeNotFound(fmt.Errorf("--compose: %w", err))
		}
	}
	exists := false
	if checkinTrigger == 0 {
		var err error
		if exists, err = chatstore.EmbeddedTurnExists(ctx, database, aiFlagConversation, aiFlagTurn); err != nil {
			return nil, fmt.Errorf("--compose: %w", err)
		}
	}
	if !exists && checkinTrigger == 0 && ownerTurnCompose(aiFlagCompose) {
		// A keyed turn's key outlives Clear (orchestrator_turns), so a
		// resend after Clear is found too. A check-in's rerun reuses its
		// trigger's turn id, whose key its first run recorded.
		var err error
		_, exists, err = db.OrchestratorTurn(database, aiFlagConversation, aiFlagTurn)
		if err != nil {
			return nil, fmt.Errorf("--compose: %w", err)
		}
	}
	if exists {
		return nil, &composeRefusal{chat.Event{Type: chat.EventError, TurnID: v2TurnID(), Code: chat.CodeInternal,
			Reason: chat.ReasonTurnExists, Message: "This turn is already in the conversation."}}
	}
	if aiFlagExpectReply != 0 {
		// One read: a chat deleted while this child waited is gone
		// (not_found), never stale; a reply written later than the expected
		// one, by either order, makes the Retry stale.
		newest, found, err := newestComposedReply(ctx, database)
		if err == nil && !found {
			return nil, fmt.Errorf("--compose: %w", kind.NotThisKind)
		}
		if err != nil || newest.ByOrder != aiFlagExpectReply || newest.MaxID != aiFlagExpectReply {
			if err != nil {
				stderrLogf("compose: conversation %d: looking up the newest reply: %s", aiFlagConversation, diagnostics.ErrorClass(err.Error()))
			}
			return nil, &composeRefusal{chat.Event{Type: chat.EventError, TurnID: v2TurnID(), Code: chat.CodeInternal,
				Reason: chat.ReasonStaleRetry, Message: "A newer reply is in this chat, so this Retry no longer applies."}}
		}
	}
	system, prompt, err := kind.Compose(ctx, database, aiFlagConversation, aiFlagTurn, text,
		aiQueryOwnerText != nil, aiFlagTools == "chat", stderrLogf)
	if err != nil {
		return nil, composeNotFound(fmt.Errorf("--compose: %w", err))
	}
	return &composedTurn{system: system, prompt: prompt}, nil
}

// ignoreSIGPIPE keeps a composed child alive when its reader is gone (the
// hub died): Emit writes stdout before the rows are saved, so a write to
// the closed pipe returns EPIPE instead (the callers ignore it). Called on
// the CLI path only, never by an in-process test.
func ignoreSIGPIPE() { signal.Ignore(syscall.SIGPIPE) }

// composeBeforeStartHook runs after a composed turn's prompts are built and
// before its start commit; nil in the shipped CLI. A test deletes the chat
// there (composeDeleteBeforeStartEnv in TestMain).
var composeBeforeStartHook func()

// composeWaitHook runs just before a composed turn waits for its lock;
// nil in the shipped CLI. Tests delete the chat there, as a delete that
// lands while the child waits.
var composeWaitHook func()

// composeNotFound turns a conversation that is gone or of another kind, found anywhere
// before started (the pre-lock check, the reads under the lock,
// BeginEmbedded), into the not_found refusal, and a file the message names
// that is no pending file of the chat into attachment_missing; any other
// error is returned as it is.
func composeNotFound(err error) error {
	if errors.Is(err, chatstore.ErrAttachmentMissing) {
		return &composeRefusal{chat.Event{Type: chat.EventError, TurnID: v2TurnID(), Code: chat.CodeInternal,
			Reason: chat.ReasonAttachmentMissing, Message: attachmentGoneMessage}}
	}
	for _, taken := range []struct {
		err             error
		reason, message string
	}{
		{chatstore.ErrTakenTurnGone, chat.ReasonTakenGone, "This message does not wait any more."},
		{chatstore.ErrHandOverEnded, chat.ReasonHandOverEnded, "This goal is not handed to Watchman any more."},
		{chatstore.ErrHandOverUnreadable, chat.ReasonTakenUnreadable, "The hand-over could not be read."},
	} {
		if errors.Is(err, taken.err) {
			return &composeRefusal{chat.Event{Type: chat.EventError, TurnID: v2TurnID(), Code: chat.CodeInternal,
				Reason: taken.reason, Message: taken.message}}
		}
	}
	if errors.Is(err, chatstore.ErrNothingToResend) {
		// Not retryable: the message has nothing to send again.
		return &composeRefusal{chat.Event{Type: chat.EventError, TurnID: v2TurnID(), Code: chat.CodeInternal,
			Message: nothingToResendMessage}}
	}
	if errors.Is(err, chatstore.ErrEditEmpty) {
		// Not retryable: the edit has nothing to send.
		return &composeRefusal{chat.Event{Type: chat.EventError, TurnID: v2TurnID(), Code: chat.CodeInternal,
			Message: editEmptyMessage}}
	}
	if errors.Is(err, chatstore.ErrCheckinDone) {
		return &composeRefusal{chat.Event{Type: chat.EventError, TurnID: v2TurnID(), Code: chat.CodeInternal,
			Reason: chat.ReasonTurnExists, Message: "This check-in already has its reply."}}
	}
	if errors.Is(err, chatstore.ErrCheckinStale) {
		// The owner chatted past the failed check-in: a rerun would hide
		// their turns; the daemon skips the slot.
		return &composeRefusal{chat.Event{Type: chat.EventError, TurnID: v2TurnID(), Code: chat.CodeInternal,
			Reason: chat.ReasonCheckinStale, Message: "The chat went on past this check-in."}}
	}
	if errors.Is(err, chatstore.ErrQuotaStopped) {
		// Not retryable: the provider's quota stopped the reply; that turn
		// is never replayed (provider-fallback.md).
		return &composeRefusal{chat.Event{Type: chat.EventError, TurnID: v2TurnID(), Code: chat.CodeInternal,
			Message: quotaStoppedMessage()}}
	}
	if errors.Is(err, chatstore.ErrBranchMoved) {
		// A select or a clear moved the chat off the branch this turn's
		// prompt was built from: its rows would hang off the old branch.
		return &composeRefusal{chat.Event{Type: chat.EventError, TurnID: v2TurnID(), Code: chat.CodeInternal,
			Reason: chat.ReasonBranchMoved, Message: branchMovedMessage}}
	}
	if errors.Is(err, chatstore.ErrNotOnBranch) {
		// The edited or replaced message left the chat's branch (another
		// device's turn, a select, a clear): Retry's stale rule.
		return &composeRefusal{chat.Event{Type: chat.EventError, TurnID: v2TurnID(), Code: chat.CodeInternal,
			Reason: chat.ReasonStaleRetry, Message: staleFormMessage()}}
	}
	if errors.Is(err, chatstore.ErrRetryTextMissing) {
		// Not retried as is: the same delivery would lose the words again.
		return &composeRefusal{chat.Event{Type: chat.EventError, TurnID: v2TurnID(), Code: chat.CodeInternal,
			Message: retryTextMissingMessage}}
	}
	if errors.Is(err, composeKinds[aiFlagCompose].NotThisKind) || errors.Is(err, chatstore.ErrConversationGone) {
		return &composeRefusal{chat.Event{Type: chat.EventError, TurnID: v2TurnID(), Code: chat.CodeInternal,
			Reason: chat.ReasonNotFound, Message: err.Error()}}
	}
	return err
}

// attachmentGoneMessage is attachment_missing's sentence.
const attachmentGoneMessage = "A file of this message is no longer attached. Attach it again."

// nothingToResendMessage answers a Retry of a message with no text whose
// files are gone too.
const nothingToResendMessage = "This message has no text and no files left to send again."

// editEmptyMessage answers an edit with no text of a message with no files
// and no new files.
const editEmptyMessage = "An edit needs text or a file to send."

// quotaStoppedMessage answers a regenerate, or a Watchman goal chat's Retry,
// of a reply the provider's quota stopped (chatstore.ErrQuotaStopped).
func quotaStoppedMessage() string {
	if aiFlagRegenerate == 0 {
		return "This reply stopped at the provider's usage limit, so it cannot be retried. Send a new message instead."
	}
	return "This reply stopped at the provider's usage limit, so it cannot be regenerated. Send a new message instead."
}

// branchMovedMessage is branch_moved's sentence.
const branchMovedMessage = "This chat moved to another branch while the message was being prepared. Send it again."

// staleFormMessage is stale_retry's sentence for an edit or a regenerate,
// in Retry's pattern.
func staleFormMessage() string {
	if aiFlagEdit != 0 {
		return "This message is no longer on this chat's branch, so this edit no longer applies."
	}
	return "This reply is no longer on this chat's branch, so this regenerate no longer applies."
}

// retryTextMissingMessage answers a Retry with no text of a message that
// has text: its words did not reach Watchtower.
const retryTextMissingMessage = "This message's text didn't arrive with the Retry. Try again."

// release lets go of the turn lock; the process is about to exit.
func (c *composedTurn) release() {
	if c != nil && c.unlock != nil {
		c.unlock()
	}
}

// emitComposeError answers a refused composed start: its own line for a
// composeRefusal, emitError's otherwise.
func emitComposeError(enc *json.Encoder, err error) {
	var refusal *composeRefusal
	if errors.As(err, &refusal) {
		_ = enc.Encode(refusal.event)
		return
	}
	emitError(enc, err.Error())
}

// rememberComposed runs the remember line of a composed turn's owner row
// in-process (chatstore's runPrefixes, remember half; no knowledge prefix)
// and records its real outcome by owner message id
// (instruction_chat_outcomes). Best effort: a failure never undoes the
// turn; it is recorded as failed and logged with ids only.
func rememberComposed(store *chatstore.Store, d *db.DB, conv, ownerID int64, text string) {
	outcome, lineID, ok, err := store.RememberOwnerLine(conv, ownerID, text)
	if !ok {
		return
	}
	if err != nil {
		stderrLogf("ai query: conversation %d: the remember line of message %d was not stored", conv, ownerID)
		outcome, lineID = chatstore.RememberFailed, 0
	}
	if err := d.RecordRememberOutcome(ownerID, conv, outcome, lineID, time.Now()); err != nil {
		stderrLogf("ai query: conversation %d: the remember outcome of message %d was not recorded", conv, ownerID)
	}
}

func watchmanChatTarget(ctx context.Context, d *db.DB, conv int64) (string, error) {
	return watchmangoal.ContextID(ctx, d, conv)
}

// readModelPick is chatstore.ReadModelPick; a seam for the failed-read test.
var readModelPick = chatstore.ReadModelPick

// readTakenTurn is db.TakenTurnByID; a seam as readModelPick is.
var readTakenTurn = db.TakenTurnByID

// turnModelPick is the turn's model pick: a taken message's own, the one it
// was sent with, or the chat's.
func turnModelPick(ctx context.Context, database *db.DB) (chatstore.ModelPick, error) {
	if !aiFlagTaken {
		return readModelPick(ctx, database, aiFlagConversation)
	}
	t, waits, err := readTakenTurn(ctx, database, aiFlagConversation, aiFlagTurn)
	if err != nil {
		return chatstore.ModelPick{}, err
	}
	if !waits {
		return chatstore.ModelPick{}, chatstore.ErrTakenTurnGone
	}
	return chatstore.TakenModelPick(t), nil
}

// applyModelPick pins a Watchman goal chat's turn to the chat's model pick
// (#3014 D-M2), read once, here at the turn's start under its lock: with no
// --provider and no --model, a stored provider (and model; none = its strong
// tier) applies as those flags would, so the turn is pinned and never falls
// back. A stored provider no longer offered (chatstore.OffersPick: not a
// CLI child, unknown, or forbidden by policy) is ignored for this turn,
// which runs Auto; its class is logged. A failed read fails the turn before
// anything is written: a pinned chat never runs Auto unseen.
//
// The same read decides the turn's tools (D-M4): a Watchman chat's caller
// (the hub, the Mac) always mounts `--tools chat`, and the turn drops them
// here when the provider it runs on has no CLI child, as a draft-only turn.
// One read, so the provider and the tools never disagree. The pick reaches
// the child through the database only (CHAT-04: argv carries ids).
func applyModelPick(ctx context.Context, cfg *config.Config, database *db.DB) error {
	composedPickDropped = false
	if !chatstore.PicksModel(aiFlagCompose) {
		return nil
	}
	if flagProvider == "" && aiFlagModel == "" {
		pick, err := turnModelPick(ctx, database)
		switch {
		case errors.Is(err, chatstore.ErrTakenTurnGone):
			return composeNotFound(err)
		case err != nil && aiFlagTaken:
			// The hub tries the message again.
			stderrLogf("compose: conversation %d: reading a taken message's model pick: %s", aiFlagConversation, diagnostics.ErrorClass(err.Error()))
			return &composeRefusal{chat.Event{Type: chat.EventError, TurnID: v2TurnID(), Code: chat.CodeInternal,
				Reason: chat.ReasonTakenUnreadable, Message: "The message's model pick could not be read."}}
		case err != nil:
			return fmt.Errorf("--compose: reading the chat's model pick failed (%s)", diagnostics.ErrorClass(err.Error()))
		case pick.Dropped != "":
			composedPickDropped = true
			stderrLogf("compose: conversation %d: the picked provider is no longer offered (%s); the turn runs Auto",
				aiFlagConversation, providerClass(pick.Dropped))
		case pick.Provider != "":
			flagProvider, aiFlagModel = pick.Provider, pick.Model
			if err := applyProviderOverride(cfg); err != nil {
				// The stored value is not echoed (providerClass).
				return fmt.Errorf("--compose: the chat's model pick names no known provider (%s)", providerClass(pick.Provider))
			}
		}
	}
	if aiFlagTools == "chat" && !providers.RunsChild(providers.ByID(cfg.AI.Provider).ID) {
		aiFlagTools = ""
	}
	return nil
}

// providerClass names a stored provider id for a log line: a registered id
// as is, anything else as "unknown" (a stored value is not echoed).
func providerClass(p string) string {
	if slices.Contains(providers.IDs(), p) {
		return p
	}
	return "unknown"
}
