package automations_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"watchtower/internal/automations"
	"watchtower/internal/db"
)

// Task 21 (AOH spec §3, AUTO-10 amendment): while the always-on host holds
// the writer lease, a workbench recipe and a slack:live recipe let their due
// times pass with no run and no catch-up.

const wbSchedRecipe = "---\nname: Bench check\ntrigger:\n  schedule: \"0 9 * * *\"\nmissed: run_once\n" +
	"permissions:\n  - llm:light\noutputs: [inbox]\n---\nChecks the bench.\n\n```js\nlog(\"tick\")\n```\n"

const liveSchedRecipe = "---\nname: Live check\ntrigger:\n  schedule: \"0 9 * * *\"\nmissed: run_once\n" +
	"permissions:\n  - slack:live\n  - agent:run\n  - llm:light\noutputs: [inbox]\n---\nReads Slack live.\n\n```js\nlog(\"tick\")\n```\n"

// tickAs ticks f's scheduler at now under lease l.
func (f *schedFixture) tickAs(t *testing.T, now time.Time, l automations.HostLease) {
	t.Helper()
	f.clock.Set(now)
	if err := f.s.TickAs(context.Background(), now, l); err != nil {
		t.Fatalf("TickAs(%s, %+v): %v", now, l, err)
	}
}

// seedWorkbenchSchedule indexes, confirms and enables a workbench schedule
// recipe at the clock's now.
func (f *schedFixture) seedWorkbenchSchedule(t *testing.T) db.Automation {
	t.Helper()
	wb, folder := newWorkbench(t, f.d)
	writeWorkbenchRecipe(t, folder, "bench", wbSchedRecipe)
	rescanWorkbench(t, f.ix, wb, folder)
	a := workbenchRow(t, f.d, wb, "bench")
	now := f.clock.Now()
	if err := f.d.ConfirmAutomation(a.ID, db.AutomationSeen{ApprovalHash: a.ApprovalHash, ContentHash: a.ContentHash}, db.NoPushBase, now); err != nil {
		t.Fatal(err)
	}
	if err := f.d.SetAutomationEnabled(a.ID, true, now); err != nil {
		t.Fatal(err)
	}
	return f.get(t, a.ID)
}

// seedPersonalText is seed with the recipe text given.
func (f *schedFixture) seedPersonalText(t *testing.T, slug, text string) db.Automation {
	t.Helper()
	if err := os.MkdirAll(f.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.dir, slug+".md"), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	a := f.indexed(t, slug)
	now := f.clock.Now()
	if err := f.d.ConfirmAutomation(a.ID, db.AutomationSeen{ApprovalHash: a.ApprovalHash, ContentHash: a.ContentHash}, db.NoPushBase, now); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	if err := f.d.SetAutomationEnabled(a.ID, true, now); err != nil {
		t.Fatalf("enable: %v", err)
	}
	return f.get(t, a.ID)
}

// TestAuto10_LeaseAwayWindowNeverCatchesUp: on the primary without the
// lease (the always-on host holds it) a workbench recipe's due time passes
// with no run, last_scheduled_for moving to it; once the lease is back the
// passed time is not caught up (run_once), the next due time runs. A
// personal recipe is left to the holder: no run, last_scheduled_for kept.
func TestAuto10_LeaseAwayWindowNeverCatchesUp(t *testing.T) {
	f := newSchedFixture(t, time.Time{})
	f.clock.Set(f.at(14, 8, 0))
	bench := f.seedWorkbenchSchedule(t)
	personal := f.seed(t, "morning", "0 9 * * *", "run_once")
	personalLast := f.get(t, personal.ID).LastScheduledFor

	away := automations.HostLease{}
	f.tickAs(t, f.at(14, 9, 0), away)
	f.tickAs(t, f.at(14, 9, 1), away)
	wantRunCount(t, f.runs(t, bench.ID), 0)
	got := f.get(t, bench.ID)
	wantTime(t, "workbench last_scheduled_for", got.LastScheduledFor, f.at(14, 9, 0))
	wantTime(t, "workbench next_run_at", got.NextRunAt, f.at(15, 9, 0))
	wantRunCount(t, f.runs(t, personal.ID), 0)
	if !sameTime(f.get(t, personal.ID).LastScheduledFor, personalLast) {
		t.Fatal("a personal recipe's last_scheduled_for moved without the lease")
	}

	// Back (a restart in between: a fresh scheduler): no catch-up.
	f.s = f.newScheduler()
	back := automations.HostLease{Held: true, Epoch: 3}
	f.tickAs(t, f.at(14, 12, 0), back)
	wantRunCount(t, f.runs(t, bench.ID), 0)
	f.tickAs(t, f.at(15, 9, 0), back)
	rs := f.runs(t, bench.ID)
	wantRunCount(t, rs, 1)
	wantRun(t, rs[0], db.TriggerSchedule, f.at(15, 9, 0))
}

// TestAOHSlackLiveRecipeSkippedOnTheAlwaysOnHost: the always-on host
// holding the lease lets a slack:live recipe's due time pass with no run
// and runs an ordinary personal recipe; the primary, holding the lease
// again, runs the next due time and does not catch the passed one up.
func TestAOHSlackLiveRecipeSkippedOnTheAlwaysOnHost(t *testing.T) {
	f := newSchedFixture(t, time.Time{})
	f.clock.Set(f.at(14, 8, 0))
	live := f.seedPersonalText(t, "live", liveSchedRecipe)
	plain := f.seed(t, "morning", "0 9 * * *", "run_once")

	aoh := automations.HostLease{Held: true, Epoch: 2, AOH: true}
	f.tickAs(t, f.at(14, 9, 0), aoh)
	wantRunCount(t, f.runs(t, live.ID), 0)
	wantTime(t, "slack:live last_scheduled_for", f.get(t, live.ID).LastScheduledFor, f.at(14, 9, 0))
	wantRunCount(t, f.runs(t, plain.ID), 1)

	primary := automations.HostLease{Held: true, Epoch: 3}
	f.tickAs(t, f.at(14, 12, 0), primary)
	wantRunCount(t, f.runs(t, live.ID), 0)
	f.tickAs(t, f.at(15, 9, 0), primary)
	rs := f.runs(t, live.ID)
	wantRunCount(t, rs, 1)
	wantRun(t, rs[0], db.TriggerSchedule, f.at(15, 9, 0))
}

// TestAOHHostNeverRescansPersonalRecipes (AUTO-06): the always-on host's
// personal recipe rows come from the journal and its files from the config
// record; its tick never indexes the personal folder, so a file there
// changes no row.
func TestAOHHostNeverRescansPersonalRecipes(t *testing.T) {
	f := newSchedFixture(t, time.Time{})
	f.clock.Set(f.at(14, 8, 0))
	f.writeRecipe(t, "fresh", "0 9 * * *", "run_once")
	f.tickAs(t, f.at(14, 8, 1), automations.HostLease{Held: true, Epoch: 1, AOH: true})
	if _, err := f.d.GetAutomationBySlug("personal", 0, "fresh"); !errors.Is(err, db.ErrAutomationNotFound) {
		t.Fatalf("the always-on host indexed a personal recipe: %v", err)
	}
	f.tickAs(t, f.at(14, 8, 2), automations.HostLease{Held: true, Epoch: 1})
	if _, err := f.d.GetAutomationBySlug("personal", 0, "fresh"); err != nil {
		t.Fatalf("the primary did not index it: %v", err)
	}
}
