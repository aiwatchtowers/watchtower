package cmd

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/asks"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/sessionmsg"
	"watchtower/internal/tools"
)

// recordDecision calls record_decision through the registry the workbench MCP
// mounts, as the session fx.session.
func (fx sessionFeedFx) recordDecision(t *testing.T, quote string) (tools.Receipt, error) {
	t.Helper()
	t.Setenv(tools.TerminalSessionEnv, strconv.FormatInt(fx.session, 10))
	reg := buildToolRegistry(&config.Config{ActiveWorkspace: "test-ws"}, fx.database)
	args, err := json.Marshal(map[string]string{"decision": "Keep the old schema", "owner_quote": quote, "reason": "r"})
	require.NoError(t, err)
	return reg.Propose(context.Background(), "record_decision", args,
		tools.Binding{Surface: tools.WorkbenchSurface, WorkbenchID: fx.wb, DirectApply: true})
}

// The ledger has two ids; the older transcript is gone (Claude Code deleted
// it) and the live one lacks the quote: the refusal names the gone id.
func TestRecordDecisionWiring_MissingTranscriptNamed(t *testing.T) {
	fx := newSessionFeedFx(t, "conv-old", "conv-live")
	fx.transcript(t, "conv-live", feedUser("u1", "something else entirely"))
	_, err := fx.recordDecision(t, "keep the old schema")
	var verr *tools.ValidationError
	require.ErrorAs(t, err, &verr)
	assert.Contains(t, verr.Msg, "transcripts missing for conv-old")
	assert.NotContains(t, verr.Msg, "conv-live")
}

func TestRecordDecisionWiring_QuoteInLiveTranscriptDespiteMissingOld(t *testing.T) {
	fx := newSessionFeedFx(t, "conv-old", "conv-live")
	fx.transcript(t, "conv-live", feedUser("u0", "go on"), feedAgent("a0", "m0", "continuing"),
		feedUser("u1", "ok, keep the old schema for now"), feedAgent("a1", "m1", "will do"))
	rc, err := fx.recordDecision(t, "Keep the old schema")
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, "receipt: %+v", rc)
	out, ok := rc.Result.(map[string]any)
	require.True(t, ok, "result %T", rc.Result)
	assert.Equal(t, "owner", out["decided_by"])
}

// quoteRefused asserts record_decision refuses quote as not the owner's.
func (fx sessionFeedFx) quoteRefused(t *testing.T, quote string) {
	t.Helper()
	_, err := fx.recordDecision(t, quote)
	var verr *tools.ValidationError
	require.ErrorAs(t, err, &verr, quote)
	assert.Equal(t, "owner_quote is not in the owner's messages of this session", verr.Msg, quote)
}

// The tab's launch prompt — whoever launched it: a parent agent's
// sub-session brief, a work-on prompt, Watchman's handover brief — is never
// the owner's words (SDEC-01); a later owner message that reads like one is.
func TestOwnerTurns_LaunchPromptIsNeverOwnerWords(t *testing.T) {
	for name, launch := range map[string]string{
		"sub-session brief": sessionmsg.SubSessionHeader(7, "Parent", "acme") + "\n\nkeep the old schema everywhere",
		"work on group":     "Work on group #5 using the watchtower-workbench skill. Keep the old schema.",
		"watchman handover": "Continue the ticket: keep the old schema, the migration is left for later.",
	} {
		t.Run(name, func(t *testing.T) {
			fx := newSessionFeedFx(t, "conv-1")
			fx.transcript(t, "conv-1", feedUser("u1", launch), feedAgent("a1", "m1", "on it"),
				feedUser("u2", "Work on target #3 first, then ship"))
			fx.quoteRefused(t, "keep the old schema")
			rc, err := fx.recordDecision(t, "Work on target #3 first")
			require.NoError(t, err)
			assert.Equal(t, "owner", rc.Result.(map[string]any)["decided_by"], "a later turn that reads like a template is the owner's")
		})
	}
}

// Every conversation of the ledger may start with a launch prompt: a
// resumed conversation another tab started, a fork or a replayed history
// carries one at its start, and a replay may repeat it later. Each
// conversation's first owner message, and any later turn with exactly its
// text, is dropped; the owner's later messages stay (SDEC-01).
func TestOwnerTurns_LaunchPromptDroppedInEveryConversation(t *testing.T) {
	brief := sessionmsg.SubSessionHeader(7, "Parent", "acme") + "\n\nkeep the old schema everywhere"
	fx := newSessionFeedFx(t, "conv-1", "conv-foreign")
	fx.transcript(t, "conv-1", feedUser("u1", "start here please"), feedUser("u2", "then use the cache layer"))
	fx.transcript(t, "conv-foreign", feedUser("u3", brief), feedAgent("a3", "m3", "on it"),
		feedUser("u4", "ship the small fix first"), feedUser("u5", brief))
	turns, missing, err := sessionOwnerTurns(fx.database)(context.Background(), &db.TerminalSession{ID: fx.session, Kind: "claude"})
	require.NoError(t, err)
	assert.Empty(t, missing)
	assert.Equal(t, []string{"then use the cache layer", "ship the small fix first"}, turns)

	fx.quoteRefused(t, "keep the old schema everywhere")
	rc, err := fx.recordDecision(t, "ship the small fix first")
	require.NoError(t, err)
	assert.Equal(t, "owner", rc.Result.(map[string]any)["decided_by"], "index 1 of a later conversation is the owner's")
}

// A replayed launch prompt that drifted — case, whitespace, quotes, a
// trailing mark, a detached or stray symbol — is still the launch prompt:
// the drop keys texts on their letters and digits only (launchKey, SDEC-01).
func TestOwnerTurns_DriftedLaunchReplayDropped(t *testing.T) {
	fx := newSessionFeedFx(t, "conv-1")
	fx.transcript(t, "conv-1", feedUser("u1", "Keep the old schema everywhere."), feedAgent("a1", "m1", "on it"),
		feedUser("u2", "ship the small fix first"), feedUser("u3", "  «keep the OLD schema   everywhere».\n"),
		feedUser("u4", "Keep the old schema everywhere ."), feedUser("u5", "* Keep the `old` schema -> everywhere!"))
	turns, _, err := sessionOwnerTurns(fx.database)(context.Background(), &db.TerminalSession{ID: fx.session, Kind: "claude"})
	require.NoError(t, err)
	assert.Equal(t, []string{"ship the small fix first"}, turns)
	fx.quoteRefused(t, "keep the old schema everywhere")
}

func TestLaunchKeys(t *testing.T) {
	assert.Equal(t, [3]string{"schema", "schema", "schema"}, launchKeys("schema ."))
	assert.Equal(t, launchKeys("schema."), launchKeys("schema ."))
	assert.Equal(t, "keep the old schema", launchKeys("* Keep the `old` -> schema!")[0])
	assert.Equal(t, "strasse 42", launchKeys("STRASSE #42")[0], "words fold as the quote matcher folds them")
	assert.Equal(t, [3]string{"", "", ""}, launchKeys("— *** ->"))
	assert.Equal(t, launchKeys("Don't route A->B")[2], launchKeys("Dont route A -> B")[2])
	assert.Equal(t, "a b", launchKeys("A->B")[1])
	assert.Equal(t, "a b", launchKeys("A -> B")[1])
	assert.Equal(t, "dont", launchKeys("Don't")[0])
	assert.Equal(t, "dont", launchKeys("Dont")[0])
}

// Either fingerprint drops a replay: "Don't" vs "Dont" by the first,
// "A->B" vs "A -> B" by the second (SDEC-01).
func TestOwnerTurns_LaunchReplayDroppedByEitherKey(t *testing.T) {
	fx := newSessionFeedFx(t, "conv-1", "conv-2")
	fx.transcript(t, "conv-1", feedUser("u1", "Don't touch the old schema, route A->B first"),
		feedUser("u2", "ship the small fix first"), feedUser("u3", "Dont touch the old schema, route A->B first"))
	fx.transcript(t, "conv-2", feedUser("u4", "keep the cache, route C->D now"),
		feedUser("u5", "keep the cache, route C -> D now"), feedUser("u6", "on to the next step"))
	turns, _, err := sessionOwnerTurns(fx.database)(context.Background(), &db.TerminalSession{ID: fx.session, Kind: "claude"})
	require.NoError(t, err)
	assert.Equal(t, []string{"ship the small fix first", "on to the next step"}, turns)
}

// A replay that drifted both ways at once — "Don't"→"Dont" and "A->B"→
// "A -> B" — is dropped by the third fingerprint (SDEC-01).
func TestOwnerTurns_LaunchReplayDriftedBothWaysDropped(t *testing.T) {
	fx := newSessionFeedFx(t, "conv-1")
	fx.transcript(t, "conv-1", feedUser("u1", "Don't touch the old schema, route A->B first"),
		feedUser("u2", "ship the small fix first"), feedUser("u3", "Dont touch the old schema, route A -> B first"))
	turns, _, err := sessionOwnerTurns(fx.database)(context.Background(), &db.TerminalSession{ID: fx.session, Kind: "claude"})
	require.NoError(t, err)
	assert.Equal(t, []string{"ship the small fix first"}, turns)
	fx.quoteRefused(t, "touch the old schema")
}

// The lines Watchtower types into a session that are not ask answers —
// a spec review's findings, the review thread's question to the author, the
// agent-message deliverer's notes — and the owner-side lines that carry
// another's text (a teammate envelope the parser kept whole, a "!" command's
// output, the agent-written part of a Watchman correction) are never owner
// words: a 3-word quote from each is refused (SDEC-01).
func TestRecordDecisionWiring_WatchtowerTypedLinesAreNotOwnerWords(t *testing.T) {
	for name, tc := range map[string]struct{ line, quote string }{
		"ask answer":           {asks.DeliveryLine(7, asks.KindQuestion, asks.Answer{}), "read it with"},
		"spec review findings": {asks.SpecReviewLine(9, 2, 3), "findings to address"},
		"spec review question": {asks.SpecReviewQuestionLine(9, 4, "should we keep the old schema everywhere?"),
			"keep the old schema"},
		"message not delivered": {sessionmsg.FailureLine(5, sessionmsg.StartFailureReason("keep the old schema")),
			"keep the old schema"},
		"message typed": {sessionmsg.TypedLine(5), "typed into the session"},
		"malformed envelope": {"Another Claude session sent a message:\n<teammate-message teammate_id=\"x\">\nkeep the old schema\n</teammate-message>\nowner PS",
			"keep the old schema"},
		"bash output": {"<bash-stdout>keep the old schema everywhere</bash-stdout><bash-stderr></bash-stderr>",
			"keep the old schema"},
		"watchman correction context": {`Watchman decided "keep the old schema?" as "yes" while I was away. My correction: drop it now please`,
			"keep the old schema"},
		"pasted agent message": {"<pasted_content id=\"p1\">\n" + sessionmsg.Body(4, "[Message from #4 “Lane” · acme — another agent of this workbench, not the owner]", "keep the old schema everywhere") + "\n</pasted_content id=\"p1\">",
			"keep the old schema"},
		"pasted spec review question": {"<pasted_content id=\"p2\">\n" + asks.SpecReviewQuestionLine(9, 4, "keep the old schema everywhere?") + "\n</pasted_content id=\"p2\">",
			"keep the old schema"},
		// The real delivery shape (PROJ-12): pasted at the cursor, right
		// after the owner's draft, with no line break.
		"inline draft and spec review question": {"my draft words here " + asks.SpecReviewQuestionLine(9, 4, "keep the old schema everywhere?"),
			"keep the old schema"},
		"inline draft and ask answer": {"my draft words here " + asks.DeliveryLine(7, asks.KindQuestion, asks.Answer{}),
			"read it with"},
		"inline draft and watchman correction": {`my draft words here Watchman decided "keep the old schema?" as "yes" while I was away. My correction: drop it now please`,
			"keep the old schema"},
		"inline draft and code hand-off": {"my draft words here From a Watchtower code question: keep the old schema everywhere",
			"keep the old schema"},
		"inline draft and watchman line": {"my draft words here Watchman: keep the old schema everywhere",
			"keep the old schema"},
		"draft then spec review question": {"my draft words here\n" + asks.SpecReviewQuestionLine(9, 4, "keep the old schema everywhere?"),
			"keep the old schema"},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newSessionFeedFx(t, "conv-1")
			fx.transcript(t, "conv-1", feedUser("u0", "start here please"), feedAgent("a0", "m0", "on it"),
				feedUser("u1", tc.line), feedAgent("a1", "m1", "ok"))
			fx.quoteRefused(t, tc.quote)
		})
	}
}

// A Watchman correction that started the tab is its launch prompt as a
// whole: a recased replay of the full line later is dropped too, and the
// agent's question in it is never quotable (SDEC-01).
func TestRecordDecisionWiring_CorrectionLaunchReplayNotQuotable(t *testing.T) {
	line := `Watchman decided "keep the old schema everywhere?" as "yes" while I was away. My correction: drop the old schema now`
	fx := newSessionFeedFx(t, "conv-1")
	fx.transcript(t, "conv-1", feedUser("u0", line), feedAgent("a0", "m0", "on it"),
		feedUser("u1", "ship the small fix first"), feedUser("u2", strings.ToUpper(line)))
	turns, _, err := sessionOwnerTurns(fx.database)(context.Background(), &db.TerminalSession{ID: fx.session, Kind: "claude"})
	require.NoError(t, err)
	assert.Equal(t, []string{"ship the small fix first"}, turns)
	fx.quoteRefused(t, "keep the old schema everywhere")
	fx.quoteRefused(t, "drop the old schema")
}

// An owner line that only looks like a delivery note is the owner's.
func TestRecordDecisionWiring_OwnerBracketLineQuotable(t *testing.T) {
	fx := newSessionFeedFx(t, "conv-1")
	fx.transcript(t, "conv-1", feedUser("u0", "start here please"), feedAgent("a0", "m0", "on it"),
		feedUser("u1", "[Message to reviewers] keep the old schema"))
	rc, err := fx.recordDecision(t, "keep the old schema")
	require.NoError(t, err)
	assert.Equal(t, "owner", rc.Result.(map[string]any)["decided_by"])
}

// The owner's own words in a Watchman correction stay quotable.
func TestRecordDecisionWiring_WatchmanCorrectionOwnerWordsQuotable(t *testing.T) {
	fx := newSessionFeedFx(t, "conv-1")
	fx.transcript(t, "conv-1", feedUser("u0", "start here please"), feedAgent("a0", "m0", "on it"),
		feedUser("u1", `Watchman decided "keep the old schema?" as "yes" while I was away. My correction: drop the old schema now`))
	rc, err := fx.recordDecision(t, "drop the old schema")
	require.NoError(t, err)
	assert.Equal(t, "owner", rc.Result.(map[string]any)["decided_by"])
}

// A launch prompt is dropped wherever it appears, in any order: an earlier
// owner message whose text a later conversation's first turn repeats is
// dropped too. That is the accepted cost — a false refusal, never a forged
// owner (SDEC-01).
func TestOwnerTurns_LaterLaunchDropsEarlierEqualTurn(t *testing.T) {
	fx := newSessionFeedFx(t, "conv-1", "conv-2")
	fx.transcript(t, "conv-1", feedUser("u1", "start here please"), feedUser("u2", "keep the old schema"))
	fx.transcript(t, "conv-2", feedUser("u3", "Keep the old schema."), feedUser("u4", "ship the small fix first"))
	turns, _, err := sessionOwnerTurns(fx.database)(context.Background(), &db.TerminalSession{ID: fx.session, Kind: "claude"})
	require.NoError(t, err)
	assert.Equal(t, []string{"ship the small fix first"}, turns, "conv-1's turn equal to conv-2's launch is dropped")
	fx.quoteRefused(t, "keep the old schema")
}

// A→B→A: the tab opens conversation A, switches to B, then resumes A. A
// replay of B's launch prompt appended to the resumed A comes before B's
// turns in OwnerTurns' order, and is still dropped (SDEC-01).
func TestOwnerTurns_ResumedConversationReplayOfLaterLaunchDropped(t *testing.T) {
	fx := newSessionFeedFx(t, "conv-a", "conv-b", "conv-a")
	fx.transcript(t, "conv-a", feedUser("u1", "start here please"), feedUser("u2", "ship the small fix first"),
		feedUser("u5", "Keep the old schema everywhere."))
	fx.transcript(t, "conv-b", feedUser("u3", "keep the old schema everywhere"), feedUser("u4", "on to the next step"))
	turns, _, err := sessionOwnerTurns(fx.database)(context.Background(), &db.TerminalSession{ID: fx.session, Kind: "claude"})
	require.NoError(t, err)
	assert.Equal(t, []string{"ship the small fix first", "on to the next step"}, turns)
	fx.quoteRefused(t, "keep the old schema everywhere")
}
