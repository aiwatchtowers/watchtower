package tools

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"watchtower/internal/chatartifact"
	"watchtower/internal/db"
)

// ArtifactEditTool is the name of the tool NewArtifactEdit makes.
const ArtifactEditTool = "artifact_edit"

const artifactEditMainOnly = "artifacts can be edited only in a main chat"

type artifactEditArgs struct {
	Key         string              `json:"key" jsonschema:"artifact key, as in list_chat_artifacts"`
	BaseVersion int                 `json:"base_version" jsonschema:"the version you read and edit, 1 or more"`
	Edits       []chatartifact.Edit `json:"edits,omitempty" jsonschema:"up to 50 replacements, applied in order. Each old_text is copied exactly and must occur once in the text as the edits before it left it; new_text may be empty to delete the passage"`
	Title       *string             `json:"title,omitempty" jsonschema:"new title; leave out to keep it"`
	Attributes  map[string]string   `json:"attributes,omitempty" jsonschema:"attributes to set, an empty value removes one. event: start, end, attendees, location; email: to, cc, subject; slack: channel, thread_ts, permalink; code: language"`
	Reason      string              `json:"reason" jsonschema:"one sentence for the owner; say what changes and why, without quoting the artifact"`
}

// asksNothing: no edit, title or attribute. A call is never recorded like
// that, so a stored row that reads so has lost its text.
func (a artifactEditArgs) asksNothing() bool {
	return len(a.Edits) == 0 && a.Title == nil && len(a.Attributes) == 0
}

// artifactEditResult is stored in the action row, so it holds no text of the
// artifact; Title is left out in a Live Slack chat (LIVE-01).
type artifactEditResult struct {
	Key          string                   `json:"key"`
	Kind         string                   `json:"kind"`
	Title        string                   `json:"title,omitempty"`
	Version      int                      `json:"version"`
	Passages     int                      `json:"passages"`
	ChangedLines []chatartifact.LineRange `json:"changed_lines"`
}

// NewArtifactEdit changes passages of an artifact of the bound main chat
// (spec 2026-12-19-chat-finish-spec.md §3). The edit belongs to the bound
// turn's answer, whoever of that turn calls (a helper too). Every failure is
// settled at once (Permanent): the model repairs its edit in the same
// answer, so a refused one never waits for the owner.
func NewArtifactEdit() *Tool {
	return &Tool{
		Name: ArtifactEditTool,
		Description: "Change passages, the title or the attributes of an artifact already saved in this chat, without writing it " +
			"again. Works only in a main chat: not in a chat about a target, idea, track or meeting, nor in an editor or " +
			"tuning chat. Read it first with get_chat_artifact unless you have its current text, and pass that version as " +
			"base_version. Do not quote the artifact's text in reason. All edits apply or none. Answers the version the change is in and its changed lines. If it " +
			"says the artifact changed, read it again and repeat.",
		InputSchema: mustSchema[artifactEditArgs](ArtifactEditTool),
		Access:      AccessWrite,
		NoRetry:     true,
		// chat_artifacts are not carried by the hand-back journal, so no
		// writer lease: either host writes its own chats.
		// Every full chat mounts main's set (AGENT-04); outside a main chat
		// the call is refused before a row exists.
		Surfaces: AllChatSurfaces(),
		ValidateBinding: func(b Binding, _ json.RawMessage) error {
			if b.Surface != "main" {
				return &ValidationError{Msg: artifactEditMainOnly}
			}
			return nil
		},
		// Chats about an idea, a track or a meeting run on the main surface
		// too. Not in Scope: Apply runs that again, and its refusal would
		// leave the failed row waiting for the owner. Execute checks the
		// context in its own transaction.
		NormalizeBound: func(ctx context.Context, d *db.DB, args json.RawMessage, b Binding) (json.RawMessage, error) {
			answer, err := db.ReadChatAnswer(ctx, d, b.ConversationID, b.TurnID)
			if err != nil {
				return nil, err
			}
			if err := artifactEditAnswer(answer); err != nil {
				return nil, &ValidationError{Msg: err.Error()}
			}
			return args, nil
		},
		// The row holds the change as Execute decodes it, so the card cannot
		// show another reading of the same bytes.
		Normalize: func(_ context.Context, _ *db.DB, raw json.RawMessage) (json.RawMessage, error) {
			var a artifactEditArgs
			if err := decodeStrict(raw, &a); err != nil {
				return nil, err
			}
			return compactJSON(a)
		},
		Validate: func(_ context.Context, _ *db.DB, raw json.RawMessage) error {
			var a artifactEditArgs
			if err := decodeStrict(raw, &a); err != nil {
				return err
			}
			switch {
			case strings.TrimSpace(a.Key) == "":
				return &ValidationError{Msg: "key is required"}
			case a.BaseVersion < 1:
				return &ValidationError{Msg: "base_version must be 1 or more: the version you read"}
			case len(a.Edits) > chatartifact.MaxEdits:
				return &ValidationError{Msg: fmt.Sprintf("%d edits, at most %d in one call", len(a.Edits), chatartifact.MaxEdits)}
			case a.asksNothing():
				return &ValidationError{Msg: "nothing to change: give edits, title or attributes"}
			}
			for i, e := range a.Edits {
				if e.OldText == "" {
					return &ValidationError{Msg: fmt.Sprintf("edit %d: old_text is empty", i+1)}
				}
			}
			return nil
		},
		Execute: func(ctx context.Context, d *db.DB, call Call) (any, error) {
			result, err := executeArtifactEdit(ctx, d, call)
			if err != nil {
				return nil, Permanent(err)
			}
			return result, nil
		},
	}
}

func executeArtifactEdit(ctx context.Context, d *db.DB, call Call) (*artifactEditResult, error) {
	var a artifactEditArgs
	// Apply does not validate again, and db.ScrubStrandedArtifactEdits may
	// have reduced a late-approved row to its key, base and edit count.
	if err := decodeStrict(call.Args, &a); err != nil || a.asksNothing() {
		return nil, errors.New("the text of this edit is gone; ask the chat again")
	}
	request, err := artifactEditRequest(a)
	if err != nil {
		return nil, err
	}
	tx, err := d.BeginTx(ctx, nil) // immediate: every writer of chat_artifacts is ordered
	if err != nil {
		return nil, fmt.Errorf("starting the artifact edit: %w", err)
	}
	defer tx.Rollback() // no-op after Commit
	result, err := editChatArtifact(ctx, tx, call.Binding.ConversationID, call.Binding.TurnID, a, request, time.Now())
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("saving the artifact edit: %w", err)
	}
	return result, nil
}

// artifactEditRequest is the sha256 of what a call asks for: a field that
// asks for nothing is left out, attributes are sorted. The reason is left out
// too: it changes nothing, and a model that repeats a call after a crash
// words it anew.
func artifactEditRequest(a artifactEditArgs) (string, error) {
	a.Reason = ""
	canonical, err := compactJSON(a)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:]), nil
}

// artifactEditAnswer refuses an answer that cannot hold an edit: one whose
// chat or message is gone, or whose chat has a context.
func artifactEditAnswer(answer *db.ChatAnswer) error {
	switch {
	case answer == nil:
		return errors.New("the chat was deleted")
	case answer.ContextType != "":
		return errors.New(artifactEditMainOnly)
	case answer.MessageID == 0:
		return errors.New("the chat or the answer was deleted")
	}
	return nil
}

// editChatArtifact checks and writes one edit of turn's answer in tx; on an
// error nothing is written.
func editChatArtifact(ctx context.Context, tx *sql.Tx, conv int64, turn string, a artifactEditArgs, request string, now time.Time) (*artifactEditResult, error) {
	answer, err := db.ReadChatAnswer(ctx, tx, conv, turn)
	if err != nil {
		return nil, err
	}
	if err := artifactEditAnswer(answer); err != nil {
		return nil, err
	}
	visible, err := db.MessageOnVisibleBranch(ctx, tx, conv, answer.MessageID)
	if err != nil {
		return nil, err
	}
	if !visible {
		return nil, errors.New("this answer is no longer shown in the chat; ask for the edit again")
	}
	current, err := db.CurrentChatArtifact(ctx, tx, conv, a.Key)
	if err != nil {
		return nil, err
	}
	if current == nil {
		return nil, fmt.Errorf("no saved artifact %q in this chat. An artifact written in this answer can be edited only in the next one.", a.Key) //nolint:revive,staticcheck // a message for the model
	}
	// The new version belongs to this answer, so an edit by any but the local
	// model would open the local model's text to cloud models. Judged by the
	// stored answer: an edit the owner approves later runs without its caller.
	if db.LeavesOutLocalTurns() {
		local, err := db.LocalChatReplies(ctx, tx, conv)
		if err != nil {
			return nil, err
		}
		if local[current.MessageID] && !local[answer.MessageID] {
			return nil, localArtifactError(current.Version, a.Key)
		}
	}
	if current.MessageID == answer.MessageID && current.EditRequest != nil && *current.EditRequest == request {
		return nil, fmt.Errorf("already applied as v%d", current.Version)
	}
	if a.BaseVersion != current.Version {
		return nil, fmt.Errorf("changed since v%d, read v%d", a.BaseVersion, current.Version)
	}

	base := chatartifact.Artifact{Kind: current.Kind, Title: current.Title, Text: current.Content}
	if current.MetaJSON != "" {
		if err := json.Unmarshal([]byte(current.MetaJSON), &base.Attributes); err != nil {
			return nil, fmt.Errorf("reading the attributes of %q: %w", a.Key, err)
		}
	}
	next, lines, err := chatartifact.Apply(base, chatartifact.Change{Edits: a.Edits, Title: a.Title, Attributes: a.Attributes})
	if err != nil {
		return nil, err
	}

	result := &artifactEditResult{Key: a.Key, Kind: next.Kind, Passages: max(len(a.Edits), 1), ChangedLines: lines}
	if result.ChangedLines == nil {
		result.ChangedLines = []chatartifact.LineRange{}
	}
	if !answer.LiveSlack {
		result.Title = next.Title
	}
	inPlace := false
	if answer.Running {
		if inPlace, err = db.CanReplaceChatArtifact(ctx, tx, current, answer.MessageID); err != nil {
			return nil, err
		}
	}
	if err := saveArtifactEdit(ctx, tx, conv, answer.MessageID, current, next, request, inPlace, now, result); err != nil {
		return nil, err
	}
	return result, nil
}

// saveArtifactEdit writes next over current, or as the key's next version in
// the whole conversation, and sets the result's version. The version counts
// the passages of every call written into it; the result, like the count its
// settled row keeps, this call's.
func saveArtifactEdit(ctx context.Context, tx *sql.Tx, conv, answerID int64, current *db.ChatArtifact, next chatartifact.Artifact,
	request string, inPlace bool, now time.Time, result *artifactEditResult) error {
	meta, err := artifactMetaJSON(next.Attributes)
	if err != nil {
		return err
	}
	createdAt := float64(now.UnixMilli()) / 1000
	var row *sql.Row
	if inPlace {
		row = tx.QueryRowContext(ctx, `UPDATE chat_artifacts SET title = ?, content = ?, meta_json = ?, created_at = ?,
			edit_passages = COALESCE(edit_passages, 0) + ?, edit_request = ? WHERE id = ? RETURNING version`,
			next.Title, next.Text, meta, createdAt, result.Passages, request, current.ID)
	} else {
		row = tx.QueryRowContext(ctx, `INSERT INTO chat_artifacts
			(conversation_id, message_id, artifact_key, version, kind, title, content, meta_json, edited, created_at, edit_passages, edit_request)
			VALUES (?, ?, ?, (SELECT COALESCE(MAX(version), 0) + 1 FROM chat_artifacts WHERE conversation_id = ? AND artifact_key = ?),
				?, ?, ?, ?, 0, ?, ?, ?) RETURNING version`,
			conv, answerID, current.Key, conv, current.Key, next.Kind, next.Title, next.Text, meta, createdAt, result.Passages, request)
	}
	if err := row.Scan(&result.Version); err != nil {
		return fmt.Errorf("writing artifact %q: %w", current.Key, err)
	}
	return nil
}

// artifactMetaJSON stores attributes as internal/chatstore does: compact,
// keys sorted, "&" as it is, "{}" for none.
func artifactMetaJSON(attributes map[string]string) (string, error) {
	if len(attributes) == 0 {
		return "{}", nil
	}
	meta, err := compactJSON(attributes)
	if err != nil {
		return "", err
	}
	return string(meta), nil
}

// compactJSON is v with "&", "<" and ">" as they are.
func compactJSON(v any) (json.RawMessage, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, fmt.Errorf("encoding artifact_edit: %w", err)
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}
