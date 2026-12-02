package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"watchtower/internal/chat"
	"watchtower/internal/chatstore"
	"watchtower/internal/db"
	"watchtower/internal/diagnostics"
	"watchtower/internal/fsutil"
	"watchtower/internal/inboxtune"
	"watchtower/internal/tools"

	"github.com/spf13/cobra"
)

// `ai query --persist --compose inbox_tuning` (Inbox redesign spec, "Phone
// Tune over the hub", ask #1997): a Tune chat turn whose prompts Go builds
// from the database (inboxtune.Compose) — the Mac's panel and the hub send
// the owner's text only. Only a composed child takes the conversation's
// turn lock (chat_turns/<conversation>.lock, held until it exits), ignores
// SIGPIPE, runs the remember line in-process and titles an untitled chat;
// every other embedded surface's --persist turn is unchanged.

// aiFlagCompose names the chat whose prompts Go composes; only
// inboxtune.ContextType.
var aiFlagCompose string

// aiFlagExpectReply is a composed Retry's reply (--expect-reply): checked
// under the turn lock, a newer reply in the conversation refuses the turn
// (chat.ReasonStaleRetry), so a Retry never reruns old text over another
// device's newer turn. 0 = no check.
var aiFlagExpectReply int64

// newestTuneReply reads the conversation's newest reply for the
// --expect-reply check; tests swap it to fail the lookup.
var newestTuneReply = chatstore.NewestTuneReply

// composeLockWait is how long a composed turn waits for its conversation's
// turn lock before it answers conversation_busy: a probe holds the lock for
// microseconds. Tests set it through composeLockWaitEnv.
var composeLockWait = 2 * time.Second

// composeBusyMessage is the conversation_busy line's message.
const composeBusyMessage = "A reply is already running in this chat. Wait for it or stop it."

// checkQueryCompose validates --compose before stdin is read: the Tune
// chat only, a --persist turn whose text rides --prompt-stdin (a positional
// prompt carries no owner_text and would run as a Retry), its tools only on
// its own surface, and no folder to read.
func checkQueryCompose(cmd *cobra.Command) error {
	if aiFlagCompose == "" {
		if cmd.Flags().Changed("expect-reply") {
			return errors.New("--expect-reply needs --compose")
		}
		return nil
	}
	switch {
	case aiFlagCompose != inboxtune.ContextType:
		return fmt.Errorf("--compose takes only %s, got %q", inboxtune.ContextType, aiFlagCompose)
	case !aiFlagPersist:
		return errors.New("--compose needs --persist")
	case !aiFlagPromptStdin:
		return errors.New("--compose needs --prompt-stdin")
	case aiFlagTools != "" && (aiFlagTools != "chat" || aiFlagSurface != tools.SurfaceInboxTuning):
		return fmt.Errorf("--compose %s mounts only --tools chat --surface %s", inboxtune.ContextType, tools.SurfaceInboxTuning)
	case aiFlagContextType != "" && aiFlagContextType != inboxtune.ContextType:
		return fmt.Errorf("--compose %s needs --context-type %s, got %q", inboxtune.ContextType, inboxtune.ContextType, aiFlagContextType)
	case cmd.Flags().Changed("read-folder") || cmd.Flags().Changed("read-folder-ask") || cmd.Flags().Changed("read-folder-round"):
		return fmt.Errorf("--compose %s reads no folder: --read-folder, --read-folder-ask and --read-folder-round are refused", inboxtune.ContextType)
	}
	return nil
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

// beginCompose checks the conversation is a Tune chat, takes its turn lock
// (waiting at most composeLockWait), checks the turn id is new, and
// composes the turn's prompts from the database. It writes nothing (no lock
// file for any other chat); the caller's BeginEmbedded runs under the lock,
// which the returned turn holds until release.
func beginCompose(dbPath, text string) (*composedTurn, error) {
	database, err := db.Open(dbPath)
	if err != nil {
		return nil, fmt.Errorf("--compose: opening the database: %w", err)
	}
	defer func() { _ = database.Close() }()
	ctx := context.Background()
	folder, err := inboxtune.Folder(ctx, database, aiFlagConversation)
	if err != nil {
		return nil, composeNotFound(fmt.Errorf("--compose: %w", err))
	}
	// The tools read the folder they are bound to: it is the conversation's.
	if (aiFlagTools == "chat" || aiFlagContextID != "") && folder != aiFlagContextID {
		return nil, fmt.Errorf("--compose: --context-id %q is not the conversation's folder", aiFlagContextID)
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
		if _, gone := inboxtune.Folder(ctx, database, aiFlagConversation); errors.Is(gone, inboxtune.ErrNotATuneChat) {
			return nil, composeNotFound(fmt.Errorf("--compose: %w", gone))
		}
		return nil, &composeRefusal{chat.Event{Type: chat.EventError, TurnID: v2TurnID(), Code: chat.CodeInternal,
			Reason: chat.ReasonConversationBusy, Message: composeBusyMessage, Retryable: true}}
	}
	if err != nil {
		return nil, fmt.Errorf("--compose: taking the turn lock: %w", err)
	}
	turn, err := composeLocked(ctx, database, text)
	if err != nil {
		unlock()
		// The chat can be deleted while this child waited for the lock.
		return nil, composeNotFound(err)
	}
	turn.unlock = unlock
	return turn, nil
}

// composeLocked is beginCompose's work under the lock: the turn-id dedupe
// (a second child for one key waits on the first) and the prompts.
func composeLocked(ctx context.Context, database *db.DB, text string) (*composedTurn, error) {
	exists, err := chatstore.EmbeddedTurnExists(ctx, database, aiFlagConversation, aiFlagTurn)
	if err != nil {
		return nil, fmt.Errorf("--compose: %w", err)
	}
	if exists {
		return nil, &composeRefusal{chat.Event{Type: chat.EventError, TurnID: v2TurnID(), Code: chat.CodeInternal,
			Reason: chat.ReasonTurnExists, Message: "This turn is already in the conversation."}}
	}
	if aiFlagExpectReply != 0 {
		// One read: a chat deleted while this child waited is gone
		// (not_found), never stale; a reply written later than the expected
		// one, by either order, makes the Retry stale.
		newest, found, err := newestTuneReply(ctx, database, aiFlagConversation)
		if err == nil && !found {
			return nil, fmt.Errorf("--compose: %w", inboxtune.ErrNotATuneChat)
		}
		if err != nil || newest.ByOrder != aiFlagExpectReply || newest.MaxID != aiFlagExpectReply {
			if err != nil {
				stderrLogf("compose: conversation %d: looking up the newest reply: %s", aiFlagConversation, diagnostics.ErrorClass(err.Error()))
			}
			return nil, &composeRefusal{chat.Event{Type: chat.EventError, TurnID: v2TurnID(), Code: chat.CodeInternal,
				Reason: chat.ReasonStaleRetry, Message: "A newer reply is in this chat, so this Retry no longer applies."}}
		}
	}
	system, prompt, err := inboxtune.Compose(ctx, database, aiFlagConversation, aiFlagTurn, text,
		aiQueryOwnerText != nil, aiFlagTools == "chat", stderrLogf)
	if err != nil {
		return nil, fmt.Errorf("--compose: %w", err)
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

// composeNotFound turns a gone or non-Tune conversation, found anywhere
// before started (the pre-lock check, the reads under the lock,
// BeginEmbedded), into the not_found refusal; any other error is returned
// as it is.
func composeNotFound(err error) error {
	if errors.Is(err, inboxtune.ErrNotATuneChat) || errors.Is(err, chatstore.ErrConversationGone) {
		return &composeRefusal{chat.Event{Type: chat.EventError, TurnID: v2TurnID(), Code: chat.CodeInternal,
			Reason: chat.ReasonNotFound, Message: err.Error()}}
	}
	return err
}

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
