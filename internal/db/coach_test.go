package db

import (
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func coachFixture(fp string) CoachProposal {
	return CoachProposal{
		Fingerprint: fp, Kind: "add", Destination: "session", PromptID: "",
		Title: "Run the linter first", Why: "three corrections", Metric: "corrections",
		BeforeText: "a", AfterText: "a\nb", Sources: 3,
		Evidence: []CoachEvidence{{Kind: "ask", Ref: "7"}, {Kind: "session", Ref: "s1"}},
	}
}

func TestCoachProposal_RoundTrip(t *testing.T) {
	d := openTestDB(t)
	now := time.Date(2026, 10, 26, 9, 0, 0, 0, time.UTC)
	wb := newTestWorkbench(t, d)
	p := coachFixture("fp1")
	p.WorkbenchID = wb
	id, err := d.InsertCoachProposal(p, now)
	require.NoError(t, err)
	require.NotZero(t, id)

	got, err := d.GetCoachProposal(id)
	require.NoError(t, err)
	assert.Equal(t, p.Evidence, got.Evidence)
	assert.Equal(t, wb, got.WorkbenchID)
	assert.Equal(t, "open", got.Status)
	assert.True(t, got.CreatedAt.Equal(now))
	assert.True(t, got.DecidedAt.IsZero())
	assert.Nil(t, got.Baseline)
	assert.Equal(t, int64(0), got.RevertsID)

	global, err := d.InsertCoachProposal(coachFixture("fp2"), now.Add(time.Minute))
	require.NoError(t, err)
	list, err := d.ListCoachProposals()
	require.NoError(t, err)
	require.Len(t, list, 2)
	assert.Equal(t, global, list[0].ID, "newest first")
	assert.Equal(t, int64(0), list[0].WorkbenchID)

	n, err := d.CountOpenCoachProposals()
	require.NoError(t, err)
	assert.Equal(t, 2, n)

	base := 2.5
	require.NoError(t, d.MarkCoachAccepted(id, "after edited", "", "", CoachBaseline{Value: &base, N: 4}, now.Add(time.Hour)))
	acc, err := d.ListCoachProposals("accepted")
	require.NoError(t, err)
	require.Len(t, acc, 1)
	require.NotNil(t, acc[0].Baseline)
	assert.Equal(t, 2.5, *acc[0].Baseline)
	assert.Equal(t, 4, acc[0].BaselineN)
	assert.Equal(t, "after edited", acc[0].AfterText)
	assert.Error(t, d.MarkCoachAccepted(id, "x", "", "", CoachBaseline{N: 1}, now), "only from open")

	v := 1.0
	require.NoError(t, d.SetCoachVerdict(id, "works", &v, nil, now.Add(2*time.Hour)))
	got, err = d.GetCoachProposal(id)
	require.NoError(t, err)
	assert.Equal(t, "works", got.Verdict)
	require.NotNil(t, got.VerdictValue)
	assert.Equal(t, 1.0, *got.VerdictValue)

	// Only an accepted proposal takes a verdict.
	assert.ErrorIs(t, d.SetCoachVerdict(global, "works", &v, nil, now), ErrCoachStateChanged)

	fps, err := d.CoachFingerprints()
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"fp1": "accepted", "fp2": "open"}, fps)

	_, err = d.GetCoachProposal(9999)
	assert.ErrorIs(t, err, sql.ErrNoRows)

	require.NoError(t, d.DecideCoachProposal(id, "accepted", "rolled_back", now))
	assert.ErrorIs(t, d.SetCoachVerdict(id, "no_effect", nil, nil, now), ErrCoachStateChanged)
}

func TestInsertCoachProposal_DuplicateFingerprintIsNoop(t *testing.T) {
	d := openTestDB(t)
	now := time.Date(2026, 10, 26, 9, 0, 0, 0, time.UTC)
	id, err := d.InsertCoachProposal(coachFixture("dup"), now)
	require.NoError(t, err)
	other := coachFixture("dup")
	other.Title = "changed"
	again, err := d.InsertCoachProposal(other, now)
	require.NoError(t, err)
	assert.Zero(t, again)
	got, err := d.GetCoachProposal(id)
	require.NoError(t, err)
	assert.Equal(t, "Run the linter first", got.Title)
}

func TestDecideCoachProposal_CAS(t *testing.T) {
	d := openTestDB(t)
	now := time.Date(2026, 10, 26, 9, 0, 0, 0, time.UTC)
	id, err := d.InsertCoachProposal(coachFixture("cas"), now)
	require.NoError(t, err)
	require.NoError(t, d.DecideCoachProposal(id, "open", "declined", now))
	assert.ErrorIs(t, d.DecideCoachProposal(id, "open", "accepted", now), ErrCoachStateChanged)
	got, err := d.GetCoachProposal(id)
	require.NoError(t, err)
	assert.Equal(t, "declined", got.Status)
	assert.True(t, got.DecidedAt.Equal(now))
}

func TestPromptAdditions_OrderAndDelete(t *testing.T) {
	d := openTestDB(t)
	now := time.Date(2026, 10, 26, 9, 0, 0, 0, time.UTC)
	p1, err := d.InsertCoachProposal(coachFixture("a1"), now)
	require.NoError(t, err)
	p2, err := d.InsertCoachProposal(coachFixture("a2"), now)
	require.NoError(t, err)
	_, err = d.AddPromptAddition("briefing", "first", p1, now)
	require.NoError(t, err)
	_, err = d.AddPromptAddition("briefing", "second", p2, now.Add(time.Minute))
	require.NoError(t, err)
	_, err = d.AddPromptAddition("other", "x", p2, now)
	require.NoError(t, err)

	got, err := d.ListPromptAdditions("briefing")
	require.NoError(t, err)
	require.Len(t, got, 2)
	assert.Equal(t, "first", got[0].Text)
	assert.Equal(t, p2, got[1].ProposalID)
	assert.True(t, got[1].CreatedAt.Equal(now.Add(time.Minute)))

	require.NoError(t, d.DeletePromptAdditionsOf(p1))
	got, err = d.ListPromptAdditions("briefing")
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "second", got[0].Text)
}

func TestEditPromptAdditions_OneTransaction(t *testing.T) {
	d := openTestDB(t)
	now := time.Date(2026, 10, 26, 9, 0, 0, 0, time.UTC)
	p1, err := d.InsertCoachProposal(coachFixture("e1"), now)
	require.NoError(t, err)
	keep, err := d.AddPromptAddition("briefing", "keep", 0, now)
	require.NoError(t, err)
	drop, err := d.AddPromptAddition("briefing", "drop", p1, now)
	require.NoError(t, err)
	other, err := d.AddPromptAddition("other", "x", 0, now)
	require.NoError(t, err)

	added, err := d.EditPromptAdditions("briefing", []int64{drop}, []PromptAddition{{Text: "new", ProposalID: p1}}, now)
	require.NoError(t, err)
	require.Len(t, added, 1)
	got, err := d.ListPromptAdditions("briefing")
	require.NoError(t, err)
	require.Len(t, got, 2)
	assert.Equal(t, keep, got[0].ID)
	assert.Equal(t, "new", got[1].Text)
	assert.Equal(t, p1, got[1].ProposalID)

	// A row of another prompt refuses the whole edit: nothing is added.
	_, err = d.EditPromptAdditions("briefing", []int64{other}, []PromptAddition{{Text: "never"}}, now)
	require.ErrorIs(t, err, ErrCoachStateChanged)
	got, err = d.ListPromptAdditions("briefing")
	require.NoError(t, err)
	assert.Len(t, got, 2)
}

func TestFirstRoundSpecFindings_SkipsFollowUpsAndUncounted(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	now := time.Date(2026, 10, 26, 9, 0, 0, 0, time.UTC)
	finish := func(askID int64, findings int, at time.Time) {
		queueSpecReview(t, d, askID, at)
		ok, err := d.ClaimSpecReview(askID, 1, at)
		require.NoError(t, err)
		require.True(t, ok)
		require.NoError(t, d.FinishSpecReview(askID, 1, SpecReview{Result: "{}", Findings: findings}, at))
	}
	first := mustInsertAsk(t, d, OwnerAsk{WorkbenchID: pid, Kind: "review", Title: "s", DocPath: "a.md", DocType: "spec"})
	finish(first, 4, now)
	follow := mustInsertAsk(t, d, OwnerAsk{WorkbenchID: pid, Kind: "review", Title: "s2", DocPath: "a.md", DocType: "spec",
		PreviousAskID: sql.NullInt64{Int64: first, Valid: true}})
	finish(follow, 9, now)
	uncounted := mustInsertAsk(t, d, OwnerAsk{WorkbenchID: pid, Kind: "review", Title: "s3", DocPath: "b.md", DocType: "spec"})
	finish(uncounted, -1, now)

	sum, n, err := d.FirstRoundSpecFindings(0, now.Add(-time.Hour), now.Add(time.Hour))
	require.NoError(t, err)
	assert.Equal(t, 4, sum)
	assert.Equal(t, 1, n)
	sum, n, err = d.FirstRoundSpecFindings(pid, now.Add(-time.Hour), now.Add(time.Hour))
	require.NoError(t, err)
	assert.Equal(t, 4, sum)
	assert.Equal(t, 1, n)
	_, n, err = d.FirstRoundSpecFindings(pid+1000, now.Add(-time.Hour), now.Add(time.Hour))
	require.NoError(t, err)
	assert.Zero(t, n)
	_, n, err = d.FirstRoundSpecFindings(0, now.Add(time.Hour), now.Add(2*time.Hour))
	require.NoError(t, err)
	assert.Zero(t, n, "outside the range")
}

func TestFirstRoundReviewComments_SkipsFollowUpsAndCarried(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	now := time.Date(2026, 10, 26, 9, 0, 0, 0, time.UTC)
	stamp := now.Format(time.RFC3339)
	round := func(prev any) int64 {
		res, err := d.Exec(`INSERT INTO review_rounds (project_id, folder_root, base_sha, tree_sha, prev_round_id, created_at)
			VALUES (?, '/f', 'b', 't', ?, ?)`, pid, prev, stamp)
		require.NoError(t, err)
		id, err := res.LastInsertId()
		require.NoError(t, err)
		return id
	}
	comment := func(roundID int64, carried any, status string) {
		_, err := d.Exec(`INSERT INTO review_comments (round_id, body, carried_from, status) VALUES (?, 'c', ?, ?)`,
			roundID, carried, status)
		require.NoError(t, err)
	}
	r1 := round(nil)
	comment(r1, nil, "sent")
	comment(r1, nil, "resolved")
	comment(r1, nil, "draft")    // never sent: not counted
	comment(r1, nil, "outdated") // not counted, as in the signals
	r2 := round(r1)
	var c1 int64
	require.NoError(t, d.QueryRow(`SELECT MIN(id) FROM review_comments`).Scan(&c1))
	comment(r2, c1, "sent")
	comment(r2, nil, "sent")

	sum, rounds, err := d.FirstRoundReviewComments(pid, now.Add(-time.Hour), now.Add(time.Hour))
	require.NoError(t, err)
	assert.Equal(t, 2, sum)
	assert.Equal(t, 1, rounds)
	sum, rounds, err = d.FirstRoundReviewComments(0, now.Add(time.Hour), now.Add(2*time.Hour))
	require.NoError(t, err)
	assert.Zero(t, sum+rounds)
}

func TestFinishSpecReview_StoresFindings(t *testing.T) {
	d := openTestDB(t)
	askID := newReviewAsk(t, d)
	now := time.Date(2026, 10, 26, 9, 0, 0, 0, time.UTC)
	queueSpecReview(t, d, askID, now)
	got, err := d.GetSpecReview(askID)
	require.NoError(t, err)
	assert.Equal(t, -1, got.Findings, "not counted by default")
	_, err = d.ClaimSpecReview(askID, 7, now)
	require.NoError(t, err)
	require.NoError(t, d.FinishSpecReview(askID, 7, SpecReview{Result: "{}", Findings: 5}, now))
	got, err = d.GetSpecReview(askID)
	require.NoError(t, err)
	assert.Equal(t, 5, got.Findings)

	// A --force re-run (or a sweep relaunch) replaces result but keeps the
	// count of the review as it first finished: the coach's first-round number.
	later := now.Add(time.Hour)
	require.NoError(t, d.RequeueSpecReview(askID, true, later))
	ok, err := d.ClaimSpecReview(askID, 8, later)
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, d.FinishSpecReview(askID, 8, SpecReview{Result: `{"x":1}`, Findings: 1}, later))
	got, err = d.GetSpecReview(askID)
	require.NoError(t, err)
	assert.JSONEq(t, `{"x":1}`, got.Result, "the re-run's result is stored")
	assert.Equal(t, 5, got.Findings, "findings are written once")
}

func newTuningConversation(t *testing.T, d *DB) int64 {
	t.Helper()
	res, err := d.Exec(`INSERT INTO chat_conversations (title, context_type, created_at, updated_at)
		VALUES ('', 'analytics_tuning', 0, 0)`)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return id
}

func chatSkillFixture(fp, skill string) CoachProposal {
	p := coachFixture(fp)
	p.Destination = "claude_skill_user"
	p.Skill = skill
	return p
}

func TestCoachProposal_NewColumnsRoundTrip(t *testing.T) {
	d := openTestDB(t)
	now := time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	conv := newTuningConversation(t, d)
	p := chatSkillFixture("fp-chat", "review-pr")
	p.Origin = "chat"
	p.ConversationID = &conv
	id, err := d.InsertCoachProposal(p, now)
	require.NoError(t, err)
	got, err := d.GetCoachProposal(id)
	require.NoError(t, err)
	assert.Equal(t, "chat", got.Origin)
	assert.Equal(t, "review-pr", got.Skill)
	require.NotNil(t, got.ConversationID)
	assert.Equal(t, conv, *got.ConversationID)

	weekly, err := d.InsertCoachProposal(coachFixture("fp-weekly"), now)
	require.NoError(t, err)
	got, err = d.GetCoachProposal(weekly)
	require.NoError(t, err)
	assert.Equal(t, "weekly", got.Origin, "an empty origin is written as weekly")
	assert.Equal(t, "", got.Skill)
	assert.Nil(t, got.ConversationID)
}

func TestInsertChatCoachProposal_SetsConversation(t *testing.T) {
	d := openTestDB(t)
	now := time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	conv := newTuningConversation(t, d)
	id, err := d.InsertChatCoachProposal(chatSkillFixture("fp1", "a"), &conv, now)
	require.NoError(t, err)
	require.NotZero(t, id)
	got, err := d.GetCoachProposal(id)
	require.NoError(t, err)
	assert.Equal(t, "chat", got.Origin)
	require.NotNil(t, got.ConversationID)
	assert.Equal(t, conv, *got.ConversationID)
	assert.True(t, got.CreatedAt.Equal(now))

	byFP, err := d.CoachProposalByFingerprint("fp1")
	require.NoError(t, err)
	assert.Equal(t, id, byFP.ID)
	_, err = d.CoachProposalByFingerprint("missing")
	assert.ErrorIs(t, err, sql.ErrNoRows)
}

func TestInsertChatCoachProposal_ConversationRemoved(t *testing.T) {
	d := openTestDB(t)
	now := time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	conv := newTuningConversation(t, d)
	_, err := d.Exec(`DELETE FROM chat_conversations WHERE id = ?`, conv)
	require.NoError(t, err)
	id, err := d.InsertChatCoachProposal(chatSkillFixture("fp1", "a"), &conv, now)
	assert.True(t, errors.Is(err, ErrConversationRemoved), "got %v", err)
	assert.Zero(t, id)
	n, err := d.CountOpenCoachProposals()
	require.NoError(t, err)
	assert.Zero(t, n, "nothing filed")
}

func TestInsertChatCoachProposal_DeletedWorkbenchIsNotConversationRemoved(t *testing.T) {
	d := openTestDB(t)
	now := time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	conv := newTuningConversation(t, d)
	p := chatSkillFixture("fp1", "a")
	p.WorkbenchID = 999_999 // no such workbench
	_, err := d.InsertChatCoachProposal(p, &conv, now)
	require.Error(t, err)
	assert.False(t, errors.Is(err, ErrConversationRemoved), "got %v", err)
	assert.True(t, IsForeignKeyViolation(err), "got %v", err)
}

func TestInsertChatCoachProposal_TextBusy(t *testing.T) {
	d := openTestDB(t)
	now := time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	open, err := d.InsertCoachProposal(chatSkillFixture("fp-open", "a"), now)
	require.NoError(t, err)

	_, err = d.InsertChatCoachProposal(chatSkillFixture("fp-a", "a"), nil, now)
	require.True(t, errors.Is(err, ErrCoachTextBusy), "got %v", err)
	assert.Contains(t, err.Error(), fmt.Sprintf("#%d", open))

	id, err := d.InsertChatCoachProposal(chatSkillFixture("fp-b", "b"), nil, now)
	require.NoError(t, err)
	assert.NotZero(t, id, "another skill's text is free")

	// A decided proposal no longer holds the text.
	require.NoError(t, d.DecideCoachProposal(open, "open", "declined", now))
	id, err = d.InsertChatCoachProposal(chatSkillFixture("fp-a", "a"), nil, now)
	require.NoError(t, err)
	assert.NotZero(t, id)
}

// Two destination names of one text (the caller names the others) hold it for
// each other, whichever came first; another workbench's text is free.
func TestInsertChatCoachProposal_SameTextBusy(t *testing.T) {
	names := [2]string{"repo_agents_md", "repo_claude_md"}
	for _, order := range [][2]string{names, {names[1], names[0]}} {
		d := openTestDB(t)
		now := time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
		wb, err := d.CreateWorkbench("a", t.TempDir())
		require.NoError(t, err)
		other, err := d.CreateWorkbench("b", t.TempDir())
		require.NoError(t, err)
		insert := func(fp, dest, same string, wb int64) (int64, error) {
			p := coachFixture(fp)
			p.Destination, p.WorkbenchID = dest, wb
			return d.InsertChatCoachProposal(p, nil, now, same)
		}
		open, err := insert("fp-1", order[0], order[1], wb)
		require.NoError(t, err)
		_, err = insert("fp-2", order[1], order[0], wb)
		require.ErrorIs(t, err, ErrCoachTextBusy)
		assert.Contains(t, err.Error(), fmt.Sprintf("#%d", open))
		_, err = insert("fp-3", order[1], order[0], other)
		require.NoError(t, err)
		n, err := d.CountOpenCoachProposals()
		require.NoError(t, err)
		assert.Equal(t, 2, n)

		_, err = insert("fp-4", order[1], "no_such_name", wb)
		require.ErrorContains(t, err, "unknown coach destination", "a name nobody knows never skips the check")
	}
}

func TestInsertChatCoachProposal_FingerprintConflictIsZero(t *testing.T) {
	d := openTestDB(t)
	now := time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	first, err := d.InsertChatCoachProposal(chatSkillFixture("fp1", "a"), nil, now)
	require.NoError(t, err)
	require.NotZero(t, first)
	id, err := d.InsertChatCoachProposal(chatSkillFixture("fp1", "a"), nil, now)
	require.NoError(t, err, "a retry of the open proposal is a conflict, not busy")
	assert.Zero(t, id)
	require.NoError(t, d.DecideCoachProposal(first, "open", "declined", now))
	id, err = d.InsertChatCoachProposal(chatSkillFixture("fp1", "a"), nil, now)
	require.NoError(t, err)
	assert.Zero(t, id)
}

func TestCoachProposal_ConversationDeletedKeepsProposal(t *testing.T) {
	d := openTestDB(t)
	now := time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	conv := newTuningConversation(t, d)
	id, err := d.InsertChatCoachProposal(chatSkillFixture("fp1", "a"), &conv, now)
	require.NoError(t, err)
	_, err = d.Exec(`DELETE FROM chat_conversations WHERE id = ?`, conv)
	require.NoError(t, err)
	got, err := d.GetCoachProposal(id)
	require.NoError(t, err)
	assert.Nil(t, got.ConversationID)
	assert.Equal(t, "open", got.Status)
}

// A workbench repository edit stores its branch at Accept; measure_from is set
// once, only while accepted; the awaiting list holds accepted repo_* rows with
// no measure_from and no verdict.
func TestCoachProposal_WrittenBranchAndMeasureFrom(t *testing.T) {
	d := openTestDB(t)
	now := time.Date(2026, 10, 26, 9, 0, 0, 0, time.UTC)
	wb := newTestWorkbench(t, d)
	repo := func(fp string) int64 {
		p := coachFixture(fp)
		p.Destination, p.WorkbenchID = "repo_claude_md", wb
		id, err := d.InsertCoachProposal(p, now)
		require.NoError(t, err)
		return id
	}
	a, b, c, rolled := repo("r1"), repo("r2"), repo("r3"), repo("r4")
	open := repo("r5")
	other, err := d.InsertCoachProposal(coachFixture("s1"), now)
	require.NoError(t, err)
	for _, id := range []int64{a, b, c, rolled, other} {
		require.NoError(t, d.MarkCoachAccepted(id, "a\nb", "feature/x", "", CoachBaseline{}, now))
	}
	require.NoError(t, d.SetCoachVerdict(c, "too_little_data", nil, nil, now.Add(31*24*time.Hour)))
	require.NoError(t, d.DecideCoachProposal(rolled, "accepted", "rolled_back", now))

	got, err := d.GetCoachProposal(a)
	require.NoError(t, err)
	assert.Equal(t, "feature/x", got.WrittenBranch)
	assert.True(t, got.MeasureFrom.IsZero())

	awaiting, err := d.ListRepoProposalsAwaitingCommit()
	require.NoError(t, err)
	var ids []int64
	for _, p := range awaiting {
		ids = append(ids, p.ID)
	}
	assert.Equal(t, []int64{a, b}, ids, "not the judged, rolled back, open or non-repo rows (%d, %d, %d, %d)", c, rolled, open, other)

	at := now.Add(48 * time.Hour)
	set, err := d.SetCoachMeasureFrom(a, at)
	require.NoError(t, err)
	assert.True(t, set)
	set, err = d.SetCoachMeasureFrom(a, at.Add(time.Hour))
	require.NoError(t, err)
	assert.False(t, set, "set once")
	set, err = d.SetCoachMeasureFrom(rolled, at)
	require.NoError(t, err)
	assert.False(t, set, "only while accepted")
	set, err = d.SetCoachMeasureFrom(c, at)
	require.NoError(t, err)
	assert.False(t, set, "not after a verdict (the judge raced the commit check)")
	got, err = d.GetCoachProposal(a)
	require.NoError(t, err)
	assert.Equal(t, at, got.MeasureFrom.UTC())

	awaiting, err = d.ListRepoProposalsAwaitingCommit()
	require.NoError(t, err)
	require.Len(t, awaiting, 1)
	assert.Equal(t, b, awaiting[0].ID)
}

// A pull-request row stores pr_url at Accept and revert_pr_url at rollback;
// the commit-awaiting list skips it and the merge-awaiting list holds only PR
// rows.
func TestCoachProposal_PRURLs(t *testing.T) {
	d := openTestDB(t)
	now := time.Date(2026, 11, 19, 9, 0, 0, 0, time.UTC)
	wb := newTestWorkbench(t, d)
	repo := func(fp string) int64 {
		p := coachFixture(fp)
		p.Destination, p.WorkbenchID = "repo_claude_md", wb
		id, err := d.InsertCoachProposal(p, now)
		require.NoError(t, err)
		return id
	}
	pr, plain, open := repo("p1"), repo("p2"), repo("p3")
	require.NoError(t, d.MarkCoachAccepted(pr, "a", "main", "https://example.com/o/r/pull/1", CoachBaseline{}, now))
	require.NoError(t, d.MarkCoachAccepted(plain, "a", "main", "", CoachBaseline{}, now))

	got, err := d.GetCoachProposal(pr)
	require.NoError(t, err)
	assert.Equal(t, "https://example.com/o/r/pull/1", got.PRURL)
	assert.Empty(t, got.RevertPRURL)

	ids := func(ps []CoachProposal, err error) []int64 {
		require.NoError(t, err)
		var out []int64
		for _, p := range ps {
			out = append(out, p.ID)
		}
		return out
	}
	assert.Equal(t, []int64{plain}, ids(d.ListRepoProposalsAwaitingCommit()), "a PR row is skipped (%d)", pr)
	assert.Equal(t, []int64{pr}, ids(d.ListPRProposalsAwaitingMerge()), "only PR rows (%d, %d)", plain, open)

	set, err := d.SetCoachMeasureFrom(pr, now.Add(time.Hour))
	require.NoError(t, err)
	require.True(t, set)
	assert.Empty(t, ids(d.ListPRProposalsAwaitingMerge()), "measured")

	require.NoError(t, d.MarkCoachRolledBack(pr, "https://example.com/o/r/pull/2", now.Add(2*time.Hour)))
	got, err = d.GetCoachProposal(pr)
	require.NoError(t, err)
	assert.Equal(t, "rolled_back", got.Status)
	assert.Equal(t, "https://example.com/o/r/pull/2", got.RevertPRURL)
	assert.ErrorIs(t, d.MarkCoachRolledBack(pr, "x", now), ErrCoachStateChanged, "only from accepted")
	assert.ErrorIs(t, d.MarkCoachRolledBack(open, "", now), ErrCoachStateChanged, "an open row")
	require.NoError(t, d.MarkCoachRolledBack(plain, "", now))
}

func coachF(v float64) *float64 { return &v }

func TestCoachProposal_SignalRoundTrip(t *testing.T) {
	d := openTestDB(t)
	now := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	p := coachFixture("fp-signal")
	p.Signal, p.SignalArg = "denied", "git"
	id, err := d.InsertCoachProposal(p, now)
	require.NoError(t, err)
	require.NoError(t, d.MarkCoachAccepted(id, "a\nb", "", "",
		CoachBaseline{Value: coachF(2.0), N: 7, Context: coachF(1.5)}, now.Add(time.Hour)))
	require.NoError(t, d.SetCoachVerdict(id, "no_effect", coachF(2.1), coachF(1.4), now.Add(15*24*time.Hour)))

	got, err := d.GetCoachProposal(id)
	require.NoError(t, err)
	assert.Equal(t, "denied", got.Signal)
	assert.Equal(t, "git", got.SignalArg)
	require.NotNil(t, got.Baseline)
	assert.Equal(t, 2.0, *got.Baseline)
	assert.Equal(t, 7, got.BaselineN)
	require.NotNil(t, got.ContextBaseline)
	assert.Equal(t, 1.5, *got.ContextBaseline)
	assert.Equal(t, "no_effect", got.Verdict)
	require.NotNil(t, got.VerdictValue)
	assert.Equal(t, 2.1, *got.VerdictValue)
	require.NotNil(t, got.ContextValue)
	assert.Equal(t, 1.4, *got.ContextValue)
}

func TestCoachProposal_SignalRoundTripChatInsert(t *testing.T) {
	d := openTestDB(t)
	now := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	p := coachFixture("fp-signal-chat")
	p.Signal = "repeat_runs"
	id, err := d.InsertChatCoachProposal(p, nil, now)
	require.NoError(t, err)
	got, err := d.GetCoachProposal(id)
	require.NoError(t, err)
	assert.Equal(t, "repeat_runs", got.Signal)
	assert.Empty(t, got.SignalArg)
}

func TestCoachProposal_PreV2LeavesContextNull(t *testing.T) {
	d := openTestDB(t)
	now := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	id, err := d.InsertCoachProposal(coachFixture("fp-prev2"), now)
	require.NoError(t, err)
	require.NoError(t, d.MarkCoachAccepted(id, "a\nb", "", "", CoachBaseline{Value: coachF(3), N: 5}, now))
	require.NoError(t, d.SetCoachVerdict(id, "works", coachF(1), nil, now.Add(15*24*time.Hour)))

	got, err := d.GetCoachProposal(id)
	require.NoError(t, err)
	assert.Empty(t, got.Signal)
	assert.Empty(t, got.SignalArg)
	assert.Nil(t, got.ContextBaseline)
	assert.Nil(t, got.ContextValue)
}

func acceptedCoachRow(t *testing.T, d *DB, fp string, now time.Time) int64 {
	t.Helper()
	id, err := d.InsertCoachProposal(coachFixture(fp), now)
	require.NoError(t, err)
	require.NoError(t, d.MarkCoachAccepted(id, "a\nb", "", "", CoachBaseline{Value: coachF(3), N: 5}, now))
	return id
}

func TestSetCoachVerdict_DecidedRowRefused(t *testing.T) {
	d := openTestDB(t)
	now := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	id := acceptedCoachRow(t, d, "fp-decided", now)
	require.NoError(t, d.SetCoachVerdict(id, "works", coachF(1), nil, now))
	assert.ErrorIs(t, d.SetCoachVerdict(id, "no_effect", coachF(4), nil, now), ErrCoachStateChanged)

	got, err := d.GetCoachProposal(id)
	require.NoError(t, err)
	assert.Equal(t, "works", got.Verdict)
	require.NotNil(t, got.VerdictValue)
	assert.Equal(t, 1.0, *got.VerdictValue)
}

func TestSetCoachVerdict_TooLittleDataRejudged(t *testing.T) {
	d := openTestDB(t)
	now := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	id := acceptedCoachRow(t, d, "fp-retry", now)
	require.NoError(t, d.SetCoachVerdict(id, "too_little_data", nil, nil, now))
	require.NoError(t, d.SetCoachVerdict(id, "works", coachF(1), nil, now.Add(24*time.Hour)))

	got, err := d.GetCoachProposal(id)
	require.NoError(t, err)
	assert.Equal(t, "works", got.Verdict)
}

func TestSetCoachVerdict_NotMeasuredAccepted(t *testing.T) {
	d := openTestDB(t)
	now := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	id := acceptedCoachRow(t, d, "fp-not-measured", now)
	require.NoError(t, d.SetCoachVerdict(id, "not_measured", nil, nil, now))
	got, err := d.GetCoachProposal(id)
	require.NoError(t, err)
	assert.Equal(t, "not_measured", got.Verdict)
	// Any other value is still refused by the CHECK.
	id2 := acceptedCoachRow(t, d, "fp-bad-verdict", now)
	assert.Error(t, d.SetCoachVerdict(id2, "maybe", nil, nil, now))
}

// History markers (spec §5): the accepted and rolled-back proposals of one
// workbench and the global ones, by decided_at; workbench 0 = the global
// ones only.
func TestCoachDecisions_WorkbenchAndGlobal(t *testing.T) {
	d := openTestDB(t)
	now := time.Date(2026, 10, 26, 9, 0, 0, 0, time.UTC)
	wb := newTestWorkbench(t, d)
	other := newTestWorkbench(t, d)
	insert := func(fp string, workbench int64) int64 {
		p := coachFixture(fp)
		p.WorkbenchID, p.Title = workbench, "title "+fp
		id, err := d.InsertCoachProposal(p, now)
		require.NoError(t, err)
		return id
	}
	mine, global, theirs := insert("mine", wb), insert("global", 0), insert("theirs", other)
	rolled := insert("rolled", wb)
	insert("open", wb)
	require.NoError(t, d.MarkCoachAccepted(mine, "x", "", "", CoachBaseline{}, now.Add(3*time.Hour)))
	require.NoError(t, d.MarkCoachAccepted(global, "x", "", "", CoachBaseline{}, now.Add(time.Hour)))
	require.NoError(t, d.MarkCoachAccepted(theirs, "x", "", "", CoachBaseline{}, now.Add(time.Hour)))
	require.NoError(t, d.MarkCoachAccepted(rolled, "x", "", "", CoachBaseline{}, now.Add(time.Hour)))
	require.NoError(t, d.MarkCoachRolledBack(rolled, "", now.Add(2*time.Hour)))

	got, err := d.CoachDecisions(wb)
	require.NoError(t, err)
	var titles []string
	for _, c := range got {
		titles = append(titles, c.Title)
	}
	assert.Equal(t, []string{"title global", "title rolled", "title mine"}, titles, "by decided_at; open and another workbench's left out")
	assert.Equal(t, int64(0), got[0].WorkbenchID)
	assert.Equal(t, "rolled_back", got[1].Status)
	assert.True(t, got[1].DecidedAt.Equal(now.Add(2*time.Hour)))

	globals, err := d.CoachDecisions(0)
	require.NoError(t, err)
	require.Len(t, globals, 1)
	assert.Equal(t, "title global", globals[0].Title)
}
