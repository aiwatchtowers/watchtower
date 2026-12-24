package opencode

import (
	"context"
	"fmt"
	"math"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/harness/opencode/opencodetest"
	"watchtower/internal/sessionfeed"
)

// pollEvery is a pane's poll, coarser: often enough to count as read on.
const pollEvery = 20 * time.Second

// exports makes the CLI answer with messages from now on and returns the
// binary whose calls that counts.
func (g *feedRig) exports(t *testing.T, messages ...string) string {
	t.Helper()
	bin := opencodetest.FakeBinary(t, opencodetest.Script{exportCall: {Stdout: exportOf(messages...)}})
	env := envFor(bin)
	g.c.Env = &env
	return bin
}

// caller is one reader of a chat with what it shows.
type caller struct {
	g    *feedRig
	next func(t *testing.T) *sessionfeed.Result
	// shown is the caller's chat: a replacement in place of it, or entries
	// joined to it by id.
	shown    []sessionfeed.Entry
	last     *sessionfeed.Result
	replaced int
}

func (c *caller) read(t *testing.T) *sessionfeed.Result {
	t.Helper()
	res := c.next(t)
	if res.Replaced || c.last == nil {
		c.shown = nil
	}
	if res.Replaced {
		c.replaced++
	}
	for _, e := range res.Entries {
		found := false
		for i := range c.shown {
			if c.shown[i].ID == e.ID {
				c.shown[i], found = e, true
			}
		}
		if !found {
			c.shown = append(c.shown, e)
		}
	}
	c.last = res
	return res
}

func (c *caller) texts() []string { return texts(&sessionfeed.Result{Entries: c.shown}) }

// poll reads on for d, one poll after another.
func (c *caller) poll(t *testing.T, d time.Duration) {
	t.Helper()
	for ; d > 0; d -= pollEvery {
		c.g.at = c.g.at.Add(pollEvery)
		c.read(t)
	}
}

// callers are the three ways a chat is read on.
func callers(g *feedRig) map[string]*caller {
	fresh, held, whole := &caller{g: g}, &caller{g: g}, &caller{g: g}
	on := func(c *caller, before func()) func(*testing.T) *sessionfeed.Result {
		return func(t *testing.T) *sessionfeed.Result {
			t.Helper()
			before()
			if c.last == nil {
				return g.read(t, nil)
			}
			return g.read(t, cursorOf(c.last))
		}
	}
	fresh.next = on(fresh, g.restart)
	held.next = on(held, func() {})
	whole.next = func(t *testing.T) *sessionfeed.Result {
		t.Helper()
		whole.last = nil
		return g.read(t, nil)
	}
	return map[string]*caller{"a process per read": fresh, "one reader with a cursor": held, "a host's whole reads": whole}
}

func eachCaller(t *testing.T, f func(t *testing.T, g *feedRig, c *caller)) {
	for _, name := range []string{"a process per read", "one reader with a cursor", "a host's whole reads"} {
		t.Run(name, func(t *testing.T) {
			g := newFeedRig(t, nil)
			f(t, g, callers(g)[name])
		})
	}
}

// A chat whose plugin died is followed through the export, once a minute and
// only while the log stays behind.
func TestOpenCodeFeedFollowsADeadPlugin(t *testing.T) {
	eachCaller(t, func(t *testing.T, g *feedRig, c *caller) {
		messages := []string{exportTyped("msg_1", "go"), exportSaid("msg_2", "one"), exportSaid("msg_3", "after it died")}
		want := []string{"owner: go", "agent: one", "agent: after it died"}
		g.write(t, typed(16, "msg_1", "go"), said(17, "msg_2", "one"))
		var ended []time.Time
		g.r.bound = func(ctx context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
			if len(ended) > 0 {
				assert.GreaterOrEqual(t, g.at.Sub(ended[len(ended)-1]), rereadEvery, "a minute from the end of the last export")
			}
			g.at = g.at.Add(5 * time.Second)
			ended = append(ended, g.at)
			return context.WithCancel(ctx)
		}
		g.exports(t, messages...)
		c.read(t)
		c.poll(t, pollEvery)
		assert.Equal(t, want, c.texts())
		for i := range 3 {
			messages = append(messages, exportTyped(fmt.Sprintf("msg_%d", 10+2*i), "next"), exportSaid(fmt.Sprintf("msg_%d", 11+2*i), fmt.Sprint("more ", i)))
			want = append(want, "owner: next", fmt.Sprint("agent: more ", i))
			g.exports(t, messages...)
			c.poll(t, rereadEvery)
			assert.Equal(t, want, c.texts())
			assert.False(t, c.last.Partial)
		}
		bin, replaced := g.exports(t, messages...), c.replaced
		c.poll(t, 6*time.Minute)
		calls := len(opencodetest.Calls(t, bin))
		assert.GreaterOrEqual(t, calls, 4)
		assert.LessOrEqual(t, calls, 6)
		assert.Equal(t, replaced, c.replaced, "an export that brings nothing new sends no replacement")
		assert.Equal(t, want, c.texts())

		// The session is started again and its plugin writes on.
		messages, want = append(messages, exportSaid("msg_20", "back")), append(want, "agent: back")
		g.add(t, said(40, "msg_20", "back"))
		bin = g.exports(t, messages...)
		c.poll(t, 2*time.Minute)
		if len(c.texts()) > len(want) {
			// The jump in the log is a hole until the next export: a caller
			// that reads on was told of it, and then of its end.
			want = append(want, "event: OpenCode's transcript is readable again")
		}
		assert.Equal(t, want, c.texts())
		calls = len(opencodetest.Calls(t, bin))
		assert.LessOrEqual(t, calls, 2)
		c.poll(t, 10*time.Minute)
		assert.Len(t, opencodetest.Calls(t, bin), calls, "the log has caught up")
		assert.Equal(t, want, c.texts())
	})
}

// A plugin that dies after the check is found at the next open: a chat nobody
// read for a minute is checked again.
func TestOpenCodeFeedReopenIsChecked(t *testing.T) {
	eachCaller(t, func(t *testing.T, g *feedRig, c *caller) {
		g.write(t, typed(16, "msg_1", "go"), said(17, "msg_2", "one"))
		bin := g.exports(t, exportTyped("msg_1", "go"), exportSaid("msg_2", "one"))
		c.read(t)
		c.poll(t, 5*time.Minute)
		assert.Len(t, opencodetest.Calls(t, bin), 1, "a chat that is read on is checked once")
		assert.Zero(t, c.replaced)

		bin = g.exports(t, exportTyped("msg_1", "go"), exportSaid("msg_2", "one"), exportSaid("msg_3", "after it died"))
		g.idle() // the host's reader is gone too
		g.at = g.at.Add(reopened)
		c.read(t)
		c.poll(t, pollEvery)
		assert.Equal(t, []string{"owner: go", "agent: one", "agent: after it died"}, c.texts())
		assert.Len(t, opencodetest.Calls(t, bin), 1)
	})
}

// An export takes nothing away that the log gave.
func TestOpenCodeFeedExportIsMerged(t *testing.T) {
	const unsupported = "event: This OpenCode writes a chat format Watchtower does not know"
	odd := func(id string) string {
		return fmt.Sprintf(`{"id":%q,"type":"assistant","time":{"created":1797275000000,"completed":1},"content":"changed"}`, id)
	}
	oddItem := func(id, text string) string {
		return fmt.Sprintf(`{"id":%q,"type":"assistant","time":{"created":1797275000000,"completed":1},"content":[{"type":"text","body":"x"},{"type":"text","text":%q}]}`, id, text)
	}
	second := func(seq int64, id, text string) string {
		return strings.Replace(said(seq, id, text), `"ordinal":0`, `"ordinal":1`, 1)
	}
	log := []string{typed(16, "msg_1", "go"), said(17, "msg_2", "one"), said(18, "msg_3", "two")}
	for name, tc := range map[string]struct {
		log, export, want []string
		partial           bool
	}{
		"a queued prompt the export lacks": {append(log[:2:2], typed(18, "msg_4", "queued")),
			[]string{exportTyped("msg_1", "go"), exportSaid("msg_2", "one")},
			[]string{"owner: go", "agent: one", "owner: queued"}, false},
		"a queued prompt and more than the log": {append(log[:2:2], typed(18, "msg_4", "queued")),
			[]string{exportTyped("msg_1", "go"), exportSaid("msg_2", "one"), exportSaid("msg_3", "two")},
			[]string{"owner: go", "agent: one", "agent: two", "owner: queued"}, false},
		"a first prompt before any message": {log[:1], nil, []string{"owner: go"}, false},
		"entries the export lacks keep their place": {log, []string{exportTyped("msg_1", "go"), exportSaid("msg_3", "two"), exportSaid("msg_5", "three")},
			[]string{"owner: go", "agent: one", "agent: two", "agent: three"}, false},
		"a message it cannot read keeps the log's copy": {log, []string{exportTyped("msg_1", "go"), odd("msg_2"), exportSaid("msg_3", "two"), exportSaid("msg_5", "three")},
			[]string{"owner: go", "agent: one", "agent: two", "agent: three"}, false},
		"an item it cannot read keeps the log's copies": {[]string{log[0], log[1], second(18, "msg_2", "two")}, []string{exportTyped("msg_1", "go"), oddItem("msg_2", "two"), exportSaid("msg_5", "three")},
			[]string{"owner: go", "agent: one", "agent: two", "agent: three"}, false},
		"a message neither can give": {log[:2], []string{exportTyped("msg_1", "go"), exportSaid("msg_2", "one"), odd("msg_3"), exportSaid("msg_5", "three")},
			[]string{"owner: go", "agent: one", "agent: three", unsupported}, true},
		"nothing else is missing": {log[:2], []string{exportTyped("msg_1", "go"), exportSaid("msg_2", "one"), odd("msg_3")},
			[]string{"owner: go", "agent: one", unsupported}, true},
	} {
		t.Run(name, func(t *testing.T) {
			eachCaller(t, func(t *testing.T, g *feedRig, c *caller) {
				g.write(t, tc.log...)
				bin := g.exports(t, tc.export...)
				c.read(t)
				c.poll(t, pollEvery)
				assert.Equal(t, tc.want, c.texts())
				assert.Equal(t, tc.partial, c.last.Partial)
				assert.Len(t, opencodetest.Calls(t, bin), 1)
				replaced := c.replaced
				c.poll(t, 3*time.Minute)
				assert.Equal(t, tc.want, c.texts())
				assert.Equal(t, replaced, c.replaced)
			})
		})
	}
	t.Run("the loss is counted", func(t *testing.T) {
		g := newFeedRig(t, nil)
		g.exports(t, exportTyped("msg_1", "go"), odd("msg_2"), odd("msg_3"), exportSaid("msg_4", "x"), exportSaid("msg_5", "y"))
		g.write(t, log[1], said(20, "msg_4", "x"))
		res := g.read(t, nil)
		assert.Equal(t, 1, res.Skipped, "the log has the other")
		assert.True(t, res.Partial)
	})
}

func step(seq int64, id string) string {
	return ev(seq, "session.step.started", fmt.Sprintf(`{"assistantMessageID":%q}`, id))
}

// An answer that is being written is no message the log lost.
func TestOpenCodeFeedStreamingIsNotBehind(t *testing.T) {
	eachCaller(t, func(t *testing.T, g *feedRig, c *caller) {
		g.write(t, typed(16, "msg_1", "go"), step(17, "msg_2"))
		bin := g.exports(t, exportTyped("msg_1", "go"), exportSaying("msg_2", "half a sen"), exportTyped("msg_9", "queued"))
		g.add(t, typed(18, "msg_9", "queued"))
		c.read(t)
		want := []string{"owner: go", "owner: queued"}
		for i := range int64(6) {
			c.poll(t, time.Minute)
			assert.Equal(t, want, c.texts(), "no half sentence")
			g.add(t, strings.Replace(said(19+i, "msg_2", fmt.Sprint("part ", i)), `"ordinal":0`, fmt.Sprintf(`"ordinal":%d`, i), 1))
			want = append(want, fmt.Sprint("agent: part ", i))
		}
		c.read(t)
		assert.Equal(t, want, c.texts())
		assert.Len(t, opencodetest.Calls(t, bin), 1)
		assert.Zero(t, c.replaced)
		assert.False(t, c.last.Partial)
	})
	t.Run("a text of it the log lost", func(t *testing.T) {
		eachCaller(t, func(t *testing.T, g *feedRig, c *caller) {
			g.write(t, typed(16, "msg_1", "go"), step(17, "msg_2"),
				strings.Replace(said(19, "msg_2", "second"), `"ordinal":0`, `"ordinal":1`, 1))
			g.exports(t, exportTyped("msg_1", "go"),
				strings.Replace(exportSaying("msg_2", "first"), `}]}`, `},{"type":"text","text":"second"},{"type":"text","text":"half a sen"}]}`, 1))
			c.read(t)
			c.poll(t, 2*rereadEvery)
			assert.Subset(t, c.texts(), []string{"owner: go", "agent: first", "agent: second"})
			assert.NotContains(t, c.texts(), "agent: half a sen", "only what is being written is left to the log")
			assert.False(t, c.last.Partial)
		})
	})
	t.Run("the answer ends during the export", func(t *testing.T) {
		g := newFeedRig(t, nil)
		g.exports(t, exportTyped("msg_1", "go"), exportSaying("msg_2", "half a sen"))
		g.write(t, typed(16, "msg_1", "go"), step(17, "msg_2"))
		g.read(t, nil)
		g.r.login = func() []string { g.add(t, said(18, "msg_2", "half a sentence")); return nil }
		assert.Equal(t, []string{"owner: go", "agent: half a sentence"}, texts(g.read(t, nil)))
	})
	t.Run("an answer the log never saw begin", func(t *testing.T) {
		eachCaller(t, func(t *testing.T, g *feedRig, c *caller) {
			g.write(t, typed(16, "msg_1", "go"))
			g.exports(t, exportTyped("msg_1", "go"), exportSaying("msg_2", "half a sen"))
			c.read(t)
			c.poll(t, pollEvery)
			assert.Equal(t, []string{"owner: go", "agent: half a sen"}, c.texts())
			g.exports(t, exportTyped("msg_1", "go"), exportSaid("msg_2", "half a sentence"))
			c.poll(t, rereadEvery)
			assert.Equal(t, []string{"owner: go", "agent: half a sentence"}, c.texts())
		})
	})
	t.Run("the plugin dies in the middle of one", func(t *testing.T) {
		eachCaller(t, func(t *testing.T, g *feedRig, c *caller) {
			g.write(t, typed(16, "msg_1", "go"), step(17, "msg_2"))
			g.exports(t, exportTyped("msg_1", "go"), exportSaying("msg_2", "half a sen"))
			c.read(t)
			c.poll(t, pollEvery)
			bin := g.exports(t, exportTyped("msg_1", "go"), exportSaid("msg_2", "half a sentence"))
			c.poll(t, midwayEvery-pollEvery)
			assert.Empty(t, opencodetest.Calls(t, bin))
			c.poll(t, 2*pollEvery)
			assert.Equal(t, []string{"owner: go", "agent: half a sentence"}, c.texts())
			assert.Len(t, opencodetest.Calls(t, bin), 1)
		})
	})
}

// sentAt is an export message with its times at seq's.
func sentAt(seq int64, msg string) string {
	return strings.ReplaceAll(msg, "1797275000000", fmt.Sprint(1_797_275_000_000+seq*1000))
}

func ended(seq int64, id string) string {
	return ev(seq, "session.step.ended", fmt.Sprintf(`{"assistantMessageID":%q}`, id))
}

// A prompt sent during an answer is logged before the answer's text and
// delivered after it: what comes later stands below both.
func TestOpenCodeFeedOrderAfterAQueuedPrompt(t *testing.T) {
	eachCaller(t, func(t *testing.T, g *feedRig, c *caller) {
		g.write(t, typed(16, "msg_1", "go"), step(18, "msg_2"), typed(19, "msg_3", "steer"), said(20, "msg_2", "one"), typed(21, "msg_5", "later"))
		g.exports(t, sentAt(16, exportTyped("msg_1", "go")), sentAt(17, exportSaid("msg_0", "lost")), sentAt(18, exportSaid("msg_2", "one")), sentAt(20, exportTyped("msg_3", "steer")))
		c.read(t)
		c.poll(t, rereadEvery)
		want := []string{"owner: go", "agent: lost", "agent: one", "owner: steer", "owner: later"}
		assert.Equal(t, want, c.texts())
		g.add(t, step(22, "msg_4"), said(23, "msg_4", "two"))
		c.poll(t, 10*time.Minute)
		assert.Equal(t, append(want, "agent: two"), c.texts())
	})
}

// A line that says nothing of the answer leaves its check pending: it only
// starts the wait again. Its end in the log makes the check needless.
func TestOpenCodeFeedMidwayCheckStays(t *testing.T) {
	setup := func(t *testing.T, g *feedRig, c *caller) string {
		g.write(t, typed(16, "msg_1", "go"), step(17, "msg_2"))
		g.exports(t, exportTyped("msg_1", "go"), exportSaying("msg_2", "half a sen"))
		c.read(t)
		c.poll(t, pollEvery)
		return g.exports(t, exportTyped("msg_1", "go"), exportSaid("msg_2", "half a sentence"), exportTyped("msg_3", "more"))
	}
	t.Run("another line", func(t *testing.T) {
		eachCaller(t, func(t *testing.T, g *feedRig, c *caller) {
			bin := setup(t, g, c)
			g.add(t, typed(18, "msg_3", "more"))
			c.poll(t, midwayEvery-pollEvery)
			assert.Empty(t, opencodetest.Calls(t, bin))
			c.poll(t, 3*pollEvery)
			assert.ElementsMatch(t, []string{"owner: go", "agent: half a sentence", "owner: more"}, c.texts())
			assert.Len(t, opencodetest.Calls(t, bin), 1)
			c.poll(t, 3*midwayEvery)
			assert.Len(t, opencodetest.Calls(t, bin), 1, "an export has the whole answer")
		})
	})
	t.Run("the end of the answer", func(t *testing.T) {
		eachCaller(t, func(t *testing.T, g *feedRig, c *caller) {
			bin := setup(t, g, c)
			g.add(t, said(18, "msg_2", "half a sentence"), ended(19, "msg_2"))
			c.poll(t, 3*midwayEvery)
			assert.Equal(t, []string{"owner: go", "agent: half a sentence"}, c.texts())
			assert.Empty(t, opencodetest.Calls(t, bin))
		})
	})
}

// A log that cannot be read on after an export costs the export, not the
// minute between two.
func TestOpenCodeFeedExportCountsWhenTheLogFails(t *testing.T) {
	g := newFeedRig(t, nil)
	g.write(t, typed(16, "msg_1", "go"))
	bin := g.exports(t, exportTyped("msg_1", "go"))
	f, err := os.Open(g.c.Path)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	ch := &chat{log: newMapper(feedConv), p: start()}
	require.ErrorIs(t, g.r.rebuild(t.Context(), ch, f, request{c: g.c}), os.ErrClosed)
	assert.Len(t, opencodetest.Calls(t, bin), 1)
	assert.Equal(t, g.at.Unix(), ch.p.exported)
	assert.True(t, ch.p.wants(), "the next read that may asks again")
	assert.Nil(t, ch.exp)
}

// The longest mark is still one a cursor can carry.
func TestOpenCodeFeedMarkFits(t *testing.T) {
	const late = 253_402_300_799
	p := logPos{off: maxLog, seq: maxSeq, back: maxLog, exported: late, owed: true, failed: true, truncated: true, unchecked: true,
		behind: true, midway: math.MaxUint32, stirred: late, digest: math.MaxInt64, seen: late}
	assert.LessOrEqual(t, len(p.mark()), 100)
	got, ok := positionOf(sessionfeed.Cursor{Offset: p.off, Mark: p.mark()})
	assert.True(t, ok)
	assert.Equal(t, p, got)
}

// An entry is known by its id alone: the same words are two prompts, whatever
// their times and whichever source has them.
func TestOpenCodeFeedSameWordsAreTwoPrompts(t *testing.T) {
	eachCaller(t, func(t *testing.T, g *feedRig, c *caller) {
		g.write(t, typed(16, "msg_1", "go"), said(17, "msg_2", "one"), typed(18, "msg_3", "yes"))
		g.exports(t, sentAt(16, exportTyped("msg_1", "go")), sentAt(17, exportSaid("msg_2", "one")), sentAt(18, exportTyped("msg_4", "yes")))
		c.read(t)
		c.poll(t, pollEvery)
		assert.Equal(t, []string{"owner: go", "agent: one", "owner: yes", "owner: yes"}, c.texts())
	})
}

// The plugin died in the middle of an answer whose text so far it had logged.
// Nothing but the answer's own end calls off the check for the rest.
func TestOpenCodeFeedMidwayCheckWaitsForTheEnd(t *testing.T) {
	half := []string{exportTyped("msg_1", "go"), exportSaying("msg_2", "first")}
	empty := []string{half[0], strings.Replace(half[1], `{"type":"text","text":"first"}`, "", 1)}
	begun := []string{step(17, "msg_2"), said(18, "msg_2", "first")}
	for name, c := range map[string]struct {
		log   []string
		lines []string // its last ones, before the plugin died
		first []string // what an export says, and the retry
		retry []string
	}{
		"still being written":   {begun, nil, half, half},
		"not in the export":     {begun, nil, half, half[:1]},
		"another answer's end":  {begun, []string{ended(19, "msg_0")}, half, half},
		"an earlier turn's end": {[]string{step(17, "msg_0")}, []string{ev(18, "session.execution.succeeded", `{}`)}, empty, empty},
	} {
		t.Run(name, func(t *testing.T) {
			eachCaller(t, func(t *testing.T, g *feedRig, by *caller) {
				g.write(t, append([]string{typed(16, "msg_1", "go")}, c.log...)...)
				g.exports(t, c.first...)
				by.read(t)
				by.poll(t, pollEvery)
				g.add(t, c.lines...)
				bin := g.exports(t, c.retry...)
				by.poll(t, midwayEvery+2*pollEvery)
				assert.Len(t, opencodetest.Calls(t, bin), 1)
				g.exports(t, half[0], strings.Replace(exportSaid("msg_2", "first"), `}]}`, `},{"type":"text","text":"the rest"}]}`, 1))
				by.poll(t, midwayEvery+2*pollEvery)
				assert.Equal(t, []string{"owner: go", "agent: first", "agent: the rest"}, by.texts())
			})
		})
	}
}

// The texts of one answer stand in their order, whatever their times say: the
// export has one time for all of them.
func TestOpenCodeFeedTextsKeepTheirOrdinal(t *testing.T) {
	const odd = `{"type":"text","body":"changed"}`
	text := func(s string) string { return fmt.Sprintf(`{"type":"text","text":%q}`, s) }
	nth := func(seq int64, n int, s string) string {
		return strings.Replace(said(seq, "msg_2", s), `"ordinal":0`, fmt.Sprintf(`"ordinal":%d`, n), 1)
	}
	for name, c := range map[string]struct{ log, items []string }{
		"the first only in the log":      {[]string{nth(20, 0, "a")}, []string{odd, text("b"), text("c")}},
		"the last only in the log":       {[]string{nth(17, 2, "c")}, []string{text("a"), text("b"), odd}},
		"the middle one logged too late": {[]string{nth(20, 2, "c"), nth(21, 1, "b")}, []string{text("a"), odd, odd}},
	} {
		t.Run(name, func(t *testing.T) {
			g := newFeedRig(t, nil)
			g.write(t, append(append([]string{typed(16, "msg_1", "go"), step(17, "msg_2")}, c.log...), typed(30, "msg_3", "next"))...)
			g.exports(t, sentAt(16, exportTyped("msg_1", "go")),
				sentAt(17, `{"id":"msg_2","type":"assistant","time":{"created":1797275000000,"completed":1},"content":[`+strings.Join(c.items, ",")+`]}`),
				sentAt(30, exportTyped("msg_3", "next")))
			g.read(t, nil)
			assert.Equal(t, []string{"owner: go", "agent: a", "agent: b", "agent: c", "owner: next"}, texts(g.read(t, nil)))
		})
	}
}

// What only the log has stands after all the log has before it, also when
// the clock gave both the same time.
func TestOpenCodeFeedLogOrderAtOneTime(t *testing.T) {
	g := newFeedRig(t, nil)
	at := func(line string) string {
		return regexp.MustCompile(`"created":\d+`).ReplaceAllString(line, `"created":1797275017000`)
	}
	g.write(t, typed(16, "msg_1", "go"), at(said(17, "msg_2", "one")), at(typed(18, "msg_3", "queued")))
	g.exports(t, exportTyped("msg_1", "go"), exportSaid("msg_2", "one"))
	g.read(t, nil)
	assert.Equal(t, []string{"owner: go", "agent: one", "owner: queued"}, texts(g.read(t, nil)))
}

// A cursor whose mark is of another form is answered with the whole chat.
func TestOpenCodeFeedCursorOfAnotherForm(t *testing.T) {
	g := newFeedRig(t, nil)
	first := typed(16, "msg_1", "go")
	g.write(t, first, said(17, "msg_2", "one"))
	for _, mark := range []string{"%d.%d.%d.0", "%d.%d.%d.0.0.0", "%d.%d.%d.0.0.0.0.0.0"} {
		g.restart()
		bin := g.exports(t, exportTyped("msg_1", "go"), exportSaid("msg_2", "one"))
		res := g.read(t, &sessionfeed.Cursor{Conv: feedConv, Offset: int64(len(first)), Mark: fmt.Sprintf(mark, 17, len(first), g.at.Unix()-3600)})
		assert.Equal(t, []string{"owner: go", "agent: one"}, texts(res), mark)
		assert.True(t, res.Replaced)
		assert.Len(t, opencodetest.Calls(t, bin), 1)
		res = g.read(t, cursorOf(res))
		assert.Empty(t, res.Entries)
		assert.False(t, res.Replaced)
	}
}

// A line that comes with the poll at which the wait ends starts it again: the
// plugin is alive.
func TestOpenCodeFeedMidwayWaitSeesTheNewLine(t *testing.T) {
	eachCaller(t, func(t *testing.T, g *feedRig, c *caller) {
		g.write(t, typed(16, "msg_1", "go"), step(17, "msg_2"))
		bin := g.exports(t, exportTyped("msg_1", "go"), exportSaying("msg_2", "half"))
		c.read(t)
		c.poll(t, midwayEvery) // the first of these polls exports
		assert.Len(t, opencodetest.Calls(t, bin), 1)
		g.add(t, said(18, "msg_2", "half of it"))
		c.poll(t, 2*pollEvery)
		assert.Len(t, opencodetest.Calls(t, bin), 1)
		assert.Equal(t, []string{"owner: go", "agent: half of it"}, c.texts())
	})
}

// An answer that one of the sources has seen end is not waited for, though the
// export gives it no completion time.
func TestOpenCodeFeedMidwayEndOfAnAnswer(t *testing.T) {
	const idle = `{"id":"msg_3","type":"idle","time":{"created":1797275000000}}`
	for name, c := range map[string]struct {
		lines []string // the end in the log
		later []string // what a second export has more
		calls int      // of the second export
	}{
		"its own end in the log":    {lines: []string{ended(19, "msg_2")}},
		"its turn's end in the log": {lines: []string{ev(19, "session.execution.interrupted", `{}`)}},
		"idle in the export":        {later: []string{idle}, calls: 1},
	} {
		t.Run(name, func(t *testing.T) {
			eachCaller(t, func(t *testing.T, g *feedRig, by *caller) {
				half := []string{exportTyped("msg_1", "go"), exportSaying("msg_2", "cut off")}
				g.write(t, append([]string{typed(16, "msg_1", "go"), step(17, "msg_2"), said(18, "msg_2", "cut off")}, c.lines...)...)
				first := g.exports(t, half...)
				by.read(t)
				by.poll(t, pollEvery)
				require.Len(t, opencodetest.Calls(t, first), 1)
				bin := g.exports(t, append(half, c.later...)...)
				by.poll(t, 3*midwayEvery)
				assert.Len(t, opencodetest.Calls(t, bin), c.calls)
			})
		})
	}
}
