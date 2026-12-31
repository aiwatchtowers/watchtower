package sources

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"watchtower/internal/agentkind"
	"watchtower/internal/agentlog"
	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/hub/actions/handlers"
	"watchtower/internal/sessionagent"
	"watchtower/internal/sessionfeed"
)

// The default Fetch reads main feeds through sessionagent.FeedCache and the
// loop keeps them warm. What was parsed shows from outside: a line rewritten
// in place, at the same length, before another line is appended, keeps its old
// text in a feed that was read on from the cache and has the new one in a feed
// that parses those bytes now.

// cacheChat is a source over real transcripts with the default Fetch.
type cacheChat struct {
	*chatRig
	s      *SessionChatSource
	d      *db.DB
	env    harness.Env
	dir    string // the transcripts
	id     int64  // the fixture's session
	lines  atomic.Int32
	reads  atomic.Int32 // OnRead calls
	looks  atomic.Int32 // transcript home lookups: every feed read makes one
	onLook atomic.Pointer[func()]
}

func newCacheChat(t *testing.T) *cacheChat {
	t.Helper()
	fx := newFeedFixture(t)
	claude := fx.env.Overrides[harness.ID(agentkind.Claude)].Home()
	c := &cacheChat{chatRig: newChatRig(t), d: fx.d, id: fx.session}
	var folder string
	if err := fx.d.QueryRow(`SELECT folder_path FROM terminal_sessions WHERE id = ?`, fx.session).Scan(&folder); err != nil {
		t.Fatal(err)
	}
	c.dir = filepath.Join(claude, "projects", agentlog.Slug(folder))
	c.env = feedEnv(claude, t.TempDir())
	c.env.Overrides[harness.ID(agentkind.Claude)] = harness.Override{Home: func() string {
		c.looks.Add(1)
		if f := c.onLook.Swap(nil); f != nil {
			(*f)()
		}
		return claude
	}}
	return c
}

// newSource is a source with the default Fetch when fetch is nil. A test that
// runs the loop in a synctest bubble calls it inside the bubble: the loop's
// wait is durably blocked only on channels made there.
func (c *cacheChat) newSource(fetch ChatFetch) *SessionChatSource {
	return SessionChat(c.watches, c.d, SessionChatOptions{
		Fetch: fetch,
		Env:   c.env,
		Now:   c.clock.Now,
		Liveness: func() Liveness {
			c.mu.Lock()
			defer c.mu.Unlock()
			return Liveness{Runs: c.live}
		},
		Active: func() bool {
			c.mu.Lock()
			defer c.mu.Unlock()
			return c.active
		},
		OnChange: func() {
			c.mu.Lock()
			defer c.mu.Unlock()
			c.nudges++
		},
		OnRead: func(string, time.Time, bool) { c.reads.Add(1) },
	})
}

// onNextLook runs f inside the next feed read, once.
func (c *cacheChat) onNextLook(f func()) { c.onLook.Store(&f) }

// hangNextLook blocks the next feed read until release, which also runs when
// the test ends. Call it inside the bubble.
func (c *cacheChat) hangNextLook(t *testing.T) (release func()) {
	t.Helper()
	open := make(chan struct{})
	release = sync.OnceFunc(func() { close(open) })
	t.Cleanup(release)
	c.onNextLook(func() { <-open })
	return release
}

func (c *cacheChat) unlink() {
	c.mu.Lock()
	c.active = false
	c.mu.Unlock()
}

// session adds another Claude session beside the fixture's with one line.
func (c *cacheChat) session(t *testing.T, conv string) int64 {
	t.Helper()
	id := lastID(t, exec(t, c.d, `INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id)
		SELECT project_id, kind, title, folder_path, ? FROM terminal_sessions WHERE id = ?`, conv, c.id))
	c.add(t, id, "hello")
	return id
}

func (c *cacheChat) path(t *testing.T, id int64) string {
	t.Helper()
	var conv string
	if err := c.d.QueryRow(`SELECT agent_session_id FROM terminal_sessions WHERE id = ?`, id).Scan(&conv); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(c.dir, conv+".jsonl")
}

// add appends an owner line to session id's transcript.
func (c *cacheChat) add(t *testing.T, id int64, text string) {
	t.Helper()
	line := `{"type":"user","uuid":"line-` + itoa(int(c.lines.Add(1))) +
		`","timestamp":"2026-10-01T11:00:00Z","message":{"role":"user","content":"` + text + `"}}` + "\n"
	f, err := os.OpenFile(c.path(t, id), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(line); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

// rewrite replaces old with a text of the same length, in place.
func (c *cacheChat) rewrite(t *testing.T, id int64, old, text string) {
	t.Helper()
	path := c.path(t, id)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	out := strings.Replace(string(b), `"`+old+`"`, `"`+text+`"`, 1)
	if len(old) != len(text) || out == string(b) {
		t.Fatalf("no same-length rewrite of %q to %q", old, text)
	}
	if err := os.WriteFile(path, []byte(out), 0o600); err != nil {
		t.Fatal(err)
	}
}

// fetched is the texts of the feed the source's Fetch returns now.
func (c *cacheChat) fetched(t *testing.T, id int64) []string {
	t.Helper()
	es, err := c.s.o.Fetch(context.Background(), id, "")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range es {
		out = append(out, e.Text)
	}
	return out
}

func (c *cacheChat) wantFetched(t *testing.T, id int64, want ...string) {
	t.Helper()
	if got := c.fetched(t, id); !slices.Equal(got, want) {
		t.Fatalf("session %d: %q, want %q", id, got, want)
	}
}

// watchBriefly is a watch that ends 10 s from now.
func (c *cacheChat) watchBriefly(id int64) {
	now := c.clock.Now()
	c.watches.Watch(handlers.ChatWatch{SessionID: id, Expires: now.Add(10 * time.Second), RequestedAt: now, ReceivedAt: now})
}

// pass runs one iteration of the started loop and waits for it to block.
func (c *cacheChat) pass() {
	notify(c.s.wake)
	synctest.Wait()
}

// start runs the loop inside the bubble; stop ends it and waits, and is also
// the test's cleanup.
func (c *cacheChat) start(t *testing.T) (ctx context.Context, cancel context.CancelFunc, stop func() error) {
	t.Helper()
	ctx, cancel = context.WithCancel(context.Background())
	done := make(chan struct{})
	var runErr error
	go func() {
		defer close(done)
		runErr = c.s.Run(ctx)
	}()
	stop = func() error {
		cancel()
		<-done
		synctest.Wait()
		return runErr
	}
	t.Cleanup(func() { _ = stop() })
	synctest.Wait()
	return ctx, cancel, stop
}

// hold starts the loop, has it read ids for watches that then end, and leaves
// it before the minute of its first keep-warm round has passed.
func (c *cacheChat) hold(t *testing.T, ids ...int64) (cancel context.CancelFunc, stop func() error) {
	t.Helper()
	for _, id := range ids {
		c.watchBriefly(id)
	}
	_, cancel, stop = c.start(t)
	c.clock.advance(20 * time.Second)
	c.pass() // the ended watches go, their readers told
	if n := c.s.cache.Len(); n != len(ids) || len(chatItems(t, c.s)) != 0 {
		t.Fatalf("%d feeds held after the watches ended, want %d and nothing published", n, len(ids))
	}
	return cancel, stop
}

func TestSessionChatDefaultFetchUsesTheFeedCache(t *testing.T) {
	ctx := context.Background()
	c := newCacheChat(t)
	c.s = c.newSource(nil)
	c.live[c.id] = time.Now()
	c.watch(c.id, "", "")
	c.s.RunDue(ctx)
	c.rewrite(t, c.id, "hello", "HELLO")
	c.add(t, c.id, "more")
	c.clock.advance(StandardChatTiming.Every)
	c.s.RunDue(ctx)
	var got []any
	for _, e := range chatEntries(t, stored(t, c.s, itoa(int(c.id)))) {
		got = append(got, e["text"])
	}
	if !slices.Equal(got, []any{"hello", "hi there", "more"}) {
		t.Fatalf("the second pass published %v: it parsed the first pass's bytes again", got)
	}
	if n := c.s.cache.Len(); n != 1 {
		t.Fatalf("%d feeds held, want 1", n)
	}
}

func TestSessionChatSubagentFeedSkipsTheCache(t *testing.T) {
	ctx := context.Background()
	c := newCacheChat(t)
	c.s = c.newSource(nil)
	main, err := os.OpenFile(c.path(t, c.id), os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := main.WriteString(`{"type":"assistant","uuid":"a2","timestamp":"2026-10-01T10:01:00Z","message":{"id":"m2","role":"assistant",` +
		`"content":[{"type":"tool_use","id":"toolu_1","name":"Agent","input":{"description":"look"}}]}}` + "\n"); err != nil {
		t.Fatal(err)
	}
	if err := main.Close(); err != nil {
		t.Fatal(err)
	}
	agents := filepath.Join(strings.TrimSuffix(c.path(t, c.id), ".jsonl"), "subagents")
	if err := os.MkdirAll(agents, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		"agent-x1.meta.json": `{"toolUseId":"toolu_1"}`,
		"agent-x1.jsonl": `{"type":"assistant","uuid":"s1","timestamp":"2026-10-01T10:01:01Z","message":{"id":"s1","role":"assistant",` +
			`"content":[{"type":"text","text":"found it"}]},"isSidechain":true}` + "\n",
	} {
		if err := os.WriteFile(filepath.Join(agents, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	c.watch(c.id, "x1", "toolu_1")
	c.s.RunDue(ctx)
	es := chatEntries(t, stored(t, c.s, itoa(int(c.id))+"-x1"))
	if len(es) != 1 || es[0]["text"] != "found it" {
		t.Fatalf("the subagent's feed: %v", es)
	}
	if n := c.s.cache.Len(); n != 0 {
		t.Fatalf("a subagent's read left %d feeds in the cache", n)
	}
}

func TestSessionChatKeepWarmPublishesNothing(t *testing.T) {
	c := newCacheChat(t)
	synctest.Test(t, func(t *testing.T) {
		c.s = c.newSource(nil)
		c.hold(t, c.id)
		reads, nudges := c.reads.Load(), c.nudges
		if reads != 1 || nudges != 1 {
			t.Fatalf("the watched read: %d OnRead, %d OnChange", reads, nudges)
		}
		c.add(t, c.id, "early")
		c.pass() // 20 s after the last round
		c.rewrite(t, c.id, "early", "later")

		c.clock.advance(time.Minute)
		c.pass()
		if items := chatItems(t, c.s); len(items) != 0 {
			t.Fatalf("keep-warm published %v", items)
		}
		if c.reads.Load() != reads || c.nudges != nudges {
			t.Fatalf("keep-warm called OnRead %d and OnChange %d times", c.reads.Load()-reads, c.nudges-nudges)
		}
		c.rewrite(t, c.id, "later", "after")
		c.add(t, c.id, "last")
		// "early": parsed before the minute passed; "after": not by the round.
		c.wantFetched(t, c.id, "hello", "hi there", "later", "last")
	})
}

func TestSessionChatARequestStopsTheKeepWarmRound(t *testing.T) {
	for name, open := range map[string]func(c *cacheChat, w handlers.ChatWatch){
		// The phone's request wakes the loop.
		"a request": func(c *cacheChat, w handlers.ChatWatch) { c.s.RequestWatches().Watch(w) },
		// A run is due and nothing woke the loop.
		"a due run": func(c *cacheChat, w handlers.ChatWatch) { c.watches.Watch(w) },
	} {
		t.Run(name, func(t *testing.T) {
			c := newCacheChat(t)
			ids := []int64{c.id, c.session(t, "conv-1"), c.session(t, "conv-2")}
			fresh := c.session(t, "conv-new")
			synctest.Test(t, func(t *testing.T) {
				c.s = c.newSource(nil)
				c.hold(t, ids...)
				for _, id := range ids {
					c.add(t, id, "early")
				}
				c.onNextLook(func() {
					now := c.clock.Now()
					open(c, handlers.ChatWatch{SessionID: fresh, Expires: now.Add(handlers.ChatWatchLength), ReceivedAt: now})
				})
				c.clock.advance(time.Minute)
				c.pass()
				if name == "a due run" {
					c.pass()
				}
				if _, ok := chatItems(t, c.s)[itoa(int(fresh))]; !ok {
					t.Fatal("the new feed was not read")
				}
				warmed := 0
				for _, id := range ids {
					c.rewrite(t, id, "early", "later")
					c.add(t, id, "last")
					if slices.Contains(c.fetched(t, id), "early") {
						warmed++
					}
				}
				if warmed != 1 {
					t.Fatalf("the round read %d sessions on, want the one in flight", warmed)
				}
			})
		})
	}
}

func TestSessionChatUnlinkEmptiesTheCache(t *testing.T) {
	ctx := context.Background()
	// The publisher's Items runs beside the loop, so it can drop everything
	// while a read is in flight.
	unlinkNow := func(t *testing.T, c *cacheChat) {
		c.unlink()
		if _, err := c.s.Items(ctx); err != nil {
			t.Error(err)
		}
	}
	empty := func(t *testing.T, c *cacheChat) {
		t.Helper()
		if n := c.s.cache.Len(); n != 0 {
			t.Fatalf("%d feeds held after the unlink", n)
		}
	}
	t.Run("during a keep-warm read, no watch open", func(t *testing.T) {
		c := newCacheChat(t)
		synctest.Test(t, func(t *testing.T) {
			c.s = c.newSource(nil)
			c.hold(t, c.id)
			c.add(t, c.id, "early")
			var ran atomic.Bool
			c.onNextLook(func() { unlinkNow(t, c); ran.Store(true) })
			c.clock.advance(time.Minute)
			c.pass()
			if !ran.Load() {
				t.Fatal("no keep-warm read ran")
			}
			empty(t, c)
		})
	})
	t.Run("during a read for an open watch", func(t *testing.T) {
		c := newCacheChat(t)
		c.s = c.newSource(nil)
		c.watch(c.id, "", "")
		c.onNextLook(func() { unlinkNow(t, c) })
		c.s.RunDue(ctx)
		if c.looks.Load() == 0 {
			t.Fatal("nothing was read")
		}
		empty(t, c)
	})
	t.Run("no read in flight, no watch open", func(t *testing.T) {
		c := newCacheChat(t)
		c.s = c.newSource(nil)
		c.watchBriefly(c.id)
		c.s.RunDue(ctx)
		c.clock.advance(20 * time.Second)
		c.s.RunDue(ctx)
		if n := c.s.cache.Len(); n != 1 {
			t.Fatalf("%d feeds held after the watch ended, want 1", n)
		}
		unlinkNow(t, c)
		empty(t, c)
	})
}

// Run returns while a keep-warm read is in flight: once that read ends the
// round reads no other feed, and nothing is held, its own feed included.
func TestSessionChatKeepWarmStopsWithTheSource(t *testing.T) {
	c := newCacheChat(t)
	ids := []int64{c.id, c.session(t, "conv-1")}
	synctest.Test(t, func(t *testing.T) {
		c.s = c.newSource(nil)
		_, stop := c.hold(t, ids...)
		looks := c.looks.Load()
		release := c.hangNextLook(t)
		c.clock.advance(time.Minute)
		c.pass()
		if n := c.looks.Load() - looks; n != 1 {
			t.Fatalf("%d keep-warm reads in flight, want 1", n)
		}
		if err := stop(); !errors.Is(err, context.Canceled) {
			t.Fatalf("Run returned %v", err)
		}
		release()
		synctest.Wait()
		if n := c.looks.Load() - looks; n != 1 {
			t.Fatalf("%d reads after the source stopped", n-1)
		}
		if n := c.s.cache.Len(); n != 0 {
			t.Fatalf("%d feeds held after the source stopped and the read in flight ended", n)
		}
	})
}

// Cancelling Run ends the round with Run's context: it reads no further
// session, also one the cache holds again after the source dropped everything.
func TestSessionChatKeepWarmEndsWithRunsContext(t *testing.T) {
	c := newCacheChat(t)
	ids := []int64{c.id, c.session(t, "conv-1")}
	synctest.Test(t, func(t *testing.T) {
		c.s = c.newSource(nil)
		_, stop := c.hold(t, ids...)
		release := c.hangNextLook(t) // the round's read of ids[0]
		c.clock.advance(time.Minute)
		c.pass()
		if err := stop(); !errors.Is(err, context.Canceled) {
			t.Fatalf("Run returned %v", err)
		}
		c.fetched(t, ids[1])
		c.wantRoundEnds(t, release)
	})
}

// roundBesideAWatch leaves the loop with a keep-warm round parked in its first
// read, started after the pass that read a watch of watched.
func (c *cacheChat) roundBesideAWatch(t *testing.T, watched int64) (release func()) {
	t.Helper()
	open := make(chan struct{})
	release = sync.OnceFunc(func() { close(open) })
	t.Cleanup(release)
	var parked atomic.Bool
	c.watch(watched, "", "")
	c.onNextLook(func() { // the watch's read
		c.onNextLook(func() {
			parked.Store(true)
			<-open
		})
	})
	c.clock.advance(time.Minute)
	c.pass()
	if !parked.Load() {
		t.Fatal("no read was parked")
	}
	return release
}

// wantRoundEnds releases the parked read and wants no read after it.
func (c *cacheChat) wantRoundEnds(t *testing.T, release func()) {
	t.Helper()
	looks := c.looks.Load()
	release()
	synctest.Wait()
	if n := c.looks.Load() - looks; n != 0 {
		t.Fatalf("the round read %d feeds on", n)
	}
}

// A wake ends a round also when no run is takeable for it: here a kick under
// its MinGap floor, which the loop has consumed by the time the round asks.
func TestSessionChatAWakeEndsTheKeepWarmRound(t *testing.T) {
	c := newCacheChat(t)
	ids := []int64{c.id, c.session(t, "conv-1")}
	watched := c.session(t, "conv-new")
	synctest.Test(t, func(t *testing.T) {
		c.s = c.newSource(nil)
		c.hold(t, ids...)
		release := c.roundBesideAWatch(t, watched)
		c.s.Kick(watched)
		synctest.Wait() // no bubble time passes: the floor holds
		c.wantRoundEnds(t, release)
	})
}

// A run that comes due during a round ends it, though nothing woke the loop
// and the pass has read it by the time the round asks.
func TestSessionChatADueRunEndsTheKeepWarmRound(t *testing.T) {
	c := newCacheChat(t)
	ids := []int64{c.id, c.session(t, "conv-1")}
	watched := c.session(t, "conv-new")
	c.live[watched] = time.Now()
	synctest.Test(t, func(t *testing.T) {
		c.s = c.newSource(nil)
		// No activity read: the pass's one lookup is its feed read.
		c.s.o.Live = func(context.Context, int64) (*sessionfeed.Live, error) { return nil, nil }
		c.hold(t, ids...)
		release := c.roundBesideAWatch(t, watched)
		reads := c.reads.Load()
		c.clock.advance(StandardChatTiming.Every)
		time.Sleep(StandardChatTiming.Wake + time.Millisecond) // bubble time: the loop's tick
		synctest.Wait()
		if n := c.reads.Load() - reads; n != 1 {
			t.Fatalf("%d reads of the due run, want 1", n)
		}
		c.wantRoundEnds(t, release)
	})
}

// A request pending when a round would start holds it back without counting as
// this minute's one: the round runs once the request is served.
func TestSessionChatKeepWarmStartsAfterAPendingRequest(t *testing.T) {
	c := newCacheChat(t)
	ids := []int64{c.id, c.session(t, "conv-1")}
	watched, fresh := c.session(t, "conv-new"), c.session(t, "conv-fresh")
	synctest.Test(t, func(t *testing.T) {
		c.s = c.newSource(nil)
		c.hold(t, ids...)
		for _, id := range ids {
			c.add(t, id, "early")
		}
		c.watch(watched, "", "")
		c.onNextLook(func() { // the pass before the round's start
			now := c.clock.Now()
			c.s.RequestWatches().Watch(handlers.ChatWatch{SessionID: fresh, Expires: now.Add(handlers.ChatWatchLength), ReceivedAt: now})
		})
		c.clock.advance(time.Minute)
		c.pass()
		if _, ok := chatItems(t, c.s)[itoa(int(fresh))]; !ok {
			t.Fatal("the request was not served")
		}
		for _, id := range ids {
			c.rewrite(t, id, "early", "later")
			c.add(t, id, "last")
			if !slices.Contains(c.fetched(t, id), "early") {
				t.Fatalf("session %d: no round read it on after the request", id)
			}
		}
	})
}

// A round that read nothing still counts as this minute's one: without that
// the loop would start the next one as soon as it returned.
func TestSessionChatKeepWarmRoundThatReadNothingCounts(t *testing.T) {
	c := newCacheChat(t)
	synctest.Test(t, func(t *testing.T) {
		c.s = c.newSource(nil)
		c.start(t) // a round over an empty cache
		c.fetched(t, c.id)
		looks := c.looks.Load()
		c.pass()
		if n := c.looks.Load() - looks; n != 0 {
			t.Fatalf("%d keep-warm reads within the minute of the last round", n)
		}
		c.clock.advance(StandardChatTiming.Warm)
		c.pass()
		if n := c.looks.Load() - looks; n != 1 {
			t.Fatalf("%d keep-warm reads a minute after it, want 1", n)
		}
	})
}

// A keep-warm read that does not return holds neither the loop nor the
// phone's requests, and no other round starts until it returns.
func TestSessionChatHungKeepWarmReadDoesNotHoldTheLoop(t *testing.T) {
	c := newCacheChat(t)
	other, fresh := c.session(t, "conv-1"), c.session(t, "conv-new")
	synctest.Test(t, func(t *testing.T) {
		c.s = c.newSource(nil)
		c.hold(t, c.id, other)
		release := c.hangNextLook(t)
		looks := c.looks.Load()
		c.clock.advance(time.Minute)
		c.pass()
		if n := c.looks.Load() - looks; n != 1 {
			t.Fatalf("%d keep-warm reads in flight, want 1", n)
		}

		now := c.clock.Now()
		c.s.RequestWatches().Watch(handlers.ChatWatch{SessionID: fresh, Expires: now.Add(handlers.ChatWatchLength), ReceivedAt: now})
		synctest.Wait() // no bubble time passes
		if _, ok := chatItems(t, c.s)[itoa(int(fresh))]; !ok {
			t.Fatal("the request waits for the hung keep-warm read")
		}

		looks = c.looks.Load()
		for range 3 {
			time.Sleep(2 * StandardChatTiming.Timeout) // bubble time: the round is given up on
			c.clock.advance(time.Minute)
			c.pass()
		}
		if n := c.looks.Load() - looks; n != 0 {
			t.Fatalf("%d reads by rounds beside the one that has not returned", n)
		}

		release()
		synctest.Wait()
		c.clock.advance(time.Minute)
		c.pass()
		if n := c.looks.Load() - looks; n != 3 {
			t.Fatalf("%d reads in the minute after the hung one returned, want one for each of 3 feeds", n)
		}
	})
}

func TestSessionChatUnlinkStopsTheKeepWarmRound(t *testing.T) {
	c := newCacheChat(t)
	ids := []int64{c.id, c.session(t, "conv-1"), c.session(t, "conv-2")}
	synctest.Test(t, func(t *testing.T) {
		c.s = c.newSource(nil)
		c.hold(t, ids...)
		looks := c.looks.Load()
		c.onNextLook(c.unlink) // nothing wakes the loop
		c.clock.advance(time.Minute)
		c.pass()
		if n := c.looks.Load() - looks; n != 1 {
			t.Fatalf("the round read %d sessions, want the one in flight at the unlink", n)
		}
	})
}

// Asking whether to stop ends no watch: the round asks with a session's lock
// held, and telling a reader to drop its feed looks the session up.
func TestSessionChatKeepWarmDropsNoEndedWatch(t *testing.T) {
	c := newCacheChat(t)
	ids := []int64{c.id, c.session(t, "conv-1")}
	watched := c.session(t, "conv-2")
	synctest.Test(t, func(t *testing.T) {
		c.s = c.newSource(nil)
		var drops atomic.Int32
		c.s.o.Drop = func(int64, string) { drops.Add(1) }
		for _, id := range ids {
			c.watchBriefly(id)
		}
		c.watch(watched, "", "")
		c.start(t)
		c.clock.advance(20 * time.Second)
		c.pass() // the brief watches go
		before, during := drops.Load(), int32(-1)
		c.onNextLook(func() {
			c.clock.advance(2 * handlers.ChatWatchLength) // the watch ends
			c.onNextLook(func() { during = drops.Load() - before })
		})
		c.clock.advance(time.Minute)
		c.pass()
		if during != 0 {
			t.Fatalf("the round told readers to drop %d feeds (-1: it made no second read)", during)
		}
		if n := drops.Load() - before; n != 1 {
			t.Fatalf("the loop told readers of %d ended watches, want 1", n)
		}
	})
}

// The cache goes by the source's clock: the feed opened least recently on it
// leaves first. The bubble's own time stands still, and on it all feeds would
// have been opened at one instant, where the lowest id leaves.
func TestSessionChatCacheGoesByTheSourcesClock(t *testing.T) {
	c := newCacheChat(t)
	ids := []int64{c.id}
	for i := range sessionagent.FeedCacheMaxSessions {
		ids = append(ids, c.session(t, "conv-"+itoa(i)))
	}
	synctest.Test(t, func(t *testing.T) {
		c.s = c.newSource(nil)
		ids[0], ids[1] = ids[1], ids[0] // the lowest id is opened second
		for _, id := range ids {
			c.fetched(t, id)
			c.clock.advance(time.Second)
		}
		for _, id := range ids[:2] {
			c.rewrite(t, id, "hello", "HELLO")
			c.add(t, id, "more")
		}
		if got := c.fetched(t, ids[1]); got[0] != "hello" {
			t.Fatal("the feed opened second left the cache")
		}
		if got := c.fetched(t, ids[0]); got[0] != "HELLO" {
			t.Fatal("the feed opened first is still held")
		}
	})
}

func TestSessionChatKeepWarmNeedsTheDefaultFetch(t *testing.T) {
	c := newCacheChat(t)
	var fetches atomic.Int32
	synctest.Test(t, func(t *testing.T) {
		c.s = c.newSource(func(context.Context, int64, string) ([]sessionfeed.Entry, error) {
			fetches.Add(1)
			return []sessionfeed.Entry{feedEntry(1, "one")}, nil
		})
		if c.s.cache != nil {
			t.Fatal("a custom Fetch got a cache")
		}
		c.watchBriefly(c.id)
		c.start(t)
		for range 3 {
			c.clock.advance(StandardChatTiming.Warm)
			c.pass()
		}
		if fetches.Load() != 1 || c.looks.Load() != 0 {
			t.Fatalf("%d fetches, %d transcript lookups; want the watch's one fetch and no lookup", fetches.Load(), c.looks.Load())
		}
	})
}
