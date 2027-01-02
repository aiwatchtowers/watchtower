package mcp

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/tools"
)

// personalProposals is a personal target list and the three proposals one
// main chat made on it. secrets are the titles and the intent that reach the
// stored args only because Watchtower read them.
type personalProposals struct {
	database *db.DB
	wb       int64
	secrets  []string
	rows     []personalProposal
}

type personalProposal struct {
	id     int64
	tool   string
	sent   string
	facts  []string // the keys Watchtower filled from the list
	stored string   // args_json as the propose wrote it
}

// boundChat is the main chat's binding, its workbench read by resolve (nil =
// a chat tied to no workbench).
func boundChat(resolve func() (int64, error)) tools.Binding {
	return tools.Binding{Surface: "main", ConversationID: 1, ContextType: "main", ContextID: "1", WorkbenchIDFunc: resolve}
}

func (p personalProposals) bound() (int64, error) { return p.wb, nil }

func seedPersonalProposals(t *testing.T) personalProposals {
	t.Helper()
	p := personalProposals{database: seedDB(t)}
	var err error
	p.wb, err = p.database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	add := func(text, intent string, parent int64) int64 {
		id, err := p.database.CreateTarget(db.Target{Text: text, Intent: intent, Status: "todo", Priority: "medium",
			Ownership: "mine", SourceType: "manual", ParentID: sql.NullInt64{Int64: parent, Valid: parent != 0}})
		require.NoError(t, err)
		p.secrets = append(p.secrets, text)
		if intent != "" {
			p.secrets = append(p.secrets, intent)
		}
		return id
	}
	folder := add("Zebrafinch folder", "", 0)
	changed := add("Kestrel title", "Plover intent", 0)
	parent := add("Dunlin parent", "", 0)
	add("Dunlin child", "", parent)
	moved := add("Curlew moved", "", folder)

	p.rows = []personalProposal{
		{tool: "update_personal_target", facts: []string{"titles", "was"},
			sent: fmt.Sprintf(`{"reason":"clearer","target_id":%d,"intent":"The new intent","parent_id":%d}`, changed, folder)},
		{tool: "delete_personal_target", facts: []string{"titles", "children"},
			sent: fmt.Sprintf(`{"reason":"stale","target_id":%d}`, parent)},
		{tool: "create_personal_targets", facts: []string{"titles", "was_parents"},
			sent: fmt.Sprintf(`{"reason":"group them","items":[{"key":"h","text":"Hiring","move_ids":[%d]}]}`, moved)},
	}
	reg := targetsRegistry(t, p.database)
	for i := range p.rows {
		r := &p.rows[i]
		rc, err := reg.Propose(context.Background(), r.tool, json.RawMessage(r.sent), boundChat(p.bound))
		require.NoError(t, err, r.tool)
		r.id, r.stored = rc.ActionID, p.stored(t, rc.ActionID)
		for _, key := range r.facts {
			require.Contains(t, r.stored, `"`+key+`"`, "the stored row holds what the card shows")
		}
	}
	return p
}

func (p personalProposals) stored(t *testing.T, id int64) string {
	t.Helper()
	row, err := p.database.GetAgentAction(id)
	require.NoError(t, err)
	return row.ArgsJSON
}

// session is a fresh server bound to b.
func (p personalProposals) session(t *testing.T, b tools.Binding) *mcpsdk.ClientSession {
	t.Helper()
	return newChatSession(t, p.database, targetsRegistry(t, p.database), b)
}

func getAction(t *testing.T, cs *mcpsdk.ClientSession, id int64) *mcpsdk.CallToolResult {
	t.Helper()
	res, err := cs.CallTool(context.Background(),
		&mcpsdk.CallToolParams{Name: "get_action", Arguments: map[string]any{"id": id}})
	require.NoError(t, err)
	return res
}

// assertLeftOut: the view has every value the agent sent, none Watchtower
// read from the personal list, and says so.
func (p personalProposals) assertLeftOut(t *testing.T, r personalProposal, res *mcpsdk.CallToolResult) {
	t.Helper()
	text := textContent(t, res)
	require.False(t, res.IsError, text)
	for _, secret := range p.secrets {
		assert.NotContains(t, text, secret)
	}
	var view struct {
		Args map[string]any `json:"args"`
		Note string         `json:"note"`
	}
	require.NoError(t, json.Unmarshal([]byte(text), &view), text)
	// The random proposal id and the client name say nothing of the list.
	delete(view.Args, "proposal_id")
	delete(view.Args, "client")
	var sent map[string]any
	require.NoError(t, json.Unmarshal([]byte(r.sent), &sent))
	assert.Equal(t, sent, view.Args, "exactly what the agent sent")
	assert.Equal(t, tools.PersonalTargetFactsNote, view.Note)
}

// A chat bound to a workbench reads its own board, never the owner's
// personal list; its own proposal is no way around that (AGENT-08).
func TestAgent08_GetActionInABoundChatLeavesOutPersonalTargetFacts(t *testing.T) {
	p := seedPersonalProposals(t)
	for _, r := range p.rows {
		for _, status := range []string{"rejected", "failed", "approved", "applied", "pending"} {
			t.Run(r.tool+"/"+status, func(t *testing.T) {
				_, err := p.database.Exec(`UPDATE agent_actions SET status = ? WHERE id = ?`, status, r.id)
				require.NoError(t, err)
				p.assertLeftOut(t, r, getAction(t, p.session(t, boundChat(p.bound)), r.id))
			})
		}
	}

	// The reads left the rows alone: the same bytes, and the owner's Approve
	// applies them against the facts they hold.
	reg := targetsRegistry(t, p.database)
	for _, r := range p.rows {
		assert.Equal(t, r.stored, p.stored(t, r.id), "%s: args_json as proposed", r.tool)
		ok, err := reg.Approve(context.Background(), r.id, nil)
		require.NoError(t, err)
		require.True(t, ok)
		row, err := reg.Apply(context.Background(), r.id)
		require.NoError(t, err)
		require.Equal(t, "applied", row.Status, "%s: %s", r.tool, row.Error)
		p.assertLeftOut(t, r, getAction(t, p.session(t, boundChat(p.bound)), r.id))
	}
}

// A workbench that cannot be read hides the facts too: get_action either
// refuses, or, when the read fails after its first check, leaves them out.
func TestAgent08_GetActionLeavesOutPersonalTargetFactsWhenTheWorkbenchIsUnknown(t *testing.T) {
	p := seedPersonalProposals(t)
	for _, r := range p.rows {
		reads := 0
		cs := p.session(t, boundChat(func() (int64, error) {
			if reads++; reads > 1 {
				return 0, errors.New("database is locked")
			}
			return p.wb, nil
		}))
		reads = 0 // building the server reads the workbench as well
		res := getAction(t, cs, r.id)
		require.Equal(t, 2, reads, "the check passed, the second read failed")
		p.assertLeftOut(t, r, res)

		res = getAction(t, p.session(t, boundChat(func() (int64, error) { return 0, errors.New("database is locked") })), r.id)
		text := textContent(t, res)
		assert.True(t, res.IsError, text)
		for _, secret := range p.secrets {
			assert.NotContains(t, text, secret)
		}
	}
}

func TestGetAction_ChatWithoutAWorkbenchReadsTheWholeProposal(t *testing.T) {
	p := seedPersonalProposals(t)
	for _, r := range p.rows {
		for name, b := range map[string]tools.Binding{
			"no workbench reader": boundChat(nil),
			"no workbench":        boundChat(func() (int64, error) { return 0, nil }),
		} {
			text := textContent(t, getAction(t, p.session(t, b), r.id))
			var view struct {
				Args json.RawMessage `json:"args"`
				Note string          `json:"note"`
			}
			require.NoError(t, json.Unmarshal([]byte(text), &view), text)
			assert.JSONEq(t, r.stored, string(view.Args), "%s, %s", r.tool, name)
			assert.Empty(t, view.Note)
		}
	}
}
