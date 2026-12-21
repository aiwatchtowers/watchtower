package handlers

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"testing"

	"watchtower/internal/db"
	"watchtower/internal/hub/wire"
	"watchtower/internal/tower"
	"watchtower/internal/watchmanact"
)

// consoleVerbs are the project console's watchman_act taps an older phone
// still sends (#3058): the console is gone, so each answers unsupported.
var consoleVerbs = []string{"orchestrator.undo", "orchestrator.confirm", "orchestrator.clear", "orchestrator.now_refresh"}

// setChatGrant turns the phone's chat grant on or off.
func (e *env) setChatGrant(on bool) {
	e.t.Helper()
	if err := e.store.WithTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE devices SET chat_allowed = ?`, on)
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
}

// consoleRows counts the rows a console tap or turn used to write.
func consoleRows(t *testing.T, d *db.DB) map[string]int {
	t.Helper()
	n := map[string]int{}
	for _, table := range []string{"orchestrator_undo", "chat_messages", "orchestrator_turns", "chat_conversations"} {
		var c int
		if err := d.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&c); err != nil {
			t.Fatal(err)
		}
		n[table] = c
	}
	return n
}

// TestWatchmanAct_ConsoleVerbsUnsupported: each console verb an older phone
// sends answers unsupported with the console's line, never reaches the
// tower and writes nothing, whatever grants the phone holds.
func TestWatchmanAct_ConsoleVerbsUnsupported(t *testing.T) {
	for i, name := range consoleVerbs {
		t.Run(name, func(t *testing.T) {
			e := newInboxEnv(t, func(_ *db.DB, r *tower.Registry) { watchmanact.RegisterCommands(r) })
			wb := watchmanProject(t, e.db)
			e.linkGrants(true, true)
			e.setChatGrant(true)
			before := consoleRows(t, e.db)
			out := e.watchmanAct(map[string]any{"command": name, "params": map[string]any{
				"request_id":   fmt.Sprintf("00000000-0000-4000-8000-%012d", 400+i),
				"workbench_id": wb,
			}})
			wantOutcome(t, out, wire.StatusFailed, reasonNotSupported)
			wantMessage(t, out, consoleRemovedMsg)
			if len(out.Result) != 0 {
				t.Fatalf("refusal carries %v", out.Result)
			}
			if after := consoleRows(t, e.db); fmt.Sprint(after) != fmt.Sprint(before) {
				t.Fatalf("rows %v, were %v", after, before)
			}
		})
	}
}

// TestTuneTurn_OrchestratorContextUnsupported: a console turn an older phone
// sends — by context, or by the id of an old console chat — answers
// unsupported with the console's line; no chat, no turn row, no child.
func TestTuneTurn_OrchestratorContextUnsupported(t *testing.T) {
	c := newChatEnv(t, true)
	wb, err := c.db.CreateWorkbench("acme-web", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	res, err := c.db.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
		VALUES ('Console', ?, ?, 1, 1)`, db.OrchestratorContextType, strconv.FormatInt(wb, 10))
	if err != nil {
		t.Fatal(err)
	}
	old, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	before := consoleRows(t, c.db)
	for name, params := range map[string]map[string]any{
		"by context": {"context_type": db.OrchestratorContextType, "context_id": strconv.FormatInt(wb, 10),
			"text": "stop the billing session", "client_key": "k1"},
		"an old console chat": {"conversation_id": old, "text": "stop the billing session", "client_key": "k2"},
	} {
		out := c.runTune("tune_turn", params)
		wantOutcome(t, out, wire.StatusFailed, reasonNotSupported)
		wantMessage(t, out, consoleRemovedMsg)
		if after := consoleRows(t, c.db); fmt.Sprint(after) != fmt.Sprint(before) {
			t.Fatalf("%s: rows %v, were %v", name, after, before)
		}
	}
	if c.tune.startCount() != 0 {
		t.Fatalf("%d starts", c.tune.startCount())
	}
	// Chat off for the phone still answers the console's line: the console
	// check runs before the chat gate.
	c.setGrant("chat_allowed", false)
	out := c.runTune("tune_turn", map[string]any{"context_type": db.OrchestratorContextType,
		"context_id": strconv.FormatInt(wb, 10), "text": "hi", "client_key": "k3"})
	wantMessage(t, out, consoleRemovedMsg)
}
