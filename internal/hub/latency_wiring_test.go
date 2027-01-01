package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"watchtower/internal/agentlog"
	"watchtower/internal/db"
	"watchtower/internal/hub/actions"
	"watchtower/internal/hub/actions/handlers"
	"watchtower/internal/hub/link"
	"watchtower/internal/hub/measure"
	hubslices "watchtower/internal/hub/slices"
	"watchtower/internal/hub/state"
	"watchtower/internal/hub/wire"
)

// bumpSource is a "target" slice whose one item changes each time n moves.
type bumpSource struct{ n *atomic.Int64 }

func (bumpSource) Kind() hubslices.Kind { return "target" }
func (s bumpSource) Items(context.Context) ([]hubslices.Item, error) {
	return []hubslices.Item{{ID: "T1", Payload: []byte(`{"id":"T1","v":` + strconv.FormatInt(s.n.Load(), 10) + `}`)}}, nil
}

// TestRuntimeRecordsLatencySamples: a running hub stamps a phone action read
// → applied (the processor's recorder), closes it at the handling that shows
// it (the publisher's recorder) and writes the samples to the sidecar
// (the measure loop). Removing either Latency wiring or the loop fails it.
func TestRuntimeRecordsLatencySamples(t *testing.T) {
	bubble(t, func(t *testing.T) {
		var n atomic.Int64
		e := runEndToEnd(t, "", func(o *Options) {
			o.Register = func(d *actions.Dispatcher) {
				d.Register("latency_test", func(context.Context, actions.Request) actions.Outcome {
					n.Add(1)
					return actions.Outcome{Status: wire.StatusApplied}
				}, actions.KindOptions{Nudges: []string{"target"}})
			}
			o.Sources = func(*state.Store) []hubslices.Source { return []hubslices.Source{bumpSource{&n}} }
		})
		steps := func() map[string]int {
			st, err := state.OpenReadOnly(e.dir)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = st.Close() }()
			rows, err := st.LatencyStats(time.Now().Add(-time.Hour))
			if err != nil {
				t.Fatal(err)
			}
			out := map[string]int{}
			for _, r := range rows {
				if r.Transport == "relay" {
					out[r.Step] = r.Samples
				}
			}
			return out
		}
		// The handler moves the source's value before its outcome commits, so an
		// unrelated cycle whose read began in that window publishes the value
		// uncredited (correctly: its read began before the apply). Send the
		// action again, a bounded number of times, until one is credited.
		const attempts = 5
		sent := 0
		var s map[string]int
		for sent < attempts {
			seq, err := e.phone.Act("latency_test")
			if err != nil {
				t.Fatal(err)
			}
			sent++
			eventually(t, "the latency_test action applied", func() bool {
				if _, err := e.phone.Sync(); err != nil {
					t.Fatal(err)
				}
				return e.phone.Echoes[seq].Status == wire.StatusApplied
			})
			// The recorder flushes once a second; the nudged cycle follows the
			// apply within the publisher's debounce.
			for deadline := time.Now().Add(4 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
				if s = steps(); s[state.StepAppliedSaved] >= 1 {
					break
				}
			}
			if s[state.StepAppliedSaved] >= 1 {
				break
			}
		}
		// The two probes and every latency_test are timed read → applied; only
		// latency_test nudges a slice, and each credited save writes
		// applied_saved and read_saved together.
		eventually(t, "a read_applied sample per action", func() bool {
			s = steps()
			return s[state.StepReadApplied] >= 2+sent
		})
		if s[state.StepAppliedSaved] < 1 || s[state.StepAppliedSaved] > sent || s[state.StepReadSaved] != s[state.StepAppliedSaved] {
			t.Fatalf("samples after %d actions: %+v, want 1..%d applied_saved with as many read_saved", sent, s, sent)
		}
		// The relay's mailbox events are timed arrival → read, and the
		// credited apply's handling gives its nudge_saved (live link R7).
		eventually(t, "event_read and nudge_saved samples", func() bool {
			s = steps()
			return s[state.StepEventRead] >= 1 && s[state.StepNudgeSaved] >= 1
		})
	})
}

// slowSource is a slice of one record whose read takes d on the bubble's
// clock; its payload changes each time n moves.
type slowSource struct {
	kind hubslices.Kind
	n    *atomic.Int64
	d    time.Duration
}

func (s slowSource) Kind() hubslices.Kind { return s.kind }
func (s slowSource) Items(context.Context) ([]hubslices.Item, error) {
	time.Sleep(s.d)
	return []hubslices.Item{{ID: "7", Payload: []byte(`{"v":` + strconv.FormatInt(s.n.Load(), 10) + `}`)}}, nil
}

// TestFreshSliceGivesNoSlowSample: an action whose slices already show its
// result is closed by the first cycle that handles one of them, unchanged;
// another action's write of the same slice 30 s later is not its. It runs on
// a whole hub and reads the samples as `hub diagnostics` does.
func TestFreshSliceGivesNoSlowSample(t *testing.T) {
	const (
		readTime  = 15 * time.Millisecond
		unrelated = "unrelated_change"
	)
	for _, action := range []string{"board_target_status", "tune_feed_request"} {
		t.Run(action, func(t *testing.T) {
			bubble(t, func(t *testing.T) {
				kinds := handlers.NudgeTable[action]
				if len(kinds) == 0 {
					t.Fatalf("%s nudges nothing", action)
				}
				var nudges []string
				for _, k := range kinds {
					nudges = append(nudges, string(k))
				}
				var n, ticks atomic.Int64
				e := runEndToEnd(t, "", func(o *Options) {
					// The bubble's clock stands still while the hub works; a real
					// one does not, so no two readings are equal.
					o.Clock = func() time.Time { return time.Now().Add(time.Duration(ticks.Add(1))) }
					o.Register = func(d *actions.Dispatcher) {
						d.Register(action, func(context.Context, actions.Request) actions.Outcome {
							return actions.Outcome{Status: wire.StatusApplied}
						}, actions.KindOptions{Nudges: nudges})
						d.Register(unrelated, func(context.Context, actions.Request) actions.Outcome {
							n.Add(1)
							return actions.Outcome{Status: wire.StatusApplied}
						}, actions.KindOptions{Nudges: nudges})
					}
					o.Sources = func(*state.Store) []hubslices.Source {
						var out []hubslices.Source
						for _, k := range kinds {
							out = append(out, slowSource{k, &n, readTime})
						}
						return out
					}
				})
				act := func(kind string) {
					t.Helper()
					seq, err := e.phone.Act(kind)
					if err != nil {
						t.Fatal(err)
					}
					eventually(t, kind+" applied", func() bool {
						if _, err := e.phone.Sync(); err != nil {
							t.Fatal(err)
						}
						return e.phone.Echoes[seq].Status == wire.StatusApplied
					})
				}
				time.Sleep(5 * time.Second) // the slices are published and past the spacing
				act(action)
				time.Sleep(30 * time.Second)
				act(unrelated)
				time.Sleep(5 * time.Second) // its cycle, and the recorder's flush

				st, err := state.OpenReadOnly(e.dir)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = st.Close() }()
				_, rows, err := st.LatencyStatsWithKinds(time.Now().Add(-time.Hour))
				if err != nil {
					t.Fatal(err)
				}
				got := map[string][]state.LatencyRow{}
				for _, r := range rows {
					if r.Step != state.StepReadApplied {
						got[r.Kind] = append(got[r.Kind], r)
					}
				}
				want := []state.LatencyRow{{Step: state.StepNudgeSaved, Transport: "relay", Kind: action, P50: readTime, P90: readTime, Samples: 1}}
				if !slices.Equal(got[action], want) {
					t.Errorf("samples of %s\n got  %+v\n want %+v", action, got[action], want)
				}
				// The later change was written, and is timed as its own action's.
				if len(got[unrelated]) != 3 {
					t.Errorf("samples of the later write: %+v, want nudge_saved, applied_saved and read_saved", got[unrelated])
				}
			})
		})
	}
}

// TestMeasureLoopFlushesOnStop: what the recorder holds when the hub stops is
// written by the loop's last flush.
func TestMeasureLoopFlushesOnStop(t *testing.T) {
	bubble(t, func(t *testing.T) {
		st, err := state.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.Close() })
		h := &hubRuntime{st: st}
		h.lat = measure.New(st, nil)
		now := time.Now()
		h.lat.Applied("relay", "", now.Add(-5*time.Millisecond), now, nil, "", false)
		ctx, cancel := context.WithCancel(context.Background())
		cancel() // stopped before the first tick
		h.measureLoop(ctx)
		rows, err := st.LatencyStats(now.Add(-time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 || rows[0].Step != state.StepReadApplied || rows[0].Samples != 1 {
			t.Fatalf("rows after stop %+v, want the one buffered read_applied", rows)
		}
	})
}

// feedPort is a session host whose sessions all run idle and take every line.
type feedPort struct {
	noSessionHost
	sessions []int64
	at       time.Time
}

func (p feedPort) Live(_ context.Context, id int64) (handlers.LiveRun, bool, error) {
	if !slices.Contains(p.sessions, id) {
		return handlers.LiveRun{}, false, nil
	}
	return handlers.LiveRun{SessionID: id, Run: 1, Agent: "claude", StartedAt: p.at}, true, nil
}

func (p feedPort) RunsWithPrompts(context.Context) (map[int64]time.Time, map[int64]bool, error) {
	out := map[int64]time.Time{}
	for _, id := range p.sessions {
		out[id] = p.at
	}
	return out, nil, nil
}

func (feedPort) Deliver(context.Context, handlers.DeliverRequest) (handlers.DeliverResult, error) {
	return handlers.DeliverResult{Outcome: handlers.DeliverSubmitted}, nil
}

// feedHub is a whole hub over a database (so its actions are the ones
// handlers.Register registers) with a linked phone that may type into the
// running Claude sessions 7 and 8; session 9's agent has ended.
type feedHub struct {
	t   *testing.T
	e   endToEnd
	dir string // of the sessions' transcripts
}

func newFeedHub(t *testing.T) *feedHub {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	folder, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &feedHub{t: t, dir: filepath.Join(home, ".claude", "projects", agentlog.Slug(folder))}
	if err := os.MkdirAll(f.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	d, project := fileDB(t)
	port := feedPort{sessions: []int64{7, 8}, at: time.Now().Add(-time.Minute)}
	for _, id := range []int64{7, 8, 9} {
		if _, err := d.Exec(`INSERT INTO terminal_sessions (id, project_id, kind, title, folder_path, agent_session_id, agent_state, agent_state_at)
VALUES (?, ?, 'claude', 'Session', ?, ?, 'waiting', ?)`, id, project, folder, feedConv(id), db.AgentStateStamp(time.Now())); err != nil {
			t.Fatal(err)
		}
		f.say(id, "hello")
	}
	var ticks atomic.Int64
	f.e = runEndToEnd(t, "", func(o *Options) {
		o.DB, o.Sessions = d, port
		// As in TestFreshSliceGivesNoSlowSample: no two readings are equal.
		o.Clock = func() time.Time { return time.Now().Add(time.Duration(ticks.Add(1))) }
	})
	c := f.e.rig.dial()
	defer func() { _ = c.Close() }()
	if a, err := c.Do(ControlRequest{Op: OpAllow, Device: f.e.phone.ID().String(), Grant: string(link.GrantTyping), On: true}); err != nil || !a.OK {
		t.Fatalf("allow typing: %+v, %v", a, err)
	}
	time.Sleep(feedLiveness)
	return f
}

func feedConv(id int64) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", id) }

// say appends one agent message to session id's transcript: its feed changes
// at the next read.
func (f *feedHub) say(id int64, text string) {
	f.t.Helper()
	line, err := json.Marshal(map[string]any{"type": "assistant", "uuid": text, "timestamp": time.Now().UTC().Format(time.RFC3339),
		"message": map[string]any{"id": text, "role": "assistant", "content": []map[string]any{{"type": "text", "text": text}}}})
	if err != nil {
		f.t.Fatal(err)
	}
	file, err := os.OpenFile(filepath.Join(f.dir, feedConv(id)+".jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := file.Write(append(line, '\n')); err != nil {
		f.t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		f.t.Fatal(err)
	}
}

// act sends kind for session id and waits until the phone sees it applied.
func (f *feedHub) act(kind string, id int64, params map[string]string) {
	f.t.Helper()
	a := f.e.phone.NewAction(kind)
	entity := strconv.FormatInt(id, 10)
	a.EntityID = &entity
	for k, v := range params {
		a.Params[k] = json.RawMessage(v)
	}
	seq, err := f.e.phone.Queue(a)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := f.e.phone.Send(seq); err != nil {
		f.t.Fatal(err)
	}
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := f.e.phone.Sync(); err != nil {
			f.t.Fatal(err)
		}
		if f.e.phone.Echoes[seq].Status == wire.StatusApplied {
			return
		}
		if time.Now().After(deadline) {
			f.t.Fatalf("%s for session %d is %q, not applied", kind, id, f.e.phone.Echoes[seq].Status)
		}
	}
}

func (f *feedHub) input(id int64) { f.act("session_input", id, map[string]string{"text": `"go on"`}) }

// openChat opens session id's chat, whose feed is not published, and checks
// that the save which shows it closed the opening's wait with every step. It
// ends before the source re-reads a live feed (its 3 s), so no re-read did.
func (f *feedHub) openChat(id int64) {
	f.t.Helper()
	const action = "session_chat_request"
	before, want := len(f.published()), f.steps(action)
	for step := range feedWritten {
		want[step]++
	}
	start := time.Now()
	f.request(id)
	time.Sleep(feedFlush)
	if d := time.Since(start); d >= feedReRead {
		f.t.Fatalf("the check came %v after the request, not before a re-read", d)
	}
	if got := len(f.published()); got != before+1 {
		f.t.Fatalf("%d feeds published after opening session %d's chat, want %d", got, id, before+1)
	}
	f.wantSteps(fmt.Sprintf("after opening session %d's chat", id), action, want)
}

func (f *feedHub) request(id int64) {
	f.act("session_chat_request", id, map[string]string{"session_id": strconv.FormatInt(id, 10)})
}

// published is the session_chat records of the zone: name to payload hash.
func (f *feedHub) published() map[string]string {
	f.t.Helper()
	st, err := state.OpenReadOnly(f.e.dir)
	if err != nil {
		f.t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	known, err := st.SliceHashes(string(hubslices.KindSessionChat))
	if err != nil {
		f.t.Fatal(err)
	}
	out := map[string]string{}
	for name, s := range known {
		out[name] = s.Hash
	}
	return out
}

// steps is the samples of action so far, by step.
func (f *feedHub) steps(action string) map[string]int {
	f.t.Helper()
	st, err := state.OpenReadOnly(f.e.dir)
	if err != nil {
		f.t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	_, rows, err := st.LatencyStatsWithKinds(time.Now().Add(-time.Hour))
	if err != nil {
		f.t.Fatal(err)
	}
	out := map[string]int{}
	for _, r := range rows {
		if r.Kind == action {
			out[r.Step] = r.Samples
		}
	}
	return out
}

func (f *feedHub) wantSteps(when, action string, want map[string]int) {
	f.t.Helper()
	if got := f.steps(action); !maps.Equal(got, want) {
		f.t.Fatalf("%s: samples of %s %v, want %v", when, action, got, want)
	}
}

// feedSettle is long enough for the feed's next read, its cycle and the
// recorder's flush, and shorter than the publisher's full diff.
const feedSettle = 6 * time.Second

// feedLiveness is long enough for the hub to know which sessions run: a feed
// first read before that changes as it turns live.
const feedLiveness = 10 * time.Second

// feedReRead is how often the source reads a live feed again; feedFlush covers
// a nudged cycle and the recorder's flush and is shorter.
const (
	feedReRead = 3 * time.Second
	feedFlush  = 1500 * time.Millisecond
)

var (
	feedReadOnly = map[string]int{state.StepReadApplied: 1}
	feedWritten  = map[string]int{state.StepReadApplied: 1, state.StepNudgeSaved: 1, state.StepAppliedSaved: 1, state.StepReadSaved: 1}
)

// TestColdChatOpenClosesOnItsFirstSave: the first open of a chat is measured
// by the save that shows it, not by the source's later re-read, which a
// finished session never gets.
func TestColdChatOpenClosesOnItsFirstSave(t *testing.T) {
	for name, id := range map[string]int64{"live": 7, "finished": 9} {
		t.Run(name, func(t *testing.T) {
			bubble(t, func(t *testing.T) {
				f := newFeedHub(t)
				f.openChat(id)
				f.wantSteps("after the open", "session_chat_request", feedWritten)
				feed := f.published()
				time.Sleep(feedSettle)
				if !maps.Equal(f.published(), feed) {
					t.Fatal("the feed changed after the open: it was not opened as it stays")
				}
				f.wantSteps("after later re-reads", "session_chat_request", feedWritten)
			})
		})
	}
}

// TestChatRequestOnFreshFeedClosesAtOnce: a chat opened again while its feed
// is published and unchanged is closed by the source's next read of that feed;
// nothing is written for it. Neither the nudged cycle, which finds the feed as
// it was read before the request, nor the write of another open chat's feed
// closes it.
func TestChatRequestOnFreshFeedClosesAtOnce(t *testing.T) {
	bubble(t, func(t *testing.T) {
		const action = "session_chat_request"
		f := newFeedHub(t)
		f.openChat(8)
		f.openChat(7)
		time.Sleep(feedSettle)
		// The source ticks from the bubble's start, a whole second: go on just
		// past a tick, so that the next re-read is after the first check.
		now := time.Now()
		time.Sleep(now.Truncate(feedReRead).Add(feedReRead + 500*time.Millisecond).Sub(now))
		want, feed := f.steps(action), f.published()
		f.request(7)
		f.say(8, "other")
		time.Sleep(feedFlush)
		want[state.StepReadApplied]++
		f.wantSteps("before the feed's re-read", action, want)
		time.Sleep(feedSettle - feedFlush)
		want[state.StepNudgeSaved]++
		f.wantSteps("after an unchanged re-read", action, want)
		var written []string
		for name, hash := range f.published() {
			if feed[name] != hash {
				written = append(written, name)
			}
		}
		if !slices.Equal(written, []string{"session_chat-8"}) {
			t.Fatalf("feeds written %v, want session 8's only", written)
		}
	})
}

// TestChatRequestOnFinishedOpenChatGivesNoSample pins a known limit: a chat of
// a finished session requested again while it is watched. Its feed is not read
// again, so nothing shows the request: its wait ends after SaveWait with only
// the read_applied every action has, and no later handling closes it.
func TestChatRequestOnFinishedOpenChatGivesNoSample(t *testing.T) {
	bubble(t, func(t *testing.T) {
		const action = "session_chat_request"
		f := newFeedHub(t)
		f.openChat(9)
		want := f.steps(action)
		f.request(9)
		time.Sleep(measure.SaveWait + 2*time.Second)
		want[state.StepReadApplied]++
		f.wantSteps("after SaveWait", action, want)
		f.openChat(8) // a later open gets its own samples only
	})
}

// TestSessionInputClosesOnFeedWrite: a phone line's wait is not closed by the
// reads that find the feed as it was, only by the one that is written.
func TestSessionInputClosesOnFeedWrite(t *testing.T) {
	bubble(t, func(t *testing.T) {
		const action = "session_input"
		f := newFeedHub(t)
		f.openChat(7)
		feed := f.published()
		f.input(7)
		time.Sleep(feedSettle)
		if !maps.Equal(f.published(), feed) {
			t.Fatal("the feed was written before the agent spoke")
		}
		f.wantSteps("after unchanged re-reads", action, feedReadOnly)
		f.say(7, "done")
		time.Sleep(feedSettle)
		f.wantSteps("after the feed changed", action, feedWritten)
	})
}

// TestTwoOpenChatsCloseOnlyTheirOwn: with two chats open, the write of
// another session's feed does not close a line's wait.
func TestTwoOpenChatsCloseOnlyTheirOwn(t *testing.T) {
	bubble(t, func(t *testing.T) {
		const action = "session_input"
		f := newFeedHub(t)
		f.openChat(7)
		f.openChat(8)
		feed := f.published()
		f.input(7)
		f.say(8, "other")
		time.Sleep(feedSettle)
		if maps.Equal(f.published(), feed) {
			t.Fatal("session 8's feed was not written")
		}
		f.wantSteps("after session 8's feed", action, feedReadOnly)
		f.say(7, "done")
		time.Sleep(feedSettle)
		f.wantSteps("after session 7's feed", action, feedWritten)
	})
}

// TestSessionInputUnwatchedFeedGivesNoSavedSample: a line sent with no chat
// open has no feed to show it; its wait ends after the recorder's 60 s, so a
// chat opened later does not close it with a sample of minutes.
func TestSessionInputUnwatchedFeedGivesNoSavedSample(t *testing.T) {
	bubble(t, func(t *testing.T) {
		const action = "session_input"
		f := newFeedHub(t)
		f.input(7)
		f.say(7, "done")
		time.Sleep(61 * time.Second)
		f.wantSteps("after 60 s without a chat", action, feedReadOnly)
		f.openChat(7) // its feed is written now
		f.wantSteps("after a later chat", action, feedReadOnly)
	})
}
