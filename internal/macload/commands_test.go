package macload

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/tower"
	"watchtower/internal/tower/api"
)

func callCommand(s *Service, command, params string) api.Response {
	var reg tower.Registry
	RegisterCommands(&reg, s)
	tw := tower.New(nil, tower.Options{Registry: &reg})
	return tw.Call(context.Background(), api.Request{
		V: api.EnvelopeVersion, ID: "c", Command: command, Params: json.RawMessage(params),
	}, tower.Origin{Transport: "socket"})
}

func requireResult(t *testing.T, resp api.Response, want string) {
	t.Helper()
	require.Equal(t, api.StatusOK, resp.Status, "%+v", resp.Refusal)
	assert.JSONEq(t, want, string(resp.Result))
}

func requireUnsupported(t *testing.T, resp api.Response, sentence string) {
	t.Helper()
	require.Equal(t, api.StatusRefused, resp.Status, "%s", resp.Result)
	assert.Equal(t, api.Refusal{Code: api.CodeUnsupported, Sentence: sentence}, *resp.Refusal)
}

const (
	wantNoMac    = "Couldn't show the load: Watchtower can measure it only on a Mac."
	wantNoPeriod = "Couldn't show the load: there is no such period."
	wantNoAnswer = "Couldn't show the load: this Mac's numbers can't be read right now."
)

func TestCommands_Get(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, t.TempDir())
		requireResult(t, callCommand(r.Service, "mac_load.get", `{}`), `{
			"enabled": true, "at": "2000-01-01T00:00:00Z", "cpu_percent": 25,
			"mem_used": 8, "mem_total": 16, "swap_used": 1, "mem_pressure": "warning",
			"disk_free": 40, "disk_total": 100}`)
	})
}

// A number that cannot be read is absent, a real zero is not.
func TestCommands_GetAbsentNumbers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, t.TempDir())
		r.read = func(at time.Time) (Counters, error) {
			return Counters{At: at, SwapUsed: new(uint64(0))}, nil
		}
		requireResult(t, callCommand(r.Service, "mac_load.get", `{}`),
			`{"enabled": true, "at": "2000-01-01T00:00:00Z", "swap_used": 0}`)
	})
}

func TestCommands_History(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, t.TempDir())
		requireResult(t, callCommand(r.Service, "mac_load.history", `{"period":"hour"}`), `{
			"enabled": true, "start": "1999-12-31T23:00:00Z", "end": "2000-01-01T00:00:00Z",
			"step_seconds": 60, "points": []}`)

		at := time.Now().Add(-2 * time.Minute)
		full := Sample{At: at, CPU: new(33.333), CPUPeak: new(99.96),
			MemUsed: new(uint64(8)), MemTotal: new(uint64(16)), SwapUsed: new(uint64(0)),
			DiskFree: new(uint64(1)), DiskTotal: new(uint64(3)),
			ReadPerSecond: new(1234.56), WrittenPerSecond: new(0.0)}
		appendAll(t, r.history, full, Sample{At: at.Add(time.Minute), MemUsed: new(uint64(9))})
		requireResult(t, callCommand(r.Service, "mac_load.history", `{"period":"hour"}`), `{
			"enabled": true, "start": "1999-12-31T23:00:00Z", "end": "2000-01-01T00:00:00Z",
			"step_seconds": 60, "points": [
				{"at": "1999-12-31T23:57:00Z", "cpu_percent": 33.3, "cpu_peak": 100, "mem_used": 8, "swap_used": 0,
				 "disk_used_percent": 66.7, "read_per_second": 1235, "written_per_second": 0},
				{"at": "1999-12-31T23:58:00Z", "mem_used": 9}]}`)
	})
}

func TestCommands_HistoryHasAtMost180Points(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, t.TempDir())
		appendMinutes(t, r.history, time.Now().Add(-24*time.Hour), 24*60, func(int) float64 { return 1 })
		resp := callCommand(r.Service, "mac_load.history", `{"period":"day"}`)
		require.Equal(t, api.StatusOK, resp.Status)
		var got api.MacLoadHistory
		require.NoError(t, json.Unmarshal(resp.Result, &got))
		assert.Len(t, got.Points, 180)
		assert.Equal(t, 480, got.StepSeconds)
	})
}

func TestCommands_Off(t *testing.T) {
	r := newRig(t, t.TempDir())
	r.on.Store(false)
	appendAll(t, r.history, cpuAt(time.Now().Add(-time.Minute), 10))
	requireResult(t, callCommand(r.Service, "mac_load.get", `{}`), `{"enabled": false}`)
	requireResult(t, callCommand(r.Service, "mac_load.history", `{"period":"hour"}`), `{"enabled": false}`)
	assert.Zero(t, r.reads.Load())
}

func TestCommands_Refused(t *testing.T) {
	r := newRig(t, t.TempDir())
	requireUnsupported(t, callCommand(r.Service, "mac_load.history", `{"period":"decade"}`), wantNoPeriod)
	requireUnsupported(t, callCommand(r.Service, "mac_load.history", `{}`), wantNoPeriod)

	r.read = func(time.Time) (Counters, error) { return Counters{}, ErrUnsupported }
	for name, s := range map[string]*Service{"no service": nil, "not macOS": r.Service} {
		t.Run(name, func(t *testing.T) {
			requireUnsupported(t, callCommand(s, "mac_load.get", `{}`), wantNoMac)
			requireUnsupported(t, callCommand(s, "mac_load.history", `{"period":"hour"}`), wantNoMac)
		})
	}
	// Nothing was read yet when the chart is asked for first.
	fresh := newRig(t, t.TempDir())
	fresh.read = r.read
	requireUnsupported(t, callCommand(fresh.Service, "mac_load.history", `{"period":"hour"}`), wantNoMac)
}

func TestCommands_GetWithoutAnAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, t.TempDir())
		r.read = func(at time.Time) (Counters, error) { return Counters{At: at}, errNothingRead }
		requireUnsupported(t, callCommand(r.Service, "mac_load.get", `{}`), wantNoAnswer)

		// A client that left does not end its call, so the call ends itself.
		release := make(chan struct{})
		defer close(release)
		r.read = func(time.Time) (Counters, error) {
			<-release
			return Counters{}, errors.New("released")
		}
		requireUnsupported(t, callCommand(r.Service, "mac_load.get", `{}`), wantNoAnswer)
	})
}
