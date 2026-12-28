package cmd

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/sessionhost"
)

// loadHookBrief is a seam for tests.
var loadHookBrief = loadWorkbenchBriefWithin

// The brief's share of its hook's time, counted from the hook's start, so what
// the recording took is in it: at the soft end the brief's slow parts give
// what they have, at the hard end it is unavailable. The claim and the print
// come after it and must fit under the agent's limit on the hook, 10 s.
const (
	hookBriefSoft = 5 * time.Second
	hookBriefHard = 7 * time.Second
)

// hookBriefDeadlines starts both; a seam for tests.
var hookBriefDeadlines = func() (soft, hard context.Context, stop func()) {
	hard, stopHard := context.WithTimeout(context.Background(), hookBriefHard)
	soft, stopSoft := context.WithTimeout(hard, hookBriefSoft)
	return soft, hard, func() { stopSoft(); stopHard() }
}

// hookBriefer hands the workbench's brief to an agent that takes it from its
// session-state hook (harness.BriefInjector). nil for any other agent.
type hookBriefer struct {
	h      harness.Harness
	inject harness.BriefInjector
	run    string
	had    db.RunBriefClaim // before this hook recorded anything

	soft, hard context.Context // hookBriefDeadlines
	stop       func()
}

func hookBrieferFor(h harness.Harness) *hookBriefer {
	inject, ok := harness.As[harness.BriefInjector](h)
	if !ok {
		return nil
	}
	b := &hookBriefer{h: h, inject: inject, run: sessionhost.RunID(os.Getenv)}
	b.soft, b.hard, b.stop = hookBriefDeadlines()
	return b
}

func (b *hookBriefer) close() {
	if b != nil {
		b.stop()
	}
}

// owedBriefRun is the run that owes the conversation ev began its brief, ""
// for an event that begins none and for an agent that takes no brief from its
// hook.
func owedBriefRun(kind string, ev hookEvent) string {
	h, err := harness.Lookup(harness.ID(kind))
	if err != nil || ev.Event != "SessionStart" {
		return ""
	}
	if _, ok := harness.As[harness.BriefInjector](h); !ok {
		return ""
	}
	return sessionhost.RunID(os.Getenv)
}

// look reads whether the run had its brief, on the handle the hook found its
// row with. Unread it counts as not: the claim decides.
func (b *hookBriefer) look(database *db.DB, row db.TerminalSession) {
	if b != nil {
		b.had, _ = database.RunBriefClaim(row.ID)
	}
}

// print answers an event that names the terminal's conversation: the brief,
// once a run and once a conversation begun in it, else nothing to hand over.
// It comes after the recording, which it can neither delay nor fail. The brief
// is loaded before it is claimed, for loading is the slow part: a hook killed
// there has claimed nothing, and the conversation's next model call tries again
// (AgentStartTx.OweRunBrief).
func (b *hookBriefer) print(stdout, stderr io.Writer, row db.TerminalSession, in hookEvent) {
	if b == nil || !in.MovesRow {
		return
	}
	text := ""
	defer func() {
		if r := recover(); r != nil {
			text = ""
			fmt.Fprintf(stderr, "watchtower: workbench brief not handed over: panic: %v\n", r)
		}
		_, _ = stdout.Write(b.inject.InjectBrief(text))
	}()
	begins := in.Event == "SessionStart"
	if row.AgentSessionID.String != in.SessionID || b.had.Covers(b.run, in.SessionID, begins) {
		return
	}
	source := "resume"
	if begins {
		source = in.Source
	}
	brief := b.load(row.WorkbenchID.Int64, stderr, source)
	won, err := b.claim(row, in.SessionID, begins)
	if err != nil {
		fmt.Fprintf(stderr, "watchtower: workbench brief not handed over: %s\n", hookErrorText(err))
	}
	if won {
		text = brief
	}
}

// load is the brief, or the unavailable line when it does not come by the hard
// end. A read that is still going then is left behind: the hook's process ends
// soon after, and nobody reads what it says.
func (b *hookBriefer) load(workbenchID int64, stderr io.Writer, source string) string {
	type result struct {
		text     string
		notes    bytes.Buffer
		panicked any
	}
	done := make(chan *result, 1)
	go func() {
		r := &result{}
		defer func() {
			r.panicked = recover()
			done <- r
		}()
		r.text = loadHookBrief(b.soft, workbenchID, &r.notes, string(b.h.ID()), source)
	}()
	var r *result
	select {
	case r = <-done:
	case <-b.hard.Done():
		select {
		case r = <-done:
		default:
			return briefUnavailable(workbenchID, "is unavailable: it took too long to read")
		}
	}
	_, _ = stderr.Write(r.notes.Bytes())
	if r.panicked != nil {
		panic(r.panicked) // print's recover reports it
	}
	return r.text
}

// claim opens the database without migrating it: the hard end leaves room for
// two waits of the lock, not for a migration. The recording before it has
// migrated what this binary needs.
func (b *hookBriefer) claim(row db.TerminalSession, sessionID string, begins bool) (bool, error) {
	cfg, err := loadCmdConfig()
	if err != nil {
		return false, err
	}
	database, err := db.OpenExistingRW(cfg.DBPath(), sessionRecordBusyTimeout)
	if err != nil {
		return false, err
	}
	defer database.Close()
	return database.ClaimRunBrief(row.ID, row.WorkbenchID.Int64, sessionID, b.run, begins)
}
