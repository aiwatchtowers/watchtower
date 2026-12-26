package chatengine

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// askingHelper is a chat whose running answer has a helper inside one call
// named name.
func askingHelper(t *testing.T, d *db.DB, name string, beat time.Time) (conv, helper, step int64) {
	t.Helper()
	conv, msg := editAnswer(t, d, "partial")
	runHelperTurn(t, d, conv, "t1", beat)
	helper = addHelper(t, d, msg, 1, "running")
	addHelperStep(t, d, helper, 1, name, nil)
	require.NoError(t, d.QueryRow(`SELECT id FROM chat_turn_helper_events WHERE helper_id = ?`, helper).Scan(&step))
	return conv, helper, step
}

// TestEngine_HelperWaitFromAnotherProcess: the chat's MCP server marks a
// helper's browser_request as waiting, with no stream event: the subscriber
// gets the helper anew, and nothing is read after that. The reader ends with
// the subscription and with the engine, and a new engine watches again.
func TestEngine_HelperWaitFromAnotherProcess(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newRig(t, fakeOpts{})
		var path string
		require.NoError(t, g.d.QueryRow(`SELECT file FROM pragma_database_list WHERE name = 'main'`).Scan(&path))
		other, err := db.Open(path)
		require.NoError(t, err)
		defer func() { _ = other.Close() }()
		ticking := func() bool { g.r.subMu.Lock(); defer g.r.subMu.Unlock(); return g.r.editRowsTicking }
		after := func(d time.Duration) { time.Sleep(d); synctest.Wait() }

		conv, helper, step := askingHelper(t, g.d, "browser_request", time.Now())
		sub := g.r.Subscribe(Target{Conversation: conv}, Client{})
		rec := record(sub)
		after(3 * time.Second)
		require.Len(t, rec.of(EventSnapshot), 1)
		before := rec.of(EventSnapshot)[0].ev.Snapshot.Messages[0].Helpers[0]
		assert.Equal(t, "running", before.Status)
		assert.Empty(t, rec.of(EventMessageUpsert), "nothing new yet")

		require.NoError(t, other.MarkChatHelperStepWaiting(context.Background(), step))
		after(2 * time.Second)
		ups := rec.of(EventMessageUpsert)
		require.Len(t, ups, 1)
		assert.NotEqual(t, before.Rev, ups[0].ev.Message.Helpers[0].Rev)
		page, err := readHelperPage(context.Background(), g.d, conv, helper, -1, time.Now())
		require.NoError(t, err)
		assert.True(t, page.Events[0].Waiting)
		assert.False(t, ticking(), "a marked step is not watched")

		second, _, _ := askingHelper(t, g.d, "browser_request", time.Now())
		sub2 := g.r.Subscribe(Target{Conversation: second}, Client{})
		rec2 := record(sub2)
		after(time.Second)
		assert.True(t, ticking())
		sub2.Close()
		after(time.Second)
		assert.False(t, ticking(), "nobody looks")
		<-rec2.done

		rec2 = record(g.r.Subscribe(Target{Conversation: second}, Client{}))
		synctest.Wait()
		assert.True(t, ticking())
		// Close waits for the reader; the bubble fails if a goroutine is left.
		require.NoError(t, g.r.Close(context.Background()))
		assert.False(t, ticking())
		<-rec.done
		<-rec2.done

		g.r = g.newEngine()
		rec = record(g.r.Subscribe(Target{Conversation: second}, Client{}))
		synctest.Wait()
		assert.True(t, ticking(), "the next engine watches from its first read")
		require.NoError(t, g.r.Close(context.Background()))
		<-rec.done
	})
}

// TestEngine_HelperWaitsWatched: only an open, unmarked browser_request of a
// running helper is read for; its mark wakes the chat once and its end, which
// the engine's own writer tells, does not.
func TestEngine_HelperWaitsWatched(t *testing.T) {
	for name, tc := range map[string]struct{ step, change string }{
		"another call":         {"search_knowledge", ""},
		"a call that ended":    {"browser_request", `UPDATE chat_turn_helper_events SET ended_at = 200`},
		"a helper that ended":  {"browser_request", `UPDATE chat_turn_helpers SET status = 'done', ended_at = 200`},
		"a call marked before": {"browser_request", `UPDATE chat_turn_helper_events SET waiting = 1`},
	} {
		t.Run(name+" is not read for", func(t *testing.T) {
			g := newEditRig(t)
			conv, _, _ := askingHelper(t, g.d, tc.step, editNow)
			if tc.change != "" {
				mustExec(t, g.d, tc.change)
			}
			g.subscribed(t, conv)
			require.NoError(t, g.read.Close())
			require.NoError(t, g.r.checkHelperWaits())
			assert.Zero(t, g.woken(conv))
		})
	}
	t.Run("wakes once", func(t *testing.T) {
		g := newEditRig(t)
		conv, _, step := askingHelper(t, g.d, "browser_request", editNow)
		g.subscribed(t, conv)
		require.NoError(t, g.r.checkHelperWaits())
		assert.Zero(t, g.woken(conv), "no mark yet")
		require.NoError(t, g.other.MarkChatHelperStepWaiting(context.Background(), step))
		require.NoError(t, g.r.checkHelperWaits())
		require.NoError(t, g.r.checkHelperWaits())
		assert.Equal(t, 1, g.woken(conv))
	})
	for name, end := range map[string]string{
		"its call ends":   `UPDATE chat_turn_helper_events SET ended_at = 200`,
		"its helper ends": `UPDATE chat_turn_helpers SET status = 'failed', ended_at = 200`,
		"it is deleted":   `DELETE FROM chat_turn_helper_events`,
	} {
		t.Run("left when "+name, func(t *testing.T) {
			g := newEditRig(t)
			conv, _, _ := askingHelper(t, g.d, "browser_request", editNow)
			g.subscribed(t, conv)
			mustExec(t, g.other, end)
			require.NoError(t, g.r.checkHelperWaits())
			require.NoError(t, g.read.Close())
			require.NoError(t, g.r.checkHelperWaits(), "nothing read any more")
			assert.Zero(t, g.woken(conv))
		})
	}
	t.Run("a failed read keeps it", func(t *testing.T) {
		g := newEditRig(t)
		conv, _, _ := askingHelper(t, g.d, "browser_request", editNow)
		g.subscribed(t, conv)
		require.NoError(t, g.read.Close())
		require.Error(t, g.r.checkHelperWaits())
		require.Error(t, g.r.checkHelperWaits())
		assert.Zero(t, g.woken(conv))
	})
}
