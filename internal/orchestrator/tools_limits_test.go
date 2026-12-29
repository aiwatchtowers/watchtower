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

// TestAnswerAsk_ChosenDescriptionAndCheckItemsAreChecked: what the answer
// agrees to is checked too: a chosen option's description, and a check ask's
// item texts and hints. A description of an option not chosen is not.
func TestAnswerAsk_ChosenDescriptionAndCheckItemsAreChecked(t *testing.T) {
	fx := newGoalFx(t)
	seed := func(kind, payload string) int64 {
		id := newAsk(t, fx.d, fx.wb, fx.in, "Next step", "pick")
		exec(t, fx.d, `UPDATE owner_asks SET kind = ?, payload = ? WHERE id = ?`, kind, payload, id)
		return id
	}
	const limit = "hard limit: a TestFlight upload; this is the owner's"
	const options = `{"questions":[{"id":"q1","question":"Which?","options":[
		{"label":"Proceed","description":"upload to TestFlight"},{"label":"Wait","description":"do nothing"}]}]}`
	labels := func(label string) map[string]any {
		return map[string]any{"answers": []map[string]any{{"id": "q1", "labels": []string{label}}}}
	}
	ticked := map[string]any{"checklist": []map[string]any{{"id": "c1", "state": "ok"}}}

	fx.refusedOnGoal("answer_ask", map[string]any{"ask_id": seed("question", options), "answer": labels("Proceed")}, limit)
	for _, item := range []string{
		`{"id":"c1","text":"upload to TestFlight"}`,
		`{"id":"c1","text":"the last step","hint":"upload to TestFlight"}`,
	} {
		check := seed("check", `{"checklist":[`+item+`]}`)
		fx.refusedOnGoal("answer_ask", map[string]any{"ask_id": check, "answer": ticked}, limit)
	}
	// A choice's label with its description, and an item with its hint, are
	// one text.
	const release = "hard limit: a release; this is the owner's"
	split := seed("question", `{"questions":[{"id":"q1","question":"Go?","options":[`+
		`{"label":"Publish","description":"the release to production"},{"label":"Wait"}]}]}`)
	fx.refusedOnGoal("answer_ask", map[string]any{"ask_id": split, "answer": labels("Publish")}, release)
	completed := seed("check", `{"checklist":[{"id":"c1","text":"Publish","hint":"the release to production"}]}`)
	fx.refusedOnGoal("answer_ask", map[string]any{"ask_id": completed, "answer": ticked}, release)
	assert.Zero(t, fx.fake.answers)

	rc, err := fx.callGoal(fx.reg, "answer_ask", map[string]any{"ask_id": seed("question", options), "answer": labels("Wait")})
	appliedOn(t, rc, err, "the other option")
}

// TestAnswerAsk_MembershipBeforeContent: an ask of a session outside the
// goal's tree is refused for that, whatever it names or says.
func TestAnswerAsk_MembershipBeforeContent(t *testing.T) {
	fx := newGoalFx(t)
	for _, summary := range []string{"cut the release?", "TestACME01_Totals fails"} {
		ask := newAsk(t, fx.d, fx.wb, fx.out, "May I?", summary)
		fx.refusedOnGoal("answer_ask", map[string]any{"ask_id": ask, "answer": map[string]any{"note": "yes"}},
			fmt.Sprintf("ask #%d is not from this goal's sessions", ask))
	}
	// An answer that does not fit the ask says nothing about its questions.
	ask := newAsk(t, fx.d, fx.wb, fx.out, "May I?", "pick")
	exec(t, fx.d, `UPDATE owner_asks SET payload = ? WHERE id = ?`,
		`{"questions":[{"id":"q1","question":"Which?","options":[{"label":"A"},{"label":"B"}]}]}`, ask)
	for _, answer := range []map[string]any{
		{"answers": []map[string]any{}},
		{"answers": []map[string]any{{"id": "q1", "labels": []string{"C"}}}},
		{"answers": []map[string]any{{"id": "q1", "labels": []string{"A", "B"}}}},
		{"unknown": true},
	} {
		fx.refusedOnGoal("answer_ask", map[string]any{"ask_id": ask, "answer": answer},
			fmt.Sprintf("ask #%d is not from this goal's sessions", ask))
	}
}

// TestAnswerAsk_LimitDoesNotSpanFields: each chosen option and each checklist
// item is judged alone, so two harmless ones never add up to a limit.
func TestAnswerAsk_LimitDoesNotSpanFields(t *testing.T) {
	fx := newGoalFx(t)
	seed := func(items string) int64 {
		id := newAsk(t, fx.d, fx.wb, fx.in, "Next step", "pick")
		exec(t, fx.d, `UPDATE owner_asks SET kind = 'check', payload = ? WHERE id = ?`, `{"checklist":[`+items+`]}`, id)
		return id
	}
	ticked := map[string]any{"checklist": []map[string]any{{"id": "c1", "state": "ok"}}}
	const limit = "hard limit: a release; this is the owner's"
	for _, items := range []string{
		`{"id":"c1","text":"cut the release"},{"id":"c2","text":"Release notes are ready for QA"}`,
		`{"id":"c1","text":"Review the rough cut","hint":"cut the release"}`,
	} {
		fx.refusedOnGoal("answer_ask", map[string]any{"ask_id": seed(items), "answer": ticked}, limit)
	}
	rc, err := fx.callGoal(fx.reg, "answer_ask", map[string]any{"answer": ticked, "ask_id": seed(
		`{"id":"c1","text":"Review the rough cut","hint":"Review the rough cut"},{"id":"c2","text":"Release notes are ready for QA"}`)})
	appliedOn(t, rc, err, "a limit's words split over two fields")
}

// TestAnswerAsk_LimitSplitInOneChoiceIsRefused: a limit split over a chosen
// option's label and description, or an item's text and hint, is refused by the
// rows that stop at a newline too.
func TestAnswerAsk_LimitSplitInOneChoiceIsRefused(t *testing.T) {
	const (
		option   = `{"questions":[{"id":"q1","question":"Which?","options":[{"label":%q,"description":%q},{"label":"Wait"}]}]}`
		item     = `{"checklist":[{"id":"c1","text":%q,"hint":%q}]}`
		outward  = "a message outside the workbench"
		appStore = "a TestFlight upload"
	)
	for _, c := range []struct{ kind, payload, first, second, limit string }{
		{"question", option, "Post an update", "in the Slack channel", outward},
		{"question", option, "Send", "the report to the Slack channel", outward},
		{"question", option, "Push the fix", "to main", "a push or rebase onto main"},
		{"check", item, "Upload the build", "to the App Store", appStore},
		{"check", item, "Push the branch", "with --force", "a force push"},
	} {
		t.Run(c.first, func(t *testing.T) {
			fx := newGoalFx(t)
			answer := map[string]any{"answers": []map[string]any{{"id": "q1", "labels": []string{c.first}}}}
			if c.kind == "check" {
				answer = map[string]any{"checklist": []map[string]any{{"id": "c1", "state": "ok"}}}
			}
			ask := newAsk(t, fx.d, fx.wb, fx.in, "Next step", "pick")
			exec(t, fx.d, `UPDATE owner_asks SET kind = ?, payload = ? WHERE id = ?`,
				c.kind, fmt.Sprintf(c.payload, c.first, c.second), ask)
			fx.refusedOnGoal("answer_ask", map[string]any{"ask_id": ask, "answer": answer},
				"hard limit: "+c.limit+"; this is the owner's")
			assert.Zero(t, fx.fake.answers)
		})
	}
}

// TestAnswerAsk_LimitDoesNotSpanChosenOptions: the options chosen in two
// questions are judged apart, so their descriptions never add up to a limit.
func TestAnswerAsk_LimitDoesNotSpanChosenOptions(t *testing.T) {
	fx := newGoalFx(t)
	two := newAsk(t, fx.d, fx.wb, fx.in, "Next step", "pick")
	exec(t, fx.d, `UPDATE owner_asks SET payload = ? WHERE id = ?`, `{"questions":[`+
		`{"id":"q1","question":"First?","options":[{"label":"A","description":"post an update"},{"label":"B"}]},`+
		`{"id":"q2","question":"Second?","options":[{"label":"C","description":"look at the Slack channel"},{"label":"D"}]}]}`, two)
	rc, err := fx.callGoal(fx.reg, "answer_ask", map[string]any{"ask_id": two, "answer": map[string]any{
		"answers": []map[string]any{{"id": "q1", "labels": []string{"A"}}, {"id": "q2", "labels": []string{"C"}}}}})
	appliedOn(t, rc, err, "a limit's words split over two chosen options")
}

// TestRestartBrief_NamesTheActor: the restart brief says who restarted: the
// owner on a turn of theirs, Watchman on an unattended one.
func TestRestartBrief_NamesTheActor(t *testing.T) {
	for _, c := range []struct {
		actor      string
		unattended bool
	}{{"The owner", false}, {"Watchman", true}} {
		fx := newGoalFx(t)
		arm(t, fx.d, "session", fx.in) // a check-in restarts only what was handed over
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
