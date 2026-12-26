package tools

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/linear"
)

// Effect keys for the Linear writes (ask #2639, AOH Task 20): a stranded
// create or comment is settled by looking its client-chosen id up, a
// transition or an assignment by reading the issue. Settle only reads.

func linearSettle(t *testing.T, tool *Tool, d *db.DB, args json.RawMessage) (any, bool, error) {
	t.Helper()
	require.NotNil(t, tool.Settle, "%s has no Settle", tool.Name)
	return tool.Settle(context.Background(), d, Call{ActionID: 1, Args: args, Retry: true})
}

func TestCreateLinearIssue_SettleFindsTheIssueByItsUUID(t *testing.T) {
	d := openDB(t)
	seedLinearWorkspace(t, d)
	fake := &fakeLinearWriter{}
	tool := NewCreateLinearIssue(linearWriteFactory(fake))
	pinned := normalized(t, tool, d, json.RawMessage(`{"team":"ENG","title":"x","reason":"r"}`))
	id := linearNormalizedArgs(t, pinned)["issue_uuid"].(string)

	// Not there: not landed, nothing created.
	_, landed, err := linearSettle(t, tool, d, pinned)
	require.NoError(t, err)
	assert.False(t, landed)

	// Another issue's id does not count.
	fake.landed = map[string]linear.IssueRef{"other": {ID: "other", Identifier: "ENG-41"}}
	_, landed, err = linearSettle(t, tool, d, pinned)
	require.NoError(t, err)
	assert.False(t, landed)

	fake.landed[id] = linear.IssueRef{ID: id, Identifier: "ENG-42", URL: "https://linear.app/acme/issue/ENG-42"}
	out, landed, err := linearSettle(t, tool, d, pinned)
	require.NoError(t, err)
	require.True(t, landed)
	res := out.(map[string]any)
	assert.Equal(t, "ENG-42", res["key"])
	assert.Equal(t, "https://linear.app/acme/issue/ENG-42", res["url"])
	assert.Equal(t, true, res["reused"])
	assert.Empty(t, fake.creates, "Settle never makes the effect")
	assert.Empty(t, fake.refreshed, "Settle never writes the mirror")

	fake.lookupErr = errors.New("linear graphql: boom")
	_, landed, err = linearSettle(t, tool, d, pinned)
	require.ErrorContains(t, err, "boom")
	assert.False(t, landed)
}

func TestCreateLinearIssue_SettleLegacyRowWithoutUUIDIsNotLanded(t *testing.T) {
	d := openDB(t)
	acct := seedLinearWorkspace(t, d)
	fake := &fakeLinearWriter{}
	tool := NewCreateLinearIssue(linearWriteFactory(fake))
	args, err := json.Marshal(map[string]any{"account_id": acct, "team": "ENG", "team_id": "team-ENG", "title": "x", "reason": "r"})
	require.NoError(t, err)
	_, landed, err := linearSettle(t, tool, d, args)
	require.NoError(t, err)
	assert.False(t, landed)
	assert.Zero(t, fake.calls(), "nothing to look up")
}

func TestAddLinearComment_PinsFreshCommentUUIDAndSendsIt(t *testing.T) {
	d := openDB(t)
	seedLinearWorkspace(t, d)
	fake := &fakeLinearWriter{}
	tool := NewAddLinearComment(linearWriteFactory(fake))
	raw := json.RawMessage(`{"key":"ENG-7","body":"hi","reason":"r","comment_uuid":"forged"}`)
	first := normalized(t, tool, d, raw)
	id := linearNormalizedArgs(t, first)["comment_uuid"]
	second := linearNormalizedArgs(t, normalized(t, tool, d, raw))["comment_uuid"]
	require.IsType(t, "", id)
	assert.NotEqual(t, "forged", id, "a model-supplied id is overwritten")
	assert.Regexp(t, `^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`, id)
	assert.NotEqual(t, id, second, "one id per proposal")

	_, err := tool.Execute(context.Background(), d, Call{Args: first})
	require.NoError(t, err)
	assert.Equal(t, []string{id.(string)}, fake.commentIDs, "posted under the pinned id")
	assert.Empty(t, fake.commentLookups, "a first attempt makes no lookup")
}

// commentRetry strands an add_linear_comment row and returns the Call the
// owner's retry of it makes, with the row's pinned comment_uuid.
func commentRetry(t *testing.T, d *db.DB, fake *fakeLinearWriter) (Call, string) {
	t.Helper()
	_, id := strandRow(t, d, NewAddLinearComment(linearWriteFactory(fake)), `{"key":"ENG-7","body":"hi","reason":"r"}`)
	call := retryCall(t, d, id)
	uuid, _ := linearNormalizedArgs(t, call.Args)["comment_uuid"].(string)
	require.NotEmpty(t, uuid)
	return call, uuid
}

func TestAddLinearComment_RetryFindsThePostedComment(t *testing.T) {
	d := openDB(t)
	seedLinearWorkspace(t, d)
	fake := &fakeLinearWriter{}
	tool := NewAddLinearComment(linearWriteFactory(fake))
	call, id := commentRetry(t, d, fake)
	fake.landedComments = map[string]linear.CommentRef{id: {ID: id}}

	out, err := tool.Execute(context.Background(), d, call)
	require.NoError(t, err)
	assert.Empty(t, fake.comments, "the posted comment is reported, never posted twice")
	assert.Equal(t, []string{id}, fake.commentLookups)
	res := out.(map[string]any)
	assert.Equal(t, true, res["reused"])
	assert.Equal(t, "https://linear.app/acme/issue/ENG-7", res["url"])

	// Nothing posted: the retry posts under the same id.
	fake.landedComments = nil
	_, err = tool.Execute(context.Background(), d, call)
	require.NoError(t, err)
	assert.Equal(t, []string{id}, fake.commentIDs)

	// A lookup that cannot tell never re-sends.
	fake.lookupErr = errors.New("linear graphql: boom")
	_, err = tool.Execute(context.Background(), d, call)
	require.ErrorContains(t, err, "boom")
	assert.Len(t, fake.commentIDs, 1)
}

// Attempt 1 posted the comment and timed out, attempt 2 was refused "not
// made: ": the retry still looks the comment's id up and reports it.
func TestAddLinearComment_RetryAfterNotMadeStillFindsAnEarlierLanding(t *testing.T) {
	d := openDB(t)
	seedLinearWorkspace(t, d)
	fake := &fakeLinearWriter{}
	tool := NewAddLinearComment(linearWriteFactory(fake))
	call, id := commentRetry(t, d, fake)
	markNotMade(t, d, call.ActionID)
	fake.landedComments = map[string]linear.CommentRef{id: {ID: id}}

	out, err := tool.Execute(context.Background(), d, call)
	require.NoError(t, err)
	assert.Equal(t, []string{id}, fake.commentLookups)
	assert.Empty(t, fake.comments, "never posted twice")
	assert.Equal(t, true, out.(map[string]any)["reused"])
}

// A retry of a row no attempt ever reached (EffectNeverMadePrefix) posts
// under its id without a lookup.
func TestAddLinearComment_RetryAfterNeverMadeSkipsTheLookup(t *testing.T) {
	d := openDB(t)
	seedLinearWorkspace(t, d)
	fake := &fakeLinearWriter{}
	tool := NewAddLinearComment(linearWriteFactory(fake))
	call, id := commentRetry(t, d, fake)
	markNeverMade(t, d, call.ActionID)

	out, err := tool.Execute(context.Background(), d, call)
	require.NoError(t, err)
	assert.Empty(t, fake.commentLookups, "no lookup")
	assert.Len(t, fake.comments, 1)
	assert.Nil(t, out.(map[string]any)["reused"])
	assert.Equal(t, []string{id}, fake.commentIDs)
}

func TestAddLinearComment_LegacyRowRetryPostsAndSettleIsNotLanded(t *testing.T) {
	d := openDB(t)
	acct := seedLinearWorkspace(t, d)
	fake := &fakeLinearWriter{}
	tool := NewAddLinearComment(linearWriteFactory(fake))
	args, err := json.Marshal(map[string]any{"account_id": acct, "key": "ENG-7", "issue_id": "id-ENG-7", "body": "hi", "reason": "r"})
	require.NoError(t, err)

	_, landed, err := linearSettle(t, tool, d, args)
	require.NoError(t, err)
	assert.False(t, landed)
	assert.Zero(t, fake.calls())

	_, id := strandRow(t, d, tool, `{"key":"ENG-7","body":"hi","reason":"r"}`)
	_, err = d.Exec(`UPDATE agent_actions SET args_json = ? WHERE id = ?`, string(args), id)
	require.NoError(t, err)
	_, err = tool.Execute(context.Background(), d, retryCall(t, d, id))
	require.NoError(t, err)
	assert.Empty(t, fake.commentLookups, "no id to look up: posts as before")
	assert.Equal(t, []string{""}, fake.commentIDs)
}

func TestAddLinearComment_SettleByCommentUUID(t *testing.T) {
	d := openDB(t)
	seedLinearWorkspace(t, d)
	fake := &fakeLinearWriter{}
	tool := NewAddLinearComment(linearWriteFactory(fake))
	pinned := normalized(t, tool, d, json.RawMessage(`{"key":"ENG-7","body":"hi","reason":"r"}`))
	id := linearNormalizedArgs(t, pinned)["comment_uuid"].(string)

	// The same body under another id does not count.
	fake.landedComments = map[string]linear.CommentRef{"other": {ID: "other"}}
	_, landed, err := linearSettle(t, tool, d, pinned)
	require.NoError(t, err)
	assert.False(t, landed)

	fake.landedComments[id] = linear.CommentRef{ID: id}
	out, landed, err := linearSettle(t, tool, d, pinned)
	require.NoError(t, err)
	require.True(t, landed)
	res := out.(map[string]any)
	assert.Equal(t, "ENG-7", res["key"])
	assert.Equal(t, "Comment on ENG-7", res["label"])
	assert.Equal(t, true, res["reused"])
	assert.Empty(t, fake.comments)
	assert.Empty(t, fake.refreshed)

	fake.lookupErr = errors.New("linear graphql: boom")
	_, _, err = linearSettle(t, tool, d, pinned)
	require.ErrorContains(t, err, "boom")
}

func TestTransitionAndAssignLinearIssue_SettleReadsTheIssue(t *testing.T) {
	d := openDB(t)
	seedLinearWorkspace(t, d)
	fake := &fakeLinearWriter{users: []linear.User{{ID: "u-ann", Email: "ann@example.com"}}}
	transition := NewTransitionLinearIssue(linearWriteFactory(fake))
	assign := NewAssignLinearIssue(linearWriteFactory(fake))
	tArgs := normalized(t, transition, d, json.RawMessage(`{"key":"ENG-7","state":"Done","reason":"r"}`))
	aArgs := normalized(t, assign, d, json.RawMessage(`{"key":"ENG-7","assignee":"ann@example.com","reason":"r"}`))
	uArgs := normalized(t, assign, d, json.RawMessage(`{"key":"ENG-7","assignee":"none","reason":"r"}`))

	// Not moved, not assigned: not landed.
	fake.landed = map[string]linear.IssueRef{"id-ENG-7": {ID: "id-ENG-7", StateID: "st-todo", AssigneeID: "u-sam1"}}
	for _, c := range []struct {
		tool *Tool
		args json.RawMessage
	}{{transition, tArgs}, {assign, aArgs}, {assign, uArgs}} {
		_, landed, err := linearSettle(t, c.tool, d, c.args)
		require.NoError(t, err)
		assert.False(t, landed, c.tool.Name)
	}

	fake.landed["id-ENG-7"] = linear.IssueRef{ID: "id-ENG-7", StateID: "st-done", AssigneeID: "u-ann"}
	out, landed, err := linearSettle(t, transition, d, tArgs)
	require.NoError(t, err)
	require.True(t, landed)
	assert.Equal(t, "ENG-7 → Done", out.(map[string]any)["label"])
	assert.Equal(t, true, out.(map[string]any)["reused"])
	out, landed, err = linearSettle(t, assign, d, aArgs)
	require.NoError(t, err)
	require.True(t, landed)
	assert.Equal(t, "ENG-7", out.(map[string]any)["key"])

	fake.landed["id-ENG-7"] = linear.IssueRef{ID: "id-ENG-7", StateID: "st-done"}
	_, landed, err = linearSettle(t, assign, d, uArgs)
	require.NoError(t, err)
	assert.True(t, landed, "a pinned unassign lands when nobody is assigned")

	// The issue is gone: not landed; a failed read: an error.
	delete(fake.landed, "id-ENG-7")
	_, landed, err = linearSettle(t, transition, d, tArgs)
	require.NoError(t, err)
	assert.False(t, landed)
	fake.lookupErr = errors.New("linear graphql: boom")
	_, _, err = linearSettle(t, assign, d, aArgs)
	require.ErrorContains(t, err, "boom")
	assert.Empty(t, fake.updates, "Settle never makes the effect")
	assert.Empty(t, fake.refreshed)
}

func TestUpdateLinearIssue_HasNoSettle(t *testing.T) {
	assert.Nil(t, NewUpdateLinearIssue(linearWriteFactory(&fakeLinearWriter{})).Settle,
		"an update has no effect key: a stranded one ends outcome_unknown")
}

// TestAOHEffectLinearSettlesByItsUUID: through the registry's settle pass a
// stranded create_linear_issue is applied when Linear has the issue under
// the pinned id, left executing (ErrNoTrace) when it does not, and left
// executing with the error when the lookup fails. Nothing is created.
func TestAOHEffectLinearSettlesByItsUUID(t *testing.T) {
	for _, c := range []struct {
		name    string
		landed  bool
		lookErr error
	}{{"landed", true, nil}, {"not landed", false, nil}, {"cannot tell", false, errors.New("boom")}} {
		t.Run(c.name, func(t *testing.T) {
			d := openDB(t)
			seedLinearWorkspace(t, d)
			fake := &fakeLinearWriter{lookupErr: c.lookErr}
			reg, id := strandRow(t, d, NewCreateLinearIssue(linearWriteFactory(fake)), `{"team":"ENG","title":"x","reason":"r"}`)
			var args createLinearIssueArgs
			require.NoError(t, json.Unmarshal([]byte(mustRow(t, d, id).ArgsJSON), &args))
			if c.landed {
				fake.landed = map[string]linear.IssueRef{args.IssueUUID: {ID: args.IssueUUID, Identifier: "ENG-42", URL: "https://linear.app/acme/issue/ENG-42"}}
			}
			handled, err := settleRow(t, reg, d, id)
			row := mustRow(t, d, id)
			switch {
			case c.landed:
				require.NoError(t, err)
				assert.True(t, handled)
				require.Equal(t, "applied", row.Status, row.Error)
				assert.Equal(t, "ENG-42", resultOf(t, row)["key"])
			case c.lookErr != nil:
				require.ErrorContains(t, err, "boom")
				assert.False(t, handled)
				assert.Equal(t, "executing", row.Status)
			default:
				require.ErrorIs(t, err, ErrNoTrace)
				assert.False(t, handled)
				assert.Equal(t, "executing", row.Status)
			}
			assert.Empty(t, fake.creates)
			assert.Empty(t, fake.refreshed)
		})
	}
}
