package ideas

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/localonly"
)

type unitRig struct {
	t   *testing.T
	d   *db.DB
	gen *limitGen
	p   *Pipeline
	ids map[string]int64 // name → stream digest id
	log bytes.Buffer
}

// newUnitRig stores one stream digest with one idea per name.
func newUnitRig(t *testing.T, names ...string) *unitRig {
	t.Helper()
	r := &unitRig{t: t, d: newTestDB(t), gen: &limitGen{bad: map[string]error{}}, ids: map[string]int64{}}
	seedWorkspace(t, r.d)
	for _, name := range names {
		r.ids[name] = seedStreamDigestIdeas(t, r.d, "gmail", 1, []streamTopic{{Title: "topic", Summary: "s",
			Ideas: []streamCandidate{{Text: "text " + name, Author: "Ann", Ref: "gmail:1:thr-" + name}}}})
	}
	r.p = New(r.d, testCfg(), r.gen, log.New(&r.log, "", 0))
	return r
}

func (r *unitRig) run() (int, error) {
	proposed, _, err := r.p.runConsolidate(context.Background())
	return proposed, err
}

func (r *unitRig) floor() int64 {
	r.t.Helper()
	_, stream, _, err := r.d.GetIdeasFloors()
	require.NoError(r.t, err)
	return stream
}

func (r *unitRig) rows() []string { return localRows(r.t, r.d, "ideas.consolidate") }

func (r *unitRig) titles() []string {
	r.t.Helper()
	ideas, err := r.d.ListIdeas(db.IdeaFilter{})
	require.NoError(r.t, err)
	var out []string
	for _, idea := range ideas {
		out = append(out, idea.Title)
	}
	slices.Sort(out)
	return out
}

func TestIdeas01_LocalUnitSkippedAfterThree(t *testing.T) {
	r := newUnitRig(t, "a", "b", "poison", "d")
	r.gen.bad["poison"] = badReply()
	item := fmt.Sprintf("stream digest %d", r.ids["poison"])

	proposed, err := r.run()
	require.ErrorIs(t, err, digest.ErrLocalRetry)
	assert.Equal(t, 2, proposed, "the half that worked is reported")
	assert.Equal(t, []string{"a b poison d", "a b", "poison d", "poison"}, r.gen.took())
	assert.Equal(t, []string{"failing " + item + " 1"}, r.rows())
	assert.Equal(t, r.ids["b"], r.floor())

	_, err = r.run()
	require.Error(t, err)
	assert.Equal(t, []string{"poison"}, r.gen.took(), "a unit that failed goes alone")
	assert.Equal(t, r.ids["b"], r.floor())

	proposed, err = r.run()
	require.NoError(t, err)
	assert.Equal(t, 1, proposed)
	assert.Equal(t, []string{"poison", "d"}, r.gen.took(), "the rest follows in the same run")
	assert.Equal(t, []string{"skipped " + item + " 3"}, r.rows())
	assert.Equal(t, r.ids["d"], r.floor())
	assert.Equal(t, []string{"a", "b", "d"}, r.titles())
	assert.Contains(t, r.log.String(), item+": the local model failed 3 times")
	assert.NotContains(t, r.log.String(), "text poison")
}

// The whole input is done in one run, each half committed by itself.
func TestIdeas01_LocalHalvesOfUnitsCommitInOneRun(t *testing.T) {
	r := newUnitRig(t, "a", "b", "c", "d")
	r.gen.on = func(call int) error {
		switch call {
		case 1:
			return tooLong()
		case 3:
			assert.Equal(t, r.ids["b"], r.floor())
		}
		return nil
	}
	proposed, err := r.run()
	require.NoError(t, err)
	assert.Equal(t, 4, proposed)
	assert.Equal(t, []string{"a b c d", "a b", "c d"}, r.gen.took())
	assert.Equal(t, r.ids["d"], r.floor())
	assert.Contains(t, r.gen.users[2], "] a — e", "the second half sees what the first one added")
	assert.Empty(t, r.rows())
}

func TestIdeas01_CloudConsolidateFailureStillKeepsTheFloor(t *testing.T) {
	r := newUnitRig(t, "a", "poison")
	r.gen.cloud = true
	r.gen.bad["poison"] = errors.New("the reply is not JSON")
	for range 5 {
		_, err := r.run()
		require.Error(t, err)
	}
	assert.Equal(t, slices.Repeat([]string{"a poison"}, 5), r.gen.took())
	assert.Empty(t, r.rows())
	assert.Zero(t, r.floor())
}

func TestIdeas01_ConsolidateWaitCountsNothing(t *testing.T) {
	r := newUnitRig(t, "a", "b")
	r.gen.on = func(call int) error {
		if call == 1 {
			return badReply()
		}
		return &localonly.Waiting{Reason: localonly.ServerDown}
	}
	_, err := r.run()
	assert.True(t, digest.ProviderDeferred(err), "%v", err)
	assert.Empty(t, r.rows())
	assert.Zero(t, r.floor())
}

// Counts left over from the local model change no cloud call.
func TestIdeas01_LeftoverUnitCountsCostNoCloudCall(t *testing.T) {
	r := newUnitRig(t, "poison", "b")
	r.gen.bad["poison"] = badReply()
	_, err := r.run()
	require.Error(t, err)
	r.gen.took()

	r.gen.cloud = true
	clear(r.gen.bad)
	_, err = r.run()
	require.NoError(t, err)
	assert.Equal(t, []string{"poison b"}, r.gen.took())
	assert.Empty(t, r.rows(), "the success clears it")
}

func TestIdeas01_SwitchOffDuringTheThirdUnitFailureSkipsNothing(t *testing.T) {
	r := newUnitRig(t, "poison")
	r.gen.bad["poison"] = badReply()
	for call := range 3 {
		r.gen.on = func(int) error {
			r.gen.cloud = call == 2
			return nil
		}
		_, err := r.run()
		require.Error(t, err)
	}
	assert.Equal(t, []string{fmt.Sprintf("failing stream digest %d 2", r.ids["poison"])}, r.rows())
	assert.Zero(t, r.floor())
}

func TestIdeas01_InventedRefsCountForTheLocalModelOnly(t *testing.T) {
	r := newUnitRig(t, "a")
	r.gen.invent = true
	_, err := r.run()
	require.Error(t, err)
	assert.Len(t, r.rows(), 1)
	assert.Zero(t, r.floor())

	cloud := newUnitRig(t, "a")
	cloud.gen.invent, cloud.gen.cloud = true, true
	_, err = cloud.run()
	require.NoError(t, err)
	assert.Equal(t, cloud.ids["a"], cloud.floor())
}

// know stores n proposed ideas, the last one the newest, and returns their ids.
func (r *unitRig) know(n int, title, essence string) []int64 {
	r.t.Helper()
	start := time.Now().Add(-24 * time.Hour)
	var ids []int64
	for i := range n {
		id := seedIdeaRow(r.t, r.d, db.Idea{Kind: "idea", Title: fmt.Sprintf("known-%02d %s", i, title), Essence: essence, Status: "proposed"})
		r.touch(id, start.Add(time.Duration(i)*time.Second))
		ids = append(ids, id)
	}
	return ids
}

func (r *unitRig) touch(id int64, at time.Time) {
	r.t.Helper()
	_, err := r.d.Exec(`UPDATE ideas SET updated_at = ? WHERE id = ?`, at.UTC().Format(time.RFC3339), id)
	require.NoError(r.t, err)
}

func (r *unitRig) lastPrompt() string { return r.gen.users[len(r.gen.users)-1] }

// The registry in the prompt is no fault of the unit: before a single unit
// counts as too long, it is asked again with every entry, but only its title.
func TestIdeas01_LongRegistryIsNoFailureOfTheUnit(t *testing.T) {
	r := newUnitRig(t, "a", "b")
	r.know(16, "", strings.Repeat("x", 500))
	r.gen.fit = 4000
	proposed, err := r.run()
	require.NoError(t, err)
	assert.Equal(t, 2, proposed)
	assert.Empty(t, r.rows())
	assert.Contains(t, r.lastPrompt(), "known-15")
	assert.Contains(t, r.lastPrompt(), "[idea/proposed] known-00", "no entry is left out")
	assert.NotContains(t, r.lastPrompt(), "xxx")
	assert.Contains(t, r.lastPrompt(), titlesOnlyNote)
	assert.NotContains(t, r.gen.users[0], titlesOnlyNote)

	// Once the prompt may leave this Mac, the registry is whole again.
	r.gen.cloud, r.gen.fit = true, 0
	seedStreamDigestIdeas(t, r.d, "gmail", 1, []streamTopic{{Title: "topic", Summary: "s",
		Ideas: []streamCandidate{{Text: "text c", Author: "Ann", Ref: "gmail:1:thr-c"}}}})
	_, err = r.run()
	require.NoError(t, err)
	assert.Contains(t, r.lastPrompt(), "xxx")
}

// A registry that cannot fit even without material is asked for in full once a
// run: 300 entries, and units that fit together beside their titles.
func TestIdeas01_FullRegistryThatCannotFitIsTriedOnce(t *testing.T) {
	r := newUnitRig(t, "a", "b", "slow", "c", "d")
	r.know(300, "", strings.Repeat("x", 220))
	r.gen.fit = 40_000
	// A unit that failed before goes alone, so the run takes three rounds.
	_, _, err := r.d.RecordLocalFailure("ideas.consolidate", fmt.Sprintf("stream digest %d", r.ids["slow"]), time.Now())
	require.NoError(t, err)
	proposed, err := r.run()
	require.NoError(t, err)
	assert.Equal(t, 5, proposed)
	assert.Equal(t, []string{"a b", "a b", "slow", "c d"}, r.gen.took(), "two calls in the first round, one in the next")
	for i, short := range []bool{false, true, true, true} {
		assert.Equal(t, !short, strings.Contains(r.gen.users[i], "xxx"), "call %d", i+1)
	}
	assert.Contains(t, r.lastPrompt(), "[idea/proposed] known-10", "no entry is left out")
}

// One that fits beside less material is asked for in full in the next round.
func TestIdeas01_FullRegistryThatFitsComesBack(t *testing.T) {
	r := newUnitRig(t, "a", "b", "slow")
	ids := r.know(8, "", strings.Repeat("x", 500))
	r.gen.attach = ids[0] // the registry does not grow
	registry, err := r.d.ListIdeasForPrompt()
	require.NoError(t, err)
	r.gen.fit = len(buildConsolidateUserMessage(registrySection(registry), "", "")) + 80
	_, _, err = r.d.RecordLocalFailure("ideas.consolidate", fmt.Sprintf("stream digest %d", r.ids["slow"]), time.Now())
	require.NoError(t, err)
	_, err = r.run()
	require.NoError(t, err)
	assert.Equal(t, []string{"a b", "a b", "slow"}, r.gen.took())
	assert.NotContains(t, r.gen.users[1], "xxx")
	assert.Contains(t, r.gen.users[2], "xxx")
}

// New topics come before each run and have to be halved. The unit that failed
// behind them still gets its attempt in every run, and is passed after three.
func TestIdeas01_FailedUnitBehindHalvedTopicsIsReached(t *testing.T) {
	r := newUnitRig(t, "slow", "z")
	r.gen.most = 1
	r.gen.bad["slow"] = badReply()
	for run := 1; run <= 3; run++ {
		for _, topic := range []int{2 * run, 2*run + 1} {
			seedDigestTopicIdeas(t, r.d, fmt.Sprintf("C%d", topic), "general",
				[]digest.IdeaCandidate{{Text: "x", By: "Ann", MessageTS: fmt.Sprintf("%d.1", topic)}}, nil)
		}
		_, err := r.run()
		calls := r.gen.took()
		assert.Contains(t, calls, "slow", "run %d", run)
		if run < 3 {
			require.ErrorIs(t, err, digest.ErrLocalRetry, "run %d", run)
			continue
		}
		require.NoError(t, err)
		assert.Equal(t, []string{"6 7", "6", "7", "slow", "z"}, calls)
	}
	assert.Equal(t, []string{fmt.Sprintf("skipped stream digest %d 3", r.ids["slow"])}, r.rows())
	assert.Equal(t, r.ids["z"], r.floor())
}

// Units are halved beside the short registry, and entries go only for one unit.
func TestIdeas01_UnitsAreHalvedBeforeEntriesGo(t *testing.T) {
	r := newUnitRig(t, "a", "b")
	ids := r.know(16, strings.Repeat("t", 200), "essence")
	r.gen.attach = ids[15]
	registry, err := r.d.ListIdeasForPrompt()
	require.NoError(t, err)
	r.gen.fit = len(buildConsolidateUserMessage(shortRegistrySection(registry), "", "")) + 80
	_, err = r.run()
	require.NoError(t, err)
	assert.Equal(t, []string{"a b", "a b", "a", "b"}, r.gen.took(), "full, titles, then one by one")
	for _, prompt := range r.gen.users {
		assert.Contains(t, prompt, "known-00")
	}
}

// Only when the titles are too long as well do entries go, the oldest first,
// and never all of them.
func TestIdeas01_ShortRegistryLosesItsOlderHalfLast(t *testing.T) {
	r := newUnitRig(t, "a")
	r.know(16, strings.Repeat("t", 200), "essence")
	r.gen.fit = 1500
	_, err := r.run()
	require.NoError(t, err)
	assert.Len(t, r.gen.users, 4, "full, titles, half of them, a quarter")
	assert.Contains(t, r.lastPrompt(), "known-12")
	assert.NotContains(t, r.lastPrompt(), "known-11")

	r = newUnitRig(t, "a")
	r.know(16, strings.Repeat("t", 200), "essence")
	r.gen.fit = 500
	_, err = r.run()
	require.ErrorIs(t, err, digest.ErrLocalRetry)
	assert.Len(t, r.gen.users, 4)
	assert.Contains(t, r.lastPrompt(), "known-12", "the registry is never empty")
	assert.Len(t, r.rows(), 1)

	r = newUnitRig(t, "a")
	r.know(1, "", "essence")
	r.gen.bad["a"] = tooLong()
	_, err = r.run()
	require.Error(t, err)
	assert.Len(t, r.gen.users, 2, "one entry cannot be halved")
}

// What one unit needed is not done to the next.
func TestIdeas01_EveryUnitStartsWithTheFullRegistry(t *testing.T) {
	r := newUnitRig(t, "long", "b")
	r.know(8, "", "essence")
	r.gen.bad["long"] = tooLong()
	for range 2 {
		_, err := r.run()
		require.Error(t, err)
	}
	_, err := r.run()
	require.NoError(t, err)
	assert.Equal(t, "b", r.gen.seen[len(r.gen.seen)-1])
	assert.Equal(t, 8, strings.Count(r.lastPrompt(), "— essence"))
}

// A sighting of a merged idea lands on the survivor also when the prompt did not
// show the survivor: past the 300 entries of any prompt, in a registry shortened
// for the local model, or merged only while the model was at work.
func TestIdeas03_MergedIdeaLandsOnASurvivorNotShown(t *testing.T) {
	check := func(t *testing.T, r *unitRig, survivor, husk int64) {
		t.Helper()
		_, err := r.run()
		require.NoError(t, err)
		assert.NotContains(t, r.lastPrompt(), "[idea/rejected] The survivor")
		mentions, err := r.d.ListIdeaMentions(survivor)
		require.NoError(t, err)
		assert.Len(t, mentions, 1)
		mentions, err = r.d.ListIdeaMentions(husk)
		require.NoError(t, err)
		assert.Empty(t, mentions)
		idea, err := r.d.GetIdea(survivor)
		require.NoError(t, err)
		assert.True(t, idea.NeedsReview, "IDEA-04: a rejected idea came up again")
	}
	// The survivor is the oldest idea, the merged one the newest.
	seed := func(t *testing.T, known int, title string) (r *unitRig, survivor, husk int64) {
		r = newUnitRig(t, "a")
		survivor = seedIdeaRow(t, r.d, db.Idea{Kind: "idea", Title: "The survivor", Essence: "e", Status: "rejected"})
		r.touch(survivor, time.Now().Add(-48*time.Hour))
		r.know(known, title, "essence")
		husk = seedIdeaRow(t, r.d, db.Idea{Kind: "idea", Title: "Merged away", Essence: "e", Status: "merged",
			MergedIntoID: sql.NullInt64{Int64: survivor, Valid: true}})
		r.gen.attach = husk
		return r, survivor, husk
	}
	t.Run("past the limit, cloud", func(t *testing.T) {
		r, survivor, husk := seed(t, 300, "")
		r.gen.cloud = true
		check(t, r, survivor, husk)
	})
	t.Run("shortened, local", func(t *testing.T) {
		r, survivor, husk := seed(t, 14, strings.Repeat("t", 200))
		r.gen.fit = 2500
		check(t, r, survivor, husk)
	})
	t.Run("merged during the call", func(t *testing.T) {
		r, survivor, husk := seed(t, 300, "")
		_, err := r.d.Exec(`UPDATE ideas SET status = 'proposed', merged_into_id = NULL WHERE id = ?`, husk)
		require.NoError(t, err)
		r.gen.on = func(int) error {
			_, err := r.d.Exec(`UPDATE ideas SET status = 'merged', merged_into_id = ? WHERE id = ?`, survivor, husk)
			return err
		}
		check(t, r, survivor, husk)
	})
}

// An id the prompt did not show can only be made up: nothing is attached to it.
func TestIdeas01_AttachToAnIdeaNotShownIsDropped(t *testing.T) {
	r := newUnitRig(t, "a")
	ids := r.know(16, strings.Repeat("t", 200), "essence")
	r.gen.fit, r.gen.attach = 1500, ids[0]
	_, err := r.run()
	require.NoError(t, err)
	mentions, err := r.d.ListIdeaMentions(ids[0])
	require.NoError(t, err)
	assert.Empty(t, mentions)
	assert.Equal(t, r.ids["a"], r.floor())
}

// What a registry of 300 entries takes of the 72,000 bytes a local prompt has at
// the smallest context: short, it leaves room for the material.
func TestIdeas01_ShortRegistryOf300EntriesFits(t *testing.T) {
	for lang, text := range map[string][2]string{
		"English": {"Move the weekly planning call to Tuesday morning for all teams",
			"The team suggests moving the weekly planning call to Tuesday morning, because Monday is taken by releases and half of the people join late or not at all."},
		"Cyrillic": {"Перенести еженедельное планирование на утро вторника для всех",
			"Команда предлагает перенести еженедельное планирование на утро вторника, потому что понедельник занят релизами и половина людей опаздывает или не приходит."},
	} {
		var registry []db.Idea
		for i := range 300 {
			registry = append(registry, db.Idea{ID: int64(1000 + i), Kind: "decision", Status: "proposed", Title: text[0], Essence: text[1]})
		}
		full, short := len(registrySection(registry)), len(shortRegistrySection(registry))
		t.Logf("%s: 300 entries take %d bytes, short %d", lang, full, short)
		assert.Less(t, short, 72_000*2/3, lang)
	}
}

// The local model takes several inputs in one run; a ref with no message behind
// it is still counted once.
func TestIdeas01_DroppedSlackRefsAreCountedOnce(t *testing.T) {
	r := newUnitRig(t, "a", "b")
	seedDigestTopicIdeas(t, r.d, "C1", "general", []digest.IdeaCandidate{{Text: "x", By: "Ann", MessageTS: "1.1"}}, nil)
	_, err := r.d.Exec(`DELETE FROM messages`)
	require.NoError(t, err)
	r.gen.on = func(call int) error {
		if call == 1 {
			return tooLong()
		}
		return nil
	}
	_, err = r.run()
	require.NoError(t, err)
	dropped, _ := r.p.AccumulatedDrops()
	assert.Equal(t, 1, dropped)
}

func TestIdeas01_UnitTooLongByItselfIsSkipped(t *testing.T) {
	r := newUnitRig(t, "long", "b")
	r.gen.bad["long"] = tooLong()
	for range 2 {
		_, err := r.run()
		require.Error(t, err)
		assert.Zero(t, r.floor())
	}
	_, err := r.run()
	require.NoError(t, err)
	assert.Equal(t, r.ids["b"], r.floor())
	assert.Equal(t, []string{"b"}, r.titles())
}

// slowRun is a run whose model times out at more than most units and that is
// ended during its call number cut, as at the built-in's 15 minutes; 0 never.
func (r *unitRig) slowRun(most, cut int) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	start := len(r.gen.seen)
	r.gen.on = func(call int) error {
		if call-start == cut {
			cancel()
			return ctx.Err()
		}
		if len(strings.Fields(r.gen.seen[call-1])) > most {
			return &localonly.ItemError{Kind: localonly.TimedOut, Sent: true}
		}
		return nil
	}
	_, _, err := r.p.runConsolidate(ctx)
	return err
}

// The run ends in the middle of the half. The next one starts with a half, so
// the floors move, and goes on to the rest of the units.
func TestIdeas01_ConsolidateCutShortStartsSmaller(t *testing.T) {
	r := newUnitRig(t, "a", "b", "c", "d")
	require.ErrorIs(t, r.slowRun(2, 2), context.Canceled)
	assert.Equal(t, []string{"a b c d", "a b"}, r.gen.took())
	assert.Zero(t, r.floor())
	assert.Empty(t, r.titles())
	assert.Empty(t, r.rows(), "a cut is no failure of a unit")

	require.ErrorIs(t, r.slowRun(2, 2), context.Canceled)
	assert.Equal(t, []string{"a b", "c d"}, r.gen.took())
	assert.Equal(t, r.ids["b"], r.floor(), "the half that was done is kept")

	require.NoError(t, r.slowRun(2, 0))
	assert.Equal(t, []string{"c d"}, r.gen.took())
	assert.Equal(t, r.ids["d"], r.floor())
	assert.Equal(t, []string{"a", "b", "c", "d"}, r.titles())

	// A run that came to its end forgets the size.
	for _, name := range []string{"e", "f", "g"} {
		seedStreamDigestIdeas(t, r.d, "gmail", 1, []streamTopic{{Title: "topic", Summary: "s",
			Ideas: []streamCandidate{{Text: "text " + name, Author: "Ann", Ref: "gmail:1:thr-" + name}}}})
	}
	require.NoError(t, r.slowRun(3, 0))
	assert.Equal(t, []string{"e f g"}, r.gen.took())
}

// The size that worked is kept, not the larger one a run tries after it.
func TestIdeas01_ConsolidateCutShortKeepsTheSizeThatWorked(t *testing.T) {
	r := newUnitRig(t, "a", "b", "c", "d", "e", "f", "g", "h")
	require.ErrorIs(t, r.slowRun(2, 4), context.Canceled)
	assert.Equal(t, []string{"a b c d e f g h", "a b c d", "a b", "c d e f"}, r.gen.took())
	require.ErrorIs(t, r.slowRun(2, 2), context.Canceled)
	assert.Equal(t, []string{"c d", "e f g h"}, r.gen.took())
	assert.Equal(t, r.ids["d"], r.floor())
}

// A unit that failed before still goes alone, and the size waits for the rest.
func TestIdeas01_ConsolidateCutShortBehindAFailedUnit(t *testing.T) {
	r := newUnitRig(t, "a", "b", "c", "d")
	require.ErrorIs(t, r.slowRun(2, 2), context.Canceled)
	r.gen.took()
	_, _, err := r.d.RecordLocalFailure("ideas.consolidate", fmt.Sprintf("stream digest %d", r.ids["a"]), time.Now())
	require.NoError(t, err)
	require.NoError(t, r.slowRun(2, 0))
	assert.Equal(t, []string{"a", "b c", "d"}, r.gen.took())
}

// The size is the local model's: a cloud call takes every unit.
func TestIdeas01_ConsolidateCutShortCostsNoCloudCall(t *testing.T) {
	r := newUnitRig(t, "a", "b", "c", "d")
	require.ErrorIs(t, r.slowRun(2, 2), context.Canceled)
	r.gen.took()
	r.gen.cloud = true
	require.NoError(t, r.slowRun(9, 0))
	assert.Equal(t, []string{"a b c d"}, r.gen.took())
}

// A backfill has floors of its own: it neither leaves a size nor uses one.
func TestIdeas01_ConsolidateCutShortIsNotTheBackfills(t *testing.T) {
	r := newUnitRig(t, "a", "b", "c", "d")
	backfill := func(cut int) error {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		start := len(r.gen.seen)
		r.gen.on = func(call int) error {
			switch {
			case cut > 0 && call-start == 1:
				return badReply()
			case cut > 0 && call-start == cut:
				cancel()
				return ctx.Err()
			}
			return nil
		}
		_, _, err := r.p.consolidate(ctx, time.Time{}, time.Time{}, &workspaceFloors{}, "")
		return err
	}
	require.ErrorIs(t, backfill(2), context.Canceled)
	r.gen.took()
	require.ErrorIs(t, r.slowRun(2, 2), context.Canceled)
	assert.Equal(t, []string{"a b c d", "a b"}, r.gen.took(), "the backfill left no size")
	require.NoError(t, backfill(0))
	assert.Equal(t, []string{"a b c d"}, r.gen.took(), "nor does it use one")
	require.NoError(t, r.slowRun(2, 0))
	assert.Equal(t, []string{"a b", "c d"}, r.gen.took(), "and it leaves the run's as it was")
}
