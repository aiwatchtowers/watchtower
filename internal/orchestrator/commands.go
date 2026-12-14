package orchestrator

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/fsutil"
	"watchtower/internal/tools"
	"watchtower/internal/tower"
	"watchtower/internal/tower/api"
)

// CommandDeps is what the orchestrator's tower commands need. A nil one
// answers unsupported.
type CommandDeps struct {
	// Registry proposes the tower's undo row and decides a Confirm; it has
	// the orchestrator's write tools (WriteTools).
	Registry *tools.Registry
	// Refresh starts a rebuild of a workbench's Now paragraph
	// ((*NowRefresher).Refresh): false when one already runs.
	Refresh func(wb int64) bool
	// FilesGone removes the files of the attachment rows a Clear deleted,
	// after its commit; nil = they stay until the chat goes. Filled in cmd,
	// since this package cannot import chatstore (#3014 F4).
	FilesGone func(paths []string)
}

// The hub grants the writes need (link.GrantChat, link.GrantPermissions).
const (
	commandGrantChat        = "chat"
	commandGrantPermissions = "permissions"
)

// The refusal sentences of the commands.
const (
	sentenceNotWired        = "Watchtower can't do this right now."
	sentenceOwnerOnMac      = "The owner does this in Watchtower Desktop."
	sentencePhoneNotAllowed = "This phone is not allowed to do that."
	sentenceConfirmOnPhone  = "Confirm this card in its chat."
	sentenceTurnRunning     = "A turn is running in this chat; clear it when the turn ends."
	sentenceActionGone      = "This action is no longer there."
	sentenceActionDecided   = "This action was already decided."
	sentenceNeedsSeenArgs   = "Watchtower couldn't apply this: the request has no args_sha256. Update the app."
	sentenceBadDecision     = "Watchtower couldn't apply this: the decision is neither approve nor reject. Update the app."
	sentenceBadSince        = "Watchtower couldn't read this request: since is not an RFC 3339 time."
	sentenceArgsChanged     = "This card changed since you saw it. Look at it again."
	sentenceChatMoved       = "This chat moved to another project meanwhile. Nothing was cleared."
	undoOwnerReason         = "the owner pressed undo"
)

// RegisterCommands registers the orchestrator.* commands in r (spec §6.6).
// feed and setup read. now_refresh and clear are the Desktop's or a phone's
// with the chat grant; undo the Desktop's or a phone's with permissions;
// confirm a phone's with permissions only (the Mac confirms through the
// card's own route). Tower.Call does not check Spec.Grant, so each write
// checks the caller itself.
func RegisterCommands(r *tower.Registry, d CommandDeps) {
	feedTables := []string{"chat_messages", "agent_actions", "orchestrator_undo", "orchestrator_turns",
		"watchman_items", "session_decisions", "coach_proposals", "terminal_sessions", "chat_conversations"}
	tower.Register(r, "orchestrator.feed", commandFeed, tower.Spec{Read: true, ChangeTables: feedTables})
	tower.Register(r, "orchestrator.setup", commandSetup, tower.Spec{Read: true,
		ChangeTables: []string{"projects", "workbench_board_columns", "watchman_project_settings",
			"watchman_instructions", "watchman_extra_limits", "watchman_arming"}})
	// Not idempotent: a begun row commits before the build starts, so a
	// resend never starts a second one.
	tower.Register(r, "orchestrator.now_refresh", d.nowRefresh, tower.Spec{Grant: commandGrantChat})
	tower.Register(r, "orchestrator.undo", d.undo, tower.Spec{Grant: commandGrantPermissions,
		ChangeTables: []string{"agent_actions", "orchestrator_undo"}})
	tower.Register(r, "orchestrator.clear", d.clear, tower.Spec{Idempotent: true, Grant: commandGrantChat,
		ChangeTables: []string{"chat_messages"}})
	tower.Register(r, "orchestrator.confirm", d.confirm, tower.Spec{Grant: commandGrantPermissions,
		ChangeTables: []string{"agent_actions"}})
}

// ownerAllowed: over the socket only the signed Desktop, over the hub a
// device with grant.
func ownerAllowed(ctx context.Context, o tower.Origin, grant string) error {
	if o.Transport == "hub" {
		if !slices.Contains(o.Grants, grant) {
			return tower.Refuse(api.CodeNotPermitted, sentencePhoneNotAllowed)
		}
		return nil
	}
	if o.Desktop == nil || o.Desktop(ctx) != nil {
		return tower.Refuse(api.CodeNotPermitted, sentenceOwnerOnMac)
	}
	return nil
}

func commandFeed(ctx context.Context, c *tower.Ctx, q api.OrchestratorFeedRequest) (api.OrchestratorFeed, error) {
	var since time.Time
	if q.Since != "" {
		var err error
		if since, err = time.Parse(time.RFC3339Nano, q.Since); err != nil {
			return api.OrchestratorFeed{}, tower.Refuse(api.CodeUnsupported, sentenceBadSince)
		}
	}
	entries, err := Feed(ctx, c.DB, q.WorkbenchID, since)
	if err != nil {
		return api.OrchestratorFeed{}, err
	}
	out := api.OrchestratorFeed{Entries: []api.OrchestratorEntry{}}
	if err := mirror(entries, &out.Entries); err != nil {
		return api.OrchestratorFeed{}, err
	}
	return out, nil
}

func commandSetup(ctx context.Context, c *tower.Ctx, q api.OrchestratorSetupRequest) (api.OrchestratorSetup, error) {
	rec, err := Setup(ctx, c.DB, q.WorkbenchID, log.Printf)
	if err != nil {
		return api.OrchestratorSetup{}, err
	}
	var out api.OrchestratorSetup
	return out, mirror(rec, &out)
}

// mirror copies an orchestrator read into its api type through JSON (times
// become RFC 3339 strings); a field the api type lacks is an error, so the
// two cannot drift apart unnoticed.
func mirror(from, to any) error {
	raw, err := json.Marshal(from)
	if err != nil {
		return fmt.Errorf("encoding the orchestrator read: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(to); err != nil {
		return fmt.Errorf("mirroring the orchestrator read: %w", err)
	}
	return nil
}

func (d CommandDeps) nowRefresh(ctx context.Context, c *tower.Ctx, q api.OrchestratorNowRefreshRequest) (api.OrchestratorNowRefreshResult, error) {
	if err := ownerAllowed(ctx, c.Origin, commandGrantChat); err != nil {
		return api.OrchestratorNowRefreshResult{}, err
	}
	if d.Refresh == nil {
		return api.OrchestratorNowRefreshResult{}, tower.Refuse(api.CodeUnsupported, sentenceNotWired)
	}
	return api.OrchestratorNowRefreshResult{Started: d.Refresh(q.WorkbenchID)}, nil
}

// undo is the feed's undo link: an undo row of the chat's conversation,
// proposed and applied through the registry, so it takes the apply lock and
// is journalled as the chat's own undo is. An undo that loosens (it would
// wait for a Confirm) is approved by this tap, which is the owner's.
func (d CommandDeps) undo(ctx context.Context, c *tower.Ctx, q api.OrchestratorUndoRequest) (api.OrchestratorUndoResult, error) {
	if err := ownerAllowed(ctx, c.Origin, commandGrantPermissions); err != nil {
		return api.OrchestratorUndoResult{}, err
	}
	if d.Registry == nil {
		return api.OrchestratorUndoResult{}, tower.Refuse(api.CodeUnsupported, sentenceNotWired)
	}
	_, conv, err := undoRow(ctx, c.DB, q.WorkbenchID, q.ActionID)
	var verr *tools.ValidationError
	if errors.As(err, &verr) {
		return api.OrchestratorUndoResult{}, tower.Refuse(api.CodeNotFound, verr.Msg)
	}
	if err != nil {
		return api.OrchestratorUndoResult{}, err
	}
	args, err := json.Marshal(undoArgs{ActionID: q.ActionID, Reason: undoOwnerReason})
	if err != nil {
		return api.OrchestratorUndoResult{}, fmt.Errorf("encoding the undo: %w", err)
	}
	// The run outlives a dropped caller: its outcome lands on its row.
	runCtx := context.WithoutCancel(ctx)
	rc, err := d.Registry.Propose(runCtx, "undo", args, tools.Binding{
		Surface: tools.SurfaceOrchestrator, ConversationID: conv, ContextType: db.OrchestratorContextType,
		ContextID: strconv.FormatInt(q.WorkbenchID, 10), WorkbenchID: q.WorkbenchID,
		// The caller was checked above: this gate admits the undo alone.
		TurnGate: func(tool string, _ json.RawMessage) error {
			if tool != "undo" {
				return ErrPhoneNotAllowed
			}
			return nil
		},
	})
	if errors.As(err, &verr) {
		return api.OrchestratorUndoResult{}, tower.Refuse(api.CodeChanged, verr.Msg)
	}
	if err != nil {
		return api.OrchestratorUndoResult{}, err
	}
	if rc.Status == "pending" {
		if err := d.approveOwnUndo(runCtx, rc.ActionID); err != nil {
			return api.OrchestratorUndoResult{}, err
		}
	}
	row, err := c.DB.GetAgentAction(rc.ActionID)
	if err != nil {
		return api.OrchestratorUndoResult{}, fmt.Errorf("reading undo #%d: %w", rc.ActionID, err)
	}
	if row == nil {
		return api.OrchestratorUndoResult{}, fmt.Errorf("undo #%d is gone", rc.ActionID)
	}
	return undoAnswer(row), nil
}

// approveOwnUndo approves and runs the owner's pending undo id (its tap is
// the approval, as an inbox card's press approves the row it proposes).
func (d CommandDeps) approveOwnUndo(ctx context.Context, id int64) error {
	ok, err := d.Registry.ApproveSeen(ctx, id, nil, "")
	if err != nil {
		return fmt.Errorf("approving undo #%d: %w", id, err)
	}
	if !ok {
		return nil // decided elsewhere meanwhile: its row tells
	}
	// A tool failure lands on the row; an error here means the run never
	// started (the apply lock, the claim), so the row is still approved.
	if _, err := d.Registry.Apply(ctx, id); err != nil {
		return fmt.Errorf("running approved undo #%d: %w", id, err)
	}
	return nil
}

// undoAnswer is the feed's line of undo row: applied, the undo tool's
// refusal line, or the row's state and error.
func undoAnswer(row *db.AgentAction) api.OrchestratorUndoResult {
	switch row.Status {
	case "applied":
		return api.OrchestratorUndoResult{Applied: true, Text: undoDoneText}
	case "failed":
		var r Refusal
		if json.Unmarshal([]byte(row.ResultJSON), &r) == nil && r.Code == RefusedUndo && r.Line != "" {
			return api.OrchestratorUndoResult{Text: r.Line}
		}
		return api.OrchestratorUndoResult{Text: "not undone: " + row.Error}
	case "rejected":
		return api.OrchestratorUndoResult{Text: undoNotDoneText}
	}
	// pending, approved or executing: decided or running elsewhere.
	return api.OrchestratorUndoResult{Text: undoRunningText}
}

// clear deletes every message of the workbench's chat while no turn runs:
// it holds the compose turn lock (taken without waiting) across the delete,
// so a turn starting meanwhile waits for it. Action, undo and turn rows
// stay; the feed shows such actions as cleared. The sent messages' files go
// with them: their rows in the transaction (else message_id ON DELETE SET
// NULL would turn them pending), their files after the commit
// (FilesGone). Pending files are the composer's and stay.
func (d CommandDeps) clear(ctx context.Context, c *tower.Ctx, q api.OrchestratorClearRequest) (api.OrchestratorDone, error) {
	if err := ownerAllowed(ctx, c.Origin, commandGrantChat); err != nil {
		return api.OrchestratorDone{}, err
	}
	conv, err := ChatOf(ctx, c.DB, q.WorkbenchID)
	if err != nil {
		return api.OrchestratorDone{}, err
	}
	if conv != 0 {
		dir, err := DatabaseDir(ctx, c.DB)
		if err != nil {
			return api.OrchestratorDone{}, err
		}
		path := turnLockPath(dir, conv)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return api.OrchestratorDone{}, fmt.Errorf("creating the turn lock directory: %w", err)
		}
		unlock, ok, err := fsutil.TryLockFile(path)
		if err != nil {
			return api.OrchestratorDone{}, err //nolint:wrapcheck // names the file
		}
		if !ok {
			return api.OrchestratorDone{}, tower.Refuse(api.CodeReplyWaiting, sentenceTurnRunning)
		}
		defer unlock()
	}
	if clearLocked != nil {
		clearLocked()
	}
	var gone []string
	_, err = c.Write(ctx, func(tx *sql.Tx) (any, error) {
		if conv == 0 {
			return api.OrchestratorDone{}, nil
		}
		// A workbench merge may have moved the chat since the lookup.
		var owner string
		err := tx.QueryRowContext(ctx, `SELECT context_id FROM chat_conversations WHERE id = ? AND context_type = ?`,
			conv, db.OrchestratorContextType).Scan(&owner)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && owner != strconv.FormatInt(q.WorkbenchID, 10)) {
			return nil, tower.Refuse(api.CodeChanged, sentenceChatMoved)
		}
		if err != nil {
			return nil, fmt.Errorf("reading chat %d: %w", conv, err)
		}
		if gone, err = deleteSentFilesTx(ctx, tx, conv); err != nil {
			return nil, err
		}
		// Detached first: a parent_id chain deeper than SQLite's trigger
		// depth would fail the delete's cascade (#3014).
		if _, err := tx.ExecContext(ctx, `UPDATE chat_messages SET parent_id = NULL
			WHERE conversation_id = ? AND parent_id IS NOT NULL`, conv); err != nil {
			return nil, fmt.Errorf("clearing chat %d: %w", conv, err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM chat_messages WHERE conversation_id = ?`, conv); err != nil {
			return nil, fmt.Errorf("clearing chat %d: %w", conv, err)
		}
		// No row left to be the leaf (#3014 D1b): the next row is a root.
		if _, err := tx.ExecContext(ctx, `UPDATE chat_conversations SET active_leaf_message_id = NULL WHERE id = ?`, conv); err != nil {
			return nil, fmt.Errorf("clearing chat %d: %w", conv, err)
		}
		return api.OrchestratorDone{}, nil
	})
	// Only a committed clear (a replayed request answers errAlreadyDone,
	// its transaction rolled back) names its files.
	if err == nil && len(gone) > 0 && d.FilesGone != nil {
		d.FilesGone(gone)
	}
	return api.OrchestratorDone{}, err
}

// deleteSentFilesTx deletes conv's sent attachment rows and answers the
// paths no row names any more (a pending row may share a sent one's file,
// sha256 dedup). A save that meant to share one of them re-checks for a row
// in its own transaction and writes a fresh file when none is left
// (chatstore.saveAttachment), so removing these after the commit is safe.
func deleteSentFilesTx(ctx context.Context, tx *sql.Tx, conv int64) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `DELETE FROM chat_attachments WHERE conversation_id = ? AND message_id IS NOT NULL
		RETURNING path`, conv)
	if err != nil {
		return nil, fmt.Errorf("clearing chat %d's files: %w", conv, err)
	}
	defer func() { _ = rows.Close() }()
	var paths []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, fmt.Errorf("clearing chat %d's files: %w", conv, err)
		}
		if !slices.Contains(paths, p) {
			paths = append(paths, p)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("clearing chat %d's files: %w", conv, err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("clearing chat %d's files: %w", conv, err)
	}
	if len(paths) == 0 {
		return nil, nil
	}
	// A file is shared only within its own chat (its folder is the chat's,
	// chatstore.SaveAttachment), so the rows still naming one are this
	// chat's pending ones: one read over the conversation index.
	kept, err := tx.QueryContext(ctx, `SELECT DISTINCT path FROM chat_attachments WHERE conversation_id = ?`, conv)
	if err != nil {
		return nil, fmt.Errorf("clearing chat %d's files: %w", conv, err)
	}
	defer func() { _ = kept.Close() }()
	named := map[string]bool{}
	for kept.Next() {
		var p string
		if err := kept.Scan(&p); err != nil {
			return nil, fmt.Errorf("clearing chat %d's files: %w", conv, err)
		}
		named[p] = true
	}
	if err := kept.Err(); err != nil {
		return nil, fmt.Errorf("clearing chat %d's files: %w", conv, err)
	}
	var gone []string
	for _, p := range paths {
		if !named[p] {
			gone = append(gone, p)
		}
	}
	return gone, nil
}

// confirm is the phone's answer to a Confirm card of an orchestrator chat:
// approve (then run) or reject a pending action, pinned to the args the
// phone showed. The Mac answers its cards through their own route, so the
// socket is refused, as is anything but a pending orchestrator action.
func (d CommandDeps) confirm(ctx context.Context, c *tower.Ctx, q api.OrchestratorConfirmRequest) (api.OrchestratorDone, error) {
	if c.Origin.Transport != "hub" {
		return api.OrchestratorDone{}, tower.Refuse(api.CodeNotPermitted, sentenceConfirmOnPhone)
	}
	if err := ownerAllowed(ctx, c.Origin, commandGrantPermissions); err != nil {
		return api.OrchestratorDone{}, err
	}
	if q.Decision != "approve" && q.Decision != "reject" {
		return api.OrchestratorDone{}, tower.Refuse(api.CodeUnsupported, sentenceBadDecision)
	}
	if q.ArgsSHA256 == "" {
		return api.OrchestratorDone{}, tower.Refuse(api.CodeUnsupported, sentenceNeedsSeenArgs)
	}
	if d.Registry == nil {
		return api.OrchestratorDone{}, tower.Refuse(api.CodeUnsupported, sentenceNotWired)
	}
	row, err := c.DB.GetAgentAction(q.ActionID)
	if err != nil {
		return api.OrchestratorDone{}, fmt.Errorf("reading action #%d: %w", q.ActionID, err)
	}
	if row == nil || row.ContextType != db.OrchestratorContextType || row.ConversationID == 0 {
		return api.OrchestratorDone{}, tower.Refuse(api.CodeNotFound, sentenceActionGone)
	}
	// approved: an earlier approval of a Confirm card (trust ask) whose run
	// never started (Apply failed before its claim); the same tap with the
	// same hash runs it again. A row approved at creation (execute trust)
	// never had a card, so a phone's confirm never runs it.
	retry := row.Status == "approved" && row.TrustAtCreate == "ask" && q.Decision == "approve"
	if row.Status != "pending" && !retry {
		return api.OrchestratorDone{}, tower.Refuse(api.CodeChanged, sentenceActionDecided)
	}
	// The chat is still there and still the action's: chat.delete leaves
	// action rows behind, and a stale card must not act.
	var live int
	if err := c.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM chat_conversations WHERE id = ? AND context_type = ? AND context_id = ?`,
		row.ConversationID, db.OrchestratorContextType, row.ContextID).Scan(&live); err != nil {
		return api.OrchestratorDone{}, fmt.Errorf("reading the chat of action #%d: %w", row.ID, err)
	}
	if live == 0 {
		return api.OrchestratorDone{}, tower.Refuse(api.CodeNotFound, sentenceActionGone)
	}
	if q.Decision == "reject" {
		if !strings.EqualFold(tools.ArgsSHA256(row.ArgsJSON), q.ArgsSHA256) {
			return api.OrchestratorDone{}, tower.Refuse(api.CodeArgsChanged, sentenceArgsChanged)
		}
		ok, err := d.Registry.Reject(row.ID)
		if err != nil {
			return api.OrchestratorDone{}, fmt.Errorf("rejecting action #%d: %w", row.ID, err)
		}
		if !ok {
			return api.OrchestratorDone{}, tower.Refuse(api.CodeChanged, sentenceActionDecided)
		}
		return api.OrchestratorDone{}, nil
	}
	runCtx := context.WithoutCancel(ctx)
	if retry {
		if !strings.EqualFold(tools.ArgsSHA256(row.ArgsJSON), q.ArgsSHA256) {
			return api.OrchestratorDone{}, tower.Refuse(api.CodeArgsChanged, sentenceArgsChanged)
		}
		return api.OrchestratorDone{}, d.applyApproved(runCtx, row.ID)
	}
	ok, err := d.Registry.ApproveSeen(runCtx, row.ID, nil, q.ArgsSHA256)
	var verr *tools.ValidationError
	switch {
	case errors.Is(err, tools.ErrArgsChanged):
		return api.OrchestratorDone{}, tower.Refuse(api.CodeArgsChanged, sentenceArgsChanged)
	case errors.Is(err, tools.ErrNotFound):
		return api.OrchestratorDone{}, tower.Refuse(api.CodeNotFound, sentenceActionGone)
	case errors.Is(err, tools.ErrBadTransition):
		return api.OrchestratorDone{}, tower.Refuse(api.CodeChanged, sentenceActionDecided)
	case errors.As(err, &verr):
		return api.OrchestratorDone{}, tower.Refuse(api.CodeChanged, verr.Msg)
	case err != nil:
		return api.OrchestratorDone{}, fmt.Errorf("approving action #%d: %w", row.ID, err)
	case !ok:
		return api.OrchestratorDone{}, tower.Refuse(api.CodeChanged, sentenceActionDecided)
	}
	return api.OrchestratorDone{}, d.applyApproved(runCtx, row.ID)
}

// applyApproved runs approved action id here, as the Mac's card runs its
// approval. A tool's failure lands on the row (the feed shows it). An
// error means the run never started and the row is still approved, so
// the call fails (the tower answers unknown) and a retry tap runs it.
// Apply's claim (approved → executing) lets only one tap run it; a lost
// claim is the card decided elsewhere.
func (d CommandDeps) applyApproved(ctx context.Context, id int64) error {
	_, err := d.Registry.Apply(ctx, id)
	if errors.Is(err, tools.ErrBadTransition) {
		return tower.Refuse(api.CodeChanged, sentenceActionDecided)
	}
	if err != nil {
		return fmt.Errorf("running approved action #%d: %w", id, err)
	}
	return nil
}

// The undo link's lines when the undo row did not settle here.
const (
	undoNotDoneText = "Not undone"
	undoRunningText = "Undo is still running; the feed shows its result"
)

// clearLocked, when set (tests), runs after Clear took the turn lock and
// before its write: the window a workbench merge can fall into.
var clearLocked func()
