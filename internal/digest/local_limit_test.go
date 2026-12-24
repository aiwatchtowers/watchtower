package digest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/llmusage"
)

// itemFailure stands in for localonly.ItemError, which this package cannot
// import.
type itemFailure struct{ tooLong, sent bool }

func (itemFailure) Error() string { return "the local model's answer can't be used" }

func (f itemFailure) LocalItemFailure() (tooLong, sent bool) { return f.tooLong, f.sent }

var errBadReply = itemFailure{sent: true}

// limitGenerator answers for the channels whose messages it is shown; a
// message of channel <name> reads "<name>-<n>". A prompt with a message of a
// channel in bad fails with its error.
type limitGenerator struct {
	mu    sync.Mutex
	ids   map[string]string // name → channel id
	bad   map[string]error
	calls []string                       // the names in each call, joined
	on    func(n int, seen string) error // decides before bad, when set
	cloud bool                           // the calls do not stay on this Mac
}

func (g *limitGenerator) StaysLocal(context.Context) bool { return !g.cloud }

func (g *limitGenerator) Generate(ctx context.Context, system, user, _ string) (string, *Usage, string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", nil, "", err
	}
	var names, ids []string
	for _, name := range []string{"alpha", "beta", "gamma", "poison"} {
		if strings.Contains(system+user, name+"-") {
			names, ids = append(names, name), append(ids, g.ids[name])
		}
	}
	seen := strings.Join(names, " ")
	g.calls = append(g.calls, seen)
	if g.on != nil {
		if err := g.on(len(g.calls), seen); err != nil {
			return "", nil, "", err
		}
	}
	for _, name := range names {
		if err := g.bad[name]; err != nil {
			return "", nil, "", err
		}
	}
	usage := &Usage{Model: "m", Tokens: llmusage.Tokens{Input: 10, Output: 1}}
	if tag, _ := SourceFromContext(ctx); tag == "digest.channel_batch" {
		return batchAnswer(ids...), usage, "", nil
	}
	return validDigestJSON(), usage, "", nil
}

// took returns the calls since the last took.
func (g *limitGenerator) took() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	calls := g.calls
	g.calls = nil
	return calls
}

type limitRig struct {
	t   *testing.T
	db  *db.DB
	gen *limitGenerator
	p   *Pipeline
}

// newLimitRig has four quiet channels with 5 messages each since start; they
// share one batch.
func newLimitRig(t *testing.T, start float64) *limitRig {
	t.Helper()
	d := testDB(t)
	gen := &limitGenerator{ids: map[string]string{}, bad: map[string]error{}}
	seedUser(t, d, "U1", "alice", "Alice")
	for i, name := range []string{"alpha", "beta", "gamma", "poison"} {
		id := fmt.Sprintf("1:C%d", i+1)
		gen.ids[name] = id
		seedChannel(t, d, id, name)
		seedRangeMessages(t, d, id, name, start, 5)
	}
	return &limitRig{t: t, db: d, gen: gen, p: backfillPipeline(t, d, gen)}
}

func hourAgo() float64 { return float64(time.Now().Add(-time.Hour).Unix()) }

func (r *limitRig) run() (int, error) {
	r.t.Helper()
	n, _, err := r.p.RunChannelDigests(context.Background())
	return n, err
}

func (r *limitRig) digests(name string) int {
	r.t.Helper()
	return len(channelDigests(r.t, r.db, r.gen.ids[name]))
}

func (r *limitRig) skipped() int {
	r.t.Helper()
	n, err := r.db.CountLocalSkipped(time.Now().Add(-time.Hour))
	require.NoError(r.t, err)
	return n
}

// attempts are the failures counted for a channel, 0 when none.
func (r *limitRig) attempts(name string) int {
	r.t.Helper()
	var n int
	require.NoError(r.t, r.db.QueryRow(`SELECT COALESCE(SUM(attempts), 0) FROM ai_local_state
		WHERE item LIKE ? || '@%'`, r.gen.ids[name]).Scan(&n))
	return n
}

func TestLocalLimit_BadChannelIsSkippedOnTheThirdRun(t *testing.T) {
	r := newLimitRig(t, hourAgo())
	r.gen.bad["poison"] = errBadReply

	n, err := r.run()
	require.NoError(t, err)
	assert.Equal(t, 3, n)
	for _, name := range []string{"alpha", "beta", "gamma"} {
		assert.Equal(t, 1, r.digests(name), name)
	}
	assert.Equal(t, []string{"alpha beta gamma poison", "alpha beta", "gamma poison", "gamma", "poison"}, r.gen.took())
	assert.Equal(t, 1, r.attempts("poison"), "halving counts it once")
	assert.Zero(t, r.attempts("gamma"), "a failed batch blames no channel")

	// The clock moves the first-run lookback; the channel is still the same item.
	r.p.now = func() time.Time { return time.Now().Add(time.Minute) }
	_, err = r.run()
	require.Error(t, err, "nothing else to digest: the run failed")
	assert.Equal(t, 2, r.attempts("poison"))
	assert.Zero(t, r.skipped())

	_, err = r.run()
	require.NoError(t, err, "a skip is no failure")
	assert.Equal(t, 1, r.skipped())
	assert.Zero(t, r.digests("poison"))

	r.gen.took()
	_, err = r.run()
	require.NoError(t, err)
	assert.Empty(t, r.gen.took(), "the skipped messages are not sent again")

	var messages int
	require.NoError(t, r.db.QueryRow(`SELECT COUNT(*) FROM messages_fts WHERE messages_fts MATCH 'poison'`).Scan(&messages))
	assert.Equal(t, 5, messages, "they stay searchable")
}

func TestLocalLimit_SkipMovesTheMarkToWhatWasSent(t *testing.T) {
	r := newLimitRig(t, hourAgo())
	r.gen.bad["poison"] = errBadReply
	for range 3 {
		_, _ = r.run()
	}
	var mark, newest float64
	require.NoError(t, r.db.QueryRow(`SELECT digest_considered_ts FROM channels WHERE id = ?`, r.gen.ids["poison"]).Scan(&mark))
	require.NoError(t, r.db.QueryRow(`SELECT MAX(ts_unix) FROM messages WHERE channel_id = ?`, r.gen.ids["poison"]).Scan(&newest))
	assert.Equal(t, newest, mark)
}

func TestLocalLimit_SkippedChannelIsOfferedAgainWithNewMessages(t *testing.T) {
	r := newLimitRig(t, hourAgo())
	r.gen.bad["poison"] = errBadReply
	for range 3 {
		_, _ = r.run()
	}
	require.Equal(t, 1, r.skipped())
	seedRangeMessages(t, r.db, r.gen.ids["poison"], "poison", hourAgo()+1800, 5)

	_, err := r.run()
	require.Error(t, err)
	assert.Equal(t, 1, r.skipped(), "new messages have three attempts of their own")

	delete(r.gen.bad, "poison")
	n, err := r.run()
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	var failing int
	require.NoError(t, r.db.QueryRow(`SELECT COUNT(*) FROM ai_local_state WHERE kind = 'failing'`).Scan(&failing))
	assert.Zero(t, failing, "a success clears the count")
	assert.Equal(t, 1, r.skipped(), "the skip stays on record")
}

// A channel whose mark cannot be written keeps the item id without a start. Its
// skip does not hold back what comes later.
func TestLocalLimit_SkipWithoutAMarkDoesNotFollowTheChannel(t *testing.T) {
	r := newLimitRig(t, hourAgo())
	r.gen.bad["poison"] = errBadReply
	_, err := r.db.Exec(`DELETE FROM channels WHERE id = ?`, r.gen.ids["poison"])
	require.NoError(t, err)
	for range 3 {
		_, _ = r.run()
	}
	require.Equal(t, 1, r.skipped())

	delete(r.gen.bad, "poison")
	seedRangeMessages(t, r.db, r.gen.ids["poison"], "poison", hourAgo()+1800, 5)
	n, err := r.run()
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	assert.Equal(t, 1, r.digests("poison"))
}

func TestLocalLimit_CloudFailureNeverSkips(t *testing.T) {
	r := newLimitRig(t, hourAgo())
	r.gen.bad["poison"] = errors.New("the reply is not JSON")
	for range 5 {
		_, err := r.run()
		require.Error(t, err)
	}
	assert.Equal(t, slices.Repeat([]string{"alpha beta gamma poison"}, 5), r.gen.took(), "a cloud batch is not split")
	var rows int
	require.NoError(t, r.db.QueryRow(`SELECT COUNT(*) FROM ai_local_state`).Scan(&rows))
	assert.Zero(t, rows)

	delete(r.gen.bad, "poison")
	n, err := r.run()
	require.NoError(t, err)
	assert.Equal(t, 4, n, "nothing was passed over")
}

// A channel that failed goes alone the next time, so it does not cost its
// neighbours another halving.
func TestLocalLimit_FailedChannelGoesAlone(t *testing.T) {
	r := newLimitRig(t, hourAgo())
	r.gen.bad["poison"] = errBadReply
	_, err := r.run()
	require.NoError(t, err)
	r.gen.took()
	for _, name := range []string{"alpha", "beta"} {
		seedRangeMessages(t, r.db, r.gen.ids[name], name, hourAgo()+1800, 5)
	}
	r.p = backfillPipeline(t, r.db, r.gen) // also after a restart
	n, err := r.run()
	require.NoError(t, err)
	assert.Equal(t, 2, n)
	assert.ElementsMatch(t, []string{"poison", "alpha beta"}, r.gen.took())
}

// Once the switch is off, a count left over changes no cloud call.
func TestLocalLimit_LeftoverCountCostsNoCloudCall(t *testing.T) {
	r := newLimitRig(t, hourAgo())
	r.gen.bad["poison"] = errBadReply
	_, err := r.run()
	require.NoError(t, err)
	require.Equal(t, 1, r.attempts("poison"))
	r.gen.took()

	r.gen.cloud = true
	delete(r.gen.bad, "poison")
	for _, name := range []string{"alpha", "beta"} {
		seedRangeMessages(t, r.db, r.gen.ids[name], name, hourAgo()+1800, 5)
	}
	_, err = r.run()
	require.NoError(t, err)
	assert.Equal(t, []string{"alpha beta poison"}, r.gen.took())
	assert.Zero(t, r.attempts("poison"), "the digest clears it")
}

func TestLocalLimit_ModelGoesAwayWhileHalving(t *testing.T) {
	r := newLimitRig(t, hourAgo())
	r.gen.on = func(n int, _ string) error {
		switch n {
		case 1:
			return errBadReply
		case 2:
			return nil
		}
		return testProviderWait{}
	}
	n, err := r.run()
	require.True(t, ProviderDeferred(err), "%v", err)
	assert.Equal(t, 2, n, "what was finished is kept")
	assert.Equal(t, 1, r.digests("alpha"))
	var rows int
	require.NoError(t, r.db.QueryRow(`SELECT COUNT(*) FROM ai_local_state`).Scan(&rows))
	assert.Zero(t, rows, "nothing is counted")

	r = newLimitRig(t, hourAgo())
	r.gen.on = func(n int, _ string) error {
		if n == 1 {
			return errBadReply
		}
		return testProviderWait{}
	}
	var done, total int
	r.p.OnProgress = func(d, n int, _ string) { done, total = d, n }
	_, err = r.run()
	require.True(t, ProviderDeferred(err), "%v", err)
	assert.Len(t, r.gen.took(), 2, "the other half is not tried")
	assert.Equal(t, 4, total)
	assert.Equal(t, total, done, "the progress does not stop short")
}

// A backfill and the ordinary run can open a window at the same second. Each
// has its own attempts at it.
func TestLocalLimit_BackfillAndOrdinaryRunCountApart(t *testing.T) {
	from, to := backfillRange()
	r := newLimitRig(t, from+3600)
	r.gen.bad["poison"] = errBadReply
	for range 3 {
		_, _, _ = r.p.RunBackfillWindow(context.Background(), 1, from, to)
	}
	require.Equal(t, 1, r.skipped())
	require.Equal(t, 3, r.attempts("poison"))

	r.p.SinceOverride = from
	_, err := r.run()
	require.NoError(t, err, "the other channels have their digests")
	assert.Equal(t, 1, r.skipped())
	assert.Equal(t, 4, r.attempts("poison"), "its first attempt, not the end")
}

// With no calls left in the run's budget a failed batch is not halved; its
// channels go alone in the next run.
func TestLocalLimit_HalvingStaysInTheRunsBudget(t *testing.T) {
	for name, tc := range map[string]struct {
		err   error
		calls int
	}{
		"sent":     {errBadReply, config.DefaultMaxBatchesPerRun},
		"not sent": {itemFailure{}, config.DefaultMaxBatchesPerRun + 1}, // one half took its place
	} {
		t.Run(name, func(t *testing.T) {
			r := newLimitRig(t, hourAgo())
			r.gen.bad["poison"] = tc.err
			entries := r.p.buildBatchEntries(r.windows(), float64(time.Now().Unix()))
			require.Len(t, entries, 4)
			batches := [][]batchEntry{entries}
			for range config.DefaultMaxBatchesPerRun - 1 {
				batches = append(batches, entries[:1])
			}
			_, _, err := r.p.dispatchChannelBatches(context.Background(), batches, 4, 1, float64(time.Now().Unix()))
			require.NoError(t, err)
			assert.Len(t, r.gen.took(), tc.calls)
			assert.Zero(t, r.attempts("poison"))

			_, err = r.run()
			require.NoError(t, err)
			assert.Contains(t, r.gen.took(), "poison")
			assert.Equal(t, 1, r.attempts("poison"))
		})
	}
}

func (r *limitRig) windows() []channelWindow {
	r.t.Helper()
	windows, err := r.p.resolveChannelWindows(float64(time.Now().Unix()))
	require.NoError(r.t, err)
	return windows
}

// A local call goes on past the caller's deadline, so a batch can fail when
// no time is left to halve it.
func TestLocalLimit_BatchThatUsedUpTheTimeGoesAloneNext(t *testing.T) {
	from, to := backfillRange()
	r := newLimitRig(t, from+3600)
	r.gen.bad["poison"] = errBadReply
	ctx, cancel := context.WithCancel(context.Background())
	r.gen.on = func(int, string) error { cancel(); return nil }
	_, _, err := r.p.RunBackfillWindow(ctx, 1, from, to)
	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, []string{"alpha beta gamma poison"}, r.gen.took())
	assert.Zero(t, r.attempts("poison"))

	r.gen.on = nil
	res, _, err := r.p.RunBackfillWindow(context.Background(), 1, from, to)
	require.Error(t, err)
	assert.Equal(t, 3, res.Digests)
	assert.ElementsMatch(t, []string{"alpha", "beta", "gamma", "poison"}, r.gen.took())
	assert.Equal(t, 1, r.attempts("poison"))
}

func TestLocalLimit_BackfillPassesASkippedChannel(t *testing.T) {
	from, to := backfillRange()
	r := newLimitRig(t, from+3600)
	r.gen.bad["poison"] = errBadReply
	for range 2 {
		res, _, err := r.p.RunBackfillWindow(context.Background(), 1, from, to)
		require.ErrorAs(t, err, new(itemFailure))
		assert.False(t, res.Complete)
	}
	res, _, err := r.p.RunBackfillWindow(context.Background(), 1, from, to)
	require.NoError(t, err)
	assert.True(t, res.Complete)
	assert.Equal(t, 1, r.skipped())

	// A chunk cut off after the skip is run again and does not send it again.
	r.gen.took()
	res, _, err = r.p.RunBackfillWindow(context.Background(), 1, from, to)
	require.NoError(t, err)
	assert.True(t, res.Complete)
	assert.Empty(t, r.gen.took())

	var marks int
	require.NoError(t, r.db.QueryRow(`SELECT COUNT(*) FROM channels WHERE digest_considered_ts IS NOT NULL`).Scan(&marks))
	assert.Zero(t, marks, "a backfill never moves a forward mark")
}

// A reply that is JSON as it stands is not searched for code fences: a message
// can quote one.
func TestParseReplies_CodeFenceInsideAString(t *testing.T) {
	const object = "{\"summary\":\"run ```json\\n{}\\n``` first\",\"topics\":[]}"
	const list = "[{\"channel_id\":\"1:C1\",\"summary\":\"run ```make``` first\",\"topics\":[]}]"
	for name, wrap := range map[string]string{"bare": "%s", "with space around": "\n%s\n"} {
		t.Run(name, func(t *testing.T) {
			one, err := parseDigestResult(fmt.Sprintf(wrap, object))
			require.NoError(t, err)
			assert.Equal(t, "run ```json\n{}\n``` first", one.Summary)
			many, err := parseBatchDigestResult(fmt.Sprintf(wrap, list))
			require.NoError(t, err)
			require.Len(t, many, 1)
			assert.Equal(t, "run ```make``` first", many[0].Summary)
		})
	}

	one, err := parseDigestResult("Here it is:\n```json\n{\"summary\":\"s\",\"topics\":[]}\n```")
	require.NoError(t, err)
	assert.Equal(t, "s", one.Summary)
	many, err := parseBatchDigestResult("```\n[{\"channel_id\":\"1:C1\",\"summary\":\"s\",\"topics\":[]}]\n```")
	require.NoError(t, err)
	assert.Len(t, many, 1)
}

// The day's rollup is made from the digests there are.
func TestLocalLimit_RollupWithoutTheSkippedChannel(t *testing.T) {
	from, to := backfillRange()
	r := newLimitRig(t, from+3600)
	r.gen.bad["poison"] = errBadReply
	for range 3 {
		_, _, _ = r.p.RunBackfillWindow(context.Background(), 1, from, to)
	}
	require.Equal(t, 1, r.skipped())
	require.NoError(t, r.p.RunBackfillRollups(context.Background(), from, to))
	daily, err := r.db.GetDigests(db.DigestFilter{Type: "daily"})
	require.NoError(t, err)
	assert.Len(t, daily, 1)
}
