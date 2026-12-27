package tools

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"watchtower/internal/db"
)

// A chat turn replays only the newest part of its own conversation (the
// replay cap in internal/chat), so a long chat loses its early messages and
// the artifacts made in them. These reads let the assistant open the rest of
// its own conversation — the bound one only, never another chat's.

const (
	chatHistoryDefaultLimit  = 20
	chatHistoryMaxLimit      = 50
	chatHistoryDefaultChars  = 6000
	chatHistoryMaxChars      = 30000
	chatArtifactDefaultChars = 20000
	chatArtifactMaxChars     = 50000
	chatArtifactListLimit    = 50
	// chatTextBudget bounds the JSON-encoded text of one response, so a
	// default call stays under READ-01's MaxReadResultBytes even for text
	// json.Marshal escapes to six bytes a character (<, >, & in HTML).
	chatTextBudget = 160 * 1024
)

// chatHistorySurfaces are every chat surface (spec 2026-12-03 §1: one chat
// tool set); a chat whose thread is isolated (the inbox Tune chat among them)
// is refused at the call by boundConversation.
func chatHistorySurfaces() []string { return AllChatSurfaces() }

type getChatHistoryArgs struct {
	Before   int64  `json:"before,omitempty" jsonschema:"only messages older than this message id (page back with next_before); 0 = from the newest"`
	Limit    int    `json:"limit,omitempty" jsonschema:"max messages, 0 = default (20), capped at 50"`
	Query    string `json:"query,omitempty" jsonschema:"only messages whose text contains this (case-insensitive)"`
	MaxChars int    `json:"max_chars,omitempty" jsonschema:"max characters per message, 0 = default (6000), capped at 30000"`
}

type chatHistoryMessage struct {
	ID        int64  `json:"id"`
	Role      string `json:"role"`
	Status    string `json:"status"`
	ErrorCode string `json:"error_code,omitempty"`
	CreatedAt string `json:"created_at"`
	Text      string `json:"text"`
	Chars     int    `json:"chars"`
	Truncated bool   `json:"truncated"`
}

type chatHistoryResult struct {
	// Total is the messages in the conversation's visible thread; Matched
	// the ones the before/query filters leave, this page included.
	Total      int                  `json:"total"`
	Matched    int                  `json:"matched"`
	Messages   []chatHistoryMessage `json:"messages"`
	HasMore    bool                 `json:"has_more"`
	NextBefore int64                `json:"next_before,omitempty"`
}

type listChatArtifactsArgs struct {
	Limit int `json:"limit,omitempty" jsonschema:"max artifacts, the most recently changed ones, 0 = default (50), capped at 200"`
}

type getChatArtifactArgs struct {
	Key      string `json:"key" jsonschema:"artifact key from list_chat_artifacts"`
	Version  int    `json:"version,omitempty" jsonschema:"artifact version, 0 = the current one"`
	FromChar int    `json:"from_char,omitempty" jsonschema:"start the content at this character (page through a long artifact); 0 = the start"`
	MaxChars int    `json:"max_chars,omitempty" jsonschema:"max characters of content, 0 = default (20000), capped at 50000"`
}

type chatArtifactRow struct {
	Key       string `json:"key"`
	Kind      string `json:"kind"`
	Title     string `json:"title"`
	Version   int    `json:"version"`
	Versions  int    `json:"versions"`
	MessageID int64  `json:"message_id"`
	Edited    bool   `json:"edited_by_owner"`
	Chars     int    `json:"chars"`
	CreatedAt string `json:"created_at"`
}

// boundConversation is the conversation the session is bound to. A session
// bound to none, to one since deleted, or to an isolated thread is refused
// rather than shown an empty chat: code questions, spec review threads,
// tuning chats, branch reviewer threads and Watchman chats stay in their
// own card
// (TestCodeQuestionGuard_NoGoToolReadsChatHistory).
func boundConversation(ctx context.Context, d *db.DB, call Call) (int64, error) {
	id := call.Binding.ConversationID
	if id <= 0 {
		return 0, &ValidationError{Msg: "this session is not bound to a chat conversation, so there is no chat history to read"}
	}
	var isolated bool
	err := d.QueryRowContext(ctx, `SELECT COALESCE(context_type, '') IN
  ('code_question', 'spec_review_thread', 'owner_ask_explain', 'session_decision_discuss', 'analytics_tuning', 'inbox_tuning', 'review_reviewer', 'watchman_goal')
FROM chat_conversations WHERE id = ?`, id).Scan(&isolated)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, &ValidationError{Msg: fmt.Sprintf("chat conversation %d no longer exists", id)}
	}
	if err != nil {
		return 0, fmt.Errorf("reading chat conversation %d: %w", id, err)
	}
	if isolated {
		return 0, &ValidationError{Msg: "this chat's history is not readable through tools"}
	}
	return id, nil
}

// leavesOutLocalTurns reports whether call may not read what the local model
// wrote in this chat: it may quote raw text of a source kept on this Mac, and
// the caller runs elsewhere.
func leavesOutLocalTurns(call Call) bool { return len(call.HiddenSources()) > 0 }

// localArtifactError refuses a version the local model made.
func localArtifactError(version int, key string) error {
	return &ValidationError{Msg: fmt.Sprintf("version %d of artifact %q was made by the local model and stays on this Mac: "+
		"it may quote what the owner keeps here", version, key)}
}

func chatTime(sec float64) string {
	return time.Unix(int64(sec), 0).UTC().Format(time.RFC3339)
}

// NewGetChatHistory reads the bound conversation's own messages, newest
// first by page, so the assistant can see what fell out of its replay.
func NewGetChatHistory() *Tool {
	return &Tool{
		Name: "get_chat_history",
		Description: "Read this chat's own earlier messages (the owner's and yours) from Watchtower's history. Your turn " +
			"replays only the newest part of a long conversation, so use this when the owner refers to something said or " +
			"made earlier that you no longer see. Returns the newest page of messages in chronological order; page back " +
			"with before = next_before, or filter with query (total = messages in the chat, matched = after the filters). " +
			"Artifacts you made: list_chat_artifacts / get_chat_artifact.",
		InputSchema: mustSchema[getChatHistoryArgs]("get_chat_history"),
		Access:      AccessRead,
		CompanyData: true,
		RawText:     RawProcessed,
		Surfaces:    chatHistorySurfaces(),
		Execute: func(ctx context.Context, d *db.DB, call Call) (any, error) {
			var a getChatHistoryArgs
			if err := json.Unmarshal(call.Args, &a); err != nil {
				return nil, &ValidationError{Msg: "invalid arguments", Err: err}
			}
			conv, err := boundConversation(ctx, d, call)
			if err != nil {
				return nil, err
			}
			path, err := d.ActiveChatPath(conv)
			if err != nil {
				return nil, err
			}
			if leavesOutLocalTurns(call) {
				path = db.WithoutLocalTurns(path, func(m db.ChatMessage) (role, provider string) { return m.Role, m.Provider })
			}
			return pageChatHistory(path, a), nil
		},
	}
}

// pageChatHistory picks the page a asks for from path (root first): the
// newest matching messages, at most limit of them and chatTextBudget encoded
// bytes of text (always at least one message).
func pageChatHistory(path []db.ChatMessage, a getChatHistoryArgs) chatHistoryResult {
	limit := clampInt(a.Limit, chatHistoryDefaultLimit, chatHistoryMaxLimit)
	maxChars := clampInt(a.MaxChars, chatHistoryDefaultChars, chatHistoryMaxChars)
	query := strings.ToLower(strings.TrimSpace(a.Query))

	var picked []db.ChatMessage
	for _, m := range path {
		if a.Before > 0 && m.ID >= a.Before {
			continue
		}
		if query != "" && !strings.Contains(strings.ToLower(m.Text), query) {
			continue
		}
		picked = append(picked, m)
	}
	res := chatHistoryResult{Total: len(path), Matched: len(picked), Messages: []chatHistoryMessage{}}
	var page []chatHistoryMessage // newest first
	start, left := len(picked), chatTextBudget
	for i := len(picked) - 1; i >= 0 && len(page) < limit && left > 0; i-- {
		m := picked[i]
		text, cut, used := cutText(m.Text, 0, maxChars, left)
		if used == 0 && m.Text != "" && len(page) > 0 {
			break
		}
		left -= used
		page = append(page, chatHistoryMessage{
			ID: m.ID, Role: m.Role, Status: m.Status, ErrorCode: m.ErrorCode, CreatedAt: chatTime(m.CreatedAt),
			Text: text, Chars: utf8.RuneCountInString(m.Text), Truncated: cut,
		})
		start = i
	}
	for i := len(page) - 1; i >= 0; i-- {
		res.Messages = append(res.Messages, page[i])
	}
	if start > 0 {
		res.HasMore = true
		res.NextBefore = picked[start].ID
	}
	return res
}

// NewListChatArtifacts lists the artifacts of the bound conversation's
// visible branch, the current version of each (db.CurrentChatArtifacts).
func NewListChatArtifacts() *Tool {
	return &Tool{
		Name: "list_chat_artifacts",
		Description: "List the artifacts (documents, tables, code, pages, drafts) made in this chat, as the answers now " +
			"shown have them: the current version of each with its key, kind, title, version count (answers not shown included), size and whether the owner edited it, " +
			"in the order they last changed (the most recent limit of them). Open one with get_chat_artifact.",
		InputSchema: mustSchema[listChatArtifactsArgs]("list_chat_artifacts"),
		Access:      AccessRead,
		CompanyData: true,
		RawText:     RawProcessed,
		Surfaces:    chatHistorySurfaces(),
		Execute: func(ctx context.Context, d *db.DB, call Call) (any, error) {
			var a listChatArtifactsArgs
			if err := json.Unmarshal(call.Args, &a); err != nil {
				return nil, &ValidationError{Msg: "invalid arguments", Err: err}
			}
			conv, err := boundConversation(ctx, d, call)
			if err != nil {
				return nil, err
			}
			limit := clampInt(a.Limit, chatArtifactListLimit, MaxListLimit)
			out, more, err := listChatArtifacts(ctx, d, conv, limit, leavesOutLocalTurns(call))
			if err != nil {
				return nil, err
			}
			return map[string]any{"artifacts": out, "has_more": more}, nil
		},
	}
}

// listChatArtifacts is the current version of conv's limit most recently
// changed artifacts, oldest change first, and whether older ones were left
// out, from one snapshot. leaveOutLocal passes over an artifact whose current
// version the local model made.
func listChatArtifacts(ctx context.Context, d *db.DB, conv int64, limit int, leaveOutLocal bool) ([]chatArtifactRow, bool, error) {
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, false, fmt.Errorf("listing chat artifacts: %w", err)
	}
	defer func() { _ = tx.Rollback() }() // read only
	heads, err := db.CurrentChatArtifacts(ctx, tx, conv)
	if err != nil {
		return nil, false, err
	}
	if leaveOutLocal {
		local, err := db.LocalChatReplies(ctx, tx, conv)
		if err != nil {
			return nil, false, err
		}
		heads = slices.DeleteFunc(heads, func(h db.ChatArtifactHead) bool { return local[h.MessageID] })
	}
	slices.SortFunc(heads, func(a, b db.ChatArtifactHead) int {
		return cmp.Or(cmp.Compare(a.CreatedAt, b.CreatedAt), cmp.Compare(a.ID, b.ID))
	})
	more := len(heads) > limit
	heads = heads[max(0, len(heads)-limit):]
	out := make([]chatArtifactRow, len(heads))
	ids := make([]int64, len(heads))
	at := make(map[int64]int, len(heads))
	for i, h := range heads {
		out[i], ids[i], at[h.ID] = chatArtifactRowOf(h), h.ID, i
	}
	idList, err := json.Marshal(ids)
	if err != nil {
		return nil, false, fmt.Errorf("listing chat artifacts: %w", err)
	}
	rows, err := tx.QueryContext(ctx, `SELECT a.id, length(a.content), (SELECT COUNT(*) FROM chat_artifacts c
  WHERE c.conversation_id = a.conversation_id AND c.artifact_key = a.artifact_key)
FROM chat_artifacts a WHERE a.id IN (SELECT value FROM json_each(?))`, string(idList))
	if err != nil {
		return nil, false, fmt.Errorf("listing chat artifacts: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var chars, versions int
		if err := rows.Scan(&id, &chars, &versions); err != nil {
			return nil, false, fmt.Errorf("scanning chat artifact: %w", err)
		}
		out[at[id]].Chars, out[at[id]].Versions = chars, versions
	}
	if err := rows.Err(); err != nil {
		return nil, false, fmt.Errorf("listing chat artifacts: %w", err)
	}
	return out, more, nil
}

// chatArtifactRowOf is h without its size and version count.
func chatArtifactRowOf(h db.ChatArtifactHead) chatArtifactRow {
	return chatArtifactRow{Key: h.Key, Kind: h.Kind, Title: h.Title, Version: h.Version, MessageID: h.MessageID,
		Edited: h.Edited, CreatedAt: chatTime(h.CreatedAt)}
}

// NewGetChatArtifact returns one artifact of the bound conversation — the
// stored version, owner edits included.
func NewGetChatArtifact() *Tool {
	return &Tool{
		Name: "get_chat_artifact",
		Description: "Open an artifact made in this chat by its key (from list_chat_artifacts): the stored content and " +
			"attributes (meta: recipients, subject, channel, times, language) of the current version, owner edits included, " +
			"or of the version you name. To change a part of it, use artifact_edit if your artifact rules name it; its old_text must match this text exactly. " +
			"Otherwise, or to rewrite nearly all of it, emit it again in full with the same key and these attributes. " +
			"Page a long one with from_char = next_from_char.",
		InputSchema: mustSchema[getChatArtifactArgs]("get_chat_artifact"),
		Access:      AccessRead,
		CompanyData: true,
		RawText:     RawProcessed,
		Surfaces:    chatHistorySurfaces(),
		Execute: func(ctx context.Context, d *db.DB, call Call) (any, error) {
			var a getChatArtifactArgs
			if err := json.Unmarshal(call.Args, &a); err != nil {
				return nil, &ValidationError{Msg: "invalid arguments", Err: err}
			}
			conv, err := boundConversation(ctx, d, call)
			if err != nil {
				return nil, err
			}
			key := strings.TrimSpace(a.Key)
			if key == "" {
				return nil, &ValidationError{Msg: "key is required (from list_chat_artifacts)"}
			}
			if a.Version < 0 || a.FromChar < 0 {
				return nil, &ValidationError{Msg: "version and from_char must not be negative"}
			}
			r, content, meta, err := readChatArtifact(ctx, d, conv, key, a.Version)
			if err != nil {
				return nil, err
			}
			if leavesOutLocalTurns(call) {
				local, err := db.LocalChatReplies(ctx, d, conv)
				if err != nil {
					return nil, err
				}
				if local[r.MessageID] {
					return nil, localArtifactError(r.Version, key)
				}
			}
			if a.FromChar > 0 && a.FromChar >= r.Chars {
				return nil, &ValidationError{Msg: fmt.Sprintf("from_char %d is past the end: the artifact has %d characters", a.FromChar, r.Chars)}
			}
			text, more, _ := cutText(content, a.FromChar, clampInt(a.MaxChars, chatArtifactDefaultChars, chatArtifactMaxChars), chatTextBudget)
			out := map[string]any{"artifact": r, "meta": meta, "from_char": a.FromChar, "content": text, "has_more": more}
			if more {
				out["next_from_char"] = a.FromChar + utf8.RuneCountInString(text)
			}
			return out, nil
		},
	}
}

// readChatArtifact reads one version of key in conv: 0 is the current one
// (db.CurrentChatArtifact), a number opens that version on any branch. The
// version, its count and the reason it is missing come from one snapshot.
func readChatArtifact(ctx context.Context, d *db.DB, conv int64, key string, version int) (chatArtifactRow, string, json.RawMessage, error) {
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return chatArtifactRow{}, "", nil, fmt.Errorf("reading chat artifact: %w", err)
	}
	defer func() { _ = tx.Rollback() }() // read only
	if version == 0 {
		return readCurrentChatArtifact(ctx, tx, conv, key)
	}
	var r chatArtifactRow
	var content, meta string
	var created float64
	err = tx.QueryRowContext(ctx, `SELECT a.artifact_key, a.kind, a.title, a.version, a.message_id, a.edited,
  a.content, a.meta_json, a.created_at,
  (SELECT COUNT(*) FROM chat_artifacts c WHERE c.conversation_id = a.conversation_id AND c.artifact_key = a.artifact_key)
FROM chat_artifacts a
WHERE a.conversation_id = ? AND a.artifact_key = ? AND a.version = ?`, conv, key, version).Scan(
		&r.Key, &r.Kind, &r.Title, &r.Version, &r.MessageID, &r.Edited, &content, &meta, &created, &r.Versions)
	if errors.Is(err, sql.ErrNoRows) {
		return r, "", nil, missingArtifact(ctx, tx, conv, key, version)
	}
	if err != nil {
		return r, "", nil, fmt.Errorf("reading chat artifact: %w", err)
	}
	r.CreatedAt = chatTime(created)
	r.Chars = utf8.RuneCountInString(content)
	return r, content, artifactMeta(meta), nil
}

func readCurrentChatArtifact(ctx context.Context, q db.ChatQuerier, conv int64, key string) (chatArtifactRow, string, json.RawMessage, error) {
	a, err := db.CurrentChatArtifact(ctx, q, conv, key)
	if err != nil {
		return chatArtifactRow{}, "", nil, err
	}
	if a == nil {
		return chatArtifactRow{}, "", nil, missingArtifact(ctx, q, conv, key, 0)
	}
	r := chatArtifactRowOf(a.ChatArtifactHead)
	r.Chars = utf8.RuneCountInString(a.Content)
	if r.Versions, err = countArtifactVersions(ctx, q, conv, key); err != nil {
		return r, "", nil, err
	}
	return r, a.Content, artifactMeta(a.MetaJSON), nil
}

func artifactMeta(stored string) json.RawMessage {
	if !json.Valid([]byte(stored)) {
		return json.RawMessage("{}")
	}
	return json.RawMessage(stored)
}

// countArtifactVersions counts key's versions on every branch of conv.
func countArtifactVersions(ctx context.Context, q db.ChatQuerier, conv int64, key string) (int, error) {
	var n int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM chat_artifacts WHERE conversation_id = ? AND artifact_key = ?`,
		conv, key).Scan(&n); err != nil {
		return 0, fmt.Errorf("counting chat artifact versions: %w", err)
	}
	return n, nil
}

// missingArtifact says what is missing: the key, the version, or (version 0)
// a version in the answers now shown.
func missingArtifact(ctx context.Context, q db.ChatQuerier, conv int64, key string, version int) error {
	n, err := countArtifactVersions(ctx, q, conv, key)
	if err != nil {
		return err
	}
	if n == 0 {
		return &ValidationError{Msg: fmt.Sprintf("no artifact %q in this chat — see list_chat_artifacts", key)}
	}
	if version == 0 {
		return &ValidationError{Msg: fmt.Sprintf("no current version of artifact %q: it was made in another answer, "+
			"not one now shown — see list_chat_artifacts", key)}
	}
	return &ValidationError{Msg: fmt.Sprintf("artifact %q has no version %d (it has %d)", key, version, n)}
}

// clampInt is v, or def when v <= 0, never above hi.
func clampInt(v, def, hi int) int {
	if v <= 0 {
		return def
	}
	return min(v, hi)
}

// cutText returns s's runes from index from on, at most n of them and at most
// maxBytes JSON-encoded bytes, whether s goes on past them, and the encoded
// bytes used.
func cutText(s string, from, n, maxBytes int) (string, bool, int) {
	var b strings.Builder
	idx, taken, used := 0, 0, 0
	for _, r := range s {
		if idx < from {
			idx++
			continue
		}
		if taken == n {
			return b.String(), true, used
		}
		w := jsonRuneLen(r)
		if used+w > maxBytes {
			return b.String(), true, used
		}
		b.WriteRune(r)
		taken++
		idx++
		used += w
	}
	return b.String(), false, used
}

// jsonRuneLen is how many bytes encoding/json writes for r inside a string.
func jsonRuneLen(r rune) int {
	switch {
	case r == '"' || r == '\\' || r == '\n' || r == '\r' || r == '\t':
		return 2
	case r < 0x20 || r == '<' || r == '>' || r == '&' || r == 0x2028 || r == 0x2029 || r == utf8.RuneError:
		return 6
	default:
		return utf8.RuneLen(r)
	}
}
