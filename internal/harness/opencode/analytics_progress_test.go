package opencode

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentlog"
	"watchtower/internal/harness/opencode/opencodetest"
)

func chainID(level int) string { return fmt.Sprintf("ses_%04d", level) }

// chainOf is a conversation whose sub-agents start one another, levels in
// all. Each names its own in its first message, so a cursor held there is
// still at the start.
func chainOf(levels int) []string {
	var docs []string
	for i := range levels {
		parent, messages := "", []string{answerMsg("msg_1", 10+i)}
		if i > 0 {
			parent = chainID(i - 1)
		}
		if i+1 < levels {
			messages = []string{answerMsg("msg_1", 10+i, spawnItem("call_1", chainID(i+1), 10+i)), resultMsg("msg_2", chainID(i+1), 90-i)}
		}
		docs = append(docs, docOf(chainID(i), parent, append(messages, idleMsg("msg_3", 95-i, "succeeded"))...))
	}
	return docs
}

// slow makes every export take longer than the scan's whole budget.
func (g *analyticsRig) slow() {
	g.budget = time.Second
	g.calls = func() { g.now = g.now.Add(time.Minute) }
}

// A sub-agent read before does not use up the one export a spent budget still
// allows: each scan reaches one level deeper.
func TestOpenCodeAnalyticsNestedSubagentsProgress(t *testing.T) {
	for levels, want := range map[int][]int{3: {2, 2, 1}, 4: {3, 3, 2, 1}} {
		t.Run(fmt.Sprint(levels, " levels"), func(t *testing.T) {
			g := newAnalyticsRig(t, script(chainOf(levels)...))
			g.slow()
			scans := 0
			for more := true; more && scans < 3*levels; scans++ {
				before := len(g.keys())
				more = g.scan().Incomplete
				assert.Greater(t, len(g.keys()), before, "scan %d brings a new conversation", scans)
			}
			assert.Equal(t, levels-1, scans)
			var got []int
			for i := range levels {
				got = append(got, g.exports(chainID(i)))
				assert.Contains(t, g.keys(), callKey(chainID(i), "msg_1"))
			}
			assert.Equal(t, want, got)
			g.scan()
			assert.Equal(t, want[0], g.exports(feedConv), "read to its end")
		})
	}
}

// A sub-agent that waits for one not read yet comes before one that only
// goes on working, which has nothing new to bring.
func TestOpenCodeAnalyticsHeldSubagentBeforeWorkingOne(t *testing.T) {
	g := newAnalyticsRig(t, script(
		docOf(feedConv, "", answerMsg("msg_1", 10, spawnItem("call_1", "ses_0001", 11), spawnItem("call_2", "ses_0002", 12)), resultMsg("msg_2", "ses_0002", 50)),
		docOf("ses_0001", feedConv, workingMsg("msg_1", 13)),
		docOf("ses_0002", feedConv, answerMsg("msg_1", 14, spawnItem("call_1", "ses_0003", 15)), resultMsg("msg_2", "ses_0003", 40)),
		docOf("ses_0003", "ses_0002", answerMsg("msg_1", 16))))
	g.live[g.row] = true
	g.slow()
	for i, want := range [][]int{{1, 0, 0}, {1, 1, 0}, {1, 2, 1}, {2, 2, 1}} {
		g.scan()
		assert.Equal(t, want, []int{g.exports("ses_0001"), g.exports("ses_0002"), g.exports("ses_0003")}, "scan %d", i)
	}
	assert.Equal(t, 4, g.exports(feedConv))
	g.scan()
	assert.Equal(t, 4, g.exports(feedConv), "only the working one is left: it is waited for")
}

// What an export does not say is no answer: the conversation stays to be
// read.
func TestOpenCodeAnalyticsMissingInfoIsNoAnswer(t *testing.T) {
	const location = `"location":{"directory":"$FOLDER"}`
	root := docOf(feedConv, "", answerMsg("msg_1", 10, spawnItem("call_1", "ses_0001", 11)), resultMsg("msg_2", "ses_0001", 30))
	child := docOf("ses_0001", feedConv, answerMsg("msg_1", 12))
	for name, docs := range map[string][2]string{
		"no location":              {strings.Replace(root, location+",", "", 1), child},
		"no directory":             {strings.Replace(root, location, `"location":{}`, 1), child},
		"location of another type": {strings.Replace(root, location, `"location":"$FOLDER"`, 1), child},
		"relative directory":       {strings.Replace(root, "$FOLDER", "proj", 1), child},
		"sub-agent's directory":    {root, strings.Replace(child, location, `"location":{}`, 1)},
		"sub-agent's parent":       {root, strings.Replace(child, `"parentID":"ses_0000",`, "", 1)},
		"sub-agent's time":         {root, strings.Replace(child, `"updated"`, `"changed"`, 1)},
	} {
		t.Run(name, func(t *testing.T) {
			require.NotEqual(t, [2]string{root, child}, docs)
			g := newAnalyticsRig(t, script(docs[0], docs[1]))
			res := g.scan()
			assert.Equal(t, 1, res.FailedFiles)
			if assert.Error(t, res.FirstFailure) {
				assert.NotContains(t, res.FirstFailure.Error(), g.folder)
			}
			assert.Empty(t, g.cursor(feedConv).IdleAt)
			g.answers(script(root, child))
			assert.Zero(t, g.scan().FailedFiles)
			assert.Subset(t, g.keys(), []string{callKey(feedConv, "msg_1"), callKey("ses_0001", "msg_1")})
			assert.NotEmpty(t, g.cursor(feedConv).IdleAt)
		})
	}
	t.Run("how a sub-agent ended", func(t *testing.T) {
		g := newAnalyticsRig(t, script(root, docOf("ses_0001", feedConv, answerMsg("msg_1", 12),
			strings.Replace(idleMsg("msg_2", 20, "x"), `"outcome":"x"`, `"result":"x"`, 1))))
		g.scan()
		assert.Equal(t, []string{"-"}, g.strings(`SELECT COALESCE(finished, '-') FROM agent_log_subagents`), "not a failure")
	})
}

// One conversation in the rows of two workbenches: the one that does not own
// it neither settles it for its owner nor asks for it again.
func TestOpenCodeAnalyticsForeignAnswerLeavesTheOwner(t *testing.T) {
	for name, ownerFirst := range map[string]bool{"the owner first": true, "the other first": false} {
		t.Run(name, func(t *testing.T) {
			g := newAnalyticsRig(t, nil)
			other, otherFolder := g.wb, g.folder
			g.folder = realPath(t.TempDir())
			owner, err := g.d.CreateWorkbench("owner", g.folder)
			require.NoError(t, err)
			ownerFolder := g.folder
			g.wb = owner
			g.state(g.addRow(feedConv), "waiting", idleAt)
			g.answers(script(docOf(feedConv, "", userMsg("msg_1", 0))))
			scan := func(wb int64, folder string) *agentlog.Result {
				g.wb, g.folder = wb, folder
				return g.scan()
			}
			for range 2 {
				if !ownerFirst {
					assert.Zero(t, scan(other, otherFolder).Sessions)
				}
				assert.Equal(t, 1, scan(owner, ownerFolder).Sessions)
				if ownerFirst {
					assert.Zero(t, scan(other, otherFolder).Sessions)
				}
			}
			assert.Equal(t, []string{ownerKey(feedConv, "msg_1")}, g.keys())
			assert.Equal(t, []string{ownerFolder}, g.strings(`SELECT folder_path FROM agent_log_sessions`))
			assert.Equal(t, 2, g.exports(feedConv), "once per workbench")
		})
	}
}

// A row whose plugin never reported has no idle: it is read once while it
// runs, and once more when its program is gone.
func TestOpenCodeAnalyticsNoStateIsReadAgainAtTheEnd(t *testing.T) {
	g := newAnalyticsRig(t, script(docOf(feedConv, "", userMsg("msg_1", 0))))
	_, err := g.d.Exec(`UPDATE terminal_sessions SET agent_state = NULL, agent_state_at = NULL WHERE id = ?`, g.row)
	require.NoError(t, err)
	g.live[g.row] = true
	g.scan()
	g.scan()
	assert.Equal(t, 1, g.exports(feedConv))
	g.answers(script(docOf(feedConv, "", userMsg("msg_1", 0), answerMsg("msg_2", 10), userMsg("msg_3", 20))))
	g.scan()
	assert.Zero(t, g.exports(feedConv))
	delete(g.live, g.row)
	g.scan()
	g.scan()
	assert.Equal(t, 1, g.exports(feedConv))
	assert.Equal(t, "msg_3", g.cursor(feedConv).LastMessageID)
	assert.Len(t, g.keys(), 3)
}

// An import that could not move the last message or idle_at moved the cursor
// all the same: another scan that began from the same one writes nothing.
func TestOpenCodeAnalyticsLostRaceToPartialImport(t *testing.T) {
	g := newAnalyticsRig(t, script(docOf(feedConv, "", answerMsg("msg_1", 10, spawnItem("call_1", "ses_0001", 11))),
		docOf("ses_0001", feedConv, workingMsg("msg_1", 12))))
	g.live[g.row] = true
	var inner *agentlog.Result
	g.calls = func() { g.calls = nil; inner = g.scan() }
	outer := g.scan()
	require.NotNil(t, inner)
	assert.Positive(t, inner.EventsWritten)
	require.Empty(t, g.cursor(feedConv).LastMessageID)
	require.Empty(t, g.cursor(feedConv).IdleAt)
	assert.Zero(t, outer.EventsWritten)
	assert.Zero(t, outer.FailedFiles)
}

// longDoc is more than one slice, with an answer of nine rows across the
// thousandth.
func longDoc() string {
	var messages []string
	add := func(n int) {
		for range n {
			i := len(messages)
			messages = append(messages, userMsg(fmt.Sprintf("msg_%04d", i), i))
		}
	}
	add(997)
	var tools []string
	for i := range 4 {
		tools = append(tools, toolItem(fmt.Sprint("call_", i), "shell", "completed", 997, `{"command":"git status"}`, `{"exit":0}`))
	}
	messages = append(messages, answerMsg("msg_0997", 997, tools...))
	add(200)
	return docOf(feedConv, "", append(messages, idleMsg("msg_9999", 2000, "succeeded"))...)
}

// rows is dump without the cursors, whose times and revisions tell how the
// rows came in.
func (g *analyticsRig) rows() string {
	g.t.Helper()
	before, rest, ok := strings.Cut(g.dump(), "agent_log_cursors\n")
	require.True(g.t, ok)
	_, after, _ := strings.Cut(rest, "agent_log_daily\n")
	return before + after
}

// A long conversation is stored in slices. One the database refuses leaves
// the ones before it, and the next scan goes on from there to the same rows.
func TestOpenCodeAnalyticsSlicesResume(t *testing.T) {
	whole := newAnalyticsRig(t, script(longDoc()))
	assert.Equal(t, 1202, whole.scan().EventsWritten)

	g := newAnalyticsRig(t, script(longDoc()))
	_, err := g.al.Exec(`CREATE TRIGGER refuse BEFORE INSERT ON agent_log_events WHEN NEW.key LIKE '%/msg_1100'
		BEGIN SELECT RAISE(ABORT, 'refused'); END`)
	require.NoError(t, err)
	res := g.scan()
	assert.Equal(t, 1, res.FailedFiles)
	assert.Equal(t, 997, res.EventsWritten)
	assert.Len(t, g.keys(), 997, "cut between messages, never inside one")
	assert.Equal(t, "msg_0996", g.cursor(feedConv).LastMessageID)
	assert.Empty(t, g.cursor(feedConv).IdleAt)
	_, err = g.al.Exec(`DROP TRIGGER refuse`)
	require.NoError(t, err)

	assert.Equal(t, 205, g.scan().EventsWritten)
	assert.Equal(t, whole.rows(), g.rows())
	assert.Equal(t, whole.cursor(feedConv).IdleAt, g.cursor(feedConv).IdleAt)
	assert.Equal(t, "msg_9999", g.cursor(feedConv).LastMessageID)
	g.scan()
	assert.Equal(t, 2, g.exports(feedConv))
}

// Another scan that moves the cursor between two slices ends this one.
func TestOpenCodeAnalyticsRaceLostBetweenSlices(t *testing.T) {
	g := newAnalyticsRig(t, script(longDoc()))
	_, err := g.al.Exec(`CREATE TRIGGER other AFTER INSERT ON agent_log_events WHEN NEW.key LIKE '%/msg_0000'
		BEGIN UPDATE agent_log_cursors SET revision = revision + 1; END`)
	require.NoError(t, err)
	res := g.scan()
	assert.Zero(t, res.FailedFiles)
	assert.Equal(t, 997, res.EventsWritten)
	assert.Len(t, g.keys(), 997)
	assert.Equal(t, "msg_0996", g.cursor(feedConv).LastMessageID)
	assert.Empty(t, g.cursor(feedConv).IdleAt)
	assert.Equal(t, 205, g.scan().EventsWritten)
}

// A sub-agent that goes on working does not make every scan export it and
// the conversation again.
func TestOpenCodeAnalyticsWaitsForWorkingSubagent(t *testing.T) {
	g := newAnalyticsRig(t, script(docOf(feedConv, "", userMsg("msg_1", 0), answerMsg("msg_2", 10, spawnItem("call_1", "ses_0001", 11)), idleMsg("msg_3", 20, "succeeded")),
		docOf("ses_0001", feedConv, userMsg("msg_1", 12), workingMsg("msg_2", 13))))
	g.live[g.row] = true
	read := 0
	scan := func(want int, why string) {
		t.Helper()
		assert.False(t, g.scan().Incomplete)
		read += want
		assert.Equal(t, read, g.exports(feedConv), why)
		assert.Equal(t, read, g.exports("ses_0001"), why)
	}
	scan(1, "never read")
	g.now = g.now.Add(childRetryEvery - time.Millisecond)
	scan(0, "nothing says it is done")
	g.now = g.now.Add(time.Millisecond)
	scan(1, "a last look after the interval")
	scan(0, "and again none")
	g.state(g.row, "waiting", idleAt.Add(time.Second))
	scan(1, "a newer idle")
	scan(0, "read at that idle")
	delete(g.live, g.row)
	scan(1, "the program is gone")
	assert.Equal(t, "msg_3", g.cursor(feedConv).LastMessageID)
	scan(0, "settled")
}

// What the budget held back, or a failure, is read by the next scan.
func TestOpenCodeAnalyticsOnlyWorkingSubagentIsWaitedFor(t *testing.T) {
	docs := []string{docOf(feedConv, "", answerMsg("msg_1", 10, spawnItem("call_1", "ses_0001", 11), spawnItem("call_2", "ses_0002", 12))),
		docOf("ses_0001", feedConv, workingMsg("msg_1", 13)), docOf("ses_0002", feedConv, workingMsg("msg_1", 14))}
	t.Run("budget", func(t *testing.T) {
		g := newAnalyticsRig(t, script(docs...))
		g.live[g.row] = true
		g.slow()
		require.True(t, g.scan().Incomplete)
		g.scan()
		assert.Equal(t, []int{2, 1, 1}, []int{g.exports(feedConv), g.exports("ses_0001"), g.exports("ses_0002")})
	})
	t.Run("failure", func(t *testing.T) {
		s := script(docs...)
		s[argvOf("ses_0002")] = opencodetest.Step{Exit: 1}
		g := newAnalyticsRig(t, s)
		g.live[g.row] = true
		require.Equal(t, 1, g.scan().FailedFiles)
		g.scan()
		assert.Equal(t, 2, g.exports("ses_0002"))
	})
}

// A sub-agent below the depth the report reads is counted, not read, and
// holds nothing back.
func TestOpenCodeAnalyticsTooDeepSubagentIsCounted(t *testing.T) {
	g := newAnalyticsRig(t, script(chainOf(10)...))
	res := g.scan()
	assert.Equal(t, map[string]int{"opencode:subagent-too-deep": 1}, res.UnknownRecords)
	assert.False(t, res.Incomplete)
	assert.Equal(t, 1, g.exports(chainID(8)))
	assert.Zero(t, g.exports(chainID(9)))
	assert.NotContains(t, g.strings(`SELECT agent_id FROM agent_log_subagents`), chainID(9))
	assert.Empty(t, g.scan().UnknownRecords)
	assert.Equal(t, 1, g.exports(feedConv))
}

// Neither a sub-agent that always fails nor the time one was found at work
// keeps that one from being read when it is done, one export a scan.
func TestOpenCodeAnalyticsFailingSubagentStarvesNone(t *testing.T) {
	for name, change := range map[string]func(*analyticsRig){
		"the root is idle again": func(g *analyticsRig) { g.state(g.row, "waiting", idleAt.Add(time.Second)) },
		"the program ended":      func(g *analyticsRig) { delete(g.live, g.row) },
		"the interval is over":   func(g *analyticsRig) { g.now = g.now.Add(childRetryEvery) },
	} {
		t.Run(name, func(t *testing.T) {
			answers := func(child string) opencodetest.Script {
				s := script(docOf(feedConv, "", answerMsg("msg_1", 10, spawnItem("call_1", "ses_0001", 11), spawnItem("call_2", "ses_0002", 12))),
					docOf("ses_0001", feedConv, child))
				s[argvOf("ses_0002")] = opencodetest.Step{Exit: 1}
				return s
			}
			g := newAnalyticsRig(t, answers(workingMsg("msg_1", 13)))
			g.live[g.row] = true
			g.scan()
			require.NotEmpty(t, g.cursor("ses_0001").WaitingAt)
			g.answers(answers(answerMsg("msg_1", 13) + "," + idleMsg("msg_2", 20, "succeeded")))
			g.slow()
			change(g)
			for range 2 {
				g.scan()
			}
			assert.Contains(t, g.keys(), callKey("ses_0001", "msg_1"))
			assert.NotEmpty(t, g.cursor("ses_0001").IdleAt)
			assert.Equal(t, 1, g.exports("ses_0001"))
		})
	}
}

// Sub-agents named here but started by another conversation are asked for
// once: they hold nobody back, and their own root still brings their rows.
func TestOpenCodeAnalyticsForeignParent(t *testing.T) {
	const own, x1, x2, sibling = "ses_0009", "ses_0001", "ses_0002", "ses_0003"
	names := func(ids ...string) string {
		var items []string
		for i, id := range ids {
			items = append(items, spawnItem(fmt.Sprint("call_", i), id, 11+i))
		}
		return answerMsg("msg_1", 10, items...)
	}
	child := func(id, parent string) string {
		return docOf(id, parent, answerMsg("msg_1", 15), idleMsg("msg_2", 20, "succeeded"))
	}
	t.Run("another row's", func(t *testing.T) {
		g := newAnalyticsRig(t, script(docOf(feedConv, "", names(x1, x2, sibling)), docOf(own, "", names(x1, x2)),
			child(x1, own), child(x2, own), child(sibling, feedConv)))
		g.slow()
		for range 3 {
			g.scan()
		}
		assert.Contains(t, g.keys(), callKey(sibling, "msg_1"))
		assert.NotEmpty(t, g.cursor(feedConv).IdleAt)
		assert.Equal(t, []int{1, 1, 1}, []int{g.exports(x1), g.exports(x2), g.exports(sibling)})
		assert.NotContains(t, g.keys(), callKey(x1, "msg_1"))

		g.state(g.addRow(own), "waiting", idleAt)
		for range 2 {
			g.scan()
		}
		assert.Equal(t, []string{x1, x2}, g.strings(`SELECT agent_id FROM agent_log_events WHERE session_uuid = 'ses_0009' AND agent_id <> '' ORDER BY 1`))
		assert.NotEmpty(t, g.cursor(own).IdleAt)
	})
	t.Run("a sibling's", func(t *testing.T) {
		answers := func() opencodetest.Script {
			return script(docOf(feedConv, "", names(x1, x2)),
				docOf(x1, feedConv, names(sibling), idleMsg("msg_2", 20, "succeeded")),
				docOf(x2, feedConv, names(sibling), idleMsg("msg_2", 20, "succeeded")), child(sibling, x2))
		}
		failing := answers()
		failing[argvOf(sibling)] = opencodetest.Step{Exit: 1}
		g := newAnalyticsRig(t, failing)
		g.scan()
		for _, id := range []string{feedConv, x1, x2} { // whose it is, is not known yet
			assert.Empty(t, g.cursor(id).IdleAt, id)
		}
		g.answers(answers())
		g.scan()
		assert.Contains(t, g.keys(), callKey(sibling, "msg_1"))
		assert.NotEmpty(t, g.cursor(feedConv).IdleAt)
	})
}

// A conversation open in a row that runs is not read again for an older row
// that ended, whose end is not the end of its sub-agent.
func TestOpenCodeAnalyticsNewestRowDecides(t *testing.T) {
	g := newAnalyticsRig(t, script(docOf(feedConv, "", answerMsg("msg_1", 10, spawnItem("call_1", "ses_0001", 11))),
		docOf("ses_0001", feedConv, workingMsg("msg_1", 12))))
	g.live[g.row] = true
	g.state(g.addRow(feedConv), "waiting", idleAt.Add(-time.Minute))
	for range 2 {
		g.scan()
		assert.Equal(t, 1, g.exports("ses_0001"))
		assert.Equal(t, []string{"-"}, g.strings(`SELECT COALESCE(finished, '-') FROM agent_log_subagents`))
		assert.Empty(t, g.cursor("ses_0001").IdleAt)
	}
}
