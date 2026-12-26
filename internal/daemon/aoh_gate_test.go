package daemon

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/lease"
	"watchtower/internal/aoh/link"
	"watchtower/internal/aoh/peer"
	"watchtower/internal/automations"
	"watchtower/internal/automations/automationstest"
	"watchtower/internal/automations/builtin"
	"watchtower/internal/briefing"
	"watchtower/internal/config"
	"watchtower/internal/customtracks"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/guide"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/memfake"
	"watchtower/internal/ideas"
	"watchtower/internal/targets"
	"watchtower/internal/tracks"
)

// The always-on hub's writer-lease gate (aoh_gate.go, AOH spec §6.1).

// writeLinkFile writes aoh.json into a fresh hub dir: a finished link when
// linking is "", one still being made otherwise; withKey adds a key ring
// holding a workspace key (link.Open needs one).
func writeLinkFile(t *testing.T, linking string, withKey bool) string {
	t.Helper()
	dir := t.TempDir()
	writeLinkInto(t, dir, linking, withKey)
	return dir
}

// writeLinkInto writes the link files writeLinkFile writes into dir (as
// `aoh accept` or `aoh link` finishes a link under a running daemon).
func writeLinkInto(t *testing.T, dir, linking string, withKey bool) {
	t.Helper()
	st := link.State{Version: 1, WorkspaceLinkID: "link-1", Role: link.RolePrimary,
		Primary: link.HostKeys{HubID: "hub-mac"}, AOH: link.HostKeys{HubID: "hub-aoh"},
		PrimaryRelayAuthKey: make(ed25519.PublicKey, ed25519.PublicKeySize), Linking: linking}
	buf, err := json.Marshal(st)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, link.StateFileName), buf, 0o600))
	if withKey {
		ks, err := peer.OpenKeyStore(dir)
		require.NoError(t, err)
		_, err = ks.Rotate(t.Context())
		require.NoError(t, err)
	}
}

// fakeLease is a writer lease the test holds or drops, counting the asks.
type fakeLease struct {
	held atomic.Bool
	asks atomic.Int32
}

func (f *fakeLease) HeldNow() (uint64, bool) {
	f.asks.Add(1)
	return 1, f.held.Load()
}

// syncBuf is a log sink safe for the phase goroutines.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// gatedPipelines are the pipeline_runs names of the lease-gated phases.
var gatedPipelines = []string{
	"briefing", "custom_tracks", "day_plan", "digests", "history-backfill", "ideas", "jira-boards",
	"next_step", "people", "people-backfill", "stream-digests", "tracks",
}

// aohCycle is a daemon with every feature on and a fake behind every
// source (the BGAI-01 cycle harness), background AI allowed, with an AI
// schedule recipe and an AI event recipe on an executor whose writer probe
// is the daemon's.
type aohCycle struct {
	d                    *Daemon
	database             *db.DB
	gen                  *cycleGen
	slackCalls           *atomic.Int32
	jiraSyncs, mailSyncs atomic.Int32
	exec                 *automations.Executor
	clock                *automationstest.FakeClock
	sched, event         db.Automation
	logs                 *syncBuf
	mail                 *cycleProbe
}

func newAOHCycle(t *testing.T, hubDir string, l LeaseSource) *aohCycle {
	t.Helper()
	daemonOrigin(t)
	fc := newFakeConsent(consentAllowed)
	overrideConsent(t, fc)
	d, database, slackCalls, _ := newConsentCycleDaemon(t, fc)
	c := &aohCycle{d: d, database: database, gen: &cycleGen{}, slackCalls: slackCalls, logs: &syncBuf{}}
	d.SetLogger(log.New(c.logs, "", 0))
	quiet := log.New(io.Discard, "", 0)
	d.UseWorkspaceLink(hubDir)
	if l != nil {
		d.SetWriterLease(l)
	}

	cfg := d.config
	cfg.Digest = config.DigestConfig{Enabled: true, MinMessages: 3, BatchMaxChannels: 1, Language: "English"}
	cfg.Tracks.Enabled = true
	cfg.People.Enabled = true
	cfg.Streams.Enabled = true
	cfg.Ideas.Enabled = true
	cfg.Targets.NextStep.Enabled = true
	cfg.Briefing.Enabled = true
	cfg.DayPlan.Enabled = true
	cfg.Sync.BackfillDays = 30
	gen := c.gen
	d.SetDigestPipeline(digest.New(database, cfg, gen, quiet))
	seedThreeDigestChannels(t, database)
	d.SetTracksPipeline(tracks.New(database, cfg, gen, quiet))
	d.SetCustomTracksPipeline(customtracks.New(database, gen, cfg.Digest.Language, quiet))
	d.SetPeoplePipeline(guide.New(database, cfg, gen, quiet))
	d.SetIdeasPipeline(ideas.New(database, cfg, gen, quiet))
	d.SetBriefingPipeline(briefing.New(database, cfg, gen, quiet))
	d.SetNextStepPipeline(targets.New(database, &cfg.Targets, gen, nil, cfg.Digest.Language, quiet))
	d.SetDayPlanPipeline(&fakeDayPlanRunner{})

	c.clock = automationstest.NewFakeClock(time.Date(2026, 10, 14, 8, 30, 0, 0, time.Local))
	slotExec := automations.NewExecutor(database, automations.Backends{DB: database, Clock: c.clock,
		Primitives: d.BuiltinPrimitives(), DefaultPrompt: builtin.DefaultPromptFunc}, automations.ExecutorOptions{Logger: quiet})
	gates := map[string]builtin.Gate{morningBriefID: d.MorningBriefGate(), trackMyThreadsID: d.TrackMyThreadsGate(),
		ideaFinderID: d.IdeaFinderGate(), waitingForMeID: d.WaitingForMeGate()}
	_, err := builtin.Sync(context.Background(), database, cfg.WorkspaceDir(), cfg, c.clock.Now())
	require.NoError(t, err)
	d.SetBuiltins(builtin.NewRunner(database, slotExec, gates, cfg, c.clock, quiet),
		map[string]bool{morningBriefID: true, trackMyThreadsID: true, ideaFinderID: true, customTracksID: true})

	acct, err := database.CreateEmailAccount(db.EmailAccount{Provider: "imap", EmailAddress: "me@example.com",
		Host: "imap.example.com", Port: 993, Security: "ssl", Folder: "INBOX"})
	require.NoError(t, err)
	now := time.Now()
	_, err = database.StartHistoryBackfill("imap", acct, float64(now.AddDate(0, 0, -30).Unix()),
		float64(now.AddDate(0, 0, -3).Unix()), now)
	require.NoError(t, err)
	c.mail = newCycleProbe()
	c.mail.onSync = func() { c.mailSyncs.Add(1) }
	c.mail.fetchRange = func(context.Context) error { return nil }
	d.imapSyncers = []mailSyncer{c.mail}

	jiraAcct, err := database.CreateJiraAccount(db.JiraAccount{CloudID: "c1", SiteURL: "https://acme.example.com",
		SiteName: "acme", Label: "work"})
	require.NoError(t, err)
	issue := db.JiraIssue{AccountID: jiraAcct, Key: "PAY-1", ProjectKey: "PAY", Summary: "s", Status: "Open",
		StatusCategory: "new", Priority: "High", CreatedAt: "2026-10-01T00:00:00Z",
		UpdatedAt: "2026-10-02T00:00:00Z", SyncedAt: "2026-10-02T00:00:00Z"}
	require.NoError(t, database.UpsertJiraIssue(issue))
	d.jiraSyncers = []jiraAccountSyncer{&writingJiraSyncer{stubJiraSyncer: stubJiraSyncer{accountID: jiraAcct}, write: func() {
		n := c.jiraSyncs.Add(1)
		issue.Status, issue.UpdatedAt = []string{"Done", "Open"}[n%2], time.Date(2026, 10, 2, int(n), 0, 0, 0, time.UTC).Format(time.RFC3339)
		require.NoError(t, database.UpsertJiraIssue(issue))
	}}}

	c.sched = automationstest.SeedAutomation(t, database, bgaiSchedRecipe,
		automationstest.SeedOptions{Slug: "hourly", Now: c.clock.Now()})
	c.event = automationstest.SeedAutomation(t, database, bgaiEventRecipe,
		automationstest.SeedOptions{Slug: "jira-watch", Now: c.clock.Now()})
	d.SetAutomationEvents(automations.NewBus(database, c.clock, func() {}, quiet))
	c.exec = automations.NewExecutor(database, automations.Backends{DB: database, Generator: gen,
		Registry: &automationstest.FakeRegistry{}, Clock: c.clock},
		automations.ExecutorOptions{Logger: quiet, Writer: d.AutomationsWriter()})
	return c
}

// cycle is one sync cycle, then a schedule run queued as the scheduler
// would and one executor poll.
func (c *aohCycle) cycle(t *testing.T, at time.Time) {
	t.Helper()
	c.clock.Set(at)
	c.d.lastJira = time.Time{}
	c.d.runSync(context.Background(), context.Background())
	_, _, err := c.database.EnqueueAutomationRun(db.EnqueueRequest{AutomationID: c.sched.ID,
		Trigger: db.TriggerManual, Now: at})
	require.NoError(t, err)
	_, err = c.exec.Step(context.Background())
	require.NoError(t, err)
	c.exec.Wait()
}

func (c *aohCycle) runsOf(t *testing.T, a db.Automation, status string) int {
	t.Helper()
	return countRows(t, c.database, `SELECT COUNT(*) FROM automation_runs WHERE automation_id = ? AND status = ?`, a.ID, status)
}

// assertNothingGatedRan: no source sync, no gated pipeline_runs row, no
// model call, no run started or queued by an event, no ideas lock.
func (c *aohCycle) assertNothingGatedRan(t *testing.T, label string) {
	t.Helper()
	assert.Zero(t, c.slackCalls.Load(), "%s: Slack synced", label)
	assert.Zero(t, c.jiraSyncs.Load(), "%s: Jira synced", label)
	assert.Zero(t, c.mailSyncs.Load(), "%s: mail synced", label)
	assert.Zero(t, c.gen.calls.Load(), "%s: a model call", label)
	for _, name := range pipelineRunNames(t, c.database) {
		assert.NotContains(t, gatedPipelines, name, "%s: a gated pipeline_runs row", label)
	}
	assert.Zero(t, countRows(t, c.database,
		`SELECT COUNT(*) FROM automation_runs WHERE status NOT IN ('queued')`), "%s: an automation run moved", label)
	assert.Zero(t, countRows(t, c.database,
		`SELECT COUNT(*) FROM automation_runs WHERE automation_id = ?`, c.event.ID), "%s: an event run was queued", label)
	for _, id := range []string{morningBriefID, trackMyThreadsID, ideaFinderID} {
		a, err := c.database.GetBuiltinAutomation(id)
		require.NoError(t, err)
		assert.Zero(t, countRows(t, c.database, `SELECT COUNT(*) FROM automation_runs WHERE automation_id = ?`, a.ID),
			"%s: built-in %s got a run row", label, id)
	}
	_, err := os.Stat(filepath.Join(c.d.config.WorkspaceDir(), "ideas_backfill.lock"))
	assert.True(t, os.IsNotExist(err), "%s: the ideas backfill lock was taken", label)
}

// assertGatedRan is the held side: the same sequence syncs, derives and
// runs the automations.
func (c *aohCycle) assertGatedRan(t *testing.T, label string) {
	t.Helper()
	assert.Positive(t, c.slackCalls.Load(), "%s: Slack syncs", label)
	assert.Equal(t, int32(1), c.jiraSyncs.Load(), "%s: Jira syncs once", label)
	assert.Equal(t, int32(1), c.mailSyncs.Load(), "%s: mail syncs once", label)
	assert.Positive(t, c.gen.calls.Load(), "%s: the model is called", label)
	names := pipelineRunNames(t, c.database)
	assert.True(t, slices.Contains(names, "digests"), "%s: the digest phase ran (%v)", label, names)
	assert.Positive(t, c.runsOf(t, c.sched, db.RunSucceeded), "%s: the queued run ran", label)
	assert.Positive(t, countRows(t, c.database, `SELECT COUNT(*) FROM automation_runs WHERE automation_id = ?`, c.event.ID),
		"%s: the event recipe got its run", label)
}

// TestAOH01_NoLeaseNoPhaseWrites (AOH spec §6.1): on a linked host without
// the writer lease a full cycle with every feature on and data behind
// every source syncs nothing, derives nothing, queues and claims no
// automation run and takes no lock; with no lease set yet it is the same
// (Task 16 sets it). Held, the same cycle does everything. Each change of
// the lease state is logged once.
func TestAOH01_NoLeaseNoPhaseWrites(t *testing.T) {
	t.Run("not held", func(t *testing.T) {
		fl := &fakeLease{}
		c := newAOHCycle(t, writeLinkFile(t, "", true), fl)
		c.cycle(t, time.Date(2026, 10, 14, 9, 0, 0, 0, time.Local))
		c.cycle(t, time.Date(2026, 10, 14, 9, 5, 0, 0, time.Local))
		c.assertNothingGatedRan(t, "not held")
		assert.Equal(t, 1, c.runsOf(t, c.sched, db.RunQueued), "the queued run (the second enqueue coalesced) waits, unclaimed")
		assert.Equal(t, 1, strings.Count(c.logs.String(), "does not hold the writer lease"),
			"two cycles log the no-lease state once:\n%s", c.logs.String())
		assert.Greater(t, fl.asks.Load(), int32(20), "the lease is asked before each gated phase")

		fl.held.Store(true)
		c.cycle(t, time.Date(2026, 10, 14, 10, 0, 0, 0, time.Local))
		c.assertGatedRan(t, "held")
		assert.Equal(t, 1, strings.Count(c.logs.String(), "this host holds the writer lease"),
			"the change to held is logged once:\n%s", c.logs.String())
	})

	t.Run("no lease set yet", func(t *testing.T) {
		c := newAOHCycle(t, writeLinkFile(t, "", true), nil)
		c.cycle(t, time.Date(2026, 10, 14, 9, 0, 0, 0, time.Local))
		c.assertNothingGatedRan(t, "no lease")

		fl := &fakeLease{}
		fl.held.Store(true)
		c.d.SetWriterLease(fl)
		c.cycle(t, time.Date(2026, 10, 14, 10, 0, 0, 0, time.Local))
		c.assertGatedRan(t, "lease set and held")
	})
}

// TestAOHKnowledgeOffOnAOH: the always-on host runs no Knowledge work of
// its own even when the config it shares with the primary turns Knowledge
// and its connectors on (AOH spec §3 non-goals): no image description (no
// model call, no media-describe run), no index of owner data (no
// knowledge-index run, only the built-in guide indexed) and no Confluence
// sync. The primary of the same link runs all three; a link that cannot be
// read runs none (fail closed).
func TestAOHKnowledgeOffOnAOH(t *testing.T) {
	type ran struct{ described, indexed, external bool }
	run := func(t *testing.T, hubDir string) ran {
		t.Helper()
		d, database := newKnowledgeTestDaemon(t)
		d.UseWorkspaceLink(hubDir)
		d.config.Knowledge.Enabled = true
		d.config.Knowledge.Connectors.Enabled = true
		seedOneJiraIssue(t, database) // also the Confluence source's account
		seedPendingMedia(t, database)
		gen := &mediaTestGen{}
		newMediaTestPipeline(d, database, gen, &mediaTestOpener{})
		_, err := database.CreateExtSource("confluence", 1, "ENG", "100", "Engineering")
		require.NoError(t, err)
		ext := &fakeExternalSync{}
		d.SetExternalSync(ext)

		d.phaseExternalSync(t.Context())
		d.phaseMediaDescribe(t.Context())
		d.phaseKnowledgeIndex(t.Context())

		var owner, guideDocs int
		require.NoError(t, database.QueryRow(`SELECT count(*) FROM kb_documents WHERE source <> 'guide'`).Scan(&owner))
		require.NoError(t, database.QueryRow(`SELECT count(*) FROM kb_documents WHERE source = 'guide'`).Scan(&guideDocs))
		assert.Positive(t, guideDocs, "the built-in guide is indexed on every host")
		described := gen.calls.Load() > 0 || countPipelineRuns(t, database, "media-describe") > 0
		indexed := owner > 0 || countPipelineRuns(t, database, "knowledge-index") > 0
		external := ext.calls > 0 || countPipelineRuns(t, database, "external-sync") > 0
		return ran{described, indexed, external}
	}

	aoh := writeLinkFile(t, "", true)
	setRole(t, aoh, link.RoleAOH)
	assert.Equal(t, ran{}, run(t, aoh), "the always-on host runs no Knowledge work")

	assert.Equal(t, ran{true, true, true}, run(t, writeLinkFile(t, "", true)), "the primary runs it")

	bad := writeLinkFile(t, "", true)
	require.NoError(t, os.WriteFile(filepath.Join(bad, link.StateFileName), []byte("{"), 0o600))
	assert.Equal(t, ran{}, run(t, bad), "an unreadable link fails closed")
}

// TestAOHUnlinkedDaemonUnchanged: without a workspace link (no aoh.json, a
// link still being made, an unset hub dir) the gate is off: the cycle runs
// as on main, a lease set by mistake is never asked, nothing is logged.
func TestAOHUnlinkedDaemonUnchanged(t *testing.T) {
	for name, dir := range map[string]func(t *testing.T) string{
		"no aoh.json":  func(t *testing.T) string { return t.TempDir() },
		"link pending": func(t *testing.T) string { return writeLinkFile(t, "zone", true) },
		"no hub dir":   func(*testing.T) string { return "" },
	} {
		t.Run(name, func(t *testing.T) {
			fl := &fakeLease{} // not held: must not matter
			c := newAOHCycle(t, dir(t), fl)
			if probe := c.d.AutomationsWriter(); probe != nil {
				assert.True(t, probe(), "unlinked, the writer probe always allows")
			}
			c.cycle(t, time.Date(2026, 10, 14, 10, 0, 0, 0, time.Local))
			c.assertGatedRan(t, name)
			assert.Zero(t, fl.asks.Load(), "an unlinked daemon never asks a lease")
			assert.NotContains(t, c.logs.String(), "aoh:")
		})
	}
}

// TestAOHLinkFinishedMidRunGates: a daemon started unlinked whose hub dir
// gets a finished link while it runs (`aoh accept`, `aoh link`) gates the
// next cycle: no gated phase writes and the executor poll claims nothing
// until the lease is held. The change is logged once.
func TestAOHLinkFinishedMidRunGates(t *testing.T) {
	dir := t.TempDir()
	fl := &fakeLease{}
	c := newAOHCycle(t, dir, fl)
	c.cycle(t, time.Date(2026, 10, 14, 9, 0, 0, 0, time.Local))
	c.assertGatedRan(t, "unlinked")
	assert.Zero(t, fl.asks.Load(), "unlinked, the lease is never asked")

	writeLinkInto(t, dir, "", true)
	snap := func() []int64 {
		return []int64{int64(c.slackCalls.Load()), int64(c.jiraSyncs.Load()), int64(c.mailSyncs.Load()),
			int64(c.gen.calls.Load()), int64(countGated(pipelineRunNames(t, c.database))),
			int64(countRows(t, c.database, `SELECT COUNT(*) FROM automation_runs WHERE status <> 'queued'`))}
	}
	before := snap()
	c.cycle(t, time.Date(2026, 10, 14, 9, 30, 0, 0, time.Local))
	assert.Equal(t, before, snap(), "linked mid-run without the lease: nothing gated ran")
	assert.Equal(t, 1, c.runsOf(t, c.sched, db.RunQueued), "the executor poll claimed nothing")
	assert.Positive(t, fl.asks.Load(), "linked, the lease is asked")
	assert.Equal(t, 1, strings.Count(c.logs.String(), "a workspace link appeared"), c.logs.String())

	fl.held.Store(true)
	c.cycle(t, time.Date(2026, 10, 14, 10, 0, 0, 0, time.Local))
	assert.Greater(t, c.jiraSyncs.Load(), int32(before[1]), "held: Jira syncs again")
	assert.Zero(t, c.runsOf(t, c.sched, db.RunQueued), "held: the queued run is claimed")
}

// countGated counts the gated pipeline names among names.
func countGated(names []string) int {
	n := 0
	for _, name := range names {
		if slices.Contains(gatedPipelines, name) {
			n++
		}
	}
	return n
}

// TestAOHUnreadableLinkFailsClosed: an aoh.json that cannot be read, or a
// finished link whose key ring holds no key, is a link this host cannot
// vouch for: no gated phase runs, even with a held lease set, and the
// reason is logged once for any number of cycles.
func TestAOHUnreadableLinkFailsClosed(t *testing.T) {
	garbage := func(t *testing.T) string {
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, link.StateFileName), []byte("{not json"), 0o600))
		return dir
	}
	wrongMode := func(t *testing.T) string {
		dir := writeLinkFile(t, "", true)
		require.NoError(t, os.Chmod(filepath.Join(dir, link.StateFileName), 0o644))
		return dir
	}
	noKey := func(t *testing.T) string { return writeLinkFile(t, "", false) }
	for name, dir := range map[string]func(t *testing.T) string{"garbage": garbage, "mode 0644": wrongMode, "no key ring": noKey} {
		t.Run(name, func(t *testing.T) {
			fl := &fakeLease{}
			fl.held.Store(true)
			c := newAOHCycle(t, dir(t), fl)
			c.cycle(t, time.Date(2026, 10, 14, 9, 0, 0, 0, time.Local))
			c.cycle(t, time.Date(2026, 10, 14, 9, 5, 0, 0, time.Local))
			c.assertNothingGatedRan(t, name)
			assert.Equal(t, 1, strings.Count(c.logs.String(), "the workspace link cannot be read"), c.logs.String())
			assert.Zero(t, fl.asks.Load(), "an unreadable link never trusts a lease")
		})
	}
}

// aohWorld is a memfake relay with the link's peer zone (the Mac created
// it, the always-on host joined) and a relay clock the test moves; every
// host's clocks follow it.
type aohWorld struct {
	f  *memfake.Fake
	mu sync.Mutex
	at time.Time
}

const aohZoneLink = "link-1"

var aohKey = peer.NewWorkspaceKey()

type aohRing struct{}

func (aohRing) Key(epoch uint32) (peer.WorkspaceKey, bool) { return aohKey, epoch == aohKey.Epoch }
func (aohRing) Current() (peer.WorkspaceKey, bool)         { return aohKey, true }

type syncedClock struct{}

func (syncedClock) Synced() bool { return true }

func newAOHWorld(t *testing.T) *aohWorld {
	t.Helper()
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	w := &aohWorld{f: memfake.New(transport.KindRelay, nil), at: t0}
	w.f.SetRelayNow(t0)
	zone := transport.PeerZone(aohZoneLink)
	mac := w.f.As("mac")
	require.NoError(t, mac.CreatePeerZone(t.Context(), zone))
	tok, _, err := mac.InvitePeerHost(t.Context(), zone)
	require.NoError(t, err)
	require.NoError(t, w.f.As("aoh").JoinPeerZone(t.Context(), zone, tok))
	return w
}

func (w *aohWorld) now() time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.at
}

func (w *aohWorld) advance(d time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.at = w.at.Add(d)
	w.f.SetRelayNow(w.at)
}

// downable is a host's view of the relay that the test can take away.
type downable struct {
	transport.Transport
	down atomic.Bool
}

var errRelayDown = transport.ErrUnavailable

func (h *downable) Save(ctx context.Context, items []transport.SaveItem) ([]transport.Outcome, error) {
	if h.down.Load() {
		return nil, errRelayDown
	}
	return h.Transport.Save(ctx, items)
}

func (h *downable) Changes(ctx context.Context, zone string, since uint64) (transport.Batch, error) {
	if h.down.Load() {
		return transport.Batch{}, errRelayDown
	}
	return h.Transport.Changes(ctx, zone, since)
}

// host is a real lease of id over the world's relay, admitted, its clocks
// on relay time (the boot clock counts every second, no sleep).
func (w *aohWorld) host(id string) (*lease.Lease, *downable) {
	h := &downable{Transport: w.f.As(id)}
	l := lease.New(h, transport.PeerZone(aohZoneLink), aohRing{}, id, syncedClock{})
	start := w.now()
	since := func() time.Duration { return w.now().Sub(start) }
	l.SetHostClocks(lease.HostClocks{Wall: w.now, Boot: func() (time.Duration, error) { return since(), nil }, Mono: since})
	l.SetAdmitted(true)
	return l, h
}

// leaseDaemon is a linked daemon with a counting Slack and Jira on the
// world's lease of id, and digests on.
func leaseDaemon(t *testing.T, l *lease.Lease) (*Daemon, *db.DB, *atomic.Int32, *countingJiraSyncer, *cycleGen) {
	t.Helper()
	d, database, slackCalls, jira := newConsentCycleDaemon(t, newFakeConsent(consentAllowed))
	d.SetLogger(log.New(io.Discard, "", 0))
	d.UseWorkspaceLink(writeLinkFile(t, "", true))
	d.SetWriterLease(l)
	gen := &cycleGen{}
	d.config.Digest = config.DigestConfig{Enabled: true, MinMessages: 3, BatchMaxChannels: 1, Language: "English"}
	d.SetDigestPipeline(digest.New(database, d.config, gen, log.New(io.Discard, "", 0)))
	seedThreeDigestChannels(t, database)
	return d, database, slackCalls, jira, gen
}

// TestAOHWakeRechecksLeaseBeforeNextPhase: the lease is asked before each
// phase, not once per cycle. The Mac holds a real lease; while its mail
// phase runs, relay time moves past the TTL with no new answer (a long
// phase, a sleep): Slack before it ran, Jira and the digests after it do
// not. A daemon restarted after a crash mid-phase starts with no answer and
// runs nothing until its lease answers again.
func TestAOHWakeRechecksLeaseBeforeNextPhase(t *testing.T) {
	daemonOrigin(t)
	w := newAOHWorld(t)
	l, _ := w.host("mac")
	st, err := l.Tick(t.Context())
	require.NoError(t, err)
	require.Equal(t, lease.Held, st)

	d, database, slackCalls, jira, gen := leaseDaemon(t, l)
	mail := newCycleProbe()
	mail.onSync = func() { w.advance(lease.TTL + time.Second) }
	d.imapSyncers = []mailSyncer{mail}
	d.runSync(context.Background(), context.Background())

	assert.Positive(t, slackCalls.Load(), "Slack ran while the lease was held")
	assert.Len(t, mail.started, 1, "the mail phase ran (it was held at its start)")
	assert.Zero(t, jira.syncs.Load(), "Jira, after the lease ran out mid-cycle, must not run")
	assert.Zero(t, gen.calls.Load(), "no digest after the lease ran out")
	assert.NotContains(t, pipelineRunNames(t, database), "digests")

	// The crash: a new process, a new lease over the same relay, no answer.
	again, _ := w.host("mac")
	d2, _, slack2, jira2, gen2 := leaseDaemon(t, again)
	d2.runSync(context.Background(), context.Background())
	assert.Zero(t, slack2.Load()+jira2.syncs.Load()+gen2.calls.Load(), "a restarted daemon writes nothing before its lease answers")

	st, err = again.Tick(t.Context())
	require.NoError(t, err)
	require.Equal(t, lease.Held, st)
	d2.runSync(context.Background(), context.Background())
	assert.Positive(t, slack2.Load(), "held again after the answer: the cycle runs")
}

// TestAOHRelayDownNobodyWrites (AOH spec §6.1): the Mac holds the lease,
// then the relay goes away for both hosts and relay time passes the TTL:
// neither daemon syncs. The relay comes back for the always-on host only:
// it takes the lease and syncs; the Mac, still cut off, does not. One
// sync reaches the (fake) Slack in all.
func TestAOHRelayDownNobodyWrites(t *testing.T) {
	daemonOrigin(t)
	w := newAOHWorld(t)
	macLease, macRelay := w.host("mac")
	aohLease, aohRelay := w.host("aoh")
	st, err := macLease.Tick(t.Context())
	require.NoError(t, err)
	require.Equal(t, lease.Held, st)

	mac, _, macSlack, macJira, _ := leaseDaemon(t, macLease)
	aoh, _, aohSlack, aohJira, _ := leaseDaemon(t, aohLease)
	cycles := 0
	run := func(d *Daemon, slack *atomic.Int32) {
		before := slack.Load()
		d.lastJira = time.Time{}
		d.runSync(context.Background(), context.Background())
		if slack.Load() > before {
			cycles++
		}
	}

	macRelay.down.Store(true)
	aohRelay.down.Store(true)
	w.advance(lease.TTL + time.Second)
	_, err = macLease.Tick(t.Context())
	require.ErrorIs(t, err, transport.ErrUnavailable)
	_, err = aohLease.Tick(t.Context())
	require.ErrorIs(t, err, transport.ErrUnavailable)
	run(mac, macSlack)
	run(aoh, aohSlack)
	assert.Zero(t, cycles, "relay down for both past the TTL: nobody writes")

	aohRelay.down.Store(false)
	st, err = aohLease.Tick(t.Context())
	require.NoError(t, err)
	require.Equal(t, lease.Held, st)
	run(aoh, aohSlack)
	run(mac, macSlack)

	assert.Equal(t, 1, cycles, "one sync reached Slack in all")
	assert.Positive(t, aohSlack.Load(), "the always-on host, holding the lease, synced")
	assert.Zero(t, macSlack.Load(), "the Mac, cut off and past its TTL, did not")
	assert.Equal(t, int32(1), aohJira.syncs.Load()+macJira.syncs.Load())
}

// TestAOHEventFlushWaitsForLease: the cycle's event flush is gated on its
// own, so events a phase published before the lease was lost (the phase ran
// while held, the flush comes after the TTL) queue no event run on a host
// that no longer holds it. They are dropped, not kept for later; the cycle
// ends either way.
func TestAOHEventFlushWaitsForLease(t *testing.T) {
	d := New(&config.Config{})
	d.SetLogger(log.New(io.Discard, "", 0))
	d.UseWorkspaceLink(writeLinkFile(t, "", true))
	fl := &fakeLease{}
	d.SetWriterLease(fl)
	start := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	rec := newRecordingEvents()
	d.cycleEvents = rec
	d.flushAutomationEvents(start)
	assert.Empty(t, rec.callList(), "no flush without the lease")
	assert.Nil(t, d.cycleEvents, "the cycle's events end either way")
	assert.Equal(t, int32(1), fl.asks.Load())

	fl.held.Store(true)
	rec = newRecordingEvents()
	d.cycleEvents = rec
	d.flushAutomationEvents(start)
	assert.Equal(t, []string{"flush:" + start.Format(time.RFC3339Nano)}, rec.callList(), "held: one flush")
}

// TestAOHApprovalHookQueuesOnlyWithLease (spec §6.1): on a linked host
// without the writer lease an approval's change queues no Needs approval
// run (a replicated row; the holder's approval sweep redraws the card);
// once the lease is held it queues one as on main.
func TestAOHApprovalHookQueuesOnlyWithLease(t *testing.T) {
	d, database, exec, _, id := newApprovalTestDaemon(t)
	d.UseWorkspaceLink(writeLinkFile(t, "", true))
	l := &fakeLease{}
	d.SetWriterLease(l)
	d.installApprovalHook()
	_, err := database.InsertAgentAction(db.AgentAction{Tool: "create_target", ArgsJSON: `{}`})
	require.NoError(t, err)
	assert.Zero(t, queuedRuns(t, database, id), "no run queued without the lease")
	assert.Zero(t, exec.wakes.Load())

	l.held.Store(true)
	_, err = database.InsertAgentAction(db.AgentAction{Tool: "create_target", ArgsJSON: `{}`})
	require.NoError(t, err)
	assert.Equal(t, 1, queuedRuns(t, database, id), "the holder queues it")
}

// TestAOHBuiltinStartSweepWaitsForLease (AOH spec §6.1, AUTO-08): the
// built-in runs a previous daemon left running are journalled rows, so a
// linked daemon starting without the writer lease leaves them alone; the
// first slot it runs holding the lease ends them before the slot's run.
func TestAOHBuiltinStartSweepWaitsForLease(t *testing.T) {
	f := newMBFixture(t, nil)
	f.d.UseWorkspaceLink(writeLinkFile(t, "", true))
	fl := &fakeLease{}
	f.d.SetWriterLease(fl)
	a, err := f.db.GetBuiltinAutomation(morningBriefID)
	require.NoError(t, err)
	left, _, err := f.db.EnqueueAutomationRun(db.EnqueueRequest{AutomationID: a.ID, Trigger: db.TriggerSync, Now: mbAt(9, 0)})
	require.NoError(t, err)
	_, err = f.db.Exec(`UPDATE automation_runs SET status = 'running', started_at = queued_at WHERE id = ?`, left)
	require.NoError(t, err)

	f.d.sweepBuiltinRuns() // the daemon's start, without the lease
	r, err := f.db.GetAutomationRun(left)
	require.NoError(t, err)
	assert.Equal(t, db.RunRunning, r.Status, "a start without the lease ends no built-in run")

	fl.held.Store(true)
	f.cycle(mbAt(10, 0))
	r, err = f.db.GetAutomationRun(left)
	require.NoError(t, err)
	assert.Equal(t, db.RunFailed, r.Status, "the first held slot ends the left run")
	assert.Equal(t, db.ErrKindInterrupted, r.ErrorKind)
	runs := f.runs(t)
	require.Len(t, runs, 2)
	for _, run := range runs {
		if run.ID != left {
			assert.Equal(t, db.RunSucceeded, run.Status, run.Error)
		}
	}
}

// TestAOHBuiltinSweepOnFirstHeldProbe: the built-in sweep a start without
// the lease deferred runs at the first check that finds the lease held (the
// executor's poll asks it), not only before a sync slot — a sync that stays
// paused would otherwise leave the old runs holding the holder's slots.
func TestAOHBuiltinSweepOnFirstHeldProbe(t *testing.T) {
	f := newMBFixture(t, nil)
	f.d.UseWorkspaceLink(writeLinkFile(t, "", true))
	fl := &fakeLease{}
	f.d.SetWriterLease(fl)
	a, err := f.db.GetBuiltinAutomation(morningBriefID)
	require.NoError(t, err)
	left, _, err := f.db.EnqueueAutomationRun(db.EnqueueRequest{AutomationID: a.ID, Trigger: db.TriggerSync, Now: mbAt(9, 0)})
	require.NoError(t, err)
	_, err = f.db.Exec(`UPDATE automation_runs SET status = 'running', started_at = queued_at WHERE id = ?`, left)
	require.NoError(t, err)

	f.d.sweepBuiltinRuns() // the daemon's start, without the lease
	probe := f.d.AutomationsWriter()
	require.False(t, probe())
	r, err := f.db.GetAutomationRun(left)
	require.NoError(t, err)
	assert.Equal(t, db.RunRunning, r.Status, "no sweep without the lease")

	fl.held.Store(true)
	require.True(t, probe())
	r, err = f.db.GetAutomationRun(left)
	require.NoError(t, err)
	assert.Equal(t, db.RunFailed, r.Status, "the first held check ends the left run, no slot needed")
	assert.Equal(t, db.ErrKindInterrupted, r.ErrorKind)
}

// gateOnly is a Daemon with nothing but the lease gate wired, its clock
// at *now.
func gateOnly(t *testing.T, fl *fakeLease, now *time.Time) *Daemon {
	t.Helper()
	d := &Daemon{logger: log.New(io.Discard, "", 0)}
	d.aoh.now = func() time.Time { return *now }
	d.SetWriterLease(fl)
	return d
}

// TestAOHLinkReadErrorRetried: a link read that fails once (a transient
// error) keeps the gate closed, and is read again after linkRetryAfter even
// when the files did not change — it does not stay closed for good.
func TestAOHLinkReadErrorRetried(t *testing.T) {
	dir := writeLinkFile(t, "", true)
	fl := &fakeLease{}
	fl.held.Store(true)
	now := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	d := gateOnly(t, fl, &now)
	var fail atomic.Bool
	fail.Store(true)
	d.aoh.load = func(dir string) (bool, error) {
		if fail.Load() {
			return true, io.ErrUnexpectedEOF
		}
		return WorkspaceLinked(dir)
	}
	d.UseWorkspaceLink(dir)
	gated, held := d.writerAllowed()
	require.True(t, gated)
	require.False(t, held, "a link read error fails closed")

	fail.Store(false)
	now = now.Add(linkRetryAfter - time.Second)
	_, held = d.writerAllowed()
	assert.False(t, held, "before the retry interval the error stands")
	now = now.Add(time.Second)
	gated, held = d.writerAllowed()
	assert.True(t, gated)
	assert.True(t, held, "the read is retried with the same stamp and the link opens")
}

// TestAOHDanglingLinkSymlinkFailsClosed: an aoh.json that turns into a
// symlink to nowhere is not "no link" (a stat that follows it would see
// nothing there and fail open): the gate reads it again and closes.
func TestAOHDanglingLinkSymlinkFailsClosed(t *testing.T) {
	dir := t.TempDir()
	fl := &fakeLease{}
	fl.held.Store(true)
	now := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	d := gateOnly(t, fl, &now)
	d.UseWorkspaceLink(dir)
	gated, _ := d.writerAllowed()
	require.False(t, gated, "no aoh.json: not gated")

	require.NoError(t, os.Symlink(filepath.Join(dir, "nowhere"), filepath.Join(dir, link.StateFileName)))
	gated, held := d.writerAllowed()
	assert.True(t, gated, "a dangling aoh.json symlink is a link this host cannot read")
	assert.False(t, held)
}

// TestAOHUnsweptBuiltinsStartNoSlot: a slot starts only once the built-in
// sweep has succeeded. A sweep that fails before the slot (a busy database,
// a lease flap) skips the slot this cycle, so no slot run is live while a
// later sweep (the executor's held check) could end it; the next cycle
// sweeps and runs the slot, and a held check during that live run ends
// nothing.
func TestAOHUnsweptBuiltinsStartNoSlot(t *testing.T) {
	f := newMBFixture(t, nil)
	f.d.UseWorkspaceLink(writeLinkFile(t, "", true))
	fl := &fakeLease{}
	fl.held.Store(true)
	f.d.SetWriterLease(fl)
	var fail atomic.Bool
	fail.Store(true)
	f.d.markBuiltinRuns = func(now time.Time) (int, error) {
		if fail.Load() {
			return 0, errors.New("database is locked")
		}
		return f.db.MarkInterruptedBuiltinRuns(now)
	}
	a, err := f.db.GetBuiltinAutomation(morningBriefID)
	require.NoError(t, err)
	left, _, err := f.db.EnqueueAutomationRun(db.EnqueueRequest{AutomationID: a.ID, Trigger: db.TriggerSync, Now: mbAt(9, 0)})
	require.NoError(t, err)
	_, err = f.db.Exec(`UPDATE automation_runs SET status = 'running', started_at = queued_at WHERE id = ?`, left)
	require.NoError(t, err)
	probe := f.d.AutomationsWriter()
	f.gen.onBrief = func() { // the slot run is live: the executor's held check
		fail.Store(false)
		probe()
	}

	f.cycle(mbAt(10, 0))
	require.Len(t, f.runs(t), 1, "no slot run starts while the sweep has not succeeded")
	assert.Zero(t, f.gen.count())

	fail.Store(false)
	f.cycle(mbAt(10, 5))
	runs := f.runs(t)
	require.Len(t, runs, 2)
	for _, run := range runs {
		if run.ID == left {
			assert.Equal(t, db.RunFailed, run.Status)
			assert.Equal(t, db.ErrKindInterrupted, run.ErrorKind)
		} else {
			assert.Equal(t, db.RunSucceeded, run.Status, "the live slot run survives a held check: %s", run.Error)
		}
	}
}

// flipLease is held for its first heldAsks asks, then not.
type flipLease struct {
	asks     atomic.Int32
	heldAsks int32
}

func (l *flipLease) HeldNow() (uint64, bool) { return 1, l.asks.Add(1) <= l.heldAsks }

// TestAOHProbeReasksAfterSweep: the executor's held check that runs the
// deferred built-in sweep answers the lease as it is after the sweep (which
// can take a while), not the answer it had before it.
func TestAOHProbeReasksAfterSweep(t *testing.T) {
	f := newMBFixture(t, nil)
	f.d.UseWorkspaceLink(writeLinkFile(t, "", true))
	a, err := f.db.GetBuiltinAutomation(morningBriefID)
	require.NoError(t, err)
	left, _, err := f.db.EnqueueAutomationRun(db.EnqueueRequest{AutomationID: a.ID, Trigger: db.TriggerSync, Now: mbAt(9, 0)})
	require.NoError(t, err)
	_, err = f.db.Exec(`UPDATE automation_runs SET status = 'running', started_at = queued_at WHERE id = ?`, left)
	require.NoError(t, err)
	l := &flipLease{heldAsks: 2} // the probe's check and the sweep's own, then lost
	f.d.SetWriterLease(l)

	assert.False(t, f.d.AutomationsWriter()(), "the lease was lost during the sweep")
	r, err := f.db.GetAutomationRun(left)
	require.NoError(t, err)
	assert.Equal(t, db.RunFailed, r.Status, "the sweep ran while held")
}

// TestAOHLeaseHolderProbe: the tower's holder probe is nil without a hub
// dir, true while unlinked, the lease while linked (AOH spec P1).
func TestAOHLeaseHolderProbe(t *testing.T) {
	now := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	fl := &fakeLease{}
	d := gateOnly(t, fl, &now)
	assert.Nil(t, d.LeaseHolder(), "never linked: no probe")
	d.UseWorkspaceLink(t.TempDir()) // no aoh.json yet
	probe := d.LeaseHolder()
	require.NotNil(t, probe)
	assert.True(t, probe(), "unlinked: always the holder")
	d.UseWorkspaceLink(writeLinkFile(t, "", true))
	probe = d.LeaseHolder()
	assert.False(t, probe(), "linked, lease not held")
	fl.held.Store(true)
	assert.True(t, probe(), "linked, lease held")
}
