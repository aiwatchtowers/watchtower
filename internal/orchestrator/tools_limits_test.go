package orchestrator

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnswerAsk_ReviewAndOwnerLeftRefused: the goal chat answers neither a
// review nor an ask the twin would leave to the owner (one that names a
// behavior contract or a guard test, by the folder's inventory too); nothing
// is stored and no row is written.
func TestAnswerAsk_ReviewAndOwnerLeftRefused(t *testing.T) {
	fx := newGoalFx(t)
	answer := map[string]any{"note": "yes"}
	review := newAsk(t, fx.d, fx.wb, fx.in, "Spec", "read it")
	exec(t, fx.d, `UPDATE owner_asks SET kind = 'review', doc_path = 'docs/spec.md' WHERE id = ?`, review)
	fx.refusedOnGoal("answer_ask", map[string]any{"ask_id": review, "answer": answer}, "Answer this review on the Mac.")

	left := func(ask int64) string {
		return fmt.Sprintf("ask #%d is left to the owner: it names a behavior contract or a guard test", ask)
	}
	// Words and a guard's name need no inventory (the folder here is gone).
	guard := newAsk(t, fx.d, fx.wb, fx.in, "May I relax it?", "TestACME01_Totals fails")
	fx.refusedOnGoal("answer_ask", map[string]any{"ask_id": guard, "answer": answer}, left(guard))

	// A contract id is known only from the session folder's inventory.
	folder := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(folder, "docs", "inventory"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(folder, "docs", "inventory", "billing.md"),
		[]byte("## ACME-01 — totals are exact\n"), 0o600))
	byID := newAsk(t, fx.d, fx.wb, fx.in, "Round the totals?", "ACME-01 says exact")
	plain := newAsk(t, fx.d, fx.wb, fx.in, "Which?", "pick")
	exec(t, fx.d, `UPDATE projects SET folder_path = ? WHERE id = ?`, folder, fx.wb)
	exec(t, fx.d, `UPDATE terminal_sessions SET workbench_folder_id = NULL WHERE id = ?`, fx.in)
	fx.refusedOnGoal("answer_ask", map[string]any{"ask_id": byID, "answer": answer}, left(byID))
	assert.Zero(t, fx.fake.answers)

	rc, err := fx.callGoal(fx.reg, "answer_ask", map[string]any{"ask_id": plain, "answer": answer})
	appliedOn(t, rc, err, "an ordinary ask")
}

// TestRestartBrief_NamesTheActor: the restart brief says who restarted: the
// owner on a turn of theirs, Watchman on an unattended one.
func TestRestartBrief_NamesTheActor(t *testing.T) {
	for _, c := range []struct {
		actor      string
		unattended bool
	}{{"The owner", false}, {"Watchman", true}} {
		fx := newGoalFx(t)
		b := fx.goalBinding()
		b.Unattended = c.unattended
		rc, err := fx.reg.Propose(t.Context(), "restart_session",
			[]byte(fmt.Sprintf(`{"session_id":%d,"reason":"r"}`, fx.in)), b)
		appliedOn(t, rc, err, c.actor)
		require.Len(t, fx.fake.startIns, 1)
		assert.Contains(t, fx.fake.startIns[0].Brief,
			fmt.Sprintf("%s restarted session #%d from goal #%d's Watchman chat;", c.actor, fx.in, fx.goal))
	}
}
