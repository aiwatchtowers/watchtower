package opencode

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/harness/opencode/opencodetest"
	"watchtower/internal/sessionagent"
	"watchtower/internal/sessionfeed"
)

func (g *feedRig) heldCount() (chats, kids, held int) {
	g.r.mu.Lock()
	defer g.r.mu.Unlock()
	return len(g.r.chats), len(g.r.kids), len(g.r.held)
}

func (g *feedRig) maxHeld(n int64) {
	g.r.mu.Lock()
	defer g.r.mu.Unlock()
	g.r.maxHeld = n
}

func (g *feedRig) assertNothingHeld(t *testing.T) {
	t.Helper()
	chats, kids, held := g.heldCount()
	assert.Equal(t, [3]int{}, [3]int{chats, kids, held})
}

// Whatever ends a chat's stay in memory, the next read is complete: the log
// again, and the export where the log is known to miss something.
func TestOpenCodeFeedDropsAreComplete(t *testing.T) {
	full := opencodetest.Script{
		exportCall: {Stdout: exportOf(exportTyped("msg_1", "go"), exportSaid("msg_2", "lost"), exportSaid("msg_3", "late"))},
		childCall:  {Stdout: golden(t, "L0-5-export-child.json")},
	}
	for name, drop := range map[string]func(g *feedRig){
		"the idle timer": func(g *feedRig) { g.idle() },
		"its reader is done": func(g *feedRig) {
			g.r.dropConversation(g.c, "")
			g.r.dropConversation(g.c, kidMarker)
		},
		"all of them": func(g *feedRig) { g.r.dropAll() },
	} {
		t.Run(name, func(t *testing.T) {
			g := newFeedRig(t, full)
			g.write(t, typed(16, "msg_1", "go"), said(18, "msg_3", "late"))
			want := texts(g.read(t, nil))
			assert.Equal(t, []string{"owner: go", "agent: lost", "agent: late"}, want)
			kid, err := g.kid(t)
			require.NoError(t, err)
			require.NotEmpty(t, kid.Entries)
			drop(g)
			g.assertNothingHeld(t)
			res := g.read(t, nil)
			assert.Equal(t, want, texts(res))
			assert.False(t, res.Partial)
			assert.Len(t, opencodetest.Calls(t, g.bin), 3)
		})
	}
	t.Run("what only the open's check found", func(t *testing.T) {
		g := newFeedRig(t, full)
		g.write(t, typed(16, "msg_1", "go"))
		g.read(t, nil)
		want := texts(g.read(t, nil))
		assert.Len(t, want, 3)
		g.idle()
		assert.Equal(t, want, texts(g.read(t, nil)))
	})
}

// Each read starts the idle time anew, and a drop meant for an earlier stay
// does not take the present one.
func TestOpenCodeFeedIdleTimer(t *testing.T) {
	g := newFeedRig(t, nil)
	g.c.Env = nil
	g.write(t, typed(16, "msg_1", "go"))
	g.read(t, nil)
	g.read(t, nil)
	require.Len(t, g.timers, 2)
	assert.Equal(t, idleDrop, g.timers[1].d)
	assert.True(t, g.timers[0].stopped)
	g.timers[0].fire() // it went off as the second read began
	chats, _, _ := g.heldCount()
	assert.Equal(t, 1, chats)
	g.idle()
	g.assertNothingHeld(t)

	done := make(chan struct{})
	stop := after(0, func() { close(done) }) // the real one fires by itself
	<-done
	stop()
}

func TestOpenCodeFeedByteCap(t *testing.T) {
	big := strings.Repeat("a", 4000)
	g := newFeedRig(t, opencodetest.Script{childCall: {Stdout: golden(t, "L0-5-export-child.json")}})
	other := newFeedRig(t, nil)
	other.c.Env = nil
	other.write(t, typed(16, "msg_1", big))
	mute := g.c
	mute.Env = nil
	g.write(t, typed(16, "msg_1", big))
	g.maxHeld(9200)
	read := func(c sessionfeed.Conversation) {
		t.Helper()
		res, err := g.r.read(t.Context(), c, nil)
		require.NoError(t, err)
		require.Len(t, res.Entries, 1)
		assert.Len(t, res.Entries[0].Text, len(big))
	}
	read(mute)
	read(other.c)
	chats, _, _ := g.heldCount()
	assert.Equal(t, 2, chats)
	read(mute)
	_, err := g.kid(t) // a subagent's chat counts too
	require.NoError(t, err)
	chats, kids, _ := g.heldCount()
	assert.Equal(t, [2]int{1, 1}, [2]int{chats, kids})
	g.r.mu.Lock()
	assert.Contains(t, g.r.chats, chatKey(g.c, feedConv), "the one idle longest went")
	g.r.mu.Unlock()
	read(other.c)

	g.maxHeld(1000)
	read(mute) // over the cap by itself: shown, not kept
	g.assertNothingHeld(t)
	read(mute)
}

// A drop during a read: its callers are answered, nothing stays.
func TestOpenCodeFeedDropDuringARead(t *testing.T) {
	g := newFeedRig(t, opencodetest.Script{exportCall: {Stdout: exportOf(exportSaid("msg_2", "whole"))}, childCall: {Stdout: golden(t, "L0-5-export-child.json")}})
	for name, read := range map[string]func() (*sessionfeed.Result, error){
		"chat":     func() (*sessionfeed.Result, error) { return g.r.read(context.Background(), g.c, nil) },
		"subagent": func() (*sessionfeed.Result, error) { return g.r.subagent(context.Background(), g.c, kidMarker) },
	} {
		entered, release := make(chan struct{}), make(chan struct{})
		g.r.login = func() []string { close(entered); <-release; return nil }
		got := make(chan int, 1)
		go func() {
			res, err := read()
			if !assert.NoError(t, err, name) {
				got <- 0
				return
			}
			got <- len(res.Entries)
		}()
		<-entered
		g.r.dropAll()
		close(release)
		assert.Positive(t, <-got, name)
		g.assertNothingHeld(t)
		g.at = g.at.Add(time.Hour)
	}
}

// DropSession ends what ReadSession for the same arguments left in memory;
// a session it cannot look up ends all of it.
func TestOpenCodeDropSession(t *testing.T) {
	d, row, dir := sessionRow(t)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	g := newFeedRig(t, opencodetest.Script{childCall: {Stdout: golden(t, "L0-5-export-child.json")}})
	old := theFeed
	theFeed = g.r
	t.Cleanup(func() { theFeed = old })
	env := envFor(g.bin)
	require.NoError(t, os.WriteFile(filepath.Join(dir, logName), []byte(typed(16, "msg_1", "go")+said(17, "msg_2", "done")), 0o600))
	read := func(marker string) {
		t.Helper()
		_, err := sessionagent.ReadSession(t.Context(), d, row.ID, marker, env)
		require.NoError(t, err)
	}
	read("")
	read(kidMarker)
	chats, kids, _ := g.heldCount()
	assert.Equal(t, [2]int{1, 1}, [2]int{chats, kids})
	sessionagent.DropSession(t.Context(), d, row.ID, kidMarker, env)
	chats, kids, _ = g.heldCount()
	assert.Equal(t, [2]int{1, 0}, [2]int{chats, kids}, "the chat itself is still watched")
	sessionagent.DropSession(t.Context(), d, row.ID, "", env)
	g.assertNothingHeld(t)

	read("")
	sessionagent.DropSession(t.Context(), d, row.ID+1, "", env)
	g.assertNothingHeld(t)
}
