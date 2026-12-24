package daemon

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aiconsent"
	"watchtower/internal/automations"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/guide"
	"watchtower/internal/ideas"
	"watchtower/internal/localonly"
)

var errServerDown = &localonly.Waiting{Reason: localonly.ServerDown}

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

	d.phasePeopleCards(asBackground())
	assert.False(t, d.lastPeople.IsZero(), "the run is stamped")
	assert.Zero(t, d.peopleAttempts)
	d.phasePeopleCards(asBackground())

	assert.Equal(t, 1, gen.calls["people.batch"], "no second cloud call next cycle")
	assert.Equal(t, 1, gen.calls["people.reduce"])
	var cards int
	require.NoError(t, database.QueryRow(`SELECT COUNT(*) FROM people_cards`).Scan(&cards))
	assert.Equal(t, 2, cards)
	assert.False(t, localWaits(t, database, "people.reduce"), "people keep no waiting row")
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

// The briefing is tried every cycle until the model is back.
func TestMorningBrief_LocalWaitTriesAgain(t *testing.T) {
	f := newMBFixture(t, nil)
	f.gen.briefErr = errServerDown
	for i := range maxDailyAIAttempts + 1 {
		f.d.phaseMorningBrief(asBackground(), mbAt(10, i))
	}
	assert.True(t, localWaits(t, f.db, "briefing.daily"))
	f.gen.briefErr = nil
	f.d.phaseMorningBrief(asBackground(), mbAt(11, 0))
	assert.False(t, f.d.lastBriefing.IsZero())
	assert.False(t, localWaits(t, f.db, "briefing.daily"))
}

// Channel digests that wait store nothing and are due again next cycle.
func TestDigests_LocalWaitIsDueAgain(t *testing.T) {
	f := newSlotFixture(t, nil)
	require.NoError(t, f.db.UpsertChannel(db.Channel{ID: "C2", Name: "frontend", Type: "public"}))
	ts := func(i int) string { return fmt.Sprintf("%d.000100", time.Now().Add(-time.Hour).Unix()+int64(i)) }
	for i := range f.cfg.Digest.MinMessages + 1 {
		require.NoError(t, f.db.UpsertMessage(db.Message{ChannelID: "C2", TS: ts(i), UserID: "U2", Text: "a message"}))
	}
	gen := &tagGenerator{err: map[string]error{"digest.channel": errServerDown}}
	f.d.SetDigestPipeline(digest.New(f.db, f.cfg, gen, f.d.logger))
	before := countRows(t, f.db, `SELECT COUNT(*) FROM digests`)
	f.d.phaseChannelDigests(asBackground())
	f.d.phaseChannelDigests(asBackground())
	assert.Equal(t, 2, gen.calls["digest.channel"])
	assert.Equal(t, before, countRows(t, f.db, `SELECT COUNT(*) FROM digests`))
	assert.True(t, localWaits(t, f.db, "digest.channel"))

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
				assert.Equal(t, !tc.stamped, localWaits(t, f.db, "ideas.consolidate"))
				if !tc.stamped {
					f.d.phaseIdeaFinder(asBackground())
					assert.Equal(t, 2, gen.calls["ideas.consolidate"], "tried again next cycle")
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
func TestTracks_LocalWaitIsDueAgain(t *testing.T) {
	for _, builtinOn := range []bool{false, true} {
		t.Run(fmt.Sprintf("builtin=%v", builtinOn), func(t *testing.T) {
			f := newSlotFixture(t, nil)
			f.d.builtinActive[trackMyThreadsID] = builtinOn
			f.gen.err = errServerDown
			cycle := func() { f.d.phaseTrackMyThreads(asBackground(), time.Now(), true) }
			cycle()
			cycle()
			assert.Equal(t, 2, f.gen.callsWith("=== CHANNEL DIGESTS ==="))
			assert.True(t, localWaits(t, f.db, "tracks.extract_batch"))
			f.gen.err = nil
			cycle()
			assert.Equal(t, 1, countRows(t, f.db, `SELECT COUNT(*) FROM tracks`))
			assert.False(t, localWaits(t, f.db, "tracks.extract_batch"))
		})
	}
}
