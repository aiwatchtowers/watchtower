package tracks

import (
	"context"
	"fmt"
	"log"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aiconsent"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/localonly"
)

const poisonTopic = "POISON-TOPIC"

// smallGenerator is a local model that takes maxTopics topics (0: any number)
// and never poisonTopic. It keeps the prompts it answered.
type smallGenerator struct {
	maxTopics int
	response  string
	refused   int
	answered  []string
	waitAfter int // answers before the model goes away, 0 for never
	cloud     bool
	refusal   error // what a refused prompt gets, too long when nil
	onRefusal func()
	cut       func() // ends the run during its second call, nil for never
	calls     int    // of a run with cut
}

func (g *smallGenerator) StaysLocal(context.Context) bool { return !g.cloud }

func (g *smallGenerator) Generate(_ context.Context, sys, user, _ string) (string, *digest.Usage, string, error) {
	prompt := sys + user
	if g.calls++; g.cut != nil && g.calls == 2 {
		g.cut()
		return "", nil, "", context.Canceled
	}
	if g.waitAfter > 0 && len(g.answered) == g.waitAfter {
		return "", nil, "", &localonly.Waiting{Reason: localonly.ServerDown}
	}
	topics := strings.Count(prompt, "\nTopic: ")
	if g.maxTopics > 0 && topics > g.maxTopics || strings.Contains(prompt, poisonTopic) {
		g.refused++
		if g.onRefusal != nil {
			g.onRefusal()
		}
		if g.refusal != nil {
			return "", nil, "", g.refusal
		}
		return "", nil, "", &localonly.ItemError{Kind: localonly.TooLong}
	}
	g.answered = append(g.answered, prompt)
	return answerForFirstChannel(g.response, prompt), nil, "", nil
}

// timesAnswered is how often the text was in the answered prompts.
func (g *smallGenerator) timesAnswered(text string) int {
	n := 0
	for _, prompt := range g.answered {
		n += strings.Count(prompt, text)
	}
	return n
}

// localWindow is a seeded window and a way to run it.
type localWindow struct {
	t        *testing.T
	db       *db.DB
	gen      *smallGenerator
	pipe     *Pipeline
	response string // stores one track
}

func newLocalWindow(t *testing.T, channels int) *localWindow {
	t.Helper()
	database := testDB(t)
	response := seedTrackWindow(t, database, channels)
	cfg := testConfig()
	cfg.AI.Workers = 1
	gen := &smallGenerator{response: `[]`}
	return &localWindow{t: t, db: database, gen: gen, response: response,
		pipe: New(database, cfg, gen, log.Default())}
}

// run is a whole pipeline run: only a nil error lets the watermark move.
func (w *localWindow) run() error {
	w.t.Helper()
	_, _, err := w.pipe.Run(aiconsent.WithAdmitted(context.Background(), "phase:tracks"))
	return err
}

// runCut is run with a context that is cancelled during the second call, as
// the built-in's minutes end it.
func (w *localWindow) runCut() error {
	w.t.Helper()
	ctx, cancel := context.WithCancel(aiconsent.WithAdmitted(context.Background(), "phase:tracks"))
	defer cancel()
	w.gen.cut, w.gen.calls = cancel, 0
	defer func() { w.gen.cut = nil }()
	_, _, err := w.pipe.Run(ctx)
	return err
}

func (w *localWindow) digestOf(channelID string) int {
	w.t.Helper()
	var id int
	require.NoError(w.t, w.db.QueryRow(`SELECT id FROM digests WHERE channel_id = ?`, channelID).Scan(&id))
	return id
}

func (w *localWindow) addTopic(channelID, title string) {
	w.t.Helper()
	_, err := w.db.Exec(`INSERT INTO digest_topics (digest_id, idx, title, summary, decisions, action_items, situations, key_messages)
		SELECT ?1, COUNT(*), ?2, 'More work.', '[]', '[{"text":"Do it","assignee":"@alice","status":"open"}]', '[]', '[]'
		FROM digest_topics WHERE digest_id = ?1`, w.digestOf(channelID), title)
	require.NoError(w.t, err)
}

func (w *localWindow) skipped() int {
	w.t.Helper()
	n, err := w.db.CountLocalSkipped(time.Now().Add(-time.Hour))
	require.NoError(w.t, err)
	return n
}

func (w *localWindow) failing() []string {
	w.t.Helper()
	items, err := w.db.LocalFailing("tracks.extract_batch")
	require.NoError(w.t, err)
	return items
}

// The first run is one batch far too long for the model: it is halved until it
// fits, every channel is read, nothing is charged and the watermark moves.
func TestLocalTooLong_FirstRunAsOneBatchIsSplit(t *testing.T) {
	w := newLocalWindow(t, 8)
	w.gen.maxTopics, w.gen.response = 2, w.response

	require.NoError(t, w.run())

	assert.Len(t, w.gen.answered, 4)
	for i := 1; i <= 8; i++ {
		assert.Equal(t, 1, w.gen.timesAnswered(fmt.Sprintf("(C%d)", i)), "channel C%d", i)
	}
	assert.Zero(t, retryDigestCount(t, w.db))
	assert.Empty(t, w.failing())
	assert.Zero(t, w.skipped())
	tracks, err := w.db.GetAllActiveTracks()
	require.NoError(t, err)
	assert.NotEmpty(t, tracks)
}

// The second of three batches is too long.
func TestLocalTooLong_BatchBetweenTwoNormalOnes(t *testing.T) {
	w := newLocalWindow(t, 30)
	w.gen.maxTopics = 10
	entries := func(from, n int) []digestEntry {
		var out []digestEntry
		for i := from; i < from+n; i++ {
			id := fmt.Sprintf("C%d", i)
			d := db.Digest{ID: w.digestOf(id), ChannelID: id}
			out = append(out, digestEntry{channelID: id, channelName: id, digests: []db.Digest{d},
				topics: []db.DigestTopic{{DigestID: d.ID, Title: id}}, topicCount: 1})
		}
		return out
	}

	res := w.pipe.runTrackBatches(context.Background(), [][]digestEntry{entries(1, 5), entries(6, 20), entries(26, 5)}, "U1", "alice", 0, 1)

	assert.Equal(t, 1, w.gen.refused)
	assert.Equal(t, 4, res.succeeded)
	assert.Zero(t, res.failed)
	assert.Len(t, res.succeededDigests, 30)
	for i := 1; i <= 30; i++ {
		assert.Equal(t, 1, w.gen.timesAnswered(fmt.Sprintf("(C%d)", i)), "channel C%d", i)
	}
}

// One channel alone is too long: its topics are split.
func TestLocalTooLong_OneChannelIsSplitByTopics(t *testing.T) {
	w := newLocalWindow(t, 1)
	for i := range 4 {
		w.addTopic("C1", fmt.Sprintf("Extra %d", i))
	}
	w.gen.maxTopics = 2

	require.NoError(t, w.run())

	assert.Equal(t, 1, w.gen.timesAnswered("Topic: API PR Review"))
	for i := range 4 {
		assert.Equal(t, 1, w.gen.timesAnswered(fmt.Sprintf("Topic: Extra %d", i)))
	}
	assert.Zero(t, retryDigestCount(t, w.db))
}

// The model goes away between two pieces of an owed digest: the digest stays
// owed, or its unread topics would never be offered again.
func TestLocalTooLong_OwedDigestReadInPartStaysOwed(t *testing.T) {
	w := newLocalWindow(t, 1)
	w.addTopic("C1", "Extra")
	require.NoError(t, w.db.OweTrackRetryDigests([]int{w.digestOf("C1")}))
	w.gen.maxTopics, w.gen.waitAfter = 1, 1

	err := w.run()
	require.True(t, digest.ProviderDeferred(err), "err = %v", err)
	require.Len(t, w.gen.answered, 1)
	assert.Equal(t, 1, retryDigestCount(t, w.db))

	w.gen.waitAfter = 0
	require.NoError(t, w.run())
	assert.Equal(t, 1, w.gen.timesAnswered("Topic: Extra"))
	assert.Zero(t, retryDigestCount(t, w.db))
}

func TestSmallerBatch(t *testing.T) {
	one := db.Digest{ID: 1}
	two := db.Digest{ID: 2}
	known := db.Digest{ID: 3} // its topics are all linked to a track already
	topic := func(d db.Digest) db.DigestTopic { return db.DigestTopic{DigestID: d.ID} }
	channel := digestEntry{channelID: "C1", digests: []db.Digest{one, two, known},
		topics: []db.DigestTopic{topic(one), topic(two)}, topicCount: 2}

	halves := smallerBatch([]digestEntry{channel})
	require.Len(t, halves, 2)
	assert.Equal(t, []db.Digest{one}, halves[0][0].digests, "a piece carries only the digests of its topics")
	assert.Equal(t, []db.Digest{two}, halves[1][0].digests)
	assert.Equal(t, 1, halves[0][0].topicCount)
	assert.Empty(t, smallerBatch(halves[0]), "one topic of one digest cannot be split")

	// The summaries of digests with no topic here go before the topic counts
	// as too long.
	channel.topics, channel.topicCount = channel.topics[:1], 1
	alone := smallerBatch([]digestEntry{channel})
	require.Len(t, alone, 1)
	assert.Equal(t, []db.Digest{one}, alone[0][0].digests)
}

// Topics that cannot be split: the others are read and the watermark moves.
// Their digest is owed until its third attempt, then counted as skipped and
// not offered again, although a run without tracks reads the whole window anew.
func TestLocalTooLong_UnsplittableTopicIsSkippedAtTheLimit(t *testing.T) {
	w := newLocalWindow(t, 3)
	w.addTopic("C2", poisonTopic)
	w.addTopic("C2", poisonTopic) // two of them are one attempt at the digest

	for attempt := 1; attempt <= 3; attempt++ {
		require.NoError(t, w.run(), "attempt %d", attempt)
		assert.Positive(t, w.gen.timesAnswered("(C1)"))
		assert.Positive(t, w.gen.timesAnswered("(C2)"), "the good topic of the digest is read")
		assert.Positive(t, w.gen.timesAnswered("(C3)"))
		if attempt < 3 {
			assert.Equal(t, 1, retryDigestCount(t, w.db))
			assert.Zero(t, w.skipped())
		}
	}
	assert.Zero(t, retryDigestCount(t, w.db))
	assert.Equal(t, 1, w.skipped())

	refused := w.gen.refused
	require.NoError(t, w.run())
	assert.Equal(t, refused, w.gen.refused, "a digest passed over is not offered again")

	w.gen.cloud = true
	require.NoError(t, w.run())
	assert.Greater(t, w.gen.refused, refused, "the cloud is offered every digest")
}

// A batch the local model gave no usable answer to is halved down to one digest
// before anything is charged: the good channels around the bad one are read, and
// only the bad one spends its attempts and is then skipped.
func TestLocalFailedBatch_OnlyTheBadDigestIsCharged(t *testing.T) {
	for _, kind := range []localonly.ItemKind{localonly.BadReply, localonly.TimedOut} {
		t.Run(fmt.Sprint(kind), func(t *testing.T) {
			w := newLocalWindow(t, 3)
			w.addTopic("C2", poisonTopic)
			w.gen.refusal = &localonly.ItemError{Kind: kind}

			for attempt := 1; attempt <= 3; attempt++ {
				w.gen.answered, w.gen.refused = nil, 0
				require.NoError(t, w.run(), "attempt %d", attempt)
				assert.Equal(t, 1, w.gen.timesAnswered("(C1)"))
				assert.Equal(t, 1, w.gen.timesAnswered("(C3)"))
				assert.Zero(t, w.gen.timesAnswered("(C2)"), "one digest is not split by its topics")
				if attempt < 3 {
					require.Len(t, w.failing(), 1)
					assert.True(t, strings.HasPrefix(w.failing()[0], "C2@"))
					assert.Equal(t, 1, retryDigestCount(t, w.db))
				}
			}
			assert.Equal(t, 1, w.skipped())
			assert.Zero(t, retryDigestCount(t, w.db))
		})
	}
}

// A cloud batch that fails is one call; the watermark waits for it, as ever.
func TestCloudFailedBatch_IsNotSplit(t *testing.T) {
	w := newLocalWindow(t, 3)
	w.addTopic("C2", poisonTopic)
	w.gen.cloud, w.gen.refusal = true, errBatchGenerator

	require.ErrorContains(t, w.run(), "all 1 track batch(es) failed")

	assert.Equal(t, 1, w.gen.refused)
	assert.Empty(t, w.gen.answered)
	assert.Empty(t, w.failing())
}

// Nothing but the topic that cannot be split: the watermark waits for its
// attempts, one a run, and then moves.
func TestLocalTooLong_AloneHoldsTheWatermarkForItsAttempts(t *testing.T) {
	w := newLocalWindow(t, 1)
	_, err := w.db.Exec(`UPDATE digest_topics SET title = ?`, poisonTopic)
	require.NoError(t, err)

	for range 2 {
		require.ErrorContains(t, w.run(), "all 1 track batch(es) failed")
		assert.Equal(t, 1, retryDigestCount(t, w.db))
	}
	require.NoError(t, w.run())
	assert.Equal(t, 1, w.skipped())
	assert.Zero(t, retryDigestCount(t, w.db))
	require.NoError(t, w.run())
	assert.Equal(t, 1, w.skipped())
}

// A model that times out on everything costs a run maxTimeouts calls and one
// more about a single digest, the only one charged. The others are owed, also
// those of batches not asked about. So all are passed over in the end.
func TestLocalFailedBatch_ModelTimesOutOnEverything(t *testing.T) {
	const channels = 30 // two planned batches
	w := newLocalWindow(t, channels)
	_, err := w.db.Exec(`UPDATE digest_topics SET title = ?`, poisonTopic)
	require.NoError(t, err)
	w.gen.refusal = &localonly.ItemError{Kind: localonly.TimedOut, Sent: true}

	require.ErrorContains(t, w.run(), "track batch(es) failed", "the watermark stays")
	assert.Equal(t, maxTimeouts+1, w.gen.refused)
	assert.Len(t, w.failing(), 1)
	assert.Equal(t, channels, retryDigestCount(t, w.db))
	var attempts int
	require.NoError(t, w.db.QueryRow(`SELECT SUM(attempts) FROM track_retry_digests`).Scan(&attempts))
	assert.Zero(t, attempts)

	for range 3 * channels {
		w.gen.refused = 0
		if w.run() == nil {
			break
		}
		require.LessOrEqual(t, w.gen.refused, maxTimeouts+1)
	}
	assert.Equal(t, channels, w.skipped())
	assert.Zero(t, retryDigestCount(t, w.db))
}

// A run is cut off in its second call after the first one timed out: nothing
// is charged, for no digest was asked about alone. The next runs ask about one
// first, and its charge is stored although they are cut off too. So all are
// passed over in the end.
func TestLocalFailedBatch_RunsCutOffAfterATimeoutEnd(t *testing.T) {
	const channels = 4
	w := newLocalWindow(t, channels)
	_, err := w.db.Exec(`UPDATE digest_topics SET title = ?`, poisonTopic)
	require.NoError(t, err)
	w.gen.refusal = &localonly.ItemError{Kind: localonly.TimedOut, Sent: true}

	require.ErrorIs(t, w.runCut(), context.Canceled)
	assert.Empty(t, w.failing())
	require.ErrorIs(t, w.runCut(), context.Canceled)
	assert.Len(t, w.failing(), 1)

	runs := 2
	for ; runs <= 3*channels+2 && w.runCut() != nil; runs++ {
	}
	assert.LessOrEqual(t, runs, 3*channels+1, "each run after the first charges one")
	assert.Equal(t, channels, w.skipped())
	assert.Zero(t, retryDigestCount(t, w.db))
}

// The model answers a single digest and the run is cut off again: that digest
// is not read a second time, or the runs would never get past it.
func TestLocalFailedBatch_AnswersOfARunCutOffAreKept(t *testing.T) {
	w := newLocalWindow(t, 3)
	w.gen.maxTopics = 1
	w.gen.refusal = &localonly.ItemError{Kind: localonly.TimedOut, Sent: true}

	for range 3 {
		require.ErrorIs(t, w.runCut(), context.Canceled)
	}
	require.NoError(t, w.runCut())
	for i := 1; i <= 3; i++ {
		assert.Equal(t, 1, w.gen.timesAnswered(fmt.Sprintf("(C%d)", i)), "channel C%d", i)
	}
	assert.Empty(t, w.failing())

	w.gen.maxTopics, w.gen.answered = 0, nil
	require.NoError(t, w.run())
	assert.Len(t, w.gen.answered, 1, "a finished run forgets: its own bookkeeping holds from here")
}

// blockingGenerator holds its first call, whatever its context says.
type blockingGenerator struct {
	*smallGenerator
	entered, release chan struct{}
	called           atomic.Bool
}

func (g *blockingGenerator) Generate(ctx context.Context, sys, user, session string) (string, *digest.Usage, string, error) {
	if !g.called.Swap(true) {
		close(g.entered)
		<-g.release
	}
	return g.smallGenerator.Generate(ctx, sys, user, session)
}

// The script sandbox leaves a run behind that has not ended 2 s after its
// cancel. A local run does not start beside such a local one: they share
// Pipeline.cut. A cloud run asks nobody, as before On This Mac Only, and leaves
// cut alone.
func TestRun_BesideOneThatIsStillEnding(t *testing.T) {
	for name, tc := range map[string]struct {
		firstCloud, secondCloud bool
		want                    error
	}{
		"local beside local": {false, false, ErrStillRunning},
		"cloud beside cloud": {true, true, nil},
		"cloud beside local": {false, true, nil},
	} {
		t.Run(name, func(t *testing.T) {
			w := newLocalWindow(t, 3)
			w.gen.cloud = tc.firstCloud
			gen := &blockingGenerator{smallGenerator: w.gen, entered: make(chan struct{}), release: make(chan struct{})}
			w.pipe.generator = gen
			w.pipe.cut.oneFirst = true
			ctx, cancel := context.WithCancel(aiconsent.WithAdmitted(context.Background(), "phase:tracks"))
			defer cancel()
			first := make(chan error, 1)
			go func() {
				_, _, err := w.pipe.Run(ctx)
				first <- err
			}()
			<-gen.entered
			cancel()
			w.gen.cloud = tc.secondCloud

			// What the ending run may do to cut at any moment: with -race, any use
			// of it by the second run is reported.
			wrote := make(chan struct{})
			go func() {
				w.pipe.cut.read = map[string]bool{"left alone": true}
				close(wrote)
			}()
			err := w.run()
			<-wrote
			assert.Equal(t, cutRuns{oneFirst: true, read: map[string]bool{"left alone": true}}, w.pipe.cut)
			close(gen.release)
			<-first

			require.ErrorIs(t, err, tc.want)
			w.gen.cloud = false
			require.NoError(t, w.run(), "the lock is free again")
		})
	}
}

// A slow model that answers every call: each run is ended in its second call,
// from outside or by a wait, and the next one goes on where it stopped.
func TestLocalSlowModel_RunsCutOffFinishTheWindow(t *testing.T) {
	const channels, batches = 60, 4
	for name, tc := range map[string]struct {
		run   func(w *localWindow) error
		cloud bool
	}{
		"cut off": {run: (*localWindow).runCut},
		"wait": {run: func(w *localWindow) error {
			w.gen.waitAfter = len(w.gen.answered) + 1
			return w.run()
		}},
		"cloud, as before": {run: (*localWindow).runCut, cloud: true},
	} {
		t.Run(name, func(t *testing.T) {
			w := newLocalWindow(t, channels)
			w.gen.cloud = tc.cloud
			for range batches - 1 {
				require.Error(t, tc.run(w))
			}
			if tc.cloud {
				require.Error(t, tc.run(w))
				assert.Equal(t, w.gen.answered[0], w.gen.answered[1], "the cloud starts over")
				return
			}
			require.NoError(t, tc.run(w))
			assert.Len(t, w.gen.answered, batches)
			for i := 1; i <= channels; i++ {
				assert.Equal(t, 1, w.gen.timesAnswered(fmt.Sprintf("(C%d)", i)), "channel C%d", i)
			}
		})
	}
}

// The run ends right after the call about one digest timed out.
func TestLocalFailedBatch_ChargeOutlivesTheRun(t *testing.T) {
	w := newLocalWindow(t, 1)
	_, err := w.db.Exec(`UPDATE digest_topics SET title = ?`, poisonTopic)
	require.NoError(t, err)
	w.gen.refusal = &localonly.ItemError{Kind: localonly.TimedOut, Sent: true}
	ctx, cancel := context.WithCancel(aiconsent.WithAdmitted(context.Background(), "phase:tracks"))
	defer cancel()
	w.gen.onRefusal = cancel

	_, _, err = w.pipe.Run(ctx)

	require.Error(t, err)
	assert.Len(t, w.failing(), 1)
	assert.Equal(t, 1, retryDigestCount(t, w.db))
}

// The single digest asked about after maxTimeouts is answered: the model works,
// so the run goes on with the other batches and nothing is charged.
func TestLocalFailedBatch_GoesOnWhenOneDigestIsAnswered(t *testing.T) {
	w := newLocalWindow(t, 15)
	entries := make([]digestEntry, 0, 15)
	for i := 1; i <= 15; i++ {
		id := fmt.Sprintf("C%d", i)
		d := db.Digest{ID: w.digestOf(id), ChannelID: id}
		title := id
		if i == 3 {
			title = poisonTopic
		}
		entries = append(entries, digestEntry{channelID: id, channelName: id, digests: []db.Digest{d},
			topics: []db.DigestTopic{{DigestID: d.ID, Title: title}}, topicCount: 1})
	}
	w.gen.refusal = &localonly.ItemError{Kind: localonly.TimedOut, Sent: true}

	res := w.pipe.runTrackBatches(context.Background(), [][]digestEntry{entries}, "U1", "alice", 0, 1)

	assert.Equal(t, maxTimeouts, w.gen.refused)
	assert.Empty(t, res.localFailed)
	var left []string
	for _, d := range res.unsplit {
		left = append(left, d.ChannelID)
	}
	assert.Equal(t, []string{"C2", "C3"}, left)
	assert.Len(t, res.succeededDigests, 13)
}

// The digests a run had no calls left for are read by the next one.
func TestLocalFailedBatch_UnreachedDigestsFollowInTheNextRun(t *testing.T) {
	w := newLocalWindow(t, 30)
	_, err := w.db.Exec(`UPDATE digest_topics SET title = ?`, poisonTopic)
	require.NoError(t, err)
	w.gen.refusal = &localonly.ItemError{Kind: localonly.TimedOut, Sent: true}
	require.Error(t, w.run())

	_, err = w.db.Exec(`UPDATE digest_topics SET title = 'Shorter'`)
	require.NoError(t, err)
	require.NoError(t, w.run())
	for i := 1; i <= 30; i++ {
		assert.Equal(t, 1, w.gen.timesAnswered(fmt.Sprintf("(C%d)", i)), "channel C%d", i)
	}
	assert.Empty(t, w.failing())
	assert.Zero(t, retryDigestCount(t, w.db))
}

// The model goes away between two halves: no attempt is spent and the
// watermark stays.
func TestLocalTooLong_WaitBetweenHalves(t *testing.T) {
	w := newLocalWindow(t, 8)
	w.gen.maxTopics, w.gen.waitAfter = 4, 1

	err := w.run()

	require.True(t, digest.ProviderDeferred(err), "err = %v", err)
	assert.Zero(t, retryDigestCount(t, w.db))
	assert.Empty(t, w.failing())
}

// A success forgets the attempts counted before it.
func TestLocalFailure_SuccessStartsTheCountOver(t *testing.T) {
	w := newLocalWindow(t, 2)
	w.addTopic("C1", poisonTopic)
	require.NoError(t, w.run())
	require.Len(t, w.failing(), 1)
	assert.True(t, strings.HasPrefix(w.failing()[0], "C1@"), "an account purge finds it by its channel")

	_, err := w.db.Exec(`UPDATE digest_topics SET title = 'Shorter' WHERE title = ?`, poisonTopic)
	require.NoError(t, err)
	require.NoError(t, w.run())
	assert.Empty(t, w.failing())
	assert.Zero(t, retryDigestCount(t, w.db))
}

// Once the source may leave this Mac, a failure is owed and not counted: the
// cloud gets the digest in the next run.
func TestLocalFailure_NothingCountsOnceTheSourceMayLeave(t *testing.T) {
	w := newLocalWindow(t, 2)
	w.addTopic("C1", poisonTopic)
	w.gen.cloud = true

	require.NoError(t, w.run())

	assert.Empty(t, w.failing())
	assert.Equal(t, 1, retryDigestCount(t, w.db))
}
