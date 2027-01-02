package tools

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"watchtower/internal/db"
)

// The personal target tools (specs 2026-12-20-personal-target-hierarchy and
// 2027-01-02-chat-personal-targets):
// create_personal_targets, update_personal_target and delete_personal_target
// change the owner's personal targets (project_id NULL) — never a workbench
// target (PROJ-01). They live on every full chat and on the targets surface
// (TargetsSurface, mounted by `watchtower mcp --targets`), are AlwaysAsk, and
// every proposal waits for the owner's Approve.
//
// NormalizeBound rewrites the stored args: "titles" names every existing
// target the call refers to, "was_parents" (create) the current parent of
// every target the call moves, "was" (update) the current value of every
// field the update names, "children" (delete) the target's direct
// sub-targets, and "client" the MCP client's name — all overwriting whatever
// the agent sent. The Inbox card (inboxfeed.ApprovalTextOf and its Swift
// twin) reads only these stored args. "titles" and "client" are display
// only; "was_parents" is a guard only, "was" and "children" are guards too:
// Execute fails the row when the live target no longer matches them.

const (
	// maxPersonalTargetItems caps create_personal_targets' items, and
	// maxPersonalTargetMoves each item's move_ids, so one card stays
	// readable (the card never clips a line).
	maxPersonalTargetItems = 30
	maxPersonalTargetMoves = 30
	// maxClientNameRunes clips the MCP client's name stored as "client".
	maxClientNameRunes    = 40
	maxPersonalTargetTags = 20
	maxPersonalTagRunes   = 50
	// maxPersonalIntentRunes caps an intent, which the card prints whole.
	maxPersonalIntentRunes = 1000
)

// personalListRules ends the create and update descriptions. The chat prompt
// has no room for it (chat.PromptBudgetChars), so it lives here.
const personalListRules = "Read the list with list_targets (brief, limit 200) first; if it returns 200, filter by " +
	"status or priority for the rest and tell the owner the list may be incomplete." +
	" Done and dismissed targets are listed only with that status filter. In a chat tied to a workbench " +
	"list_targets shows only its board: if you need the id of a personal target, send the owner to the main chat."

// personalTargetToolNames are the three write tools of TargetsSurface.
var personalTargetToolNames = []string{"create_personal_targets", "update_personal_target", "delete_personal_target"}

// TargetsGroupRow reports whether an agent_actions row belongs to one
// `watchtower mcp --targets` connection's Approve all group (AGENT-08): the
// targets surface, one of its three personal-target tools and the
// connection's context. A row that only claims the context — `mcp --chat`
// refuses it, a hand-written row is still possible — is in no group, so
// Approve all never applies another tool.
func TargetsGroupRow(surface, tool, contextType, contextID string) bool {
	return surface == TargetsSurface && contextType == TargetsContextType && contextID != "" &&
		slices.Contains(personalTargetToolNames, tool)
}

// personalTargetFacts names, per tool, the stored args NormalizeBound fills
// from the owner's personal list, for the card and for Execute's checks. The
// other two keys Watchtower sets, client and proposal_id, say nothing of the
// list; a new stored key that does goes here.
var personalTargetFacts = map[string][]string{
	"create_personal_targets": {"titles", "was_parents"},
	"update_personal_target":  {"titles", "was"},
	"delete_personal_target":  {"titles", "children", "chats"},
}

// PersonalTargetFactsNote tells the agent why HidePersonalTargetFacts left
// values out of a proposal it reads back.
const PersonalTargetFactsNote = "The titles, earlier values, parents and sub-targets Watchtower added to this " +
	"proposal are left out: this chat is tied to a workbench and reads only its board. The owner sees them on the card."

// HidePersonalTargetFacts drops personalTargetFacts from a proposal a chat
// under b reads back, and reports whether it did: a chat tied to a workbench
// reads that board only, never the personal list (AGENT-08). A workbench that
// cannot be resolved hides them too. It changes the row in memory, never the
// stored one.
func HidePersonalTargetFacts(a *db.AgentAction, b Binding) bool {
	facts, ok := personalTargetFacts[a.Tool]
	if !ok {
		return false
	}
	if live, err := b.live(); err == nil && live.WorkbenchID == 0 {
		return false
	}
	var args map[string]json.RawMessage
	if err := json.Unmarshal([]byte(a.ArgsJSON), &args); err != nil {
		a.ArgsJSON = `"` + HiddenText + `"`
		return true
	}
	for _, key := range facts {
		delete(args, key)
	}
	kept, err := json.Marshal(args)
	if err != nil {
		kept = []byte(`"` + HiddenText + `"`)
	}
	a.ArgsJSON = string(kept)
	return true
}

// agentTargetStatuses are the statuses an agent may set: never in_review
// (workbench only) and never snoozed (the owner's own gesture, ask #1311).
var agentTargetStatuses = []string{"todo", "in_progress", "blocked", "done", "dismissed"}

// Error texts Execute fails a row with when the tree moved since the propose.
const (
	errTargetChangedMsg   = "the target changed since the proposal"
	errChildrenChangedMsg = "the target's sub-targets changed since the proposal"
)

// ---- create_personal_targets -------------------------------------------

type personalTargetItem struct {
	Key       string   `json:"key,omitempty" jsonschema:"a short handle for this item, unique in the call, so a later item can name it as parent_key; not a plain number (an item without a key is named by its 0-based index in the result)"`
	Text      string   `json:"text" jsonschema:"the target title, imperative, at most 200 characters"`
	Intent    string   `json:"intent,omitempty" jsonschema:"why it matters / what done means, at most 1000 characters"`
	Priority  string   `json:"priority,omitempty" jsonschema:"high | medium | low; default medium"`
	Tags      []string `json:"tags,omitempty" jsonschema:"tags (at most 20, each at most 50 characters)"`
	Due       string   `json:"due,omitempty" jsonschema:"owner-local time (YYYY-MM-DD or YYYY-MM-DDTHH:MM); converted to UTC on save"`
	ParentID  int64    `json:"parent_id,omitempty" jsonschema:"an existing personal target to nest under (a done or dismissed one is fine)"`
	ParentKey string   `json:"parent_key,omitempty" jsonschema:"the key of an EARLIER item in this call to nest under"`
	MoveIDs   []int64  `json:"move_ids,omitempty" jsonschema:"existing personal targets to move under this new target (at most 30)"`
}

type createPersonalTargetsArgs struct {
	Reason     string               `json:"reason" jsonschema:"one sentence: why these targets, shown to the owner"`
	Items      []personalTargetItem `json:"items" jsonschema:"the targets to create (1 to 30), parents before their children"`
	Titles     any                  `json:"titles,omitempty" jsonschema:"set by Watchtower; any value sent is replaced"`
	Client     any                  `json:"client,omitempty" jsonschema:"set by Watchtower; any value sent is replaced"`
	ProposalID any                  `json:"proposal_id,omitempty" jsonschema:"set by Watchtower; any value sent is replaced"`
	WasParents any                  `json:"was_parents,omitempty" jsonschema:"set by Watchtower; any value sent is replaced"`
}

// storedCreatePersonalTargets is the args NormalizeBound stores. ProposalID
// is a random UUID made at propose: the proposal's identity on every host
// (the args ship as they are, the row id does not), keying its items'
// source (db.PersonalItemSourceID). WasParents maps every target the call
// moves to its parent at propose (0 = top level), the guard checkMoveParents
// reads. Neither is a card line.
type storedCreatePersonalTargets struct {
	Reason     string               `json:"reason"`
	Items      []personalTargetItem `json:"items"`
	Titles     map[string]string    `json:"titles,omitempty"`
	Client     string               `json:"client,omitempty"`
	ProposalID string               `json:"proposal_id,omitempty"`
	WasParents map[string]int64     `json:"was_parents,omitempty"`
}

// NewCreatePersonalTargets builds create_personal_targets: up to 30 new
// personal targets in one all-or-nothing call, nested by parent_id (an
// existing personal target) or parent_key (an earlier item), each optionally
// taking existing personal targets under it (move_ids).
func NewCreatePersonalTargets() *Tool {
	return &Tool{
		Name: "create_personal_targets",
		Description: "Propose new targets in the owner's personal target list (not a workbench board), in one " +
			"all-or-nothing call of at most 30 items. Nest an item under an existing personal target (parent_id) or " +
			"an earlier item of the call (parent_key); move existing personal targets under a new item with " +
			"move_ids (at most 30 per item) — e.g. create a folder and fill it in one proposal. Nothing changes " +
			"until the owner approves; the created ids come with the outcome of the approval, and from get_action " +
			"where you have it. " + personalListRules,
		InputSchema: mustSchema[createPersonalTargetsArgs]("create_personal_targets"),
		Access:      AccessWrite,
		AlwaysAsk:   true,
		Surfaces:    append(AllChatSurfaces(), TargetsSurface),
		Validate: func(_ context.Context, d *db.DB, raw json.RawMessage) error {
			var a createPersonalTargetsArgs
			if err := decodeStrict(raw, &a); err != nil {
				return err
			}
			if err := validatePersonalItems(a.Items); err != nil {
				return err
			}
			return checkPersonalItemsTree(d, a.Items)
		},
		NormalizeBound: func(_ context.Context, d *db.DB, raw json.RawMessage, b Binding) (json.RawMessage, error) {
			var a createPersonalTargetsArgs
			if err := json.Unmarshal(raw, &a); err != nil {
				return nil, fmt.Errorf("decoding create_personal_targets args: %w", err)
			}
			titles, wasParents := personalTitles{}, map[string]int64{}
			for i, it := range a.Items {
				if err := titles.add(d, it.ParentID); err != nil {
					return nil, err
				}
				for _, id := range it.MoveIDs {
					t, err := personalTarget(d, fmt.Sprintf("items[%d].move_ids", i), id)
					if err != nil {
						return nil, err
					}
					titles[idKey(id)], wasParents[idKey(id)] = t.Text, t.ParentID.Int64
				}
			}
			proposal, err := newUUIDv4()
			if err != nil {
				return nil, fmt.Errorf("making the proposal id: %w", err)
			}
			return json.Marshal(storedCreatePersonalTargets{Reason: a.Reason, Items: a.Items,
				Titles: titles.orNil(), Client: clientName(b), ProposalID: proposal, WasParents: wasParents})
		},
		Execute: executeCreatePersonalTargets,
	}
}

// validatePersonalItems checks the batch without the database: 1 to 30
// items, each valid (validatePersonalItem), keys unique, every parent_key
// naming an earlier item, and no target moved twice.
func validatePersonalItems(items []personalTargetItem) error {
	if len(items) == 0 || len(items) > maxPersonalTargetItems {
		return &ValidationError{Msg: fmt.Sprintf("items must hold 1 to %d targets; split a larger change into several proposals",
			maxPersonalTargetItems)}
	}
	keys := map[string]bool{}
	moved := map[int64]bool{}
	for i, it := range items {
		if err := validatePersonalItem(i, it, keys); err != nil {
			return err
		}
		for _, id := range it.MoveIDs {
			if moved[id] {
				return &ValidationError{Msg: fmt.Sprintf("items[%d].move_ids: target %d is moved twice in this call", i, id)}
			}
			moved[id] = true
		}
		if it.Key != "" {
			keys[it.Key] = true
		}
	}
	return nil
}

func validatePersonalItem(i int, it personalTargetItem, earlier map[string]bool) error {
	field := fmt.Sprintf("items[%d]", i)
	if err := requireText(field+".text", it.Text, 200); err != nil {
		return err
	}
	switch {
	case it.Key != "" && earlier[it.Key]:
		return &ValidationError{Msg: fmt.Sprintf("%s.key %q is used twice", field, it.Key)}
	case isIndexHandle(it.Key):
		// The result names an unkeyed item by its index: a numeric key
		// could name another item there.
		return &ValidationError{Msg: fmt.Sprintf("%s.key %q must not be a plain number", field, it.Key)}
	case utf8.RuneCountInString(strings.TrimSpace(it.Intent)) > maxPersonalIntentRunes:
		return &ValidationError{Msg: fmt.Sprintf("%s.intent must be at most %d characters", field, maxPersonalIntentRunes)}
	case it.ParentID != 0 && it.ParentKey != "":
		return &ValidationError{Msg: field + " has both parent_id and parent_key; give one"}
	case it.ParentID < 0:
		return &ValidationError{Msg: field + ".parent_id must be a target id"}
	case it.ParentKey != "" && !earlier[it.ParentKey]:
		return &ValidationError{Msg: fmt.Sprintf("%s.parent_key %q names no earlier item", field, it.ParentKey)}
	case !validDue(it.Due):
		return &ValidationError{Msg: field + ".due must be YYYY-MM-DD or YYYY-MM-DDTHH:MM"}
	case len(it.MoveIDs) > maxPersonalTargetMoves:
		return &ValidationError{Msg: fmt.Sprintf("%s.move_ids holds at most %d targets; split a larger change into several proposals",
			field, maxPersonalTargetMoves)}
	}
	for _, id := range it.MoveIDs {
		if id <= 0 {
			return &ValidationError{Msg: field + ".move_ids must hold target ids"}
		}
	}
	if err := validateTags(field+".tags", it.Tags); err != nil {
		return err
	}
	return validateEnum(field+".priority", it.Priority, db.TargetPriorities...)
}

// validateTags checks a tag list: at most 20 tags, each non-empty, at most
// 50 characters and without a comma — the card lists tags comma-joined (and
// `targets --tags` splits on commas), so ["a, b"] would read as ["a","b"].
func validateTags(field string, tags []string) error {
	if len(tags) > maxPersonalTargetTags {
		return &ValidationError{Msg: fmt.Sprintf("%s holds at most %d tags", field, maxPersonalTargetTags)}
	}
	for _, tag := range tags {
		if err := requireText(field+" entry", tag, maxPersonalTagRunes); err != nil {
			return err
		}
		if strings.Contains(tag, ",") {
			return &ValidationError{Msg: fmt.Sprintf("%s entry %q has a comma; give each tag on its own", field, tag)}
		}
	}
	return nil
}

// checkPersonalItemsTree checks the batch against the database: every
// parent_id and move_id is an existing personal target, and no move puts a
// target under itself or one of its own sub-targets. It plays the batch on a
// copy of the tree — inserts in item order, then the moves in item order, as
// Execute writes them — so a cycle through a new item (a move_id that is an
// ancestor of the item's parent) is refused too.
func checkPersonalItemsTree(d *db.DB, items []personalTargetItem) error {
	tree := newTreeOverlay(d)
	position := map[string]int{}
	for i, it := range items {
		field := fmt.Sprintf("items[%d]", i)
		parent := int64(0)
		switch {
		case it.ParentID != 0:
			if _, err := personalTarget(d, field+".parent_id", it.ParentID); err != nil {
				return err
			}
			parent = it.ParentID
		case it.ParentKey != "":
			parent = newItemNode(position[it.ParentKey])
		}
		tree.parent[newItemNode(i)] = parent
		if it.Key != "" {
			position[it.Key] = i
		}
	}
	for i, it := range items {
		field := fmt.Sprintf("items[%d].move_ids", i)
		for _, id := range it.MoveIDs {
			if _, err := personalTarget(d, field, id); err != nil {
				return err
			}
			cycle, err := tree.under(newItemNode(i), id)
			if err != nil {
				return err
			}
			if cycle {
				return &ValidationError{Msg: fmt.Sprintf("%s: target %d cannot move under items[%d]: that would put it under itself or one of its own sub-targets",
					field, id, i), Err: db.ErrParentCycle}
			}
			tree.parent[id] = newItemNode(i)
		}
	}
	return nil
}

// newItemNode is the id the tree overlay gives item i of a create call: a
// negative number, never a row id.
func newItemNode(i int) int64 { return -int64(i) - 1 }

// treeOverlay is the personal target tree with a call's changes laid over
// it: parent holds the overlay's own parents (0 = top level), and every other
// id reads its parent from the database.
type treeOverlay struct {
	d      *db.DB
	parent map[int64]int64
}

func newTreeOverlay(d *db.DB) *treeOverlay { return &treeOverlay{d: d, parent: map[int64]int64{}} }

func (o *treeOverlay) parentOf(id int64) (int64, error) {
	if p, ok := o.parent[id]; ok {
		return p, nil
	}
	t, err := o.d.GetTargetByID(int(id))
	if err != nil {
		return 0, fmt.Errorf("reading target %d's parent: %w", id, err)
	}
	p := t.ParentID.Int64
	if !t.ParentID.Valid {
		p = 0
	}
	o.parent[id] = p
	return p, nil
}

// under reports whether node is id or sits below id: the walk up from node
// meets id. A walk that comes round to a node it saw (a row already in a
// cycle) stops there.
func (o *treeOverlay) under(node, id int64) (bool, error) {
	seen := map[int64]bool{}
	for cur := node; cur != 0 && !seen[cur]; {
		if cur == id {
			return true, nil
		}
		seen[cur] = true
		next, err := o.parentOf(cur)
		if err != nil {
			return false, err
		}
		cur = next
	}
	return false, nil
}

// executeCreatePersonalTargets checks that no target to move has changed its
// parent since the proposal (checkMoveParents), inserts every item in order
// (a parent_key resolved to the earlier item's new id), then moves every
// item's move_ids under it, in one transaction: a failure anywhere leaves no
// created and no moved row. Each item carries its proposal's source
// (db.PersonalItemSourceID, the stored proposal_id), and a reclaim of an apply that committed
// before its process died (AGENT-05, `actions apply --force`) finds them
// and answers the first apply's ids — creating nothing and moving nothing
// again, so a move the owner made since stays.
func executeCreatePersonalTargets(_ context.Context, d *db.DB, call Call) (any, error) {
	var a storedCreatePersonalTargets
	if err := json.Unmarshal(call.Args, &a); err != nil {
		return nil, fmt.Errorf("decoding create_personal_targets args: %w", err)
	}
	created := map[string]int64{}
	err := d.WithTx(func(tx *sql.Tx) error {
		done, err := d.PersonalItemsForProposalTx(tx, a.ProposalID, len(a.Items))
		if err != nil {
			return err
		}
		if len(done) > 0 {
			for i, id := range done {
				created[itemHandle(i, a.Items[i])] = id
			}
			return nil
		}
		if err := checkMoveParents(d, tx, a); err != nil {
			return err
		}
		ids, err := insertPersonalItems(d, tx, a.Items, a.ProposalID)
		if err != nil {
			return err
		}
		for i, it := range a.Items {
			for _, id := range it.MoveIDs {
				err := d.MovePersonalTargetTx(tx, id, sql.NullInt64{Int64: ids[i], Valid: true})
				if err != nil {
					return personalApplyError(fmt.Sprintf("items[%d].move_ids", i), id, err)
				}
			}
			created[itemHandle(i, it)] = ids[i]
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"created": created}, nil
}

// checkMoveParents refuses the create when a target it moves no longer has the
// parent stored at the proposal: the owner's move, or another applied card's,
// stays. Read before the first write, so a move of this call is no change. A
// row stored before was_parents existed has none and is not checked; a target
// that is gone is left to MovePersonalTargetTx's refusal.
func checkMoveParents(d *db.DB, tx *sql.Tx, a storedCreatePersonalTargets) error {
	if a.WasParents == nil {
		return nil
	}
	for i, it := range a.Items {
		for _, id := range it.MoveIDs {
			t, err := d.GetTargetByIDTx(tx, id)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			if t.ParentID.Int64 != a.WasParents[idKey(id)] {
				return &ValidationError{Msg: fmt.Sprintf("items[%d].move_ids: %s (target %d); ask for a new proposal",
					i, errTargetChangedMsg, id)}
			}
		}
	}
	return nil
}

// isIndexHandle reports whether key reads as an item index ("0", "12"):
// such a key is refused, so itemHandle never gives two items one handle.
func isIndexHandle(key string) bool {
	if key == "" {
		return false
	}
	_, err := strconv.ParseUint(key, 10, 64)
	return err == nil
}

// itemHandle is item i's key in the result: its key, else its index.
func itemHandle(i int, it personalTargetItem) string {
	if it.Key != "" {
		return it.Key
	}
	return strconv.Itoa(i)
}

// insertPersonalItems inserts the items in order; with a proposal id each
// carries its source db.PersonalItemSourceID(proposalID, i), else none.
func insertPersonalItems(d *db.DB, tx *sql.Tx, items []personalTargetItem, proposalID string) ([]int64, error) {
	ids := make([]int64, len(items))
	position := map[string]int{}
	today := time.Now().UTC().Format("2006-01-02")
	for i, it := range items {
		t, err := personalItemTarget(it, today)
		if err != nil {
			return nil, fmt.Errorf("items[%d]: %w", i, err)
		}
		if proposalID != "" {
			t.SourceID = db.PersonalItemSourceID(proposalID, i)
		}
		switch {
		case it.ParentID != 0:
			t.ParentID = sql.NullInt64{Int64: it.ParentID, Valid: true}
		case it.ParentKey != "":
			t.ParentID = sql.NullInt64{Int64: ids[position[it.ParentKey]], Valid: true}
		}
		parentField := parentFieldOf(i, it)
		if t.ParentID.Valid {
			// A sub-target takes its parent's period, as create_target's
			// does under an Inbox card's parent.
			p, err := d.GetTargetByIDTx(tx, t.ParentID.Int64)
			if err != nil {
				return nil, personalApplyError(parentField, t.ParentID.Int64, err)
			}
			t.Level, t.CustomLabel, t.PeriodStart, t.PeriodEnd = p.Level, p.CustomLabel, p.PeriodStart, p.PeriodEnd
		}
		id, err := d.CreatePersonalTargetTx(tx, t)
		if err != nil {
			return nil, personalApplyError(parentField, t.ParentID.Int64, err)
		}
		ids[i] = id
		if it.Key != "" {
			position[it.Key] = i
		}
	}
	return ids, nil
}

// parentFieldOf is the argument an apply error about item i's parent names:
// parent_key when the item nests under an earlier item, else parent_id.
func parentFieldOf(i int, it personalTargetItem) string {
	if it.ParentKey != "" {
		return fmt.Sprintf("items[%d].parent_key", i)
	}
	return fmt.Sprintf("items[%d].parent_id", i)
}

// personalItemTarget is the row of a new item, top level until its parent
// is set.
func personalItemTarget(it personalTargetItem, today string) (db.Target, error) {
	priority := it.Priority
	if priority == "" {
		priority = "medium"
	}
	due, err := ownerLocalDueToUTC(it.Due)
	if err != nil {
		return db.Target{}, fmt.Errorf("converting due date: %w", err)
	}
	tags, err := tagsJSON(it.Tags)
	if err != nil {
		return db.Target{}, err
	}
	return db.Target{
		Text: strings.TrimSpace(it.Text), Intent: strings.TrimSpace(it.Intent),
		Level: "day", PeriodStart: today, PeriodEnd: today,
		Status: "todo", Priority: priority, Ownership: "mine", DueDate: due, Tags: tags,
		SourceType: "chat",
	}, nil
}

// tagsJSON is the targets.tags value of a tag list: trimmed, as a JSON array.
func tagsJSON(tags []string) (string, error) {
	out := make([]string, 0, len(tags))
	for _, tag := range tags {
		out = append(out, strings.TrimSpace(tag))
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return "", fmt.Errorf("encoding tags: %w", err)
	}
	return string(raw), nil
}

// ---- update_personal_target --------------------------------------------

type updatePersonalTargetArgs struct {
	Reason   string    `json:"reason" jsonschema:"one sentence: why, shown to the owner"`
	TargetID int64     `json:"target_id" jsonschema:"the personal target to change"`
	Text     string    `json:"text,omitempty" jsonschema:"new title, at most 200 characters"`
	Intent   string    `json:"intent,omitempty" jsonschema:"new intent, at most 1000 characters"`
	Priority string    `json:"priority,omitempty" jsonschema:"high | medium | low"`
	Status   string    `json:"status,omitempty" jsonschema:"todo | in_progress | blocked | done | dismissed"`
	Tags     *[]string `json:"tags,omitempty" jsonschema:"the new tag list; replaces the current one ([] clears it)"`
	Due      *string   `json:"due,omitempty" jsonschema:"owner-local time (YYYY-MM-DD or YYYY-MM-DDTHH:MM); \"\" clears it"`
	ParentID *int64    `json:"parent_id,omitempty" jsonschema:"move under this personal target (a done or dismissed one is fine); 0 moves it to the top level (null is not accepted)"`
	Titles   any       `json:"titles,omitempty" jsonschema:"set by Watchtower; any value sent is replaced"`
	Was      any       `json:"was,omitempty" jsonschema:"set by Watchtower; any value sent is replaced"`
	Client   any       `json:"client,omitempty" jsonschema:"set by Watchtower; any value sent is replaced"`
}

// personalTargetWas is the current value, at propose, of every field an
// update names; Execute fails the row when the live target differs. Due is
// owner-local, as the update's own due.
type personalTargetWas struct {
	Text     *string   `json:"text,omitempty"`
	Intent   *string   `json:"intent,omitempty"`
	Priority *string   `json:"priority,omitempty"`
	Status   *string   `json:"status,omitempty"`
	Tags     *[]string `json:"tags,omitempty"`
	Due      *string   `json:"due,omitempty"`
	ParentID *int64    `json:"parent_id,omitempty"`
}

// storedUpdatePersonalTarget is the args NormalizeBound stores.
type storedUpdatePersonalTarget struct {
	Reason   string            `json:"reason"`
	TargetID int64             `json:"target_id"`
	Text     string            `json:"text,omitempty"`
	Intent   string            `json:"intent,omitempty"`
	Priority string            `json:"priority,omitempty"`
	Status   string            `json:"status,omitempty"`
	Tags     *[]string         `json:"tags,omitempty"`
	Due      *string           `json:"due,omitempty"`
	ParentID *int64            `json:"parent_id,omitempty"`
	Titles   map[string]string `json:"titles,omitempty"`
	Was      personalTargetWas `json:"was"`
	Client   string            `json:"client,omitempty"`
}

// NewUpdatePersonalTarget builds update_personal_target: one personal
// target's title, intent, priority, status, tags or due date, or its move
// under another personal target or to the top level.
func NewUpdatePersonalTarget() *Tool {
	return &Tool{
		Name: "update_personal_target",
		Description: "Propose a change to one target of the owner's personal target list (not a workbench board): " +
			"title (text), intent, priority (high, medium, low), status (todo, in_progress, blocked, done, dismissed), " +
			"tags (replaces the list), due (owner-local YYYY-MM-DD or YYYY-MM-DDTHH:MM; \"\" clears it), or move it " +
			"under another personal target (parent_id; 0 = top level; never under itself or one of its sub-targets). " +
			"Nothing changes until the owner approves. " + personalListRules,
		InputSchema: mustSchema[updatePersonalTargetArgs]("update_personal_target"),
		Access:      AccessWrite,
		AlwaysAsk:   true,
		Surfaces:    append(AllChatSurfaces(), TargetsSurface),
		Validate: func(_ context.Context, d *db.DB, raw json.RawMessage) error {
			var a updatePersonalTargetArgs
			if err := decodeStrict(raw, &a); err != nil {
				return err
			}
			if err := refuseNullParent(raw); err != nil {
				return err
			}
			if err := validatePersonalUpdate(a); err != nil {
				return err
			}
			if _, err := personalTarget(d, "target_id", a.TargetID); err != nil {
				return err
			}
			if a.ParentID == nil || *a.ParentID == 0 {
				return nil
			}
			if _, err := personalTarget(d, "parent_id", *a.ParentID); err != nil {
				return err
			}
			return cycleRefusal(d.CheckParentCycle(a.TargetID, sql.NullInt64{Int64: *a.ParentID, Valid: true}), a.TargetID, *a.ParentID)
		},
		NormalizeBound: normalizeUpdatePersonalTarget,
		Execute:        executeUpdatePersonalTarget,
	}
}

// refuseNullParent refuses "parent_id": null, which would otherwise decode
// as no move at all: the top level is 0.
func refuseNullParent(raw json.RawMessage) error {
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil {
		return &ValidationError{Msg: "invalid arguments: " + err.Error()}
	}
	if p, ok := keys["parent_id"]; ok && strings.TrimSpace(string(p)) == "null" {
		return &ValidationError{Msg: "parent_id must be a target id, or 0 for the top level (null is not accepted)"}
	}
	return nil
}

func validatePersonalUpdate(a updatePersonalTargetArgs) error {
	if a.TargetID <= 0 {
		return &ValidationError{Msg: "target_id must be a target id"}
	}
	if a.Text == "" && a.Intent == "" && a.Priority == "" && a.Status == "" && a.Tags == nil && a.Due == nil && a.ParentID == nil {
		return &ValidationError{Msg: "give at least one of text, intent, priority, status, tags, due, parent_id"}
	}
	switch {
	case a.Text != "" && strings.TrimSpace(a.Text) == "":
		return &ValidationError{Msg: "text must not be blank"}
	case a.Intent != "" && strings.TrimSpace(a.Intent) == "":
		return &ValidationError{Msg: "intent must not be blank"}
	case utf8.RuneCountInString(strings.TrimSpace(a.Text)) > 200:
		return &ValidationError{Msg: "text must be at most 200 characters"}
	case utf8.RuneCountInString(strings.TrimSpace(a.Intent)) > maxPersonalIntentRunes:
		return &ValidationError{Msg: fmt.Sprintf("intent must be at most %d characters", maxPersonalIntentRunes)}
	case a.ParentID != nil && *a.ParentID < 0:
		return &ValidationError{Msg: "parent_id must be a target id, or 0 for the top level"}
	case a.ParentID != nil && *a.ParentID == a.TargetID:
		return &ValidationError{Msg: "a target cannot be its own parent", Err: db.ErrParentCycle}
	case a.Due != nil && !validDue(*a.Due):
		return &ValidationError{Msg: "due must be YYYY-MM-DD or YYYY-MM-DDTHH:MM, or \"\" to clear it"}
	}
	if a.Tags != nil {
		if err := validateTags("tags", *a.Tags); err != nil {
			return err
		}
	}
	if err := validateEnum("priority", a.Priority, db.TargetPriorities...); err != nil {
		return err
	}
	return validateEnum("status", a.Status, agentTargetStatuses...)
}

func normalizeUpdatePersonalTarget(_ context.Context, d *db.DB, raw json.RawMessage, b Binding) (json.RawMessage, error) {
	var a updatePersonalTargetArgs
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, fmt.Errorf("decoding update_personal_target args: %w", err)
	}
	t, err := personalTarget(d, "target_id", a.TargetID)
	if err != nil {
		return nil, err
	}
	titles := personalTitles{}
	titles[idKey(a.TargetID)] = t.Text
	if a.ParentID != nil {
		if err := titles.add(d, *a.ParentID); err != nil {
			return nil, err
		}
	}
	return json.Marshal(storedUpdatePersonalTarget{
		Reason: a.Reason, TargetID: a.TargetID, Text: a.Text, Intent: a.Intent, Priority: a.Priority,
		Status: a.Status, Tags: a.Tags, Due: a.Due, ParentID: a.ParentID,
		Titles: titles, Was: wasOf(t, a), Client: clientName(b),
	})
}

// wasOf is t's current value of every field a names.
func wasOf(t *db.Target, a updatePersonalTargetArgs) personalTargetWas {
	var w personalTargetWas
	if a.Text != "" {
		w.Text = &t.Text
	}
	if a.Intent != "" {
		w.Intent = &t.Intent
	}
	if a.Priority != "" {
		w.Priority = &t.Priority
	}
	if a.Status != "" {
		w.Status = &t.Status
	}
	if a.Tags != nil {
		tags := targetTags(t)
		w.Tags = &tags
	}
	if a.Due != nil {
		due := utcDueToOwnerLocal(t.DueDate)
		w.Due = &due
	}
	if a.ParentID != nil {
		parent := t.ParentID.Int64
		if !t.ParentID.Valid {
			parent = 0
		}
		w.ParentID = &parent
	}
	return w
}

// changedSince reports whether t no longer holds a field's value recorded in
// w.
func (w personalTargetWas) changedSince(t *db.Target) bool {
	parent := int64(0)
	if t.ParentID.Valid {
		parent = t.ParentID.Int64
	}
	return w.Text != nil && *w.Text != t.Text ||
		w.Intent != nil && *w.Intent != t.Intent ||
		w.Priority != nil && *w.Priority != t.Priority ||
		w.Status != nil && *w.Status != t.Status ||
		w.Tags != nil && !slices.Equal(*w.Tags, targetTags(t)) ||
		w.Due != nil && *w.Due != utcDueToOwnerLocal(t.DueDate) ||
		w.ParentID != nil && *w.ParentID != parent
}

// executeUpdatePersonalTarget re-reads the target in the write transaction,
// fails the row when it changed since the propose (was) or left the personal
// list, then moves it and writes every named field — the status last, through
// UpdateTargetStatusAsTx with the agent as its actor.
func executeUpdatePersonalTarget(_ context.Context, d *db.DB, call Call) (any, error) {
	var a storedUpdatePersonalTarget
	if err := json.Unmarshal(call.Args, &a); err != nil {
		return nil, fmt.Errorf("decoding update_personal_target args: %w", err)
	}
	err := d.WithTx(func(tx *sql.Tx) error {
		t, err := livePersonalTarget(d, tx, a.TargetID)
		if err != nil {
			return err
		}
		if a.Was.changedSince(t) {
			return &ValidationError{Msg: errTargetChangedMsg}
		}
		return applyPersonalUpdate(d, tx, t, a)
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"target_id": a.TargetID}, nil
}

func applyPersonalUpdate(d *db.DB, tx *sql.Tx, t *db.Target, a storedUpdatePersonalTarget) error {
	id := int64(t.ID)
	if a.ParentID != nil {
		parent := sql.NullInt64{Int64: *a.ParentID, Valid: *a.ParentID != 0}
		if err := d.MovePersonalTargetTx(tx, id, parent); err != nil {
			return personalApplyError("parent_id", *a.ParentID, err)
		}
	}
	text, intent := strings.TrimSpace(a.Text), strings.TrimSpace(a.Intent)
	if text != "" || intent != "" {
		if text == "" {
			text = t.Text
		}
		if intent == "" {
			intent = t.Intent
		}
		if err := d.UpdateTargetTextTx(tx, t.ID, text, intent); err != nil {
			return err
		}
	}
	if a.Priority != "" && a.Priority != t.Priority {
		if err := d.UpdateTargetPriorityTx(tx, t.ID, a.Priority); err != nil {
			return err
		}
	}
	if a.Tags != nil {
		tags, err := tagsJSON(*a.Tags)
		if err != nil {
			return err
		}
		if err := d.SetTargetTagsTx(tx, id, tags); err != nil {
			return err
		}
	}
	if a.Due != nil {
		due, err := ownerLocalDueToUTC(*a.Due)
		if err != nil {
			return fmt.Errorf("converting due date: %w", err)
		}
		if err := d.SetTargetDueTx(tx, id, due); err != nil {
			return err
		}
	}
	if a.Status != "" && a.Status != t.Status {
		if err := d.UpdateTargetStatusAsTx(tx, t.ID, a.Status, db.ActorAgent); err != nil {
			return fmt.Errorf("updating status: %w", err)
		}
	}
	return nil
}

// ---- delete_personal_target --------------------------------------------

type deletePersonalTargetArgs struct {
	Reason   string `json:"reason" jsonschema:"one sentence: why, shown to the owner"`
	TargetID int64  `json:"target_id" jsonschema:"the personal target to delete; its sub-targets move to the top level"`
	Children any    `json:"children,omitempty" jsonschema:"set by Watchtower; any value sent is replaced"`
	Chats    any    `json:"chats,omitempty" jsonschema:"set by Watchtower; any value sent is replaced"`
	Titles   any    `json:"titles,omitempty" jsonschema:"set by Watchtower; any value sent is replaced"`
	Client   any    `json:"client,omitempty" jsonschema:"set by Watchtower; any value sent is replaced"`
}

// storedDeletePersonalTarget is the args NormalizeBound stores; Children is
// the target's direct sub-targets at propose, Chats the number of its
// Watchman chats the delete takes with it (display only: the card says so).
type storedDeletePersonalTarget struct {
	Reason   string            `json:"reason"`
	TargetID int64             `json:"target_id"`
	Children []int64           `json:"children"`
	Chats    int               `json:"chats,omitempty"`
	Titles   map[string]string `json:"titles,omitempty"`
	Client   string            `json:"client,omitempty"`
}

// NewDeletePersonalTarget builds delete_personal_target: one personal target
// deleted, its direct sub-targets moved to the top level (ON DELETE SET
// NULL), as the Desktop's Delete does; its Watchman chats go with it, which
// the card says ("chats").
func NewDeletePersonalTarget() *Tool {
	return &Tool{
		Name: "delete_personal_target",
		Description: "Propose deleting one target of the owner's personal target list (not a workbench board). " +
			"Its direct sub-targets move to the top level; its Watchman chats are deleted with it. Nothing changes " +
			"until the owner approves. To delete a parent you are emptying, call this only after its moves are applied.",
		InputSchema: mustSchema[deletePersonalTargetArgs]("delete_personal_target"),
		Access:      AccessWrite,
		AlwaysAsk:   true,
		Surfaces:    append(AllChatSurfaces(), TargetsSurface),
		Validate: func(_ context.Context, d *db.DB, raw json.RawMessage) error {
			var a deletePersonalTargetArgs
			if err := decodeStrict(raw, &a); err != nil {
				return err
			}
			_, err := personalTarget(d, "target_id", a.TargetID)
			return err
		},
		NormalizeBound: func(_ context.Context, d *db.DB, raw json.RawMessage, b Binding) (json.RawMessage, error) {
			var a deletePersonalTargetArgs
			if err := json.Unmarshal(raw, &a); err != nil {
				return nil, fmt.Errorf("decoding delete_personal_target args: %w", err)
			}
			t, err := personalTarget(d, "target_id", a.TargetID)
			if err != nil {
				return nil, err
			}
			children, err := d.TargetChildIDs(a.TargetID)
			if err != nil {
				return nil, err
			}
			chats, err := d.TargetWatchmanChatCount(a.TargetID)
			if err != nil {
				return nil, err
			}
			titles := personalTitles{idKey(a.TargetID): t.Text}
			for _, c := range children {
				if err := titles.add(d, c); err != nil {
					return nil, err
				}
			}
			return json.Marshal(storedDeletePersonalTarget{Reason: a.Reason, TargetID: a.TargetID,
				Children: orEmpty(children), Chats: chats, Titles: titles, Client: clientName(b)})
		},
		Execute: executeDeletePersonalTarget,
	}
}

// executeDeletePersonalTarget deletes the target in one transaction after
// checking its live direct sub-targets are the ones the card named.
func executeDeletePersonalTarget(_ context.Context, d *db.DB, call Call) (any, error) {
	var a storedDeletePersonalTarget
	if err := json.Unmarshal(call.Args, &a); err != nil {
		return nil, fmt.Errorf("decoding delete_personal_target args: %w", err)
	}
	var chats []int64
	err := d.WithTx(func(tx *sql.Tx) error {
		if _, err := livePersonalTarget(d, tx, a.TargetID); err != nil {
			return err
		}
		children, err := d.TargetChildIDsTx(tx, a.TargetID)
		if err != nil {
			return err
		}
		recorded := slices.Clone(a.Children)
		slices.Sort(recorded)
		if !slices.Equal(children, recorded) {
			return &ValidationError{Msg: errChildrenChangedMsg}
		}
		chats, err = d.DeleteTargetTx(tx, a.TargetID)
		return err
	})
	if err != nil {
		return nil, err
	}
	if len(chats) > 0 {
		// The Watchman chats went with the target (trigger
		// targets_watchman_chat_ad); their file folders are left for the
		// chat store's own cleanup, as a turn still writing into one does.
		log.Printf("delete_personal_target: target %d took %d Watchman chat(s) with it", a.TargetID, len(chats))
	}
	return map[string]any{"target_id": a.TargetID}, nil
}

// ---- shared ------------------------------------------------------------

// personalTarget reads target id for a check at propose: a missing target or
// a workbench one is the model's error to fix.
func personalTarget(d *db.DB, field string, id int64) (*db.Target, error) {
	if id <= 0 {
		return nil, &ValidationError{Msg: field + " must be a target id"}
	}
	t, err := d.GetTargetByID(int(id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, &ValidationError{Msg: fmt.Sprintf("%s: target %d does not exist", field, id), Err: err}
	}
	if err != nil {
		return nil, err
	}
	if t.WorkbenchID.Valid {
		return nil, notPersonalRefusal(field, id)
	}
	return t, nil
}

func notPersonalRefusal(field string, id int64) error {
	return &ValidationError{Msg: fmt.Sprintf("%s: target %d is on a workbench board; these tools change personal targets only",
		field, id), Err: db.ErrNotPersonalTarget}
}

// livePersonalTarget is personalTarget read in the apply's transaction.
func livePersonalTarget(d *db.DB, tx *sql.Tx, id int64) (*db.Target, error) {
	t, err := d.GetTargetByIDTx(tx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, &ValidationError{Msg: fmt.Sprintf("target %d no longer exists", id), Err: err}
	}
	if err != nil {
		return nil, err
	}
	if t.WorkbenchID.Valid {
		return nil, notPersonalRefusal("target_id", id)
	}
	return t, nil
}

// personalApplyError is a db refusal met at apply — the tree changed since
// the propose — as the owner and the model read it; field names the
// argument, id the target it names.
func personalApplyError(field string, id int64, err error) error {
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return &ValidationError{Msg: fmt.Sprintf("%s: a target no longer exists (%d or the one it moves)", field, id), Err: err}
	case errors.Is(err, db.ErrNotPersonalTarget):
		return &ValidationError{Msg: fmt.Sprintf("%s: %v; these tools change personal targets only", field, err), Err: err}
	case errors.Is(err, db.ErrParentCycle):
		return &ValidationError{Msg: fmt.Sprintf("%s: %v — that would put a target under itself or one of its own sub-targets",
			field, err), Err: err}
	}
	return err
}

// personalTitles is the stored "titles": target id → its text.
type personalTitles map[string]string

// add records target id's text; 0 (the top level) is no target.
func (p personalTitles) add(d *db.DB, id int64) error {
	if id == 0 {
		return nil
	}
	if _, ok := p[idKey(id)]; ok {
		return nil
	}
	t, err := d.GetTargetByID(int(id))
	if err != nil {
		return fmt.Errorf("reading target %d's title: %w", id, err)
	}
	p[idKey(id)] = t.Text
	return nil
}

func (p personalTitles) orNil() map[string]string {
	if len(p) == 0 {
		return nil
	}
	return p
}

func idKey(id int64) string { return strconv.FormatInt(id, 10) }

// clientName is the binding's MCP client name as stored: trimmed, clipped
// to 40 characters, "" = none.
func clientName(b Binding) string {
	name := strings.TrimSpace(b.ClientName)
	if utf8.RuneCountInString(name) > maxClientNameRunes {
		name = string([]rune(name)[:maxClientNameRunes])
	}
	return name
}

// targetTags is t's tags as a list; unreadable or empty tags read as none.
func targetTags(t *db.Target) []string {
	tags := []string{}
	if strings.TrimSpace(t.Tags) == "" {
		return tags
	}
	if err := json.Unmarshal([]byte(t.Tags), &tags); err != nil || tags == nil {
		return []string{}
	}
	return tags
}

// utcDueToOwnerLocal is ownerLocalDueToUTC's inverse: a stored UTC
// datetime as the owner's local time; a date-only or unparsable value as it
// is.
func utcDueToOwnerLocal(due string) string {
	if len(due) != len("2006-01-02T15:04") {
		return due
	}
	t, err := time.ParseInLocation("2006-01-02T15:04", due, time.UTC)
	if err != nil {
		return due
	}
	return t.In(time.Local).Format("2006-01-02T15:04")
}

func orEmpty(ids []int64) []int64 {
	if ids == nil {
		return []int64{}
	}
	return ids
}
