package hub

import (
	"context"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"watchtower/internal/hub/actions"
	"watchtower/internal/hub/actions/handlers"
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
