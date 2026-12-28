package sources

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	hubslices "watchtower/internal/hub/slices"
	"watchtower/internal/logcanary"
	"watchtower/internal/macload"
	"watchtower/internal/tower/api"
)

// macLoadStart is when the tests' bubble starts, on their clock.
var macLoadStart = time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)

// macLoadEnv is a workspace folder with a service over a fake reader. Its
// tests run in a synctest bubble.
type macLoadEnv struct {
	t       *testing.T
	dir     string
	on      atomic.Bool
	reads   atomic.Int32
	began   time.Time
	readErr error
	history *macload.History
}

func newMacLoadEnv(t *testing.T) *macLoadEnv {
	dir := filepath.Join(t.TempDir(), "macload")
	e := &macLoadEnv{t: t, dir: dir, began: time.Now(), history: macload.OpenHistory(dir)}
	e.on.Store(true)
	return e
}

func (e *macLoadEnv) now() time.Time { return macLoadStart.Add(time.Since(e.began)) }

// Read implements macload.Reader: a CPU 34.2% busy, all else fixed.
func (e *macLoadEnv) Read() (macload.Counters, error) {
	e.reads.Add(1)
	if e.readErr != nil {
		return macload.Counters{}, e.readErr
	}
	at := e.now()
	ms := uint64(at.UnixMilli())
	return macload.Counters{
		At: at, CPUBusy: new(342 * ms), CPUTotal: new(1000 * ms),
		MemUsed: new(uint64(44_023_414_784)), MemTotal: new(uint64(68_719_476_736)), SwapUsed: new(uint64(2_147_483_648)),
		Pressure: macload.PressureNormal,
		DiskFree: new(uint64(227_633_266_688)), DiskTotal: new(uint64(994_662_584_320)),
	}, nil
}

// open is the source as a starting hub builds it.
func (e *macLoadEnv) open() *MacLoad {
	return NewMacLoad(MacLoadOptions{
		Service: macload.NewService(macload.Options{Reader: e, History: e.history, Enabled: e.on.Load, Now: e.now, Logf: e.t.Logf}),
		Path:    e.file(),
	})
}

func (e *macLoadEnv) file() string { return filepath.Join(e.dir, "phone.json") }

func (e *macLoadEnv) minute(ago time.Duration, cpu float64) {
	e.t.Helper()
	require.NoError(e.t, e.history.Append(macload.Sample{
		At: e.now().Add(-ago), CPU: new(cpu),
		MemUsed: new(uint64(44_023_414_784)), MemTotal: new(uint64(68_719_476_736)), SwapUsed: new(uint64(0)),
		Pressure: macload.PressureWarning,
		DiskFree: new(uint64(227_633_266_688)), DiskTotal: new(uint64(994_662_584_320)),
		ReadPerSecond: new(1_048_576.4), WrittenPerSecond: new(524_288.0),
	}))
}

// macLoadRecords are the source's records by id.
func macLoadRecords(t *testing.T, m *MacLoad) map[string]string {
	t.Helper()
	items, err := m.Items(context.Background())
	require.NoError(t, err)
	got := map[string]string{}
	for _, it := range items {
		got[it.ID] = string(it.Payload)
	}
	return got
}

func TestMacLoad_RecordsMatchTheFixtures(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newMacLoadEnv(t)
		e.minute(50*time.Minute, 20)
		e.minute(49*time.Minute, 90.04)
		// 30 minutes asleep, then a minute in which only memory could be read.
		require.NoError(t, e.history.Append(macload.Sample{At: e.now().Add(-19 * time.Minute), MemUsed: new(uint64(1 << 34))}))
		m := e.open()
		require.True(t, m.RefreshNow(context.Background()))
		require.True(t, m.RefreshHistory(macload.PeriodHour))
		require.True(t, m.RefreshHistory(macload.PeriodYear))

		got := macLoadRecords(t, m)
		require.Len(t, got, 3)
		for id, golden := range map[string]string{
			"now":          "testdata/mac_load_now.json",
			"history-hour": "testdata/mac_load_history_hour.json",
			"history-year": "testdata/mac_load_history_year.json",
		} {
			if *updateUsageFixture {
				require.NoError(t, os.WriteFile(golden, []byte(got[id]), 0o644))
			}
			want, err := os.ReadFile(golden)
			require.NoError(t, err, "run with -update")
			assert.Equal(t, string(want), got[id], "%s is stale: run with -update", golden)
		}
	})
}

// A phone's chart holds at most 120 points and fits its record with room to
// spare.
func TestMacLoad_AFullHistoryStaysUnder32KiB(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newMacLoadEnv(t)
		full := macload.Series{Start: e.now(), End: e.now(), Step: 73 * time.Hour}
		for range macLoadPoints {
			full.Points = append(full.Points, macload.Sample{
				At: e.now(), CPU: new(88.88), CPUPeak: new(99.99),
				MemUsed: new(uint64(1) << 40), SwapUsed: new(uint64(1) << 40),
				DiskFree: new(uint64(1) << 41), DiskTotal: new(uint64(3) << 42),
				ReadPerSecond: new(98_765_432_109.0), WrittenPerSecond: new(98_765_432_109.0),
			})
		}
		payload, err := macLoadHistoryPayload(macload.PeriodYear, full)
		require.NoError(t, err)
		assert.Less(t, len(payload), 32<<10)

		for i := range 24 * 60 {
			e.minute(time.Duration(i)*time.Minute, 10)
		}
		m := e.open()
		require.True(t, m.RefreshHistory(macload.PeriodDay))
		var day struct {
			Period string `json:"period"`
			api.MacLoadHistory
		}
		require.NoError(t, json.Unmarshal([]byte(macLoadRecords(t, m)["history-day"]), &day))
		assert.Equal(t, "day", day.Period)
		assert.Len(t, day.Points, 120)
	})
}

func TestMacLoad_ARestartReturnsTheSameBytes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newMacLoadEnv(t)
		e.minute(5*time.Minute, 20)
		m := e.open()
		require.True(t, m.RefreshNow(context.Background()))
		require.True(t, m.RefreshHistory(macload.PeriodDay))
		want := macLoadRecords(t, m)
		m.Save()
		info, err := os.Stat(e.file())
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
		reads := e.reads.Load()

		time.Sleep(3 * time.Hour)
		assert.Equal(t, want, macLoadRecords(t, e.open()))
		assert.Equal(t, reads, e.reads.Load(), "a restart takes no sample")
	})
}

// Without a readable file the record is the newest minute there is, with that
// minute's own time.
func TestMacLoad_WithoutTheFileNowIsTheNewestMinute(t *testing.T) {
	const newest = `{"at":"2026-12-25T09:59:00Z","cpu_percent":41.3,"disk_free":227633266688,"disk_total":994662584320,` +
		`"enabled":true,"mem_pressure":"warning","mem_total":68719476736,"mem_used":44023414784,"swap_used":0}`
	valid := `{"now":` + newest + `,"history":{`
	for name, tc := range map[string]struct {
		file   string
		logged bool // damaged, not merely absent
	}{
		"missing":          {"", false},
		"no now":           {`{"history":{}}`, false},
		"no payload":       {`{}`, false},
		"cut short":        {`{"now":{"enabled":true,"at":"2026-`, true},
		"now is null":      {`{"now":null}`, true},
		"now has no time":  {`{"now":{"enabled":true}}`, true},
		"unknown period":   {valid + `"decade":{"enabled":true}}}`, true},
		"chart is no JSON": {valid + `"day":7}}`, true},
		"chart has no end": {valid + `"day":{"enabled":true}}}`, true},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				e := newMacLoadEnv(t)
				e.minute(48*time.Hour+3*time.Minute, 10)
				e.minute(48*time.Hour+time.Minute, 41.26)
				if tc.file != "" {
					require.NoError(t, os.WriteFile(e.file(), []byte(tc.file), 0o600))
				}
				sink := logcanary.Capture(t)
				m := e.open()
				for range 2 {
					assert.Equal(t, map[string]string{"now": newest}, macLoadRecords(t, m))
				}
				assert.Zero(t, e.reads.Load())
				if tc.logged {
					assertOneCopyLine(t, sink.String(), e.dir)
				} else {
					assert.Empty(t, sink.String())
				}
			})
		})
	}
}

// assertOneCopyLine: the damaged phone.json was logged once, by class only
// (FILES-01).
func assertOneCopyLine(t *testing.T, logged, dir string) {
	t.Helper()
	assert.Equal(t, 1, strings.Count(logged, "\n"), logged)
	assert.Contains(t, logged, "reading the phone's copy failed (error: ")
	for _, private := range []string{dir, "phone.json", "decade", "2026-12-25"} {
		assert.NotContains(t, logged, private)
	}
}

// While the history cannot be read either, each cycle looks at the file
// again; its failure is still one line.
func TestMacLoad_AnUnreadableCopyIsLoggedOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newMacLoadEnv(t)
		require.NoError(t, os.WriteFile(e.dir, nil, 0o600)) // a file where the folder belongs
		sink := logcanary.Capture(t)
		m := e.open()
		for range 3 {
			_, err := m.Items(context.Background())
			require.ErrorIs(t, err, hubslices.ErrKeepPublished)
		}
		assert.Equal(t, 1, strings.Count(sink.String(), "reading the phone's copy failed"), sink.String())
		assert.Equal(t, 1, strings.Count(sink.String(), "the newest minute failed"), sink.String())
		assert.NotContains(t, sink.String(), e.dir)
		assert.NotContains(t, sink.String(), "phone.json")
	})
}

// A history that cannot be read is not an empty one: without the error the
// publisher would delete the phone's last numbers.
func TestMacLoad_AnUnreadableHistoryIsAnErrorAndIsReadAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newMacLoadEnv(t)
		require.NoError(t, os.WriteFile(e.dir, nil, 0o600)) // a file where the folder belongs
		m := e.open()
		for range 2 {
			items, err := m.Items(context.Background())
			require.ErrorIs(t, err, hubslices.ErrKeepPublished)
			assert.Empty(t, items)
		}
		// A measurement does not wait for the history.
		measured := e.open()
		require.True(t, measured.RefreshNow(context.Background()))
		assert.Contains(t, macLoadRecords(t, measured)["now"], `"cpu_percent":34.2`)

		require.NoError(t, os.Remove(e.dir))
		e.minute(time.Hour, 10)
		assert.Contains(t, macLoadRecords(t, m)["now"], `"cpu_percent":10`)
	})
}

// The live reading can fail while the history can be read: the file then
// holds charts alone, and they survive a restart.
func TestMacLoad_AChartWithoutNowSurvivesARestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newMacLoadEnv(t)
		m := e.open()
		require.True(t, m.RefreshHistory(macload.PeriodDay))
		want := macLoadRecords(t, m)
		require.Len(t, want, 1)
		m.Save()
		assert.Equal(t, want, macLoadRecords(t, e.open()))
	})
}

// Dropping what was published wakes the timer once, also when the file
// cannot be removed and each On tries again.
func TestMacLoad_ADropWakesTheTimerOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newMacLoadEnv(t)
		m := e.open()
		require.True(t, m.RefreshNow(context.Background()))
		require.NoError(t, os.MkdirAll(filepath.Join(e.file(), "x"), 0o700)) // cannot be removed
		e.on.Store(false)
		require.False(t, m.On())
		select {
		case <-m.Wake():
		default:
			t.Fatal("not woken")
		}
		require.False(t, m.On())
		select {
		case <-m.Wake():
			t.Fatal("woken again")
		default:
		}
	})
}

func TestMacLoad_NothingCollectedMeansNoRecords(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newMacLoadEnv(t)
		m := e.open()
		assert.Empty(t, macLoadRecords(t, m))
		m.Save()
		assert.NoFileExists(t, e.file(), "nothing to keep")
	})
}

func TestMacLoad_OffDropsTheRecordsAndTheFile(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newMacLoadEnv(t)
		m := e.open()
		require.True(t, m.RefreshNow(context.Background()))
		m.Save()
		require.FileExists(t, e.file())

		// Off while the daemon was stopped: the next one drops the file.
		e.on.Store(false)
		assert.False(t, e.open().On())
		assert.NoFileExists(t, e.file())

		// Off while this one runs.
		assert.Empty(t, macLoadRecords(t, m))
		m.Request(macload.PeriodDay, e.now())
		assert.Empty(t, m.Asked(e.now()))
		assert.False(t, m.RefreshNow(context.Background()))
		assert.False(t, m.RefreshHistory(macload.PeriodDay))
		m.Save()
		assert.NoFileExists(t, e.file())
	})
}

// A request made before the switch went off does not come back with it.
func TestMacLoad_OffForgetsTheRequests(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newMacLoadEnv(t)
		m := e.open()
		m.Request(macload.PeriodDay, e.now())
		require.Equal(t, []macload.Period{macload.PeriodDay}, m.Asked(e.now()))
		e.on.Store(false)
		require.False(t, m.On())
		e.on.Store(true)
		assert.Empty(t, m.Asked(e.now()))
	})
}

// A machine that cannot be read is as good as off: no capability, no records.
func TestMacLoad_AnUnreadableMachineIsOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newMacLoadEnv(t)
		e.readErr = macload.ErrUnsupported
		m := e.open()
		assert.True(t, m.On(), "nobody has asked it yet")
		assert.False(t, m.RefreshNow(context.Background()))
		assert.False(t, m.On())
	})
}

// A reading that fails keeps the last numbers: their age tells the phone.
func TestMacLoad_AFailedReadingKeepsTheLastNumbers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newMacLoadEnv(t)
		m := e.open()
		require.True(t, m.RefreshNow(context.Background()))
		want := macLoadRecords(t, m)
		e.readErr = os.ErrPermission
		time.Sleep(5 * time.Second)
		assert.False(t, m.RefreshNow(context.Background()))
		assert.Equal(t, want, macLoadRecords(t, m))
	})
}

// FILES-01: a write that fails is logged once and without the path, which
// holds the user's and the workspace's names.
func TestMacLoad_AFailedWriteIsLoggedOnceWithoutThePath(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newMacLoadEnv(t)
		m := e.open()
		require.True(t, m.RefreshNow(context.Background()))
		require.NoError(t, os.WriteFile(e.dir, nil, 0o600)) // a file where the folder belongs
		sink := logcanary.Capture(t)
		m.Save()
		m.Save()
		assert.Equal(t, 1, bytes.Count([]byte(sink.String()), []byte("\n")), sink.String())
		assert.NotContains(t, sink.String(), e.dir)
		assert.NotContains(t, sink.String(), "phone.json")
	})
}
