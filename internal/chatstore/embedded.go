package chatstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"watchtower/internal/chat"
	"watchtower/internal/db"
)

// EmbeddedTurn is one turn of an embedded chat (target, track, idea,
// meeting, tuning, the automation editor) saved by its own `ai query
// --events v2 --persist` process: the Go twin of the Desktop's
// DatabaseEmbeddedChatStore as EmbeddedChatEngine drives it. An embedded
// chat is a linear thread: no parent ids, no active leaf, no lease, no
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
	return s.beginEmbedded(ctx, conv, ownerText, turnID, provider, nil)
}

// BeginOrchestratorTurn is BeginEmbedded for a project console chat (`ai
// query --compose orchestrator`): the owner row's turn key is recorded with
// the turn's access in the same transaction (spec 2026-12-09 §6.6). A Retry
// (nil ownerText) records a key of the turn it reruns instead, never with
// its own access: retryReply is the reply it retries (`--expect-reply`,
// checked to be the newest under the turn lock; 0 = not given), see
// copyRetriedTurnTx. A Retry with no keyed turn to anchor to records none,
// and its tools do not mount. A Watchman goal chat's turn is keyed the same
// way (its tools' write gate reads the key); BeginEmbedded still starts one
// with no key, whose session tools then only read.
func (s *Store) BeginOrchestratorTurn(ctx context.Context, conv int64, ownerText *string, turnID, provider string,
	access db.OrchestratorTurnAccess, retryReply int64) (*EmbeddedTurn, error) {
	return s.beginEmbedded(ctx, conv, ownerText, turnID, provider, &consoleTurn{access: access, retryReply: retryReply})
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

// ErrNotConsole refuses BeginOrchestratorTurn on a chat other than a
// project console or a Watchman goal chat.
var ErrNotConsole = errors.New("not a project console chat")

func (s *Store) beginEmbedded(ctx context.Context, conv int64, ownerText *string, turnID, provider string,
	ct *consoleTurn) (*EmbeddedTurn, error) {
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
	console, contextType, err := isConsoleTx(tx, conv)
	if err != nil {
		return nil, err
	}
	switch {
	case console && ct == nil:
		return nil, ErrConsoleNeedsCompose
	case ct != nil && !console && contextType != db.WatchmanGoalContextType:
		return nil, ErrNotConsole
	}
	// A keyed turn records its key with its access: the console's, and a
	// Watchman goal chat's (spec 2026-12-13-watchman-chat-session-control
	// §4), whose session tools read it the same way.
	keyed := ct != nil
	if ownerText != nil {
		res, err := tx.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id) VALUES (?, 'user', ?, ?, ?)`,
			conv, *ownerText, now, turnID)
		if err != nil {
			return nil, fmt.Errorf("inserting the owner message: %w", err)
		}
		if et.OwnerID, err = res.LastInsertId(); err != nil {
			return nil, err
		}
		if keyed {
			if err := db.InsertOrchestratorTurnTx(tx, turnID, conv, et.OwnerID, ct.access, s.orchestratorTurnTime()); err != nil {
				return nil, err
			}
		}
	} else if keyed {
		if err := copyRetriedTurnTx(tx, conv, turnID, ct.retryReply, s.orchestratorTurnTime()); err != nil {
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
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("starting embedded chat turn: %w", err)
	}
	return et, nil
}

// isConsoleTx reports whether conv is a project console chat, and its
// context type ("" = none).
func isConsoleTx(tx *sql.Tx, conv int64) (bool, string, error) {
	var contextType sql.NullString
	if err := tx.QueryRow(`SELECT context_type FROM chat_conversations WHERE id = ?`, conv).Scan(&contextType); err != nil {
		return false, "", fmt.Errorf("reading chat conversation %d: %w", conv, err)
	}
	return contextType.String == db.OrchestratorContextType, contextType.String, nil
}

// copyRetriedTurnTx records a console Retry's turn key. A Retry that names
// its reply (`--expect-reply`, the newest under the turn lock) reruns that
// reply's turn and keeps its access, origin and send time included
// (decision #62) — whatever text it sends: the owner's queued follow-ups
// ride along (coordinator ruling, #2731 fix round 3). Without a resolvable
// reply the turn it reruns is unknown and the Retry reads only: its key
// anchors to the newest reply's turn with no access (codex-2 P1). It never
// borrows another turn's grants.
func copyRetriedTurnTx(tx *sql.Tx, conv int64, turnID string, retryReply int64, at time.Time) error {
	if turnID == "" {
		return nil
	}
	of, named, err := retriedTurnTx(tx, conv, retryReply)
	if err != nil || of == "" {
		return err
	}
	rec, found, err := db.OrchestratorTurn(tx, conv, of)
	if err != nil || !found {
		return err
	}
	access := db.OrchestratorTurnAccess{}
	if named {
		access = rec.Access
	}
	return db.InsertOrchestratorTurnTx(tx, turnID, conv, rec.OwnerMessageID, access, at)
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
// the first owner row only, for the title.
func setTitleIfEmptyTx(tx *sql.Tx, conv int64) error {
	var text string
	err := tx.QueryRow(`SELECT text FROM chat_messages WHERE conversation_id = ? AND role = 'user' ORDER BY id LIMIT 1`, conv).Scan(&text)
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
