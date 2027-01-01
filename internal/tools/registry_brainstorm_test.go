package tools_test

import (
	"bytes"
	"fmt"
	"log"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/tools"
)

// targetChat makes a target's chat whose brainstorm mark is mark.
func (f *autoFixture) targetChat(t *testing.T, mark string) int64 {
	t.Helper()
	res, err := f.d.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at, brainstorm)
		VALUES ('Brainstorm', 'target', '7', 1, 1, ?)`, mark)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return id
}

func (f *autoFixture) mark(t *testing.T, conv int64, mark string) {
	t.Helper()
	_, err := f.d.Exec(`UPDATE chat_conversations SET brainstorm = ? WHERE id = ?`, mark, conv)
	require.NoError(t, err)
}

func targetBinding(conv int64) tools.Binding {
	return tools.Binding{Surface: "target", ConversationID: conv, ContextType: "target", ContextID: "7", TurnID: "t1"}
}

// decides proposes tool under b and checks the decision by its effects: the
// row's trust and status, the grant flag, and whether the tool ran.
func (f *autoFixture) decides(t *testing.T, tool string, b tools.Binding, want tools.Trust, wantAuto bool, msg string) {
	t.Helper()
	before, _ := f.executed()
	rc, row := f.propose(t, tool, b)
	after, _ := f.executed()
	assert.Equal(t, string(want), row.TrustAtCreate, msg)
	assert.Equal(t, wantAuto, rc.Auto, msg)
	status, ran := "pending", 0
	if want == tools.TrustExecute {
		status, ran = "applied", 1
	}
	assert.Equal(t, status, rc.Status, msg)
	assert.Equal(t, status, row.Status, msg)
	assert.Len(t, after, len(before)+ran, msg)
}

// While a chat's brainstorm is open a standing trust does not apply there;
// the stored trust stays and works again once the mark is gone (P25).
func TestBrainstorm_StandingTrustWaitsForApprove(t *testing.T) {
	f := newAutoFixture(t)
	require.NoError(t, f.d.SetToolTrust("local_write", "target", string(tools.TrustExecute)))
	conv, other := f.targetChat(t, "open"), f.targetChat(t, "")
	b := targetBinding(conv)

	f.decides(t, "local_write", b, tools.TrustAsk, false, "open")
	direct := b
	direct.DirectApply = true
	f.decides(t, "local_write", direct, tools.TrustAsk, false, "open, direct apply")
	f.decides(t, "local_write", targetBinding(other), tools.TrustExecute, false, "another chat")

	// End Brainstorm between two calls of one turn.
	f.mark(t, conv, "")
	f.decides(t, "local_write", b, tools.TrustExecute, false, "ended")

	f.mark(t, conv, "open")
	f.decides(t, "local_write", b, tools.TrustAsk, false, "open again")
	f.mark(t, conv, "accepted")
	f.decides(t, "local_write", b, tools.TrustExecute, false, "accepted")

	trust, err := f.reg.Trust("local_write", "target")
	require.NoError(t, err)
	assert.Equal(t, tools.TrustExecute, trust, "the stored trust is not changed")
}

// A mark that cannot be read counts as open.
func TestBrainstorm_MarkUnreadableAsks(t *testing.T) {
	f := newAutoFixture(t)
	require.NoError(t, f.d.SetToolTrust("local_write", "target", string(tools.TrustExecute)))
	b := targetBinding(f.targetChat(t, ""))
	f.decides(t, "local_write", b, tools.TrustExecute, false, "readable")

	_, err := f.d.Exec(`ALTER TABLE chat_conversations RENAME COLUMN brainstorm TO brainstorm_gone`)
	require.NoError(t, err)
	f.decides(t, "local_write", b, tools.TrustAsk, false, "unreadable")
	b.DirectApply = true
	f.decides(t, "local_write", b, tools.TrustAsk, false, "unreadable, direct apply")
	f.decides(t, "local_write", targetBinding(0), tools.TrustExecute, false, "no conversation, nothing to read")
}

// A mark that cannot be read is logged with the chat's id, once per chat until
// it reads again.
func TestBrainstorm_MarkUnreadableIsLoggedOnce(t *testing.T) {
	f := newAutoFixture(t)
	conv, other := f.targetChat(t, ""), f.targetChat(t, "")
	var logged bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(prev) })
	lines := func(id int64) int {
		return strings.Count(logged.String(), fmt.Sprintf("reading the brainstorm mark of chat %d: ", id))
	}
	rename := func(from, to string) {
		t.Helper()
		_, err := f.d.Exec(`ALTER TABLE chat_conversations RENAME COLUMN ` + from + ` TO ` + to)
		require.NoError(t, err)
	}

	f.propose(t, "local_write", targetBinding(conv))
	assert.Zero(t, lines(conv), "readable")
	rename("brainstorm", "brainstorm_gone")
	f.propose(t, "local_write", targetBinding(conv))
	f.propose(t, "local_write", targetBinding(conv))
	f.propose(t, "local_write", targetBinding(other))
	assert.Equal(t, []int{1, 1}, []int{lines(conv), lines(other)})
	assert.NotContains(t, logged.String(), "Brainstorm", "no title")

	rename("brainstorm_gone", "brainstorm")
	f.propose(t, "local_write", targetBinding(conv))
	rename("brainstorm", "brainstorm_gone")
	f.propose(t, "local_write", targetBinding(conv))
	assert.Equal(t, 2, lines(conv), "failed again after it read")
}

// Every binding without an open mark decides as it did before the mark
// existed (P25a), while another chat's brainstorm is open.
func TestBrainstorm_OtherSurfacesUnchanged(t *testing.T) {
	const ask, execute = tools.TrustAsk, tools.TrustExecute
	cases := []struct {
		name    string
		tool    string
		trustOn string // the surface with a stored execute; "" = none
		direct  bool
		askOnly bool
		want    tools.Trust
	}{
		{name: "no trust row", tool: "local_write", want: ask},
		{name: "a stored execute", tool: "local_write", trustOn: "target", want: execute},
		{name: "an execute of another surface", tool: "local_write", trustOn: "main", want: ask},
		{name: "direct apply", tool: "local_write", direct: true, want: execute},
		{name: "external with a stray execute", tool: "ext_write", trustOn: "target", want: ask},
		{name: "always-ask with a stray execute", tool: "bulk_write", trustOn: "target", want: ask},
		{name: "a check-in with a stored execute", tool: "local_write", trustOn: "target", askOnly: true, want: ask},
		{name: "a check-in with direct apply", tool: "local_write", direct: true, askOnly: true, want: ask},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newAutoFixture(t)
			if tc.trustOn != "" {
				require.NoError(t, f.d.SetToolTrust(tc.tool, tc.trustOn, string(execute)))
			}
			open := f.targetChat(t, "open")
			for name, conv := range map[string]int64{
				"no conversation": 0, "no row": open + 1000,
				"no mark": f.targetChat(t, ""), "accepted": f.targetChat(t, "accepted"),
			} {
				b := targetBinding(conv)
				b.DirectApply, b.AskOnly = tc.direct, tc.askOnly
				f.decides(t, tc.tool, b, tc.want, false, name)
			}
		})
	}

	automation := []struct {
		tool         string
		grant, trust bool
		want         tools.Trust
		auto         bool
	}{
		{tool: "local_write", want: ask},
		{tool: "local_write", trust: true, want: execute},
		{tool: "ext_write", grant: true, want: execute, auto: true},
		{tool: "ext_write", trust: true, want: ask},
	}
	for _, tc := range automation {
		t.Run(fmt.Sprintf("automation %s grant=%t trust=%t", tc.tool, tc.grant, tc.trust), func(t *testing.T) {
			f := newAutoFixture(t)
			f.targetChat(t, "open")
			a := f.seedAuto(t, "nightly", `llm("x")`)
			if tc.grant {
				f.grant(t, a.ID, tc.tool)
			}
			if tc.trust {
				require.NoError(t, f.d.SetToolTrust(tc.tool, tools.AutomationSurface, string(execute)))
			}
			f.decides(t, tc.tool, autoBinding(f.claimRun(t, a.ID)), tc.want, tc.auto, tc.tool)
		})
	}
}

// The owner's Approve applies a card of an open brainstorm, and leaves the
// mark as it is.
func TestBrainstorm_ApproveStillApplies(t *testing.T) {
	f := newAutoFixture(t)
	require.NoError(t, f.d.SetToolTrust("local_write", "target", string(tools.TrustExecute)))
	conv := f.targetChat(t, "open")
	rc, row := f.propose(t, "local_write", targetBinding(conv))
	require.Equal(t, "pending", row.Status)

	assert.Equal(t, "applied", f.approveApply(t, rc.ActionID).Status)
	calls, _ := f.executed()
	assert.Len(t, calls, 1)
	var mark string
	require.NoError(t, f.d.QueryRow(`SELECT brainstorm FROM chat_conversations WHERE id = ?`, conv).Scan(&mark))
	assert.Equal(t, "open", mark)
}
