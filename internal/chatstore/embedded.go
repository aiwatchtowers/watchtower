package chatstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"watchtower/internal/chat"
	"watchtower/internal/db"
)

// EmbeddedTurn is one turn of an embedded chat (target, track, idea,
// meeting, tuning, the automation editor) saved by its own `ai query
// --events v2 --persist` process: the Go twin of the Desktop's
// DatabaseEmbeddedChatStore as EmbeddedChatEngine drives it. An embedded
// chat is a linear thread — no parent ids, no active leaf — except the two
// Watchman chats (db.ChatBranches), whose rows are linked into a tree like
// the main chat's in the start transaction (#3014 D1b). No lease, no
// artifacts. Apply and Finalize run on one goroutine.
type EmbeddedTurn struct {
	s         *Store
	conv      int64
	OwnerID   int64 // 0 = a hidden prompt wrote no owner row
	MessageID int64 // the reply's row
	turnID    string
	// TitleIfEmpty (a composed Tune turn, `ai query --compose`): every end
	// — complete, error or stopped — also titles an untitled conversation
	// from its first owner line, in the same transaction
	// (TuningChatSurface.setTitleIfEmpty's rule; the Mac panel titled after
	// every turn).
	TitleIfEmpty bool
	// Attachments are the files the turn sends (a Watchman goal chat only,
	// #3001): the owner's new files, linked to OwnerID in the start
	// transaction, or on a Retry the newest owner message's files.
	Attachments []chat.Attachment

	text      strings.Builder
	steps     []string // tool ids in start order: a step's seq is its place
	usage     *usage
	lastFlush time.Time
	done      bool
}

// BeginEmbedded is ChatMessageQueries.beginEmbeddedTurn: in one
// transaction, the owner row (nil ownerText: none) and the reply's empty
// `partial` row recording provider ("" = NULL). ErrConversationGone when the
// conversation does not exist, ErrNotEmbedded (nothing written) when it is a
// main chat, ErrConsoleNeedsCompose when it is a project console chat (its
// turns start through BeginOrchestratorTurn only).
func (s *Store) BeginEmbedded(ctx context.Context, conv int64, ownerText *string, turnID, provider string) (*EmbeddedTurn, error) {
	return s.beginEmbedded(ctx, conv, ownerText, turnID, provider, nil, nil)
}

// BeginEmbeddedWithFiles is BeginEmbedded for a Watchman goal chat turn that
// sends the owner's pending files (`ai query --attachment`, #3001): in the
// start transaction each id must be a pending file of conv
// (ErrAttachmentMissing otherwise, nothing written) and is linked to the
// owner row. Files need a new owner message (ErrInvalid on a Retry) and a
// chat that takes them (ErrNotAttachable). et.Attachments carries them.
func (s *Store) BeginEmbeddedWithFiles(ctx context.Context, conv int64, ownerText *string, turnID, provider string,
	attachmentIDs []int64) (*EmbeddedTurn, error) {
	return s.beginEmbedded(ctx, conv, ownerText, turnID, provider, nil, attachmentIDs)
}

// BeginOrchestratorTurn is BeginEmbedded for a project console chat (`ai
// query --compose orchestrator`): the owner row's turn key is recorded with
// the turn's access in the same transaction (spec 2026-12-09 §6.6). A Retry
// (nil ownerText) records a key of the turn it reruns instead, never with
// its own access: retryReply is the reply it retries (`--expect-reply`,
// checked to be the newest under the turn lock; 0 = not given), see
// copyRetriedTurnTx. A Retry with no keyed turn to anchor to records none,
// and its tools do not mount. A Watchman goal chat's turn is keyed too (its
// tools' write gate reads the key), but its Retry and regenerate record
// their own access (keyGoalRerunTx); BeginEmbedded still starts one with no
// key, whose session tools then only read.
func (s *Store) BeginOrchestratorTurn(ctx context.Context, conv int64, ownerText *string, turnID, provider string,
	access db.OrchestratorTurnAccess, retryReply int64) (*EmbeddedTurn, error) {
	return s.BeginOrchestratorTurnWithFiles(ctx, conv, ownerText, turnID, provider, access, retryReply, nil)
}

// BeginOrchestratorTurnWithFiles is BeginOrchestratorTurn for a keyed turn
// that sends the owner's pending files, under BeginEmbeddedWithFiles' rules
// (#3001, #3014): bound to the owner row; a Retry sends none of its own
// (ErrInvalid) and resends the files of the owner message whose turn it
// reruns; only a Watchman chat takes them (ErrNotAttachable).
func (s *Store) BeginOrchestratorTurnWithFiles(ctx context.Context, conv int64, ownerText *string, turnID, provider string,
	access db.OrchestratorTurnAccess, retryReply int64, attachmentIDs []int64) (*EmbeddedTurn, error) {
	return s.beginEmbedded(ctx, conv, ownerText, turnID, provider, &consoleTurn{access: access, retryReply: retryReply}, attachmentIDs)
}

// consoleTurn is a console chat turn's key material: the access of a new
// owner turn, or the reply a Retry reruns.
type consoleTurn struct {
	access     db.OrchestratorTurnAccess
	retryReply int64
}

// orchestratorTurnTime is a console turn key's created_at
// (WithOrchestratorTurnTime), else the Store's clock.
func (s *Store) orchestratorTurnTime() time.Time {
	if !s.turnAt.IsZero() {
		return s.turnAt
	}
	return s.now()
}

// ErrConsoleNeedsCompose refuses a turn written into a project console chat
// other than through BeginOrchestratorTurn: an owner row with no turn key
// would be replayed as the owner's words.
var ErrConsoleNeedsCompose = errors.New("a project console chat's turns start only through `ai query --compose orchestrator`")

// ErrNotAttachable refuses files for a turn of a chat that takes none: only
// a Watchman chat's turns send files (TakesFiles; #3001, #3014).
var ErrNotAttachable = errors.New("this chat takes no files")

// ErrNotConsole refuses BeginOrchestratorTurn on a chat other than a
// project console or a Watchman goal chat.
var ErrNotConsole = errors.New("not a project console chat")

func (s *Store) beginEmbedded(ctx context.Context, conv int64, ownerText *string, turnID, provider string,
	ct *consoleTurn, attachmentIDs []int64) (*EmbeddedTurn, error) {
	now := seconds(s.now())
	et := &EmbeddedTurn{s: s, conv: conv, turnID: turnID}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("starting embedded chat turn: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	// An embedded chat only: a main chat's rows are the chat engine's, and
	// a turn written here would race its per-conversation turn lock.
	if err := requireEmbeddedTx(tx, conv); err != nil {
		return nil, err
	}
	contextType, err := contextTypeTx(tx, conv)
	if err != nil {
		return nil, err
	}
	console, goal := contextType == db.OrchestratorContextType, contextType == db.WatchmanGoalContextType
	takesFiles := TakesFiles(contextType)
	if len(attachmentIDs) > 0 && !takesFiles {
		return nil, ErrNotAttachable
	}
	if len(attachmentIDs) > 0 && ownerText == nil {
		return nil, fmt.Errorf("%w: a Retry sends no new files", ErrInvalid)
	}
	// A repeated id is one file: sent once and bound once, so a replay, a
	// Retry and a regenerate send what this turn sent. An edit's new ids
	// never equal its inherited rows (a new id is a pending row, an
	// inherited one is linked).
	attachmentIDs = UniqueIDs(attachmentIDs)
	files, err := pendingAttachmentsTx(tx, conv, attachmentIDs)
	if err != nil {
		return nil, err
	}
	switch {
	case console && ct == nil:
		return nil, ErrConsoleNeedsCompose
	case ct != nil && !console && !goal:
		return nil, ErrNotConsole
	}
	form := s.form
	if err := form.check(contextType, ownerText); err != nil {
		return nil, err
	}
	if s.checkinKey != "" && (!goal || ownerText != nil || len(attachmentIDs) > 0 || form != (TurnForm{})) {
		return nil, fmt.Errorf("%w: a check-in is a Watchman goal chat's turn with no text, files or form", ErrInvalid)
	}
	// The branch the compose read must still hold the leaf (#3014 D3b): a
	// note under the leaf keeps it, another branch picked does not.
	if s.anchor.Row != 0 && db.ChatBranches(contextType) {
		under, err := db.ChatLeafUnderTx(ctx, tx, conv, s.anchor)
		if err != nil {
			return nil, err
		}
		if !under {
			return nil, ErrBranchMoved
		}
	}
	// An edit's or a regenerate's message is checked again under the write
	// lock, by the compose's rule (formTargetTx). The row the compose
	// replayed from must not have changed meanwhile (D3b): retention that
	// deleted the edited message's parent would make the edit a root whose
	// prompt still held the deleted history.
	var target formTarget
	if form != (TurnForm{}) {
		if target, err = formTargetTx(ctx, tx, conv, form, console); err != nil {
			return nil, err
		}
		if s.formFrom != 0 && s.formFrom != target.from {
			return nil, ErrBranchMoved
		}
	}
	// replyParent is the reply's parent in a Watchman chat's tree: the
	// turn's owner row, a Retry's rerun owner; nil = the leaf.
	var replyParent *int64
	switch {
	case s.checkinKey != "":
		trigger, err := checkinTriggerQ(ctx, tx, conv, s.checkinKey, turnID)
		if err != nil {
			return nil, err
		}
		if trigger == 0 {
			if trigger, err = insertCheckinTriggerTx(tx, conv, s.checkinKey, turnID, now); err != nil {
				return nil, err
			}
			et.OwnerID = trigger
		}
		// A keyed check-in records its key with its access (the daemon's
		// `watchman` origin) once, at the slot's first run: a rerun reuses
		// the trigger's turn id, whose key the first run recorded.
		if ct != nil {
			if err := keyCheckinTurnTx(tx, conv, turnID, trigger, ct.access, s.orchestratorTurnTime()); err != nil {
				return nil, err
			}
		}
		replyParent = &trigger
	case ownerText != nil:
		if err := s.writeOwnerRowTx(tx, et, *ownerText, newTurn{form: form, target: target, ct: ct, console: console, now: now},
			attachmentIDs, files); err != nil {
			return nil, err
		}
	case goal || console:
		if replyParent, err = s.rerunOwnerTx(ctx, tx, et, newTurn{form: form, target: target, ct: ct, console: console, goal: goal}); err != nil {
			return nil, err
		}
	}
	var swept []string
	if takesFiles {
		// After the link: the files this turn binds are no longer pending.
		if swept, err = sweepStalePendingTx(tx, conv, now-stalePendingAge.Seconds()); err != nil {
			return nil, err
		}
	}
	res, err := tx.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id, status, provider)
		VALUES (?, 'assistant', '', ?, ?, 'partial', ?)`, conv, now, turnID, sql.NullString{String: provider, Valid: provider != ""})
	if err != nil {
		return nil, fmt.Errorf("inserting the reply: %w", err)
	}
	if et.MessageID, err = res.LastInsertId(); err != nil {
		return nil, err
	}
	if replyParent == nil && et.OwnerID != 0 {
		replyParent = &et.OwnerID
	}
	if err := db.LinkChatRowTx(tx, conv, et.MessageID, replyParent); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("starting embedded chat turn: %w", err)
	}
	RemoveUnreferenced(swept)
	if takesFiles {
		removeOrphanConversationDirs(ctx, s.db, filesRoot(ctx, s.db))
	}
	return et, nil
}

// newTurn is what beginEmbedded settled before its writes: the turn's form
// and its checked target, the console turn and the chat's kind.
type newTurn struct {
	form          TurnForm
	target        formTarget
	ct            *consoleTurn
	console, goal bool
	now           float64
}

// writeOwnerRowTx writes a turn's owner row (text, its files) into et.
func (s *Store) writeOwnerRowTx(tx *sql.Tx, et *EmbeddedTurn, ownerText string, t newTurn,
	attachmentIDs []int64, files []chat.Attachment) error {
	conv, turnID, now, form, target, ct := et.conv, et.turnID, t.now, t.form, t.target, t.ct
	res, err := tx.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id) VALUES (?, 'user', ?, ?, ?)`,
		conv, ownerText, now, turnID)
	if err != nil {
		return fmt.Errorf("inserting the owner message: %w", err)
	}
	if et.OwnerID, err = res.LastInsertId(); err != nil {
		return err
	}
	// A Watchman chat's owner row hangs under the leaf (#3014 D1b); an
	// edit's under the edited message's parent, its sibling (D4b).
	var ownerParent *int64
	if form.EditOf != 0 {
		ownerParent = &target.parent
	}
	if err := db.LinkChatRowTx(tx, conv, et.OwnerID, ownerParent); err != nil {
		return err
	}
	if err := linkAttachmentsTx(tx, attachmentIDs, et.OwnerID); err != nil {
		return err
	}
	et.Attachments = files
	if form.EditOf != 0 {
		// The edited message's files are sent again: the new owner row
		// gets rows of its own naming the same stored files (the
		// originals stay linked to the edited message), so its replay,
		// a Retry and a regenerate send them too. This send keeps the
		// precheck's order (precheckQueryFiles): the edited message's
		// files, then the new ones in request order. A later replay
		// reads the rows by id, the new files first (their pending
		// rows are older than the copies).
		resent, err := messageAttachmentsTx(tx, form.EditOf)
		if err != nil {
			return err
		}
		if err := inheritAttachmentsTx(tx, conv, form.EditOf, et.OwnerID, now); err != nil {
			return err
		}
		et.Attachments = append(resent, files...)
		if strings.TrimSpace(ownerText) == "" && len(et.Attachments) == 0 {
			return ErrEditEmpty
		}
	}
	// A keyed turn records its key with its access: the console's, and a
	// Watchman goal chat's (spec 2026-12-13-watchman-chat-session-control
	// §4), whose session tools read it the same way.
	if ct != nil {
		if err := db.InsertOrchestratorTurnTx(tx, turnID, conv, et.OwnerID, ct.access, s.orchestratorTurnTime()); err != nil {
			return err
		}
	}
	return nil
}

// rerunOwnerTx is a Retry's or a regenerate's rerun owner: its files go into
// et, and the reply's parent it answers (nil = the leaf).
func (s *Store) rerunOwnerTx(ctx context.Context, tx *sql.Tx, et *EmbeddedTurn, t newTurn) (*int64, error) {
	conv, turnID, form, target, console, goal, ct := et.conv, et.turnID, t.form, t.target, t.console, t.goal, t.ct
	var replyParent *int64
	var err error
	// A Retry resends the files of the owner message it reruns: the
	// goal chat's newest reply's owner, the console turn's own; a
	// regenerate the owner of the reply it replaces. Its reply hangs
	// under that owner, a sibling of the reply it reruns.
	var owner int64
	switch {
	case form.RegenerateOf != 0:
		owner = target.owner
		switch {
		case console:
			err = copyRegeneratedTurnTx(tx, conv, turnID, form.RegenerateOf, s.orchestratorTurnTime())
		case ct != nil:
			err = keyGoalRerunTx(tx, conv, turnID, owner, ct.access, s.orchestratorTurnTime())
		}
	case goal:
		owner, err = goalRetryOwnerTx(ctx, tx, conv)
		if err == nil && ct != nil {
			// A keyed goal chat Retry runs with its own access; its files
			// and its place in the tree stay goalRetryOwnerTx's.
			err = keyGoalRerunTx(tx, conv, turnID, owner, ct.access, s.orchestratorTurnTime())
		}
	default:
		owner, err = copyRetriedTurnTx(tx, conv, turnID, ct.retryReply, s.orchestratorTurnTime())
	}
	if err != nil {
		return nil, err
	}
	if owner != 0 {
		replyParent = &owner
	}
	if form.RegenerateOf != 0 {
		// The replaced reply's own parent: its owner, or in a chat an
		// older binary wrote, the reply a Retry's reply was chained
		// under (00241), so the two replies stay siblings.
		replyParent = &target.parent
	}
	if et.Attachments, err = ownerAttachmentsTx(tx, owner); err != nil {
		return nil, err
	}
	// The reply it reruns: a regenerate's, a Retry's expected one. The
	// check-in it reruns is that reply's owner, not the owner resolved
	// here: an ordinary send that committed since the Retry's compose
	// makes the newest reply's owner that send's message (#3048 §3).
	reply, trigger := form.RegenerateOf, owner
	if reply == 0 {
		reply = s.expectReply
		if reply != 0 && goal {
			if trigger, err = replyOwnerQ(ctx, tx, conv, reply); err != nil {
				return nil, err
			}
		}
	}
	if trigger != owner {
		named, err := checkinKeyOfQ(ctx, tx, conv, trigger)
		if err != nil {
			return nil, err
		}
		if named != "" {
			return nil, ErrCheckinStale
		}
	}
	key, err := checkinKeyOfQ(ctx, tx, conv, owner)
	if err != nil {
		return nil, err
	}
	if key != "" {
		// An owner's rerun of a check-in's reply never hides a newer row
		// (#3048 §3); the compose checked it too, under the turn lock.
		if err := checkinRerunStaleQ(ctx, tx, conv, owner, reply); err != nil {
			return nil, err
		}
	}
	if s.retryWithoutText {
		// Refused before the commit, so the copied console turn row
		// rolls back. A check-in's rerun has no owner words to lose: its
		// text is the trigger's.
		if key == "" {
			if err := retryWithoutTextTx(tx, owner, len(et.Attachments)); err != nil {
				return nil, err
			}
		}
	}
	return replyParent, nil
}

// removeOrphanConversationDirs removes every <root>/conversations/<id>
// folder whose chat is gone: a file saved while its chat was being deleted
// (the Mac's tray, a hub upload) lands after chatDelete removed the
// folder, and a Watchman chat cleared with its target (watchmangoal.ClearTx,
// in a package that cannot reach the files root) leaves its folder behind.
// Run after a Watchman turn's sweep committed; that is the only sweep.
// Only a folder named by a plain id no greater than the highest id ever
// given (sqlite_sequence; AUTOINCREMENT never reuses one) and with no row
// goes; any other name, a link (never followed) or a file stays. Best
// effort: a failure is logged, the turn goes on.
func removeOrphanConversationDirs(ctx context.Context, d *db.DB, root string) {
	if root == "" {
		return
	}
	entries, err := os.ReadDir(filepath.Join(root, "conversations"))
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Printf("chatstore: listing chat file folders (%T)", err)
		}
		return
	}
	var top int64
	if err := d.QueryRowContext(ctx, `SELECT COALESCE((SELECT seq FROM sqlite_sequence WHERE name = 'chat_conversations'), 0)`).
		Scan(&top); err != nil {
		log.Printf("chatstore: reading the chat id sequence (%T)", err)
		return
	}
	for _, e := range entries {
		id, err := strconv.ParseInt(e.Name(), 10, 64)
		if !e.IsDir() || err != nil || id <= 0 || id > top || strconv.FormatInt(id, 10) != e.Name() {
			continue
		}
		var live bool
		if err := d.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM chat_conversations WHERE id = ?)`, id).Scan(&live); err != nil {
			log.Printf("chatstore: reading chat %d for its folder (%T)", id, err)
			return
		}
		if live {
			continue
		}
		if err := RemoveConversationFiles(root, id); err != nil {
			log.Printf("chatstore: a gone chat's file folder stayed on disk (%T)", err)
		}
	}
}

// stalePendingAge is how long a file attached and never sent stays
// pending in a Watchman chat: a Mac tray is memory only, so an app quit
// (or an abandoned phone draft) leaves its rows behind.
const stalePendingAge = 7 * 24 * time.Hour

// sweepStalePendingTx deletes conv's pending files attached before cutoff
// and answers the paths no row points at any more: the caller removes them
// after its commit (a crash in between leaves the file until the chat is
// deleted, RemoveConversationFiles).
func sweepStalePendingTx(tx *sql.Tx, conv int64, cutoff float64) ([]string, error) {
	const stale = `conversation_id = ? AND message_id IS NULL AND created_at < ?`
	rows, err := tx.Query(`SELECT path FROM chat_attachments WHERE `+stale, conv, cutoff)
	if err != nil {
		return nil, fmt.Errorf("sweeping stale chat attachments: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var paths []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, fmt.Errorf("sweeping stale chat attachments: %w", err)
		}
		paths = append(paths, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("sweeping stale chat attachments: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("sweeping stale chat attachments: %w", err)
	}
	if len(paths) == 0 {
		return nil, nil
	}
	if _, err := tx.Exec(`DELETE FROM chat_attachments WHERE `+stale, conv, cutoff); err != nil {
		return nil, fmt.Errorf("sweeping stale chat attachments: %w", err)
	}
	var orphans []string
	for _, p := range paths {
		var n int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM chat_attachments WHERE path = ?`, p).Scan(&n); err != nil {
			return nil, fmt.Errorf("sweeping stale chat attachments: %w", err)
		}
		if n == 0 && !slices.Contains(orphans, p) {
			orphans = append(orphans, p)
		}
	}
	return orphans, nil
}

// RemoveUnreferenced removes attachment files whose last row a committed
// transaction deleted (a Watchman turn's stale sweep, a console Clear —
// orchestrator.CommandDeps.FilesGone); a failure leaves the file to the
// chat's delete and is only logged, by class (never the path).
func RemoveUnreferenced(paths []string) {
	for _, p := range paths {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			log.Printf("chatstore: a chat attachment no row names stayed on disk (%T)", err)
		}
	}
}

// contextTypeTx is conv's context_type ("" for a main chat).
func contextTypeTx(tx *sql.Tx, conv int64) (string, error) {
	var contextType sql.NullString
	if err := tx.QueryRow(`SELECT context_type FROM chat_conversations WHERE id = ?`, conv).Scan(&contextType); err != nil {
		return "", fmt.Errorf("reading chat conversation %d: %w", conv, err)
	}
	return contextType.String, nil
}

// retryWithoutTextTx checks a Retry that sends no text (WithRetryWithoutText)
// against the owner message it reruns: only a message of files only may be
// rerun so. A message with text would lose its words (ErrRetryTextMissing);
// one with neither text nor files has nothing to send (ErrNothingToResend).
// It asks only whether the text is blank, never reads it.
func retryWithoutTextTx(tx *sql.Tx, owner int64, files int) error {
	blank := true
	if owner != 0 {
		err := tx.QueryRow(`SELECT TRIM(text, ' '||char(9, 10, 13)) = '' FROM chat_messages WHERE id = ?`, owner).Scan(&blank)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("reading the rerun owner message: %w", err)
		}
	}
	switch {
	case !blank:
		return ErrRetryTextMissing
	case files == 0:
		return ErrNothingToResend
	}
	return nil
}

// ErrCheckinDone refuses a check-in of a slot that has its reply: a
// complete reply under its trigger row with the trigger's turn id (an
// owner's Regenerate of it, under another turn id, does not finish the slot).
var ErrCheckinDone = errors.New("this check-in already has its reply")

// ErrCheckinTurn refuses a rerun of a check-in under another turn id than its
// trigger row's: the slot's reply is found by that id.
var ErrCheckinTurn = errors.New("a check-in's rerun keeps its slot's turn id")

// ErrCheckinStale refuses a rerun of a check-in once the chat went on past it
// (#3048 §3): its active leaf is neither the trigger nor one of the trigger's
// unfinished replies, so a reply under the trigger would hide the owner's
// newer turns. The daemon skips the slot.
var ErrCheckinStale = errors.New("the chat went on past this check-in")

// CheckinTrigger is the trigger row of the check-in keyed key in goal chat
// conv, 0 when none was written yet: ErrCheckinDone when the slot has its
// reply, ErrCheckinTurn when the trigger's turn id is not turnID,
// ErrCheckinStale when the chat went on past the trigger. A composed
// check-in reads it under the turn lock; the start reads it again in its
// transaction. It reads ids, roles and statuses only.
func CheckinTrigger(ctx context.Context, d *db.DB, conv int64, key, turnID string) (int64, error) {
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return 0, fmt.Errorf("reading the check-in's trigger: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	return checkinTriggerQ(ctx, tx, conv, key, turnID)
}

func checkinTriggerQ(ctx context.Context, q db.Querier, conv int64, key, turnID string) (int64, error) {
	var trigger int64
	var turn string
	err := q.QueryRowContext(ctx, `SELECT id, turn_id FROM chat_messages WHERE conversation_id = ? AND client_key = ?`, conv, key).
		Scan(&trigger, &turn)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("reading the check-in's trigger: %w", err)
	}
	var done bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM chat_messages WHERE conversation_id = ? AND parent_id = ?
		AND role = 'assistant' AND status = 'complete' AND turn_id = ?)`, conv, trigger, turn).Scan(&done); err != nil {
		return 0, fmt.Errorf("reading the check-in's reply: %w", err)
	}
	switch {
	case done:
		return 0, ErrCheckinDone
	case turn != turnID:
		return 0, fmt.Errorf("%w (%s)", ErrCheckinTurn, turn)
	}
	rows, err := pathRowsTx(ctx, q, conv, 0, math.MaxInt64)
	if err != nil {
		return 0, err
	}
	if !checkinAtLeaf(rows, trigger) {
		return 0, ErrCheckinStale
	}
	return trigger, nil
}

// checkinAtLeaf says whether the active path (rows, pathRowsTx's order from
// the leaf) still ends at trigger or at one of its unfinished replies: any
// other row past them, a Watchman note (a decision line, goal reached)
// included, is something a rerun would hide (#3048 §3).
func checkinAtLeaf(rows []pathRow, trigger int64) bool {
	switch {
	case len(rows) == 0:
		return false
	case rows[0].id == trigger:
		return true
	}
	return len(rows) >= 2 && rows[1].id == trigger && isReply(rows[0]) && rows[0].status != "complete"
}

// checkinRerunAtLeaf is checkinAtLeaf for an owner's Retry or Regenerate of
// a check-in's reply (#3048 §3): the path ends at trigger or at a reply
// under it, done or not, and that reply is reply when one is named (a
// Regenerate's, a Retry's --expect-reply); any later row, a note included,
// refuses.
func checkinRerunAtLeaf(rows []pathRow, trigger, reply int64) bool {
	switch {
	case len(rows) == 0:
		return false
	case rows[0].id == trigger:
		return true
	}
	return len(rows) >= 2 && rows[1].id == trigger && isReply(rows[0]) && (reply == 0 || rows[0].id == reply)
}

// isReply: r is a turn's reply, not a Watchman note (a note is an
// assistant row too).
func isReply(r pathRow) bool { return r.role == "assistant" && !r.note }

// CheckinRerunStale is ErrCheckinStale when an owner's rerun of check-in
// trigger's reply (reply, 0 = any) in conv would hide a newer row, nil when
// the chat still ends there. The compose checks it under the turn lock; the
// start checks it again in its transaction.
func CheckinRerunStale(ctx context.Context, d *db.DB, conv, trigger, reply int64) error {
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return fmt.Errorf("reading the check-in's branch: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	return checkinRerunStaleQ(ctx, tx, conv, trigger, reply)
}

func checkinRerunStaleQ(ctx context.Context, q db.Querier, conv, trigger, reply int64) error {
	rows, err := pathRowsTx(ctx, q, conv, 0, math.MaxInt64)
	if err != nil {
		return err
	}
	if !checkinRerunAtLeaf(rows, trigger, reply) {
		return ErrCheckinStale
	}
	return nil
}

// CheckinKeyOf is message id's check-in trigger key in conversation conv,
// "" when it is no check-in's trigger: a Retry or a Regenerate whose rerun
// owner is a trigger reruns that check-in (#3048 §3).
func CheckinKeyOf(ctx context.Context, d *db.DB, conv, id int64) (string, error) {
	return checkinKeyOfQ(ctx, d, conv, id)
}

func checkinKeyOfQ(ctx context.Context, q db.Querier, conv, id int64) (string, error) {
	var key string
	err := q.QueryRowContext(ctx, `SELECT COALESCE(client_key, '') FROM chat_messages WHERE conversation_id = ? AND id = ? AND role = 'user'`,
		conv, id).Scan(&key)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("reading message %d's key: %w", id, err)
	}
	if !strings.HasPrefix(key, db.CheckinTriggerKeyPrefix) {
		return "", nil
	}
	return key, nil
}

// insertCheckinTriggerTx writes a check-in's trigger row under the leaf.
func insertCheckinTriggerTx(tx *sql.Tx, conv int64, key, turnID string, now float64) (int64, error) {
	res, err := tx.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id, client_key) VALUES (?, 'user', ?, ?, ?, ?)`,
		conv, db.CheckinTriggerText, now, turnID, key)
	if err != nil {
		return 0, fmt.Errorf("inserting the check-in's trigger: %w", err)
	}
	trigger, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	return trigger, db.LinkChatRowTx(tx, conv, trigger, nil)
}

// goalRetryOwnerTx is the owner message a goal chat's Retry reruns: the
// owner the newest reply answers (the nearest owner message before it on its
// path), so a Retry of a regenerated reply stays under that reply's owner
// even when another branch has a newer owner message (#3014 D4b). A chat
// with no reply falls back to its newest owner message. A newest reply with
// no owner row above it on its path (none after a normal send; a migrated
// chat that starts with a reply) answers 0: the Retry's reply then hangs
// under the leaf and resends no files. A newest reply the provider's quota
// stopped (quota_exhausted) is never replayed: ErrQuotaStopped, before the
// start writes a row (a regenerate's rule, formTargetTx; the main chat's,
// prepareRegenerateTx).
func goalRetryOwnerTx(ctx context.Context, tx *sql.Tx, conv int64) (int64, error) {
	var reply int64
	var code string
	err := tx.QueryRowContext(ctx, `SELECT m.id, COALESCE(m.error_code, '') FROM chat_messages m
		WHERE m.conversation_id = ? AND m.role = 'assistant' AND `+db.NotWatchmanNoteSQL+`
		ORDER BY m.id DESC LIMIT 1`, conv).Scan(&reply, &code)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("reading the newest reply: %w", err)
	}
	if reply == 0 {
		return newestOwnerTx(tx, conv)
	}
	if code == codeQuotaExhausted {
		return 0, ErrQuotaStopped
	}
	rows, err := pathRowsTx(ctx, tx, conv, reply, reply)
	if err != nil {
		return 0, err
	}
	return ownerAbove(rows), nil
}

// TurnForm is how a Watchman chat turn joins the chat's tree (#3014 D4b).
// The zero form is a send or a Retry. EditOf is the owner message an edit
// replaces: the new owner row is its sibling. RegenerateOf is the reply a
// regenerate replaces: the new reply is its sibling, under the same owner.
type TurnForm struct{ EditOf, RegenerateOf int64 }

// check refuses a form the turn cannot take (ErrInvalid): a form in a chat
// with no tree, both forms at once, an edit with no text or a regenerate
// with text.
func (f TurnForm) check(contextType string, ownerText *string) error {
	switch {
	case f == TurnForm{}:
		return nil
	case !db.ChatBranches(contextType):
		return fmt.Errorf("%w: only a Watchman chat edits or regenerates its messages", ErrInvalid)
	case f.EditOf != 0 && f.RegenerateOf != 0:
		return fmt.Errorf("%w: a turn is an edit or a regenerate, not both", ErrInvalid)
	case f.EditOf < 0 || f.RegenerateOf < 0:
		return fmt.Errorf("%w: no such message", ErrInvalid)
	case f.EditOf != 0 && ownerText == nil:
		return fmt.Errorf("%w: an edit sends the owner's new text", ErrInvalid)
	case f.RegenerateOf != 0 && ownerText != nil:
		return fmt.Errorf("%w: a regenerate sends no owner text", ErrInvalid)
	}
	return nil
}

// pathRow is a row of a Watchman chat's path: its id, role, status, whether
// it is a Watchman note (db.NotWatchmanNoteSQL), whether that note is a
// check-in's trigger (db.CheckinTriggerKeyPrefix) and its error code. No text.
type pathRow struct {
	id        int64
	role      string
	status    string
	note      bool
	checkin   bool
	errorCode string
}

// pathRowsTx is conversation conv's path to from (0 = its effective leaf;
// db.ChatPathTx, the one path rule) cut at upTo: its rows with ids up to
// upTo, newest first, so a row's effective parent is the row after it.
func pathRowsTx(ctx context.Context, tx db.Querier, conv, from, upTo int64) ([]pathRow, error) {
	path, err := db.ChatPathTx(ctx, tx, conv, from)
	if err != nil || path.End == 0 {
		return nil, err
	}
	on, args := path.OnPathSQL()
	//nolint:gosec // G202: NotWatchmanNoteSQL and OnPathSQL's condition are constant fragments; every value is a bound arg.
	rows, err := tx.QueryContext(ctx, `SELECT m.id, m.role, COALESCE(m.status, ''), NOT `+db.NotWatchmanNoteSQL+`,
		COALESCE(substr(m.client_key, 1, ?), '') = ?, COALESCE(m.error_code, '') FROM chat_messages m
		WHERE m.conversation_id = ? AND `+on+` AND m.id <= ? ORDER BY m.id DESC`,
		append(append([]any{len(db.CheckinTriggerKeyPrefix), db.CheckinTriggerKeyPrefix, conv}, args...), upTo)...)
	if err != nil {
		return nil, fmt.Errorf("reading the path of chat %d: %w", conv, err)
	}
	defer rows.Close()
	var out []pathRow
	for rows.Next() {
		var r pathRow
		if err := rows.Scan(&r.id, &r.role, &r.status, &r.note, &r.checkin, &r.errorCode); err != nil {
			return nil, fmt.Errorf("reading the path of chat %d: %w", conv, err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ReplyOwner is the owner message reply answers: the nearest owner row
// (role 'user', no Watchman note) above it on its own path, whichever
// branch shows; 0 when none is (its owner gone, a reply at the root). A
// regenerate's resend reads it, since a regenerate writes no owner row and
// its reply may sit under an older reply (a legacy Retry, #3014).
func ReplyOwner(ctx context.Context, d *db.DB, conv, reply int64) (int64, error) {
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return 0, fmt.Errorf("reading a reply's owner: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	return replyOwnerQ(ctx, tx, conv, reply)
}

func replyOwnerQ(ctx context.Context, q db.Querier, conv, reply int64) (int64, error) {
	rows, err := pathRowsTx(ctx, q, conv, reply, reply)
	if err != nil || len(rows) == 0 || rows[0].id != reply {
		return 0, err
	}
	return ownerAbove(rows), nil
}

// ownerAbove is the nearest owner message (role 'user', no note) above the
// first of rows (pathRowsTx's order); 0 when there is none. A check-in's
// trigger counts as one (#3048 §3): a Retry or a Regenerate of a check-in's
// reply reruns that check-in.
func ownerAbove(rows []pathRow) int64 {
	for _, r := range rows[min(1, len(rows)):] {
		if r.role == "user" && (!r.note || r.checkin) {
			return r.id
		}
	}
	return 0
}

// UniqueIDs is ids without repeats, in first-seen order: a turn sends a
// file named twice once (embedded turns and the CLI precheck alike).
func UniqueIDs(ids []int64) []int64 {
	seen := make(map[int64]bool, len(ids))
	out := make([]int64, 0, len(ids))
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

// formTarget is where an edit's or a regenerate's new row goes: parent is
// the replaced message's effective parent (0 = a root), the new row's
// parent; owner is the owner message a regenerate's replaced reply answers;
// from is the row the compose's replay walks from (an edit: parent, or
// db.ChatPathNone for a root; a regenerate: owner).
type formTarget struct{ parent, owner, from int64 }

// formTargetTx checks form's message against conversation conv's active
// path and answers where the turn's new row goes (formTarget). A message off
// the active path, of the wrong role, a Watchman note, or (a regenerate) a
// reply with no owner above it — in the console, also one whose turn key does
// not name that owner — is ErrNotOnBranch; a regenerate of a reply the
// provider's quota stopped is ErrQuotaStopped. The compose (FormStart) and the
// start, under the write lock, both run it.
func formTargetTx(ctx context.Context, tx *sql.Tx, conv int64, form TurnForm, console bool) (formTarget, error) {
	var none formTarget
	target, role := form.EditOf, "user"
	if form.RegenerateOf != 0 {
		target, role = form.RegenerateOf, "assistant"
	}
	rows, err := pathRowsTx(ctx, tx, conv, 0, target)
	if err != nil {
		return none, err
	}
	if len(rows) == 0 || rows[0].id != target || rows[0].role != role || rows[0].note {
		return none, ErrNotOnBranch
	}
	if form.RegenerateOf != 0 && rows[0].errorCode == codeQuotaExhausted {
		return none, ErrQuotaStopped
	}
	var t formTarget
	if len(rows) > 1 {
		t.parent = rows[1].id
	}
	if form.EditOf != 0 {
		t.from = t.parent
		if t.from == 0 {
			t.from = db.ChatPathNone
		}
		return t, nil
	}
	if t.owner = ownerAbove(rows); t.owner == 0 {
		return none, ErrNoOwner
	}
	t.from = t.owner
	if console {
		rec, named, found, err := retriedConsoleTurnTx(tx, conv, target)
		if errors.Is(err, ErrNothingToResend) || err == nil && (!found || !named || rec.OwnerMessageID != t.owner) {
			return none, ErrNotOnBranch
		}
		if err != nil {
			return none, err
		}
	}
	return t, nil
}

// inheritAttachmentsTx gives an edit's owner row (to) rows of its own for
// the edited message's (from) files: the same stored files (path, sha256),
// so nothing is copied on disk and the originals stay linked to the edited
// message. A file's removal already counts every row naming its path
// (sweepStalePendingTx, the console Clear), so it stays while either row
// does.
func inheritAttachmentsTx(tx *sql.Tx, conv, from, to int64, now float64) error {
	if _, err := tx.Exec(`INSERT INTO chat_attachments (conversation_id, message_id, name, mime, size, path, sha256, created_at)
		SELECT conversation_id, ?, name, mime, size, path, sha256, ? FROM chat_attachments
		WHERE message_id = ? AND conversation_id = ? ORDER BY id`, to, now, from, conv); err != nil {
		return fmt.Errorf("linking the edited message's files: %w", err)
	}
	return nil
}

// copyRegeneratedTurnTx records a console regenerate's turn key: the
// replaced reply's turn's, with its owner message and access, as a Retry
// that names its reply records it (copyRetriedTurnTx). formTargetTx checked
// that turn names the reply's owner.
func copyRegeneratedTurnTx(tx *sql.Tx, conv int64, turnID string, reply int64, at time.Time) error {
	rec, _, _, err := retriedConsoleTurnTx(tx, conv, reply)
	if err != nil {
		return err
	}
	return db.InsertOrchestratorTurnTx(tx, turnID, conv, rec.OwnerMessageID, rec.Access, at)
}

// keyGoalRerunTx records a keyed goal chat Retry's or regenerate's turn
// key: the owner message it reruns, with the access of the turn that asks
// for the rerun (its origin, the pairing's grants, its send time; spec
// 2026-12-13-watchman-chat-session-control §4), never the access of the
// turn it reruns: the phone regenerating a Mac reply runs as the phone. A
// rerun with no owner message (0) records none and its session tools only
// read.
func keyGoalRerunTx(tx *sql.Tx, conv int64, turnID string, owner int64, access db.OrchestratorTurnAccess, at time.Time) error {
	if owner == 0 || turnID == "" {
		return nil
	}
	return db.InsertOrchestratorTurnTx(tx, turnID, conv, owner, access, at)
}

// keyCheckinTurnTx records a Watchman check-in turn's key (#3048 §6) under
// its trigger row unless the slot's first run already did: the slot's
// reruns share the trigger's turn id.
func keyCheckinTurnTx(tx *sql.Tx, conv int64, turnID string, trigger int64, access db.OrchestratorTurnAccess,
	at time.Time) error {
	_, found, err := db.OrchestratorTurn(tx, conv, turnID)
	if err != nil || found {
		return err
	}
	return db.InsertOrchestratorTurnTx(tx, turnID, conv, trigger, access, at)
}

// FormStart is what an edit's or a regenerate's compose reads, before its
// start (#3014 D4b): from is the row its replay walks from (an edit: the
// edited message's parent, db.ChatPathNone for a root; a regenerate: the
// replaced reply's owner) and anchor is the edited or replaced message's own
// path anchor, so the start refuses (ErrBranchMoved) when that message left
// the active path in between; the start gets from back (WithTurnForm) and
// refuses when it changed. ErrNotOnBranch when the message is not one the
// form may replace (formTargetTx); ErrEditEmpty for an edit with no text
// (ownerText blank) and no files, new (newFiles) or the edited message's;
// ErrInvalid for a form the turn cannot take; ErrConversationGone for a gone
// chat.
func FormStart(ctx context.Context, d *db.DB, conv int64, form TurnForm, ownerText *string, newFiles int) (from int64, anchor db.ChatAnchor, err error) {
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return 0, anchor, fmt.Errorf("reading the replaced message: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	contextType, err := contextTypeTx(tx, conv)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, anchor, ErrConversationGone
	}
	if err != nil {
		return 0, anchor, err
	}
	if err := form.check(contextType, ownerText); err != nil {
		return 0, anchor, err
	}
	target, err := formTargetTx(ctx, tx, conv, form, contextType == db.OrchestratorContextType)
	if err != nil {
		return 0, anchor, err
	}
	if form.EditOf != 0 && strings.TrimSpace(*ownerText) == "" && newFiles == 0 {
		kept, err := messageAttachmentsTx(tx, form.EditOf)
		if err != nil {
			return 0, anchor, err
		}
		if len(kept) == 0 {
			return 0, anchor, ErrEditEmpty
		}
	}
	path, err := db.ChatPathTx(ctx, tx, conv, form.EditOf+form.RegenerateOf)
	if err != nil {
		return 0, anchor, err
	}
	return target.from, path.Anchor(), nil
}

// MessageAttachments is message id's files in conversation conv, read
// only: an edit's precheck checks the files it sends again against the
// provider before anything is written (#3014 D4b).
func MessageAttachments(ctx context.Context, d *db.DB, conv, id int64) ([]chat.Attachment, error) {
	rows, err := d.QueryContext(ctx, `SELECT path, mime, name FROM chat_attachments WHERE message_id = ? AND conversation_id = ? ORDER BY id`, id, conv)
	if err != nil {
		return nil, fmt.Errorf("reading message attachments: %w", err)
	}
	defer rows.Close()
	var out []chat.Attachment
	for rows.Next() {
		var a chat.Attachment
		if err := rows.Scan(&a.Path, &a.Mime, &a.Name); err != nil {
			return nil, fmt.Errorf("reading message attachments: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// newestOwnerTx is conv's newest owner message id (0 when it has none).
func newestOwnerTx(tx *sql.Tx, conv int64) (int64, error) {
	var owner int64
	err := tx.QueryRow(`SELECT id FROM chat_messages WHERE conversation_id = ? AND role = 'user' ORDER BY id DESC LIMIT 1`, conv).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("reading the newest owner message: %w", err)
	}
	return owner, nil
}

// ownerAttachmentsTx is the files bound to owner message ownerID (none for 0:
// no owner message).
func ownerAttachmentsTx(tx *sql.Tx, ownerID int64) ([]chat.Attachment, error) {
	if ownerID == 0 {
		return nil, nil
	}
	return messageAttachmentsTx(tx, ownerID)
}

// copyRetriedTurnTx records a console Retry's turn key. A Retry that names
// its reply (`--expect-reply`, the newest under the turn lock) reruns that
// reply's turn and keeps its access, origin and send time included
// (decision #62) — whatever text it sends: the owner's queued follow-ups
// ride along (coordinator ruling, #2731 fix round 3). Without a resolvable
// reply the turn it reruns is unknown and the Retry reads only: its key
// anchors to the newest reply's turn with no access (codex-2 P1). It never
// borrows another turn's grants. It answers the owner message of the turn
// it anchored to (0 when none), whose files the Retry resends (#3014).
func copyRetriedTurnTx(tx *sql.Tx, conv int64, turnID string, retryReply int64, at time.Time) (int64, error) {
	if turnID == "" {
		return 0, nil
	}
	rec, named, found, err := retriedConsoleTurnTx(tx, conv, retryReply)
	if err != nil || !found {
		return 0, err
	}
	access := db.OrchestratorTurnAccess{}
	if named {
		access = rec.Access
	}
	if err := db.InsertOrchestratorTurnTx(tx, turnID, conv, rec.OwnerMessageID, access, at); err != nil {
		return 0, err
	}
	return rec.OwnerMessageID, nil
}

// retriedConsoleTurnTx is the console turn a Retry of reply reruns
// (retriedTurnTx's rule) and whether reply named it; found is false when
// there is none. A turn whose owner message is gone — the retention sweep
// took it and kept the newer reply, re-rooted — is ErrNothingToResend:
// there is no message left to rerun, and the Retry's reply would have no
// parent to hang under (#3014).
func retriedConsoleTurnTx(tx *sql.Tx, conv, reply int64) (rec db.OrchestratorTurnRecord, named, found bool, err error) {
	of, named, err := retriedTurnTx(tx, conv, reply)
	if err != nil || of == "" {
		return rec, false, false, err
	}
	rec, found, err = db.OrchestratorTurn(tx, conv, of)
	if err != nil || !found {
		return rec, false, false, err
	}
	var kept bool
	if err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM chat_messages WHERE id = ? AND conversation_id = ?)`,
		rec.OwnerMessageID, conv).Scan(&kept); err != nil {
		return rec, false, false, fmt.Errorf("reading the retried turn's message: %w", err)
	}
	if !kept {
		return rec, false, false, ErrNothingToResend
	}
	return rec, named, true, nil
}

// RetryOwner is the owner message a Retry of conversation conv reruns, read
// before its start so the turn's compose walks its replay from it (#3014
// D3b): a goal chat's newest owner message, a console turn's own (the turn
// retryReply names, else the newest reply's). 0 when there is none or the
// chat is no Watchman chat; ErrNothingToResend when the console turn's owner
// message is gone. The start resolves it again in its transaction, under the
// same turn lock, so the two agree.
func RetryOwner(ctx context.Context, d *db.DB, conv, retryReply int64) (int64, error) {
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return 0, fmt.Errorf("reading the retried message: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	contextType, err := contextTypeTx(tx, conv)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, ErrConversationGone
		}
		return 0, err
	}
	switch contextType {
	case db.WatchmanGoalContextType:
		return goalRetryOwnerTx(ctx, tx, conv)
	case db.OrchestratorContextType:
		rec, _, found, err := retriedConsoleTurnTx(tx, conv, retryReply)
		if err != nil || !found {
			return 0, err
		}
		return rec.OwnerMessageID, nil
	}
	return 0, nil
}

// RetriedTurnAccess is the access a console Retry of retryReply will record
// (copyRetriedTurnTx's rule, read before its start commit): the named
// reply's turn's stored access, else none (reads only).
func RetriedTurnAccess(ctx context.Context, d *db.DB, conv, retryReply int64) (access db.OrchestratorTurnAccess, err error) {
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return access, fmt.Errorf("reading the retried turn: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	of, named, err := retriedTurnTx(tx, conv, retryReply)
	if err != nil || of == "" || !named {
		return access, err
	}
	rec, found, err := db.OrchestratorTurn(tx, conv, of)
	if err != nil || !found {
		return access, err
	}
	return rec.Access, nil
}

// retriedTurnTx is the turn a Retry anchors to: reply's turn when reply is
// this chat's reply with a turn key (named), else the newest reply's turn.
func retriedTurnTx(tx *sql.Tx, conv, reply int64) (turn string, named bool, err error) {
	var t sql.NullString
	if reply != 0 {
		err = tx.QueryRow(`SELECT m.turn_id FROM chat_messages m
			JOIN orchestrator_turns k ON k.conversation_id = m.conversation_id AND k.turn_id = m.turn_id
			WHERE m.conversation_id = ? AND m.role = 'assistant' AND m.id = ?`, conv, reply).Scan(&t)
		if err == nil {
			return t.String, true, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return "", false, fmt.Errorf("reading the retried turn: %w", err)
		}
	}
	err = tx.QueryRow(`SELECT turn_id FROM chat_messages WHERE conversation_id = ? AND role = 'assistant'
		ORDER BY id DESC LIMIT 1`, conv).Scan(&t)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("reading the retried turn: %w", err)
	}
	return t.String, false, nil
}

// Done reports whether the turn's end is on disk.
func (et *EmbeddedTurn) Done() bool { return et.done }

// Apply folds one event as EmbeddedChatEngine does: the routing's actual
// provider and model on the reply, the text flushed at most once per
// FlushInterval (the first delta at once), each step written as it starts
// and ends (CHAT-02), the usage kept for the end; turn_done and a turn error
// end the turn (Finalize).
func (et *EmbeddedTurn) Apply(ev chat.Event) error {
	if et.done {
		return nil
	}
	if ev.Type == chat.EventSessionReady {
		return et.saveActual(ev.Provider, ev.Model)
	}
	if ev.TurnID != "" && ev.TurnID != et.turnID {
		return nil
	}
	now := et.s.now()
	switch ev.Type {
	case chat.EventTextDelta:
		et.text.WriteString(ev.Text)
		if now.Sub(et.lastFlush) >= FlushInterval {
			et.lastFlush = now
			return et.write(func(tx *sql.Tx) error {
				res, err := tx.Exec(`UPDATE chat_messages SET text = ? WHERE id = ?`, et.text.String(), et.MessageID)
				return requireRow(res, err)
			})
		}
	case chat.EventToolStart:
		seq := -1
		for i, id := range et.steps {
			if id == ev.ID {
				seq = i
			}
		}
		if seq < 0 {
			et.steps = append(et.steps, ev.ID)
			seq = len(et.steps) - 1
		}
		return et.write(func(tx *sql.Tx) error {
			return upsertStepStartTx(tx, et.MessageID, seq, ev.ID, ev.Name, argsJSON(ev.Args), seconds(now))
		})
	case chat.EventToolEnd:
		return et.write(func(tx *sql.Tx) error { return finishStepTx(tx, et.MessageID, ev, seconds(now)) })
	case chat.EventUsage:
		et.usage = &usage{in: ev.TokensIn, out: ev.TokensOut, model: ev.Model}
	case chat.EventTurnDone:
		if ev.Status == chat.StatusComplete {
			return et.Finalize(StatusComplete, nil)
		}
		return et.Finalize(StatusPartial, nil)
	case chat.EventError:
		f := &Failure{Code: ev.Code, Message: ev.Message, Reason: ev.Reason}
		status := StatusError
		if f.PersistenceCode() == codeQuotaExhausted && et.text.Len() > 0 {
			status = StatusPartial
		}
		return et.Finalize(status, f)
	}
	return nil
}

// saveActual is DatabaseEmbeddedChatStore.saveActual.
func (et *EmbeddedTurn) saveActual(provider, model string) error {
	if provider == "" {
		return nil
	}
	return et.write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE chat_messages SET provider = ?, model = ? WHERE id = ? AND conversation_id = ?`,
			provider, model, et.MessageID, et.conv)
		return err
	})
}

// Finalize is the engine's persistFinal: the usage (saveEmbeddedUsage), then
// the text, status and error (finalizeEmbedded), and a complete reply
// touches the conversation; a composed turn's title-if-empty on any end —
// one transaction. A second call is a no-op.
func (et *EmbeddedTurn) Finalize(status string, f *Failure) error {
	if et.done {
		return nil
	}
	var code, msg sql.NullString
	if f != nil {
		code, msg = sql.NullString{String: f.PersistenceCode(), Valid: true}, sql.NullString{String: f.Message, Valid: true}
	}
	now := seconds(et.s.now())
	err := et.write(func(tx *sql.Tx) error {
		if u := et.usage; u != nil {
			res, err := tx.Exec(`UPDATE chat_messages SET tokens_in = ?, tokens_out = ? WHERE id = ?`, u.in, u.out, et.MessageID)
			if err := requireRow(res, err); err != nil {
				return err
			}
			if err := setModelTx(tx, et.MessageID, u); err != nil {
				return err
			}
		}
		res, err := tx.Exec(`UPDATE chat_messages SET text = ?, status = ?, error_code = ?, error_message = ? WHERE id = ?`,
			et.text.String(), status, code, msg, et.MessageID)
		if err := requireRow(res, err); err != nil {
			return err
		}
		if status == StatusComplete {
			if _, err := tx.Exec(`UPDATE chat_conversations SET updated_at = ? WHERE id = ?`, now, et.conv); err != nil {
				return err
			}
		}
		if et.TitleIfEmpty {
			return setTitleIfEmptyTx(tx, et.conv)
		}
		return nil
	})
	if err == nil || errors.Is(err, ErrConversationGone) {
		et.done = true
	}
	return err
}

func (et *EmbeddedTurn) write(fn func(*sql.Tx) error) error {
	err := et.s.db.WithTx(fn)
	if isForeignKeyFailure(err) {
		return ErrConversationGone
	}
	return err
}

// embeddedTitleLimit is TuningChatSurface.titleLimit, in characters
// (grapheme clusters, as Swift's String.prefix counts).
const embeddedTitleLimit = 60

// setTitleIfEmptyTx is TuningChatSurface.setTitleIfEmpty: an untitled
// conversation gets its first owner message's text, its lines joined with a
// space and cut to embeddedTitleLimit; a blank one titles nothing. It reads
// the first owner row only, for the title; a Watchman note (a check-in's
// trigger) is no owner's words and titles nothing.
func setTitleIfEmptyTx(tx *sql.Tx, conv int64) error {
	var text string
	err := tx.QueryRow(`SELECT text FROM chat_messages m WHERE m.conversation_id = ? AND m.role = 'user' AND `+db.NotWatchmanNoteSQL+`
		ORDER BY m.id LIMIT 1`, conv).Scan(&text)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading the first owner message: %w", err)
	}
	line := strings.TrimSpace(strings.Join(strings.FieldsFunc(text, isNewline), " "))
	line = strings.TrimSpace(chat.PrefixGraphemes(line, embeddedTitleLimit))
	if line == "" {
		return nil
	}
	_, err = tx.Exec(`UPDATE chat_conversations SET title = ? WHERE id = ? AND title = ''`, line, conv)
	return err
}

// isNewline is Swift's Character.isNewline for one scalar.
func isNewline(r rune) bool {
	switch r {
	case '\n', '\r', '\v', '\f', 0x85, 0x2028, 0x2029:
		return true
	}
	return false
}

// EmbeddedTurnExists reports whether a row of turn turnID, the owner's or
// the reply's, is already in conversation conv: a composed turn's child
// checks it under the turn lock, before it writes anything, so a second
// child for one turn id writes nothing (chat.ReasonTurnExists). It reads
// ids only.
func EmbeddedTurnExists(ctx context.Context, d *db.DB, conv int64, turnID string) (bool, error) {
	var one int
	err := d.QueryRowContext(ctx, `SELECT 1 FROM chat_messages WHERE conversation_id = ? AND turn_id = ? LIMIT 1`, conv, turnID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("looking up turn %s: %w", turnID, err)
	}
	return true, nil
}

// TurnLocksDirName is the folder of the composed chats' turn locks (Inbox
// Tune, Watchman), beside the database.
const TurnLocksDirName = "chat_turns"

// TurnLockPath is the turn lock file of an Inbox Tune or Watchman chat,
// <dbDir>/chat_turns/<conv>.lock: a composed turn's `ai query` child holds
// its flock until it exits, and fsutil.ProbeLockFile (Swift's
// ChatTurnLockProbe) reads it as running. The file is kept; chat.delete of
// the chat removes it after its commit.
func TurnLockPath(dbDir string, conv int64) string {
	return filepath.Join(dbDir, TurnLocksDirName, strconv.FormatInt(conv, 10)+".lock")
}

// The turn lock file names its holder (#3014 F-485-1): a composed turn's
// `ai query` child, once it holds the flock and passed its turn-id dedupe,
// writes "<pid> <turn id>" into the file, and clears it before it lets the
// lock go. TurnLockHolder reads it, so the tune feed names the reply of the
// turn that holds the lock and no other: a reader that finds the file empty
// (the holder has not written it yet, or an older binary holds the lock) or
// naming a gone process (a killed holder never cleared it) learns nothing.

// WriteTurnLockHolder records this process as the holder of the turn lock
// at path, for turn turnID. Call it only while holding the flock.
func WriteTurnLockHolder(path, turnID string) error {
	if err := os.WriteFile(path, []byte(strconv.Itoa(os.Getpid())+" "+turnID), 0o600); err != nil {
		return fmt.Errorf("naming the turn lock's holder: %w", err)
	}
	return nil
}

// ClearTurnLockHolder empties the turn lock file at path, before its holder
// lets the flock go. A missing file is already clear.
func ClearTurnLockHolder(path string) error {
	if err := os.Truncate(path, 0); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("clearing the turn lock's holder: %w", err)
	}
	return nil
}

// TurnLockHolder is the turn id the holder of the turn lock at path
// recorded (WriteTurnLockHolder); "" when the file names none, is torn, or
// names a process that is gone. It reads the file only: whether the lock
// is held is fsutil.ProbeLockFile's to say.
func TurnLockHolder(path string) (string, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("reading the turn lock's holder: %w", err)
	}
	pidText, turnID, ok := strings.Cut(string(b), " ")
	if !ok || turnID == "" || !processAlive(pidText) {
		return "", nil
	}
	return turnID, nil
}

// processAlive reports whether pidText names a process that exists (EPERM:
// it does, as another user's).
func processAlive(pidText string) bool {
	pid, err := strconv.Atoi(pidText)
	if err != nil || pid <= 0 {
		return false
	}
	err = syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// TurnLockPathFor is the turn lock file of conversation conv of the
// database file dbFile (as any process was handed it): the file's symlinks
// are resolved first, so a database reached through a symlinked file or
// folder names the lock beside the real file. The composed `ai query`
// child and chat.delete use it, and so do the probes.
func TurnLockPathFor(dbFile string, conv int64) (string, error) {
	resolved, err := filepath.EvalSymlinks(dbFile)
	if err != nil {
		return "", fmt.Errorf("resolving the database file: %w", err)
	}
	if resolved, err = filepath.Abs(resolved); err != nil {
		return "", fmt.Errorf("resolving the database file: %w", err)
	}
	return TurnLockPath(filepath.Dir(resolved), conv), nil
}

// TuneNewestReply is a composed chat's newest reply, two ways: the last
// in the chat's own order (created_at, then id — the order the Mac reads
// an embedded chat's rows in, ChatMessageQueries.fetchByConversation) and
// the highest id (the last written). 0 = no reply.
type TuneNewestReply struct {
	ByOrder int64
	MaxID   int64
}

// NewestTuneReply is NewestEmbeddedReply of an Inbox Tune chat.
func NewestTuneReply(ctx context.Context, d *db.DB, conv int64) (TuneNewestReply, bool, error) {
	return NewestEmbeddedReply(ctx, d, conv, TuneContextType)
}

// NewestEmbeddedReply reads conversation conv's newest reply for a composed
// Retry's --expect-reply check, under the turn lock, in one statement: the
// chat's existence and its replies come from one snapshot, so a delete
// cannot fall between them. found is false when the conversation is gone or
// is not a wantType chat; one with no reply is found with zeros. It reads
// ids only.
func NewestEmbeddedReply(ctx context.Context, d *db.DB, conv int64, wantType string) (newest TuneNewestReply, found bool, err error) {
	var contextType sql.NullString
	err = d.QueryRowContext(ctx, `SELECT c.context_type,
		COALESCE((SELECT m.id FROM chat_messages m WHERE m.conversation_id = c.id AND m.role = 'assistant' AND `+db.NotWatchmanNoteSQL+`
			ORDER BY m.created_at DESC, m.id DESC LIMIT 1), 0),
		COALESCE((SELECT MAX(m.id) FROM chat_messages m WHERE m.conversation_id = c.id AND m.role = 'assistant' AND `+db.NotWatchmanNoteSQL+`), 0)
		FROM chat_conversations c WHERE c.id = ?`, conv).Scan(&contextType, &newest.ByOrder, &newest.MaxID)
	if errors.Is(err, sql.ErrNoRows) {
		return TuneNewestReply{}, false, nil
	}
	if err != nil {
		return TuneNewestReply{}, false, fmt.Errorf("looking up the newest reply of %d: %w", conv, err)
	}
	if contextType.String != wantType {
		return TuneNewestReply{}, false, nil
	}
	return newest, true, nil
}
