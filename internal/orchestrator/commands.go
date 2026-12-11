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
	tower.Register(r, "orchestrator.now_refresh", d.nowRefresh, tower.Spec{Idempotent: true, Grant: commandGrantChat})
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
	if _, err := d.Registry.Apply(ctx, id); err != nil {
		log.Printf("orchestrator.undo: undo #%d approved, its run failed: %v", id, err)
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
	}
	return api.OrchestratorUndoResult{Text: "undo is " + row.Status}
}

// clear deletes every message of the workbench's chat while no turn runs:
// it holds the compose turn lock (taken without waiting) across the delete,
// so a turn starting meanwhile waits for it. Action, undo and turn rows
// stay; the feed shows such actions as cleared.
func (d CommandDeps) clear(ctx context.Context, c *tower.Ctx, q api.OrchestratorClearRequest) (api.OrchestratorDone, error) {
	if err := ownerAllowed(ctx, c.Origin, commandGrantChat); err != nil {
		return api.OrchestratorDone{}, err
	}
	conv, err := orchestratorChat(ctx, c.DB, q.WorkbenchID)
	if err != nil {
		return api.OrchestratorDone{}, err
	}
	if conv != 0 {
		dir, err := DatabaseDir(ctx, c.DB)
		if err != nil {
			return api.OrchestratorDone{}, err
		}
		path := filepath.Join(dir, turnLocksDirName, strconv.FormatInt(conv, 10)+".lock")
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
	_, err = c.Write(ctx, func(tx *sql.Tx) (any, error) {
		if conv == 0 {
			return api.OrchestratorDone{}, nil
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM chat_messages WHERE conversation_id = ?`, conv); err != nil {
			return nil, fmt.Errorf("clearing chat %d: %w", conv, err)
		}
		return api.OrchestratorDone{}, nil
	})
	return api.OrchestratorDone{}, err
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
	if row.Status != "pending" {
		return api.OrchestratorDone{}, tower.Refuse(api.CodeChanged, sentenceActionDecided)
	}
	if q.Decision == "reject" {
		if tools.ArgsSHA256(row.ArgsJSON) != q.ArgsSHA256 {
			return api.OrchestratorDone{}, tower.Refuse(api.CodeArgsChanged, "")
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
	ok, err := d.Registry.ApproveSeen(runCtx, row.ID, nil, q.ArgsSHA256)
	var verr *tools.ValidationError
	switch {
	case errors.Is(err, tools.ErrArgsChanged):
		return api.OrchestratorDone{}, tower.Refuse(api.CodeArgsChanged, "")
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
	// Approved: run it here, as the Mac's card runs its approval. Its
	// outcome lands on the row (the feed shows it); a failed run is not
	// this call's failure.
	if _, err := d.Registry.Apply(runCtx, row.ID); err != nil {
		log.Printf("orchestrator.confirm: action #%d approved, its run failed: %v", row.ID, err)
	}
	return api.OrchestratorDone{}, nil
}
