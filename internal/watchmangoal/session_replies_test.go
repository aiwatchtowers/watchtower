package watchmangoal

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/tools"
)

// wrote is a reader of these replies, one a minute, oldest first.
func wrote(texts ...string) RepliesFunc {
	return func(context.Context, int64) ([]Reply, error) {
		out := make([]Reply, 0, len(texts))
		for i, text := range texts {
			out = append(out, Reply{At: testNow.Add(time.Duration(i) * time.Minute), Text: text})
		}
		return out, nil
	}
}

// lastReplies makes f what the turns read, until the test ends.
func lastReplies(t *testing.T, f RepliesFunc) {
	t.Helper()
	prev := SessionReplies
	SessionReplies = f
	t.Cleanup(func() { SessionReplies = prev })
}

func callReplies(t *testing.T, d *db.DB, read RepliesFunc, b tools.Binding, args string) (sessionReplies, error) {
	t.Helper()
	reg := tools.New(d)
	for _, tl := range ReadTools(ChatDeps{Replies: read}) {
		require.NoError(t, reg.Register(tl))
	}
	res, err := reg.CallRead(context.Background(), sessionRepliesName, json.RawMessage(args), b)
	if err != nil {
		return sessionReplies{}, err
	}
	out, ok := res.(sessionReplies)
	require.True(t, ok, "%T", res)
	return out, nil
}

// logged is what the standard logger gets until the test ends.
func logged(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })
	return &buf
}

func goalBinding(wb, goal int64) tools.Binding {
	return tools.Binding{Surface: ChatSurface, ConversationID: 1, WorkbenchID: wb,
		ContextType: db.WatchmanGoalContextType, ContextID: fmt.Sprint(goal)}
}

// The fence itself is the MCP server's, for every read:
// internal/mcp TestResultsFenced_SessionReplies.
func TestSessionReplies_NewestFirstCutAndFenced(t *testing.T) {
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	s := newSession(t, d, wb, "claude", goal)
	b := goalBinding(wb, goal)
	read := wrote("one", "two", "three", strings.Repeat("я", 3000))

	got, err := callReplies(t, d, read, b, fmt.Sprintf(`{"session_id":%d}`, s))
	require.NoError(t, err)
	require.Len(t, got.Replies, 3, "the default")
	assert.Equal(t, 2000, utf8.RuneCountInString(got.Replies[0].Text))
	assert.True(t, strings.HasPrefix(got.Replies[0].Text, "яя"))
	assert.Equal(t, "three", got.Replies[1].Text)
	assert.Equal(t, "two", got.Replies[2].Text)
	assert.True(t, testNow.Add(2*time.Minute).Equal(got.Replies[1].At))
	assert.Empty(t, got.Note)

	got, err = callReplies(t, d, read, b, fmt.Sprintf(`{"session_id":%d,"limit":5}`, s))
	require.NoError(t, err)
	assert.Len(t, got.Replies, 4, "all there are")

	for _, args := range []string{`{"session_id":%d,"limit":0}`, `{"session_id":%d,"limit":6}`, `{"session_id":%d,"limit":-1}`, `{"session_id":%d,"all":true}`} {
		_, err := callReplies(t, d, read, b, fmt.Sprintf(args, s))
		var verr *tools.ValidationError
		require.ErrorAs(t, err, &verr, args)
	}
	for _, tl := range ReadTools(ChatDeps{}) {
		assert.Equal(t, tools.AccessRead, tl.Access, "a read is what the server fences")
	}
}

// A secret goes before the cut, which could leave half of one.
func TestSessionReplies_SecretsAreRedactedBeforeTheCut(t *testing.T) {
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	s := newSession(t, d, wb, "claude", goal)
	token := "ghp_" + strings.Repeat("a1B2", 9)
	got, err := callReplies(t, d, wrote(strings.Repeat("x", 1985)+" "+token), goalBinding(wb, goal), fmt.Sprintf(`{"session_id":%d}`, s))
	require.NoError(t, err)
	assert.NotContains(t, got.Replies[0].Text, "ghp_")
	last, _, err := LastReplies(context.Background(), wrote(strings.Repeat("x", 285)+" "+token), []int64{s}, time.Minute, nil)
	require.NoError(t, err)
	assert.NotContains(t, last[s].Text, "ghp_")
}

func TestSessionReplies_OutsideTheGoalTreeRefused(t *testing.T) {
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	mine := newSession(t, d, wb, "claude", goal)
	other := newSession(t, d, wb, "claude", newTarget(t, d, wb, 0))
	reads := 0
	read := func(context.Context, int64) ([]Reply, error) {
		reads++
		return []Reply{{At: testNow, Text: "text"}}, nil
	}
	var verr *tools.ValidationError
	_, err := callReplies(t, d, read, goalBinding(wb, goal), fmt.Sprintf(`{"session_id":%d}`, other))
	require.ErrorAs(t, err, &verr)
	assert.Contains(t, err.Error(), fmt.Sprintf("session #%d is not in this goal's sessions", other))
	_, err = callReplies(t, d, read, goalBinding(wb, goal), `{"session_id":9999}`)
	require.ErrorAs(t, err, &verr)

	// A check-in reads only what Watchman has now, as session_work does.
	b := goalBinding(wb, goal)
	b.Unattended = true
	_, err = callReplies(t, d, read, b, fmt.Sprintf(`{"session_id":%d}`, mine))
	require.ErrorAs(t, err, &verr)
	assert.Contains(t, err.Error(), "not handed to Watchman")
	assert.Zero(t, reads, "nothing is read before the refusal")
	arm(t, d, mine, "cli")
	_, err = callReplies(t, d, read, b, fmt.Sprintf(`{"session_id":%d}`, mine))
	require.NoError(t, err)
	assert.Equal(t, 1, reads)
}

func TestSessionReplies_NoTranscriptIsNotAnError(t *testing.T) {
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	s := newSession(t, d, wb, "claude", goal)
	arm(t, d, s, "cli")
	conv := goalChat(t, d, goal)
	for name, read := range map[string]RepliesFunc{
		"no transcript yet": wrote(),
		"only blank text":   wrote("  \n"),
		"no reader":         nil,
		"the read failed":   func(context.Context, int64) ([]Reply, error) { return nil, errors.New("open /secret/path: gone") },
	} {
		t.Run(name, func(t *testing.T) {
			toolLog := logged(t)
			got, err := callReplies(t, d, read, goalBinding(wb, goal), fmt.Sprintf(`{"session_id":%d}`, s))
			require.NoError(t, err)
			assert.Equal(t, fmt.Sprintf("no reply text can be read for #%d", s), got.Note)
			assert.Empty(t, got.Replies)
			assert.NotContains(t, toolLog.String(), "secret", "ids only (FILES-01)")
			assert.Equal(t, name == "the read failed", strings.Contains(toolLog.String(), fmt.Sprintf("session %d", s)))

			lastReplies(t, read)
			var lines []string
			_, prompt, _, err := composeAt(context.Background(), d, conv, "t1", "Hi", 0, false, true, testNow, nil,
				func(f string, a ...any) { lines = append(lines, fmt.Sprintf(f, a...)) })
			require.NoError(t, err)
			assert.NotContains(t, prompt, `"last_reply"`)
			assert.NotContains(t, strings.Join(lines, "\n"), "secret", "ids only (FILES-01)")
		})
	}
}

// A session taken back while its text is read is refused as before the read:
// the owner's Take back wins.
func TestSessionReplies_TakenBackDuringTheRead(t *testing.T) {
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	s := newSession(t, d, wb, "claude", goal)
	arm(t, d, s, "cli")
	b := goalBinding(wb, goal)
	b.Unattended = true
	got, err := callReplies(t, d, func(context.Context, int64) ([]Reply, error) {
		exec(t, d, `DELETE FROM watchman_arming`)
		return []Reply{{At: testNow, Text: "mine again"}}, nil
	}, b, fmt.Sprintf(`{"session_id":%d}`, s))
	var verr *tools.ValidationError
	require.ErrorAs(t, err, &verr)
	assert.Contains(t, err.Error(), "not handed to Watchman")
	assert.Empty(t, got.Replies)
}

// A read that ignores its ctx and ends after the limit is not an answer.
func TestSessionReplies_ALateReadIsDropped(t *testing.T) {
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	s := newSession(t, d, wb, "claude", goal)
	out := logged(t)
	synctest.Test(t, func(t *testing.T) {
		got, err := callReplies(t, d, func(context.Context, int64) ([]Reply, error) {
			time.Sleep(RepliesFor + time.Second)
			return []Reply{{At: testNow, Text: "too late"}}, nil
		}, goalBinding(wb, goal), fmt.Sprintf(`{"session_id":%d}`, s))
		require.NoError(t, err)
		assert.Empty(t, got.Replies)
		assert.Equal(t, fmt.Sprintf("no reply text can be read for #%d", s), got.Note)
	})
	assert.Contains(t, out.String(), fmt.Sprintf("session %d", s))
}

// Both providers get the same system prompt: Go composes it once.
func TestWatchmanPrompt_SessionRepliesRule(t *testing.T) {
	const read = "Read a session's answer with `session_replies`."
	const never = "Never ask the owner to paste a session's text. Never tell the owner to open a session you hold."
	d, wb, goal := armedGoal(t, 0)
	arm(t, d, newSession(t, d, wb, "claude", goal), "cli")
	conv := goalChat(t, d, goal)
	system, _, _, err := composeAt(context.Background(), d, conv, "t1", "Hi", 0, false, true, testNow, nil, t.Logf)
	require.NoError(t, err)
	assert.Contains(t, system, read)
	assert.Contains(t, system, never)
	checkin, _ := checkinPrompt(t, d, conv, true)
	assert.Contains(t, checkin, read)
	assert.Contains(t, checkin, never)
	noTools, _, _, err := composeAt(context.Background(), d, conv, "t1", "Hi", 0, false, false, testNow, nil, t.Logf)
	require.NoError(t, err)
	assert.NotContains(t, noTools, "session_replies")
	assert.Contains(t, noTools, never, "a turn without tools is not to ask for it either")
	assert.Contains(t, noTools, "last_reply", "the field is explained in every turn")
}

func TestWatchmanData_LastReplyPerArmedSession(t *testing.T) {
	d, wb, goal := goalWithLeaves(t, 0) // each session armed by itself
	mustSet(t, d, goal, 0, "a")
	first, second, silent := newSession(t, d, wb, "claude", goal), newSession(t, d, wb, "claude", goal), newSession(t, d, wb, "claude", goal)
	notArmed := newSession(t, d, wb, "claude", goal)
	for _, s := range []int64{first, second, silent} {
		arm(t, d, s, "cli")
	}
	lastReplies(t, func(_ context.Context, id int64) ([]Reply, error) {
		switch id {
		case first:
			return []Reply{{At: testNow, Text: "old"}, {At: testNow.Add(time.Minute), Text: strings.Repeat("я", 400)}}, nil
		case second:
			return []Reply{{At: testNow, Text: "All merged."}}, nil
		case notArmed:
			t.Error("a session that is not armed was read")
		}
		return nil, errors.New("gone")
	})
	conv := goalChat(t, d, goal)
	check := func(data goalData) {
		t.Helper()
		got := map[int64]*Reply{}
		for _, s := range data.Sessions {
			got[s.ID] = s.LastReply
		}
		require.Contains(t, got, silent)
		assert.Nil(t, got[silent])
		require.NotNil(t, got[first])
		assert.Equal(t, 300, utf8.RuneCountInString(got[first].Text))
		assert.True(t, testNow.Add(time.Minute).Equal(got[first].At))
		require.NotNil(t, got[second])
		assert.Equal(t, "All merged.", got[second].Text)
	}
	_, prompt, _, err := composeAt(context.Background(), d, conv, "t1", "Hi", 0, false, true, testNow, nil, t.Logf)
	require.NoError(t, err)
	check(dataOf(t, prompt))
	_, data := checkinPrompt(t, d, conv, true)
	check(data)
}

// A session taken back while its reply was read is not Watchman's to quote.
func TestWatchmanData_LastReplyOfATakenBackSession(t *testing.T) {
	d, wb, goal := armedGoal(t, 0)
	s := newSession(t, d, wb, "claude", goal)
	arm(t, d, s, "cli")
	conv := goalChat(t, d, goal)
	lastReplies(t, func(context.Context, int64) ([]Reply, error) {
		exec(t, d, `DELETE FROM watchman_arming`)
		return []Reply{{At: testNow, Text: "mine again"}}, nil
	})
	_, prompt, _, err := composeAt(context.Background(), d, conv, "t1", "Hi", 0, false, true, testNow, nil, t.Logf)
	require.NoError(t, err)
	assert.NotContains(t, prompt, "mine again")
}

// The reads share one limit; its end leaves the rest out and says so, and an
// ended turn is an error.
func TestLastReplies_ShareALimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reads := 0
		slow := func(ctx context.Context, _ int64) ([]Reply, error) {
			reads++
			select {
			case <-time.After(2 * time.Second):
				return []Reply{{At: testNow, Text: "ok"}}, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		var lines []string
		logf := func(f string, a ...any) { lines = append(lines, fmt.Sprintf(f, a...)) }
		got, unread, err := LastReplies(t.Context(), slow, []int64{1, 2, 3}, 3*time.Second, logf)
		require.NoError(t, err)
		assert.Len(t, got, 1)
		assert.Contains(t, got, int64(1))
		assert.Equal(t, []int64{2, 3}, unread)
		assert.Equal(t, 2, reads, "none starts after the limit")
		require.Len(t, lines, 2)
		assert.Contains(t, lines[0], "session 2 ")

		// A reader that ignores its ctx: what it brings late is not used.
		reads = 0
		got, unread, err = LastReplies(t.Context(), func(context.Context, int64) ([]Reply, error) {
			reads++
			time.Sleep(4 * time.Second)
			return []Reply{{At: testNow, Text: "too late"}}, nil
		}, []int64{1, 2}, 3*time.Second, nil)
		require.NoError(t, err)
		assert.Empty(t, got)
		assert.Equal(t, []int64{1, 2}, unread)
		assert.Equal(t, 1, reads)

		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, _, err = LastReplies(ctx, slow, []int64{1}, 3*time.Second, nil)
		require.ErrorIs(t, err, context.Canceled)
	})
}
