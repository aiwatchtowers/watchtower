package sessionfeed

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/harness"
)

const fakePulledID = harness.ID("fake-pulled")

// fakePulled is a module that reads its conversations itself: read and sub
// answer, afters records each call's cursor.
type fakePulled struct {
	read   func(ctx context.Context, c Conversation) (*Result, error)
	sub    *Result
	afters *[]*Cursor
}

func (fakePulled) ID() harness.ID       { return fakePulledID }
func (fakePulled) Info() harness.Info   { return harness.Info{Label: "Fake", DisplayName: "Fake"} }
func (fakePulled) Caps() harness.Caps   { return harness.Caps{} }
func (fakePulled) Setup() harness.Setup { return nil }

func (f fakePulled) ReadConversation(ctx context.Context, c Conversation, after *Cursor) (*Result, error) {
	*f.afters = append(*f.afters, after)
	return f.read(ctx, c)
}

func (f fakePulled) ReadSubagent(context.Context, Conversation, string) (*Result, error) {
	return f.sub, nil
}

func (fakePulled) LiveLines(Conversation) func([]byte) (LiveEvent, error) {
	return func(line []byte) (LiveEvent, error) {
		var l struct{ Ev, ID string }
		_ = json.Unmarshal(line, &l)
		at := time.Unix(1000, 0).UTC()
		switch l.Ev {
		case "turn":
			return LiveEvent{Known: true, At: at, TurnStart: true}, nil
		case "end":
			return LiveEvent{Known: true, At: at, TurnEnd: true}, nil
		case "start":
			return LiveEvent{Known: true, At: at, Start: &LiveAction{ID: l.ID, Tool: "Bash", Summary: "go test", StartedAt: at}}, nil
		case "done":
			return LiveEvent{Known: true, At: at, Done: l.ID}, nil
		case "agent":
			return LiveEvent{Known: true, At: at, Agent: &LiveAgent{StartedAt: at,
				Ref: SubagentRef{ToolUseID: "m:" + l.ID, AgentID: l.ID, Description: "look", Status: StatusRunning}}}, nil
		case "agent-done":
			return LiveEvent{Known: true, At: at, Agent: &LiveAgent{Ref: SubagentRef{ToolUseID: "m:" + l.ID, AgentID: l.ID, Status: StatusFinished}}}, nil
		case "agents-done":
			return LiveEvent{Known: true, At: at, Agents: []LiveAgent{
				{Ref: SubagentRef{ToolUseID: "m:c1", AgentID: "c1", Status: StatusFinished}},
				{Ref: SubagentRef{ToolUseID: "m:c2", AgentID: "c2", Status: StatusFinished}}}}, nil
		case "full":
			return LiveEvent{}, errors.New("the log is full")
		}
		return LiveEvent{}, nil
	}
}

func registerPulled(t *testing.T, f fakePulled) *[]*Cursor {
	t.Helper()
	f.afters = &[]*Cursor{}
	t.Cleanup(harness.RegisterTemporary(f))
	return f.afters
}

func TestCursorMarkRoundTrip(t *testing.T) {
	c := Cursor{Conv: "a:b", Offset: 5, Mark: "17.40.0.0"}
	got, err := ParseCursor(c.String())
	require.NoError(t, err)
	assert.Equal(t, c, got)
	assert.Equal(t, "a:5", Cursor{Conv: "a", Offset: 5}.String(), "a cursor without a mark is written as before")
	for _, s := range []string{"a:5@", "a:5@x y", "a:@1", "a:-1@1", "a:5@1@2"} {
		_, err := ParseCursor(s)
		assert.Error(t, err, s)
	}
}

// The module's own reader answers for its conversation: a missing file is
// no reason to skip it, the cursor carries its mark, and a read on from that
// cursor opens no new conversation.
func TestPulledFeedReadsThroughTheModule(t *testing.T) {
	ctx := context.WithValue(context.Background(), ctxKey{}, "own")
	afters := registerPulled(t, fakePulled{read: func(ctx context.Context, c Conversation) (*Result, error) {
		if ctx.Value(ctxKey{}) != "own" {
			return nil, errors.New("not the caller's context")
		}
		return &Result{Entries: []Entry{{ID: "e-" + c.AgentSessionID, Kind: KindAgent, Text: "hi", Conversation: c.AgentSessionID}}, Offset: 0, Mark: "9.0.7.1"}, nil
	}})
	missing := filepath.Join(t.TempDir(), "events.jsonl")
	convs := []Conversation{{AgentSessionID: "A", Path: missing, Harness: fakePulledID}, {AgentSessionID: "B", Path: missing, Harness: fakePulledID}}
	f, err := BuildContext(ctx, convs, nil, nil)
	require.NoError(t, err)
	require.Len(t, f.Entries, 3)
	assert.Equal(t, KindSeparator, f.Entries[1].Kind)
	assert.Equal(t, Cursor{Conv: "B", Mark: "9.0.7.1"}, f.Cursor)

	cur := f.Cursor
	f, _, err = BuildTailContext(ctx, convs, &cur, nil, "", 10)
	require.NoError(t, err)
	require.Len(t, f.Entries, 1, "no separator: the caller has this conversation already")
	assert.Equal(t, []*Cursor{nil, nil, &cur}, *afters)
}

type ctxKey struct{}

func TestPulledFeedOwnerTurnsNamesAPartialRead(t *testing.T) {
	registerPulled(t, fakePulled{read: func(context.Context, Conversation) (*Result, error) {
		return &Result{Entries: []Entry{{ID: "o", Kind: KindOwner, Text: "do it"}}, Partial: true}, nil
	}})
	turns, missing, err := OwnerTurnsContext(context.Background(), []Conversation{{AgentSessionID: "A", Path: "/x", Harness: fakePulledID}})
	require.NoError(t, err)
	assert.Len(t, turns, 1)
	assert.Equal(t, []string{"A"}, missing)
}

func TestPulledFeedLive(t *testing.T) {
	registerPulled(t, fakePulled{})
	path := filepath.Join(t.TempDir(), "events.jsonl")
	c := Conversation{AgentSessionID: "A", Path: path, Harness: fakePulledID}
	live := func(body string) (*Live, error) {
		require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
		return LiveOf(c, false, time.Unix(2000, 0))
	}
	turn := `{"ev":"turn"}` + "\n"
	l, err := live(turn + `{"ev":"agent","id":"c1"}` + "\n" + `{"ev":"start","id":"1"}` + "\n" + `{"ev":"done","id":"1"}` + "\n" + `{"ev":"start","id":"2"}` + "\n")
	require.NoError(t, err)
	require.NotNil(t, l.Current)
	assert.Equal(t, "2", l.Current.ID)
	assert.Equal(t, "1", l.Latest.ID)
	assert.Len(t, l.Steps, 2)
	require.Len(t, l.Agents, 1)
	assert.True(t, l.Agents[0].CanOpen)
	assert.Equal(t, "known", l.AgentsState)

	l, err = live(turn + `{"ev":"agent","id":"c1"}` + "\n" + `{"ev":"agent-done","id":"c1"}` + "\n" + `{"ev":"end"}` + "\n")
	require.NoError(t, err)
	assert.False(t, l.TurnActive)
	assert.Equal(t, StatusFinished, l.Agents[0].Ref.Status)
	assert.Equal(t, "look", l.Agents[0].Ref.Description, "the end of an agent keeps what its start said")

	l, err = live(turn + `{"ev":"agent","id":"c1"}` + "\n" + `{"ev":"agent","id":"c2"}` + "\n" + `{"ev":"agents-done"}` + "\n")
	require.NoError(t, err)
	require.Len(t, l.Agents, 2, "one line can tell of several agents")
	assert.Equal(t, StatusFinished, l.Agents[0].Ref.Status)
	assert.Equal(t, StatusFinished, l.Agents[1].Ref.Status)

	_, err = live(turn + `{"ev":"full"}` + "\n")
	assert.Error(t, err, "a log that stopped growing says nothing about now")
	_, err = live("{}\n")
	assert.Error(t, err)
}

func TestPulledFeedSubagentAndTestOutput(t *testing.T) {
	registerPulled(t, fakePulled{sub: &Result{Entries: []Entry{{ID: "s"}}}})
	path := filepath.Join(t.TempDir(), "events.jsonl")
	c := Conversation{AgentSessionID: "A", Path: path, Harness: fakePulledID}
	res, p, err := FindSubagentContext(context.Background(), []Conversation{c}, "m:c1")
	require.NoError(t, err)
	assert.Empty(t, p, "a module's own read names no transcript file")
	assert.Len(t, res.Entries, 1)

	// The runners' output is not read from such a conversation: everything in
	// it is unread, never "no run".
	require.NoError(t, os.WriteFile(path, []byte("{}\n"), 0o600))
	at := time.Unix(5000, 0)
	require.NoError(t, os.Chtimes(path, at, at))
	ev, err := TestOutput(context.Background(), []Conversation{c}, nil, 10)
	require.NoError(t, err)
	assert.True(t, ev.Unread.Equal(at))
	require.NoError(t, os.Remove(path))
	ev, err = TestOutput(context.Background(), []Conversation{c}, nil, 10)
	require.NoError(t, err)
	assert.False(t, ev.Unread.IsZero())
}

// A conversation the module rebuilt under the caller's cursor is named, so
// the caller replaces it; a first read and any other read name none.
func TestPulledFeedNamesAReplacedConversation(t *testing.T) {
	registerPulled(t, fakePulled{read: func(_ context.Context, c Conversation) (*Result, error) {
		return &Result{Entries: []Entry{{ID: "e", Kind: KindAgent, Conversation: c.AgentSessionID}}, Offset: 4, Mark: "1", Replaced: true, Partial: c.AgentSessionID == "B"}, nil
	}})
	convs := []Conversation{{AgentSessionID: "A", Path: "/x", Harness: fakePulledID}, {AgentSessionID: "B", Path: "/x", Harness: fakePulledID}}
	f, err := BuildContext(t.Context(), convs, nil, nil)
	require.NoError(t, err)
	assert.Empty(t, f.Replaced, "the caller has nothing to replace")
	assert.True(t, f.Partial)
	f, err = BuildContext(t.Context(), convs, &Cursor{Conv: "A", Offset: 1, Mark: "1"}, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"A"}, f.Replaced, "B is new to the caller")
	f, err = BuildContext(t.Context(), convs[:1], nil, nil)
	require.NoError(t, err)
	assert.False(t, f.Partial)
}

// An earlier page tells the module so (Conversation.FollowUp), and an id that
// is missing from an incomplete read is no final answer.
func TestPulledFeedEarlierPage(t *testing.T) {
	partial := true
	var follow []bool
	registerPulled(t, fakePulled{read: func(_ context.Context, c Conversation) (*Result, error) {
		follow = append(follow, c.FollowUp)
		return &Result{Entries: []Entry{{ID: "a", Kind: KindAgent, Text: "a"}, {ID: "b", Kind: KindAgent, Text: "b"}}, Partial: partial}, nil
	}})
	convs := []Conversation{{AgentSessionID: "A", Path: "/x", Harness: fakePulledID}}
	_, _, err := BuildTailContext(t.Context(), convs, nil, nil, "", 1)
	require.NoError(t, err)
	_, _, err = BuildTailContext(t.Context(), convs, nil, nil, "b", 1)
	require.NoError(t, err)
	assert.Equal(t, []bool{false, false}, follow, "the first answer has the page")

	_, _, err = BuildTailContext(t.Context(), convs, nil, nil, "gone", 1)
	require.ErrorIs(t, err, ErrPartialPage)
	assert.Equal(t, []bool{false, false, false, true}, follow)
	assert.False(t, convs[0].FollowUp, "the caller's own list is not changed")
	assert.NotContains(t, err.Error(), "no such entry", "the app ends its paging for good on that text")
	partial = false
	_, _, err = BuildTailContext(t.Context(), convs, nil, nil, "gone", 1)
	assert.ErrorContains(t, err, "no such entry")
}

// The live read checks the file it opened, so nothing put in the
// transcript's place between a check and the open is read or blocks.
func TestLiveOpensOnlyARegularFile(t *testing.T) {
	dir := t.TempDir()
	file, link, pipe := filepath.Join(dir, "f"), filepath.Join(dir, "l"), filepath.Join(dir, "p")
	require.NoError(t, os.WriteFile(file, []byte("{}\n"), 0o600))
	require.NoError(t, os.Symlink(file, link))
	require.NoError(t, syscall.Mkfifo(pipe, 0o600))
	f, err := openRegular(file)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	for _, p := range []string{link, pipe, dir} {
		_, err := openRegular(p)
		assert.ErrorIs(t, err, errNotRegular, p)
		_, err = LiveOf(Conversation{AgentSessionID: "A", Path: p}, false, time.Now())
		assert.ErrorIs(t, err, errNotRegular, p)
	}
	_, err = openRegular(filepath.Join(dir, "none"))
	assert.ErrorIs(t, err, os.ErrNotExist)
}
