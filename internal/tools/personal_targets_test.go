package tools

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// The personal target tools (spec 2026-12-20-personal-target-hierarchy):
// AlwaysAsk proposals from a full chat or the targets surface; Execute
// applies one write transaction after the owner's Approve and re-checks the
// tree.

type personalFixture struct {
	d   *db.DB
	reg *Registry
}

func newPersonalFixture(t *testing.T) personalFixture {
	t.Helper()
	d := openDB(t)
	return personalFixture{d: d, reg: personalRegistry(t, d)}
}

// personalRegistry is a fresh registry on d with the three tools, as a new
// process builds it.
func personalRegistry(t *testing.T, d *db.DB) *Registry {
	t.Helper()
	reg := New(d)
	for _, tool := range []*Tool{NewCreatePersonalTargets(), NewUpdatePersonalTarget(), NewDeletePersonalTarget()} {
		require.NoError(t, reg.Register(tool))
	}
	return reg
}

func targetsBinding() Binding {
	return Binding{Surface: TargetsSurface, ContextType: "mcp_targets", ContextID: "conn-1", ClientName: "Claude Code"}
}

// fullChatBinding is a full chat's binding on surface, tied to no workbench.
func fullChatBinding(surface string) Binding {
	return Binding{Surface: surface, ConversationID: 1, ContextType: surface, ContextID: "1"}
}

// target adds a personal target under parent (0 = top level).
func (f personalFixture) target(t *testing.T, text, status string, parent int64) int64 {
	t.Helper()
	id, err := f.d.CreateTarget(db.Target{Text: text, Status: status, Priority: "medium", Ownership: "mine",
		SourceType: "manual", ParentID: sql.NullInt64{Int64: parent, Valid: parent != 0}})
	require.NoError(t, err)
	return id
}

// boardTarget adds a target on a fresh workbench board.
func (f personalFixture) boardTarget(t *testing.T) int64 {
	t.Helper()
	wb := seedWorkbench(t, f.d, "acme")
	id, err := f.d.CreateTarget(db.Target{Text: "Board card", Status: "todo", Priority: "medium", Ownership: "mine",
		SourceType: "manual", WorkbenchID: sql.NullInt64{Int64: wb, Valid: true}})
	require.NoError(t, err)
	return id
}

func (f personalFixture) propose(t *testing.T, tool, args string) int64 {
	t.Helper()
	return f.proposeAs(t, targetsBinding(), tool, args)
}

func (f personalFixture) proposeAs(t *testing.T, b Binding, tool, args string) int64 {
	t.Helper()
	rc, err := f.reg.Propose(context.Background(), tool, json.RawMessage(args), b)
	require.NoError(t, err)
	require.Equal(t, "pending", rc.Status)
	return rc.ActionID
}

func (f personalFixture) refused(t *testing.T, tool, args, want string) {
	t.Helper()
	f.refusedAs(t, targetsBinding(), tool, args, want)
}

func (f personalFixture) refusedAs(t *testing.T, b Binding, tool, args, want string) {
	t.Helper()
	before := f.count(t, "agent_actions")
	_, err := f.reg.Propose(context.Background(), tool, json.RawMessage(args), b)
	var verr *ValidationError
	require.ErrorAs(t, err, &verr, "args %s", args)
	assert.Contains(t, verr.Msg, want)
	assert.Equal(t, before, f.count(t, "agent_actions"), "a refused proposal writes no row")
}

// approveApply is the owner's Approve then the apply.
func (f personalFixture) approveApply(t *testing.T, id int64) *db.AgentAction {
	t.Helper()
	ok, err := f.reg.Approve(context.Background(), id, nil)
	require.NoError(t, err)
	require.True(t, ok)
	row, err := f.reg.Apply(context.Background(), id)
	require.NoError(t, err)
	return row
}

func (f personalFixture) count(t *testing.T, table string) int {
	t.Helper()
	var n int
	require.NoError(t, f.d.QueryRow(`SELECT COUNT(*) FROM `+table).Scan(&n))
	return n
}

func (f personalFixture) get(t *testing.T, id int64) *db.Target {
	t.Helper()
	tg, err := f.d.GetTargetByID(int(id))
	require.NoError(t, err)
	return tg
}

func (f personalFixture) parentOf(t *testing.T, id int64) int64 {
	t.Helper()
	return f.get(t, id).ParentID.Int64
}

// ownerMoves is the owner's Move to: id under parent (0 = top level).
func (f personalFixture) ownerMoves(t *testing.T, id, parent int64) {
	t.Helper()
	require.NoError(t, f.d.WithTx(func(tx *sql.Tx) error {
		return f.d.MovePersonalTargetTx(tx, id, sql.NullInt64{Int64: parent, Valid: parent != 0})
	}))
}

// parents is every target's parent (0 = top level), by target id.
func (f personalFixture) parents(t *testing.T) map[int64]int64 {
	t.Helper()
	rows, err := f.d.Query(`SELECT id, COALESCE(parent_id, 0) FROM targets`)
	require.NoError(t, err)
	defer rows.Close()
	out := map[int64]int64{}
	for rows.Next() {
		var id, parent int64
		require.NoError(t, rows.Scan(&id, &parent))
		out[id] = parent
	}
	require.NoError(t, rows.Err())
	return out
}

func (f personalFixture) storedArgs(t *testing.T, id int64) map[string]any {
	t.Helper()
	row, err := f.d.GetAgentAction(id)
	require.NoError(t, err)
	var out map[string]any
	require.NoError(t, json.Unmarshal([]byte(row.ArgsJSON), &out))
	return out
}

func personalResult(t *testing.T, row *db.AgentAction) map[string]any {
	t.Helper()
	var out map[string]any
	require.NoError(t, json.Unmarshal([]byte(row.ResultJSON), &out))
	return out
}

func TestAgent08_PersonalTargetsAreAlwaysAskOnTheChatsAndTargets(t *testing.T) {
	f := newPersonalFixture(t)
	for _, name := range []string{"create_personal_targets", "update_personal_target", "delete_personal_target"} {
		tool, ok := f.reg.Get(name)
		require.True(t, ok)
		assert.Equal(t, AccessWrite, tool.Access, name)
		assert.True(t, tool.AlwaysAsk, name)
		want := []string{"main", "target", "automation_editor", "inbox_tuning", "targets"}
		assert.Equal(t, want, tool.Surfaces, name)
		assert.Equal(t, want[:4], TrustSurfaces(tool), name)
		for _, s := range want {
			assert.ErrorIs(t, f.reg.SetTrust(name, s, TrustExecute), ErrAlwaysAsk, "%s on %s", name, s)
		}
		assert.ErrorIs(t, f.reg.SetTrust(name, TargetsSurface, TrustAsk), ErrSurfaceNotOffered, name)
	}
}

func TestAgent08_PersonalTargetsSetTrustRefusesTheTargetsSurface(t *testing.T) {
	// A plain (not AlwaysAsk) tool on the surface: the surface itself is no
	// trust place.
	d := openDB(t)
	reg := New(d)
	var executed []Call
	tool := newEchoTool(t, false, &executed)
	tool.Surfaces = []string{TargetsSurface}
	require.NoError(t, reg.Register(tool))
	assert.ErrorIs(t, reg.SetTrust("echo", TargetsSurface, TrustExecute), ErrSurfaceNotOffered)
	assert.Empty(t, TrustSurfaces(tool))
	// A stray execute row is never read there.
	require.NoError(t, d.SetToolTrust("echo", TargetsSurface, "execute"))
	rc, err := reg.Propose(context.Background(), "echo", json.RawMessage(`{"text":"hi","reason":"r"}`), Binding{Surface: TargetsSurface})
	require.NoError(t, err)
	assert.Equal(t, "pending", rc.Status)
	assert.Empty(t, executed)
}

func TestPersonalTargets_ProposeWritesNoTargetEvenWithExecuteTrust(t *testing.T) {
	bindings := []Binding{targetsBinding()}
	for _, chat := range AllChatSurfaces() {
		bindings = append(bindings, fullChatBinding(chat))
	}
	for _, b := range bindings {
		t.Run(b.Surface, func(t *testing.T) {
			f := newPersonalFixture(t)
			a := f.target(t, "Offer letter", "todo", 0)
			for _, name := range []string{"create_personal_targets", "update_personal_target", "delete_personal_target"} {
				require.NoError(t, f.d.SetToolTrust(name, b.Surface, "execute"))
			}
			before := f.count(t, "targets")

			ids := []int64{
				f.proposeAs(t, b, "create_personal_targets", `{"reason":"r","items":[{"text":"Hiring","move_ids":[`+fmt.Sprint(a)+`]}]}`),
				f.proposeAs(t, b, "update_personal_target", fmt.Sprintf(`{"reason":"r","target_id":%d,"text":"Renamed","status":"done"}`, a)),
				f.proposeAs(t, b, "delete_personal_target", fmt.Sprintf(`{"reason":"r","target_id":%d}`, a)),
			}
			for _, id := range ids {
				row, err := f.d.GetAgentAction(id)
				require.NoError(t, err)
				assert.Equal(t, "pending", row.Status)
				assert.Equal(t, "ask", row.TrustAtCreate)
				assert.Equal(t, b.Surface, row.Surface)
				assert.Equal(t, b.ContextType, row.ContextType)
				assert.Equal(t, b.ContextID, row.ContextID)
			}
			assert.Equal(t, before, f.count(t, "targets"))
			got := f.get(t, a)
			assert.Equal(t, "Offer letter", got.Text)
			assert.Equal(t, "todo", got.Status)
			assert.False(t, got.ParentID.Valid)
		})
	}
}

// Every full chat proposes each of the three changes; only the owner's
// Approve writes it.
func TestAgent08_PersonalTargetsFromAChatWaitForApprove(t *testing.T) {
	type seeded struct{ moved, folder int64 }
	cases := []struct {
		tool string
		args func(seeded) string
		want func(*testing.T, personalFixture, seeded, *db.AgentAction)
	}{
		{"create_personal_targets",
			func(s seeded) string {
				return fmt.Sprintf(`{"reason":"r","items":[{"key":"h","text":"Hiring","move_ids":[%d]}]}`, s.moved)
			},
			func(t *testing.T, f personalFixture, s seeded, row *db.AgentAction) {
				created := personalResult(t, row)["created"].(map[string]any)
				hiring := int64(created["h"].(float64))
				assert.Equal(t, "Hiring", f.get(t, hiring).Text)
				assert.Equal(t, hiring, f.parentOf(t, s.moved))
			}},
		{"update_personal_target",
			func(s seeded) string {
				return fmt.Sprintf(`{"reason":"r","target_id":%d,"text":"Signed offer","parent_id":%d}`, s.moved, s.folder)
			},
			func(t *testing.T, f personalFixture, s seeded, _ *db.AgentAction) {
				assert.Equal(t, "Signed offer", f.get(t, s.moved).Text)
				assert.Equal(t, s.folder, f.parentOf(t, s.moved))
			}},
		{"delete_personal_target",
			func(s seeded) string { return fmt.Sprintf(`{"reason":"r","target_id":%d}`, s.moved) },
			func(t *testing.T, f personalFixture, s seeded, _ *db.AgentAction) {
				_, err := f.d.GetTargetByID(int(s.moved))
				assert.ErrorIs(t, err, sql.ErrNoRows)
			}},
	}
	for _, chat := range AllChatSurfaces() {
		for _, tc := range cases {
			t.Run(chat+"/"+tc.tool, func(t *testing.T) {
				f := newPersonalFixture(t)
				s := seeded{moved: f.target(t, "Offer letter", "todo", 0), folder: f.target(t, "Folder", "todo", 0)}
				before := f.parents(t)

				id := f.proposeAs(t, fullChatBinding(chat), tc.tool, tc.args(s))
				row, err := f.d.GetAgentAction(id)
				require.NoError(t, err)
				assert.Equal(t, "pending", row.Status)
				assert.Equal(t, "ask", row.TrustAtCreate)
				assert.Equal(t, chat, row.Surface)
				assert.Equal(t, before, f.parents(t), "nothing created, moved or deleted before Approve")
				assert.Equal(t, "Offer letter", f.get(t, s.moved).Text)

				row = f.approveApply(t, id)
				require.Equal(t, "applied", row.Status, row.Error)
				tc.want(t, f, s, row)
			})
		}
	}
}

// The chat or the Mac closed after the proposal: the row waits in the
// database, and a new process approves and applies it.
func TestPersonalTargets_ChatProposalAppliesAfterRestart(t *testing.T) {
	f := newPersonalFixture(t)
	id := f.proposeAs(t, fullChatBinding("main"), "create_personal_targets", `{"reason":"r","items":[{"text":"Hiring"}]}`)

	restarted := personalFixture{d: f.d, reg: personalRegistry(t, f.d)}
	row := restarted.approveApply(t, id)
	require.Equal(t, "applied", row.Status, row.Error)
	created := personalResult(t, row)["created"].(map[string]any)
	assert.Equal(t, "Hiring", f.get(t, int64(created["0"].(float64))).Text)
}

func TestPersonalTargets_ChatProposalLosesToTheOwnersEdit(t *testing.T) {
	f := newPersonalFixture(t)
	a := f.target(t, "Offer letter", "todo", 0)
	id := f.proposeAs(t, fullChatBinding("main"), "update_personal_target",
		fmt.Sprintf(`{"reason":"r","target_id":%d,"text":"Signed offer"}`, a))
	_, err := f.d.Exec(`UPDATE targets SET text = 'The owner''s title' WHERE id = ?`, a)
	require.NoError(t, err)

	row := f.approveApply(t, id)
	assert.Equal(t, "failed", row.Status)
	assert.Contains(t, row.Error, "the target changed since the proposal")
	assert.Equal(t, "The owner's title", f.get(t, a).Text)
}

// A chat bound to a workbench reads that board only, so it has no personal
// ids to move; a board id is refused, and a plain create makes a personal
// target, never a board one.
func TestPersonalTargets_InAChatBoundToAWorkbench(t *testing.T) {
	f := newPersonalFixture(t)
	require.NoError(t, f.reg.Register(NewListTargets()))
	board := f.boardTarget(t)
	f.target(t, "Offer letter", "todo", 0)
	wb := f.get(t, board).WorkbenchID.Int64
	b := fullChatBinding("main")
	b.WorkbenchIDFunc = func() (int64, error) { return wb, nil }

	list, err := f.reg.CallRead(context.Background(), "list_targets", json.RawMessage(`{}`), b)
	require.NoError(t, err)
	targets, ok := list.([]db.Target)
	require.True(t, ok, "%T", list)
	require.Len(t, targets, 1, "the board card only, never the personal target")
	assert.Equal(t, board, int64(targets[0].ID))

	f.refusedAs(t, b, "create_personal_targets",
		fmt.Sprintf(`{"reason":"r","items":[{"text":"X","move_ids":[%d]}]}`, board), "is on a workbench board")

	row := f.approveApply(t, f.proposeAs(t, b, "create_personal_targets", `{"reason":"r","items":[{"text":"Hiring"}]}`))
	require.Equal(t, "applied", row.Status, row.Error)
	created := personalResult(t, row)["created"].(map[string]any)
	assert.False(t, f.get(t, int64(created["0"].(float64))).WorkbenchID.Valid, "a personal target")
}

func TestPersonalTargets_RefuseWorkbenchTargets(t *testing.T) {
	for _, b := range []Binding{targetsBinding(), fullChatBinding("main")} {
		t.Run(b.Surface, func(t *testing.T) {
			f := newPersonalFixture(t)
			board := f.boardTarget(t)
			mine := f.target(t, "Mine", "todo", 0)
			const want = "is on a workbench board"
			f.refusedAs(t, b, "create_personal_targets", fmt.Sprintf(`{"reason":"r","items":[{"text":"X","parent_id":%d}]}`, board), want)
			f.refusedAs(t, b, "create_personal_targets", fmt.Sprintf(`{"reason":"r","items":[{"text":"X","move_ids":[%d]}]}`, board), want)
			f.refusedAs(t, b, "update_personal_target", fmt.Sprintf(`{"reason":"r","target_id":%d,"text":"Y"}`, board), want)
			f.refusedAs(t, b, "update_personal_target", fmt.Sprintf(`{"reason":"r","target_id":%d,"parent_id":%d}`, mine, board), want)
			f.refusedAs(t, b, "delete_personal_target", fmt.Sprintf(`{"reason":"r","target_id":%d}`, board), want)
		})
	}
}

// A create compares the parents of its move_ids with the ones stored at the
// proposal (was_parents): a target moved while the card waited fails the
// whole create, and the owner's move stays.
func TestPersonalTargets_CreateLosesToTheOwnersMove(t *testing.T) {
	// proposeMove proposes a new folder taking ids in.
	proposeMove := func(t *testing.T, f personalFixture, folder string, ids ...int64) int64 {
		t.Helper()
		moves, err := json.Marshal(ids)
		require.NoError(t, err)
		return f.proposeAs(t, fullChatBinding("main"), "create_personal_targets",
			fmt.Sprintf(`{"reason":"r","items":[{"key":"f","text":%q,"move_ids":%s}]}`, folder, moves))
	}
	// failsWhole applies proposal id and asserts it wrote nothing, naming moved.
	failsWhole := func(t *testing.T, f personalFixture, id, moved int64) {
		t.Helper()
		before := f.parents(t)
		row := f.approveApply(t, id)
		assert.Equal(t, "failed", row.Status)
		assert.Contains(t, row.Error, "the target changed since the proposal")
		assert.Contains(t, row.Error, fmt.Sprintf("(target %d)", moved))
		assert.Contains(t, row.Error, "ask for a new proposal")
		assert.Equal(t, before, f.parents(t), "no target created, no parent changed")
	}

	t.Run("moved", func(t *testing.T) {
		f := newPersonalFixture(t)
		still := f.target(t, "Interview loop", "todo", 0)
		a := f.target(t, "Offer letter", "todo", 0)
		owners := f.target(t, "Owner's folder", "todo", 0)
		id := proposeMove(t, f, "Hiring", still, a)
		f.ownerMoves(t, a, owners)
		failsWhole(t, f, id, a)
		assert.Equal(t, owners, f.parentOf(t, a), "the owner's move stays")
	})
	t.Run("moved_back", func(t *testing.T) {
		f := newPersonalFixture(t)
		old := f.target(t, "Old folder", "todo", 0)
		a := f.target(t, "Offer letter", "todo", old)
		id := proposeMove(t, f, "Hiring", a)
		f.ownerMoves(t, a, 0)
		f.ownerMoves(t, a, old)
		row := f.approveApply(t, id)
		require.Equal(t, "applied", row.Status, row.Error)
		created := personalResult(t, row)["created"].(map[string]any)
		assert.Equal(t, int64(created["f"].(float64)), f.parentOf(t, a))
	})
	t.Run("second_proposal", func(t *testing.T) {
		f := newPersonalFixture(t)
		a := f.target(t, "Offer letter", "todo", 0)
		first, second := proposeMove(t, f, "Hiring", a), proposeMove(t, f, "Paperwork", a)
		row := f.approveApply(t, first)
		require.Equal(t, "applied", row.Status, row.Error)
		failsWhole(t, f, second, a)
	})
	t.Run("old_parent_deleted", func(t *testing.T) {
		f := newPersonalFixture(t)
		old := f.target(t, "Old folder", "todo", 0)
		a := f.target(t, "Offer letter", "todo", old)
		id := proposeMove(t, f, "Hiring", a)
		del := f.approveApply(t, f.proposeAs(t, fullChatBinding("main"), "delete_personal_target",
			fmt.Sprintf(`{"reason":"r","target_id":%d}`, old)))
		require.Equal(t, "applied", del.Status, del.Error)
		failsWhole(t, f, id, a)
		assert.Zero(t, f.parentOf(t, a), "at the top level")
	})
	t.Run("parent_and_child_in_one_call", func(t *testing.T) {
		f := newPersonalFixture(t)
		p := f.target(t, "Hiring", "todo", 0)
		c := f.target(t, "Offer letter", "todo", p)
		row := f.approveApply(t, f.proposeAs(t, fullChatBinding("main"), "create_personal_targets", fmt.Sprintf(
			`{"reason":"r","items":[{"key":"a","text":"Team","move_ids":[%d]},{"key":"b","text":"Paperwork","move_ids":[%d]}]}`, p, c)))
		require.Equal(t, "applied", row.Status, row.Error)
		created := personalResult(t, row)["created"].(map[string]any)
		assert.Equal(t, int64(created["a"].(float64)), f.parentOf(t, p))
		assert.Equal(t, int64(created["b"].(float64)), f.parentOf(t, c))
	})
	t.Run("row_without_was_parents", func(t *testing.T) {
		f := newPersonalFixture(t)
		a := f.target(t, "Offer letter", "todo", 0)
		owners := f.target(t, "Owner's folder", "todo", 0)
		id := proposeMove(t, f, "Hiring", a)
		_, err := f.d.Exec(`UPDATE agent_actions SET args_json = json_remove(args_json, '$.was_parents') WHERE id = ?`, id)
		require.NoError(t, err)
		f.ownerMoves(t, a, owners)
		row := f.approveApply(t, id)
		require.Equal(t, "applied", row.Status, row.Error)
		created := personalResult(t, row)["created"].(map[string]any)
		assert.Equal(t, int64(created["f"].(float64)), f.parentOf(t, a))
	})
}

func TestPersonalTargets_CreateLimits(t *testing.T) {
	f := newPersonalFixture(t)
	items := make([]string, 31)
	for i := range items {
		items[i] = fmt.Sprintf(`{"text":"T%d"}`, i)
	}
	f.refused(t, "create_personal_targets", `{"reason":"r","items":[`+strings.Join(items, ",")+`]}`, "items must hold 1 to 30")
	// 30 is fine.
	f.propose(t, "create_personal_targets", `{"reason":"r","items":[`+strings.Join(items[:30], ",")+`]}`)

	moves := make([]string, 31)
	for i := range moves {
		moves[i] = fmt.Sprint(f.target(t, fmt.Sprintf("M%d", i), "todo", 0))
	}
	f.refused(t, "create_personal_targets", `{"reason":"r","items":[{"text":"F","move_ids":[`+strings.Join(moves, ",")+`]}]}`,
		"move_ids holds at most 30")
	f.propose(t, "create_personal_targets", `{"reason":"r","items":[{"text":"F","move_ids":[`+strings.Join(moves[:30], ",")+`]}]}`)

	f.refused(t, "create_personal_targets", `{"reason":"r","items":[{"text":"`+strings.Repeat("я", 201)+`"}]}`, "at most 200 characters")
	f.propose(t, "create_personal_targets", `{"reason":"r","items":[{"text":"`+strings.Repeat("я", 200)+`"}]}`)
}

func TestPersonalTargets_UpdateRefusesStatusesAndLongText(t *testing.T) {
	f := newPersonalFixture(t)
	a := f.target(t, "A", "todo", 0)
	for _, s := range []string{"snoozed", "in_review"} {
		f.refused(t, "update_personal_target", fmt.Sprintf(`{"reason":"r","target_id":%d,"status":%q}`, a, s), "invalid status")
	}
	f.refused(t, "update_personal_target", fmt.Sprintf(`{"reason":"r","target_id":%d,"text":%q}`, a, strings.Repeat("я", 201)),
		"at most 200 characters")
	f.refused(t, "update_personal_target", fmt.Sprintf(`{"reason":"r","target_id":%d}`, a), "give at least one of")
}

func TestPersonalTargets_CycleRefusedAtPropose(t *testing.T) {
	f := newPersonalFixture(t)
	root := f.target(t, "Root", "todo", 0)
	mid := f.target(t, "Mid", "todo", root)
	leaf := f.target(t, "Leaf", "todo", mid)

	f.refused(t, "update_personal_target", fmt.Sprintf(`{"reason":"r","target_id":%d,"parent_id":%d}`, root, leaf), "cannot move under")
	f.refused(t, "update_personal_target", fmt.Sprintf(`{"reason":"r","target_id":%d,"parent_id":%d}`, root, root), "own parent")
	// A new item under leaf taking root (an ancestor of its parent) in.
	f.refused(t, "create_personal_targets",
		fmt.Sprintf(`{"reason":"r","items":[{"text":"F","parent_id":%d,"move_ids":[%d]}]}`, leaf, root), "under itself")
	// The same through a parent_key chain.
	f.refused(t, "create_personal_targets",
		fmt.Sprintf(`{"reason":"r","items":[{"key":"a","text":"A","parent_id":%d},{"text":"B","parent_key":"a","move_ids":[%d]}]}`, leaf, mid),
		"under itself")
	// The item's own parent as a move id.
	f.refused(t, "create_personal_targets",
		fmt.Sprintf(`{"reason":"r","items":[{"text":"F","parent_id":%d,"move_ids":[%d]}]}`, mid, mid), "under itself")
}

func TestPersonalTargets_CreateWithParentKeyAndMoves(t *testing.T) {
	f := newPersonalFixture(t)
	a := f.target(t, "Offer letter", "done", 0)
	b := f.target(t, "Interview loop", "todo", 0)
	c := f.target(t, "Onboarding", "todo", 0)

	id := f.propose(t, "create_personal_targets", fmt.Sprintf(`{"reason":"grouping","items":[
		{"key":"h","text":"Hiring","tags":["team"],"move_ids":[%d,%d]},
		{"text":"Day one","parent_key":"h","move_ids":[%d]}]}`, a, b, c))
	row := f.approveApply(t, id)
	require.Equal(t, "applied", row.Status, row.Error)
	created := personalResult(t, row)["created"].(map[string]any)
	hiring, dayOne := int64(created["h"].(float64)), int64(created["1"].(float64))

	h := f.get(t, hiring)
	assert.Equal(t, "Hiring", h.Text)
	assert.False(t, h.WorkbenchID.Valid, "a personal target")
	assert.False(t, h.ParentID.Valid)
	assert.JSONEq(t, `["team"]`, h.Tags)
	assert.Equal(t, hiring, f.parentOf(t, dayOne))
	assert.Equal(t, hiring, f.parentOf(t, a))
	assert.Equal(t, hiring, f.parentOf(t, b))
	assert.Equal(t, dayOne, f.parentOf(t, c))
}

func TestPersonalTargets_CreateIsAllOrNothing(t *testing.T) {
	f := newPersonalFixture(t)
	a := f.target(t, "A", "todo", 0)
	gone := f.target(t, "Gone", "todo", 0)
	id := f.propose(t, "create_personal_targets", fmt.Sprintf(`{"reason":"r","items":[
		{"key":"f","text":"Folder","move_ids":[%d]},
		{"text":"Second","parent_key":"f","move_ids":[%d]}]}`, a, gone))
	require.NoError(t, f.d.DeleteTarget(int(gone)))
	before := f.count(t, "targets")

	row := f.approveApply(t, id)
	assert.Equal(t, "failed", row.Status)
	assert.Contains(t, row.Error, "no longer exists")
	assert.Equal(t, before, f.count(t, "targets"), "no created row")
	assert.False(t, f.get(t, a).ParentID.Valid, "no moved row")
}

func TestPersonalTargets_CyclicAtApplyFailsAndLeavesTheTree(t *testing.T) {
	f := newPersonalFixture(t)
	a := f.target(t, "A", "todo", 0)
	b := f.target(t, "B", "todo", 0)
	aUnderB := f.propose(t, "update_personal_target", fmt.Sprintf(`{"reason":"r","target_id":%d,"parent_id":%d}`, a, b))
	bUnderA := f.propose(t, "update_personal_target", fmt.Sprintf(`{"reason":"r","target_id":%d,"parent_id":%d}`, b, a))
	require.Equal(t, "applied", f.approveApply(t, aUnderB).Status)

	row := f.approveApply(t, bUnderA)
	assert.Equal(t, "failed", row.Status)
	assert.Contains(t, row.Error, "under itself")
	assert.Equal(t, b, f.parentOf(t, a))
	assert.False(t, f.get(t, b).ParentID.Valid, "the tree is unchanged")

	// The same through a create's move_ids: a folder under a, taking b in,
	// after b... is a's parent now.
	c := f.target(t, "C", "todo", 0)
	folder := f.propose(t, "create_personal_targets", fmt.Sprintf(`{"reason":"r","items":[{"text":"F","parent_id":%d,"move_ids":[%d]}]}`, c, b))
	moveC := f.propose(t, "update_personal_target", fmt.Sprintf(`{"reason":"r","target_id":%d,"parent_id":%d}`, c, a))
	require.Equal(t, "applied", f.approveApply(t, moveC).Status)
	before := f.count(t, "targets")
	row = f.approveApply(t, folder)
	assert.Equal(t, "failed", row.Status)
	assert.Equal(t, before, f.count(t, "targets"))
	assert.False(t, f.get(t, b).ParentID.Valid)
}

func TestPersonalTargets_DeleteFailsWhenChildrenChanged(t *testing.T) {
	f := newPersonalFixture(t)
	p := f.target(t, "Old idea", "todo", 0)
	f.target(t, "Child", "todo", p)
	id := f.propose(t, "delete_personal_target", fmt.Sprintf(`{"reason":"r","target_id":%d}`, p))
	f.target(t, "Late child", "todo", p)

	row := f.approveApply(t, id)
	assert.Equal(t, "failed", row.Status)
	assert.Contains(t, row.Error, "the target's sub-targets changed since the proposal")
	assert.Equal(t, "Old idea", f.get(t, p).Text, "nothing deleted")
}

func TestPersonalTargets_DeleteMovesChildrenToTopAndRecomputesParent(t *testing.T) {
	f := newPersonalFixture(t)
	gp := f.target(t, "Grandparent", "todo", 0)
	f.target(t, "Done sibling", "done", gp)
	p := f.target(t, "Old idea", "todo", gp)
	c1 := f.target(t, "C1", "todo", p)
	c2 := f.target(t, "C2", "todo", p)
	require.InDelta(t, 0.5, f.get(t, gp).Progress, 1e-9)

	id := f.propose(t, "delete_personal_target", fmt.Sprintf(`{"reason":"r","target_id":%d}`, p))
	args := f.storedArgs(t, id)
	assert.Equal(t, []any{float64(c1), float64(c2)}, args["children"])
	assert.Equal(t, map[string]any{fmt.Sprint(p): "Old idea", fmt.Sprint(c1): "C1", fmt.Sprint(c2): "C2"}, args["titles"])

	row := f.approveApply(t, id)
	require.Equal(t, "applied", row.Status, row.Error)
	assert.Equal(t, map[string]any{"target_id": float64(p)}, personalResult(t, row))
	_, err := f.d.GetTargetByID(int(p))
	assert.ErrorIs(t, err, sql.ErrNoRows)
	assert.False(t, f.get(t, c1).ParentID.Valid)
	assert.False(t, f.get(t, c2).ParentID.Valid)
	assert.InDelta(t, 1.0, f.get(t, gp).Progress, 1e-9, "the deleted target's parent recomputed")
}

func TestPersonalTargets_UpdateStatusIsTheAgents(t *testing.T) {
	f := newPersonalFixture(t)
	p := f.target(t, "Parent", "todo", 0)
	a := f.target(t, "A", "todo", p)
	// A personal target's status claim is dropped by trigger
	// targets_status_actor_reset_au right after the write; this one records
	// what the write carried.
	_, err := f.d.Exec(`CREATE TABLE status_actor_log (actor TEXT);
		CREATE TRIGGER status_actor_log_bu BEFORE UPDATE OF status ON targets
		BEGIN INSERT INTO status_actor_log VALUES (NEW.status_actor); END;`)
	require.NoError(t, err)
	id := f.propose(t, "update_personal_target", fmt.Sprintf(`{"reason":"r","target_id":%d,"status":"done","priority":"high","tags":["x"],"due":"2030-01-02"}`, a))
	row := f.approveApply(t, id)
	require.Equal(t, "applied", row.Status, row.Error)
	got := f.get(t, a)
	assert.Equal(t, "done", got.Status)
	assert.Equal(t, "high", got.Priority)
	assert.JSONEq(t, `["x"]`, got.Tags)
	assert.Equal(t, "2030-01-02", got.DueDate)
	var actors string
	require.NoError(t, f.d.QueryRow(`SELECT group_concat(COALESCE(actor, '<none>'), ',') FROM status_actor_log`).Scan(&actors))
	assert.Equal(t, "agent", actors, "one status write, claimed by the agent")
	assert.InDelta(t, 1.0, f.get(t, p).Progress, 1e-9, "the status rolls up")
}

func TestPersonalTargets_ClosedTargetIsAValidParent(t *testing.T) {
	f := newPersonalFixture(t)
	closed := f.target(t, "Archive", "dismissed", 0)
	a := f.target(t, "A", "todo", 0)
	row := f.approveApply(t, f.propose(t, "update_personal_target", fmt.Sprintf(`{"reason":"r","target_id":%d,"parent_id":%d}`, a, closed)))
	require.Equal(t, "applied", row.Status, row.Error)
	assert.Equal(t, closed, f.parentOf(t, a))

	row = f.approveApply(t, f.propose(t, "create_personal_targets", fmt.Sprintf(`{"reason":"r","items":[{"text":"New","parent_id":%d}]}`, closed)))
	require.Equal(t, "applied", row.Status, row.Error)

	// And back to the top level.
	row = f.approveApply(t, f.propose(t, "update_personal_target", fmt.Sprintf(`{"reason":"r","target_id":%d,"parent_id":0}`, a)))
	require.Equal(t, "applied", row.Status, row.Error)
	assert.False(t, f.get(t, a).ParentID.Valid)
}

func TestPersonalTargets_CreateUnderParentRecomputesItsProgress(t *testing.T) {
	f := newPersonalFixture(t)
	p := f.target(t, "Parent", "todo", 0)
	f.target(t, "Done child", "done", p)
	require.InDelta(t, 1.0, f.get(t, p).Progress, 1e-9)
	row := f.approveApply(t, f.propose(t, "create_personal_targets", fmt.Sprintf(`{"reason":"r","items":[{"text":"New","parent_id":%d}]}`, p)))
	require.Equal(t, "applied", row.Status, row.Error)
	assert.InDelta(t, 0.5, f.get(t, p).Progress, 1e-9)
}

func TestPersonalTargets_StoredDisplayKeysAreWatchtowers(t *testing.T) {
	f := newPersonalFixture(t)
	p := f.target(t, "Hiring", "todo", 0)
	a := f.target(t, "Q1 stuff", "todo", 0)
	forged := `"titles":{"1":"forged"},"client":"forged"`

	upd := f.propose(t, "update_personal_target", fmt.Sprintf(
		`{"reason":"r","target_id":%d,"text":"Q1 planning","status":"done","parent_id":%d,"was":{"text":"forged"},%s}`, a, p, forged))
	args := f.storedArgs(t, upd)
	assert.Equal(t, map[string]any{fmt.Sprint(a): "Q1 stuff", fmt.Sprint(p): "Hiring"}, args["titles"])
	assert.Equal(t, map[string]any{"text": "Q1 stuff", "status": "todo", "parent_id": float64(0)}, args["was"])
	assert.Equal(t, "Claude Code", args["client"])

	crt := f.propose(t, "create_personal_targets", fmt.Sprintf(`{"reason":"r","items":[{"text":"F","move_ids":[%d]}],%s}`, a, forged))
	args = f.storedArgs(t, crt)
	assert.Equal(t, map[string]any{fmt.Sprint(a): "Q1 stuff"}, args["titles"])
	assert.Equal(t, "Claude Code", args["client"])

	// was_parents is a guard: a forged one never reaches Execute.
	nested := f.target(t, "Offer letter", "todo", a)
	crt = f.propose(t, "create_personal_targets", fmt.Sprintf(
		`{"reason":"r","items":[{"text":"F","move_ids":[%d,%d]}],"was_parents":{"1":999}}`, p, nested))
	assert.Equal(t, map[string]any{fmt.Sprint(p): float64(0), fmt.Sprint(nested): float64(a)}, f.storedArgs(t, crt)["was_parents"])

	del := f.propose(t, "delete_personal_target", fmt.Sprintf(`{"reason":"r","target_id":%d,"children":[999],%s}`, p, forged))
	args = f.storedArgs(t, del)
	assert.Equal(t, []any{}, args["children"])
	assert.Equal(t, map[string]any{fmt.Sprint(p): "Hiring"}, args["titles"])

	// The client name is clipped to 40 characters; none is stored without one.
	b := targetsBinding()
	b.ClientName = strings.Repeat("ж", 50)
	rc, err := f.reg.Propose(context.Background(), "delete_personal_target", json.RawMessage(fmt.Sprintf(`{"reason":"r","target_id":%d,"client":"x"}`, p)), b)
	require.NoError(t, err)
	assert.Equal(t, strings.Repeat("ж", 40), f.storedArgs(t, rc.ActionID)["client"])
	b.ClientName = ""
	rc, err = f.reg.Propose(context.Background(), "delete_personal_target", json.RawMessage(fmt.Sprintf(`{"reason":"r","target_id":%d,"client":"x"}`, p)), b)
	require.NoError(t, err)
	assert.NotContains(t, f.storedArgs(t, rc.ActionID), "client")
}

func TestPersonalTargets_UpdateFailsWhenRenamedSinceProposal(t *testing.T) {
	f := newPersonalFixture(t)
	a := f.target(t, "Q1 stuff", "todo", 0)
	first := f.propose(t, "update_personal_target", fmt.Sprintf(`{"reason":"r","target_id":%d,"text":"Q1 planning"}`, a))
	second := f.propose(t, "update_personal_target", fmt.Sprintf(`{"reason":"r","target_id":%d,"text":"Q1 roadmap","status":"done"}`, a))
	require.Equal(t, "applied", f.approveApply(t, first).Status)

	row := f.approveApply(t, second)
	assert.Equal(t, "failed", row.Status)
	assert.Contains(t, row.Error, "the target changed since the proposal")
	got := f.get(t, a)
	assert.Equal(t, "Q1 planning", got.Text)
	assert.Equal(t, "todo", got.Status, "nothing of the stale proposal written")
}

func TestPersonalTargets_DueRoundTripsInOwnerLocalTime(t *testing.T) {
	f := newPersonalFixture(t)
	a := f.target(t, "A", "todo", 0)
	row := f.approveApply(t, f.propose(t, "update_personal_target", fmt.Sprintf(`{"reason":"r","target_id":%d,"due":"2030-01-02T09:30"}`, a)))
	require.Equal(t, "applied", row.Status, row.Error)
	stored, err := ownerLocalDueToUTC("2030-01-02T09:30")
	require.NoError(t, err)
	assert.Equal(t, stored, f.get(t, a).DueDate)

	// The next proposal's was holds it as the owner wrote it, and applies.
	id := f.propose(t, "update_personal_target", fmt.Sprintf(`{"reason":"r","target_id":%d,"due":""}`, a))
	assert.Equal(t, map[string]any{"due": "2030-01-02T09:30"}, f.storedArgs(t, id)["was"])
	row = f.approveApply(t, id)
	require.Equal(t, "applied", row.Status, row.Error)
	assert.Empty(t, f.get(t, a).DueDate)
}

func TestPersonalTargets_NumericKeyRefused(t *testing.T) {
	f := newPersonalFixture(t)
	// "1" would name the unkeyed second item's result too.
	f.refused(t, "create_personal_targets", `{"reason":"r","items":[{"key":"1","text":"A"},{"text":"B"}]}`, "must not be a plain number")
	f.refused(t, "create_personal_targets", `{"reason":"r","items":[{"key":"0","text":"A"}]}`, "must not be a plain number")

	row := f.approveApply(t, f.propose(t, "create_personal_targets", `{"reason":"r","items":[{"key":"k1","text":"A"},{"text":"B"}]}`))
	require.Equal(t, "applied", row.Status, row.Error)
	created := personalResult(t, row)["created"].(map[string]any)
	assert.Len(t, created, 2)
	assert.Contains(t, created, "k1")
	assert.Contains(t, created, "1")
}

func TestPersonalTargets_ParentErrorNamesTheArgument(t *testing.T) {
	assert.Equal(t, "items[2].parent_key", parentFieldOf(2, personalTargetItem{ParentKey: "a"}))
	assert.Equal(t, "items[0].parent_id", parentFieldOf(0, personalTargetItem{ParentID: 7}))
	err := personalApplyError(parentFieldOf(1, personalTargetItem{ParentKey: "a"}), 5, fmt.Errorf("x: %w", sql.ErrNoRows))
	assert.Contains(t, err.Error(), "items[1].parent_key")
}

func TestPersonalTargets_BlankIntentRefused(t *testing.T) {
	f := newPersonalFixture(t)
	a := f.target(t, "A", "todo", 0)
	f.refused(t, "update_personal_target", fmt.Sprintf(`{"reason":"r","target_id":%d,"intent":"   "}`, a), "intent must not be blank")
	f.refused(t, "update_personal_target", fmt.Sprintf(`{"reason":"r","target_id":%d,"text":"B","intent":"\t"}`, a), "intent must not be blank")
}

func TestPersonalTargets_NullParentRefused(t *testing.T) {
	f := newPersonalFixture(t)
	a := f.target(t, "A", "todo", 0)
	tool, ok := f.reg.Get("update_personal_target")
	require.True(t, ok)
	raw, err := json.Marshal(tool.InputSchema.Properties["parent_id"].Description)
	require.NoError(t, err)
	assert.Contains(t, string(raw), "0 moves it to the top level")
	f.refused(t, "update_personal_target", fmt.Sprintf(`{"reason":"r","target_id":%d,"parent_id":null}`, a), "null is not accepted")
	f.refused(t, "update_personal_target", fmt.Sprintf(`{"reason":"r","target_id":%d,"text":"B","parent_id":null}`, a), "null is not accepted")
}

// TestAgent05_CreatePersonalTargetsReclaimDoesNotDuplicate: an apply whose
// transaction committed but whose row stayed `executing` (the process died)
// and is then reclaimed (`actions apply --force`: failed, then Apply again)
// creates nothing twice and moves nothing twice — Execute returns the
// first apply's ids, and a move the owner made since stays.
func TestAgent05_CreatePersonalTargetsReclaimDoesNotDuplicate(t *testing.T) {
	f := newPersonalFixture(t)
	a := f.target(t, "A", "todo", 0)
	b := f.target(t, "B", "todo", 0)
	elsewhere := f.target(t, "Elsewhere", "todo", 0)
	id := f.propose(t, "create_personal_targets", fmt.Sprintf(`{"reason":"r","items":[
		{"key":"f","text":"Folder","move_ids":[%d]},
		{"text":"Second","parent_key":"f","move_ids":[%d]}]}`, a, b))
	ok, err := f.reg.Approve(context.Background(), id, nil)
	require.NoError(t, err)
	require.True(t, ok)
	row, err := f.d.GetAgentAction(id)
	require.NoError(t, err)

	// The crashed apply: Execute committed, the row never left executing.
	first, err := executeCreatePersonalTargets(context.Background(), f.d,
		Call{ActionID: id, Args: json.RawMessage(row.ArgsJSON), Binding: targetsBinding()})
	require.NoError(t, err)
	_, err = f.d.Exec(`UPDATE agent_actions SET status = 'executing' WHERE id = ?`, id)
	require.NoError(t, err)
	created := first.(map[string]any)["created"].(map[string]int64)
	folder, second := created["f"], created["1"]
	// The owner moves b out of the new folder before the reclaim.
	require.NoError(t, f.d.WithTx(func(tx *sql.Tx) error {
		return f.d.MovePersonalTargetTx(tx, b, sql.NullInt64{Int64: elsewhere, Valid: true})
	}))
	before := f.count(t, "targets")

	// The reclaim: executing → failed, then the ordinary retry.
	reclaimed, err := f.d.TransitionAgentAction(id, []string{"executing"}, "failed", "", "reclaimed after an interrupted apply")
	require.NoError(t, err)
	require.True(t, reclaimed)
	row, err = f.reg.Apply(context.Background(), id)
	require.NoError(t, err)
	require.Equal(t, "applied", row.Status, row.Error)

	assert.Equal(t, before, f.count(t, "targets"), "no target created twice")
	assert.Equal(t, map[string]any{"f": float64(folder), "1": float64(second)},
		personalResult(t, row)["created"], "the first apply's ids")
	assert.Equal(t, folder, f.parentOf(t, a))
	assert.Equal(t, elsewhere, f.parentOf(t, b), "the owner's move since stays: nothing moved twice")
}

// Each create proposal gets a random proposal_id at propose (an agent's
// value is overwritten), and its items' source is keyed by it, never by
// the row id: another host's proposal whose row has this host's row id —
// row ids are each host's own — synced its items here, and this
// proposal's apply still creates its own.
func TestCreatePersonalTargets_SourceIsTheProposalsOwn(t *testing.T) {
	f := newPersonalFixture(t)
	id := f.propose(t, "create_personal_targets", `{"reason":"r","proposal_id":"agent-chosen","items":[{"text":"Mine"}]}`)
	proposal, _ := f.storedArgs(t, id)["proposal_id"].(string)
	require.Len(t, proposal, 36, "Watchtower's UUID")
	assert.NotEqual(t, "agent-chosen", proposal)
	other := f.propose(t, "create_personal_targets", `{"reason":"r","items":[{"text":"Other"}]}`)
	assert.NotEqual(t, proposal, f.storedArgs(t, other)["proposal_id"], "one per proposal")

	// Another host's proposal with the same row id: its own proposal_id.
	_, err := f.d.Exec(`INSERT INTO targets (text, period_start, period_end, source_type, source_id) VALUES ('theirs', '2026-12-01', '2026-12-31', 'chat', ?)`,
		db.PersonalItemSourceID("0b1c2d3e-0000-4000-8000-000000000001", 0))
	require.NoError(t, err)

	row := f.approveApply(t, id)
	require.Equal(t, "applied", row.Status, row.Error)
	created := personalResult(t, row)["created"].(map[string]any)
	mine := f.get(t, int64(created["0"].(float64)))
	assert.Equal(t, "Mine", mine.Text, "created here, not the synced row")
	assert.Equal(t, "personal_targets:"+proposal+":0", mine.SourceID)
}

// A registry-less Execute (no action id) creates its items without an
// action source, so two such calls never collide in the unique index.
func TestCreatePersonalTargets_NoActionIDCreatesPlainRows(t *testing.T) {
	f := newPersonalFixture(t)
	args := json.RawMessage(`{"reason":"r","items":[{"text":"One"},{"text":"Two"}]}`)
	for range 2 {
		_, err := executeCreatePersonalTargets(context.Background(), f.d, Call{Args: args})
		require.NoError(t, err)
	}
	assert.Equal(t, 4, f.count(t, "targets"))
}

// Tags and due dates are refused at propose when the card could not show
// them as they are: a tag with a comma (the card comma-joins tags), an
// empty or over-long tag, too many tags, a malformed due date.
func TestPersonalTargets_TagAndDueRefusals(t *testing.T) {
	f := newPersonalFixture(t)
	a := f.target(t, "A", "todo", 0)
	tooMany := make([]string, 21)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("%q", fmt.Sprintf("t%d", i))
	}
	for _, tc := range []struct{ tags, want string }{
		{`["a, b"]`, "has a comma"},
		{`[""]`, "tags entry"},
		{`["` + strings.Repeat("x", 51) + `"]`, "at most 50 characters"},
		{`[` + strings.Join(tooMany, ",") + `]`, "at most 20 tags"},
	} {
		f.refused(t, "update_personal_target", fmt.Sprintf(`{"reason":"r","target_id":%d,"tags":%s}`, a, tc.tags), tc.want)
		f.refused(t, "create_personal_targets", fmt.Sprintf(`{"reason":"r","items":[{"text":"N","tags":%s}]}`, tc.tags), tc.want)
	}
	for _, due := range []string{"tomorrow", "2026-13-01", "2026-12-20T25:00"} {
		f.refused(t, "update_personal_target", fmt.Sprintf(`{"reason":"r","target_id":%d,"due":%q}`, a, due), "due must be")
		f.refused(t, "create_personal_targets", fmt.Sprintf(`{"reason":"r","items":[{"text":"N","due":%q}]}`, due), "due must be")
	}
}

// An intent is printed whole on the card, so it is capped at propose.
func TestPersonalTargets_IntentCap(t *testing.T) {
	f := newPersonalFixture(t)
	a := f.target(t, "A", "todo", 0)
	long := strings.Repeat("я", 1001)
	f.refused(t, "update_personal_target", fmt.Sprintf(`{"reason":"r","target_id":%d,"intent":%q}`, a, long), "intent must be at most 1000 characters")
	f.refused(t, "create_personal_targets", fmt.Sprintf(`{"reason":"r","items":[{"text":"N","intent":%q}]}`, long), "items[0].intent must be at most 1000")
	f.propose(t, "update_personal_target", fmt.Sprintf(`{"reason":"r","target_id":%d,"intent":%q}`, a, long[:len(long)-len("я")]))
	f.propose(t, "create_personal_targets", fmt.Sprintf(`{"reason":"r","items":[{"text":"N","intent":%q}]}`, long[:len(long)-len("я")]))
}

// parent_key refusals (final review m8c): an unknown key, a key of a later
// item, both parents, a key used twice — none may fall back to nesting the
// item under items[0] or the top level.
func TestPersonalTargets_ParentKeyRefusals(t *testing.T) {
	f := newPersonalFixture(t)
	p := f.target(t, "P", "todo", 0)
	f.refused(t, "create_personal_targets", `{"reason":"r","items":[{"key":"a","text":"A"},{"text":"B","parent_key":"nope"}]}`,
		`items[1].parent_key "nope" names no earlier item`)
	f.refused(t, "create_personal_targets", `{"reason":"r","items":[{"text":"A","parent_key":"b"},{"key":"b","text":"B"}]}`,
		`items[0].parent_key "b" names no earlier item`)
	f.refused(t, "create_personal_targets", `{"reason":"r","items":[{"key":"a","text":"A"},{"text":"B","parent_key":"a","parent_id":`+fmt.Sprint(p)+`}]}`,
		"items[1] has both parent_id and parent_key")
	f.refused(t, "create_personal_targets", `{"reason":"r","items":[{"key":"a","text":"A"},{"key":"a","text":"B"}]}`,
		`items[1].key "a" is used twice`)
	// An item naming itself is a forward key too.
	f.refused(t, "create_personal_targets", `{"reason":"r","items":[{"key":"a","text":"A","parent_key":"a"}]}`,
		`items[0].parent_key "a" names no earlier item`)
}

// The same target in two items' move_ids is refused (final review m8d):
// Execute would otherwise move it twice and the card show it twice.
func TestPersonalTargets_SameMoveIDInTwoItemsRefused(t *testing.T) {
	f := newPersonalFixture(t)
	a := f.target(t, "A", "todo", 0)
	f.refused(t, "create_personal_targets",
		fmt.Sprintf(`{"reason":"r","items":[{"text":"F","move_ids":[%d]},{"text":"G","move_ids":[%d]}]}`, a, a),
		fmt.Sprintf("items[1].move_ids: target %d is moved twice", a))
	f.refused(t, "create_personal_targets", fmt.Sprintf(`{"reason":"r","items":[{"text":"F","move_ids":[%d,%d]}]}`, a, a),
		fmt.Sprintf("items[0].move_ids: target %d is moved twice", a))
}

// A stale was.parent_id (final review m8b): the owner moved the target with
// Move to between the propose and the Approve, so the agent's move fails and
// never undoes the owner's.
func TestPersonalTargets_UpdateFailsWhenMovedSinceProposal(t *testing.T) {
	f := newPersonalFixture(t)
	a := f.target(t, "A", "todo", 0)
	b := f.target(t, "B", "todo", 0)
	c := f.target(t, "C", "todo", 0)
	id := f.propose(t, "update_personal_target", fmt.Sprintf(`{"reason":"r","target_id":%d,"parent_id":%d}`, a, b))
	assert.Equal(t, map[string]any{"parent_id": float64(0)}, f.storedArgs(t, id)["was"])
	require.NoError(t, f.d.WithTx(func(tx *sql.Tx) error {
		return f.d.MovePersonalTargetTx(tx, a, sql.NullInt64{Int64: c, Valid: true})
	}))

	row := f.approveApply(t, id)
	assert.Equal(t, "failed", row.Status)
	assert.Contains(t, row.Error, "the target changed since the proposal")
	assert.Equal(t, c, f.parentOf(t, a), "the owner's move stays")
}

// A delete records how many Watchman chats it takes with the target (final
// review m3), so the card can say so; the apply deletes them with it.
func TestPersonalTargets_DeleteRecordsItsWatchmanChats(t *testing.T) {
	f := newPersonalFixture(t)
	p := f.target(t, "Old idea", "todo", 0)
	plain := f.target(t, "Plain", "todo", 0)
	for range 2 {
		_, err := f.d.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at) VALUES ('', ?, ?, 1, 1)`,
			db.WatchmanGoalContextType, fmt.Sprint(p))
		require.NoError(t, err)
	}
	id := f.propose(t, "delete_personal_target", fmt.Sprintf(`{"reason":"r","target_id":%d,"chats":0}`, p))
	assert.Equal(t, float64(2), f.storedArgs(t, id)["chats"], "Watchtower's count, not the agent's")
	assert.NotContains(t, f.storedArgs(t, f.propose(t, "delete_personal_target", fmt.Sprintf(`{"reason":"r","target_id":%d}`, plain))), "chats")

	require.Equal(t, "applied", f.approveApply(t, id).Status)
	var left int
	require.NoError(t, f.d.QueryRow(`SELECT COUNT(*) FROM chat_conversations WHERE context_type = ?`, db.WatchmanGoalContextType).Scan(&left))
	assert.Zero(t, left, "the chats went with the target")
}

// The prompt only names the tools (its budget has no room for more), so the
// rules for their use live in the descriptions.
func TestPersonalTargets_DescriptionsCarryTheRules(t *testing.T) {
	for _, tool := range []*Tool{NewCreatePersonalTargets(), NewUpdatePersonalTarget()} {
		assert.Contains(t, tool.Description, "list_targets (brief, limit 200) first; if it returns 200", tool.Name)
		assert.Contains(t, tool.Description, "only with that status filter", tool.Name)
		assert.Contains(t, tool.Description, "if you need the id of a personal target, send the owner to the main chat", tool.Name)
	}
	assert.Contains(t, NewDeletePersonalTarget().Description, "To delete a parent you are emptying, call this only after its moves are applied.")
}

// Every key the schemas call "set by Watchtower" is a fact a chat tied to a
// workbench never reads back, or is known to say nothing of the list. A new
// one fails here until it is sorted.
func TestPersonalTargetFacts_CoverEveryKeyWatchtowerSets(t *testing.T) {
	for _, tool := range []*Tool{NewCreatePersonalTargets(), NewUpdatePersonalTarget(), NewDeletePersonalTarget()} {
		var set []string
		for name, prop := range tool.InputSchema.Properties {
			if strings.HasPrefix(prop.Description, "set by Watchtower") && name != "client" && name != "proposal_id" {
				set = append(set, name)
			}
		}
		assert.ElementsMatch(t, personalTargetFacts[tool.Name], set, tool.Name)
	}
	assert.Len(t, personalTargetFacts, len(personalTargetToolNames))
}

func TestHidePersonalTargetFacts(t *testing.T) {
	bound := Binding{WorkbenchID: 7}
	row := db.AgentAction{Tool: "delete_personal_target",
		ArgsJSON: `{"reason":"r","target_id":3,"children":[4],"chats":2,"titles":{"3":"Offer letter"},"client":"Claude Code"}`}
	require.True(t, HidePersonalTargetFacts(&row, bound))
	assert.JSONEq(t, `{"reason":"r","target_id":3,"client":"Claude Code"}`, row.ArgsJSON)

	torn := db.AgentAction{Tool: "update_personal_target", ArgsJSON: `{"titles":{"3":"Offer`}
	require.True(t, HidePersonalTargetFacts(&torn, bound))
	assert.Equal(t, `"hidden"`, torn.ArgsJSON, "args that do not parse are hidden whole")

	const other = `{"text":"x","titles":"the agent's own"}`
	row = db.AgentAction{Tool: "create_target", ArgsJSON: other}
	assert.False(t, HidePersonalTargetFacts(&row, bound))
	assert.Equal(t, other, row.ArgsJSON, "another tool's args stay")
}
