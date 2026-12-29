package watchmangoal

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// underControlLines are the "Under control" lines in goal's chat, oldest first.
func underControlLines(t *testing.T, d *db.DB, goal int64) []string {
	t.Helper()
	rows, err := d.Query(`SELECT m.text FROM chat_messages m JOIN chat_conversations c ON c.id = m.conversation_id
		WHERE c.context_type = ? AND c.context_id = CAST(? AS TEXT) AND m.client_key LIKE ? ORDER BY m.id`,
		db.WatchmanGoalContextType, goal, db.WatchmanChatKeyPrefix+"under-control-%")
	require.NoError(t, err)
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var text string
		require.NoError(t, rows.Scan(&text))
		lines = append(lines, text)
	}
	require.NoError(t, rows.Err())
	return lines
}

// goalWithLeaves is a goal target with n open leaves under it.
func goalWithLeaves(t *testing.T, n int) (d *db.DB, wb, goal int64) {
	t.Helper()
	d, wb = board(t)
	goal = newTarget(t, d, wb, 0)
	for i := 0; i < n; i++ {
		newTarget(t, d, wb, goal)
	}
	return d, wb, goal
}

// armedGoal is goalWithLeaves with a goal set on the target and the target
// armed, as the line needs.
func armedGoal(t *testing.T, n int) (d *db.DB, wb, goal int64) {
	t.Helper()
	d, wb, goal = goalWithLeaves(t, n)
	mustSet(t, d, goal, 0, "a")
	_, err := d.ArmWatchman(db.WatchmanArming{Scope: "target", RefID: goal, ArmedAt: testNow, ArmedBy: "desktop"})
	require.NoError(t, err)
	return d, wb, goal
}

func writeUnderControl(t *testing.T, d *db.DB, goal int64) []string {
	t.Helper()
	require.NoError(t, WriteUnderControl(context.Background(), d, goal))
	return underControlLines(t, d, goal)
}

func rowsOf(text string) int {
	return strings.Count(text, "\n- ")
}

func TestUnderControl_TwelveLeaves(t *testing.T) {
	d, wb, goal := armedGoal(t, 0)
	statuses := map[string]int{"todo": 6, "in_progress": 3, "in_review": 2, "blocked": 1, "done": 1, "dismissed": 1}
	for status, n := range statuses {
		for i := 0; i < n; i++ {
			exec(t, d, `UPDATE targets SET status = ? WHERE id = ?`, status, newTarget(t, d, wb, goal))
		}
	}
	lines := writeUnderControl(t, d, goal)
	require.Len(t, lines, 1)
	assert.True(t, strings.HasPrefix(lines[0], "**Under control** · 12 tasks\n"), lines[0])
	assert.Equal(t, 12, rowsOf(lines[0]))
	rows := map[string]int{}
	for _, row := range strings.Split(lines[0], "\n") {
		if status, ok := strings.CutPrefix(row, "- board item — "); ok {
			rows[status]++
		}
	}
	assert.Equal(t, map[string]int{"todo": 6, "in_progress": 3, "in_review": 2, "blocked": 1}, rows)
	assert.NotContains(t, lines[0], "— done")
	assert.NotContains(t, lines[0], "— dismissed")
	assert.NotContains(t, lines[0], "more on the board")
}

func TestUnderControl_EightyLeaves(t *testing.T) {
	d, _, goal := armedGoal(t, 80)
	lines := writeUnderControl(t, d, goal)
	require.Len(t, lines, 1)
	assert.True(t, strings.HasPrefix(lines[0], "**Under control** · 80 tasks\n"), lines[0])
	assert.Equal(t, 50, rowsOf(lines[0]))
	// A blank line, or the sentence would continue the last list item.
	assert.True(t, strings.HasSuffix(lines[0], "\n\nand 30 more on the board"), lines[0])
}

func TestUnderControl_NoLeavesNoLine(t *testing.T) {
	// The goal target alone is not a task under it.
	d, _, goal := armedGoal(t, 0)
	assert.Empty(t, writeUnderControl(t, d, goal))
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM chat_conversations`), "no chat is made for nothing")
}

func TestUnderControl_OncePerChange(t *testing.T) {
	d, wb, goal := armedGoal(t, 2)
	require.Len(t, writeUnderControl(t, d, goal), 1)
	require.Len(t, writeUnderControl(t, d, goal), 1)
	newTarget(t, d, wb, goal)
	lines := writeUnderControl(t, d, goal)
	require.Len(t, lines, 2)
	assert.True(t, strings.HasPrefix(lines[1], "**Under control** · 3 tasks\n"), lines[1])
}

func TestUnderControl_OneLeaf(t *testing.T) {
	d, _, goal := armedGoal(t, 1)
	lines := writeUnderControl(t, d, goal)
	require.Len(t, lines, 1)
	assert.Equal(t, "**Under control** · 1 task\n\n- board item — todo", lines[0])
}

func TestUnderControl_TitleIsCutAndEscaped(t *testing.T) {
	for title, want := range map[string]string{
		"# a *b* _c_ [d](e) `f` <g> ~h~ | & \\": "\\# a \\*b\\* \\_c\\_ \\[d\\](e) \\`f\\` \\<g\\> \\~h\\~ \\| \\& \\\\",
		"- nested":                              "\\- nested",
		"+ nested":                              "\\+ nested",
		"12. step":                              "12\\. step",
		"3) step":                               "3\\) step",
		"two\nlines":                            "two lines",
		"v1.2 is fine - so is this":             "v1.2 is fine - so is this",
		strings.Repeat("я", 100):                strings.Repeat("я", 79) + "…",
		fmt.Sprintf("%s*", strings.Repeat("a", 79)): strings.Repeat("a", 79) + "\\*",
	} {
		got := UnderControlText([]db.Target{{Text: title, Status: "todo"}})
		assert.Equal(t, "**Under control** · 1 task\n\n- "+want+" — todo", got, "title %q", title)
	}
}

func TestUnderControl_KeyIgnoresOrder(t *testing.T) {
	leaves := []db.Target{{ID: 3}, {ID: 1}, {ID: 2}}
	reversed := []db.Target{{ID: 2}, {ID: 1}, {ID: 3}}
	assert.Equal(t, underControlKey(leaves), underControlKey(reversed))
	assert.NotEqual(t, underControlKey(leaves), underControlKey(leaves[:2]))
}

func TestUnderControl_TakenBackNoLine(t *testing.T) {
	d, wb, goal := goalWithLeaves(t, 0)
	session := newSession(t, d, wb, "claude", goal)
	deps, _ := fakeDeps(d)
	r := request(session)
	r.TargetID = goal
	_, err := HandOver(context.Background(), deps, r)
	require.NoError(t, err)
	_, err = TakeBack(context.Background(), deps, session, "owner_ui")
	require.NoError(t, err)
	newTarget(t, d, wb, goal)
	assert.Empty(t, writeUnderControl(t, d, goal))
}

func TestHandOver_ArmedSessionWritesNoSecondList(t *testing.T) {
	d, wb, goal := goalWithLeaves(t, 2)
	session := newSession(t, d, wb, "claude", goal)
	deps, _ := fakeDeps(d)
	r := request(session)
	r.TargetID = goal
	first, err := HandOver(context.Background(), deps, r)
	require.NoError(t, err)
	require.Len(t, underControlLines(t, d, goal), 1)
	newTarget(t, d, wb, goal)
	r.Revision = first.Goal.Revision
	second, err := HandOver(context.Background(), deps, r)
	require.NoError(t, err)
	require.False(t, second.New)
	assert.Len(t, underControlLines(t, d, goal), 1)
}

func TestHandOver_WritesTheUnderControlLine(t *testing.T) {
	d, wb, goal := goalWithLeaves(t, 2)
	session := newSession(t, d, wb, "claude", goal)
	deps, _ := fakeDeps(d)
	r := request(session)
	r.TargetID = goal
	res, err := HandOver(context.Background(), deps, r)
	require.NoError(t, err)
	require.True(t, res.New)
	lines := underControlLines(t, d, goal)
	require.Len(t, lines, 1)
	assert.True(t, strings.HasPrefix(lines[0], "**Under control** · 2 tasks\n"), lines[0])
}

func TestHandOver_FailureOfTheLineKeepsTheHandOver(t *testing.T) {
	d, wb, goal := goalWithLeaves(t, 2)
	session := newSession(t, d, wb, "claude", goal)
	exec(t, d, `CREATE TRIGGER refuse BEFORE INSERT ON chat_messages
		WHEN NEW.client_key LIKE '%under-control-%' BEGIN SELECT RAISE(ABORT, 'refused'); END`)
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	deps, syncs := fakeDeps(d)
	r := request(session)
	r.TargetID = goal
	res, err := HandOver(context.Background(), deps, r)
	require.NoError(t, err)
	assert.True(t, res.New)
	assert.True(t, res.Told)
	assert.Equal(t, 1, *syncs)
	assert.Equal(t, "desktop", armedBy(t, d, session))
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM chat_messages`), "the hand-over's own line stays")
	assert.Empty(t, underControlLines(t, d, goal))
	assert.Contains(t, logged.String(), "refused")
}
