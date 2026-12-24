package cmd

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/host"
	"watchtower/internal/aoh/link"
	"watchtower/internal/automations"
	"watchtower/internal/automations/automationstest"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/hub"
)

// aohGatedVerbs are the CLI's sync and derive verbs spec §10 "Writers"
// refuses without the lease, by their command path.
var aohGatedVerbs = []string{
	"calendar sync", "gmail sync", "jira sync", "jira boards analyze", "linear sync", "slack backfill",
	"targets next-step",
	"digest generate", "people generate", "tracks generate", "tracks scan", "ideas mine",
	"inbox generate", "inbox backfill-mentions", "briefing generate", "day-plan generate",
	"reaction-commands poll", "catchup run",
}

// treeOf lists every file under dir, relative to it.
func treeOf(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	require.NoError(t, filepath.WalkDir(dir, func(p string, _ os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		out = append(out, rel)
		return nil
	}))
	sort.Strings(out)
	return out
}

// TestAOHVerbsRefusedWithoutLease (AOH spec §10 "Writers"): on a host
// linked to an always-on hub without the writer lease, every sync and
// derive verb is refused before it opens the database or writes anything.
func TestAOHVerbsRefusedWithoutLease(t *testing.T) {
	require.Len(t, aohLeaseVerbs(), len(aohGatedVerbs), "the table names every gated verb")
	for _, v := range aohLeaseVerbs() {
		assert.NotSame(t, confluenceSyncCmd, v.cmd, "confluence sync is not gated: its daemon phase is not either (§6.1)")
	}
	for _, path := range aohGatedVerbs {
		t.Run(path, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv(hub.EnvHubDir, aohHubDir(t, ""))
			cfgFile := filepath.Join(home, "config.yaml")
			require.NoError(t, os.WriteFile(cfgFile, []byte("active_workspace: test-ws\n"), 0o600))
			origCfg, origHeld := flagConfig, aohHostHoldsLease
			flagConfig, aohHostHoldsLease = cfgFile, func() bool { return false }
			t.Cleanup(func() { flagConfig, aohHostHoldsLease = origCfg, origHeld })
			before := treeOf(t, home)

			c, rest, err := rootCmd.Find(strings.Fields(path))
			require.NoError(t, err)
			require.Empty(t, rest)
			require.Equal(t, path, strings.TrimPrefix(c.CommandPath(), rootCmd.Name()+" "))
			err = c.RunE(c, nil)
			require.ErrorIs(t, err, errAOHWriting)
			assert.Equal(t, before, treeOf(t, home), "a refused %s wrote nothing", path)
		})
	}
}

// TestAOHVerbGateUnlinkedOrHeld: the wrap runs the verb unchanged without
// a link, with a link still being made, or holding the lease; and a verb's
// read-only mode (inbox backfill-mentions --dry-run) passes a linked
// non-holder.
func TestAOHVerbGateUnlinkedOrHeld(t *testing.T) {
	cases := []struct {
		name     string
		hubDir   func(t *testing.T) string
		held     bool
		readOnly bool
		ran      bool
	}{
		{"unlinked", func(t *testing.T) string { return t.TempDir() }, false, false, true},
		{"link pending", func(t *testing.T) string { return aohHubDir(t, "zone") }, false, false, true},
		{"linked and held", func(t *testing.T) string { return aohHubDir(t, "") }, true, false, true},
		{"linked read-only mode", func(t *testing.T) string { return aohHubDir(t, "") }, false, true, true},
		{"linked", func(t *testing.T) string { return aohHubDir(t, "") }, false, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(hub.EnvHubDir, tc.hubDir(t))
			orig := aohHostHoldsLease
			aohHostHoldsLease = func() bool { return tc.held }
			t.Cleanup(func() { aohHostHoldsLease = orig })
			errVerb := errors.New("the verb ran")
			ran := 0
			c := &cobra.Command{Use: "fake", RunE: func(*cobra.Command, []string) error { ran++; return errVerb }}
			gateLeaseVerb(aohLeaseVerb{cmd: c, readOnly: func() bool { return tc.readOnly }})
			err := c.RunE(c, nil)
			if tc.ran {
				require.ErrorIs(t, err, errVerb)
				assert.Equal(t, 1, ran)
				return
			}
			require.ErrorIs(t, err, errAOHWriting)
			assert.Zero(t, ran)
		})
	}
}

// TestAOHBackfillMentionsDryRunPasses: the real verb's --dry-run reads
// only, so a linked non-holder runs it (whatever it then says), and
// without --dry-run it is refused.
func TestAOHBackfillMentionsDryRunPasses(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv(hub.EnvHubDir, aohHubDir(t, ""))
	cfgFile := filepath.Join(home, "config.yaml")
	require.NoError(t, os.WriteFile(cfgFile, []byte("active_workspace: test-ws\n"), 0o600))
	origCfg, origHeld, origDry := flagConfig, aohHostHoldsLease, inboxBackfillMentionsFlagDryRun
	flagConfig, aohHostHoldsLease = cfgFile, func() bool { return false }
	t.Cleanup(func() {
		flagConfig, aohHostHoldsLease, inboxBackfillMentionsFlagDryRun = origCfg, origHeld, origDry
	})

	inboxBackfillMentionsFlagDryRun = true
	err := inboxBackfillMentionsCmd.RunE(inboxBackfillMentionsCmd, nil)
	assert.NotErrorIs(t, err, errAOHWriting)
	inboxBackfillMentionsFlagDryRun = false
	require.ErrorIs(t, inboxBackfillMentionsCmd.RunE(inboxBackfillMentionsCmd, nil), errAOHWriting)
}

// TestAOHAutomationRunsByScope (spec §6.1, §10): on a linked non-holder,
// `automations run`, `dry-run` and `reply`'s run of a personal recipe are
// refused before a run row is queued (that row is journalled); a workbench
// recipe's run is local and never journalled, so it is queued as before.
func TestAOHAutomationRunsByScope(t *testing.T) {
	c := newAutoCLI(t)
	t.Setenv(hub.EnvHubDir, aohHubDir(t, ""))
	orig := aohHostHoldsLease
	aohHostHoldsLease = func() bool { return false }
	t.Cleanup(func() { aohHostHoldsLease = orig })

	personal := c.confirmedRecipe(t, "digest", autoCLIRecipeText(`return 1`))
	for _, verb := range []string{"run", "dry-run"} {
		_, err := runAutomations(t, verb, idArg(personal.ID))
		require.Error(t, err, verb)
		assert.Contains(t, err.Error(), "the always-on host is writing now", verb)
	}
	assert.Empty(t, c.runs(t, personal.ID), "nothing queued for a personal recipe")
	triage := c.confirmedRecipe(t, "triage", replyRecipeText)
	card := seedReplyCard(t, c.d, triage.ID, replyCardActions)
	withReplyWake(t)
	_, err := runAutomations(t, "reply", "--output", idArg(card), "--action", "0")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "the always-on host is writing now")
	assert.Zero(t, replyRunCount(t, c.d), "no reply run queued")
	assertNotPressed(t, c.d, card)

	folder, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	wb, err := c.d.CreateWorkbench("acme", folder)
	require.NoError(t, err)
	bench := automationstest.SeedAutomation(t, c.d, autoCLIRecipeText(`return 1`),
		automationstest.SeedOptions{Slug: "review", Scope: automations.Scope{Kind: automations.ScopeWorkbench, WorkbenchID: wb}})
	out, err := runAutomations(t, "run", idArg(bench.ID))
	require.NoError(t, err, out)
	assert.Len(t, c.runs(t, bench.ID), 1, "a workbench recipe's run is queued")

	aohHostHoldsLease = func() bool { return true }
	out, err = runAutomations(t, "run", idArg(personal.ID))
	require.NoError(t, err, out)
	assert.Len(t, c.runs(t, personal.ID), 1, "the holder queues it")
}

// TestAOHApprovalRunsOnlyWithLease (spec §6.1): on a linked non-holder
// `inbox approvals changed` is refused and a cmd process's approval hook
// queues nothing (the holder's approval sweep redraws); unlinked both queue
// as before.
func TestAOHApprovalRunsOnlyWithLease(t *testing.T) {
	d := writeActionsConfig(t)
	id := seedRunnableNeedsApproval(t, d)
	orig := aohHostHoldsLease
	aohHostHoldsLease = func() bool { return false }
	t.Cleanup(func() { aohHostHoldsLease = orig })
	var logged []string
	origLog := approvalHookLogf
	approvalHookLogf = func(format string, args ...any) { logged = append(logged, format) }
	t.Cleanup(func() { approvalHookLogf = origLog })
	installApprovalHook(nil, d)

	t.Setenv(hub.EnvHubDir, aohHubDir(t, ""))
	_, err := runInboxApprovals(t, "--ref", "action:7")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "the always-on host is writing now")
	_, err = d.InsertAgentAction(db.AgentAction{Tool: "create_target", ArgsJSON: `{}`})
	require.NoError(t, err)
	assert.Zero(t, eventRunCount(t, d, id), "nothing queued without the lease")
	assert.NotEmpty(t, logged, "the skipped hook is logged")

	t.Setenv(hub.EnvHubDir, t.TempDir())
	_, err = d.InsertAgentAction(db.AgentAction{Tool: "create_target", ArgsJSON: `{}`})
	require.NoError(t, err)
	assert.Equal(t, 1, eventRunCount(t, d, id), "unlinked: the hook queues")
	_, err = runInboxApprovals(t, "--ref", "action:7")
	require.NoError(t, err)
}

// TestAOHDryRunFileRefusedBeforeRescan: `automations dry-run --file` of a
// personal recipe on a linked non-holder is refused before the rescan that
// would index the file (an index row is a replicated write).
func TestAOHDryRunFileRefusedBeforeRescan(t *testing.T) {
	c := newAutoCLI(t)
	t.Setenv(hub.EnvHubDir, aohHubDir(t, ""))
	orig := aohHostHoldsLease
	aohHostHoldsLease = func() bool { return false }
	t.Cleanup(func() { aohHostHoldsLease = orig })

	before := countAutomationRows(t, c.d)
	path := filepath.Join(c.personal, "fresh.md")
	require.NoError(t, os.WriteFile(path, []byte(autoCLIRecipeText(`return 1`)), 0o600))
	_, err := runAutomations(t, "dry-run", "--file", path)
	require.ErrorIs(t, err, errAOHWriting)
	assert.Equal(t, before, countAutomationRows(t, c.d), "the refused dry run indexed nothing")
}

func countAutomationRows(t *testing.T, d *db.DB) int {
	t.Helper()
	var n int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM automations`).Scan(&n))
	return n
}

// TestAOHMacOnlyRecipesRefusedOnTheAlwaysOnHost (AUTO-10 amendment, Task
// 21): on the always-on host, holding the lease, `automations run` and
// `dry-run` of a slack:live or workbench recipe, and `reply` to a workbench
// recipe's card, are refused with
// errAOHMacOnly before a run row is queued; a plain personal recipe runs.
func TestAOHMacOnlyRecipesRefusedOnTheAlwaysOnHost(t *testing.T) {
	c := newAutoCLI(t)
	t.Setenv(hub.EnvHubDir, aohHubDir(t, ""))
	origHeld, origAOH := aohHostHoldsLease, aohOnAlwaysOnHost
	aohHostHoldsLease, aohOnAlwaysOnHost = func() bool { return true }, func() bool { return true }
	t.Cleanup(func() { aohHostHoldsLease, aohOnAlwaysOnHost = origHeld, origAOH })

	live := automationstest.SeedAutomation(t, c.d, liveAgentRecipe(), automationstest.SeedOptions{Slug: "live-agent"})
	folder, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	wb, err := c.d.CreateWorkbench("acme", folder)
	require.NoError(t, err)
	bench := automationstest.SeedAutomation(t, c.d, autoCLIRecipeText(`return 1`),
		automationstest.SeedOptions{Slug: "review", Scope: automations.Scope{Kind: automations.ScopeWorkbench, WorkbenchID: wb}})
	for _, a := range []*db.Automation{&live, &bench} {
		for _, verb := range []string{"run", "dry-run"} {
			_, err := runAutomations(t, verb, idArg(a.ID))
			require.Error(t, err, "%s %s", verb, a.Slug)
			assert.ErrorContains(t, err, errAOHMacOnly.Error(), "%s %s", verb, a.Slug)
		}
		assert.Empty(t, c.runs(t, a.ID), "nothing queued for %s", a.Slug)
	}

	// reply: a workbench recipe's Inbox card action, refused the same way.
	wbReply := automationstest.SeedAutomation(t, c.d, replyRecipeText,
		automationstest.SeedOptions{Slug: "bench-triage", Scope: automations.Scope{Kind: automations.ScopeWorkbench, WorkbenchID: wb}})
	card := seedReplyCard(t, c.d, wbReply.ID, replyCardActions)
	_, err = runAutomations(t, "reply", "--output", idArg(card), "--action", "0")
	require.Error(t, err)
	assert.ErrorContains(t, err, errAOHMacOnly.Error())
	assert.Zero(t, replyRunCount(t, c.d), "no reply run queued")

	personal := c.confirmedRecipe(t, "digest", autoCLIRecipeText(`return 1`))
	out, err := runAutomations(t, "run", idArg(personal.ID))
	require.NoError(t, err, out)
	assert.Len(t, c.runs(t, personal.ID), 1, "a plain personal recipe runs on the always-on host")

	aohOnAlwaysOnHost = func() bool { return false }
	out, err = runAutomations(t, "run", idArg(bench.ID))
	require.NoError(t, err, out)
	assert.Len(t, c.runs(t, bench.ID), 1, "on the Mac the workbench recipe's run is queued")
}

// TestAOHOnAlwaysOnHostReadsTheLinkRole: the always-on host is the one
// whose hub dir's link names it so; the primary's link and no link are not.
func TestAOHOnAlwaysOnHostReadsTheLinkRole(t *testing.T) {
	dir := aohHubDir(t, "")
	t.Setenv(hub.EnvHubDir, dir)
	assert.False(t, aohOnAlwaysOnHost(), "the primary's link")
	path := filepath.Join(dir, link.StateFileName)
	buf, err := os.ReadFile(path)
	require.NoError(t, err)
	buf = []byte(strings.Replace(string(buf), `"role":"`+link.RolePrimary+`"`, `"role":"`+link.RoleAOH+`"`, 1))
	require.NoError(t, os.WriteFile(path, buf, 0o600))
	assert.True(t, aohOnAlwaysOnHost(), "the always-on host's link")
	t.Setenv(hub.EnvHubDir, t.TempDir())
	assert.False(t, aohOnAlwaysOnHost(), "no link")
}

// TestAOHDryRunExecutorKnowsTheHostRole (Task 21): the CLI's in-process
// dry-run executor is told this host's role, so on the always-on host an
// mcp() call to a connection not signed in there ends the run
// connection_unavailable as the daemon's runs do, not the catchable
// NotAvailable of the Mac; on the Mac the recipe catches it. No Inbox card:
// a dry run commits nothing.
func TestAOHDryRunExecutorKnowsTheHostRole(t *testing.T) {
	c := newAutoCLI(t)
	t.Setenv(hub.EnvHubDir, aohHubDir(t, ""))
	origHeld, origRead, origAOH := aohHostHoldsLease, aohReadHeldEpoch, aohOnAlwaysOnHost
	t.Cleanup(func() { aohHostHoldsLease, aohReadHeldEpoch, aohOnAlwaysOnHost = origHeld, origRead, origAOH })
	aohHostHoldsLease = func() bool { return true }
	aohReadHeldEpoch = func(string, string) (bool, uint64) { return true, 1 }
	text := strings.Replace(autoCLIRecipeText(`try { mcp("acme-docs", "search") } catch (e) { return "caught " + e.name }; return 1`),
		"  - llm:light\n", "  - llm:light\n  - mcp:acme-docs/*\n", 1)
	a := c.confirmedRecipe(t, "docs", text)
	for _, onAOH := range []bool{true, false} {
		aohOnAlwaysOnHost = func() bool { return onAOH }
		_, _ = runAutomations(t, "dry-run", idArg(a.ID))
		runs := c.runs(t, a.ID)
		require.NotEmpty(t, runs)
		r := runs[0] // newest first
		if onAOH {
			assert.Equal(t, db.RunFailed, r.Status, "always-on host")
			assert.Contains(t, r.Error, automations.ConnectionUnavailablePrefix, "always-on host")
		} else {
			assert.Equal(t, db.RunSucceeded, r.Status, "Mac: %s", r.Error)
			assert.Equal(t, "caught NotAvailable", r.Summary, "Mac")
		}
	}
	outs, err := c.d.ListAutomationOutputs("", 0)
	require.NoError(t, err)
	assert.Empty(t, outs, "a dry run leaves no card")
}

// TestAOHAutomationsLeaseNowWired (Task 21): the daemon's executor gets the
// gate's in-memory lease for its in-transaction finish fence. Without it
// the executor falls back to the lease probe, which may run the deferred
// built-in sweep (a write) inside the finish transaction; no test of the
// executor would notice, so this scans the sources.
func TestAOHAutomationsLeaseNowWired(t *testing.T) {
	wire := funcExprs(t, "automations_daemon.go", "wireAutomations")
	assert.True(t, wire["d.AutomationsLeaseNow()"], "wireAutomations must pass d.AutomationsLeaseNow()")
	auto := funcExprs(t, "automations_daemon.go", "newDaemonAutomations")
	assert.True(t, auto["LeaseNow: leaseNow"], "newDaemonAutomations must set ExecutorOptions.LeaseNow")
}

// TestAOHCancelRefusedWithoutLease (Task 21): `automations cancel` of a
// personal recipe's run writes a replicated row, so a linked host without
// the lease refuses it with errAOHWriting and leaves the run as it was; a
// workbench recipe's run (local, never replicated) is cancelled there.
func TestAOHCancelRefusedWithoutLease(t *testing.T) {
	c := newAutoCLI(t)
	personal := c.confirmedRecipe(t, "digest", autoCLIRecipeText(`return 1`))
	folder, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	wb, err := c.d.CreateWorkbench("acme", folder)
	require.NoError(t, err)
	bench := automationstest.SeedAutomation(t, c.d, autoCLIRecipeText(`return 1`),
		automationstest.SeedOptions{Slug: "review", Scope: automations.Scope{Kind: automations.ScopeWorkbench, WorkbenchID: wb}})
	enqueue := func(id int64) int64 {
		run, _, err := c.d.EnqueueAutomationRun(db.EnqueueRequest{AutomationID: id, Trigger: db.TriggerManual, Now: time.Now()})
		require.NoError(t, err)
		return run
	}
	personalRun, benchRun := enqueue(personal.ID), enqueue(bench.ID)

	t.Setenv(hub.EnvHubDir, aohHubDir(t, ""))
	origHeld := aohHostHoldsLease
	aohHostHoldsLease = func() bool { return false }
	t.Cleanup(func() { aohHostHoldsLease = origHeld })

	_, err = runAutomations(t, "cancel", idArg(personalRun))
	require.ErrorIs(t, err, errAOHWriting)
	got, err := c.d.GetAutomationRun(personalRun)
	require.NoError(t, err)
	assert.Equal(t, db.RunQueued, got.Status, "the refused cancel wrote nothing")

	out, err := runAutomations(t, "cancel", idArg(benchRun))
	require.NoError(t, err, out)
	got, err = c.d.GetAutomationRun(benchRun)
	require.NoError(t, err)
	assert.Equal(t, db.RunCancelled, got.Status, "a workbench run's cancel stays allowed")

	aohHostHoldsLease = func() bool { return true }
	out, err = runAutomations(t, "cancel", idArg(personalRun))
	require.NoError(t, err, out)
	got, err = c.d.GetAutomationRun(personalRun)
	require.NoError(t, err)
	assert.Equal(t, db.RunCancelled, got.Status, "the holder cancels")
}

// TestAOHDryRunRunsUnderTheHeldLease (Task 21 fix round 3, codex P2 #4):
// a dry run's run row and steps are journalled rows (a personal recipe's
// automation_runs), so its in-process executor runs under this host's real
// lease — held and epoch as the runner last wrote them — not a fixed
// "held at epoch 0": a lease whose epoch moves while the script runs (the
// llm() call moves it here) leaves the end to the holder, and the CLI
// writes none; it says the lease moved and fails (errAOHLeaseMoved, fix
// round 4), and the holder's stale dry-run sweep frees the slot once the
// budget has passed. Unlinked, the dry run runs and ends as before.
func TestAOHDryRunRunsUnderTheHeldLease(t *testing.T) {
	c := newAutoCLI(t)
	a := c.confirmedRecipe(t, "digest", autoCLIRecipeText(`llm("x"); return 1`))
	origHeld, origRead, origGen := aohHostHoldsLease, aohReadHeldEpoch, automationsDryRunGenerator
	t.Cleanup(func() { aohHostHoldsLease, aohReadHeldEpoch, automationsDryRunGenerator = origHeld, origRead, origGen })
	aohHostHoldsLease = func() bool { return true }
	var epoch atomic.Uint64
	epoch.Store(1)
	aohReadHeldEpoch = func(string, string) (bool, uint64) { return true, epoch.Load() }
	gen := &epochMovingGenerator{FakeGenerator: c.gen, move: func() { epoch.Store(2) }}
	automationsDryRunGenerator = func(*config.Config) digest.Generator { return gen }

	t.Setenv(hub.EnvHubDir, aohHubDir(t, ""))
	out, err := runAutomations(t, "dry-run", idArg(a.ID))
	// fix round 4: the owner is told the lease moved, and the verb fails
	require.ErrorIs(t, err, errAOHLeaseMoved, out)
	assert.Contains(t, err.Error(), "the writer lease moved to the other host while the dry run ran")
	runs := c.runs(t, a.ID)
	require.Len(t, runs, 1)
	assert.Equal(t, db.RunRunning, runs[0].Status, "the epoch moved after the claim: the CLI must not end the run (%s)", runs[0].Error)

	// The slot frees through the real recovery path: the holder's
	// MarkStaleDryRuns ends the left dry run once its budget (+1 min
	// grace) has passed, never before (the documented limit).
	require.NotNil(t, runs[0].StartedAt)
	deadline := runs[0].StartedAt.Add(time.Duration(runs[0].BudgetMinutes+1) * time.Minute)
	n, err := c.d.MarkStaleDryRuns(deadline.Add(-time.Second))
	require.NoError(t, err)
	assert.Zero(t, n, "inside its budget the dry run is a live CLI's to the holder")
	n, err = c.d.MarkStaleDryRuns(deadline.Add(time.Second))
	require.NoError(t, err)
	assert.Equal(t, 1, n, "past its budget the holder ends it")
	epoch.Store(1)
	t.Setenv(hub.EnvHubDir, t.TempDir()) // unlinked: no lease to ask
	out, err = runAutomations(t, "dry-run", idArg(a.ID))
	require.NoError(t, err, out)
	runs = c.runs(t, a.ID)
	assert.Equal(t, db.RunSucceeded, runs[0].Status, "unlinked: %s", runs[0].Error)
	assert.Len(t, runs, 2)
}

// TestAOHCLILeaseReadsHeldAndEpochTogether (Task 21 fix round 4): the CLI
// executor's lease comes from one read of the held-status file: a file
// that is missing or stale (another boot) gives not held, never held at
// epoch 0 — also while the separate held check (aohHostHoldsLease) still
// says held, as a lease expiring between two reads would.
func TestAOHCLILeaseReadsHeldAndEpochTogether(t *testing.T) {
	dir := aohHubDir(t, "")
	t.Setenv(hub.EnvHubDir, dir)
	origHeld := aohHostHoldsLease
	t.Cleanup(func() { aohHostHoldsLease = origHeld })
	aohHostHoldsLease = func() bool { return true }

	for name, file := range map[string]string{
		"missing": "",
		"stale":   `{"held":true,"epoch":7,"until_boot_ns":9223372036854775807,"boot_id":"another-boot","workspace":""}`,
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(dir, host.HeldFileName)
			_ = os.Remove(path)
			if file != "" {
				require.NoError(t, os.WriteFile(path, []byte(file), 0o600))
			}
			l := aohCLILeaseProbe(false)()
			assert.False(t, l.Held, "lease = %+v; want not held", l)
			assert.Zero(t, l.Epoch)
		})
	}
}

// TestAOHCLILeaseProbePinsItsWorkspace (Task 21 fix round 4): the probe
// reads the held file of the hub dir and workspace the command opened,
// captured when it is built; a workspace or hub dir switched afterwards
// does not change what it reads.
func TestAOHCLILeaseProbePinsItsWorkspace(t *testing.T) {
	first, second := aohHubDir(t, ""), aohHubDir(t, "")
	t.Setenv(hub.EnvHubDir, first)
	origRead, origWS := aohReadHeldEpoch, flagWorkspace
	t.Cleanup(func() { aohReadHeldEpoch, flagWorkspace = origRead, origWS })
	var gotDir, gotWS string
	aohReadHeldEpoch = func(dir, ws string) (bool, uint64) {
		gotDir, gotWS = dir, ws
		return ws == "acme" && dir == first, 3
	}
	flagWorkspace = "acme"
	probe := aohCLILeaseProbe(false)
	flagWorkspace = "other"
	t.Setenv(hub.EnvHubDir, second)
	l := probe()
	assert.Equal(t, "acme", gotWS)
	assert.Equal(t, first, gotDir)
	assert.True(t, l.Held)
	assert.Equal(t, uint64(3), l.Epoch)
}

// epochMovingGenerator moves the test's lease epoch on each llm() call.
type epochMovingGenerator struct {
	*automationstest.FakeGenerator
	move func()
}

func (g *epochMovingGenerator) Generate(ctx context.Context, system, user, session string) (string, *digest.Usage, string, error) {
	g.move()
	return g.FakeGenerator.Generate(ctx, system, user, session)
}

// TestAOHCancelRechecksTheLeaseInItsTransaction (Task 21 fix round 3,
// codex P2 #5): the lease the pre-check saw can move before the cancel's
// transaction takes the write lock; the cancel asks again inside it, so a
// lease lost in between writes nothing and the verb still refuses with
// errAOHWriting. A workbench run is not asked at all.
func TestAOHCancelRechecksTheLeaseInItsTransaction(t *testing.T) {
	c := newAutoCLI(t)
	personal := c.confirmedRecipe(t, "digest", autoCLIRecipeText(`return 1`))
	run, _, err := c.d.EnqueueAutomationRun(db.EnqueueRequest{AutomationID: personal.ID, Trigger: db.TriggerManual, Now: time.Now()})
	require.NoError(t, err)

	t.Setenv(hub.EnvHubDir, aohHubDir(t, ""))
	origHeld := aohHostHoldsLease
	t.Cleanup(func() { aohHostHoldsLease = origHeld })
	asked := 0
	aohHostHoldsLease = func() bool { asked++; return asked == 1 } // held at the pre-check only

	_, err = runAutomations(t, "cancel", idArg(run))
	require.ErrorIs(t, err, errAOHWriting)
	assert.Equal(t, 2, asked, "asked at the pre-check and inside the transaction")
	got, err := c.d.GetAutomationRun(run)
	require.NoError(t, err)
	assert.Equal(t, db.RunQueued, got.Status, "the lease lost before the write: nothing written")
}

// TestAOHTowerReplyKnowsTheHostRole (Task 21): the daemon's inbox.act is
// given this host's role, so its Reply refuses a Mac-only recipe on the
// always-on host (inboxfeed tests the refusal itself); without the field
// no test of the tower fails, so this scans the source.
func TestAOHTowerReplyKnowsTheHostRole(t *testing.T) {
	deps := funcExprs(t, "sync.go", "towerActDeps")
	assert.True(t, deps["OnAOH: aohOnAlwaysOnHost"], "towerActDeps must set ActDeps.OnAOH: aohOnAlwaysOnHost")
}
