package chatengine

// The list: the Chats panel's read (ChatHistoryQueries.panelRows), its
// projects and the composer's models.

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/inboxfeed"
	"watchtower/internal/providers"
	"watchtower/internal/tools"
	"watchtower/internal/wiretime"
)

// The list caps (iPhone chat spec §4.6).
const (
	MaxListConversations = 200
	MaxLastLine          = 120
)

// The list row states, by precedence (ChatPanelRowState).
const (
	StateWaiting   = "waiting"
	StateAnswering = "answering"
	StateUnread    = "unread"
	StateRead      = "read"
)

// ReadList reads the main chat's list: its conversations (not archived,
// pinned first then newest, at most MaxListConversations), its projects
// and the provider catalog's models (RegistryChatModels).
func ReadList(ctx context.Context, d *db.DB, now time.Time) (List, error) {
	out := List{Conversations: []ListConversation{}, Projects: []ListProject{}, Models: RegistryChatModels()}
	if out.Models == nil {
		out.Models = []ChatModel{}
	}
	err := readTx(ctx, d, func(tx *sql.Tx) error {
		var err error
		if out.Conversations, err = chatListRows(ctx, tx, now); err != nil {
			return err
		}
		out.Projects, err = chatListProjects(ctx, tx)
		return err
	})
	return out, err
}

// ChatModel is one model the phone's composer offers (chat_list models[]).
type ChatModel struct {
	Provider    string `json:"provider"`
	Model       string `json:"model"`
	DisplayName string `json:"display_name"`
	Images      bool   `json:"images"`
	PDF         bool   `json:"pdf"`
}

// RegistryChatModels is the provider catalog as the composer needs it: each
// provider the MDM policy allows, with its known models and tier defaults
// (a live-listed provider's installed models are not read here: they need
// a network call) and the attachments its transport takes.
func RegistryChatModels() []ChatModel {
	var out []ChatModel
	for _, p := range providers.All() {
		if providers.Allowed(p.ID) != nil {
			continue
		}
		var models []string
		for _, m := range append(append([]string(nil), p.KnownModels...), p.DefaultLight, p.DefaultStrong) {
			if m != "" && !slices.Contains(models, m) {
				models = append(models, m)
			}
		}
		for _, m := range models {
			out = append(out, ChatModel{Provider: p.ID, Model: m, DisplayName: p.DisplayName, Images: p.Caps.Images, PDF: p.Caps.PDFs})
		}
	}
	return out
}

type ListProject struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

type ListConversation struct {
	ID         int64         `json:"id"`
	Title      string        `json:"title"`
	Pinned     bool          `json:"pinned"`
	UpdatedAt  wiretime.Time `json:"updated_at"`
	Project    *ListProject  `json:"project,omitempty"`
	State      string        `json:"state"`
	LastLine   string        `json:"last_line"`
	LeaseOwner *string       `json:"lease_owner,omitempty"`
	// TurnID is the running turn's id while LeaseOwner is set: the Mac's
	// Inbox strip tells a connector call its chat still holds from one whose
	// session ended.
	TurnID string `json:"turn_id,omitempty"`
	// LastAnswerAt is when the last answer was written (nil before any):
	// the Mac's panel counts a row's age from it, as it did before the
	// unified chat (ChatPanelRowState.secondLine).
	LastAnswerAt *wiretime.Time `json:"last_answer_at,omitempty"`
	// PendingTool is the tool of the oldest pending approval ("" when none
	// waits): the panel's "Waiting for approval: <tool's title>".
	PendingTool string `json:"pending_tool,omitempty"`
	// PendingAt and PendingTitle are the oldest pending approval's creation
	// time and one-line title (the approval card's title, else its tool's;
	// empty when the tool has no title, never its raw id): the panel's Waiting
	// card. Absent when nothing waits, as from an older engine.
	PendingAt    *wiretime.Time `json:"pending_at,omitempty"`
	PendingTitle string         `json:"pending_title,omitempty"`
	// ArtifactCount is the number of artifacts with a current version on the
	// visible branch (db.CurrentChatArtifacts' length).
	ArtifactCount int `json:"artifact_count,omitempty"`
	// AgentsRunning counts the helpers of the running answer: their row runs
	// and the turn holds a live lease (a row can stay running after a failed
	// final write, the lease tells the truth).
	AgentsRunning int `json:"agents_running,omitempty"`
	// Unread: a complete answer the owner has not seen, whatever State
	// shows first (the panel's title is semibold while unread).
	Unread bool `json:"unread,omitempty"`
}

type List struct {
	Conversations []ListConversation `json:"conversations"`
	Projects      []ListProject      `json:"projects"`
	Models        []ChatModel        `json:"models"`
	// Routing is the routing pill's catalog (the hub's chat_list fills it;
	// nil leaves the key out, as an older daemon sends).
	Routing *RoutingCatalog `json:"routing,omitempty"`
	Error   *string         `json:"error,omitempty"`
}

// chatListSQL is chatListRows' query: its arguments are the list cap and the
// oldest heartbeat (Unix ms) a live lease may have (liveLease's bound). The
// counts are grouped once over the listed chats and reached by their indexes
// (chat_artifacts' UNIQUE(conversation_id, …), chat_turn_helpers'
// UNIQUE(message_id, …)), never scanned. MATERIALIZED: the planner otherwise
// runs listed's scan and sort of every chat again for one of its readers.
const chatListSQL = `
WITH RECURSIVE listed AS MATERIALIZED (
    SELECT id, title, pinned, updated_at, project_id, read_at, active_leaf_message_id
    FROM chat_conversations WHERE context_type IS NULL AND archived_at IS NULL
    ORDER BY pinned DESC, updated_at DESC, id DESC LIMIT ?
),
path(conversation_id, message_id) AS (
    SELECT id, active_leaf_message_id FROM listed WHERE active_leaf_message_id IS NOT NULL
    UNION
    SELECT path.conversation_id, m.parent_id FROM path
    JOIN chat_messages m ON m.id = path.message_id
    WHERE m.parent_id IS NOT NULL AND m.parent_id < m.id
),
branch_answer(conversation_id, message_id) AS (
    SELECT path.conversation_id, MAX(m.id) FROM path
    JOIN chat_messages m ON m.id = path.message_id AND m.conversation_id = path.conversation_id
    WHERE m.role = 'assistant' AND m.status = 'complete'
    GROUP BY path.conversation_id
),
last_answer(conversation_id, message_id) AS (
    SELECT c.id, CASE
        WHEN c.active_leaf_message_id IS NULL THEN (
            SELECT MAX(m.id) FROM chat_messages m
            WHERE m.conversation_id = c.id AND m.role = 'assistant' AND m.status = 'complete')
        ELSE (SELECT b.message_id FROM branch_answer b WHERE b.conversation_id = c.id)
    END
    FROM listed c
),
-- Keys with a version on the visible branch (db.onActiveBranch): the path's
-- messages, or every message of a chat with no leaf or whose leaf is gone.
artifact_counts(conversation_id, n) AS (
    SELECT conversation_id, COUNT(DISTINCT artifact_key) FROM (
        SELECT chat_artifacts.conversation_id, chat_artifacts.artifact_key FROM listed c
        CROSS JOIN chat_artifacts ON chat_artifacts.conversation_id = c.id
        WHERE c.active_leaf_message_id IS NOT NULL AND (chat_artifacts.conversation_id, chat_artifacts.message_id) IN (SELECT conversation_id, message_id FROM path)
        UNION ALL
        SELECT chat_artifacts.conversation_id, chat_artifacts.artifact_key FROM listed c
        JOIN chat_artifacts ON chat_artifacts.conversation_id = c.id
        WHERE c.active_leaf_message_id IS NULL
           OR NOT EXISTS (SELECT 1 FROM chat_messages leaf
                          WHERE leaf.id = c.active_leaf_message_id AND leaf.conversation_id = c.id)
    ) GROUP BY conversation_id
),
-- Running helpers of the turn that holds a live lease. CROSS JOIN keeps the
-- order: lease, its answer, its helpers by message_id (never a scan of the helpers).
helper_counts(conversation_id, n) AS (
    SELECT l.conversation_id, COUNT(*) FROM chat_turn_leases l
    CROSS JOIN chat_messages ans ON ans.conversation_id = l.conversation_id AND ans.turn_id = l.turn_id AND ans.role = 'assistant'
    CROSS JOIN chat_turn_helpers ON chat_turn_helpers.message_id = ans.id AND chat_turn_helpers.status = 'running'
    WHERE l.heartbeat_at_ms >= ?2
    GROUP BY l.conversation_id
),
-- The oldest pending action of each listed chat. The pending rows are few and
-- idx_agent_actions_status reaches them without walking the settled ones;
-- the grouped key is only created_at and id (never args_json), and the row's
-- text is read by id afterwards. INDEXED BY keeps the planner off
-- idx_agent_actions_conversation, which has no status.
oldest_key(conversation_id, key) AS (
    SELECT conversation_id, MIN(created_at || '|' || printf('%020d', id))
    FROM agent_actions INDEXED BY idx_agent_actions_status
    WHERE status = 'pending' AND conversation_id IN (SELECT id FROM listed)
    GROUP BY conversation_id
),
oldest_pending(conversation_id, tool, args_json, created_at) AS (
    SELECT x.conversation_id, x.tool, x.args_json, x.created_at FROM oldest_key k
    CROSS JOIN agent_actions x ON x.id = CAST(substr(k.key, instr(k.key, '|') + 1) AS INTEGER)
)
SELECT c.id, c.title, c.pinned, c.updated_at, c.project_id, p.name, c.read_at,
       answer.created_at, substr(answer.text, 1, 2000),
       op.tool, op.args_json, op.created_at,
       l.owner, l.heartbeat_at_ms, l.turn_id,
       COALESCE(ac.n, 0), COALESCE(hc.n, 0)
FROM listed c
LEFT JOIN chat_projects p ON p.id = c.project_id
LEFT JOIN last_answer la ON la.conversation_id = c.id
LEFT JOIN chat_messages answer ON answer.id = la.message_id
LEFT JOIN chat_turn_leases l ON l.conversation_id = c.id
LEFT JOIN oldest_pending op ON op.conversation_id = c.id
LEFT JOIN artifact_counts ac ON ac.conversation_id = c.id
LEFT JOIN helper_counts hc ON hc.conversation_id = c.id
ORDER BY c.pinned DESC, c.updated_at DESC, c.id DESC`

// chatListRows is the Chats panel's read (ChatHistoryQueries.panelRows)
// for the phone: the main chat's conversations, not archived, pinned first
// then newest, at most 200, each with its state and its last answer's first
// line. The last answer is the newest complete assistant message on the
// active branch (every message when there is no leaf). waiting = a
// pending agent_actions row of the conversation, the oldest one's tool
// carried as pending_tool (panelRows' pending_tool); answering = a lease with a heartbeat in the last
// 60 s.
func chatListRows(ctx context.Context, tx *sql.Tx, now time.Time) ([]ListConversation, error) {
	rows, err := tx.QueryContext(ctx, chatListSQL, MaxListConversations, now.UnixMilli()-db.ChatLeaseStaleMS)
	if err != nil {
		return nil, fmt.Errorf("reading the chat list: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []ListConversation{}
	for rows.Next() {
		var (
			c          ListConversation
			updated    float64
			projectID  sql.NullInt64
			project    sql.NullString
			readAt     sql.NullFloat64
			answeredAt sql.NullFloat64
			answer     sql.NullString
			pending    sql.NullString
			pendArgs   sql.NullString
			pendAt     sql.NullString
			owner      sql.NullString
			heartbeat  sql.NullInt64
			turnID     sql.NullString
		)
		if err := rows.Scan(&c.ID, &c.Title, &c.Pinned, &updated, &projectID, &project, &readAt,
			&answeredAt, &answer, &pending, &pendArgs, &pendAt, &owner, &heartbeat, &turnID,
			&c.ArtifactCount, &c.AgentsRunning); err != nil {
			return nil, fmt.Errorf("reading the chat list: %w", err)
		}
		c.Title, _ = clipText(c.Title, maxLabel)
		c.UpdatedAt = secondsTime(updated)
		if projectID.Valid {
			name, _ := clipText(project.String, maxLabel)
			c.Project = &ListProject{ID: projectID.Int64, Name: name}
		}
		live := owner.Valid && liveLease(heartbeat.Int64, now)
		if live {
			o := owner.String
			c.LeaseOwner = &o
			c.TurnID = turnID.String
		}
		unread := answeredAt.Valid && (!readAt.Valid || answeredAt.Float64 > readAt.Float64)
		c.State = chatRowState(pending.Valid, live, unread)
		c.Unread = unread
		c.PendingTool, _ = clipText(pending.String, maxLabel)
		if pending.Valid {
			c.PendingTitle = pendingTitle(pending.String, pendArgs.String)
			if at, err := time.Parse(time.RFC3339, pendAt.String); err == nil {
				w := wiretime.Time{Time: at.UTC()}
				c.PendingAt = &w
			}
		}
		if answeredAt.Valid {
			at := secondsTime(answeredAt.Float64)
			c.LastAnswerAt = &at
		}
		c.LastLine, _ = clipText(chatPreview(answer.String), MaxLastLine)
		out = append(out, c)
	}
	return out, rows.Err()
}

// pendingTitle is the title of a pending approval on one line, clipped by
// maxLabel: the approval card's (inboxfeed.ApprovalTextOf), else its tool's.
// A builtin_tool_call row is titled by the built-in it runs
// (inboxfeed.BuiltinCallTitle). The result is "" when the title would be the
// tool's raw id: the Mac then shows its own line.
func pendingTitle(tool, argsJSON string) string {
	var title string
	if tool == tools.BuiltinToolCallTool {
		// ToolTitle has no name for it: the card's own, by the built-in it runs.
		title = inboxfeed.BuiltinCallTitle(argsJSON)
	} else {
		title = inboxfeed.ApprovalTextOf(tool, argsJSON, "", "pending", func(int64) string { return "" }).Title
		if strings.TrimSpace(title) == "" {
			title = inboxfeed.ToolTitle(tool)
		}
	}
	title = strings.Join(strings.Fields(title), " ")
	if title == tool {
		// No title of its own: never the raw id; the Mac falls back to its own.
		return ""
	}
	title, _ = clipText(title, maxLabel)
	return title
}

// chatRowState is ChatPanelRowState's precedence: waiting > answering >
// unread > read.
func chatRowState(waiting, answering, unread bool) string {
	switch {
	case waiting:
		return StateWaiting
	case answering:
		return StateAnswering
	case unread:
		return StateUnread
	}
	return StateRead
}

// liveLease: a heartbeat at heartbeatMS (Unix ms) is at most
// db.ChatLeaseStaleMS old — nobody may take the lease yet (the claim needs
// older), as Swift's ChatLease.isLive.
func liveLease(heartbeatMS int64, now time.Time) bool {
	return now.UnixMilli()-heartbeatMS <= db.ChatLeaseStaleMS
}

// chatListProjects is the chat projects that are not archived, by name.
func chatListProjects(ctx context.Context, tx *sql.Tx) ([]ListProject, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, name FROM chat_projects WHERE archived_at IS NULL ORDER BY name, id`)
	if err != nil {
		return nil, fmt.Errorf("reading the chat projects: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []ListProject{}
	for rows.Next() {
		var p ListProject
		if err := rows.Scan(&p.ID, &p.Name); err != nil {
			return nil, fmt.Errorf("reading the chat projects: %w", err)
		}
		p.Name, _ = clipText(p.Name, maxLabel)
		out = append(out, p)
	}
	return out, rows.Err()
}

var (
	mdLink       = regexp.MustCompile(`!?\[([^\]]*)\]\([^)]*\)`)
	mdLineMarker = regexp.MustCompile(`^\s*(#{1,6}\s+|>\s*|[-*+]\s+(\[[ xX]\]\s+)?|\d+[.)]\s+)`)
	mdInline     = strings.NewReplacer("**", "", "__", "", "~~", "", "`", "")
)

// chatPreview is ChatPanelRow.preview, lighter: the first line of markdown
// that has text once its block marker, links, emphasis and code ticks are
// dropped (a fence line has none), with whitespace runs as one space.
func chatPreview(markdown string) string {
	for _, line := range strings.Split(markdown, "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~") {
			continue
		}
		t = mdLineMarker.ReplaceAllString(t, "")
		t = mdLink.ReplaceAllString(t, "$1")
		t = strings.Join(strings.Fields(mdInline.Replace(t)), " ")
		if t != "" {
			return t
		}
	}
	return ""
}
