package hub

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
	"unsafe"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/hub/hubtest"
	"watchtower/internal/hub/secure"
	hubslices "watchtower/internal/hub/slices"
	"watchtower/internal/hub/slices/sources"
	"watchtower/internal/hub/state"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/memfake"
	"watchtower/internal/hub/wire"
	"watchtower/internal/macload"
	"watchtower/internal/policy"
	"watchtower/internal/policy/policytest"
)

// loadReader is a Mac whose load can always be read; it counts the readings.
type loadReader struct{ reads atomic.Int32 }

func (r *loadReader) Read() (macload.Counters, error) {
	r.reads.Add(1)
	at := time.Now()
	ms := uint64(at.UnixMilli())
	return macload.Counters{At: at, CPUBusy: new(25 * ms), CPUTotal: new(100 * ms), MemUsed: new(uint64(1 << 34))}, nil
}

// loadWrite is one record the publisher saved.
type loadWrite struct {
	id string
	at time.Duration // since the hub started
}

// loadRig is a hub that publishes the Mac's load, in a bubble. stop and start
// are a restart of the daemon over the same files.
type loadRig struct {
	t      *testing.T
	d      *db.DB
	mode   string
	fake   *memfake.Fake
	on     atomic.Bool
	reader loadReader
	h      *hubRuntime
	w      *wiring
	cancel context.CancelFunc

	mu     sync.Mutex
	began  time.Time
	writes []loadWrite
}

func newLoadRig(t *testing.T, mode string, kind transport.Kind) *loadRig {
	t.Helper()
	r := &loadRig{t: t, mode: mode, fake: memfake.New(kind, nil)}
	r.d, _ = fileDB(t)
	r.on.Store(true)
	return r
}

func (r *loadRig) dir() string {
	path, err := mainFile(context.Background(), r.d)
	require.NoError(r.t, err)
	return filepath.Join(filepath.Dir(path), "macload")
}

func (r *loadRig) file() string { return filepath.Join(r.dir(), "phone.json") }

func (r *loadRig) start() {
	r.t.Helper()
	o := Options{DB: r.d, MacLoad: macload.NewService(macload.Options{
		Reader: &r.reader, History: macload.OpenHistory(r.dir()), Enabled: r.on.Load, Now: time.Now, Logf: r.t.Logf,
	})}
	if r.h == nil {
		r.h, r.w = wiringRigIn(r.t, o, r.mode)
		p, err := hubtest.New(hubtest.Config{})
		require.NoError(r.t, err)
		require.NoError(r.t, r.h.st.WithTx(context.Background(), func(tx *sql.Tx) error { return state.LinkDevice(tx, p.Device()) }))
	} else {
		r.h, r.w = wiringOver(r.t, o, r.mode, r.h.st, r.h.kr)
	}
	r.h.tr = r.fake
	r.began, r.writes = time.Now(), nil
	published := []hubslices.Source{hubslices.HeartbeatSource(r.h.heartbeat(r.h.st, "Mac"))}
	for _, s := range r.w.set.Sources {
		if r.mode == policy.MobileAllowed || workbenchOnly(s.Kind()) {
			published = append(published, s)
		}
	}
	r.h.pub = hubslices.NewPublisher(hubslices.Config{
		Store: r.h.st, Transport: r.fake, Sealer: secure.NewSealer(r.h.kr), DataZone: "data/hubtest-acme", Sources: published,
		OnSaved: func(kind hubslices.Kind, id string, at time.Time, unchanged bool) {
			if kind == hubslices.KindMacLoad && !unchanged {
				r.mu.Lock()
				defer r.mu.Unlock()
				r.writes = append(r.writes, loadWrite{id, at.Sub(r.began)})
			}
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	r.h.startWiring(ctx, r.w)
	h := r.h
	h.wg.Go(func() { _ = h.pub.Run(ctx) })
	// The supervisor's own tick, which a hub has anyway.
	h.wg.Go(func() {
		for {
			h.followMacLoad()
			select {
			case <-ctx.Done():
				return
			case <-time.After(checkEvery):
			}
		}
	})
	r.t.Cleanup(r.stop)
	time.Sleep(time.Second)
}

func (r *loadRig) stop() {
	if r.cancel == nil {
		return
	}
	r.cancel()
	r.cancel = nil
	r.h.wg.Wait()
	r.w.close()
	time.Sleep(time.Second) // a sampling runs on when its caller leaves
}

// ask is a phone's request for p, made ago and arriving now.
func (r *loadRig) ask(p macload.Period, ago time.Duration) {
	r.w.macLoad.Request(p, time.Now().Add(-ago))
}

// saved are the times id was saved at.
func (r *loadRig) saved(id string) []time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []time.Duration
	for _, w := range r.writes {
		if w.id == id {
			out = append(out, w.at)
		}
	}
	return out
}

// published are the records in the zone, by the publisher's own ledger.
func (r *loadRig) published() map[string]string {
	r.t.Helper()
	rows, err := r.h.st.SliceHashes(string(hubslices.KindMacLoad))
	require.NoError(r.t, err)
	out := map[string]string{}
	for name, rec := range rows {
		out[name] = rec.Hash
	}
	return out
}

// spaced checks that times are every apart, give or take the half second a
// first sample takes and the publisher's debounce.
func spaced(t *testing.T, times []time.Duration, every time.Duration) {
	t.Helper()
	for i := 1; i < len(times); i++ {
		assert.InDelta(t, every.Seconds(), (times[i] - times[i-1]).Seconds(), 1, "between %s and %s", times[i-1], times[i])
	}
}

func TestMacLoadTimer_NobodyLooksNothingRuns(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r := newLoadRig(t, policy.MobileAllowed, transport.KindRelay)
		r.start()
		time.Sleep(10 * time.Minute)
		assert.Zero(t, r.reader.reads.Load())
		assert.Empty(t, r.writes)
	})
}

func TestMacLoadTimer_OneRequestCountsForTwoMinutes(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r := newLoadRig(t, policy.MobileAllowed, transport.KindRelay)
		r.start()
		asked := time.Since(r.began)
		r.ask(macload.PeriodHour, 0)
		time.Sleep(3 * time.Minute)

		now := r.saved("now")
		require.NotEmpty(t, now)
		assert.LessOrEqual(t, now[len(now)-1], asked+2*time.Minute+time.Second)
		assert.Greater(t, now[len(now)-1], asked+110*time.Second)
		before, reads := r.published(), r.reader.reads.Load()
		assert.Len(t, before, 2)
		assert.FileExists(t, r.file())

		time.Sleep(10 * time.Minute)
		assert.Equal(t, before, r.published(), "the last records stay")
		assert.Equal(t, reads, r.reader.reads.Load())
	})
}

func TestMacLoadTimer_KeepsPublishingWhileAsked(t *testing.T) {
	for kind, every := range map[transport.Kind]time.Duration{
		transport.KindRelay: 5 * time.Second, transport.KindCloudKit: 30 * time.Second,
	} {
		t.Run(string(kind), func(t *testing.T) {
			bubble(t, func(t *testing.T) {
				r := newLoadRig(t, policy.MobileAllowed, kind)
				r.start()
				for range 6 {
					r.ask(macload.PeriodDay, 0)
					time.Sleep(time.Minute)
				}
				now, day := r.saved("now"), r.saved("history-day")
				assert.InDelta(t, 6*time.Minute/every, len(now), 1)
				spaced(t, now, every)
				assert.InDelta(t, 6, len(day), 1)
				spaced(t, day, time.Minute)
			})
		})
	}
}

func TestMacLoadTimer_TwoPhonesTwoPeriods(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r := newLoadRig(t, policy.MobileAllowed, transport.KindRelay)
		r.start()
		r.ask(macload.PeriodDay, 0)
		time.Sleep(10 * time.Second)
		asked := time.Since(r.began)
		r.ask(macload.PeriodWeek, 0)
		time.Sleep(2 * time.Second)
		week := r.saved("history-week")
		require.Len(t, week, 1, "with the next batch, not with the next minute")
		assert.LessOrEqual(t, week[0]-asked, hubslices.MaxDebounceWait+100*time.Millisecond, "the relay batch's window")

		// Only the second phone stays.
		for range 5 {
			time.Sleep(time.Minute)
			r.ask(macload.PeriodWeek, 0)
		}
		day := r.saved("history-day")
		assert.LessOrEqual(t, day[len(day)-1], 2*time.Minute+2*time.Second)
		assert.GreaterOrEqual(t, len(r.saved("history-week")), 5)
		assert.Contains(t, r.published(), "mac_load-history-day")
		assert.Contains(t, r.published(), "mac_load-history-week")
	})
}

// Off and on again within one iCloud wait dropped the records: a phone that
// asks then gets its chart at once.
func TestMacLoadTimer_OffAndOnWithinOneWait(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r := newLoadRig(t, policy.MobileAllowed, transport.KindCloudKit)
		r.start()
		r.ask(macload.PeriodDay, 0)
		time.Sleep(5 * time.Second)
		require.Len(t, r.published(), 2)
		r.on.Store(false)
		time.Sleep(checkEvery + time.Second)
		r.on.Store(true)
		time.Sleep(checkEvery + time.Second)
		require.Empty(t, r.published())
		reads := r.reader.reads.Load()

		r.ask(macload.PeriodDay, 0)
		time.Sleep(5 * time.Second)
		assert.Contains(t, r.published(), "mac_load-now")
		assert.Contains(t, r.published(), "mac_load-history-day")
		assert.Greater(t, r.reader.reads.Load(), reads)
	})
}

// A crash loses at most a minute: the file is written while the phone looks.
func TestMacLoadTimer_SavesEveryMinuteOfLooking(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r := newLoadRig(t, policy.MobileAllowed, transport.KindRelay)
		r.start()
		r.ask(macload.PeriodHour, 0)
		time.Sleep(50 * time.Second)
		assert.NoFileExists(t, r.file())
		time.Sleep(20 * time.Second) // the request still counts
		assert.FileExists(t, r.file())
	})
}

// Nothing of the load can be read after a restart: the phone keeps its last
// numbers, and neither its freshness nor a first load waits for them.
func TestMacLoad_AnUnreadableFolderHoldsUpNothingElse(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r := newLoadRig(t, policy.MobileAllowed, transport.KindRelay)
		r.start()
		r.ask(macload.PeriodHour, 0)
		time.Sleep(5 * time.Second)
		r.stop()
		before := r.published()
		require.Len(t, before, 2)

		require.NoError(t, os.RemoveAll(r.dir()))
		require.NoError(t, os.WriteFile(r.dir(), nil, 0o600)) // a file where the folder belongs
		r.start()
		fill, err := r.h.pub.FirstLoad()
		require.NoError(t, err)
		assert.True(t, fill.Ready)
		assert.Empty(t, fill.Missing)
		time.Sleep(15 * time.Minute)
		_, stuck := r.h.pub.StuckSince()
		assert.False(t, stuck)
		assert.Equal(t, before, r.published())
	})
}

// asleep is t after the Mac slept for d: the wall clock moved, the monotonic
// one stood still. Package time cannot build such a time, so its wall field
// (seconds above 30 bits of nanoseconds) is moved here.
func asleep(t time.Time, d time.Duration) time.Time {
	*(*uint64)(unsafe.Pointer(&t)) += uint64(d/time.Second) << 30 //nolint:gosec // G103: a test-only change of a local copy
	return t
}

// In real time: a bubble has no monotonic clock.
func TestMacLoadTimer_ASleepOfTheMacCounts(t *testing.T) {
	var slept time.Duration
	now := func() time.Time { return asleep(time.Now(), slept) }
	service := macload.NewService(macload.Options{
		Reader: &loadReader{}, History: macload.OpenHistory(t.TempDir()), Enabled: func() bool { return true }, Now: now, Logf: t.Logf,
	})
	published := 0
	timer := &macLoadTimer{
		src: sources.NewMacLoad(sources.MacLoadOptions{Service: service, Path: filepath.Join(t.TempDir(), "phone.json")}),
		now: now, onRelay: func() bool { return false }, publish: func(...hubslices.Kind) { published++ },
	}
	check := func() {
		timer.src.Request(macload.PeriodHour, now())
		_, looking := timer.check(context.Background())
		require.True(t, looking)
	}
	check()
	check()
	require.Equal(t, 1, published, "nothing is due yet")

	before := now()
	slept = time.Hour
	require.Less(t, now().Sub(before), time.Minute, "the monotonic clock stood still")
	require.GreaterOrEqual(t, now().Round(0).Sub(before.Round(0)), time.Hour)
	check()
	assert.Equal(t, 2, published)
	assert.WithinDuration(t, now(), timer.charted[macload.PeriodHour], time.Minute, "the chart too")
}

func TestMacLoadTimer_ALateRequestStartsNothing(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r := newLoadRig(t, policy.MobileAllowed, transport.KindRelay)
		r.start()
		r.ask(macload.PeriodHour, 2*time.Minute+time.Second)
		time.Sleep(5 * time.Minute)
		assert.Zero(t, r.reader.reads.Load())
		assert.Empty(t, r.published())
	})
}

func TestMacLoadTimer_ARestartChangesNothing(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r := newLoadRig(t, policy.MobileAllowed, transport.KindRelay)
		r.start()
		r.ask(macload.PeriodHour, 0)
		time.Sleep(33 * time.Second) // stopped between two writes of the file
		r.stop()
		want, reads := r.published(), r.reader.reads.Load()
		require.Len(t, want, 2)

		r.start()
		time.Sleep(10 * time.Minute)
		assert.Empty(t, r.writes)
		assert.Equal(t, want, r.published())
		assert.Equal(t, reads, r.reader.reads.Load())
	})
}

func TestMacLoadTimer_SwitchedOffWhileStopped(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r := newLoadRig(t, policy.MobileAllowed, transport.KindRelay)
		r.start()
		r.ask(macload.PeriodHour, 0)
		time.Sleep(10 * time.Second)
		r.stop()
		require.FileExists(t, r.file())
		require.NotEmpty(t, r.published())

		r.on.Store(false)
		r.start()
		assert.NoFileExists(t, r.file())
		assert.Empty(t, r.published())
	})
}

// The switch is followed while the hub runs, on the supervisor's tick.
func TestMacLoadTimer_FollowsTheSwitch(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r := newLoadRig(t, policy.MobileAllowed, transport.KindRelay)
		r.on.Store(false)
		r.start()
		published := 0
		r.h.sup.o.published = func(kinds []hubslices.Kind) {
			if slices.Contains(kinds, hubslices.KindHeartbeat) {
				published++
			}
		}
		capability := func() bool { return r.h.heartbeat(r.h.st, "Mac").MacLoad() }
		assert.False(t, capability())

		r.on.Store(true)
		time.Sleep(checkEvery + time.Second)
		assert.True(t, capability())
		assert.Equal(t, 1, published)
		r.ask(macload.PeriodHour, 0)
		time.Sleep(time.Minute)
		require.Len(t, r.published(), 2)

		r.on.Store(false)
		time.Sleep(checkEvery + time.Second)
		assert.False(t, capability())
		assert.Equal(t, 2, published)
		assert.Empty(t, r.published())
		assert.NoFileExists(t, r.file())
		reads := r.reader.reads.Load()
		time.Sleep(5 * time.Minute)
		assert.Equal(t, reads, r.reader.reads.Load())
		assert.Equal(t, 2, published, "only a change is told")
	})
}

// TestMacLoad_FromThePhoneUnderBothModes is the whole way: the capability in
// the heartbeat, the phone's request, the records it opens; and a refusal
// once the switch is off.
func TestMacLoad_FromThePhoneUnderBothModes(t *testing.T) {
	for _, mode := range []string{policy.MobileAllowed, policy.MobileWorkbenchOnly} {
		t.Run(mode, func(t *testing.T) {
			bubble(t, func(t *testing.T) {
				d, _ := fileDB(t)
				var on atomic.Bool
				on.Store(true)
				e := runEndToEnd(t, "", func(o *Options) {
					policytest.Set(t, map[string]any{"MobileSync": mode})
					o.DB = d
					o.MacLoad = macload.NewService(macload.Options{
						Reader: &loadReader{}, History: macload.OpenHistory(filepath.Join(t.TempDir(), "macload")),
						Enabled: on.Load, Now: time.Now, Logf: t.Logf,
					})
				})
				s, err := ReadStatus(e.rig.dir)
				require.NoError(t, err)
				records := func() map[string]string {
					recs, err := e.phone.OpenData(transport.DataZone(s.RelayDeviceID))
					require.NoError(t, err)
					out := map[string]string{}
					for _, rec := range recs {
						out[rec.Frame.ID] = string(rec.Frame.Payload)
					}
					return out
				}
				request := func(period string) wire.ActionRequest {
					a := e.phone.NewAction("mac_load_request")
					a.Params["period"], _ = json.Marshal(period)
					seq, err := e.phone.Queue(a)
					require.NoError(t, err)
					require.NoError(t, e.phone.Send(seq))
					time.Sleep(2 * time.Second)
					_, err = e.phone.Sync()
					require.NoError(t, err)
					return e.phone.Echoes[seq]
				}

				time.Sleep(2 * time.Second)
				assert.Contains(t, records()["heartbeat"], `"mac_load":"on"`)
				assert.Equal(t, wire.StatusApplied, request("week").Status)
				got := records()
				assert.Contains(t, got["mac_load-now"], `"cpu_percent":25`)
				assert.Contains(t, got["mac_load-history-week"], `"period":"week"`)
				assert.Equal(t, mode == policy.MobileAllowed, got["usage-tower"] != "", "usage is company data")

				on.Store(false)
				time.Sleep(2 * time.Second)
				got = records()
				assert.NotContains(t, got["heartbeat"], "mac_load")
				for id := range got {
					assert.False(t, strings.HasPrefix(id, "mac_load"), id)
				}
				refused := request("week")
				assert.Equal(t, wire.StatusFailed, refused.Status)
				require.NotNil(t, refused.Reason)
				assert.Equal(t, "not_supported", *refused.Reason)
			})
		})
	}
}

// A hub given no service (an older caller, a test) has no mac_load at all.
func TestMacLoad_WithoutTheService(t *testing.T) {
	bubble(t, func(t *testing.T) {
		d, _ := fileDB(t)
		h, w := wiringRig(t, Options{DB: d})
		t.Cleanup(w.close)
		synctest.Wait()
		assert.Nil(t, h.heartbeat(h.st, "Mac").MacLoad)
		h.followMacLoad()
		assert.Nil(t, w.macLoad)
		assert.Nil(t, w.macLoadTimer)
	})
}
