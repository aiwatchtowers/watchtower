package handlers

import (
	"bytes"
	"encoding/json"
	"log"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"watchtower/internal/hub/wire"
)

// captureLog collects the standard logger's output until the test ends.
func captureLog(t *testing.T) func() string {
	t.Helper()
	var mu sync.Mutex
	var buf bytes.Buffer
	prev, flags := log.Writer(), log.Flags()
	log.SetOutput(writerFunc(func(p []byte) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		return buf.Write(p)
	}))
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(prev); log.SetFlags(flags) })
	return func() string {
		mu.Lock()
		defer mu.Unlock()
		return buf.String()
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// The phone's last open (the Kit's golden request) rides on the watch the
// request opens; a malformed one is dropped (a bad field alone since board
// #3119, the fields that parse stay), logged once per class, and the request
// still opens its watch.
func TestChatRequestLastOpenLoggedAndMalformedDropped(t *testing.T) {
	logged := captureLog(t)
	raw, err := os.ReadFile("../../../../WatchtowerKit/Tests/Fixtures/workbench/session_chat_request_last_open.json")
	if err != nil {
		t.Fatal(err)
	}
	var params map[string]any
	if err := json.Unmarshal(raw, &params); err != nil {
		t.Fatal(err)
	}
	r := newReqEnv(t)
	r.windows.published[7] = true
	wantOutcome(t, r.chat(7, params, 0), wire.StatusApplied, "")
	w := r.watches.Active(r.now)
	if len(w) != 1 || w[0].LastOpen == nil {
		t.Fatalf("watches %+v, want one carrying last_open", w)
	}
	got, want := *w[0].LastOpen, ChatOpenTiming{
		TapToRecordMS: ptr64(640), DecodeMS: ptr64(14), FirstFrameMS: ptr64(930), AbandonedMS: ptr64(2100), Source: "replica",
	}
	if !equalTiming(got, want) {
		t.Fatalf("last_open %+v, want the fixture's", got)
	}

	for name, c := range map[string]struct {
		lastOpen any
		class    string
		kept     *ChatOpenTiming
	}{
		"text":            {"fast", "not_object", nil},
		"list":            {[]int{1}, "not_object", nil},
		"negative":        {map[string]any{"tap_to_record_ms": -1}, "bad_number", nil},
		"fraction":        {map[string]any{"decode_ms": 1.5}, "bad_number", nil},
		"number as text":  {map[string]any{"first_frame_ms": "930"}, "bad_number", nil},
		"unknown source":  {map[string]any{"tap_to_record_ms": 5, "source": "cloud"}, "bad_source", &ChatOpenTiming{TapToRecordMS: ptr64(5)}},
		"source a number": {map[string]any{"source": 1}, "bad_source", nil},
	} {
		r := newReqEnv(t)
		r.windows.published[7] = true
		for range 2 {
			wantOutcome(t, r.chat(7, map[string]any{"last_open": c.lastOpen}, 0), wire.StatusApplied, "")
		}
		w := r.watches.Active(r.now)
		switch {
		case len(w) != 1:
			t.Errorf("%s: watches %+v, want one", name, w)
		case c.kept == nil && w[0].LastOpen != nil:
			t.Errorf("%s: last_open %+v, want none", name, *w[0].LastOpen)
		case c.kept != nil && (w[0].LastOpen == nil || !equalTiming(*w[0].LastOpen, *c.kept)):
			t.Errorf("%s: last_open %+v, want only the fields that parse %+v", name, w[0].LastOpen, *c.kept)
		}
		if n := strings.Count(logged(), "dropping a malformed last_open ("+c.class+")"); n == 0 {
			t.Errorf("%s: no %s line", name, c.class)
		}
	}
	// Once per class for one handler set, however many requests.
	r = newReqEnv(t)
	r.windows.published[7] = true
	before := strings.Count(logged(), "(bad_source)")
	for range 3 {
		r.chat(7, map[string]any{"last_open": map[string]any{"source": "cloud"}}, 0)
	}
	if n := strings.Count(logged(), "(bad_source)") - before; n != 1 {
		t.Fatalf("bad_source logged %d times, want once", n)
	}
	if strings.Contains(logged(), "cloud") {
		t.Fatal("the log holds the dropped value")
	}

	// Null, empty and unknown-only values are no last_open and no complaint.
	r = newReqEnv(t)
	r.windows.published[7] = true
	before = strings.Count(logged(), "malformed")
	for _, v := range []any{nil, map[string]any{}, map[string]any{"newer_field": 3}} {
		r.now = r.now.Add(ChatWatchLength + time.Second) // each opens a new watch
		wantOutcome(t, r.chat(7, map[string]any{"last_open": v}, 0), wire.StatusApplied, "")
		if w := r.watches.Active(r.now); len(w) != 1 || w[0].LastOpen != nil {
			t.Fatalf("%v: watches %+v", v, w)
		}
	}
	if strings.Count(logged(), "malformed") != before {
		t.Fatal("an absent last_open was logged as malformed")
	}
}

func ptr64(v int64) *int64 { return &v }

func equalTiming(a, b ChatOpenTiming) bool {
	eq := func(x, y *int64) bool { return (x == nil) == (y == nil) && (x == nil || *x == *y) }
	return eq(a.TapToRecordMS, b.TapToRecordMS) && eq(a.DecodeMS, b.DecodeMS) &&
		eq(a.FirstFrameMS, b.FirstFrameMS) && eq(a.AbandonedMS, b.AbandonedMS) && a.Source == b.Source
}

// A request that opens no watch (older than the watch, or a hub without
// watches) still logs the last open it carried: the phone sends it once.
func TestChatRequestWithoutAWatchLogsItsLastOpen(t *testing.T) {
	logged := captureLog(t)
	lastOpen := map[string]any{"tap_to_record_ms": 640, "source": "kept"}
	want := LastOpenLine + " last_open_tap_to_record_ms=640 last_open_source=kept\n"

	r := newReqEnv(t)
	r.windows.published[7] = true
	wantOutcome(t, r.chat(7, map[string]any{"last_open": lastOpen}, ChatWatchLength), wire.StatusApplied, "")
	if n := len(r.watches.Active(r.now)); n != 0 {
		t.Fatalf("a stale request opened %d watches", n)
	}
	if got := logged(); got != want {
		t.Fatalf("stale request logged %q, want %q", got, want)
	}

	r = newReqEnv(t)
	r.windows.published[7] = true
	r.h.d.ChatWatches = nil
	wantOutcome(t, r.chat(7, map[string]any{"last_open": lastOpen}, 0), wire.StatusApplied, "")
	wantOutcome(t, r.chat(7, nil, ChatWatchLength), wire.StatusApplied, "")
	if got := logged(); got != want+want {
		t.Fatalf("no registry logged %q", got)
	}
}

// A request for a session outside the published window is refused as
// before, and the last open it carried is still logged once.
func TestChatRequestForAnUnknownSessionLogsItsLastOpen(t *testing.T) {
	logged := captureLog(t)
	r := newReqEnv(t)
	got := r.chat(9, map[string]any{"last_open": map[string]any{"tap_to_record_ms": 640, "source": "kept"}}, 0)
	wantOutcome(t, got, wire.StatusFailed, reasonNotFound)
	wantMessage(t, got, "unknown_session")
	if n := len(r.watches.Active(r.now)); n != 0 {
		t.Fatalf("the refusal opened %d watches", n)
	}
	want := LastOpenLine + " last_open_tap_to_record_ms=640 last_open_source=kept\n"
	if l := logged(); l != want {
		t.Fatalf("logged %q, want %q", l, want)
	}
}

// The #3119 fields (the Kit's relaunch golden request) parse and reach the
// log line; an older phone's request without them logs as before; a bad
// field drops itself only: the valid timings beside it still reach the log.
func TestChatRequestLastOpenRelaunchFields(t *testing.T) {
	logged := captureLog(t)
	raw, err := os.ReadFile("../../../../WatchtowerKit/Tests/Fixtures/workbench/session_chat_request_last_open_relaunch.json")
	if err != nil {
		t.Fatal(err)
	}
	var params map[string]any
	if err := json.Unmarshal(raw, &params); err != nil {
		t.Fatal(err)
	}
	r := newReqEnv(t)
	r.windows.published[7] = true
	// Stale: no watch, so the numbers get their own line at once.
	wantOutcome(t, r.chat(7, params, ChatWatchLength), wire.StatusApplied, "")
	want := LastOpenLine + " last_open_tap_to_record_ms=32074 last_open_first_frame_ms=32100" +
		" last_open_process_age_ms=1800 last_open_launch_age_ms=1700 last_open_requests_skipped=1" +
		" last_open_since_active_ms=1500 last_open_source=kept last_open_carried_over=true" +
		" last_open_wake_read=running last_open_wake_socket=retired\n"
	if got := logged(); got != want {
		t.Fatalf("logged %q, want %q", got, want)
	}

	r = newReqEnv(t)
	r.windows.published[7] = true
	wantOutcome(t, r.chat(7, params, 0), wire.StatusApplied, "")
	w := r.watches.Active(r.now)
	if len(w) != 1 || w[0].LastOpen == nil {
		t.Fatalf("watches %+v, want one carrying last_open", w)
	}
	got := *w[0].LastOpen
	if got.WakeMS != nil || got.CarriedOver == nil || !*got.CarriedOver || got.WakeSocket != "retired" ||
		got.WakeRead != "running" || got.LaunchAgeMS == nil || *got.LaunchAgeMS != 1700 ||
		got.ProcessAgeMS == nil || *got.ProcessAgeMS != 1800 || *got.SinceActiveMS != 1500 || *got.RequestsSkipped != 1 {
		t.Fatalf("last_open %+v, want the relaunch fixture's", got)
	}

	// Each bad field beside valid timings: the bad one alone is dropped (and
	// logged once per class), the request and the timings go on.
	for name, c := range map[string]struct {
		bad   map[string]any
		class string
	}{
		"flag as text":        {map[string]any{"carried_over": "yes"}, "bad_flag"},
		"flag as number":      {map[string]any{"carried_over": 1}, "bad_flag"},
		"unknown wake socket": {map[string]any{"wake_socket": "half"}, "bad_wake_socket"},
		"unknown wake read":   {map[string]any{"wake_read": "maybe"}, "bad_wake_read"},
		"negative wake":       {map[string]any{"wake_ms": -3}, "bad_number"},
		"negative launch age": {map[string]any{"launch_age_ms": -1}, "bad_number"},
		"skipped as text":     {map[string]any{"requests_skipped": "1"}, "bad_number"},
		"unknown source":      {map[string]any{"source": "cloud"}, "bad_source"},
	} {
		lastOpen := map[string]any{"tap_to_record_ms": 640, "since_active_ms": 1500, "wake_read": "done", "wake_socket": "pong"}
		for k, v := range c.bad {
			lastOpen[k] = v
		}
		r := newReqEnv(t)
		r.windows.published[7] = true
		before := len(logged())
		wantOutcome(t, r.chat(7, map[string]any{"last_open": lastOpen}, ChatWatchLength), wire.StatusApplied, "")
		line := logged()[before:]
		if !strings.Contains(line, "dropping a malformed last_open ("+c.class+")") {
			t.Errorf("%s: no %s line", name, c.class)
		}
		if !strings.Contains(line, LastOpenLine+" last_open_tap_to_record_ms=640 last_open_since_active_ms=1500") {
			t.Errorf("%s: the valid timings were not logged: %q", name, line)
		}
		for k := range c.bad {
			if strings.Contains(line, "last_open_"+k+"=") {
				t.Errorf("%s: the bad %s was logged: %q", name, k, line)
			}
		}
	}

	// A false flag and the other sockets are numbers' peers: logged as sent.
	open := &ChatOpenTiming{CarriedOver: new(bool), WakeRead: "skipped_recent", WakeSocket: "replaced", WakeMS: ptr64(900)}
	if got, want := open.Fields(), " last_open_wake_ms=900 last_open_carried_over=false last_open_wake_read=skipped_recent last_open_wake_socket=replaced"; got != want {
		t.Fatalf("Fields %q, want %q", got, want)
	}
}

// Board #3119: a return whose read a transport held (a CloudKit throttle, a
// relay resync on hold) arrives as wake_read=held, with no wake_ms, and is
// logged as it is, not dropped as malformed.
func TestChatRequestLastOpenHeldWakeRead(t *testing.T) {
	logged := captureLog(t)
	r := newReqEnv(t)
	r.windows.published[7] = true
	before := len(logged())
	lastOpen := map[string]any{"since_active_ms": 1500, "wake_read": "held", "wake_socket": "pong"}
	wantOutcome(t, r.chat(7, map[string]any{"last_open": lastOpen}, ChatWatchLength), wire.StatusApplied, "")
	line := logged()[before:]
	if !strings.Contains(line, "last_open_wake_read=held") {
		t.Errorf("held was not logged: %q", line)
	}
	if strings.Contains(line, "malformed") {
		t.Errorf("held was taken as malformed: %q", line)
	}
}
