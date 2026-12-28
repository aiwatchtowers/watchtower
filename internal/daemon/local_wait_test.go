package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aiconsent"
	"watchtower/internal/automations"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/guide"
	"watchtower/internal/ideas"
	"watchtower/internal/inbox"
	"watchtower/internal/localonly"
	"watchtower/internal/providerhealth"
	"watchtower/internal/providerrouting"
	"watchtower/internal/providers"
	"watchtower/internal/tracks"
)

var (
	errServerDown = &localonly.Waiting{Reason: localonly.ServerDown}
	errModelBack  = &localonly.Waiting{Reason: localonly.ModelBack}
	errNoQuota    = &providerrouting.Deferred{Provider: "claude"}
)

// deferrals are the waits a call can end with. None spends anything, except
// that the briefing without quota does; only the local model's are noted as
// work that waits for it (row).
var deferrals = map[string]struct {
	wait error
	row  bool
}{
	"local model":    {errServerDown, true},
	"model is back":  {errModelBack, true},
	"provider quota": {errNoQuota, false},
}

// asBackground is a phase's ctx: these tests run in a process whose default
// origin is the owner.
func asBackground() context.Context {
	return aiconsent.WithAdmitted(context.Background(), "phase:test")
}

func localWaits(t *testing.T, database *db.DB, tag string) bool {
	t.Helper()
	rows, err := database.LocalWaiting(tag)
	require.NoError(t, err)
	return len(rows) > 0
}

// tagGenerator answers by call tag and counts the calls of each.
type tagGenerator struct {
	reply map[string]string
	err   map[string]error
	calls map[string]int
}

func (g *tagGenerator) Generate(ctx context.Context, _, _, _ string) (string, *digest.Usage, string, error) {
	tag, _ := digest.SourceFromContext(ctx)
	if g.calls == nil {
		g.calls = map[string]int{}
	}
	g.calls[tag]++
	return g.reply[tag], nil, "", g.err[tag]
}

// peopleWaitSetup is peopleBackoffTestSetup with three people who all have
// enough messages for a full card, so one people.batch call covers them.
func peopleWaitSetup(t *testing.T, gen *tagGenerator) (*Daemon, *db.DB) {
	t.Helper()
	d, database, _ := peopleBackoffTestSetup(t)
	now := time.Now()
	base := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()).Add(-2 * 24 * time.Hour)
	require.NoError(t, database.UpsertUser(db.User{ID: "1:U3", Name: "carol", DisplayName: "Carol"}))
	for u, id := range []string{"1:U1", "1:U2", "1:U3"} {
		for i := range guide.MinSituationMessages + 2 {
			require.NoError(t, database.UpsertMessage(db.Message{ChannelID: "C1", UserID: id, Text: "msg <@U1>",
				TS: fmt.Sprintf("%.6f", float64(base.Add(time.Duration(u*100+i)*time.Minute).Unix()))}))
		}
	}
	d.SetPeoplePipeline(guide.New(database, d.config, gen, d.logger))
	return d, database
}

func TestPeople_LocalWaitSkipsOnlyThatPerson(t *testing.T) {
	const card = `{"user_id":%q,"summary":"s","communication_style":"driver","decision_role":"contributor"}`
	gen := &tagGenerator{
		reply: map[string]string{
			"people.batch": "[" + fmt.Sprintf(card, "1:U1") + "," + fmt.Sprintf(card, "1:U3") + "]",
			"people.team":  `{"summary":"team","tips":[]}`,
		},
		err: map[string]error{"people.reduce": errServerDown},
	}
	d, database := peopleWaitSetup(t, gen)
	cards := func() (n int) {
		require.NoError(t, database.QueryRow(`SELECT COUNT(*) FROM people_cards`).Scan(&n))
		return n
	}

	for range maxDailyAIAttempts + 1 {
		d.phasePeopleCards(asBackground())
	}
	assert.True(t, d.lastPeople.IsZero(), "no stamp while someone waits")
	assert.Zero(t, d.peopleAttempts)
	assert.Equal(t, 1, gen.calls["people.batch"], "no second cloud call next cycle")
	assert.Equal(t, maxDailyAIAttempts+1, gen.calls["people.reduce"])
	assert.Equal(t, 2, cards())
	assert.True(t, localWaits(t, database, "people.reduce"))

	gen.answer("people.reduce")
	d.phasePeopleCards(asBackground())
	assert.False(t, d.lastPeople.IsZero(), "stamped once nobody waits")
	assert.Equal(t, 1, gen.calls["people.batch"], "nobody else is made again")
	assert.Equal(t, 3, cards())
	assert.False(t, localWaits(t, database, "people.reduce"))
}

// answer makes the tag's calls work with a people card.
func (g *tagGenerator) answer(tag string) {
	delete(g.err, tag)
	g.reply[tag] = `{"summary":"s","communication_style":"driver","decision_role":"contributor"}`
}

// People left out on an earlier day are part of the new day's run.
func TestPeople_LocalWaitDoesNotHoldTheNextDay(t *testing.T) {
	gen := &tagGenerator{reply: map[string]string{"people.batch": onePersonLeftOut}, err: map[string]error{"people.reduce": errServerDown}}
	d, database := peopleWaitSetup(t, gen)
	d.phasePeopleCards(asBackground())
	_, err := database.Exec(`UPDATE ai_local_state SET item = '1:U2@1700000000-1700600000', at = '2026-01-01T00:00:00Z'`)
	require.NoError(t, err)

	_, err = database.Exec(`DELETE FROM people_cards`)
	require.NoError(t, err)
	d.phasePeopleCards(asBackground())

	assert.Equal(t, 2, gen.calls["people.batch"])
	rows, err := database.LocalWaiting("people.reduce")
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.NotContains(t, rows[0].Item, "1700000000")
	assert.Equal(t, 2026, rows[0].At.Year())
	assert.Equal(t, time.January, rows[0].At.Month(), "waiting since the first day")
}

// onePersonLeftOut is a batch reply for peopleWaitSetup without 1:U2.
const onePersonLeftOut = `[{"user_id":"1:U1","summary":"s","communication_style":"driver","decision_role":"contributor"},` +
	`{"user_id":"1:U3","summary":"s","communication_style":"driver","decision_role":"contributor"}]`

// The run after the Slack backfill is done, and stamped, only once nobody waits.
func TestPeople_BackfillLocalWaitHoldsTheStamp(t *testing.T) {
	gen := &tagGenerator{reply: map[string]string{"people.batch": onePersonLeftOut}, err: map[string]error{"people.reduce": errServerDown}}
	d, database := peopleWaitSetup(t, gen)
	floor := time.Now().AddDate(0, 0, -30)
	for range maxDailyAIAttempts + 1 {
		require.True(t, digest.ProviderDeferred(d.onSlackBackfillDone(asBackground(), floor)))
	}
	assert.False(t, d.historyBackfillHooksDone())
	assert.Zero(t, d.peopleAttempts)
	assert.Equal(t, 1, gen.calls["people.batch"], "the others are not made again")

	gen.answer("people.reduce")
	require.NoError(t, d.onSlackBackfillDone(asBackground(), floor))
	assert.True(t, d.historyBackfillHooksDone())
	assert.Equal(t, 1, gen.calls["people.batch"])
	assert.False(t, localWaits(t, database, "people.reduce"))
}

func TestPeople_NoCardAndLocalWaitSpendsAnAttempt(t *testing.T) {
	gen := &tagGenerator{err: map[string]error{"people.batch": errors.New("overloaded"), "people.reduce": errServerDown}}
	d, _ := peopleWaitSetup(t, gen)
	for range maxDailyAIAttempts + 3 {
		d.phasePeopleCards(asBackground())
	}
	assert.Equal(t, maxDailyAIAttempts, gen.calls["people.batch"])
	assert.True(t, d.lastPeople.IsZero())
}

// localReduce is a tagGenerator whose people.reduce calls stay on this Mac.
type localReduce struct{ *tagGenerator }

func (localReduce) StaysLocal(ctx context.Context) bool {
	tag, _ := digest.SourceFromContext(ctx)
	return tag == "people.reduce"
}

// backfillHookSetup is peopleWaitSetup with a mention backfill to count.
func backfillHookSetup(t *testing.T, gen *tagGenerator, local bool) (d *Daemon, mentionRuns func() int) {
	t.Helper()
	d, database := peopleWaitSetup(t, gen)
	if local {
		d.SetPeoplePipeline(guide.New(database, d.config, localReduce{gen}, d.logger))
	}
	var logged bytes.Buffer
	d.config.Inbox.Enabled = true
	d.SetInboxPipeline(inbox.New(database, d.config, gen, log.New(&logged, "", 0)))
	return d, func() int { return strings.Count(logged.String(), "inbox: backfill mentions: since=") }
}

// localBadReply leaves every person to a local model that gives no usable card.
func localBadReply() *tagGenerator {
	return &tagGenerator{reply: map[string]string{"people.batch": `[]`, "people.team": `{"summary":"team","tips":[]}`},
		err: map[string]error{"people.reduce": &localonly.ItemError{Kind: localonly.BadReply}}}
}

// The local model may fail the one-time run after the Slack backfill three
// times a day. The mentions are backfilled once meanwhile, and the scheduled
// people run keeps its own attempts.
func TestPeople_BackfillRunHasItsOwnAttempts(t *testing.T) {
	gen := localBadReply()
	d, mentionRuns := backfillHookSetup(t, gen, true)
	floor := time.Now().AddDate(0, 0, -30)
	for range maxDailyAIAttempts {
		require.Error(t, d.onSlackBackfillDone(asBackground(), floor))
	}
	for range 3 {
		require.NoError(t, d.onSlackBackfillDone(asBackground(), floor))
	}
	assert.Equal(t, maxDailyAIAttempts, gen.calls["people.batch"])
	assert.Equal(t, 1, mentionRuns())
	assert.False(t, d.historyBackfillHooksDone(), "still due tomorrow")
	assert.Zero(t, d.peopleAttempts)
	assert.NoFileExists(t, d.peopleAttemptsPath())

	yesterday := time.Now().AddDate(0, 0, -1).Format(time.DateOnly)
	require.NoError(t, saveAttemptMarker(d.backfillLocalFailuresPath(), attemptMarker{date: yesterday, attempts: maxDailyAIAttempts}))
	gen.answer("people.reduce")
	require.NoError(t, d.onSlackBackfillDone(asBackground(), floor))
	assert.True(t, d.historyBackfillHooksDone())
}

// The local model comes back only to fail at the one person who waited. Each run
// spends its own attempts; the scheduled one is not stamped, the one after a
// backfill drops the person at its third and is done.
func TestPeople_WaitingPersonTheModelFailsAt(t *testing.T) {
	gen := &tagGenerator{reply: map[string]string{"people.batch": onePersonLeftOut}, err: map[string]error{"people.reduce": errServerDown}}
	d, _ := backfillHookSetup(t, gen, true)
	floor := time.Now().AddDate(0, 0, -30)
	d.phasePeopleCards(asBackground())
	require.True(t, digest.ProviderDeferred(d.onSlackBackfillDone(asBackground(), floor)))
	gen.err["people.reduce"] = &localonly.ItemError{Kind: localonly.BadReply}
	gen.calls = nil

	for range maxDailyAIAttempts + 2 {
		d.phasePeopleCards(asBackground())
	}
	assert.Equal(t, maxDailyAIAttempts, gen.calls["people.reduce"])
	assert.True(t, d.lastPeople.IsZero())

	for range maxDailyAIAttempts - 1 {
		require.True(t, localonly.IsItemError(d.onSlackBackfillDone(asBackground(), floor)))
	}
	require.NoError(t, d.onSlackBackfillDone(asBackground(), floor))
	assert.Equal(t, 2*maxDailyAIAttempts, gen.calls["people.reduce"])
	assert.Zero(t, gen.calls["people.batch"])
	assert.True(t, d.historyBackfillHooksDone())
}

// Attempts spent before a restart hold back the people run, not the mentions.
func TestPeople_BackfillSpentAttemptsLetTheMentionsRun(t *testing.T) {
	gen := localBadReply()
	d, mentionRuns := backfillHookSetup(t, gen, true)
	floor := time.Now().AddDate(0, 0, -30)
	today := time.Now().Format(time.DateOnly)
	require.NoError(t, saveAttemptMarker(d.backfillLocalFailuresPath(), attemptMarker{date: today, attempts: maxDailyAIAttempts}))
	for range 3 {
		require.NoError(t, d.onSlackBackfillDone(asBackground(), floor))
	}
	assert.Equal(t, 1, mentionRuns())
	assert.Zero(t, gen.calls["people.batch"])

	require.NoError(t, d.onSlackBackfillDone(asBackground(), floor.AddDate(0, 0, -30)))
	assert.Equal(t, 2, mentionRuns(), "an older floor has mentions of its own")
}

// An account added, or one whose user became known, while people wait: its
// mentions are backfilled before the stamp, once.
func TestPeople_BackfillMentionsOfAnAccountAddedWhilePeopleWait(t *testing.T) {
	gen := &tagGenerator{reply: map[string]string{"people.batch": onePersonLeftOut}, err: map[string]error{"people.reduce": errServerDown}}
	d, mentionRuns := backfillHookSetup(t, gen, true)
	floor := time.Now().AddDate(0, 0, -30)
	steps := func() {
		for range 2 {
			require.True(t, digest.ProviderDeferred(d.onSlackBackfillDone(asBackground(), floor)))
		}
	}
	steps()
	require.Equal(t, 1, mentionRuns())

	id, err := d.db.CreateSlackAccount(db.SlackAccount{TeamID: "T2", TeamDomain: "second"})
	require.NoError(t, err)
	steps()
	assert.Equal(t, 1, mentionRuns(), "nothing to look for while its user is not known")
	_, err = d.db.Exec(`UPDATE slack_accounts SET current_user_id = 'U9' WHERE id = ?`, id)
	require.NoError(t, err)
	steps()
	assert.Equal(t, 2, mentionRuns())
	assert.False(t, d.historyBackfillHooksDone())
}

// A failure of the cloud is not limited, whether the switch is on or off:
// every Step retries both hooks and no attempts are counted.
func TestPeople_BackfillCloudFailureIsNotLimited(t *testing.T) {
	for name, tc := range map[string]struct {
		local  bool
		reduce error
	}{
		"switch off": {false, errors.New("overloaded")},
		"switch on":  {true, errServerDown},
	} {
		t.Run(name, func(t *testing.T) {
			gen := &tagGenerator{err: map[string]error{"people.batch": errors.New("overloaded"), "people.reduce": tc.reduce}}
			d, mentionRuns := backfillHookSetup(t, gen, tc.local)
			d.peopleAttemptDate, d.peopleAttempts = time.Now().Format(time.DateOnly), maxDailyAIAttempts
			for range maxDailyAIAttempts + 2 {
				require.Error(t, d.onSlackBackfillDone(asBackground(), time.Now().AddDate(0, 0, -30)))
			}
			assert.Equal(t, maxDailyAIAttempts+2, gen.calls["people.batch"], "the scheduled phase's spent attempts do not count here")
			assert.Equal(t, maxDailyAIAttempts+2, mentionRuns())
			assert.Equal(t, maxDailyAIAttempts, d.peopleAttempts)
			assert.NoFileExists(t, d.backfillLocalFailuresPath())
		})
	}
}

func TestPeople_BackfillRunThatWaitsSpendsNoAttempt(t *testing.T) {
	for name, tc := range deferrals {
		t.Run(name, func(t *testing.T) {
			gen := &tagGenerator{err: map[string]error{"people.batch": tc.wait}}
			d, _ := backfillHookSetup(t, gen, true)
			for range maxDailyAIAttempts + 1 {
				require.Error(t, d.onSlackBackfillDone(asBackground(), time.Now().AddDate(0, 0, -30)))
			}
			assert.Zero(t, d.peopleAttempts)
			assert.Equal(t, maxDailyAIAttempts+1, gen.calls["people.batch"], "due again on the next Step")
			assert.False(t, d.historyBackfillHooksDone())
		})
	}
}

func TestPeople_DeferredBatchStillStopsTheRun(t *testing.T) {
	gen := &tagGenerator{err: map[string]error{"people.batch": errServerDown}}
	d, _ := peopleWaitSetup(t, gen)
	d.phasePeopleCards(asBackground())
	assert.Zero(t, d.peopleAttempts)
	assert.True(t, d.lastPeople.IsZero())
	assert.Zero(t, gen.calls["people.reduce"])
}

func TestBriefing_LocalWaitRecordsNoAttempt(t *testing.T) {
	for name, tc := range map[string]struct {
		err      error
		attempts int
	}{
		"waits":       {errServerDown, 0},
		"no quota":    {errNoQuota, 1}, // as before On This Mac Only
		"ordinary":    {errors.New("boom"), 1},
		"at the item": {&localonly.ItemError{Kind: localonly.BadReply}, 1},
	} {
		t.Run("legacy/"+name, func(t *testing.T) {
			d, database, gen := briefingBackoffTestSetup(t)
			gen.err = tc.err
			d.phaseBriefing(asBackground())
			require.Equal(t, 1, gen.calls)
			assert.Equal(t, tc.attempts, d.briefingAttempts)
			assert.True(t, d.lastBriefing.IsZero())
			assert.Equal(t, errors.Is(tc.err, errServerDown), localWaits(t, database, "briefing.daily"))
		})
		t.Run("built-in/"+name, func(t *testing.T) {
			f := newMBFixture(t, nil)
			f.gen.briefErr = tc.err
			f.d.phaseMorningBrief(asBackground(), mbAt(10, 0))
			assert.Equal(t, tc.attempts, f.d.briefingAttempts)
			assert.True(t, f.d.lastBriefing.IsZero())
		})
	}
}

// The briefing is tried every cycle until the local model is back. Without a
// provider's quota it has the day's attempts, as before On This Mac Only.
func TestMorningBrief_WaitTriesAgain(t *testing.T) {
	for name, tc := range deferrals {
		t.Run(name, func(t *testing.T) {
			f := newMBFixture(t, nil)
			f.gen.briefErr = tc.wait
			for i := range maxDailyAIAttempts + 1 {
				f.d.phaseMorningBrief(asBackground(), mbAt(10, i))
			}
			assert.Equal(t, tc.row, localWaits(t, f.db, "briefing.daily"))
			f.gen.briefErr = nil
			f.d.phaseMorningBrief(asBackground(), mbAt(11, 0))
			assert.Equal(t, !tc.row, f.d.lastBriefing.IsZero())
			assert.Equal(t, !tc.row, f.d.briefingAttemptsExhausted(mbAt(11, 0).Format(time.DateOnly)))
			assert.False(t, localWaits(t, f.db, "briefing.daily"))
		})
	}
}

// A digest run that made no call says nothing about the model.
func TestDigests_RunWithoutACallKeepsTheWaitingRow(t *testing.T) {
	f := newSlotFixture(t, nil)
	require.NoError(t, f.db.MarkLocalWaiting("digest.channel", "", time.Now()))
	gen := &tagGenerator{}
	f.d.SetDigestPipeline(digest.New(f.db, f.cfg, gen, f.d.logger))
	f.d.phaseChannelDigests(asBackground())
	require.Empty(t, gen.calls)
	assert.True(t, localWaits(t, f.db, "digest.channel"))
}

// Nor does one that found another process at the digests.
func TestDigests_RunBehindTheLockKeepsTheWaitingRow(t *testing.T) {
	f := newSlotFixture(t, nil)
	seedDigestMessages(t, f)
	require.NoError(t, f.db.MarkLocalWaiting("digest.channel", "", time.Now()))
	path := filepath.Join(f.cfg.WorkspaceDir(), "digest.lock")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	lock, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	require.NoError(t, err)
	defer lock.Close()
	require.NoError(t, syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB))
	gen := &tagGenerator{}
	f.d.SetDigestPipeline(digest.New(f.db, f.cfg, gen, f.d.logger))
	f.d.phaseChannelDigests(asBackground())
	require.Empty(t, gen.calls)
	assert.True(t, localWaits(t, f.db, "digest.channel"))
}

// Channel digests that wait store nothing and are due again next cycle.
func TestDigests_WaitIsDueAgain(t *testing.T) {
	for name, tc := range deferrals {
		t.Run(name, func(t *testing.T) { testDigestsWait(t, tc.wait, tc.row) })
	}
}

// seedDigestMessages gives a channel enough messages for a digest.
func seedDigestMessages(t *testing.T, f *slotFixture) {
	t.Helper()
	require.NoError(t, f.db.UpsertChannel(db.Channel{ID: "C2", Name: "frontend", Type: "public"}))
	base := time.Now().Add(-time.Hour).Unix()
	for i := range f.cfg.Digest.MinMessages + 1 {
		require.NoError(t, f.db.UpsertMessage(db.Message{ChannelID: "C2", UserID: "U2", Text: "a message",
			TS: fmt.Sprintf("%d.000100", base+int64(i))}))
	}
}

func testDigestsWait(t *testing.T, wait error, row bool) {
	f := newSlotFixture(t, nil)
	seedDigestMessages(t, f)
	gen := &tagGenerator{err: map[string]error{"digest.channel": wait}}
	f.d.SetDigestPipeline(digest.New(f.db, f.cfg, gen, f.d.logger))
	before := countRows(t, f.db, `SELECT COUNT(*) FROM digests`)
	f.d.phaseChannelDigests(asBackground())
	f.d.phaseChannelDigests(asBackground())
	assert.Equal(t, 2, gen.calls["digest.channel"])
	assert.Equal(t, before, countRows(t, f.db, `SELECT COUNT(*) FROM digests`))
	assert.Equal(t, row, localWaits(t, f.db, "digest.channel"))

	gen.err, gen.reply = nil, map[string]string{"digest.channel": `{"summary":"s","topics":[]}`}
	f.d.phaseChannelDigests(asBackground())
	assert.Equal(t, before+1, countRows(t, f.db, `SELECT COUNT(*) FROM digests`))
	assert.False(t, localWaits(t, f.db, "digest.channel"))
}

// Ideas that wait leave the throttle alone, in the legacy phase and in the
// Idea finder's slot, so the next cycle tries again.
func TestIdeas_LocalWaitDoesNotStampTheThrottle(t *testing.T) {
	for _, builtinOn := range []bool{false, true} {
		for name, tc := range map[string]struct {
			err     error
			stamped bool
		}{
			"waits":    {errServerDown, false},
			"no quota": {errNoQuota, false},
			"ordinary": {errors.New("boom"), true},
		} {
			t.Run(fmt.Sprintf("builtin=%v/%s", builtinOn, name), func(t *testing.T) {
				f := newSlotFixture(t, nil)
				ts := fmt.Sprintf("%d.000100", time.Now().Add(-90*time.Minute).Unix())
				require.NoError(t, f.db.UpsertMessage(db.Message{ChannelID: "C1", TS: ts, UserID: "U2", Text: "an idea"}))
				_, err := f.db.Exec(`UPDATE digest_topics SET ideas = ?`, `[{"text":"an idea","author":"@bob","message_ts":"`+ts+`"}]`)
				require.NoError(t, err)
				gen := &tagGenerator{err: map[string]error{"ideas.consolidate": tc.err}}
				f.d.SetIdeasPipeline(ideas.New(f.db, f.cfg, gen, f.d.logger))
				wireTestBuiltins(t, f.d, f.db, f.cfg, automations.RealClock{}) // its primitives hold the pipeline
				f.d.builtinActive[ideaFinderID] = builtinOn

				f.d.phaseIdeaFinder(asBackground())

				require.Equal(t, 1, gen.calls["ideas.consolidate"])
				assert.Equal(t, tc.stamped, !f.d.lastIdeas.IsZero())
				assert.Equal(t, errors.Is(tc.err, errServerDown), localWaits(t, f.db, "ideas.consolidate"))
				if !tc.stamped {
					gen.err, gen.reply = nil, map[string]string{"ideas.consolidate": `{"items":[]}`}
					f.d.phaseIdeaFinder(asBackground())
					assert.Equal(t, 2, gen.calls["ideas.consolidate"], "tried again next cycle")
					assert.False(t, f.d.lastIdeas.IsZero(), "and done")
				}
			})
		}
	}
}

// The Reactions built-in's run fails with the reason, the command is free
// again, and the tag waits although the poll is owner-started.
func TestReactions_LocalWaitThroughTheRecipe(t *testing.T) {
	f := newReactionsFixture(t)
	f.gen.set("", errServerDown)
	f.lister.set(ownerReaction("111.1", "white_check_mark"))
	f.poll()
	assert.Empty(t, f.ledger(t))
	require.Len(t, f.runs(t), 1)
	assert.Equal(t, "line 13: PrimitiveFailed: Local server isn't running", f.runs(t)[0].Error)
	assert.True(t, localWaits(t, f.db, "reactioncmd.command"))

	f.gen.set(`{"text":"Handle the deploy","reason":"owner flagged it"}`, nil)
	f.poll()
	assert.Equal(t, []string{"dispatched"}, f.ledger(t))
	assert.False(t, localWaits(t, f.db, "reactioncmd.command"))
}

// Tracks that wait are due again next cycle, on both paths: the watermark is
// the last run that ended done.
func TestTracks_WaitIsDueAgain(t *testing.T) {
	for _, builtinOn := range []bool{false, true} {
		for name, tc := range deferrals {
			t.Run(fmt.Sprintf("builtin=%v/%s", builtinOn, name), func(t *testing.T) {
				f := newSlotFixture(t, nil)
				f.d.builtinActive[trackMyThreadsID] = builtinOn
				f.gen.err = tc.wait
				cycle := func() { f.d.phaseTrackMyThreads(asBackground(), time.Now(), true) }
				cycle()
				cycle()
				assert.Equal(t, 2, f.gen.callsWith("=== CHANNEL DIGESTS ==="))
				assert.Equal(t, tc.row, localWaits(t, f.db, "tracks.extract_batch"))
				f.gen.err = nil
				cycle()
				assert.Equal(t, 1, countRows(t, f.db, `SELECT COUNT(*) FROM tracks`))
				assert.False(t, localWaits(t, f.db, "tracks.extract_batch"))
			})
		}
	}
}

// With the real router: both cloud providers run out of quota, the cycles
// before the reset make no call, and the first one after it does the work. The
// phase's own ctx has no deadline, which the router needs to try a provider
// again (it sets its own).
// A refused run gets a failed row without the window and usage of the run that
// is still ending.
func TestTracks_RefusedRunHasNoStatsOfTheOther(t *testing.T) {
	f := newSlotFixture(t, nil)
	f.d.tracksPipe.LastFrom, f.d.tracksPipe.LastTo = 1000, 2000
	_, _, err := f.d.runTracksTracked(func() (int, int, error) { return 0, 0, tracks.ErrStillRunning })
	require.ErrorIs(t, err, tracks.ErrStillRunning)
	runs, err := f.db.GetPipelineRuns(1)
	require.NoError(t, err)
	require.Len(t, runs, 1)
	assert.Equal(t, "error", runs[0].Status)
	assert.Nil(t, runs[0].PeriodFrom)
	assert.Nil(t, runs[0].PeriodTo)
}

func TestTracks_QuotaWaitEndsAtTheReset(t *testing.T) {
	f := newSlotFixture(t, func(cfg *config.Config) {
		cfg.AI.Provider = "claude"
		cfg.AI.Fallback = config.AIFallbackConfig{Enabled: true, Provider: "codex"}
	})
	now := time.Now()
	clock := func() time.Time { return now }
	router := &providerrouting.Router{Health: providerhealth.New(t.TempDir(), clock), Now: clock,
		Allowed: func(string) error { return nil }}
	leaf := &quotaGenerator{inner: f.gen, out: true, reset: now.Add(time.Hour)}
	gen := providerrouting.WrapGenerator(f.cfg, leaf, func(p string) digest.Generator { return leaf.as(p) },
		providerrouting.GeneratorOptions{Router: router})
	f.d.SetTracksPipeline(tracks.New(f.db, f.cfg, gen, f.d.logger))
	f.d.builtinActive[trackMyThreadsID] = false
	cycle := func() { f.d.phaseTrackMyThreads(asBackground(), time.Now(), true) }

	cycle()
	require.Equal(t, 2, leaf.calls, "each provider said once that its quota is gone")
	cycle()
	assert.Equal(t, 2, leaf.calls, "before the reset nothing is called")
	assert.Zero(t, countRows(t, f.db, `SELECT COUNT(*) FROM track_retry_digests`))
	assert.False(t, localWaits(t, f.db, "tracks.extract_batch"))

	leaf.out, now = false, now.Add(time.Hour+time.Minute)
	cycle()
	assert.Equal(t, 3, leaf.calls)
	assert.Equal(t, 1, countRows(t, f.db, `SELECT COUNT(*) FROM tracks`))
}

// quotaGenerator is a cloud provider: out of quota until out is unset.
type quotaGenerator struct {
	inner digest.Generator
	out   bool
	reset time.Time
	calls int
}

type quotaLeaf struct {
	*quotaGenerator
	provider string
}

func (g *quotaGenerator) as(provider string) digest.Generator { return quotaLeaf{g, provider} }

func (g *quotaGenerator) Generate(ctx context.Context, system, user, session string) (string, *digest.Usage, string, error) {
	return g.inner.Generate(ctx, system, user, session)
}

func (l quotaLeaf) Generate(ctx context.Context, system, user, session string) (string, *digest.Usage, string, error) {
	l.calls++
	if l.out {
		return "", nil, "", &providers.Failure{Provider: l.provider, Category: providers.Quota, ResetAt: l.reset}
	}
	return l.inner.Generate(ctx, system, user, session)
}
