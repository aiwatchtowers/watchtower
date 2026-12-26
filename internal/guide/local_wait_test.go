package guide

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aiconsent"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/localonly"
	"watchtower/internal/providerrouting"
)

// splitGenerator answers people.batch and people.reduce apart, as the cloud
// and the local model do.
type splitGenerator struct {
	batchReply       string
	batchErr         error
	reduceErr        error
	reduceErrs       []error // of the next calls, one each, before reduceErr
	batches, reduces int
}

func (g *splitGenerator) Generate(ctx context.Context, _, _, _ string) (string, *digest.Usage, string, error) {
	src, _ := digest.SourceFromContext(ctx)
	switch src {
	case "people.batch":
		g.batches++
		return g.batchReply, nil, "", g.batchErr
	case "people.reduce":
		g.reduces++
		if len(g.reduceErrs) > 0 {
			g.reduceErr, g.reduceErrs = g.reduceErrs[0], g.reduceErrs[1:]
		}
		if g.reduceErr != nil {
			return "", nil, "", g.reduceErr
		}
		return `{"summary":"made one by one","communication_style":"driver"}`, nil, "", nil
	}
	return `{"summary":"team","tips":[]}`, nil, "", nil
}

// seedFullDataUsers seeds three people with enough messages for a full card,
// who go through one people.batch call.
func seedFullDataUsers(t *testing.T, database *db.DB) (from, to float64) {
	t.Helper()
	from, to = seedLowDataUsers(t, database)
	seedUser(t, database, "1:U3", "carol")
	for u, id := range []string{"1:U1", "1:U2", "1:U3"} {
		for i := range MinSituationMessages + 2 {
			ts := from + 2*86400 + float64(u*3600+i*60)
			seedPartnerMessage(t, database, "C1", fmt.Sprintf("%.6f", ts), id, fmt.Sprintf("more %d", i))
		}
	}
	return from, to
}

func hasCard(t *testing.T, database *db.DB, userID string) bool {
	t.Helper()
	card, err := database.GetLatestPeopleCard(userID)
	require.NoError(t, err)
	return card != nil
}

func TestPeople_LocalWaitSkipsOnlyThatPerson(t *testing.T) {
	database := testDB(t)
	from, to := seedFullDataUsers(t, database)
	gen := &splitGenerator{batchReply: batchCardJSON("1:U1", "1:U3"),
		reduceErr: &localonly.Waiting{Reason: localonly.ServerDown}}
	var buf bytes.Buffer
	p := New(database, testConfig(), gen, log.New(&buf, "", 0))

	n, err := p.RunForWindow(aiconsent.WithAdmitted(context.Background(), "phase:people"), from, to)

	require.True(t, digest.ProviderDeferred(err), "the run is not done while someone waits: %v", err)
	assert.Equal(t, 2, n)
	assert.True(t, hasCard(t, database, "1:U1"))
	assert.False(t, hasCard(t, database, "1:U2"), "not even an insufficient-data card")
	assert.True(t, hasCard(t, database, "1:U3"))
	assert.Equal(t, 1, strings.Count(buf.String(), "1 user(s) wait for the local model; no card"))
	assert.Equal(t, []string{fmt.Sprintf("1:U2@%d-%d", int64(from), int64(to))}, waitingItems(t, database))
}

func waitingItems(t *testing.T, database *db.DB) []string {
	t.Helper()
	rows, err := database.LocalWaiting("people.reduce")
	require.NoError(t, err)
	var items []string
	for _, r := range rows {
		items = append(items, r.Item)
	}
	return items
}

// waitedRun is a pipeline whose run after a backfill left out 1:U2 and 1:U3.
func waitedRun(t *testing.T) (*Pipeline, *splitGenerator, *db.DB, func() (int, error)) {
	t.Helper()
	database := testDB(t)
	from, to := seedFullDataUsers(t, database)
	gen := &splitGenerator{batchReply: batchCardJSON("1:U1"), reduceErr: &localonly.Waiting{Reason: localonly.ServerDown}}
	p := New(database, testConfig(), gen, testLogger())
	run := func() (int, error) {
		to++ // the window ends now, so each run asks for another one
		return p.RunBackfill(aiconsent.WithAdmitted(context.Background(), "phase:people"), from, to, false)
	}
	n, err := run()
	require.True(t, digest.ProviderDeferred(err), "err = %v", err)
	require.Equal(t, 1, n)
	require.Len(t, waitingItems(t, database), 2)
	require.Equal(t, 1, gen.reduces, "after the first wait the others are not asked for")
	return p, gen, database, run
}

// The next runs are only for the people who wait, in the window they were left
// out of.
func TestPeople_WaitingPeopleAloneAreTriedAgain(t *testing.T) {
	_, gen, database, run := waitedRun(t)

	_, err := run()
	require.True(t, digest.ProviderDeferred(err), "err = %v", err)
	assert.Len(t, waitingItems(t, database), 2)

	gen.reduceErr = nil
	n, err := run()
	require.NoError(t, err)
	assert.Equal(t, 2, n)
	assert.Equal(t, 1, gen.batches, "nobody else is made again")
	assert.Empty(t, waitingItems(t, database))
	first, err := database.GetLatestPeopleCard("1:U1")
	require.NoError(t, err)
	for _, id := range []string{"1:U2", "1:U3"} {
		card, err := database.GetLatestPeopleCard(id)
		require.NoError(t, err)
		require.NotNil(t, card)
		assert.Equal(t, first.PeriodTo, card.PeriodTo)
	}
}

// The rows name why the last run left them, both the run that wrote them and
// the next ones, which are for these people alone.
func TestPeople_WaitingPeopleKeepTheLastReason(t *testing.T) {
	_, gen, database, run := waitedRun(t)
	reason := func() string {
		waiting, err := database.LocalWaitingByTag()
		require.NoError(t, err)
		return waiting["people.reduce"].Reason
	}
	assert.Equal(t, "server_down", reason())

	gen.reduceErr = &localonly.Waiting{Reason: localonly.ModelNotLoaded}
	_, err := run()
	require.True(t, digest.ProviderDeferred(err), "err = %v", err)
	assert.Equal(t, "model_not_loaded", reason())

	gen.reduceErr = &localonly.ItemError{Kind: localonly.BadReply}
	_, err = run()
	require.Error(t, err)
	require.NotEmpty(t, waitingItems(t, database), "with no card made they stay due")
	assert.Empty(t, reason(), "the model was loaded")
}

func cardsOf(t *testing.T, database *db.DB, userID string) (n int) {
	t.Helper()
	require.NoError(t, database.QueryRow(`SELECT COUNT(*) FROM people_cards WHERE user_id = ?`, userID).Scan(&n))
	return n
}

// An older floor is another window: it is run for everyone, whoever waits.
func TestPeople_BackfillWithAnOlderFloorIsRunInFull(t *testing.T) {
	p, gen, database, _ := waitedRun(t)
	people, err := p.waitingPeople(true)
	require.NoError(t, err)
	from, to := people[0].from-30*86400, people[0].to+1

	n, err := p.RunBackfill(aiconsent.WithAdmitted(context.Background(), "phase:people"), from, to, false)

	require.True(t, digest.ProviderDeferred(err), "err = %v", err)
	assert.Equal(t, 1, n)
	assert.Equal(t, 2, gen.batches)
	window := fmt.Sprintf("@backfill:%d-%d", int64(from), int64(to))
	assert.ElementsMatch(t, []string{"1:U2" + window, "1:U3" + window}, waitingItems(t, database))
}

// A second account was filled from the same floor while people waited: once
// nobody waits, its people get their cards, and nobody is made or asked for
// twice, also when that pass has to be repeated.
func TestPeople_BackfillPassForPeopleAddedWhileOthersWaited(t *testing.T) {
	p, gen, database, run := waitedRun(t)
	people, err := p.waitingPeople(true)
	require.NoError(t, err)
	seedUser(t, database, "1:U4", "dave")
	for i := range MinSituationMessages + 2 {
		seedPartnerMessage(t, database, "C1", fmt.Sprintf("%.6f", people[0].from+4*86400+float64(i*60)), "1:U4", fmt.Sprintf("more %d", i))
	}
	_, err = run()
	require.True(t, digest.ProviderDeferred(err), "err = %v", err)
	require.Equal(t, 1, gen.batches, "not while someone waits")

	bad := &localonly.ItemError{Kind: localonly.BadReply}
	gen.reduceErrs = []error{nil, bad} // 1:U3 is dropped
	gen.batchErr = &providerrouting.Deferred{Provider: "claude"}
	n, err := run()
	require.True(t, digest.ProviderDeferred(err), "err = %v", err)
	assert.Equal(t, 1, n)
	assert.False(t, hasCard(t, database, "1:U4"))
	reduces := gen.reduces

	gen.batchErr, gen.batchReply = nil, batchCardJSON("1:U4")
	n, err = run()
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	assert.Equal(t, reduces, gen.reduces, "the dropped person is not asked for again")
	for id, cards := range map[string]int{"1:U1": 1, "1:U2": 1, "1:U3": 0, "1:U4": 1} {
		assert.Equal(t, cards, cardsOf(t, database, id), id)
	}
}

// routedSplitGenerator has the Claude/Codex reserve on, so the scheduled run
// keeps its window open until it is acknowledged.
type routedSplitGenerator struct{ splitGenerator }

func (g *routedSplitGenerator) RoutingPreflight(context.Context) error { return nil }

// Only the waiting people are left of the window: it does not stay open to be
// run in place of the next day's.
func TestPeople_WaitClosesTheScheduledWindow(t *testing.T) {
	database := testDB(t)
	seedFullDataUsers(t, database)
	cfg := testConfig()
	t.Setenv("HOME", t.TempDir())
	require.NoError(t, os.MkdirAll(cfg.WorkspaceDir(), 0o700))
	gen := &routedSplitGenerator{splitGenerator{batchReply: batchCardJSON("1:U1", "1:U3"),
		reduceErr: &localonly.Waiting{Reason: localonly.ServerDown}}}
	p := New(database, cfg, gen, testLogger())
	p.DeferredSchedule, p.FirstRun = true, true
	ctx := aiconsent.WithAdmitted(context.Background(), "phase:people")

	_, err := p.Run(ctx)
	require.True(t, digest.ProviderDeferred(err), "err = %v", err)
	assert.NoFileExists(t, p.windowPath())
	waiting, err := p.HasWaiting()
	require.NoError(t, err)
	assert.True(t, waiting)

	gen.reduceErr = nil
	n, err := p.Run(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	assert.Equal(t, 1, gen.batches)
}

// A person excluded meanwhile waits no more. When nobody gets a card and
// someone failed, the run fails and they stay due.
func TestPeople_WaitingEndsWithoutACard(t *testing.T) {
	for name, tc := range map[string]struct {
		err   error
		local bool
	}{
		"local model": {&localonly.ItemError{Kind: localonly.BadReply}, true},
		"cloud":       {errors.New("overloaded"), false},
	} {
		t.Run(name, func(t *testing.T) {
			_, gen, database, run := waitedRun(t)
			_, err := database.Exec(`INSERT INTO people_card_exclusions (user_id) VALUES ('1:U2')`)
			require.NoError(t, err)
			gen.reduceErr = tc.err

			n, err := run()

			require.ErrorIs(t, err, tc.err)
			assert.False(t, digest.ProviderDeferred(err))
			assert.Equal(t, tc.local, localonly.IsItemError(err))
			assert.Zero(t, n)
			assert.Equal(t, 2, gen.reduces, "only 1:U3 is asked for")
			require.Len(t, waitingItems(t, database), 1)
			assert.True(t, strings.HasPrefix(waitingItems(t, database)[0], "1:U3@"))
			assert.False(t, hasCard(t, database, "1:U2"))

			gen.reduceErr = nil
			_, err = run()
			require.NoError(t, err)
			assert.True(t, hasCard(t, database, "1:U3"))
		})
	}
}

// The last try of the day after a backfill: whom the local model fails at is
// dropped although nobody got a card, and the rest goes on. Who has to wait is
// kept, and so is everybody when the cloud failed.
func TestPeople_BackfillLastTryDropsTheFailed(t *testing.T) {
	bad := &localonly.ItemError{Kind: localonly.BadReply}
	wait := &localonly.Waiting{Reason: localonly.ServerDown}
	overloaded := errors.New("overloaded")
	for name, tc := range map[string]struct {
		reduce  []error
		waiting int
		want    error
	}{
		"all fail":       {[]error{bad, bad}, 0, nil},
		"one waits":      {[]error{bad, wait}, 1, wait},
		"cloud failure":  {[]error{overloaded, overloaded}, 2, overloaded},
		"all still wait": {[]error{wait}, 2, wait},
	} {
		t.Run(name, func(t *testing.T) {
			p, gen, database, _ := waitedRun(t)
			people, err := p.waitingPeople(true)
			require.NoError(t, err)
			var buf bytes.Buffer
			p.logger = log.New(&buf, "", 0)
			gen.reduceErrs = tc.reduce

			_, err = p.RunBackfill(aiconsent.WithAdmitted(context.Background(), "phase:people"), people[0].from, people[0].to+1, true)

			if tc.want == nil {
				require.NoError(t, err)
				assert.Contains(t, buf.String(), "people: the calls for 2 user(s) failed; no card")
			} else {
				require.ErrorIs(t, err, tc.want)
				assert.Equal(t, localonly.AsWait(tc.want) != nil, digest.ProviderDeferred(err))
			}
			assert.Len(t, waitingItems(t, database), tc.waiting)
			assert.Equal(t, 1, gen.batches, "nobody is made again")
		})
	}
}

// The pass for people added meanwhile has a last try of its own.
func TestPeople_BackfillPassGivesUpAtItsLastTry(t *testing.T) {
	p, gen, database, _ := waitedRun(t)
	people, err := p.waitingPeople(true)
	require.NoError(t, err)
	seedUser(t, database, "1:U4", "dave")
	for i := range MinSituationMessages + 2 {
		seedPartnerMessage(t, database, "C1", fmt.Sprintf("%.6f", people[0].from+4*86400+float64(i*60)), "1:U4", fmt.Sprintf("more %d", i))
	}
	run := func(lastTry bool) error {
		_, err := p.RunBackfill(aiconsent.WithAdmitted(context.Background(), "phase:people"), people[0].from, people[0].to+1, lastTry)
		return err
	}
	bad := &localonly.ItemError{Kind: localonly.BadReply}
	gen.batchReply, gen.reduceErrs = `[]`, []error{bad, bad, bad}

	require.ErrorIs(t, run(true), bad, "the first try at 1:U4 is not the last")
	require.ErrorIs(t, run(false), bad)
	require.NoError(t, run(true))
	assert.Equal(t, 3, gen.batches-1)
	assert.False(t, hasCard(t, database, "1:U4"))
}

// Whoever got a card meanwhile, from `people generate`, is not made again. A
// fallback card does not count.
func TestPeople_WaitingPersonWithACardIsNotMadeAgain(t *testing.T) {
	p, gen, database, run := waitedRun(t)
	people, err := p.waitingPeople(true)
	require.NoError(t, err)
	for id, status := range map[string]string{"1:U2": "active", "1:U3": "insufficient_data"} {
		_, err = database.UpsertPeopleCard(db.PeopleCard{UserID: id, PeriodFrom: people[0].from,
			PeriodTo: people[0].to, Summary: "made meanwhile", Status: status})
		require.NoError(t, err)
	}
	gen.reduceErr = nil

	n, err := run()

	require.NoError(t, err)
	assert.Equal(t, 1, n)
	assert.Equal(t, 2, gen.reduces, "one call before, one for 1:U3")
	assert.Empty(t, waitingItems(t, database))
	card, err := database.GetLatestPeopleCard("1:U2")
	require.NoError(t, err)
	assert.Equal(t, "made meanwhile", card.Summary)
}

// A card for one of them: the one the model failed at is dropped, as in a run
// for everyone, also when a third has to go on waiting.
func TestPeople_WaitingFailureBesideACardIsDropped(t *testing.T) {
	bad := &localonly.ItemError{Kind: localonly.BadReply}
	wait := &localonly.Waiting{Reason: localonly.ServerDown}
	for name, tc := range map[string]struct {
		reduce  []error // of the second run
		waiting int
	}{
		"the last fails":        {[]error{nil, bad}, 0},
		"the first fails":       {[]error{bad, nil}, 0},
		"then the server stops": {[]error{nil, bad, wait}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			p, gen, database, _ := waitedRun(t)
			people, err := p.waitingPeople(true)
			require.NoError(t, err)
			if len(tc.reduce) == 3 {
				people = append([]waitingPerson{{userID: "1:U1", from: people[0].from, to: people[0].to}}, people...)
				_, err = database.Exec(`DELETE FROM people_cards`)
				require.NoError(t, err)
			}
			var buf bytes.Buffer
			p.logger = log.New(&buf, "", 0)
			gen.reduceErrs = tc.reduce

			n, err := p.runWaiting(context.Background(), people)

			assert.Equal(t, tc.waiting == 1, digest.ProviderDeferred(err), "err = %v", err)
			assert.Equal(t, 1, n)
			assert.Len(t, waitingItems(t, database), tc.waiting)
			assert.Contains(t, buf.String(), "people: the calls for 1 user(s) failed; no card")
		})
	}
}

// A failure followed by a wait is not a pure wait: it spends an attempt, or
// the person would be asked for on every cycle.
func TestPeople_WaitingFailureBeforeAWaitIsAFailure(t *testing.T) {
	_, gen, database, run := waitedRun(t)
	gen.reduceErrs = []error{&localonly.ItemError{Kind: localonly.BadReply}, &localonly.Waiting{Reason: localonly.ServerDown}}
	_, err := run()
	require.Error(t, err)
	assert.False(t, digest.ProviderDeferred(err))
	assert.True(t, localonly.IsItemError(err))
	assert.Len(t, waitingItems(t, database), 2)
}

// The two kinds of runs do not take each other's people, and an owner's run
// keeps none.
func TestPeople_WaitingBelongsToItsKindOfRun(t *testing.T) {
	p, _, database, _ := waitedRun(t)
	backfill, err := p.HasBackfillWaiting()
	require.NoError(t, err)
	assert.True(t, backfill)
	scheduled, err := p.HasWaiting()
	require.NoError(t, err)
	assert.False(t, scheduled)

	require.NoError(t, p.AcknowledgeWindow(context.Background()))
	assert.Len(t, waitingItems(t, database), 2, "the scheduled run's end leaves them")

	p.FirstRun = true // the window ends now, as the seeded digest does
	from, to := p.currentWindow()
	_, err = p.RunForWindow(aiconsent.WithOwnerStarted(context.Background()), from, to)
	require.Error(t, err)
	assert.Len(t, waitingItems(t, database), 2)
}

// No card at all: the run ends with the batch's own error, which is an
// ordinary failure and spends an attempt.
func TestPeople_NoCardAndLocalWaitIsTheBatchError(t *testing.T) {
	wait := &localonly.Waiting{Reason: localonly.ServerDown}
	for name, tc := range map[string]struct {
		gen  splitGenerator
		want string
		wait error // LocalWait: only what the owner can put right
	}{
		"the batch failed":            {splitGenerator{batchErr: errors.New("AI overloaded"), reduceErr: wait}, "AI overloaded", nil},
		"the batch left everyone out": {splitGenerator{batchReply: `[]`, reduceErr: wait}, "people batch omitted a required user", wait},
	} {
		t.Run(name, func(t *testing.T) {
			database := testDB(t)
			from, to := seedFullDataUsers(t, database)
			p := New(database, testConfig(), &tc.gen, testLogger())
			_, err := p.RunForWindow(context.Background(), from, to)
			require.ErrorContains(t, err, tc.want)
			assert.Equal(t, tc.wait, p.LocalWait())
			assert.False(t, digest.ProviderDeferred(err))
			assert.Equal(t, 1, strings.Count(err.Error(), tc.want), "one batch, one error")
			assert.Equal(t, 1, tc.gen.batches)
			assert.False(t, hasCard(t, database, "1:U1"))
		})
	}
}

// A run that ended with another error says that error, not who waits.
func TestPeople_LocalWaitDoesNotHideAnotherError(t *testing.T) {
	database := testDB(t)
	from, to := seedFullDataUsers(t, database)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	gen := &splitGenerator{batchReply: batchCardJSON("1:U1", "1:U3"), reduceErr: &localonly.Waiting{Reason: localonly.ServerDown}}
	p := New(database, testConfig(), gen, testLogger())
	p.OnProgress = func(_, _ int, status string) {
		if strings.Contains(status, localonly.ServerDown.Text()) {
			cancel()
		}
	}
	_, err := p.RunForWindow(ctx, from, to)
	require.ErrorIs(t, err, context.Canceled)
	assert.NoError(t, p.LocalWait())
}

func TestPeople_DeferredBatchStillStopsTheRun(t *testing.T) {
	for name, wait := range map[string]error{
		"settings unread": &localonly.Waiting{Reason: localonly.SettingsUnread},
		"provider quota":  &providerrouting.Deferred{Provider: "claude"},
	} {
		t.Run(name, func(t *testing.T) {
			database := testDB(t)
			from, to := seedFullDataUsers(t, database)
			gen := &splitGenerator{batchErr: wait}
			p := New(database, testConfig(), gen, testLogger())
			_, err := p.RunForWindow(context.Background(), from, to)
			require.True(t, digest.ProviderDeferred(err), "err = %v", err)
			assert.Equal(t, OutcomeDeferred, p.LastOutcome())
			assert.Zero(t, gen.reduces)

			gen.batchErr, gen.batchReply = nil, batchCardJSON("1:U1", "1:U2", "1:U3")
			_, err = p.RunForWindow(context.Background(), from, to)
			require.NoError(t, err)
			assert.True(t, hasCard(t, database, "1:U1"))
		})
	}
}

// An ordinary failure of the fallback counts as it did. The local model's can be
// told from the cloud's.
func TestPeople_OrdinaryReduceErrorIsAFailure(t *testing.T) {
	for name, reduceErr := range map[string]error{
		"cloud":         errors.New("boom"),
		"at the person": &localonly.ItemError{Kind: localonly.BadReply},
	} {
		want := "no people card produced by AI: all 3 user(s) fell back"
		local := localonly.IsItemError(reduceErr)
		if local {
			want += ": " + reduceErr.Error()
		}
		t.Run(name, func(t *testing.T) {
			database := testDB(t)
			from, to := seedFullDataUsers(t, database)
			gen := &splitGenerator{batchReply: `[]`, reduceErr: reduceErr}
			n, err := New(database, testConfig(), gen, testLogger()).RunForWindow(context.Background(), from, to)
			require.EqualError(t, err, want)
			assert.Equal(t, local, localonly.IsItemError(err))
			assert.Equal(t, 3, n)
		})
	}
}

// A card made after the caller's deadline is stored: a local call may take
// longer than the caller had.
func TestPeople_LateLocalReplyIsStored(t *testing.T) {
	database := testDB(t)
	from, to := seedFullDataUsers(t, database)
	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	gen := &lateGenerator{splitGenerator: splitGenerator{batchReply: batchCardJSON("1:U1", "1:U3")}, end: cancel}
	_, err := New(database, testConfig(), gen, testLogger()).RunForWindow(ctx, from, to)
	require.ErrorIs(t, err, context.Canceled)
	assert.True(t, hasCard(t, database, "1:U2"))
}

// lateGenerator ends the caller's context while the local model answers.
type lateGenerator struct {
	splitGenerator
	end context.CancelFunc
}

func (g *lateGenerator) Generate(ctx context.Context, sys, user, id string) (string, *digest.Usage, string, error) {
	if src, _ := digest.SourceFromContext(ctx); src == "people.reduce" {
		g.end()
	}
	return g.splitGenerator.Generate(ctx, sys, user, id)
}
