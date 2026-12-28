package memory

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/localonly"
)

// mailLimitGen answers with one episode for the first thread it is shown. A
// prompt that shows a thread of bad fails with its error.
type mailLimitGen struct {
	fakeGen
	bad   map[string]error // subject → error
	on    func(n int) error
	wrong map[string]bool // subject → the answer cites a mail that was not shown
	fit   int             // the most messages a prompt may show, 0 for any
	cloud bool            // the calls do not stay on this Mac
	seen  []string
}

func (g *mailLimitGen) StaysLocal(context.Context) bool { return !g.cloud }

func (g *mailLimitGen) Generate(ctx context.Context, system, user, session string) (string, *digest.Usage, string, error) {
	var subjects []string
	for line := range strings.SplitSeq(user, "\n") {
		if s, ok := strings.CutPrefix(line, "=== Thread: "); ok {
			subjects = append(subjects, strings.TrimSuffix(s, " ==="))
		}
	}
	g.seen = append(g.seen, strings.Join(subjects, " "))
	g.reply = func(string) (string, error) {
		if g.on != nil {
			if err := g.on(len(g.seen)); err != nil {
				return "", err
			}
		}
		if g.fit > 0 && strings.Count(user, "(mail:") > g.fit {
			return "", &localonly.ItemError{Kind: localonly.TooLong}
		}
		for _, s := range subjects {
			if err := g.bad[s]; err != nil {
				return "", err
			}
			if g.wrong[s] {
				return emailEpisodeJSON("Wrong", [2]string{"mail:not-shown", "1"}), nil
			}
		}
		return "[]", nil
	}
	return g.fakeGen.Generate(ctx, system, user, session)
}

// took returns the subjects of each call since the last took.
func (g *mailLimitGen) took() []string {
	seen := g.seen
	g.seen = nil
	return seen
}

type mailLimitRig struct {
	t   *testing.T
	db  *db.DB
	gen *mailLimitGen
	p   *Pipeline
	ts  map[string]int64 // subject → unix time of its only message
}

// newMailLimitRig gives account 1 a thread with one message per subject, a
// minute apart. They share one call.
func newMailLimitRig(t *testing.T, subjects ...string) *mailLimitRig {
	t.Helper()
	d := newTestDB(t)
	seedWorkspaceRow(t, d)
	r := &mailLimitRig{t: t, db: d, gen: &mailLimitGen{bad: map[string]error{}}, ts: map[string]int64{}}
	for i, s := range subjects {
		r.seed(1, s, "m-"+s, i*60)
	}
	cfg := gmailPipelineConfig()
	cfg.BatchMaxChannels = 20
	r.p = NewPipeline(d, newTestVault(t), r.gen, cfg, t.Logf)
	return r
}

func (r *mailLimitRig) seed(account int64, subject, id string, offsetSeconds int) {
	r.t.Helper()
	iso, unix := gmailMsgTime(offsetSeconds)
	seedGmailMessageForAccount(r.t, r.db, account, id, "thr-"+subject, "a@example.com", "Ann", subject, "hi", iso)
	r.ts[subject] = unix
}

func (r *mailLimitRig) run() RunStats {
	r.t.Helper()
	stats, err := r.p.Run(context.Background())
	require.NoError(r.t, err)
	return stats
}

func (r *mailLimitRig) watermark(account int64) int64 {
	r.t.Helper()
	wm, err := r.db.MemoryGmailWatermark(account)
	require.NoError(r.t, err)
	return int64(wm)
}

// rows are the counted items as "kind item attempts".
func (r *mailLimitRig) rows() []string {
	r.t.Helper()
	rows, err := r.db.Query(`SELECT kind || ' ' || item || ' ' || attempts FROM ai_local_state
		WHERE tag = 'memory.extract_email_episodes' AND kind != 'waiting' ORDER BY 1`)
	require.NoError(r.t, err)
	defer rows.Close()
	var out []string
	for rows.Next() {
		var row string
		require.NoError(r.t, rows.Scan(&row))
		out = append(out, row)
	}
	require.NoError(r.t, rows.Err())
	return out
}

func badReply() error { return &localonly.ItemError{Kind: localonly.BadReply, Sent: true} }

func TestMemory04_LocalMailThreadSkippedAfterThree(t *testing.T) {
	r := newMailLimitRig(t, "alpha", "beta", "poison", "gamma")
	r.gen.bad["poison"] = badReply()

	stats := r.run()
	assert.Equal(t, []string{"alpha beta poison gamma", "alpha beta", "poison gamma", "poison", "gamma"}, r.gen.took())
	assert.Equal(t, 1, stats.GmailThreadsFailed, "a halved batch blames no thread")
	assert.Equal(t, []string{"failing 1:thr-poison@m-poison 1"}, r.rows(), "halving counts it once")
	assert.Equal(t, r.ts["beta"], r.watermark(1))

	r.run()
	assert.Equal(t, []string{"poison", "gamma"}, r.gen.took(), "a thread that failed goes alone")
	assert.Equal(t, r.ts["beta"], r.watermark(1))

	r.run()
	assert.Equal(t, []string{"skipped 1:thr-poison@m-poison 3"}, r.rows())
	assert.Equal(t, r.ts["gamma"], r.watermark(1))

	r.gen.took()
	r.run()
	assert.Empty(t, r.gen.took(), "the skipped thread is not sent again")
}

func TestMemory04_CloudMailFailureStillFreezes(t *testing.T) {
	r := newMailLimitRig(t, "alpha", "poison")
	r.gen.cloud = true
	r.gen.bad["poison"] = errors.New("the reply is not JSON")
	for range 5 {
		assert.Equal(t, 2, r.run().GmailThreadsFailed)
	}
	assert.Equal(t, slices.Repeat([]string{"alpha poison"}, 5), r.gen.took(), "a cloud batch is not split")
	assert.Empty(t, r.rows())
	assert.Zero(t, r.watermark(1))
}

func TestMemory04_DeadlineIsNoFailedAttempt(t *testing.T) {
	r := newMailLimitRig(t, "alpha", "poison")
	r.gen.bad["poison"] = fmt.Errorf("model: %w", context.DeadlineExceeded)
	for range 4 {
		r.run()
	}
	assert.Empty(t, r.rows())
	assert.Zero(t, r.watermark(1))
}

func TestMemory04_SkippedThreadWithNewMailIsTriedAgain(t *testing.T) {
	r := newMailLimitRig(t, "poison")
	r.gen.bad["poison"] = badReply()
	for range 3 {
		r.run()
	}
	require.Equal(t, r.ts["poison"], r.watermark(1))
	r.seed(1, "poison", "m-reply", 600)
	r.gen.took()

	r.run()
	assert.Equal(t, []string{"poison"}, r.gen.took())
	assert.Equal(t, []string{"failing 1:thr-poison@m-reply 1", "skipped 1:thr-poison@m-poison 3"}, r.rows(),
		"new mail has attempts of its own")

	delete(r.gen.bad, "poison")
	r.run()
	assert.Equal(t, r.ts["poison"], r.watermark(1))
	assert.Equal(t, []string{"skipped 1:thr-poison@m-poison 3"}, r.rows(), "a success clears the count, the skip stays on record")
}

// New mail makes the thread a new item. What was counted before it goes too
// when the thread succeeds.
func TestMemory04_SuccessClearsTheThreadsEarlierCount(t *testing.T) {
	r := newMailLimitRig(t, "poison", "poison-2")
	r.gen.bad["poison"], r.gen.bad["poison-2"] = badReply(), badReply()
	r.run()
	require.Len(t, r.rows(), 2)
	r.seed(1, "poison", "m-reply", 600)
	delete(r.gen.bad, "poison")
	r.run()
	assert.Equal(t, []string{"failing 1:thr-poison-2@m-poison-2 2"}, r.rows())
}

func TestMemory04_OneAccountsSkipDoesNotMoveAnother(t *testing.T) {
	r := newMailLimitRig(t, "poison")
	// The same thread and message ids in another mailbox, and one whose id
	// starts with the first one's.
	r.seed(2, "poison", "m-poison", 0)
	r.seed(11, "poison", "m-poison", 0)
	r.gen.on = func(n int) error {
		if (n-1)%3 == 0 { // account 1 comes first in every run
			return badReply()
		}
		return errors.New("the vault is away")
	}
	for range 3 {
		r.run()
	}
	assert.Len(t, r.gen.took(), 9)
	assert.Equal(t, []string{"skipped 1:thr-poison@m-poison 3"}, r.rows())
	assert.Equal(t, r.ts["poison"], r.watermark(1))
	assert.Zero(t, r.watermark(2))
	assert.Zero(t, r.watermark(11))
}

func TestMemory04_ModelGoesAwayWhileHalvingMail(t *testing.T) {
	r := newMailLimitRig(t, "alpha", "beta", "gamma", "delta")
	r.gen.on = func(n int) error {
		switch n {
		case 1:
			return badReply()
		case 2:
			return nil
		}
		return &localonly.Waiting{Reason: localonly.ServerDown}
	}
	stats := r.run()
	assert.True(t, digest.ProviderDeferred(stats.Waits), "%v", stats.Waits)
	assert.Equal(t, []string{"alpha beta gamma delta", "alpha beta", "gamma delta"}, r.gen.took())
	assert.Zero(t, stats.GmailThreadsFailed)
	assert.Empty(t, r.rows(), "nothing is counted")
	assert.Equal(t, r.ts["beta"], r.watermark(1), "what was finished is kept")
}

// A skipped thread stays above the watermark while an earlier one still fails.
// It is passed over there, and the cloud gets it once the switch is off.
func TestMemory04_SkipWaitsForAnEarlierThread(t *testing.T) {
	r := newMailLimitRig(t, "early", "poison")
	r.gen.bad["poison"] = badReply()
	r.gen.bad["early"] = errors.New("the vault is away")
	r.p.cfg.BatchMaxChannels = 1
	for range 3 {
		r.run()
	}
	require.Equal(t, []string{"skipped 1:thr-poison@m-poison 3"}, r.rows())
	assert.Zero(t, r.watermark(1))
	r.gen.took()

	r.run()
	assert.Equal(t, []string{"early"}, r.gen.took())

	r.gen.cloud = true
	r.run()
	assert.Equal(t, []string{"early", "poison"}, r.gen.took(), "the limit is the local model's only")

	r.gen.cloud = false
	delete(r.gen.bad, "early")
	r.run()
	assert.Equal(t, r.ts["poison"], r.watermark(1))
}

// Once the switch is off, a count left over changes no cloud call.
func TestMemory04_LeftoverMailCountCostsNoCloudCall(t *testing.T) {
	r := newMailLimitRig(t, "poison", "alpha")
	r.gen.bad["poison"] = badReply()
	r.run()
	require.Len(t, r.rows(), 1)
	r.gen.took()

	r.gen.cloud = true
	delete(r.gen.bad, "poison")
	r.run()
	assert.Equal(t, []string{"poison alpha"}, r.gen.took())
	assert.Empty(t, r.rows(), "the success clears it")
}

// A thread too long for the local model is read without its older half, as
// often as it takes. The note names every message left out, and the watermark
// covers them.
func TestMemory04_LongMailThreadLosesItsOlderHalf(t *testing.T) {
	r := newMailLimitRig(t)
	for i := range 9 {
		r.seed(1, "long", fmt.Sprintf("m%d", i), i*60)
	}
	r.p.cfg.MaxWindowMessages = 8
	r.gen.fit = 3
	stats := r.run()

	require.Len(t, r.gen.calls, 3, "8, 4 and 2 messages")
	last := r.gen.calls[2]
	assert.Contains(t, last, "[note: 7 older message(s) omitted; showing the newest 2]")
	assert.Contains(t, last, "(mail:m7)")
	assert.Contains(t, last, "(mail:m8)")
	assert.NotContains(t, last, "(mail:m6)")
	assert.Empty(t, r.rows(), "a thread that fits in the end did not fail")
	assert.Zero(t, stats.GmailThreadsFailed)
	assert.Equal(t, []string{"1/1 done"}, r.steps())
	assert.Equal(t, r.ts["long"], r.watermark(1))
}

func TestMemory04_MailTooLongByItselfCountsOnceARun(t *testing.T) {
	r := newMailLimitRig(t)
	for i := range 4 {
		r.seed(1, "long", fmt.Sprintf("m%d", i), i*60)
	}
	r.gen.bad["long"] = &localonly.ItemError{Kind: localonly.TooLong}
	r.run()
	assert.Len(t, r.gen.calls, 3, "4, 2 and 1 messages")
	assert.Equal(t, []string{"failing 1:thr-long@m3 1"}, r.rows())
	r.run()
	r.run()
	assert.Equal(t, []string{"skipped 1:thr-long@m3 3"}, r.rows())
	assert.Equal(t, r.ts["long"], r.watermark(1))
}

// Only a thread that is too long is cut.
func TestMemory04_BadReplyDoesNotCutTheThread(t *testing.T) {
	r := newMailLimitRig(t)
	for i := range 4 {
		r.seed(1, "long", fmt.Sprintf("m%d", i), i*60)
	}
	r.gen.bad["long"] = badReply()
	r.run()
	assert.Len(t, r.gen.calls, 1)
	assert.Equal(t, []string{"failing 1:thr-long@m3 1"}, r.rows())
}

// A reply that cites a mail it was not shown is a failure of the local model
// at the thread.
func TestMemory04_WrongMailCitedByTheLocalModelCounts(t *testing.T) {
	r := newMailLimitRig(t, "alpha", "poison")
	r.gen.wrong = map[string]bool{"poison": true}
	r.run()
	assert.Equal(t, []string{"alpha poison", "alpha", "poison"}, r.gen.took())
	r.run()
	r.run()
	assert.Equal(t, []string{"skipped 1:thr-poison@m-poison 3"}, r.rows())
	assert.Equal(t, r.ts["poison"], r.watermark(1))
}

func TestMemory04_WrongMailCitedByTheCloudFreezes(t *testing.T) {
	for name, changing := range map[string]bool{"cloud": false, "switched off during the call": true} {
		t.Run(name, func(t *testing.T) {
			r := newMailLimitRig(t, "poison")
			r.gen.wrong = map[string]bool{"poison": true}
			r.gen.on = func(int) error {
				r.gen.cloud = true
				return nil
			}
			for range 4 {
				r.gen.cloud = !changing
				assert.Equal(t, 1, r.run().GmailThreadsFailed)
			}
			assert.Empty(t, r.rows())
			assert.Zero(t, r.watermark(1))
		})
	}
}

// Each call is a step; a batch that was never sent is none.
func TestMemory04_MailStepsOfAHalvedBatch(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want []string
	}{
		"sent":     {badReply(), []string{"1/3 error", "2/3 done", "3/3 error"}},
		"not sent": {&localonly.ItemError{Kind: localonly.TooLong}, []string{"1/2 done", "2/2 error"}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newMailLimitRig(t, "alpha", "poison")
			r.gen.bad["poison"] = tc.err
			r.run()
			assert.Equal(t, tc.want, r.steps())
			r.run()
			r.run()
			steps := r.steps()
			assert.Equal(t, "1/1 skipped", steps[len(steps)-1])
		})
	}
}

// steps are the recorded mail calls as "step/total status", oldest first.
func (r *mailLimitRig) steps() []string {
	r.t.Helper()
	rows, err := r.db.Query(`SELECT step || '/' || total || ' ' || status FROM pipeline_steps ORDER BY id`)
	require.NoError(r.t, err)
	defer rows.Close()
	var out []string
	for rows.Next() {
		var step string
		require.NoError(r.t, rows.Scan(&step))
		out = append(out, step)
	}
	require.NoError(r.t, rows.Err())
	return out
}
