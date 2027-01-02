package opencode

import (
	"context"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/harness/opencode/opencodetest"
	"watchtower/internal/sessionfeed"
)

// enough is a rig whose caller takes a log that looks whole for the chat.
func enough(t *testing.T, step opencodetest.Step) *feedRig {
	t.Helper()
	g := newFeedRig(t, opencodetest.Script{exportCall: step})
	g.c.LogEnough = true
	return g
}

func (g *feedRig) ran(t *testing.T, n int, msg string) {
	t.Helper()
	assert.Len(t, opencodetest.Calls(t, g.bin), n, msg)
}

// A log that looks whole is read alone: no CLI, whatever it would do, can fail
// the read.
func TestLogEnough_AWholeLogStartsNoProgram(t *testing.T) {
	for name, step := range map[string]opencodetest.Step{"exits 1": {Exit: 1}, "hangs": {Hang: true}} {
		t.Run(name, func(t *testing.T) {
			g := enough(t, step)
			g.write(t, typed(0, "msg_1", "go"))
			res := g.read(t, nil)
			g.at = g.at.Add(2 * reopened)
			g.add(t, typed(1, "msg_2", "wait"))
			res = g.read(t, cursorOf(res))
			assert.Equal(t, []string{"owner: wait"}, texts(res))
			assert.False(t, res.Partial)
			g.restart()
			res = g.read(t, cursorOf(res))
			assert.False(t, res.Partial)
			g.ran(t, 0, "from a cursor")
		})
	}
	t.Run("a chat that is held already", func(t *testing.T) {
		g := enough(t, opencodetest.Step{Exit: 1})
		g.write(t, typed(0, "msg_1", "go"))
		follow := g.c
		follow.LogEnough, follow.FollowUp = false, true
		for range 2 { // the chat on screen: its check fails
			_, err := g.r.read(t.Context(), follow, nil)
			require.NoError(t, err)
		}
		g.ran(t, 1, "the screen's check")
		g.at = g.at.Add(2 * rereadEvery)
		res := g.read(t, nil)
		assert.Equal(t, []string{"owner: go"}, texts(res))
		assert.False(t, res.Partial, "a check that failed is no hole")
		g.ran(t, 1, "read from the start")
	})
}

// A hole asks for the export at every read, with no minute's wait, and stays a
// failed read while no export of that read fills it.
func TestLogEnough_AHole(t *testing.T) {
	t.Run("the export fails", func(t *testing.T) {
		g := enough(t, opencodetest.Step{Exit: 1})
		g.write(t, typed(0, "msg_1", "go"))
		start := g.read(t, nil)
		g.add(t, said(3, "msg_2", "after the gap"))
		for n := 1; n <= 3; n++ {
			assert.True(t, g.read(t, cursorOf(start)).Partial)
			g.ran(t, n, "one export a read")
		}
		assert.True(t, g.read(t, nil).Partial, "from the start")
		g.ran(t, 4, "from the start")
	})
	t.Run("the export fills it", func(t *testing.T) {
		g := enough(t, opencodetest.Step{Stdout: exportOf(exportTyped("msg_1", "go"), exportTyped("msg_9", "wait"), exportSaid("msg_2", "late"))})
		g.write(t, typed(0, "msg_1", "go"))
		res := g.read(t, nil)
		g.add(t, said(3, "msg_2", "late"))
		res = g.read(t, cursorOf(res))
		assert.Contains(t, texts(res), "owner: wait")
		assert.False(t, res.Partial)
		res = g.read(t, cursorOf(res))
		assert.Empty(t, res.Entries)
		assert.False(t, res.Partial)
		g.ran(t, 1, "a filled gap is none")
	})
	t.Run("a full log", func(t *testing.T) {
		g := enough(t, opencodetest.Step{Stdout: exportOf(exportTyped("msg_1", "go"))})
		g.write(t, typed(0, "msg_1", "go"), `{"truncated":true}`+"\n")
		res := g.read(t, nil)
		require.False(t, res.Partial)
		g.exports(t, exportTyped("msg_1", "go"), exportTyped("msg_2", "wait"))
		g.restart() // another process, within the minute
		res = g.read(t, cursorOf(res))
		assert.Contains(t, texts(res), "owner: wait", "a line within the minute")
		assert.False(t, res.Partial)
		mute := g.c
		mute.Env = nil
		got, err := g.r.read(t.Context(), mute, cursorOf(res))
		require.NoError(t, err)
		assert.True(t, got.Partial, "an earlier export says nothing about now")
		got, err = g.r.read(t.Context(), mute, nil)
		require.NoError(t, err)
		assert.True(t, got.Partial, "from the start")
		g.c.LogEnough = false
		assert.False(t, g.read(t, cursorOf(res)).Partial, "the feed on screen waits its minute")
	})
	t.Run("no log of a chat that has not begun", func(t *testing.T) {
		g := enough(t, opencodetest.Step{Stdout: "Session not found: ses_0000\n"})
		assert.False(t, g.read(t, nil).Partial)
	})
}

// A shared read asks no CLI about a whole log only when all its callers say so.
func TestLogEnough_ASharedRead(t *testing.T) {
	g := enough(t, opencodetest.Step{Stdout: exportOf(exportTyped("msg_1", "go"), exportTyped("msg_2", "wait"))})
	g.write(t, typed(0, "msg_1", "go"))
	follow := g.c
	follow.LogEnough, follow.FollowUp = false, true
	entered, release, once := make(chan struct{}), make(chan struct{}), sync.Once{}
	g.r.onRun = func() { once.Do(func() { close(entered); <-release }) }
	joined, got := make(chan struct{}, 3), make(chan []string, 3)
	g.r.onJoin = func() { joined <- struct{}{} }
	call := func(c sessionfeed.Conversation) {
		res, err := g.r.read(context.Background(), c, nil)
		assert.NoError(t, err)
		got <- texts(res)
	}
	go call(g.c)
	<-entered
	<-joined
	for _, c := range []sessionfeed.Conversation{follow, g.c} {
		go call(c)
		<-joined
	}
	close(release)
	both := []string{"owner: go", "owner: wait"}
	assert.ElementsMatch(t, [][]string{{"owner: go"}, both, both}, [][]string{<-got, <-got, <-got})
	g.ran(t, 1, "the second read's")
}
