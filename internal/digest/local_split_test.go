package digest

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"maps"
	"regexp"
	"slices"
	"strconv"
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

var (
	errTooLong     = itemFailure{tooLong: true}
	errTooLongSent = itemFailure{tooLong: true, sent: true}

	seededMessage = regexp.MustCompile(`\b(alpha|beta|gamma)-(\d+) `)
)

// piece is one channel digest call: the seeded messages it was shown.
type piece struct {
	name     string
	from, to int // the lowest and the highest message number
	seen     []int
	prompt   string
}

func (c piece) String() string { return fmt.Sprintf("%s %d-%d", c.name, c.from, c.to) }

// pieceGenerator is a model with room for limit bytes of prompt. A longer one
// is not sent, or, with sent, is and turns out not to fit. Its running summary
// names the last message it has seen.
type pieceGenerator struct {
	mu     sync.Mutex
	limit  int
	sent   bool
	cloud  bool                // the calls do not stay on this Mac
	fail   func(c piece) error // decides when the prompt fits, when set
	calls  []piece             // answered calls
	failed []piece             // calls the model was given and did not answer
}

func (g *pieceGenerator) StaysLocal(context.Context) bool { return !g.cloud }

func (g *pieceGenerator) Generate(ctx context.Context, system, user, _ string) (string, *Usage, string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", nil, "", err
	}
	if tag, _ := SourceFromContext(ctx); tag != "digest.channel" {
		return "", nil, "", errBadReply // a batch is halved down to its channels
	}
	c := piece{prompt: system + "\n" + user, from: -1}
	for _, m := range seededMessage.FindAllStringSubmatch(user, -1) {
		n, _ := strconv.Atoi(m[2])
		c.name, c.seen = m[1], append(c.seen, n)
	}
	if len(c.seen) > 0 {
		c.from, c.to = slices.Min(c.seen), slices.Max(c.seen)
	}
	var err error
	switch {
	case g.limit > 0 && len(system)+len(user) > g.limit && !g.sent:
		return "", nil, "", errTooLong
	case g.limit > 0 && len(system)+len(user) > g.limit:
		err = errTooLongSent
	case g.fail != nil:
		err = g.fail(c)
	}
	if err != nil {
		g.failed = append(g.failed, c)
		return "", nil, "", err
	}
	g.calls = append(g.calls, c)
	return fmt.Sprintf(`{"summary":"s","topics":[{"title":"t","summary":"s","decisions":[],"action_items":[],"situations":[],"key_messages":[]}],"running_summary":{"channel_dynamics":"known up to %s %d"}}`, c.name, c.to),
		&Usage{Model: "m", Tokens: llmusage.Tokens{Input: 10, Output: 1}}, "", nil
}

// took returns the answered and the failed calls since the last took.
func (g *pieceGenerator) took() (calls, failed []piece) {
	g.mu.Lock()
	defer g.mu.Unlock()
	calls, failed = g.calls, g.failed
	g.calls, g.failed = nil, nil
	return calls, failed
}

type splitRig struct {
	t   *testing.T
	db  *db.DB
	gen *pieceGenerator
	p   *Pipeline
}

func newSplitRig(t *testing.T, limit int, names ...string) *splitRig {
	t.Helper()
	r := &splitRig{t: t, db: testDB(t), gen: &pieceGenerator{limit: limit}}
	seedUser(t, r.db, "U1", "alice", "Alice")
	for _, name := range names {
		seedChannel(t, r.db, r.id(name), name)
	}
	r.p = backfillPipeline(t, r.db, r.gen)
	r.p.cfg.AI.Workers = 1
	return r
}

func (r *splitRig) id(name string) string { return "1:C-" + name }

// seed stores messages first..first+n-1 of a channel, step seconds apart, each
// "<name>-<number> " and size letters. A letter is two bytes.
func (r *splitRig) seed(name string, start float64, first, n, step, size int) {
	r.t.Helper()
	for i := first; i < first+n; i++ {
		seedMessage(r.t, r.db, r.id(name), fmt.Sprintf("%d.%06d", int64(start)+int64((i-first)*step), i), "U1",
			fmt.Sprintf("%s-%d %s", name, i, strings.Repeat("ж", size)))
	}
}

func (r *splitRig) run() (int, error) {
	r.t.Helper()
	n, _, err := r.p.RunChannelDigests(context.Background())
	return n, err
}

// count is the number of ai_local_state rows of a kind.
func (r *splitRig) count(kind string) int {
	r.t.Helper()
	var n int
	require.NoError(r.t, r.db.QueryRow(`SELECT COUNT(*) FROM ai_local_state WHERE kind = ?`, kind).Scan(&n))
	return n
}

// requireAllSeen checks that the calls showed messages 0..n-1 of the channel.
func requireAllSeen(t *testing.T, calls []piece, name string, n int) {
	t.Helper()
	seen := map[int]bool{}
	for _, c := range calls {
		if c.name == name {
			for _, i := range c.seen {
				seen[i] = true
			}
		}
	}
	want := make([]int, n)
	for i := range want {
		want[i] = i
	}
	require.Equal(t, want, slices.Sorted(maps.Keys(seen)))
}

func names(calls []piece) []string {
	out := make([]string, len(calls))
	for i, c := range calls {
		out[i] = c.name
	}
	return out
}

// The local model's room for a prompt with a context of 32,000 tokens.
const smallContext = (32_000 - 8_000) * 3

func TestLocalSplit_FullCyrillicWindowIsDigestedWhole(t *testing.T) {
	r := newSplitRig(t, smallContext, "alpha")
	r.seed("alpha", hourAgo()-40_000, 0, 500, 60, 480)

	n, err := r.run()
	require.NoError(t, err)
	calls, failed := r.gen.took()
	require.Empty(t, failed)
	assert.Len(t, calls, n)
	assert.LessOrEqual(t, n, config.DefaultMaxBatchesPerRun)
	assert.Greater(t, n, 7, "540 KB do not fit seven prompts of 72 KB")
	requireAllSeen(t, calls, "alpha", 500)
	assert.Zero(t, r.count("skipped"))
	assert.Zero(t, r.count("failing"), "a cut is no failed attempt")

	// The digests follow each other without a gap.
	digests := channelDigests(t, r.db, r.id("alpha"))
	require.Len(t, digests, n)
	slices.SortFunc(digests, func(a, b db.Digest) int { return int(a.PeriodTo - b.PeriodTo) })
	for i := 1; i < len(digests); i++ {
		assert.Equal(t, digests[i-1].PeriodTo, digests[i].PeriodFrom)
	}

	_, err = r.run()
	require.NoError(t, err)
	calls, _ = r.gen.took()
	assert.Empty(t, calls, "nothing is left")
}

// Each piece knows what the piece before it found, as one cycle does the next.
func TestLocalSplit_RunningSummaryReachesTheNextPiece(t *testing.T) {
	r := newSplitRig(t, smallContext, "alpha")
	r.seed("alpha", hourAgo()-20_000, 0, 200, 60, 480)
	_, err := r.run()
	require.NoError(t, err)
	calls, _ := r.gen.took()
	require.Greater(t, len(calls), 2)
	assert.NotContains(t, calls[0].prompt, "known up to")
	for i := 1; i < len(calls); i++ {
		if len(calls[i].seen) >= config.DefaultBatchLowActivityThreshold {
			assert.Contains(t, calls[i].prompt, fmt.Sprintf("known up to alpha %d", calls[i-1].to))
		}
	}
}

// A reply on the far side of a cut from its parent is shown without the parent,
// as after the load limit or between two cycles.
func TestLocalSplit_ReplyBeyondTheCut(t *testing.T) {
	r := newSplitRig(t, smallContext, "alpha")
	start := hourAgo() - 20_000
	r.seed("alpha", start, 0, 100, 60, 480)
	parent := fmt.Sprintf("%d.%06d", int64(start), 0)
	require.NoError(t, r.db.UpsertMessage(db.Message{
		ChannelID: r.id("alpha"), TS: fmt.Sprintf("%d.000000", int64(start)+99*60+30), UserID: "U1",
		Text: "alpha-100 late reply", ThreadTS: sql.NullString{String: parent, Valid: true},
	}))
	_, err := r.run()
	require.NoError(t, err)
	calls, _ := r.gen.took()
	requireAllSeen(t, calls, "alpha", 101)
	require.Greater(t, len(calls), 1)
	shown := 0
	for i, c := range calls {
		if strings.Contains(c.prompt, "alpha-100 late reply") {
			shown++
			assert.Equal(t, len(calls)-1, i)
			assert.NotContains(t, c.prompt, "alpha-0 ")
			assert.Regexp(t, `↳ \[.*\] alpha-100 late reply`, c.prompt)
		}
	}
	assert.Equal(t, 1, shown)
}

// The calls left over go round the channels that are behind, one piece each.
func TestLocalSplit_ChannelsShareTheCallsLeft(t *testing.T) {
	r := newSplitRig(t, smallContext, "alpha", "beta", "gamma")
	r.seed("alpha", hourAgo()-40_000, 0, 900, 40, 480)
	r.seed("beta", hourAgo()-40_000, 0, 900, 40, 480)
	r.seed("gamma", hourAgo()-600, 0, 5, 60, 10)
	n, err := r.run()
	require.NoError(t, err)
	calls, _ := r.gen.took()
	require.Len(t, calls, n)
	require.Equal(t, config.DefaultMaxBatchesPerRun, n, "the run's calls are used up")
	assert.ElementsMatch(t, []string{"alpha", "beta", "gamma"}, names(calls[:3]), "everyone's first call comes first")
	for i := 3; i+1 < len(calls); i += 2 {
		assert.ElementsMatch(t, []string{"alpha", "beta"}, names(calls[i:i+2]))
	}

	// The next runs go on where this one stopped.
	all := calls
	for range 3 {
		_, err := r.run()
		require.NoError(t, err)
		calls, _ = r.gen.took()
		all = append(all, calls...)
	}
	requireAllSeen(t, all, "alpha", 900)
	requireAllSeen(t, all, "beta", 900)
	assert.Zero(t, r.count("skipped"))
}

// What cannot be cut, here one second's messages, has three attempts and is
// passed over alone. New messages between the runs do not start it over.
func TestLocalSplit_OnlyWhatCannotBeCutIsSkipped(t *testing.T) {
	r := newSplitRig(t, smallContext, "alpha")
	start := hourAgo() - 20_000
	r.seed("alpha", start, 0, 100, 0, 480) // all in one second
	r.seed("alpha", start+60, 100, 50, 60, 480)

	for run := range 2 {
		_, err := r.run()
		require.Error(t, err)
		calls, _ := r.gen.took()
		assert.Empty(t, calls)
		assert.Equal(t, 1, r.count("failing"))
		r.seed("alpha", start+10_000+float64(run*600), 150+run*5, 5, 60, 10)
	}
	_, err := r.run()
	require.NoError(t, err)
	assert.Equal(t, 1, r.count("skipped"))
	assert.Zero(t, r.count("failing"))
	calls, _ := r.gen.took()
	requireSeen := map[int]bool{}
	for _, c := range calls {
		for _, i := range c.seen {
			requireSeen[i] = true
		}
	}
	for i := 100; i < 160; i++ {
		assert.True(t, requireSeen[i], "message %d comes after the skipped second", i)
	}
}

// Late messages of the second the channel's mark stands on are left out when they
// do not fit, and the log says where and how many.
func TestLocalSplit_LeftOutOpeningSecondIsLogged(t *testing.T) {
	r := newSplitRig(t, smallContext, "alpha")
	var logged bytes.Buffer
	r.p.logger = log.New(&logged, "", 0)
	start := float64(int64(hourAgo()) / 60 * 60)
	r.seed("alpha", start, 0, 5, 0, 10)
	_, err := r.run()
	require.NoError(t, err)
	require.NotContains(t, logged.String(), "left out")

	r.seed("alpha", start, 5, 95, 0, 480) // late, all in the marked second
	r.seed("alpha", start+60, 100, 5, 0, 10)
	r.gen.took()
	_, err = r.run()
	require.NoError(t, err)

	calls, _ := r.gen.took()
	require.Len(t, calls, 1)
	assert.Equal(t, "alpha 100-104", calls[0].String())
	assert.Contains(t, logged.String(), "channel "+r.id("alpha")+": left out 100 message(s)")
}

// `digest generate --since` opens the window at a chosen second, which no run
// has digested: it is counted, not left out.
func TestLocalSplit_ChosenStartIsNotLeftOut(t *testing.T) {
	r := newSplitRig(t, smallContext, "alpha")
	start := float64(int64(hourAgo()) / 60 * 60)
	r.seed("alpha", start, 0, 100, 0, 480) // all in the opening second
	r.seed("alpha", start+60, 100, 1, 60, 10)
	r.p.SinceOverride = start
	_, err := r.run()
	require.ErrorIs(t, err, ErrLocalRetry)
	calls, _ := r.gen.took()
	assert.Empty(t, calls)
	assert.Equal(t, 1, r.count("failing"))
}

// Any other failure is counted as before: the window is not cut for it.
func TestLocalSplit_OnlyATooLongWindowIsCut(t *testing.T) {
	for name, tc := range map[string]struct {
		cloud bool
		err   error
	}{
		"a bad reply of the local model": {false, errBadReply},
		"a cloud model":                  {true, errors.New("prompt is too long")},
	} {
		t.Run(name, func(t *testing.T) {
			r := newSplitRig(t, 0, "alpha")
			r.gen.cloud = tc.cloud
			r.gen.fail = func(piece) error { return tc.err }
			r.seed("alpha", hourAgo()-40_000, 0, 300, 60, 480)
			_, err := r.run()
			require.Error(t, err)
			_, failed := r.gen.took()
			require.Len(t, failed, 1)
			assert.Len(t, failed[0].seen, 300)

			r.gen.fail = nil
			n, err := r.run()
			require.NoError(t, err)
			assert.Equal(t, 1, n)
			calls, _ := r.gen.took()
			assert.Len(t, calls[0].seen, 300)
		})
	}
}

// A cloud channel past the load limit goes on in the next cycle, as it did.
func TestLocalSplit_CloudChannelDoesNotCatchUp(t *testing.T) {
	r := newSplitRig(t, 0, "alpha")
	r.gen.cloud = true
	r.seed("alpha", hourAgo()-50_000, 0, 700, 60, 10)
	n, err := r.run()
	require.NoError(t, err)
	assert.Equal(t, 1, n)
}

// A prompt the server found too long has cost a call. With none left the
// channel waits for the next run, which goes on from the cut.
func TestLocalSplit_SentPromptsStayInTheRunsBudget(t *testing.T) {
	r := newSplitRig(t, smallContext, "alpha")
	r.gen.sent = true
	r.seed("alpha", hourAgo()-40_000, 0, 499, 60, 480)
	entries := r.p.buildBatchEntries(r.windows(), float64(time.Now().Unix()))
	require.Len(t, entries, 1)
	agg := &batchAggregator{}
	agg.spare.Store(1)
	r.p.processSingleEntry(context.Background(), entries[0], 1, agg, float64(time.Now().Unix()))
	calls, failed := r.gen.took()
	assert.Empty(t, calls)
	assert.Len(t, failed, 2)
	require.Len(t, agg.errors, 1)
	require.ErrorIs(t, agg.errors[0], ErrLocalRetry)
	assert.Zero(t, r.count("failing"), "no attempt is counted")

	_, err := r.run()
	require.NoError(t, err)
	calls, failed = r.gen.took()
	require.NotEmpty(t, failed)
	assert.Less(t, len(failed[0].seen), 150, "499 and 249 are known to be too long")
	assert.LessOrEqual(t, len(calls)+len(failed), config.DefaultMaxBatchesPerRun)
	assert.NotEmpty(t, calls)
}

func (r *splitRig) windows() []channelWindow {
	r.t.Helper()
	windows, err := r.p.resolveChannelWindows(float64(time.Now().Unix()))
	require.NoError(r.t, err)
	return windows
}

func TestLocalSplit_ModelGoesAwayBetweenPieces(t *testing.T) {
	r := newSplitRig(t, smallContext, "alpha")
	r.seed("alpha", hourAgo()-20_000, 0, 200, 60, 480)
	r.gen.fail = func(piece) error {
		if len(r.gen.calls) == 2 {
			return testProviderWait{}
		}
		return nil
	}
	n, err := r.run()
	require.True(t, ProviderDeferred(err), "%v", err)
	assert.Equal(t, 2, n, "the finished pieces are kept")
	assert.Zero(t, r.count("failing"))
	first, failed := r.gen.took()
	assert.Len(t, failed, 1)

	r.gen.fail = nil
	_, err = r.run()
	require.NoError(t, err)
	rest, _ := r.gen.took()
	assert.GreaterOrEqual(t, rest[0].from, first[1].to, "it goes on after them")
	requireAllSeen(t, append(first, rest...), "alpha", 200)
}

// A piece that fails for another reason is counted by its start. The third
// failure passes over that piece alone.
func TestLocalSplit_FailedPieceIsSkippedAlone(t *testing.T) {
	r := newSplitRig(t, smallContext, "alpha")
	r.seed("alpha", hourAgo()-20_000, 0, 200, 60, 480)
	var bad piece
	r.gen.fail = func(c piece) error {
		if bad.name == "" && len(r.gen.calls) == 1 {
			bad = c // the second piece
		}
		if bad.name != "" && c.from == bad.from {
			return errBadReply
		}
		return nil
	}
	var all []piece
	for range 4 {
		_, _ = r.run()
		calls, _ := r.gen.took()
		all = append(all, calls...)
	}
	assert.Equal(t, 1, r.count("skipped"))
	seen := map[int]bool{}
	for _, c := range all {
		for _, i := range c.seen {
			seen[i] = true
		}
	}
	for i := range 200 {
		assert.Equal(t, i <= bad.from || i >= bad.to, seen[i], "message %d; skipped: %s", i, bad)
	}
}

func TestLocalSplit_BackfillPassesTheWholeWindow(t *testing.T) {
	from, to := backfillRange()
	r := newSplitRig(t, smallContext, "alpha")
	r.seed("alpha", from+3600, 0, 900, 60, 480) // more than one load and one pass
	res, _, err := r.p.RunBackfillWindow(context.Background(), 1, from, to)
	require.NoError(t, err)
	assert.True(t, res.Complete)
	calls, _ := r.gen.took()
	assert.Len(t, calls, res.Digests)
	requireAllSeen(t, calls, "alpha", 900)
	assert.Zero(t, r.count("skipped"))
	for _, c := range calls {
		assert.NotContains(t, c.prompt, "known up to", "a backfill prompt carries no previous context")
	}
}

// `slack backfill` loads (from, to]; a piece must not load its start again.
func TestLocalSplit_ScopedBackfill(t *testing.T) {
	from, to := backfillRange()
	r := newSplitRig(t, smallContext, "alpha")
	r.seed("alpha", from+3600, 0, 200, 60, 480)
	res, _, err := r.p.RunBackfillWindowChannels(context.Background(), 1, from, to, []string{r.id("alpha")}, nil)
	require.NoError(t, err)
	assert.True(t, res.Complete)
	calls, _ := r.gen.took()
	requireAllSeen(t, calls, "alpha", 200)
	total := 0
	for _, c := range calls {
		total += len(c.seen)
	}
	assert.Equal(t, 200, total, "no message is sent twice")
}

// A chunk that is run again after a skipped piece passes over that piece, not
// over the rest of the window.
func TestLocalSplit_BackfillRemembersWhereTheSkippedPieceEnds(t *testing.T) {
	from, to := backfillRange()
	r := newSplitRig(t, smallContext, "alpha")
	r.seed("alpha", from+3600, 0, 100, 0, 480) // one second
	r.seed("alpha", from+7200, 100, 100, 60, 480)
	for range 2 {
		res, _, err := r.p.RunBackfillWindow(context.Background(), 1, from, to)
		require.ErrorIs(t, err, ErrLocalRetry)
		assert.False(t, res.Complete)
	}
	ctx, cancel := context.WithCancel(context.Background())
	r.gen.fail = func(piece) error { cancel(); return context.Canceled }
	_, _, err := r.p.RunBackfillWindow(ctx, 1, from, to)
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, 1, r.count("skipped"))

	r.gen.took()
	r.gen.fail = nil
	r.p = backfillPipeline(t, r.db, r.gen) // after a restart
	res, _, err := r.p.RunBackfillWindow(context.Background(), 1, from, to)
	require.NoError(t, err)
	assert.True(t, res.Complete)
	calls, _ := r.gen.took()
	require.NotEmpty(t, calls)
	seen := map[int]bool{}
	for _, c := range calls {
		for _, i := range c.seen {
			seen[i] = true
		}
	}
	for i := 100; i < 200; i++ {
		assert.True(t, seen[i], "message %d", i)
	}
	assert.Equal(t, 1, r.count("skipped"))
}

func TestBatchEntry_Smaller(t *testing.T) {
	msgs := func(at ...float64) []db.Message { // a negative time is a deleted message
		out := make([]db.Message, len(at))
		for i, ts := range at {
			out[i] = db.Message{TSUnix: max(ts, -ts), Text: "text", IsDeleted: ts < 0}
		}
		return out
	}
	for name, tc := range map[string]struct {
		msgs     []db.Message
		unmarked bool
		want     []db.Message // nil: cannot be made smaller
	}{
		"older half":                   {msgs(11, 12, 13, 14), false, msgs(11, 12)},
		"never inside a second":        {msgs(11, 12, 12, 12, 13), false, msgs(11)},
		"past the middle second":       {msgs(11, 11, 11, 12), false, msgs(11, 11, 11)},
		"past the window's start":      {msgs(10, 10, 10, 11, 12), false, msgs(10, 10, 10, 11)},
		"invisible messages weigh 0":   {msgs(-11, -12, -13, 14, 15), false, msgs(-11, -12, -13, 14)},
		"no part without visible ones": {msgs(-11, 12, -13), false, nil},
		"one second":                   {msgs(11, 11), false, nil},
		"without the opening second":   {msgs(10, 10, 11), false, msgs(11)},
		"a first window has no mark":   {msgs(10, 10, 11), true, nil},
	} {
		t.Run(name, func(t *testing.T) {
			e := batchEntry{since: 10, unmarked: tc.unmarked, msgs: tc.msgs, consideredThrough: newestTS(tc.msgs)}
			for _, m := range tc.msgs {
				if isVisible(m) {
					e.visibleCount++
				}
			}
			less, ok := e.smaller()
			if tc.want == nil {
				assert.False(t, ok)
				return
			}
			require.True(t, ok)
			assert.Equal(t, tc.want, less.msgs)
			assert.Equal(t, newestTS(tc.want), less.consideredThrough)
			assert.True(t, less.behind)
		})
	}
}
