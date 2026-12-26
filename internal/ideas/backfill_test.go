package ideas

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/digest"
)

// seedDigestTopicIdeasAt is seedDigestTopicIdeas with a caller-controlled
// parent-digest period_to — needed to place a topic precisely before/inside/
// after a backfill window, unlike seedDigestTopicIdeas which always dates
// itself at "now".
func seedDigestTopicIdeasAt(t *testing.T, d *db.DB, channelID, title string, ideas []digest.IdeaCandidate, decisions []digest.Decision, periodTo float64) int64 {
	t.Helper()
	seedCandidateMessages(t, d, channelID, ideas, decisions)
	if ideas == nil {
		ideas = []digest.IdeaCandidate{}
	}
	if decisions == nil {
		decisions = []digest.Decision{}
	}
	ideasJSON, err := json.Marshal(ideas)
	require.NoError(t, err)
	decisionsJSON, err := json.Marshal(decisions)
	require.NoError(t, err)

	digestID, err := d.UpsertDigest(db.Digest{
		ChannelID: channelID, Type: "channel", PeriodFrom: periodTo - 60, PeriodTo: periodTo,
		Summary: "s", Topics: "[]", Decisions: "[]", ActionItems: "[]", PeopleSignals: "[]", Situations: "[]",
	})
	require.NoError(t, err)

	require.NoError(t, d.InsertDigestTopics(digestID, []db.DigestTopic{{
		Idx: 0, Title: title, Summary: "s", Decisions: string(decisionsJSON), ActionItems: "[]",
		Situations: "[]", KeyMessages: "[]", Ideas: string(ideasJSON),
	}}))

	var topicID int64
	require.NoError(t, d.QueryRow(`SELECT id FROM digest_topics WHERE digest_id = ?`, digestID).Scan(&topicID))
	return topicID
}

// backfillCfg is testCfg with the ideas registry on, so Backfill runs its
// stage-2 consolidator (R17 skips it when ideas.enabled=false).
func backfillCfg() *config.Config {
	cfg := testCfg()
	cfg.Ideas.Enabled = true
	return cfg
}

// TestBackfill_DrainRespectsBoundAndRestoresAboveHighWaterMark covers three
// of the Step 1 requirements at once: the drain loop stays bounded by `to`
// (material after it is never rendered into a prompt or consumed), and the
// restore lands on max(saved, reached) — here saved wins, since a
// mid-history backfill must not regress the floor the ordinary daemon had
// already reached past the window.
func TestBackfill_DrainRespectsBoundAndRestoresAboveHighWaterMark(t *testing.T) {
	d := newTestDB(t)
	seedWorkspace(t, d)

	now := time.Now()
	from := now.Add(-72 * time.Hour)
	to := now.Add(-24 * time.Hour)

	midRef := "CMID|1.1"
	// Inserted first, so it gets the LOWER id — matching the ORDINARY case
	// where historical topics are older (and thus lower-id) than the
	// "already synced, near now" material the ordinary daemon consumed past
	// already. This is not a universal guarantee — a regenerated digest can
	// get a higher id despite an older period, see
	// TestGB3_Backfill_RegeneratedOldDigestNotSweptIntoWindow — just the
	// scenario this particular test is pinning.
	midTopicID := seedDigestTopicIdeasAt(t, d, "CMID", "mid-window",
		[]digest.IdeaCandidate{{Text: "try X", By: "Ann", MessageTS: "1.1"}}, nil,
		float64(from.Add(24*time.Hour).Unix()))
	postToTopicID := seedDigestTopicIdeasAt(t, d, "CAFTER", "after-window",
		[]digest.IdeaCandidate{{Text: "irrelevant", By: "Bob", MessageTS: "9.9"}}, nil,
		float64(to.Add(time.Hour).Unix()))
	require.Greater(t, postToTopicID, midTopicID)

	// Simulate the ordinary daemon having already processed up through (and
	// including) the post-`to` topic before this backfill ever runs.
	require.NoError(t, d.SetIdeasFloors(postToTopicID, 0, 0))

	var captured []string
	gen := &fakeGen{reply: func(user string) (string, error) {
		captured = append(captured, user)
		return fmt.Sprintf(`{"ops":[{"op":"new_idea","title":"Try X","essence":"e",
			"mentions":[{"source":"slack","ref":%q,"quote":"try X","author":"Ann","said_at":"2026-08-01T00:00:00Z"}]}]}`, midRef), nil
	}}
	p := New(d, backfillCfg(), gen, testLogger())

	result, err := p.Backfill(context.Background(), from, to, nil)
	require.NoError(t, err)
	assert.Equal(t, 1, result.Proposed)
	assert.Equal(t, 1, gen.calls, "only the in-window topic should ever reach the AI")

	for _, u := range captured {
		assert.NotContains(t, u, "CAFTER", "material after `to` must never be rendered into the prompt")
	}

	dFloor, _, _, err := d.GetIdeasFloors()
	require.NoError(t, err)
	assert.Equal(t, postToTopicID, dFloor,
		"restore must land on max(saved, reached) — the pre-backfill high-water mark, not wherever the bounded drain reached")

	ideas, err := d.ListIdeas(db.IdeaFilter{})
	require.NoError(t, err)
	require.Len(t, ideas, 1)
	mentions, err := d.ListIdeaMentions(ideas[0].ID)
	require.NoError(t, err)
	require.Len(t, mentions, 1)
	assert.Equal(t, midRef, mentions[0].Ref)

	// The post-`to` topic's own material must still be there, unconsumed,
	// for the ordinary daemon to find whenever its floor genuinely reaches it.
	after, err := d.ListDigestTopicIdeasAfter(midTopicID, 0, 0)
	require.NoError(t, err)
	require.Len(t, after, 1)
	assert.Equal(t, postToTopicID, after[0].TopicID)
}

// TestBackfill_SecondIdenticalRun_ProposedZero pins IDEA-05 at the Backfill
// level: re-running the exact same window never duplicates a registry item,
// because the ref-level dedup in applyConsolidateOps catches it even though
// Backfill re-lowers the digest floor on every call.
func TestBackfill_SecondIdenticalRun_ProposedZero(t *testing.T) {
	d := newTestDB(t)
	seedWorkspace(t, d)

	now := time.Now()
	from := now.Add(-72 * time.Hour)
	to := now.Add(-24 * time.Hour)
	ref := "CBF|1.1"
	seedDigestTopicIdeasAt(t, d, "CBF", "backfill window",
		[]digest.IdeaCandidate{{Text: "try X", By: "Ann", MessageTS: "1.1"}}, nil,
		float64(from.Add(24*time.Hour).Unix()))

	gen := &fakeGen{reply: func(string) (string, error) {
		return fmt.Sprintf(`{"ops":[{"op":"new_idea","title":"Try X","essence":"e",
			"mentions":[{"source":"slack","ref":%q,"quote":"try X","author":"Ann","said_at":"2026-08-01T00:00:00Z"}]}]}`, ref), nil
	}}
	p := New(d, backfillCfg(), gen, testLogger())

	result1, err := p.Backfill(context.Background(), from, to, nil)
	require.NoError(t, err)
	assert.Equal(t, 1, result1.Proposed)

	result2, err := p.Backfill(context.Background(), from, to, nil)
	require.NoError(t, err)
	assert.Equal(t, 0, result2.Proposed, "re-mining an already-mined window must not duplicate")
	assert.Greater(t, result2.MentionsDeduped, 0, "the already-mined ref must be counted as deduped")

	ideas, err := d.ListIdeas(db.IdeaFilter{})
	require.NoError(t, err)
	assert.Len(t, ideas, 1, "the second run must not create a duplicate idea")
}

// TestBackfill_CoverageSkip_LeavesCoveredAccountsAlone pins spec §4 layer 2:
// an account whose window is already fully covered by an existing
// stream_digests row must never have its floor lowered, and stage-1 must
// never call the generator for it — even though real, unprocessed-looking
// Gmail/Jira data sits right inside the requested window. Without the
// coverage check, Backfill's lower step would drag both accounts' floors
// down and expose that data, so this test is sensitive to the skip actually
// firing.
func TestBackfill_CoverageSkip_LeavesCoveredAccountsAlone(t *testing.T) {
	d := newTestDB(t)
	seedWorkspace(t, d)

	now := time.Now()
	from := now.Add(-72 * time.Hour)
	to := now.Add(-24 * time.Hour)

	gmailAcct := seedGoogleAccount(t, d, float64(now.Unix()))
	priorGmailFloor := float64(to.Add(time.Hour).Unix())
	setIdeasEmailFloorRaw(t, d, gmailAcct, priorGmailFloor)
	_, err := d.InsertStreamDigest(db.StreamDigest{
		Source: "gmail", AccountID: gmailAcct,
		PeriodFrom: from.Add(-2 * time.Hour).UTC().Format(time.RFC3339),
		PeriodTo:   to.Add(2 * time.Hour).UTC().Format(time.RFC3339),
		TopicsJSON: "[]",
	})
	require.NoError(t, err)
	seedGmailMessageIdeas(t, d, gmailAcct, "m1", "thr-1", "a@example.com", "Ann", "Subj", "body",
		from.Add(time.Hour).UTC().Format(time.RFC3339))

	jiraAcct := seedJiraAccount(t, d)
	priorJiraFloor := db.FormatJiraTime(to.Add(time.Hour))
	setIdeasJiraFloorRaw(t, d, jiraAcct, priorJiraFloor)
	_, err = d.InsertStreamDigest(db.StreamDigest{
		Source: "jira", AccountID: jiraAcct,
		PeriodFrom: db.FormatJiraTime(from.Add(-2 * time.Hour)),
		PeriodTo:   db.FormatJiraTime(to.Add(2 * time.Hour)),
		TopicsJSON: "[]",
	})
	require.NoError(t, err)
	seedJiraIssueIdeas(t, d, jiraAcct, "WT-1", "WT", "Add caching layer", "Open", "new",
		"We should add a caching layer.", db.FormatJiraTime(from.Add(time.Hour)))

	gen := &fakeGen{reply: func(string) (string, error) { return `{"ops":[]}`, nil }}
	p := New(d, backfillCfg(), gen, testLogger())

	result, err := p.Backfill(context.Background(), from, to, nil)
	require.NoError(t, err)
	assert.Zero(t, result.Proposed)
	assert.Zero(t, gen.calls, "a fully-covered backfill window must produce zero AI calls at any stage")

	gmailFloor, err := d.IdeasEmailFloor(gmailAcct)
	require.NoError(t, err)
	assert.Equal(t, priorGmailFloor, gmailFloor, "a covered gmail account's floor must be untouched by backfill")

	jiraFloor, err := d.IdeasJiraFloor(jiraAcct)
	require.NoError(t, err)
	assert.Equal(t, priorJiraFloor, jiraFloor, "a covered jira account's floor must be untouched by backfill")
}

// TestBackfill_NeverLowersTheStoredFloors pins #581: Backfill works from
// in-memory lowered floors and never writes a lowered one to the DB. At every
// AI call — any moment a kill could land — the stored workspace and
// per-account floors still read their pre-backfill values, so a killed run
// leaves the forward run exactly where it was instead of weeks back.
func TestBackfill_NeverLowersTheStoredFloors(t *testing.T) {
	d := newTestDB(t)
	seedWorkspace(t, d)
	now := time.Now()
	from, to := now.Add(-72*time.Hour), now.Add(-24*time.Hour)

	seedDigestTopicIdeasAt(t, d, "CMID", "mid-window",
		[]digest.IdeaCandidate{{Text: "try X", By: "Ann", MessageTS: "1.1"}}, nil,
		float64(from.Add(24*time.Hour).Unix()))
	postTo := seedDigestTopicIdeasAt(t, d, "CAFTER", "after-window",
		[]digest.IdeaCandidate{{Text: "later", By: "Bob", MessageTS: "9.9"}}, nil,
		float64(to.Add(time.Hour).Unix()))
	require.NoError(t, d.SetIdeasFloors(postTo, 0, 0))

	gmailAcct := seedGoogleAccount(t, d, float64(now.Unix()))
	savedEmail := float64(now.Add(-time.Hour).Unix())
	setIdeasEmailFloorRaw(t, d, gmailAcct, savedEmail)
	seedGmailMessageIdeas(t, d, gmailAcct, "m1", "thr-1", "a@example.com", "Ann", "Subj", "we should try X",
		from.Add(time.Hour).UTC().Format(time.RFC3339))
	jiraAcct := seedJiraAccount(t, d)
	savedJira := db.FormatJiraTime(now.Add(-time.Hour))
	setIdeasJiraFloorRaw(t, d, jiraAcct, savedJira)
	seedJiraIssueIdeas(t, d, jiraAcct, "WT-1", "WT", "Add caching layer", "Open", "new",
		"We should add a caching layer.", db.FormatJiraTime(from.Add(2*time.Hour)))

	type snapshot struct {
		digest, stream, transcript int64
		email                      float64
		jira                       string
	}
	var seen []snapshot
	gen := &fakeGen{reply: func(user string) (string, error) {
		var s snapshot
		var err error
		s.digest, s.stream, s.transcript, err = d.GetIdeasFloors()
		require.NoError(t, err)
		s.email, err = d.IdeasEmailFloor(gmailAcct)
		require.NoError(t, err)
		s.jira, err = d.IdeasJiraFloor(jiraAcct)
		require.NoError(t, err)
		seen = append(seen, s)
		if strings.Contains(user, "=== REGISTRY ===") {
			return `{"ops":[{"op":"new_idea","title":"Try X","essence":"e",
				"mentions":[{"source":"slack","ref":"CMID|1.1","quote":"try X","author":"Ann","said_at":"2026-08-01T00:00:00Z"}]}]}`, nil
		}
		return `{"topics":[{"title":"t","summary":"s","ideas":[],"decisions":[{"text":"d","author":"Ann","ref":"x"}]}]}`, nil
	}}

	_, err := New(d, backfillCfg(), gen, testLogger()).Backfill(context.Background(), from, to, nil)
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(seen), 3, "stage-1 email, stage-1 jira and the consolidator all ran")
	want := snapshot{digest: postTo, email: savedEmail, jira: savedJira}
	for i, s := range seen {
		assert.Equal(t, want, s, "AI call %d: the stored floors must keep their pre-backfill values", i)
	}
}

// TestBackfill_UncoveredAccounts_ConsumeAndRestoreReachedWins is Phase 1's
// dedicated consumption test — every other account-touching test in this
// file (TestBackfill_CoverageSkip_LeavesCoveredAccountsAlone) asserts ZERO
// generator calls, the covered case. This one drives real, uncovered Gmail
// and Jira material through Backfill and checks the opposite: the generator
// IS called, each account's own floor genuinely advances during the drain,
// and the restore explicitly lands on the REACHED value rather than the
// pre-backfill saved one — the mirror image of
// TestBackfill_DrainRespectsBoundAndRestoresAboveHighWaterMark, where saved
// wins instead because it is the larger of the two there.
func TestBackfill_UncoveredAccounts_ConsumeAndRestoreReachedWins(t *testing.T) {
	d := newTestDB(t)
	seedWorkspace(t, d)

	now := time.Now()
	from := now.Add(-72 * time.Hour)
	to := now.Add(-24 * time.Hour)

	gmailAcct := seedGoogleAccount(t, d, float64(now.Unix()))
	savedGmailFloor := float64(from.Add(-2 * time.Hour).Unix())
	setIdeasEmailFloorRaw(t, d, gmailAcct, savedGmailFloor)
	msgTS := from.Add(time.Hour).UTC().Format(time.RFC3339)
	seedGmailMessageIdeas(t, d, gmailAcct, "m1", "thr-1", "a@example.com", "Ann", "Subj", "we should try X", msgTS)

	jiraAcct := seedJiraAccount(t, d)
	savedJiraFloor := db.FormatJiraTime(from.Add(-2 * time.Hour))
	setIdeasJiraFloorRaw(t, d, jiraAcct, savedJiraFloor)
	issueUpdated := db.FormatJiraTime(from.Add(2 * time.Hour))
	seedJiraIssueIdeas(t, d, jiraAcct, "WT-1", "WT", "Add caching layer", "Open", "new",
		"We should add a caching layer.", issueUpdated)

	gen := &fakeGen{reply: func(user string) (string, error) {
		switch {
		case strings.Contains(user, "=== REGISTRY ==="):
			// The stage-2 consolidate call — fold both stage-1 units in, so
			// Proposed pins that phase 1's output actually reaches phase 2
			// within this same backfill run (GB1).
			return fmt.Sprintf(`{"ops":[
				{"op":"new_idea","title":"Try X","essence":"e","mentions":[{"source":"gmail","ref":"gmail:%d:thr-1","quote":"try X","author":"Ann","said_at":"2026-08-01T00:00:00Z"}]},
				{"op":"new_idea","title":"Add caching layer","essence":"e","mentions":[{"source":"jira","ref":"WT-1","quote":"add caching layer","author":"Ann","said_at":"2026-08-01T00:00:00Z"}]}
			]}`, gmailAcct), nil
		case strings.Contains(user, "gmail:"):
			return fmt.Sprintf(`{"topics":[{"title":"t","summary":"s","ideas":[{"text":"try X","author":"Ann","ref":"gmail:%d:thr-1"}],"decisions":[]}]}`, gmailAcct), nil
		case strings.Contains(user, "WT-1"):
			return `{"topics":[{"title":"t","summary":"s","ideas":[{"text":"add caching layer","author":"Ann","ref":"WT-1"}],"decisions":[]}]}`, nil
		default:
			return `{"ops":[]}`, nil
		}
	}}
	p := New(d, backfillCfg(), gen, testLogger())

	result, err := p.Backfill(context.Background(), from, to, nil)
	require.NoError(t, err)
	assert.Greater(t, gen.calls, 0, "an uncovered account's stage-1 pass must call the generator")
	assert.Equal(t, 2, result.Proposed, "phase-1 output from both accounts must be visible to and consolidated by phase 2 within this same run (GB1)")

	gmailFloor, err := d.IdeasEmailFloor(gmailAcct)
	require.NoError(t, err)
	assert.Equal(t, float64(from.Add(time.Hour).Unix()), gmailFloor, "the gmail floor must advance to the message it actually consumed")
	assert.Greater(t, gmailFloor, savedGmailFloor, "restore must land on the REACHED value, not the pre-backfill saved one, when reached is the larger of the two")

	jiraFloor, err := d.IdeasJiraFloor(jiraAcct)
	require.NoError(t, err)
	assert.Equal(t, issueUpdated, jiraFloor, "the jira floor must advance to the issue it actually consumed")
	reachedUnix, ok := db.ParseJiraTime(jiraFloor)
	require.True(t, ok)
	savedUnix, ok := db.ParseJiraTime(savedJiraFloor)
	require.True(t, ok)
	assert.Greater(t, reachedUnix, savedUnix, "restore must land on the REACHED value, not the pre-backfill saved one, when reached is the larger of the two")
}

// TestGB1_BackfillConsolidatesItsOwnStage1Output pins GB1 directly: a
// backfill's own stage-1 stream_digests row — written with created_at "now"
// but a period_to entirely inside [from, to] — must be visible to and folded
// in by the SAME backfill's stage-2 consolidate pass. Before the fix,
// ListStreamDigestsAfter bounded on created_at, which is always after `to`
// for a row a backfill just wrote itself, making phase 1's output invisible
// to phase 2 in the very run that produced it — this is the test that would
// have caught the bug.
func TestGB1_BackfillConsolidatesItsOwnStage1Output(t *testing.T) {
	d := newTestDB(t)
	seedWorkspace(t, d)

	now := time.Now()
	from := now.Add(-72 * time.Hour)
	to := now.Add(-24 * time.Hour)

	gmailAcct := seedGoogleAccount(t, d, float64(now.Unix()))
	setIdeasEmailFloorRaw(t, d, gmailAcct, float64(from.Add(-time.Hour).Unix()))
	seedGmailMessageIdeas(t, d, gmailAcct, "m1", "thr-1", "a@example.com", "Ann", "Subj", "we should try X",
		from.Add(time.Hour).UTC().Format(time.RFC3339))

	gen := &fakeGen{reply: func(user string) (string, error) {
		if strings.Contains(user, "=== REGISTRY ===") {
			// The stage-2 consolidate call.
			return fmt.Sprintf(`{"ops":[{"op":"new_idea","title":"Try X","essence":"e",
				"mentions":[{"source":"gmail","ref":"gmail:%d:thr-1","quote":"try X","author":"Ann","said_at":"2026-08-01T00:00:00Z"}]}]}`, gmailAcct), nil
		}
		// The stage-1 gmail digest call.
		return fmt.Sprintf(`{"topics":[{"title":"t","summary":"s","ideas":[{"text":"try X","author":"Ann","ref":"gmail:%d:thr-1"}],"decisions":[]}]}`, gmailAcct), nil
	}}
	p := New(d, backfillCfg(), gen, testLogger())

	result, err := p.Backfill(context.Background(), from, to, nil)
	require.NoError(t, err)
	assert.GreaterOrEqual(t, result.Proposed, 1, "phase-1 output must be consolidated within the same backfill run, not left invisible to phase 2")

	ideasRows, err := d.ListIdeas(db.IdeaFilter{})
	require.NoError(t, err)
	require.Len(t, ideasRows, 1)
}

// TestGB2_Backfill_ConsolidateStillRunsAfterStage1Caps pins GB2 directly:
// with a tiny per-phase cycle budget, stage 1 caps out mid-window (more
// gmail messages remain than fit in one fetch pass), and the run must both
// report Capped=true AND still give the consolidate phase its own turn — the
// shared-counter bug would have left phase 1 exhausting the whole budget
// and starving phase 2 of every cycle.
func TestGB2_Backfill_ConsolidateStillRunsAfterStage1Caps(t *testing.T) {
	d := newTestDB(t)
	seedWorkspace(t, d)

	restore := SetBackfillMaxCyclesForTest(1)
	defer restore()

	now := time.Now()
	from := now.Add(-72 * time.Hour)
	to := now.Add(-24 * time.Hour)

	gmailAcct := seedGoogleAccount(t, d, float64(now.Unix()))
	setIdeasEmailFloorRaw(t, d, gmailAcct, float64(from.Add(-time.Hour).Unix()))

	// More messages than one gmail pre-digest pass's own fetch window (500),
	// so a single-cycle stage-1 cap genuinely cuts the drain off mid-window
	// rather than just finishing a small backlog early.
	base := from.Add(time.Hour).Unix()
	tx, err := d.Begin()
	require.NoError(t, err)
	for i := range 501 {
		ts := time.Unix(base+int64(i), 0).UTC().Format(time.RFC3339)
		_, ierr := tx.Exec(`INSERT INTO gmail_messages (account_id, id, thread_id, from_email, from_name, subject, body_text, internal_date)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			gmailAcct, fmt.Sprintf("m%d", i), fmt.Sprintf("thr-%d", i), "a@example.com", "Ann", "s", "we should try X", ts)
		require.NoError(t, ierr)
	}
	require.NoError(t, tx.Commit())

	var consolidateCalled bool
	gen := &fakeGen{reply: func(user string) (string, error) {
		if strings.Contains(user, "=== REGISTRY ===") {
			consolidateCalled = true
			return `{"ops":[]}`, nil
		}
		return fmt.Sprintf(`{"topics":[{"title":"t","summary":"s","ideas":[{"text":"try X","author":"Ann","ref":"gmail:%d:thr-0"}],"decisions":[]}]}`, gmailAcct), nil
	}}
	p := New(d, backfillCfg(), gen, testLogger())

	result, err := p.Backfill(context.Background(), from, to, nil)
	require.NoError(t, err)
	assert.True(t, result.Capped, "stage-1 must report Capped when it hits its own per-phase cycle budget without converging")
	assert.True(t, consolidateCalled, "the consolidate phase must still run after stage-1 hits its own cap — a shared cycle counter would have starved it entirely")
}

// TestGB3_Backfill_RegeneratedOldDigestNotSweptIntoWindow pins GB3 at the
// Backfill level: a digest for an OLD period, regenerated (deleted and
// re-inserted, the digest pipeline's own re-digest shape) after an
// in-window digest already exists, ends up with a HIGHER topic id than the
// in-window one despite its content period staying outside [from, to]. The
// backfill must still consume the in-window topic and must NOT consume the
// regenerated old-period one, even though its id now sits above the floor.
func TestGB3_Backfill_RegeneratedOldDigestNotSweptIntoWindow(t *testing.T) {
	d := newTestDB(t)
	seedWorkspace(t, d)

	now := time.Now()
	from := now.Add(-72 * time.Hour)
	to := now.Add(-24 * time.Hour)
	inWindowRef := "CIN|1.1"

	// The original old-period digest — low id, deleted and regenerated below.
	oldDigestPeriod := float64(from.Add(-240 * time.Hour).Unix()) // well before the window
	staleTopicID := seedDigestTopicIdeasAt(t, d, "COLD-ORIG", "stale-original",
		[]digest.IdeaCandidate{{Text: "stale original", By: "Ann", MessageTS: "0.1"}}, nil, oldDigestPeriod)

	// An in-window digest, inserted SECOND — gets a higher id than the stale one.
	inWindowTopicID := seedDigestTopicIdeasAt(t, d, "CIN", "in-window",
		[]digest.IdeaCandidate{{Text: "try X", By: "Ann", MessageTS: "1.1"}}, nil,
		float64(from.Add(24*time.Hour).Unix()))
	require.Greater(t, inWindowTopicID, staleTopicID)

	// Regenerate the old digest: delete it, re-insert with the SAME old
	// period — its new topic id is now HIGHER than the in-window one's, even
	// though its content period is still outside [from, to].
	var staleDigestID int64
	require.NoError(t, d.QueryRow(`SELECT digest_id FROM digest_topics WHERE id = ?`, staleTopicID).Scan(&staleDigestID))
	_, err := d.Exec(`DELETE FROM digest_topics WHERE digest_id = ?`, staleDigestID)
	require.NoError(t, err)
	_, err = d.Exec(`DELETE FROM digests WHERE id = ?`, staleDigestID)
	require.NoError(t, err)
	regeneratedOldTopicID := seedDigestTopicIdeasAt(t, d, "COLD", "regenerated-old",
		[]digest.IdeaCandidate{{Text: "regenerated old", By: "Ann", MessageTS: "0.2"}}, nil, oldDigestPeriod)
	require.Greater(t, regeneratedOldTopicID, inWindowTopicID)

	var captured []string
	gen := &fakeGen{reply: func(user string) (string, error) {
		captured = append(captured, user)
		return fmt.Sprintf(`{"ops":[{"op":"new_idea","title":"Try X","essence":"e",
			"mentions":[{"source":"slack","ref":%q,"quote":"try X","author":"Ann","said_at":"2026-08-01T00:00:00Z"}]}]}`, inWindowRef), nil
	}}
	p := New(d, backfillCfg(), gen, testLogger())

	result, err := p.Backfill(context.Background(), from, to, nil)
	require.NoError(t, err)
	assert.Equal(t, 1, result.Proposed, "the in-window topic must still be consumed despite the regenerated old topic sitting above it by id")

	for _, u := range captured {
		assert.NotContains(t, u, "COLD", "the regenerated old-period topic must never be rendered into the prompt despite its higher id")
	}
}

// TestBackfill_EmptyWindow_CleanNoOpFloorsRestored is the degenerate case: a
// one-second window with no material anywhere lowers, drains (finding
// nothing), and restores the floors right back to their starting values —
// no AI call, no cycle wasted beyond the minimum.
func TestBackfill_EmptyWindow_CleanNoOpFloorsRestored(t *testing.T) {
	d := newTestDB(t)
	seedWorkspace(t, d)

	from := time.Now().Add(-time.Hour)
	to := from.Add(time.Second)

	gen := &fakeGen{reply: func(string) (string, error) {
		t.Fatal("an empty window must never call the generator")
		return "", nil
	}}
	p := New(d, backfillCfg(), gen, testLogger())

	beforeDigest, beforeStream, beforeTranscript, err := d.GetIdeasFloors()
	require.NoError(t, err)

	result, err := p.Backfill(context.Background(), from, to, nil)
	require.NoError(t, err)
	assert.Zero(t, result.Proposed)
	assert.Zero(t, result.MentionsDeduped)
	assert.Zero(t, gen.calls)

	afterDigest, afterStream, afterTranscript, err := d.GetIdeasFloors()
	require.NoError(t, err)
	assert.Equal(t, beforeDigest, afterDigest)
	assert.Equal(t, beforeStream, afterStream)
	assert.Equal(t, beforeTranscript, afterTranscript)
}

// TestBackfill_ToDefaultsToNow covers the CLI's "flagless --to" contract at
// the engine level: a zero `to` behaves as "now" rather than an unbounded
// zero-value bound.
func TestBackfill_ToDefaultsToNow(t *testing.T) {
	d := newTestDB(t)
	seedWorkspace(t, d)

	from := time.Now().Add(-time.Hour)
	ref := "CNOW|1.1"
	seedDigestTopicIdeasAt(t, d, "CNOW", "recent",
		[]digest.IdeaCandidate{{Text: "try X", By: "Ann", MessageTS: "1.1"}}, nil,
		float64(from.Add(30*time.Minute).Unix()))

	gen := &fakeGen{reply: func(string) (string, error) {
		return fmt.Sprintf(`{"ops":[{"op":"new_idea","title":"Try X","essence":"e",
			"mentions":[{"source":"slack","ref":%q,"quote":"try X","author":"Ann","said_at":"2026-08-01T00:00:00Z"}]}]}`, ref), nil
	}}
	p := New(d, backfillCfg(), gen, testLogger())

	result, err := p.Backfill(context.Background(), from, time.Time{}, nil)
	require.NoError(t, err)
	assert.Equal(t, 1, result.Proposed, "a zero `to` must still reach material up through now")
}

// TestBackfill_ProgressCallback_ReportsEachCycle pins the CLI's per-cycle
// progress contract: progress is called once per drain cycle with
// increasing, 1-based cycle numbers, and Cycles matches the last one seen.
func TestBackfill_ProgressCallback_ReportsEachCycle(t *testing.T) {
	d := newTestDB(t)
	seedWorkspace(t, d)

	from := time.Now().Add(-time.Hour)
	to := from.Add(30 * time.Minute)

	gen := &fakeGen{reply: func(string) (string, error) { return `{"ops":[]}`, nil }}
	p := New(d, backfillCfg(), gen, testLogger())

	var seen []int
	result, err := p.Backfill(context.Background(), from, to, func(cycle int) {
		seen = append(seen, cycle)
	})
	require.NoError(t, err)
	require.NotEmpty(t, seen)
	for i, c := range seen {
		assert.Equal(t, i+1, c, "progress cycles must be 1-based and strictly increasing")
	}
	assert.Equal(t, seen[len(seen)-1], result.Cycles)
}

// TestD10_BoundedBackfillDoesNotStrandUnconsolidatedStreamRows pins IDEA-01
// floor honesty for the STREAM floor across a bounded backfill. A going-forward
// daemon stream_digests row (period_to ≈ now, above the window's `to`) can sit
// at a LOWER id than the in-window rows a bounded backfill consolidates: the
// consolidator's `period_to <= to` bound skips it, then advances the stream
// floor onto the higher-id in-window rows — stranding the skipped row below the
// floor forever. The restore must cap the stream floor below the lowest such
// row so it stays minable on the next incremental pass.
func TestD10_BoundedBackfillDoesNotStrandUnconsolidatedStreamRows(t *testing.T) {
	d := newTestDB(t)
	seedWorkspace(t, d)

	now := time.Now()
	from := now.Add(-72 * time.Hour)
	to := now.Add(-24 * time.Hour)

	unit := `[{"title":"t","summary":"s","ideas":[{"text":"x","author":"a","ref":"gmail:1:thr"}],"decisions":[]}]`

	// Going-forward rows: period_to AFTER `to` (≈ now), inserted FIRST so they
	// take the LOWER ids — the ordinary daemon produced them but has not yet
	// consolidated them.
	var pendingIDs []int64
	for range 5 {
		id, err := d.InsertStreamDigest(db.StreamDigest{
			Source: "gmail", AccountID: 1, Scope: "acct",
			PeriodFrom: now.Add(-2 * time.Hour).UTC().Format(time.RFC3339),
			PeriodTo:   now.UTC().Format(time.RFC3339),
			TopicsJSON: unit,
		})
		require.NoError(t, err)
		pendingIDs = append(pendingIDs, id)
	}
	// In-window rows: period_to INSIDE [from, to], inserted SECOND so they take
	// the HIGHER ids — the material the bounded backfill actually consolidates.
	var inWindowIDs []int64
	for range 5 {
		id, err := d.InsertStreamDigest(db.StreamDigest{
			Source: "gmail", AccountID: 1, Scope: "acct",
			PeriodFrom: from.UTC().Format(time.RFC3339),
			PeriodTo:   to.Add(-time.Hour).UTC().Format(time.RFC3339),
			TopicsJSON: unit,
		})
		require.NoError(t, err)
		inWindowIDs = append(inWindowIDs, id)
	}
	require.Greater(t, inWindowIDs[0], pendingIDs[len(pendingIDs)-1])

	// Nothing consolidated yet — the stream floor sits below every row.
	require.NoError(t, d.SetIdeasFloors(0, 0, 0))

	gen := &fakeGen{reply: func(user string) (string, error) {
		return `{"ops":[]}`, nil // clean no-op: advance floors, mint nothing
	}}
	p := New(d, backfillCfg(), gen, testLogger())

	_, err := p.Backfill(context.Background(), from, to, nil)
	require.NoError(t, err)

	_, streamFloor, _, err := d.GetIdeasFloors()
	require.NoError(t, err)
	assert.Less(t, streamFloor, pendingIDs[0],
		"the bounded backfill must not advance the stream floor onto or past the lowest still-unconsolidated going-forward row")

	// Every going-forward row remains visible to the next incremental pass.
	remaining, err := d.ListStreamDigestsAfter(streamFloor, "")
	require.NoError(t, err)
	seen := map[int64]bool{}
	for _, s := range remaining {
		seen[s.ID] = true
	}
	for _, id := range pendingIDs {
		assert.True(t, seen[id], "going-forward row %d must remain minable after the backfill", id)
	}
}

// --- lock.go -----------------------------------------------------------

func TestBackfillLock_AcquireThenFresh(t *testing.T) {
	dir := t.TempDir()
	release, err := AcquireBackfillLock(dir, "test")
	require.NoError(t, err)
	defer release()

	assert.True(t, BackfillLockFresh(dir))
}

func TestBackfillLock_SecondAcquireWhileFreshErrors(t *testing.T) {
	dir := t.TempDir()
	release, err := AcquireBackfillLock(dir, "test")
	require.NoError(t, err)
	defer release()

	_, err = AcquireBackfillLock(dir, "test")
	require.Error(t, err)
}

func TestBackfillLock_ReleaseClearsFreshness(t *testing.T) {
	dir := t.TempDir()
	release, err := AcquireBackfillLock(dir, "test")
	require.NoError(t, err)
	release()

	assert.False(t, BackfillLockFresh(dir))
}

// TestBackfillLock_StaleLockIsNotFreshAndCanBeReacquired covers the
// stale-vs-fresh distinction spec §5 relies on: a lock older than the
// freshness window reads as not-fresh and does not block a new acquire — the
// crashed-backfill recovery path.
func TestBackfillLock_StaleLockIsNotFreshAndCanBeReacquired(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, backfillLockFilename)
	stale := fmt.Sprintf("pid=1 started=%s\n", time.Now().Add(-3*time.Hour).UTC().Format(time.RFC3339))
	require.NoError(t, os.WriteFile(path, []byte(stale), 0o644))

	assert.False(t, BackfillLockFresh(dir), "a lock older than the freshness window must read as stale")

	release, err := AcquireBackfillLock(dir, "test")
	require.NoError(t, err, "a stale lock must not block a new acquire")
	defer release()
	assert.True(t, BackfillLockFresh(dir))
}

// TestBackfillLock_StaleLockReclaimIsExactlyOnce covers the O_EXCL
// exclusive-create fix directly: the create itself (not a prior freshness
// check) is what decides ownership, so reclaiming a stale lock installs a
// genuinely fresh one — this process's own pid/timestamp, not the stale
// content left behind — in a single retry. A further acquire attempt right
// after, with no release in between, must see that freshly-reclaimed lock as
// held rather than reclaiming it again (the "second IsExist = held, error
// out" half of the fix).
func TestBackfillLock_StaleLockReclaimIsExactlyOnce(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, backfillLockFilename)
	stale := fmt.Sprintf("pid=999999 started=%s\n", time.Now().Add(-3*time.Hour).UTC().Format(time.RFC3339))
	require.NoError(t, os.WriteFile(path, []byte(stale), 0o644))

	release, err := AcquireBackfillLock(dir, "test")
	require.NoError(t, err, "a stale lock must be reclaimed in a single retry")

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.NotContains(t, string(data), "pid=999999",
		"the reclaimed lock must be rewritten with this process's own pid/timestamp, not the stale one left behind")
	assert.Contains(t, string(data), fmt.Sprintf("pid=%d", os.Getpid()))

	_, err = AcquireBackfillLock(dir, "test")
	require.Error(t, err, "a lock this process just reclaimed must not be reclaimable again without a release")

	release()
	assert.False(t, BackfillLockFresh(dir))
}

func TestBackfillLock_MissingLockIsNotFresh(t *testing.T) {
	dir := t.TempDir()
	assert.False(t, BackfillLockFresh(dir))
}

func TestBackfillLock_MalformedLockIsNotFresh(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, backfillLockFilename)
	require.NoError(t, os.WriteFile(path, []byte("not a lock file"), 0o644))

	assert.False(t, BackfillLockFresh(dir), "an unparseable lock must read as stale, not permanently fresh")
}

// TestBackfillLock_ErrorNamesTheCurrentOwner pins GB7's bidirectional-lock
// error message: a losing AcquireBackfillLock call must name whichever
// owner tag the CURRENT holder's lock records, not a generic message — so a
// CLI backfill hitting a daemon-held lock sees "the daemon is mining right
// now" and vice versa.
func TestBackfillLock_ErrorNamesTheCurrentOwner(t *testing.T) {
	dir := t.TempDir()
	release, err := AcquireBackfillLock(dir, "daemon")
	require.NoError(t, err)
	defer release()

	_, err = AcquireBackfillLock(dir, "CLI backfill")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "the daemon is mining right now")
}

// TestBackfillLock_HeldErrorIsErrBackfillLockHeld: a losing acquire is
// distinguishable from any other lock failure (a daemon history backfill
// retries it next cycle instead of counting it as a failed chunk).
func TestBackfillLock_HeldErrorIsErrBackfillLockHeld(t *testing.T) {
	dir := t.TempDir()
	release, err := AcquireBackfillLock(dir, "daemon")
	require.NoError(t, err)
	defer release()

	_, err = AcquireBackfillLock(dir, "CLI backfill")
	require.ErrorIs(t, err, ErrBackfillLockHeld)

	_, err = AcquireBackfillLock(filepath.Join(dir, "missing", "dir"), "daemon")
	require.Error(t, err)
	assert.NotErrorIs(t, err, ErrBackfillLockHeld)
}

// TestBackfillLock_ReleaseDoesNotRemoveAReclaimedLock pins GB7's
// ownership-checked release: if this process's own lock goes stale and gets
// reclaimed by a DIFFERENT owner before this process's deferred release
// fires, that release must not delete the new owner's fresh lock — the
// blind-Remove-deletes-new-owner hole the ownership check closes.
func TestBackfillLock_ReleaseDoesNotRemoveAReclaimedLock(t *testing.T) {
	dir := t.TempDir()
	release, err := AcquireBackfillLock(dir, "first")
	require.NoError(t, err)

	// Simulate this lock going stale and a second process reclaiming it —
	// stand in for a real second AcquireBackfillLock call by writing the
	// reclaimed contents directly.
	path := filepath.Join(dir, backfillLockFilename)
	reclaimed := fmt.Sprintf("pid=999999 started=%s owner=second\n", time.Now().UTC().Format(time.RFC3339))
	require.NoError(t, os.WriteFile(path, []byte(reclaimed), 0o644))

	release() // the FIRST caller's release, now stale relative to the file on disk

	data, err := os.ReadFile(path)
	require.NoError(t, err, "the second owner's lock must still be there")
	assert.Equal(t, reclaimed, string(data), "a release must never remove a lock it no longer owns")
}

// TestBackfillLock_HeartbeatKeepsLockFresh pins F7/D4: started= is written once
// at acquire and freshness is judged on it, so a run longer than
// backfillLockFreshWindow would read as stale and be reclaimable mid-run — two
// live miners. The heartbeat must periodically re-stamp started= so a held lock
// stays fresh for as long as its holder runs.
func TestBackfillLock_HeartbeatKeepsLockFresh(t *testing.T) {
	const interval = 5 * time.Millisecond
	restore := SetBackfillLockHeartbeatIntervalForTest(interval)
	defer restore()

	// A synctest bubble: the heartbeat's ticker runs on the bubble's clock,
	// so one interval later the re-stamp has happened, every time.
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		release, err := AcquireBackfillLock(dir, "daemon")
		require.NoError(t, err)
		defer release()

		path := filepath.Join(dir, backfillLockFilename)
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		first, ok := parseLockStarted(string(data))
		require.True(t, ok)

		time.Sleep(interval)
		synctest.Wait() // the beat has written
		data, err = os.ReadFile(path)
		require.NoError(t, err)
		restamped, ok := parseLockStarted(string(data))
		require.True(t, ok)
		assert.Equal(t, first.Add(interval), restamped, "the heartbeat must re-stamp started= while the lock is held")

		assert.True(t, BackfillLockFresh(dir), "a heartbeated lock stays fresh")
	})
}

// The other half of the restore rule (IDEA-01): when the pre-backfill Jira
// floor is LATER than what the backfill reached inside its window, the restore
// keeps the saved floor — mining a mid-history window must never pull the
// daemon's cursor back and make it re-mine [to, saved].
func TestBackfill_JiraSavedFloorLaterThanReached_SavedWins(t *testing.T) {
	d := newTestDB(t)
	seedWorkspace(t, d)

	now := time.Now()
	from := now.Add(-72 * time.Hour)
	to := now.Add(-24 * time.Hour)

	jiraAcct := seedJiraAccount(t, d)
	savedJiraFloor := db.FormatJiraTime(now.Add(-time.Hour))
	setIdeasJiraFloorRaw(t, d, jiraAcct, savedJiraFloor)
	issueUpdated := db.FormatJiraTime(from.Add(2 * time.Hour))
	seedJiraIssueIdeas(t, d, jiraAcct, "WT-1", "WT", "Add caching layer", "Open", "new",
		"We should add a caching layer.", issueUpdated)

	gen := &fakeGen{reply: func(user string) (string, error) {
		if strings.Contains(user, "WT-1") && !strings.Contains(user, "=== REGISTRY ===") {
			return `{"topics":[{"title":"t","summary":"s","ideas":[{"text":"add caching layer","author":"Ann","ref":"WT-1"}],"decisions":[]}]}`, nil
		}
		return `{"ops":[]}`, nil
	}}
	p := New(d, backfillCfg(), gen, testLogger())

	_, err := p.Backfill(context.Background(), from, to, nil)
	require.NoError(t, err)

	digests, err := d.ListStreamDigestsAfter(0, "")
	require.NoError(t, err)
	require.NotEmpty(t, digests, "the window's issue was mined")

	jiraFloor, err := d.IdeasJiraFloor(jiraAcct)
	require.NoError(t, err)
	assert.Equal(t, savedJiraFloor, jiraFloor, "a saved floor later than the reached one is what the restore keeps")
}

func TestMaxJiraFloor(t *testing.T) {
	older := db.FormatJiraTime(time.Now().Add(-2 * time.Hour))
	newer := db.FormatJiraTime(time.Now().Add(-time.Hour))
	assert.Equal(t, newer, maxJiraFloor(newer, older), "saved later than reached → saved")
	assert.Equal(t, newer, maxJiraFloor(older, newer), "reached later than saved → reached")
	assert.Equal(t, newer, maxJiraFloor(newer, newer))
	assert.Equal(t, newer, maxJiraFloor("", newer), "an uninitialized saved floor loses to a reached one")
	assert.Equal(t, older, maxJiraFloor(older, ""), "an unreached account keeps its saved floor")
	assert.Equal(t, "", maxJiraFloor("", ""))
}

// R17: with ideas.enabled=false a backfill still runs the stage-1 stream
// digests (the caller gates those on streams.enabled) but never the stage-2
// consolidator — a feature that is off spends nothing.
func TestBackfill_IdeasDisabledSkipsConsolidator(t *testing.T) {
	d := newTestDB(t)
	seedWorkspace(t, d)

	now := time.Now()
	from := now.Add(-72 * time.Hour)
	to := now.Add(-24 * time.Hour)

	gmailAcct := seedGoogleAccount(t, d, float64(now.Unix()))
	setIdeasEmailFloorRaw(t, d, gmailAcct, float64(from.Add(-time.Hour).Unix()))
	seedGmailMessageIdeas(t, d, gmailAcct, "m1", "thr-1", "a@example.com", "Ann", "Subj", "we should try X",
		from.Add(time.Hour).UTC().Format(time.RFC3339))

	stage1, stage2 := 0, 0
	gen := &fakeGen{reply: func(user string) (string, error) {
		if strings.Contains(user, "=== REGISTRY ===") {
			stage2++
			return `{"ops":[]}`, nil
		}
		stage1++
		return fmt.Sprintf(`{"topics":[{"title":"t","summary":"s","ideas":[{"text":"try X","author":"Ann","ref":"gmail:%d:thr-1"}],"decisions":[]}]}`, gmailAcct), nil
	}}
	cfg := testCfg()
	cfg.Ideas.Enabled = false
	p := New(d, cfg, gen, testLogger())

	result, err := p.Backfill(context.Background(), from, to, nil)
	require.NoError(t, err)
	assert.Positive(t, stage1, "stage 1 still digests the window")
	assert.Zero(t, stage2, "ideas off: no consolidator call")
	assert.Zero(t, result.Proposed)
}

// TestBackfill_ChatFloorRestoredAfterWindow: a backfill mines chat turns past
// the stored chat floor up to its `to` bound in memory, writes the stored floor
// only at the end as max(saved, reached), and leaves a turn after `to` for the
// ordinary run.
func TestBackfill_ChatFloorRestoredAfterWindow(t *testing.T) {
	d := newTestDB(t)
	seedWorkspace(t, d)
	now := time.Now()
	from := now.Add(-72 * time.Hour)
	to := now.Add(-3 * time.Hour)

	conv := seedChatConversation(t, d, "Rollout", "")
	inWindow := seedChatTurn(t, d, conv, "user", "inside the window", now.Add(-24*time.Hour))
	seedChatTurn(t, d, conv, "user", "after the window", now.Add(-time.Hour))

	var captured []string
	gen := &fakeGen{reply: func(user string) (string, error) {
		captured = append(captured, user)
		return `{"ops":[]}`, nil
	}}
	p := New(d, backfillCfg(), gen, testLogger())
	_, err := p.Backfill(context.Background(), from, to, nil)
	require.NoError(t, err)
	require.NotEmpty(t, captured)
	for _, u := range captured {
		assert.NotContains(t, u, "after the window")
	}
	assert.Contains(t, captured[0], "inside the window")
	floor, err := d.GetIdeasChatFloor()
	require.NoError(t, err)
	assert.Equal(t, inWindow, floor, "the reached chat floor is written once the backfill ends")

	// A stored floor above what the backfill reaches is never lowered.
	tx, err := d.Begin()
	require.NoError(t, err)
	require.NoError(t, d.SetIdeasChatFloorTx(tx, inWindow+50))
	require.NoError(t, tx.Commit())
	_, err = p.Backfill(context.Background(), from, to, nil)
	require.NoError(t, err)
	floor, err = d.GetIdeasChatFloor()
	require.NoError(t, err)
	assert.Equal(t, inWindow+50, floor)
}

// A fresh install has no workspace row: Backfill creates it before it reads
// the floors (their writer keeps its strict error, IDEA-01), and mines the
// window asked for.
func TestBackfill_FreshInstall_MakesTheRow(t *testing.T) {
	d := newTestDB(t) // deliberately NO seedWorkspace
	now := time.Now()
	from, to := now.Add(-72*time.Hour), now.Add(-24*time.Hour)
	seedDigestTopicIdeasAt(t, d, "CMID", "mid-window",
		[]digest.IdeaCandidate{{Text: "try X", By: "Ann", MessageTS: "1.1"}}, nil,
		float64(from.Add(24*time.Hour).Unix()))
	gen := &fakeGen{reply: func(string) (string, error) { return `{"ops":[]}`, nil }}

	_, err := New(d, backfillCfg(), gen, testLogger()).Backfill(context.Background(), from, to, nil)
	require.NoError(t, err)
	assert.Equal(t, 1, gen.calls)
	ws, err := d.GetWorkspace()
	require.NoError(t, err)
	assert.Empty(t, ws.ID)
}
