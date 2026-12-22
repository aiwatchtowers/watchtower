package db

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// #3471: starting_at marks a row a Go start is still placing, for every
// process. It holds while fresh, lapses past TerminalSessionStartingStale
// (a start that died), and is ended by the finish or by a launch failure.
func TestTerminalSessionStarting(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	n := 0
	newRow := func(starting time.Time) int64 {
		t.Helper()
		n++
		id, err := d.CreateTerminalSession(ctx, NewTerminalSession{
			WorkbenchID: pid, Kind: "claude", Title: "s", FolderPath: "/tmp/acme", StartingAt: starting,
			ClaudeSessionID: fmt.Sprintf("00000000-0000-4000-8000-%012d", n),
		})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	is := func(id int64, now time.Time) bool {
		t.Helper()
		ok, err := TerminalSessionStarting(ctx, d, id, now)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}

	row := newRow(at)
	if !is(row, at.Add(time.Minute)) {
		t.Fatal("a fresh mark holds the row")
	}
	if is(row, at.Add(TerminalSessionStartingStale+time.Second)) {
		t.Fatal("a stale mark (a dead start) no longer holds it")
	}
	if err := d.ClearTerminalSessionStarting(ctx, row); err != nil {
		t.Fatal(err)
	}
	if is(row, at) {
		t.Fatal("the finish ended it")
	}

	failed := newRow(at)
	if err := d.SetTerminalSessionLaunchError(ctx, failed, "launch refused: x", at); err != nil {
		t.Fatal(err)
	}
	if is(failed, at) {
		t.Fatal("a recorded launch failure ends it")
	}

	if is(newRow(time.Time{}), at) {
		t.Fatal("a row not made by a start is never starting")
	}
	if is(999999, at) {
		t.Fatal("a missing row is not starting")
	}
}
