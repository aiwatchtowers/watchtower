package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/jira"
)

// Effect keys for the Jira writes (ask #2639, AOH Task 20): a create or a
// comment carries the pinned effect_key as its watchtower.effect property,
// and a retry or a settle finds it by that key; a transition or an
// assignment is settled by reading the issue. Settle only reads.

// effectKeyOf reads the effect_key Normalize pinned into a stored row.
func effectKeyOf(t *testing.T, d *db.DB, actionID int64) string {
	t.Helper()
	var args struct {
		EffectKey string `json:"effect_key"`
	}
	require.NoError(t, json.Unmarshal([]byte(mustRow(t, d, actionID).ArgsJSON), &args))
	require.NotEmpty(t, args.EffectKey, "Normalize pins an effect key")
	return args.EffectKey
}

// strandRow proposes args on tool and leaves the row executing, as a run
// that stopped mid-effect would.
func strandRow(t *testing.T, d *db.DB, tool *Tool, args string) (*Registry, int64) {
	t.Helper()
	reg := New(d)
	require.NoError(t, reg.Register(tool))
	rc, err := reg.Propose(context.Background(), tool.Name, json.RawMessage(args), Binding{Surface: "main"})
	require.NoError(t, err)
	_, err = d.Exec(`UPDATE agent_actions SET status = 'executing' WHERE id = ?`, rc.ActionID)
	require.NoError(t, err)
	return reg, rc.ActionID
}

// retryCall is the Call the owner's retry of row id makes.
func retryCall(t *testing.T, d *db.DB, id int64) Call {
	t.Helper()
	return Call{ActionID: id, Args: json.RawMessage(mustRow(t, d, id).ArgsJSON), Retry: true}
}

// markNotMade records on row id the error of an attempt the barrier
// refused before its effect (Task 20).
func markNotMade(t *testing.T, d *db.DB, id int64) {
	t.Helper()
	_, err := d.Exec(`UPDATE agent_actions SET error = ? WHERE id = ?`, EffectNotMadePrefix+"the lease moved", id)
	require.NoError(t, err)
}

// markNeverMade records on row id the error of a barrier that refused
// every attempt so far (Task 20): no attempt reached the effect.
func markNeverMade(t *testing.T, d *db.DB, id int64) {
	t.Helper()
	_, err := d.Exec(`UPDATE agent_actions SET error = ? WHERE id = ?`, EffectNeverMadePrefix+"the lease moved", id)
	require.NoError(t, err)
}

func settleRow(t *testing.T, reg *Registry, d *db.DB, id int64) (bool, error) {
	t.Helper()
	return reg.SettleStranded(context.Background(), *mustRow(t, d, id), noFence)
}

func newCreateJira(fake *fakeJira) *Tool {
	return NewCreateJiraIssue(func(db.JiraAccount) (JiraIssueClient, error) { return fake, nil })
}

const createFixLogin = `{"project_key":"ABC","issue_type":"Task","summary":"Fix login","reason":"r","effect_key":"forged"}`

// TestAOHEffectJiraSettlesByItsEffectKey: a stranded create_jira_issue is
// applied only when a same-summary issue carries this proposal's key; a
// same-summary issue without the key or with another is not this one; a
// lookup that cannot tell leaves the row executing. Nothing is created and
// no mirror row is written.
func TestAOHEffectJiraSettlesByItsEffectKey(t *testing.T) {
	t.Run("landed", func(t *testing.T) {
		d := openDB(t)
		seedJira(t, d)
		fake := &fakeJira{}
		reg, id := strandRow(t, d, newCreateJira(fake), createFixLogin)
		key := effectKeyOf(t, d, id)
		assert.NotEqual(t, "forged", key, "a model-supplied key is overwritten")
		fake.found = []jira.Issue{landedIssue("ABC-6", "Fix login", "Task"), landedIssue("ABC-7", "Fix login", "Task")}
		fake.props = map[string]string{"ABC-6": "another-proposal", "ABC-7": key}

		handled, err := settleRow(t, reg, d, id)
		require.NoError(t, err)
		assert.True(t, handled)
		row := mustRow(t, d, id)
		assert.Equal(t, "applied", row.Status, row.Error)
		res := resultOf(t, row)
		assert.Equal(t, "ABC-7", res["key"])
		assert.Equal(t, "https://acme.atlassian.net/browse/ABC-7", res["url"])
		assert.Equal(t, true, res["reused"])
		assert.Empty(t, fake.created, "Settle never makes the effect")
		mirrored, err := d.GetJiraIssue(1, "ABC-7")
		require.NoError(t, err)
		assert.Nil(t, mirrored, "Settle writes no mirror row; the next sync does")
	})
	t.Run("keyed candidate with another summary and type", func(t *testing.T) {
		d := openDB(t)
		seedJira(t, d)
		fake := &fakeJira{}
		reg, id := strandRow(t, d, newCreateJira(fake), createFixLogin)
		// A workflow or automation renamed and retyped the issue after it
		// landed: the key, not the summary, says it is this proposal's.
		fake.found = []jira.Issue{landedIssue("ABC-6", "Fix login", "Task"), landedIssue("ABC-7", "Login broken (triaged)", "Bug")}
		fake.props = map[string]string{"ABC-7": effectKeyOf(t, d, id)}
		handled, err := settleRow(t, reg, d, id)
		require.NoError(t, err)
		assert.True(t, handled)
		assert.Contains(t, mustRow(t, d, id).ResultJSON, `"key":"ABC-7"`)
	})
	t.Run("keyed lookup leaves the reporter out", func(t *testing.T) {
		d := openDB(t)
		seedJira(t, d)
		fake := &fakeJira{}
		reg, id := strandRow(t, d, newCreateJira(fake), createFixLogin)
		// A Jira automation set another reporter: the search must not
		// filter it away, the property decides.
		fake.found = []jira.Issue{landedIssue("ABC-7", "Fix login", "Task")}
		fake.props = map[string]string{"ABC-7": effectKeyOf(t, d, id)}
		handled, err := settleRow(t, reg, d, id)
		require.NoError(t, err)
		assert.True(t, handled)
		require.Len(t, fake.searched, 1)
		assert.NotContains(t, fake.searched[0], "reporter")
		assert.Contains(t, fake.searched[0], `project = "ABC" AND created >= -`)
	})
	t.Run("project no longer synced", func(t *testing.T) {
		d := openDB(t)
		seedJira(t, d)
		fake := &fakeJira{}
		reg, id := strandRow(t, d, newCreateJira(fake), createFixLogin)
		// The owner deselected the board since: the read-only lookup still
		// runs against the pinned account.
		_, err := d.Exec(`DELETE FROM jira_sync_state`)
		require.NoError(t, err)
		fake.found = []jira.Issue{landedIssue("ABC-7", "Fix login", "Task")}
		fake.props = map[string]string{"ABC-7": effectKeyOf(t, d, id)}
		handled, err := settleRow(t, reg, d, id)
		require.NoError(t, err)
		assert.True(t, handled)
		assert.Equal(t, "applied", mustRow(t, d, id).Status)
	})
	t.Run("same summary without the key", func(t *testing.T) {
		d := openDB(t)
		seedJira(t, d)
		fake := &fakeJira{found: []jira.Issue{landedIssue("ABC-6", "Fix login", "Task"), landedIssue("ABC-8", "Fix login", "Task")}}
		fake.props = map[string]string{"ABC-6": "another-proposal"}
		reg, id := strandRow(t, d, newCreateJira(fake), createFixLogin)
		handled, err := settleRow(t, reg, d, id)
		require.ErrorIs(t, err, ErrNoTrace)
		assert.False(t, handled)
		assert.Equal(t, "executing", mustRow(t, d, id).Status)
		assert.Len(t, fake.keyedTokens, 1, "one keyed search, no per-issue reads")
	})
	t.Run("cannot tell", func(t *testing.T) {
		d := openDB(t)
		seedJira(t, d)
		fake := &fakeJira{found: []jira.Issue{landedIssue("ABC-7", "Fix login", "Task")}, searchErr: errors.New("503")}
		reg, id := strandRow(t, d, newCreateJira(fake), createFixLogin)
		handled, err := settleRow(t, reg, d, id)
		require.ErrorContains(t, err, "503")
		assert.False(t, handled)
		assert.Equal(t, "executing", mustRow(t, d, id).Status)

		fake.searchErr, fake.found, fake.morePages = nil, nil, true
		_, err = settleRow(t, reg, d, id)
		require.ErrorContains(t, err, "cannot tell")
		assert.Empty(t, fake.created)
	})
}

// The key travels in the create request; a legacy row without it settles
// not landed without a lookup.
func TestCreateJiraIssue_SendsTheEffectKeyAndLegacyRowSettlesNotLanded(t *testing.T) {
	d := openDB(t)
	a1 := seedJira(t, d)
	fake := &fakeJira{key: "ABC-9"}
	tool := newCreateJira(fake)
	pinned := normalized(t, tool, d, json.RawMessage(createFixLogin))
	var args map[string]any
	require.NoError(t, json.Unmarshal(pinned, &args))
	_, err := tool.Execute(context.Background(), d, Call{Args: pinned})
	require.NoError(t, err)
	require.Len(t, fake.created, 1)
	assert.Equal(t, args["effect_key"], fake.created[0].EffectKey)
	assert.Regexp(t, `^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`, fake.created[0].EffectKey)

	legacy := json.RawMessage(`{"account_id":` + jsonInt(a1) + `,"project_key":"ABC","issue_type":"Task","summary":"Fix login","reason":"r"}`)
	fake.found = []jira.Issue{landedIssue("ABC-7", "Fix login", "Task")}
	_, landed, err := tool.Settle(context.Background(), d, Call{ActionID: 1, Args: legacy, Retry: true})
	require.NoError(t, err)
	assert.False(t, landed, "a summary match alone is no proof")
	assert.Empty(t, fake.searched)
}

// A row from before the key keeps the old lookup: the owner's own issues
// (reporter = currentUser()) with the same summary and type.
func TestCreateJiraIssue_LegacyRowRetryKeepsTheReporterAndSummaryMatch(t *testing.T) {
	d := openDB(t)
	a1 := seedJira(t, d)
	fake := &fakeJira{key: "ABC-9"}
	tool := newCreateJira(fake)
	_, id := strandRow(t, d, tool, createFixLogin)
	legacy := `{"account_id":` + jsonInt(a1) + `,"project_key":"ABC","issue_type":"Task","summary":"Fix login","reason":"r"}`
	_, err := d.Exec(`UPDATE agent_actions SET args_json = ? WHERE id = ?`, legacy, id)
	require.NoError(t, err)
	fake.found = []jira.Issue{landedIssue("ABC-7", "Fix login", "Task")}

	out, err := tool.Execute(context.Background(), d, retryCall(t, d, id))
	require.NoError(t, err)
	assert.Equal(t, "ABC-7", out.(map[string]any)["key"])
	assert.Empty(t, fake.created)
	assert.Empty(t, fake.keyedTokens, "no key, no keyed search")
	require.Len(t, fake.searched, 1)
	assert.Contains(t, fake.searched[0], `project = "ABC" AND reporter = currentUser() AND created >= -`)
}

// A retry of a keyed row whose same-summary issue lacks the key creates the
// issue (it is someone else's), carrying the key again.
func TestCreateJiraIssue_RetryIgnoresASameSummaryIssueWithoutTheKey(t *testing.T) {
	d := openDB(t)
	seedJira(t, d)
	fake := &fakeJira{key: "ABC-9"}
	reg, id := proposeFailedCreate(t, d, fake)
	fake.found = []jira.Issue{landedIssue("ABC-7", "Fix login", "Task")}

	row, err := reg.Apply(context.Background(), id)
	require.NoError(t, err)
	require.Equal(t, "applied", row.Status, row.Error)
	require.Len(t, fake.created, 2)
	assert.Contains(t, row.ResultJSON, `"key":"ABC-9"`)
	assert.Equal(t, fake.created[0].EffectKey, fake.created[1].EffectKey, "one key per proposal")
	assert.Len(t, fake.keyedTokens, 1)
}

// ---- add_jira_comment --------------------------------------------------------

// jiraComment is a listed comment created at the given time.
func jiraComment(id string, created time.Time) jira.IssueComment {
	return jira.IssueComment{ID: id, Created: created.UTC().Format("2006-01-02T15:04:05.000-0700")}
}

func strandComment(t *testing.T, fake *fakeJiraWriter) (*db.DB, *Registry, int64, string) {
	t.Helper()
	d := openDB(t)
	seedIssueRow(t, d, seedJira(t, d), "ABC-7")
	reg, id := strandRow(t, d, NewAddJiraComment(writeFactory(fake)), `{"key":"ABC-7","body":"Ship it.","reason":"r","effect_key":"forged"}`)
	key := effectKeyOf(t, d, id)
	require.NotEqual(t, "forged", key)
	return d, reg, id, key
}

func TestAOHEffectJiraCommentSettlesByItsEffectKey(t *testing.T) {
	now := time.Now()
	t.Run("landed", func(t *testing.T) {
		fake := &fakeJiraWriter{}
		d, reg, id, key := strandComment(t, fake)
		fake.listed = []jira.IssueComment{jiraComment("10050", now), jiraComment("10049", now)}
		fake.commentProps = map[string]string{"10050": "another-proposal", "10049": key}
		handled, err := settleRow(t, reg, d, id)
		require.NoError(t, err)
		assert.True(t, handled)
		row := mustRow(t, d, id)
		require.Equal(t, "applied", row.Status, row.Error)
		res := resultOf(t, row)
		assert.Equal(t, "https://acme.atlassian.net/browse/ABC-7?focusedCommentId=10049", res["url"])
		assert.Equal(t, "Comment on ABC-7", res["label"])
		assert.Equal(t, true, res["reused"])
		assert.Empty(t, fake.comments, "Settle never posts")
		mirrored, err := d.GetJiraIssue(1, "ABC-7")
		require.NoError(t, err)
		assert.Empty(t, mirrored.SyncedAt, "Settle refreshes no mirror")
	})
	t.Run("same body without the key", func(t *testing.T) {
		fake := &fakeJiraWriter{}
		d, reg, id, _ := strandComment(t, fake)
		fake.listed = []jira.IssueComment{jiraComment("10050", now)}
		handled, err := settleRow(t, reg, d, id)
		require.ErrorIs(t, err, ErrNoTrace)
		assert.False(t, handled)
		assert.Equal(t, "executing", mustRow(t, d, id).Status)
	})
	t.Run("stops at comments older than the proposal", func(t *testing.T) {
		fake := &fakeJiraWriter{moreComments: true}
		d, reg, id, key := strandComment(t, fake)
		// The older comment carries the key (a copy): it predates the
		// proposal, so it is not read, and "more" pages do not matter.
		fake.listed = []jira.IssueComment{jiraComment("10050", now), jiraComment("9000", now.Add(-2*time.Hour))}
		fake.commentProps = map[string]string{"9000": key}
		handled, err := settleRow(t, reg, d, id)
		require.ErrorIs(t, err, ErrNoTrace)
		assert.False(t, handled)
		assert.Equal(t, []string{"10050"}, fake.propsRead)
	})
	t.Run("match on the second page", func(t *testing.T) {
		fake := &fakeJiraWriter{}
		d, reg, id, key := strandComment(t, fake)
		fake.listed = recentComments(now, landedCommentPage+1)
		fake.commentProps = map[string]string{fake.listed[landedCommentPage].ID: key}
		handled, err := settleRow(t, reg, d, id)
		require.NoError(t, err)
		assert.True(t, handled)
		// Each next page starts on the last comment seen, to check the
		// list did not move between pages.
		assert.Equal(t, []int{0, landedCommentPage - 1}, fake.pagesFrom)
	})
	t.Run("a comment deleted between pages cannot tell", func(t *testing.T) {
		fake := &fakeJiraWriter{}
		d, reg, id, key := strandComment(t, fake)
		fake.listed = recentComments(now, landedCommentPage+10)
		fake.commentProps = map[string]string{fake.listed[landedCommentPage].ID: key}
		// A comment of the page just read is deleted: the keyed one shifts
		// to the offset already read, and a plain next page would skip it.
		fake.afterList = func() {
			if fake.listCalls == 1 {
				fake.listed = slices.Delete(slices.Clone(fake.listed), 10, 11)
			}
		}
		_, err := settleRow(t, reg, d, id)
		require.ErrorContains(t, err, "cannot tell")
		assert.Equal(t, "executing", mustRow(t, d, id).Status)
	})
	t.Run("the skew reaches two minutes back", func(t *testing.T) {
		fake := &fakeJiraWriter{}
		d, reg, id, key := strandComment(t, fake)
		proposed, err := time.Parse(time.RFC3339, mustRow(t, d, id).CreatedAt)
		require.NoError(t, err)
		// 90 s before the proposal is still read; 3 min before stops the scan.
		fake.listed = []jira.IssueComment{jiraComment("10050", proposed.Add(-90*time.Second)), jiraComment("9000", proposed.Add(-3*time.Minute))}
		fake.commentProps = map[string]string{"9000": key}
		handled, err := settleRow(t, reg, d, id)
		require.ErrorIs(t, err, ErrNoTrace)
		assert.False(t, handled)
		assert.Equal(t, []string{"10050"}, fake.propsRead)

		fake.commentProps, fake.propsRead = map[string]string{"10050": key}, nil
		handled, err = settleRow(t, reg, d, id)
		require.NoError(t, err)
		assert.True(t, handled)
	})
	t.Run("short pages advance by what came back", func(t *testing.T) {
		fake := &fakeJiraWriter{shortPage: 20}
		d, reg, id, key := strandComment(t, fake)
		fake.listed = recentComments(now, 70)
		fake.commentProps = map[string]string{fake.listed[45].ID: key}
		handled, err := settleRow(t, reg, d, id)
		require.NoError(t, err)
		assert.True(t, handled, "the key on the third short page is found")
		assert.Equal(t, []int{0, 19, 38}, fake.pagesFrom, "each page overlaps the last one by a comment")
	})
	// A Jira whose listing carries no total says "more" on every page that is
	// not empty: the end is the page that holds only the overlap.
	t.Run("no total: the overlap-only page ends the list", func(t *testing.T) {
		for _, n := range []int{landedCommentPage, landedCommentPage + 5} {
			fake := &fakeJiraWriter{noTotal: true}
			d, reg, id, _ := strandComment(t, fake)
			fake.listed = recentComments(now, n)
			handled, err := settleRow(t, reg, d, id)
			require.ErrorIs(t, err, ErrNoTrace, "%d comments, none keyed: not landed", n)
			assert.False(t, handled)
			assert.Len(t, fake.propsRead, n, "every comment read once")
		}
	})
	t.Run("no total: the key on a later page is found", func(t *testing.T) {
		fake := &fakeJiraWriter{noTotal: true, shortPage: 20}
		d, reg, id, key := strandComment(t, fake)
		fake.listed = recentComments(now, 45)
		fake.commentProps = map[string]string{fake.listed[44].ID: key}
		handled, err := settleRow(t, reg, d, id)
		require.NoError(t, err)
		assert.True(t, handled)
		assert.Equal(t, []int{0, 19, 38}, fake.pagesFrom)
	})
	t.Run("an empty page that says more cannot tell", func(t *testing.T) {
		fake := &fakeJiraWriter{moreComments: true}
		d, reg, id, _ := strandComment(t, fake)
		_, err := settleRow(t, reg, d, id)
		require.ErrorContains(t, err, "cannot tell")
		assert.Equal(t, "executing", mustRow(t, d, id).Status)
	})
	t.Run("cannot tell past the page cap", func(t *testing.T) {
		fake := &fakeJiraWriter{}
		d, reg, id, _ := strandComment(t, fake)
		fake.listed = recentComments(now, landedCommentPage*landedCommentMaxPages+1)
		_, err := settleRow(t, reg, d, id)
		require.ErrorContains(t, err, "cannot tell")
		assert.Len(t, fake.pagesFrom, landedCommentMaxPages, "bounded")
		fake.lookupErr = errors.New("503")
		_, err = settleRow(t, reg, d, id)
		require.ErrorContains(t, err, "503")
		assert.Equal(t, "executing", mustRow(t, d, id).Status)
		assert.Empty(t, fake.comments)
	})
}

// recentComments is n comments created at now, newest first, none keyed.
func recentComments(now time.Time, n int) []jira.IssueComment {
	out := make([]jira.IssueComment, n)
	for i := range out {
		out[i] = jiraComment(fmt.Sprintf("2%04d", n-i), now)
	}
	return out
}

func TestAddJiraComment_SendsTheKeyAndRetryFindsThePostedComment(t *testing.T) {
	d := openDB(t)
	seedIssueRow(t, d, seedJira(t, d), "ABC-7")
	fake := &fakeJiraWriter{}
	reg := New(d)
	require.NoError(t, reg.Register(NewAddJiraComment(writeFactory(fake))))
	rc, err := reg.Propose(context.Background(), "add_jira_comment", json.RawMessage(`{"key":"ABC-7","body":"hi","reason":"r"}`), Binding{Surface: "main"})
	require.NoError(t, err)
	key := effectKeyOf(t, d, rc.ActionID)
	approve(t, d, rc.ActionID)
	fake.writeErr = errors.New("context deadline exceeded")
	row, err := reg.Apply(context.Background(), rc.ActionID)
	require.NoError(t, err)
	require.Equal(t, "failed", row.Status)
	assert.Equal(t, []string{key}, fake.effectKeys, "the comment carries the key")
	assert.Zero(t, fake.listCalls, "a first attempt makes no lookup")

	// The failed attempt landed after all: the retry reports it.
	fake.writeErr = nil
	fake.listed = []jira.IssueComment{jiraComment("10077", time.Now())}
	fake.commentProps = map[string]string{"10077": key}
	row, err = reg.Apply(context.Background(), rc.ActionID)
	require.NoError(t, err)
	require.Equal(t, "applied", row.Status, row.Error)
	assert.Len(t, fake.comments, 1, "never posted twice")
	res := resultOf(t, row)
	assert.Equal(t, true, res["reused"])
	assert.Equal(t, "https://acme.atlassian.net/browse/ABC-7?focusedCommentId=10077", res["url"])
}

func TestAddJiraComment_RetryPostsWhenNothingLandedAndNeverWhenItCannotTell(t *testing.T) {
	d := openDB(t)
	seedIssueRow(t, d, seedJira(t, d), "ABC-7")
	fake := &fakeJiraWriter{}
	tool := NewAddJiraComment(writeFactory(fake))
	pinned := normalized(t, tool, d, json.RawMessage(`{"key":"ABC-7","body":"hi","reason":"r"}`))
	reg := New(d)
	require.NoError(t, reg.Register(tool))
	rc, err := reg.Propose(context.Background(), "add_jira_comment", pinned, Binding{Surface: "main"})
	require.NoError(t, err)
	call := Call{ActionID: rc.ActionID, Args: json.RawMessage(mustRow(t, d, rc.ActionID).ArgsJSON), Retry: true}

	fake.lookupErr = errors.New("503")
	_, err = tool.Execute(context.Background(), d, call)
	require.ErrorContains(t, err, "503")
	assert.Empty(t, fake.comments)

	fake.lookupErr = nil
	fake.listed = recentComments(time.Now(), landedCommentPage*landedCommentMaxPages+1)
	_, err = tool.Execute(context.Background(), d, call)
	require.ErrorContains(t, err, "cannot tell")
	assert.Empty(t, fake.comments)

	fake.listed = recentComments(time.Now(), 3)
	out, err := tool.Execute(context.Background(), d, call)
	require.NoError(t, err)
	assert.Len(t, fake.comments, 1)
	assert.NotContains(t, out.(map[string]any), "reused")
}

func TestAddJiraComment_LegacyRowRetryPostsAndSettleIsNotLanded(t *testing.T) {
	d := openDB(t)
	a1 := seedJira(t, d)
	seedIssueRow(t, d, a1, "ABC-7")
	fake := &fakeJiraWriter{}
	tool := NewAddJiraComment(writeFactory(fake))
	legacy := json.RawMessage(`{"account_id":` + jsonInt(a1) + `,"key":"ABC-7","body":"hi","reason":"r"}`)

	_, landed, err := tool.Settle(context.Background(), d, Call{ActionID: 1, Args: legacy, Retry: true})
	require.NoError(t, err)
	assert.False(t, landed)
	assert.Zero(t, fake.listCalls)

	_, id := strandRow(t, d, tool, `{"key":"ABC-7","body":"hi","reason":"r"}`)
	_, err = d.Exec(`UPDATE agent_actions SET args_json = ? WHERE id = ?`, string(legacy), id)
	require.NoError(t, err)
	_, err = tool.Execute(context.Background(), d, retryCall(t, d, id))
	require.NoError(t, err)
	assert.Zero(t, fake.listCalls, "no key to look for: posts as before")
	assert.Equal(t, []string{""}, fake.effectKeys)
}

// The row's last error says only the last attempt: attempt 1 may have
// landed and timed out, attempt 2 been refused "not made: ". A keyed retry
// therefore always looks its key up first, finds attempt 1's effect and
// never makes a second one.
func TestJiraRetryAfterNotMadeStillFindsAnEarlierLanding(t *testing.T) {
	t.Run("add_jira_comment", func(t *testing.T) {
		fake := &fakeJiraWriter{}
		d, _, id, key := strandComment(t, fake)
		markNotMade(t, d, id)
		fake.listed = []jira.IssueComment{jiraComment("10077", time.Now())}
		fake.commentProps = map[string]string{"10077": key}
		out, err := NewAddJiraComment(writeFactory(fake)).Execute(context.Background(), d, retryCall(t, d, id))
		require.NoError(t, err)
		assert.Equal(t, true, out.(map[string]any)["reused"])
		assert.Empty(t, fake.comments, "never posted twice")
		assert.Empty(t, fake.effectKeys)
	})
	t.Run("create_jira_issue", func(t *testing.T) {
		d := openDB(t)
		seedJira(t, d)
		fake := &fakeJira{key: "ABC-9"}
		tool := newCreateJira(fake)
		_, id := strandRow(t, d, tool, createFixLogin)
		markNotMade(t, d, id)
		fake.found = []jira.Issue{landedIssue("ABC-7", "Fix login", "Task")}
		fake.props = map[string]string{"ABC-7": effectKeyOf(t, d, id)}
		out, err := tool.Execute(context.Background(), d, retryCall(t, d, id))
		require.NoError(t, err)
		assert.Equal(t, "ABC-7", out.(map[string]any)["key"])
		assert.Equal(t, true, out.(map[string]any)["reused"])
		assert.Empty(t, fake.created, "never created twice")
	})
}

// A keyed retry of a row no attempt ever reached (EffectNeverMadePrefix)
// makes the effect without a lookup: there is nothing of its own to find,
// and a same-key effect cannot exist.
func TestJiraRetryAfterNeverMadeSkipsTheLookup(t *testing.T) {
	t.Run("add_jira_comment", func(t *testing.T) {
		fake := &fakeJiraWriter{}
		d, _, id, key := strandComment(t, fake)
		markNeverMade(t, d, id)
		fake.listed = []jira.IssueComment{jiraComment("10077", time.Now())}
		fake.commentProps = map[string]string{"10077": key}
		out, err := NewAddJiraComment(writeFactory(fake)).Execute(context.Background(), d, retryCall(t, d, id))
		require.NoError(t, err)
		assert.Nil(t, out.(map[string]any)["reused"])
		assert.Zero(t, fake.listCalls, "no lookup")
		assert.Equal(t, []string{key}, fake.effectKeys, "posted with its key")
	})
	t.Run("create_jira_issue", func(t *testing.T) {
		d := openDB(t)
		seedJira(t, d)
		fake := &fakeJira{key: "ABC-9"}
		tool := newCreateJira(fake)
		_, id := strandRow(t, d, tool, createFixLogin)
		markNeverMade(t, d, id)
		out, err := tool.Execute(context.Background(), d, retryCall(t, d, id))
		require.NoError(t, err)
		assert.Equal(t, "ABC-9", out.(map[string]any)["key"])
		assert.Empty(t, fake.searched, "no lookup")
		assert.Len(t, fake.created, 1)
	})
}

// ---- transition / assign -----------------------------------------------------

// Execute sends the pinned transition into the pinned destination,
// whatever it is called at apply time: a workflow edit that sends the
// approved transition elsewhere is refused before anything is sent, and so
// is another transition that reaches the pinned status (not the approved
// one); the approved transition renamed is still sent.
func TestTransitionJiraIssue_ExecuteUsesThePinnedDestination(t *testing.T) {
	d := openDB(t)
	seedIssueRow(t, d, seedJira(t, d), "ABC-7")
	fake := &fakeJiraWriter{transitions: settleTransitions()}
	tool := NewTransitionJiraIssue(writeFactory(fake))
	args := normalized(t, tool, d, json.RawMessage(`{"key":"ABC-7","status":"Review","reason":"r"}`))
	require.Equal(t, "3", linearNormalizedArgs(t, args)["target_status_id"])

	fake.transitions = []jira.Transition{
		{ID: "21", Name: "Review", To: jira.Status{ID: "10100", Name: "Review"}},
	}
	_, err := tool.Execute(context.Background(), d, Call{Args: args})
	require.ErrorContains(t, err, "changed since the approval")
	var verr *ValidationError
	assert.ErrorAs(t, err, &verr)
	assert.Empty(t, fake.moved, "refused before sending")

	fake.transitions = append(fake.transitions, jira.Transition{ID: "77", Name: "Restart", To: jira.Status{ID: "3", Name: "In Progress"}})
	_, err = tool.Execute(context.Background(), d, Call{Args: args})
	require.ErrorAs(t, err, &verr, "another transition into the status is not the approved one")
	assert.Empty(t, fake.moved)

	fake.transitions = []jira.Transition{{ID: "21", Name: "Start review", To: jira.Status{ID: "3", Name: "In Progress"}}}
	out, err := tool.Execute(context.Background(), d, Call{Args: args})
	require.NoError(t, err)
	assert.Equal(t, []string{"21"}, fake.moved)
	assert.Equal(t, "ABC-7 → In Progress", out.(map[string]any)["label"])
}

// Two transitions may lead to the pinned status (Approve and Reject → Done)
// with different post-functions: Execute sends the approved one while it is
// reachable and still leads there, and refuses otherwise, whatever else
// leads into the status.
func TestTransitionJiraIssue_ExecuteUsesThePinnedTransition(t *testing.T) {
	d := openDB(t)
	seedIssueRow(t, d, seedJira(t, d), "ABC-7")
	done := jira.Status{ID: "10001", Name: "Done"}
	approve := jira.Transition{ID: "41", Name: "Approve", To: done}
	reject := jira.Transition{ID: "51", Name: "Reject", To: done}
	fake := &fakeJiraWriter{transitions: []jira.Transition{approve, reject}}
	tool := NewTransitionJiraIssue(writeFactory(fake))
	args := normalized(t, tool, d, json.RawMessage(`{"key":"ABC-7","status":"Approve","reason":"r","target_transition_id":"51"}`))
	pins := linearNormalizedArgs(t, args)
	assert.Equal(t, "10001", pins["target_status_id"])
	assert.Equal(t, "41", pins["target_transition_id"], "the matched transition's id, whatever the model sent")

	fake.transitions = []jira.Transition{reject, approve}
	_, err := tool.Execute(context.Background(), d, Call{Args: args})
	require.NoError(t, err)
	assert.Equal(t, []string{"41"}, fake.moved, "the approved transition, not the first into Done")

	// The approved one now leads elsewhere, though others reach Done:
	// another transition is not what the owner approved (other
	// post-functions), so it is refused.
	fake.moved = nil
	fake.transitions = []jira.Transition{
		{ID: "41", Name: "Approve", To: jira.Status{ID: "3", Name: "In Progress"}},
		reject,
	}
	_, err = tool.Execute(context.Background(), d, Call{Args: args})
	var verr *ValidationError
	require.ErrorAs(t, err, &verr)
	assert.Contains(t, err.Error(), "propose again")
	assert.Empty(t, fake.moved, "refused before sending")

	// The approved one is gone, one other leads there: refused too.
	fake.transitions = []jira.Transition{reject}
	_, err = tool.Execute(context.Background(), d, Call{Args: args})
	require.ErrorAs(t, err, &verr)
	assert.Empty(t, fake.moved)
}

// Normalize pins the site it resolved together with the transition ids.
func TestTransitionJiraIssue_NormalizePinsTheSite(t *testing.T) {
	d := openDB(t)
	acct := seedJira(t, d)
	seedIssueRow(t, d, acct, "ABC-7")
	fake := &fakeJiraWriter{transitions: settleTransitions(), status: "To Do", statusID: "1"}
	tool := NewTransitionJiraIssue(writeFactory(fake))
	pins := linearNormalizedArgs(t, normalized(t, tool, d, json.RawMessage(`{"key":"ABC-7","status":"Done","reason":"r"}`)))
	assert.EqualValues(t, acct, pins["account_id"])
	assert.Equal(t, "ABC-7", pins["key"])
	assert.Equal(t, "10001", pins["target_status_id"])
	assert.Equal(t, "31", pins["target_transition_id"])
	assert.Equal(t, "1", pins["source_status_id"], "the issue's status when proposed")
}

// An issue already in the target status when proposed (a self-transition,
// or nobody needed to move it): its status proves nothing. Settle cannot
// tell, a retry that may follow a landed attempt fails closed, and a row no
// attempt reached still sends.
func TestTransitionJiraIssue_TargetAtProposalProvesNothing(t *testing.T) {
	d := openDB(t)
	seedIssueRow(t, d, seedJira(t, d), "ABC-7")
	fake := &fakeJiraWriter{transitions: settleTransitions(), status: "Done", statusID: "10001"}
	tool := NewTransitionJiraIssue(writeFactory(fake))
	_, id := strandRow(t, d, tool, `{"key":"ABC-7","status":"Done","reason":"r"}`)
	call := retryCall(t, d, id)
	assert.Equal(t, "10001", linearNormalizedArgs(t, call.Args)["source_status_id"])

	_, landed, err := tool.Settle(context.Background(), d, call)
	require.ErrorContains(t, err, "cannot tell")
	assert.False(t, landed)

	_, err = tool.Execute(context.Background(), d, call)
	require.ErrorContains(t, err, "cannot tell")
	assert.Empty(t, fake.moved, "never re-sent blindly")

	markNeverMade(t, d, id)
	out, err := tool.Execute(context.Background(), d, call)
	require.NoError(t, err)
	assert.Nil(t, out.(map[string]any)["reused"])
	assert.Equal(t, []string{"31"}, fake.moved, "never attempted: sent")
}

// A retry after an attempt that landed but lost its answer reads the issue
// first: already in the pinned status, it is reported reused and no
// transition is sent again.
func TestTransitionJiraIssue_RetryReadsTheIssueFirst(t *testing.T) {
	d := openDB(t)
	seedIssueRow(t, d, seedJira(t, d), "ABC-7")
	fake := &fakeJiraWriter{transitions: settleTransitions()}
	tool := NewTransitionJiraIssue(writeFactory(fake))
	_, id := strandRow(t, d, tool, `{"key":"ABC-7","status":"Done","reason":"r"}`)
	call := retryCall(t, d, id)

	fake.status, fake.statusID = "Done", "10001"
	out, err := tool.Execute(context.Background(), d, call)
	require.NoError(t, err)
	res := out.(map[string]any)
	assert.Equal(t, true, res["reused"])
	assert.Equal(t, "ABC-7 → Done", res["label"])
	assert.Empty(t, fake.moved, "never sent twice")

	fake.status, fake.statusID = "To Do", "1"
	out, err = tool.Execute(context.Background(), d, call)
	require.NoError(t, err)
	assert.Nil(t, out.(map[string]any)["reused"])
	assert.Equal(t, []string{"31"}, fake.moved, "not there yet: the transition is sent")

	fake.moved, fake.getErr = nil, errors.New("503")
	_, err = tool.Execute(context.Background(), d, call)
	require.ErrorContains(t, err, "503")
	assert.Empty(t, fake.moved, "a failed read sends nothing")

	// No attempt ever got past the barrier: the issue sitting at the target
	// is not this row's doing (a self-transition still has to run).
	fake.getErr = nil
	fake.status, fake.statusID = "Done", "10001"
	markNeverMade(t, d, id)
	out, err = tool.Execute(context.Background(), d, call)
	require.NoError(t, err)
	assert.Nil(t, out.(map[string]any)["reused"])
	assert.Equal(t, []string{"31"}, fake.moved, "never attempted: sent without the read")
}

// settleTransitions: a transition named "Review" that leads to "In
// Progress" (the issue may already sit in a "Review" status no transition
// leads to), and one to "Done".
func settleTransitions() []jira.Transition {
	return []jira.Transition{
		{ID: "21", Name: "Review", To: jira.Status{ID: "3", Name: "In Progress", StatusCategory: jira.StatusCategory{Key: "indeterminate"}}},
		{ID: "31", Name: "Close", To: jira.Status{ID: "10001", Name: "Done", StatusCategory: jira.StatusCategory{Key: "done"}}},
	}
}

func TestTransitionAndAssignJiraIssue_SettleReadsTheIssue(t *testing.T) {
	d := openDB(t)
	seedIssueRow(t, d, seedJira(t, d), "ABC-7")
	fake := &fakeJiraWriter{transitions: settleTransitions(), users: []jira.User{
		{AccountID: "acc-ann", DisplayName: "Ann", EmailAddress: "ann@example.com", Active: true},
	}}
	transition := NewTransitionJiraIssue(writeFactory(fake))
	assign := NewAssignJiraIssue(writeFactory(fake))
	tArgs := normalized(t, transition, d, json.RawMessage(`{"key":"ABC-7","status":"done","reason":"r","target_status_id":"forged"}`))
	assert.Equal(t, "10001", linearNormalizedArgs(t, tArgs)["target_status_id"], "the destination's id, whatever the model sent")
	aArgs := normalized(t, assign, d, json.RawMessage(`{"key":"ABC-7","assignee":"ann@example.com","reason":"r"}`))
	settle := func(tool *Tool, args json.RawMessage) (any, bool, error) {
		return tool.Settle(context.Background(), d, Call{ActionID: 1, Args: args, Retry: true})
	}

	fake.status, fake.statusID, fake.assigneeID = "To Do", "1", "acc-bob"
	_, landed, err := settle(transition, tArgs)
	require.NoError(t, err)
	assert.False(t, landed)
	_, landed, err = settle(assign, aArgs)
	require.NoError(t, err)
	assert.False(t, landed)

	fake.status, fake.statusID, fake.assigneeID = "Done", "10001", "acc-ann"
	out, landed, err := settle(transition, tArgs)
	require.NoError(t, err)
	require.True(t, landed, "the issue is in the pinned destination")
	assert.Equal(t, "https://acme.atlassian.net/browse/ABC-7", out.(map[string]any)["url"])
	assert.Equal(t, "ABC-7 → Done", out.(map[string]any)["label"])
	assert.Equal(t, true, out.(map[string]any)["reused"])
	out, landed, err = settle(assign, aArgs)
	require.NoError(t, err)
	require.True(t, landed)
	assert.Equal(t, "ABC-7 → Ann", out.(map[string]any)["label"])

	fake.getErr = errors.New("503")
	_, _, err = settle(transition, tArgs)
	require.ErrorContains(t, err, "503")
	assert.Empty(t, fake.moved, "Settle never makes the effect")
	assert.Empty(t, fake.assigned)
}

// A status given as a transition's name ("Review", which leads to "In
// Progress") is pinned by the destination, so an issue already sitting in
// the "Review" status does not read as landed; one in "In Progress" does.
// A row from before the pin settles not landed.
func TestTransitionJiraIssue_SettleComparesThePinnedDestination(t *testing.T) {
	d := openDB(t)
	a1 := seedJira(t, d)
	seedIssueRow(t, d, a1, "ABC-7")
	fake := &fakeJiraWriter{transitions: settleTransitions()}
	tool := NewTransitionJiraIssue(writeFactory(fake))
	args := normalized(t, tool, d, json.RawMessage(`{"key":"ABC-7","status":"Review","reason":"r"}`))
	assert.Equal(t, "3", linearNormalizedArgs(t, args)["target_status_id"])
	settle := func(args json.RawMessage) bool {
		t.Helper()
		_, landed, err := tool.Settle(context.Background(), d, Call{ActionID: 1, Args: args, Retry: true})
		require.NoError(t, err)
		return landed
	}

	fake.status, fake.statusID = "Review", "10100"
	assert.False(t, settle(args), "a status named like the transition is not its destination")
	fake.status, fake.statusID = "In Progress", "3"
	assert.True(t, settle(args))

	legacy := json.RawMessage(`{"account_id":` + jsonInt(a1) + `,"key":"ABC-7","status":"Review","reason":"r"}`)
	assert.False(t, settle(legacy), "no pin: not landed")
	assert.Empty(t, fake.moved)
}

func TestUpdateJiraIssue_HasNoSettle(t *testing.T) {
	assert.Nil(t, NewUpdateJiraIssue(writeFactory(&fakeJiraWriter{})).Settle,
		"an update has no effect key: a stranded one ends outcome_unknown")
}
