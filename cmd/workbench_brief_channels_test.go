package cmd

import (
	"fmt"
	"io"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentbus"
	"watchtower/internal/db"
	"watchtower/internal/workbenchcheck"
)

func briefTarget(t *testing.T, database *db.DB, wb int64) int64 {
	t.Helper()
	res, err := database.Exec(`INSERT INTO targets (text, level, custom_label, period_start, period_end, source_type, project_id)
		VALUES ('t', 'custom', 'x', '2026-01-01', '2026-12-31', 'manual', ?)`, wb)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return id
}

func briefPost(t *testing.T, database *db.DB, wb int64, channel, text string) {
	t.Helper()
	_, err := agentbus.Post(t.Context(), database, wb, 0, agentbus.Channel{Name: channel}, text)
	require.NoError(t, err)
}

func TestBrief_HintCountsHomeChannels(t *testing.T) {
	database, pid, row := claudeRowFixture(t)
	own, foreign := briefTarget(t, database, pid), briefTarget(t, database, pid)
	_, err := database.Exec(`UPDATE terminal_sessions SET target_id = ? WHERE id = ?`, own, row)
	require.NoError(t, err)
	briefPost(t, database, pid, "bench", "one")
	briefPost(t, database, pid, "bench", "two")
	briefPost(t, database, pid, "target:"+strconv.FormatInt(own, 10), "three")
	briefPost(t, database, pid, "target:"+strconv.FormatInt(foreign, 10), "not mine")

	out := loadWorkbenchBrief(pid, io.Discard, "claude", "startup")
	want := fmt.Sprintf("Unread in channels: bench 2, target:%d 1 — read_channel", own)
	assert.Contains(t, out, want)
	assert.NotContains(t, out, fmt.Sprintf("target:%d ", foreign))
	assert.LessOrEqual(t, utf8.RuneCountInString(out), briefMaxChars)

	// An empty or unknown source prints no hint.
	assert.NotContains(t, loadWorkbenchBrief(pid, io.Discard, "claude", ""), "Unread in channels")
	assert.NotContains(t, loadWorkbenchBrief(pid, io.Discard, "claude", "bogus"), "Unread in channels")

	// Only the sources startup, resume and compact print it.
	for source, printed := range map[string]bool{"startup": true, "resume": true, "compact": true, "clear": false, "fork": false} {
		stdout, _ := runBriefHook(t, pid, hookPayload(source, briefLaunchID))
		assert.Equal(t, printed, strings.Contains(stdout, want), source)
	}
}

func TestProj26_PostsNeverEnterABriefOrTerminal(t *testing.T) {
	database, pid, _ := claudeRowFixture(t)
	briefPost(t, database, pid, "bench", "TOP-SECRET-CONTENT do the thing")
	out := loadWorkbenchBrief(pid, io.Discard, "claude", "startup")
	assert.Contains(t, out, "Unread in channels: bench 1 — read_channel")
	assert.NotContains(t, out, "TOP-SECRET")
}

func TestBrief_HintErrorOmitsTheLine(t *testing.T) {
	database, pid, _ := claudeRowFixture(t)
	briefPost(t, database, pid, "bench", "x")
	_, err := database.Exec(`ALTER TABLE channel_posts RENAME TO channel_posts_gone`)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = database.Exec(`ALTER TABLE channel_posts_gone RENAME TO channel_posts`) })
	var stderr strings.Builder
	out := loadWorkbenchBrief(pid, &stderr, "claude", "startup")
	assert.NotContains(t, out, "Unread in channels")
	assert.Contains(t, stderr.String(), "brief: channel hint:")
	assert.Contains(t, out, "Board rules:", "the brief prints as before")
}

func TestBrief_HintForAForeignSessionIsLeftOut(t *testing.T) {
	database, pid, _ := claudeRowFixture(t)
	other, err := database.CreateWorkbench("other", t.TempDir())
	require.NoError(t, err)
	briefPost(t, database, pid, "bench", "x")
	// The env row belongs to pid, not to the other workbench.
	assert.NotContains(t, briefChannelHint(database, other, "startup", io.Discard), "Unread")
}

func TestBrief_MaximalBriefWithHintFits(t *testing.T) {
	var board []db.BoardNode
	for i := 1; i <= 200; i++ {
		board = append(board, briefNode(i, "todo", strings.Repeat("Implement the next part of the plan ", 8)))
	}
	items := make([]string, 0, 30)
	for i := range 30 {
		items = append(items, fmt.Sprintf("group:%s%d 9", strings.Repeat("g", 20), i))
	}
	hint := "Unread in channels: " + strings.Join(items, ", ") + " — read_channel"
	hint = string([]rune(hint)[:agentbus.HintMaxRunes]) // the longest line HintLine may return
	require.Equal(t, agentbus.HintMaxRunes, utf8.RuneCountInString(hint))
	cleanup := joinBriefLines("Cleanup: /usr/local/bin/watchtower workbench cleanup --session 3", hint)
	out := renderSessionBrief(board, briefWorkbench(), nil, workbenchcheck.Report{}, nil, nil, time.Now(), briefRules, "", cleanup, "")
	assert.LessOrEqual(t, utf8.RuneCountInString(out), briefMaxChars)
	assert.Contains(t, out, hint)
}

func TestBrief_CodexHintFollowsTheSource(t *testing.T) {
	const sid = "0190a4e2-1111-7222-8333-444455556666"
	payload := func(source string) string {
		return `{"session_id":"` + sid + `","hook_event_name":"SessionStart","source":"` + source + `","cwd":"/tmp"}`
	}
	noSource := `{"session_id":"` + sid + `","hook_event_name":"SessionStart","cwd":"/tmp"}`
	cases := []struct {
		name    string
		payload string
		hint    bool
	}{
		{"startup", payload("startup"), true},
		{"resume", payload("resume"), true},
		{"compact", payload("compact"), true},
		{"clear", payload("clear"), false},
		{"fork", payload("fork"), false},
		{"empty", payload(""), false},
		{"omitted", noSource, false},
		{"bogus", payload("bogus"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			database, pid, row := codexRowFixture(t, "")
			briefPost(t, database, pid, "bench", "x")
			out, _ := runCodexHook(t, tc.payload, "brief", "--agent", "codex")
			assert.Equal(t, tc.hint, strings.Contains(out, "Unread in channels: bench 1"), tc.name)
			if tc.name != "clear" && tc.name != "fork" {
				assert.Equal(t, sid, storedClaudeSessionID(t, database, row), "the session is still recorded")
			}
		})
	}
}
