package tools

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// fakeOwnerTurns is an OwnerTurnsFunc that answers from fixed values and
// records the session it was asked about.
type fakeOwnerTurns struct {
	turns, missing []string
	err            error
	asked          int64
}

func (f *fakeOwnerTurns) read(_ context.Context, sess *db.TerminalSession) ([]string, []string, error) {
	f.asked = sess.ID
	return f.turns, f.missing, f.err
}

type decisionFixture struct {
	workbenchFixture
	session int64
	turns   *fakeOwnerTurns
	reg     *Registry
}

// newDecisionFixture is a workbench fixture with a session of workbench a
// bound to aTarget and a registry whose tools run in that session.
func newDecisionFixture(t *testing.T) decisionFixture {
	t.Helper()
	fx := decisionFixture{workbenchFixture: newWorkbenchFixture(t), turns: &fakeOwnerTurns{}}
	fx.session = seedTerminalSession(t, fx.d, fx.a)
	require.NoError(t, fx.d.SetSessionTarget(fx.session, sql.NullInt64{Int64: fx.aTarget, Valid: true}))
	fx.reg = decisionRegistry(t, fx.d, strconv.FormatInt(fx.session, 10), fx.turns)
	return fx
}

func decisionRegistry(t *testing.T, d *db.DB, env string, turns *fakeOwnerTurns) *Registry {
	t.Helper()
	reg := New(d)
	sessionEnv := func() string { return env }
	require.NoError(t, reg.Register(NewRecordDecision(sessionEnv, turns.read)))
	require.NoError(t, reg.Register(NewAskOwner(sessionEnv, nil, nil)))
	return reg
}

func decisionArgs(extra string) string {
	return `{"decision":"Keep the old schema","why":"less churn","if_wrong":"migrate later","reason":"r"` + extra + `}`
}

func storedDecision(t *testing.T, d *db.DB, out map[string]any) *db.SessionDecision {
	t.Helper()
	id, ok := out["id"].(float64)
	require.True(t, ok, "id %T in %v", out["id"], out)
	row, err := d.GetSessionDecision(context.Background(), int64(id))
	require.NoError(t, err)
	require.NotNil(t, row)
	return row
}

func decisionCount(t *testing.T, d *db.DB) int {
	t.Helper()
	var n int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM session_decisions`).Scan(&n))
	return n
}

// answeredSessionAsk files a question ask from the fixture's session and
// answers it.
func (fx decisionFixture) answeredSessionAsk(t *testing.T, title string) int64 {
	t.Helper()
	id := askID(t, mustApply(t, fx.reg, fx.a, "ask_owner", questionAskTitled(title)))
	answerAsk(t, fx.d, id, `{"answers":[{"id":"1","labels":["Files"]}]}`)
	return id
}

func TestRecordDecision_AgentByDefault(t *testing.T) {
	fx := newDecisionFixture(t)
	out := mustApply(t, fx.reg, fx.a, "record_decision", decisionArgs(""))
	assert.Equal(t, "agent", out["decided_by"])
	assert.Equal(t, false, out["duplicate"])
	row := storedDecision(t, fx.d, out)
	assert.Equal(t, fx.a, row.WorkbenchID)
	assert.Equal(t, sql.NullInt64{Int64: fx.session, Valid: true}, row.SessionID)
	assert.Equal(t, sql.NullInt64{Int64: fx.aTarget, Valid: true}, row.TargetID, "the session's bound target")
	assert.False(t, row.AskID.Valid)
	assert.Equal(t, []string{"Keep the old schema", "less churn", "migrate later", ""},
		[]string{row.Decision, row.Why, row.IfWrong, row.OwnerQuote})
	assert.Zero(t, fx.turns.asked, "no quote, no transcript read")
}

func TestRecordDecision_AnsweredOwnAskIsOwner(t *testing.T) {
	fx := newDecisionFixture(t)
	ask := fx.answeredSessionAsk(t, "Which store?")
	out := mustApply(t, fx.reg, fx.a, "record_decision", decisionArgs(fmt.Sprintf(`,"ask_id":%d`, ask)))
	assert.Equal(t, "owner", out["decided_by"])
	assert.Equal(t, sql.NullInt64{Int64: ask, Valid: true}, storedDecision(t, fx.d, out).AskID)

	// An ask whose answer the session has read is delivered: still answered.
	delivered := fx.answeredSessionAsk(t, "Which cache?")
	setAskColumn(t, fx.d, delivered, "status", "delivered")
	out = mustApply(t, fx.reg, fx.a, "record_decision",
		fmt.Sprintf(`{"decision":"Cache in memory","ask_id":%d,"reason":"r"}`, delivered))
	assert.Equal(t, "owner", out["decided_by"])
}

// twinItem records a done Watchman item of kind on ask with outcome.
func (fx decisionFixture) twinItem(t *testing.T, ask int64, kind, outcome string) {
	t.Helper()
	_, err := fx.d.Exec(`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, outcome, created_at)
		VALUES (?, ?, ?, 'ask', ?, 'done', ?, '2026-12-01T10:00:00Z')`, fx.a, fx.session, kind, ask, outcome)
	require.NoError(t, err)
}

func TestRecordDecision_TwinAnsweredAskIsWatchman(t *testing.T) {
	fx := newDecisionFixture(t)
	ask := fx.answeredSessionAsk(t, "Which store?")
	fx.twinItem(t, ask, "ask", "answered")
	out := mustApply(t, fx.reg, fx.a, "record_decision", decisionArgs(fmt.Sprintf(`,"ask_id":%d`, ask)))
	assert.Equal(t, "watchman", out["decided_by"])
}

// The twin's review verdict (approved / changes) is its answer too.
func TestRecordDecision_TwinApprovedReviewAskIsWatchman(t *testing.T) {
	fx := newDecisionFixture(t)
	ask := fx.answeredSessionAsk(t, "Review the spec")
	_, err := fx.d.Exec(`UPDATE owner_asks SET kind = 'review', doc_path = 'docs/spec.md' WHERE id = ?`, ask)
	require.NoError(t, err)
	fx.twinItem(t, ask, "review_doc", "approved")
	out := mustApply(t, fx.reg, fx.a, "record_decision", decisionArgs(fmt.Sprintf(`,"ask_id":%d`, ask)))
	assert.Equal(t, "watchman", out["decided_by"])
}

// A hand-back whose text stands in the answer is the twin's; the owner's
// answer after a hand-back or park is the owner's.
func TestRecordDecision_HandBackThenOwnerAnsweredIsOwner(t *testing.T) {
	fx := newDecisionFixture(t)
	ask := fx.answeredSessionAsk(t, "Which store?")
	fx.twinItem(t, ask, "ask", "handed")
	out := mustApply(t, fx.reg, fx.a, "record_decision", decisionArgs(fmt.Sprintf(`,"ask_id":%d`, ask)))
	assert.Equal(t, "owner", out["decided_by"])

	parked := fx.answeredSessionAsk(t, "Which cache?")
	setAskColumn(t, fx.d, parked, "answer", `{"answers":[],"note":"`+db.WatchmanParkedPrefix+`unsure"}`)
	fx.twinItem(t, parked, "ask", "parked")
	out = mustApply(t, fx.reg, fx.a, "record_decision",
		fmt.Sprintf(`{"decision":"Cache in memory","ask_id":%d,"reason":"r"}`, parked))
	assert.Equal(t, "watchman", out["decided_by"], "the park's text stands in the answer")
}

// A dismissed ask settled nothing.
func TestRecordDecision_DismissedAskRefused(t *testing.T) {
	fx := newDecisionFixture(t)
	ask := askID(t, mustApply(t, fx.reg, fx.a, "ask_owner", questionAsk))
	answerAsk(t, fx.d, ask, `{"answers":[],"dismissed":true}`)
	_, err := proposeIn(t, fx.reg, fx.a, "record_decision", decisionArgs(fmt.Sprintf(`,"ask_id":%d`, ask)))
	assert.Equal(t, fmt.Sprintf("ask_id: ask #%d was dismissed — it settled nothing", ask), refusal(t, err))
	assert.Zero(t, decisionCount(t, fx.d))
}

func TestRecordDecision_OpenAskRefused(t *testing.T) {
	fx := newDecisionFixture(t)
	ask := askID(t, mustApply(t, fx.reg, fx.a, "ask_owner", questionAsk))
	_, err := proposeIn(t, fx.reg, fx.a, "record_decision", decisionArgs(fmt.Sprintf(`,"ask_id":%d`, ask)))
	assert.Contains(t, refusal(t, err), "is not answered yet")
	assert.Zero(t, decisionCount(t, fx.d))
}

func TestRecordDecision_OtherSessionAskRefused(t *testing.T) {
	fx := newDecisionFixture(t)
	other := seedTerminalSession(t, fx.d, fx.a)
	otherReg := decisionRegistry(t, fx.d, strconv.FormatInt(other, 10), &fakeOwnerTurns{})
	ask := askID(t, mustApply(t, otherReg, fx.a, "ask_owner", questionAsk))
	answerAsk(t, fx.d, ask, `{"answers":[{"id":"1","labels":["Files"]}]}`)
	_, err := proposeIn(t, fx.reg, fx.a, "record_decision", decisionArgs(fmt.Sprintf(`,"ask_id":%d`, ask)))
	assert.Equal(t, fmt.Sprintf("ask_id: ask #%d was not filed by this session", ask), refusal(t, err))
	assert.Zero(t, decisionCount(t, fx.d))
}

func TestRecordDecision_OtherWorkbenchAskRefused(t *testing.T) {
	fx := newDecisionFixture(t)
	theirs := seedTerminalSession(t, fx.d, fx.b)
	theirReg := decisionRegistry(t, fx.d, strconv.FormatInt(theirs, 10), &fakeOwnerTurns{})
	ask := askID(t, mustApply(t, theirReg, fx.b, "ask_owner", questionAsk))
	answerAsk(t, fx.d, ask, `{"answers":[{"id":"1","labels":["Files"]}]}`)
	_, err := proposeIn(t, fx.reg, fx.a, "record_decision", decisionArgs(fmt.Sprintf(`,"ask_id":%d`, ask)))
	assert.Equal(t, fmt.Sprintf("ask_id: no ask with id %d", ask), refusal(t, err))
	assert.Zero(t, decisionCount(t, fx.d))
}

func TestRecordDecision_AutomationAskRefused(t *testing.T) {
	fx := newDecisionFixture(t)
	ask := seedAutomationAsk(t, fx.d, fx.a)
	answerAsk(t, fx.d, ask, `{"answers":[{"id":"1","labels":["Files"]}]}`)
	_, err := proposeIn(t, fx.reg, fx.a, "record_decision", decisionArgs(fmt.Sprintf(`,"ask_id":%d`, ask)))
	assert.Equal(t, fmt.Sprintf("ask_id: no ask with id %d", ask), refusal(t, err))
	assert.Zero(t, decisionCount(t, fx.d))
}

func TestRecordDecision_WithdrawnAskRefused(t *testing.T) {
	fx := newDecisionFixture(t)
	ask := askID(t, mustApply(t, fx.reg, fx.a, "ask_owner", questionAsk))
	setAskColumn(t, fx.d, ask, "status", "withdrawn")
	_, err := proposeIn(t, fx.reg, fx.a, "record_decision", decisionArgs(fmt.Sprintf(`,"ask_id":%d`, ask)))
	assert.Contains(t, refusal(t, err), "was withdrawn")
	assert.Zero(t, decisionCount(t, fx.d))
}

func TestRecordDecision_QuoteMatchedIsOwner(t *testing.T) {
	fx := newDecisionFixture(t)
	fx.turns.turns = []string{"ну да, бери свою таблицу и погнали"}
	out := mustApply(t, fx.reg, fx.a, "record_decision", decisionArgs(`,"owner_quote":"бери свою\n таблицу"`))
	assert.Equal(t, "owner", out["decided_by"])
	assert.Equal(t, fx.session, fx.turns.asked)
	assert.Equal(t, "бери свою таблицу", storedDecision(t, fx.d, out).OwnerQuote)
}

func TestRecordDecision_QuoteMissingRefused(t *testing.T) {
	fx := newDecisionFixture(t)
	fx.turns.turns = []string{"keep going"}
	_, err := proposeIn(t, fx.reg, fx.a, "record_decision", decisionArgs(`,"owner_quote":"use the new schema"`))
	assert.Equal(t, "owner_quote is not in the owner's messages of this session", refusal(t, err))
	assert.Zero(t, decisionCount(t, fx.d))
	assert.Zero(t, countActions(t, fx.d), "a refusal writes no audit row")
}

func TestRecordDecision_QuoteTooShortRefused(t *testing.T) {
	fx := newDecisionFixture(t)
	fx.turns.turns = []string{"ну да, бери свою таблицу"}
	_, err := proposeIn(t, fx.reg, fx.a, "record_decision", decisionArgs(`,"owner_quote":"ну да"`))
	assert.Equal(t, "owner_quote is shorter than 3 words and is not a whole owner message", refusal(t, err))
	assert.Zero(t, decisionCount(t, fx.d))
}

func TestRecordDecision_TranscriptErrorRefused(t *testing.T) {
	fx := newDecisionFixture(t)
	fx.turns.err = errors.New("transcript c1.jsonl: permission denied")
	_, err := proposeIn(t, fx.reg, fx.a, "record_decision", decisionArgs(`,"owner_quote":"use the new schema"`))
	assert.Equal(t, "owner_quote: cannot read the session's transcripts: transcript c1.jsonl: permission denied", refusal(t, err))
	assert.Zero(t, decisionCount(t, fx.d))
}

func TestRecordDecision_QuoteFoundDespiteMissingTranscript(t *testing.T) {
	fx := newDecisionFixture(t)
	fx.turns.turns, fx.turns.missing = []string{"use the new schema"}, []string{"old-id"}
	out := mustApply(t, fx.reg, fx.a, "record_decision", decisionArgs(`,"owner_quote":"use the new schema"`))
	assert.Equal(t, "owner", out["decided_by"])
}

func TestRecordDecision_QuoteNotFoundWithMissingTranscriptNamesIt(t *testing.T) {
	fx := newDecisionFixture(t)
	fx.turns.turns, fx.turns.missing = []string{"keep going"}, []string{"old-id"}
	_, err := proposeIn(t, fx.reg, fx.a, "record_decision", decisionArgs(`,"owner_quote":"use the new schema"`))
	msg := refusal(t, err)
	assert.Contains(t, msg, "transcripts missing")
	assert.Contains(t, msg, "old-id")
	assert.Zero(t, decisionCount(t, fx.d))
}

func TestRecordDecision_AskAndQuoteTogetherRefused(t *testing.T) {
	fx := newDecisionFixture(t)
	ask := fx.answeredSessionAsk(t, "Which store?")
	fx.turns.turns = []string{"use the new schema"}
	_, err := proposeIn(t, fx.reg, fx.a, "record_decision",
		decisionArgs(fmt.Sprintf(`,"ask_id":%d,"owner_quote":"use the new schema"`, ask)))
	assert.Equal(t, "give ask_id or owner_quote, not both: one source per decision", refusal(t, err))
	assert.Zero(t, decisionCount(t, fx.d))
}

func TestRecordDecision_NoSessionRefused(t *testing.T) {
	fx := newDecisionFixture(t)
	theirs := seedTerminalSession(t, fx.d, fx.b)
	for _, env := range []string{"", "999999", "garbage", strconv.FormatInt(theirs, 10)} {
		reg := decisionRegistry(t, fx.d, env, &fakeOwnerTurns{})
		_, err := proposeIn(t, reg, fx.a, "record_decision", decisionArgs(""))
		assert.Equal(t, "record_decision works only inside a workbench session", refusal(t, err), "env %q", env)
	}
	assert.Zero(t, decisionCount(t, fx.d))
	assert.Zero(t, countActions(t, fx.d))
}

func TestRecordDecision_CapsRefused(t *testing.T) {
	fx := newDecisionFixture(t)
	long := strings.Repeat("я", 201)
	_, err := proposeIn(t, fx.reg, fx.a, "record_decision", fmt.Sprintf(`{"decision":%q,"reason":"r"}`, long))
	assert.Equal(t, "decision must be at most 200 characters", refusal(t, err))
	for _, field := range []string{"why", "if_wrong", "owner_quote"} {
		_, err := proposeIn(t, fx.reg, fx.a, "record_decision",
			fmt.Sprintf(`{"decision":"d","%s":%q,"reason":"r"}`, field, strings.Repeat("я", 301)))
		assert.Equal(t, field+" must be at most 300 characters", refusal(t, err))
	}
	_, err = proposeIn(t, fx.reg, fx.a, "record_decision", `{"decision":"  \n ","reason":"r"}`)
	assert.Equal(t, "decision is required", refusal(t, err))
	assert.Zero(t, decisionCount(t, fx.d))

	exact := mustApply(t, fx.reg, fx.a, "record_decision",
		fmt.Sprintf(`{"decision":%q,"why":%q,"reason":"r"}`, strings.Repeat("я", 200), strings.Repeat("я", 300)))
	assert.Equal(t, "agent", exact["decided_by"], "exactly at the caps is stored")
}

func TestRecordDecision_NewlinesCollapsed(t *testing.T) {
	fx := newDecisionFixture(t)
	out := mustApply(t, fx.reg, fx.a, "record_decision",
		`{"decision":"  Keep\n\nthe   old\tschema ","why":"less\nchurn","if_wrong":" migrate\r\nlater ","reason":"r"}`)
	row := storedDecision(t, fx.d, out)
	assert.Equal(t, []string{"Keep the old schema", "less churn", "migrate later"}, []string{row.Decision, row.Why, row.IfWrong})
}

func TestRecordDecision_DuplicateReturnsExisting(t *testing.T) {
	fx := newDecisionFixture(t)
	first := mustApply(t, fx.reg, fx.a, "record_decision", decisionArgs(""))
	again := mustApply(t, fx.reg, fx.a, "record_decision", `{"decision":"Keep the  old\nschema","reason":"retry"}`)
	assert.Equal(t, first["id"], again["id"])
	assert.Equal(t, true, again["duplicate"])
	assert.Equal(t, 1, decisionCount(t, fx.d))
}

// A retry answers the stored row: a first call with no source is the
// agent's, and a retry carrying a quote does not make it the owner's.
func TestRecordDecision_DuplicateKeepsStoredDecidedBy(t *testing.T) {
	fx := newDecisionFixture(t)
	first := mustApply(t, fx.reg, fx.a, "record_decision", decisionArgs(""))
	require.Equal(t, "agent", first["decided_by"])
	fx.turns.turns = []string{"keep the old schema"}
	again := mustApply(t, fx.reg, fx.a, "record_decision", decisionArgs(`,"owner_quote":"keep the old schema"`))
	assert.Equal(t, map[string]any{"id": first["id"], "decided_by": "agent", "duplicate": true}, again)
}

func TestRecordDecision_ForeignTargetRefused(t *testing.T) {
	fx := newDecisionFixture(t)
	_, err := proposeIn(t, fx.reg, fx.a, "record_decision", decisionArgs(fmt.Sprintf(`,"target_id":%d`, fx.bTarget)))
	require.ErrorIs(t, err, db.ErrNotInWorkbench)
	assert.Equal(t, fmt.Sprintf("target_id: target %d is not in this workbench", fx.bTarget), refusal(t, err))
	assert.Zero(t, decisionCount(t, fx.d))

	other := db.SeedTestWorkbenchTarget(t, fx.d, fx.a, sql.NullInt64{}, "Alpha other")
	out := mustApply(t, fx.reg, fx.a, "record_decision", decisionArgs(fmt.Sprintf(`,"target_id":%d`, other)))
	assert.Equal(t, sql.NullInt64{Int64: other, Valid: true}, storedDecision(t, fx.d, out).TargetID, "a named target wins")
}

// SDEC-01: who decided is never the agent's word — a call naming decided_by
// is refused as an unknown argument and writes nothing.
func TestRecordDecision_DecidedByArgRejected(t *testing.T) {
	fx := newDecisionFixture(t)
	_, err := proposeIn(t, fx.reg, fx.a, "record_decision", decisionArgs(`,"decided_by":"owner"`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "decided_by")
	assert.Zero(t, decisionCount(t, fx.d))
	assert.Zero(t, countActions(t, fx.d))
}

// A retry answers the stored row without checking its evidence again: the
// quote's transcript may be gone since the first call.
func TestRecordDecision_RetryAfterTranscriptGoneIsDuplicate(t *testing.T) {
	fx := newDecisionFixture(t)
	fx.turns.turns = []string{"keep the old schema"}
	first := mustApply(t, fx.reg, fx.a, "record_decision", decisionArgs(`,"owner_quote":"keep the old schema"`))
	require.Equal(t, "owner", first["decided_by"])
	fx.turns.turns, fx.turns.missing, fx.turns.asked = nil, []string{"conv-1"}, 0
	again := mustApply(t, fx.reg, fx.a, "record_decision", decisionArgs(`,"owner_quote":"keep the old schema"`))
	assert.Equal(t, map[string]any{"id": first["id"], "decided_by": "owner", "duplicate": true}, again)
	assert.Zero(t, fx.turns.asked, "no transcript read for a retry")
}

// The park text counts only where the twin writes it (the note's or a free
// answer's start); an owner's answer that mentions it is the owner's.
func TestRecordDecision_OwnerAnswerMentioningAParkIsOwner(t *testing.T) {
	fx := newDecisionFixture(t)
	ask := fx.answeredSessionAsk(t, "Which store?")
	setAskColumn(t, fx.d, ask, "answer", `{"answers":[{"id":"1","labels":["Files"],"other":""}],`+
		`"comments":[{"body":"`+db.WatchmanParkedPrefix+`no, I decide this"}],"note":"see `+db.WatchmanHandedPrefix+`"}`)
	fx.twinItem(t, ask, "ask", "parked")
	out := mustApply(t, fx.reg, fx.a, "record_decision", decisionArgs(fmt.Sprintf(`,"ask_id":%d`, ask)))
	assert.Equal(t, "owner", out["decided_by"])
}
