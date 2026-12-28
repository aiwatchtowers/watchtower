package cmd

import (
	"fmt"
	"io"
	"os"

	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/sessionhost"
)

// loadHookBrief is a seam for tests.
var loadHookBrief = loadWorkbenchBrief

// hookBriefer hands the workbench's brief to an agent that takes it from its
// session-state hook (harness.BriefInjector). nil for any other agent.
type hookBriefer struct {
	h      harness.Harness
	inject harness.BriefInjector
	run    string
	had    db.RunBriefClaim // before this hook recorded anything
}

func hookBrieferFor(h harness.Harness) *hookBriefer {
	inject, ok := harness.As[harness.BriefInjector](h)
	if !ok {
		return nil
	}
	return &hookBriefer{h: h, inject: inject, run: sessionhost.RunID(os.Getenv)}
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
// there has claimed nothing, and the run's next model call tries again.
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
	brief := loadHookBrief(row.WorkbenchID.Int64, stderr, string(b.h.ID()), source)
	won, err := b.claim(row, in.SessionID, begins)
	if err != nil {
		fmt.Fprintf(stderr, "watchtower: workbench brief not handed over: %s\n", hookErrorText(err))
	}
	if won {
		text = brief
	}
}

func (b *hookBriefer) claim(row db.TerminalSession, sessionID string, begins bool) (bool, error) {
	database, err := openHookDB()
	if err != nil {
		return false, err
	}
	defer database.Close()
	if err := database.SetBusyTimeout(sessionRecordBusyTimeout); err != nil {
		return false, err
	}
	return database.ClaimRunBrief(row.ID, row.WorkbenchID.Int64, sessionID, b.run, begins)
}
