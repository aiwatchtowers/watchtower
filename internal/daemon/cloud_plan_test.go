package daemon

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/automations"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/ideas"
)

// Work planned for the cloud whose model came back meanwhile spends no attempt
// of the day, however often it happens: the next cycle plans it anew. People,
// digests, tracks and the Morning brief run through deferrals.
func TestModelBack_SpendsNoAttempt(t *testing.T) {
	t.Run("briefing", func(t *testing.T) {
		d, database, gen := briefingBackoffTestSetup(t)
		gen.err = errModelBack
		for range maxDailyAIAttempts + 1 {
			d.phaseBriefing(asBackground())
		}
		assert.Equal(t, maxDailyAIAttempts+1, gen.calls)
		assert.Zero(t, d.briefingAttempts)
		assert.True(t, localWaits(t, database, "briefing.daily"))
	})
	t.Run("people", func(t *testing.T) {
		gen := &tagGenerator{err: map[string]error{"people.batch": errModelBack, "people.reduce": errModelBack}}
		d, _ := peopleWaitSetup(t, gen)
		for range maxDailyAIAttempts + 1 {
			d.phasePeopleCards(asBackground())
		}
		assert.Equal(t, maxDailyAIAttempts+1, gen.calls["people.batch"])
		assert.Zero(t, d.peopleAttempts)
	})
	// One person's own call: neither the scheduled run nor the one after a
	// history backfill counts it, the latter in its own counter.
	t.Run("one person", func(t *testing.T) {
		gen := &tagGenerator{reply: map[string]string{"people.batch": onePersonLeftOut}, err: map[string]error{"people.reduce": errModelBack}}
		d, _ := backfillHookSetup(t, gen, true)
		for range maxDailyAIAttempts + 1 {
			d.phasePeopleCards(asBackground())
			require.True(t, digest.ProviderDeferred(d.onSlackBackfillDone(asBackground(), time.Now().AddDate(0, 0, -30))))
		}
		assert.Equal(t, 2*(maxDailyAIAttempts+1), gen.calls["people.reduce"])
		assert.Equal(t, 2, gen.calls["people.batch"], "nobody else is made again")
		assert.Zero(t, d.peopleAttempts)
		assert.NoFileExists(t, d.peopleAttemptsPath())
		assert.NoFileExists(t, d.backfillLocalFailuresPath())
		assert.False(t, d.historyBackfillHooksDone(), "still due")
	})
	for _, builtinOn := range []bool{false, true} {
		t.Run(fmt.Sprintf("ideas/builtin=%v", builtinOn), func(t *testing.T) {
			f := newSlotFixture(t, nil)
			ts := fmt.Sprintf("%d.000100", time.Now().Add(-90*time.Minute).Unix())
			require.NoError(t, f.db.UpsertMessage(db.Message{ChannelID: "C1", TS: ts, UserID: "U2", Text: "an idea"}))
			_, err := f.db.Exec(`UPDATE digest_topics SET ideas = ?`, `[{"text":"an idea","author":"@bob","message_ts":"`+ts+`"}]`)
			require.NoError(t, err)
			gen := &tagGenerator{err: map[string]error{"ideas.consolidate": errModelBack}}
			f.d.SetIdeasPipeline(ideas.New(f.db, f.cfg, gen, f.d.logger))
			wireTestBuiltins(t, f.d, f.db, f.cfg, automations.RealClock{}) // its primitives hold the pipeline
			f.d.builtinActive[ideaFinderID] = builtinOn
			for range 4 {
				f.d.phaseIdeaFinder(asBackground())
			}
			assert.Equal(t, 4, gen.calls["ideas.consolidate"], "due again each cycle")
			assert.True(t, f.d.lastIdeas.IsZero(), "the throttle is not stamped")
			failing, err := f.db.LocalFailing("ideas.consolidate")
			require.NoError(t, err)
			assert.Empty(t, failing)
		})
	}
}
