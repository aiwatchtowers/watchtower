package ideas

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"regexp"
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

// limitGen is a local model that finds one idea in every thread or unit it is
// shown. They are named by the last part of their ref, <source>:<account>:thr-<name>.
type limitGen struct {
	cloud  bool                 // the calls do not stay on this Mac
	bad    map[string]error     // name → the error of any call that shows it
	on     func(call int) error // may fail a call, or change the generator
	fit    int                  // the longest user message in bytes, 0 for any
	invent bool                 // cite refs that were not shown
	attach int64                // attach every unit to this idea in place of a new one
	most   int                  // the most threads or units it can do at once, 0 for any
	users  []string
	seen   []string
}

var shownRef = regexp.MustCompile(`(?:gmail|imap):\d+:thr-(\w+)|imap:\d+:1-(\d+)|C\d+\|(\d+)\.1`)

func (g *limitGen) StaysLocal(ctx context.Context) bool {
	return !g.cloud && len(digest.RawSourcesFor(ctx)) > 0
}

func (g *limitGen) Generate(ctx context.Context, system, user, _ string) (string, *digest.Usage, string, error) {
	g.users = append(g.users, user)
	_, material, consolidate := strings.Cut(user, "=== NEW MATERIAL ===\n")
	if !consolidate {
		material = user
	}
	var names, refs []string
	for _, m := range shownRef.FindAllStringSubmatch(material, -1) {
		names, refs = append(names, m[1]+m[2]+m[3]), append(refs, m[0])
	}
	g.seen = append(g.seen, strings.Join(names, " "))
	if err := ctx.Err(); err != nil {
		return "", nil, "", err
	}
	if g.on != nil {
		if err := g.on(len(g.seen)); err != nil {
			return "", nil, "", err
		}
	}
	if g.fit > 0 && len(user) > g.fit {
		return "", nil, "", &localonly.ItemError{Kind: localonly.TooLong, Limit: int64(len(system)+g.fit) / 3}
	}
	if g.most > 0 && len(names) > g.most {
		return "", nil, "", badReply()
	}
	var items []string
	for i, name := range names {
		if err := g.bad[name]; err != nil {
			return "", nil, "", err
		}
		ref := refs[i]
		if g.invent {
			ref = "gmail:9:not-shown"
		}
		if consolidate && g.attach > 0 {
			items = append(items, fmt.Sprintf(`{"op":"attach_mention","idea_id":%d,"mention":{"ref":%q,"quote":"q","author":"Ann","said_at":""}}`, g.attach, ref))
		} else if consolidate {
			items = append(items, fmt.Sprintf(`{"op":"new_idea","title":%q,"essence":"e","mentions":[{"ref":%q,"quote":"q","author":"Ann","said_at":""}]}`, name, ref))
		} else {
			items = append(items, fmt.Sprintf(`{"title":%q,"summary":"s","ideas":[{"text":%q,"author":"Ann","ref":%q}],"decisions":[]}`, name, name, ref))
		}
	}
	key := "topics"
	if consolidate {
		key = "ops"
	}
	return fmt.Sprintf(`{%q:[%s]}`, key, strings.Join(items, ",")), nil, "", nil
}

// took returns what each call since the last took was shown.
func (g *limitGen) took() []string {
	seen := g.seen
	g.seen = nil
	return seen
}

func badReply() error { return &localonly.ItemError{Kind: localonly.BadReply, Sent: true} }
func tooLong() error  { return &localonly.ItemError{Kind: localonly.TooLong} }

// localRows are the counted items of a tag as "kind item attempts".
func localRows(t *testing.T, d *db.DB, tag string) []string {
	t.Helper()
	rows, err := d.Query(`SELECT kind || ' ' || item || ' ' || attempts FROM ai_local_state
		WHERE tag = ? AND kind != 'waiting' ORDER BY 1`, tag)
	require.NoError(t, err)
	defer rows.Close()
	var out []string
	for rows.Next() {
		var row string
		require.NoError(t, rows.Scan(&row))
		out = append(out, row)
	}
	require.NoError(t, rows.Err())
	return out
}

type mailRig struct {
	t    *testing.T
	d    *db.DB
	gen  *limitGen
	p    *Pipeline
	acct int64
	base int64
	log  bytes.Buffer
}

// newMailRig gives account 1 one thread per name, one message each, a minute
// apart from minute 1 on. The floor is at minute 0.
func newMailRig(t *testing.T, names ...string) *mailRig {
	t.Helper()
	r := &mailRig{t: t, d: newTestDB(t), gen: &limitGen{bad: map[string]error{}},
		base: time.Now().Add(-24 * time.Hour).Truncate(time.Minute).Unix()}
	r.acct = seedGoogleAccount(t, r.d, float64(time.Now().Unix()))
	setIdeasEmailFloorRaw(t, r.d, r.acct, float64(r.base))
	for i, name := range names {
		r.seed(name, "m-"+name, i+1)
	}
	r.p = New(r.d, testCfg(), r.gen, log.New(&r.log, "", 0))
	return r
}

func (r *mailRig) seed(name, id string, minute int) {
	r.t.Helper()
	seedGmailMessageIdeas(r.t, r.d, r.acct, id, "thr-"+name, "ann@example.com", "Ann", "Subject "+name, "body",
		time.Unix(r.base+int64(minute)*60, 0).UTC().Format(time.RFC3339))
}

func (r *mailRig) run() error { return r.p.runEmailDigests(context.Background()) }

// floor is the mailbox's floor in minutes.
func (r *mailRig) floor() int {
	r.t.Helper()
	f, err := r.d.IdeasEmailFloor(r.acct)
	require.NoError(r.t, err)
	return int(int64(f)-r.base) / 60
}

func (r *mailRig) rows() []string { return localRows(r.t, r.d, "ideas.digest_email") }

// digests are the titles of each stored stream digest, oldest first.
func (r *mailRig) digests() []string {
	r.t.Helper()
	return streamTitles(r.t, r.d)
}

func streamTitles(t *testing.T, d *db.DB) []string {
	t.Helper()
	rows, err := d.ListStreamDigestsAfter(0, "")
	require.NoError(t, err)
	var out []string
	for _, row := range rows {
		var titles []string
		for _, m := range regexp.MustCompile(`"title":"(\w+)"`).FindAllStringSubmatch(row.TopicsJSON, -1) {
			titles = append(titles, m[1])
		}
		out = append(out, strings.Join(titles, " "))
	}
	return out
}

func TestIdeas01_LocalMailThreadSkippedAfterThree(t *testing.T) {
	r := newMailRig(t, "alpha", "beta", "poison", "gamma")
	r.gen.bad["poison"] = badReply()

	err := r.run()
	require.ErrorIs(t, err, digest.ErrLocalRetry)
	assert.Equal(t, []string{"alpha beta poison gamma", "alpha beta", "poison gamma", "poison", "gamma"}, r.gen.took())
	item := fmt.Sprintf("gmail:%d:thr-poison@m-poison", r.acct)
	assert.Equal(t, []string{"failing " + item + " 1"}, r.rows(), "halving counts it once")
	assert.Equal(t, 2, r.floor(), "what was mined before the thread is done")
	assert.Equal(t, []string{"alpha beta"}, r.digests())

	require.Error(t, r.run())
	assert.Equal(t, []string{"poison", "gamma"}, r.gen.took(), "a thread that failed goes alone")
	assert.Equal(t, 2, r.floor())

	require.NoError(t, r.run(), "passed over")
	assert.Equal(t, []string{"skipped " + item + " 3"}, r.rows())
	assert.Equal(t, 4, r.floor())
	assert.Equal(t, []string{"alpha beta", "gamma"}, r.digests(), "both good neighbours land, once")
	assert.Contains(t, r.log.String(), "failed 3 times")
	assert.NotContains(t, r.log.String(), "Subject")

	r.gen.took()
	require.NoError(t, r.run())
	assert.Empty(t, r.gen.took())
}

// routedLimitGen is limitGen behind provider routing: passes keep extraction
// windows then, and the commit of a window moves the floor.
type routedLimitGen struct{ *limitGen }

func (routedLimitGen) RoutingPreflight(context.Context) error { return nil }

// The part committed next to a failed thread completes a window that ends
// there, never the whole one.
func TestIdeas01_RoutedMailThreadSkippedAfterThree(t *testing.T) {
	r := newMailRig(t, "alpha", "beta", "poison", "gamma")
	r.p.generator = routedLimitGen{r.gen}
	require.True(t, digest.RoutingEnabled(r.p.generator))
	r.gen.bad["poison"] = badReply()
	for range 2 {
		require.ErrorIs(t, r.run(), digest.ErrLocalRetry)
		assert.Equal(t, 2, r.floor())
		assert.Equal(t, []string{"alpha beta"}, r.digests())
	}
	require.NoError(t, r.run())
	assert.Equal(t, 4, r.floor())
	assert.Equal(t, []string{"alpha beta", "gamma"}, r.digests())
	assert.Equal(t, []string{fmt.Sprintf("skipped gmail:%d:thr-poison@m-poison 3", r.acct)}, r.rows())
}

func TestIdeas01_LocalImapMessageSkippedAfterThree(t *testing.T) {
	d := newTestDB(t)
	base := time.Now().Add(-time.Hour).Truncate(time.Second)
	acct := seedImapMailbox(t, d)
	require.NoError(t, d.SetIdeasImapFloor(acct, float64(base.Unix())))
	seedImapMessage(t, d, acct, 7, "Poison", "body", base.Add(10*time.Second))
	seedImapMessage(t, d, acct, 8, "Good", "body", base.Add(20*time.Second))
	p := New(d, testCfg(), &limitGen{bad: map[string]error{"7": badReply()}}, testLogger())
	for range 2 {
		require.Error(t, p.runEmailDigests(context.Background()))
	}
	require.NoError(t, p.runEmailDigests(context.Background()))
	assert.Equal(t, []string{fmt.Sprintf("skipped %s@1-7 3", imapTag(acct, 7))}, localRows(t, d, "ideas.digest_email"))
	floor, err := d.IdeasImapFloor(acct)
	require.NoError(t, err)
	assert.InDelta(t, float64(base.Unix()+20), floor, 0)
	assert.Equal(t, []string{"8"}, streamTitles(t, d))
}

// Halves of one list are asked separately and stored as one digest.
func TestIdeas01_HalvesCommitOneFloor(t *testing.T) {
	r := newMailRig(t, "a", "b", "c", "d")
	r.gen.on = func(call int) error {
		assert.Zero(t, r.floor(), "nothing is committed between the halves")
		if call == 1 {
			return tooLong()
		}
		return nil
	}
	require.NoError(t, r.run())
	assert.Equal(t, []string{"a b c d", "a b", "c d"}, r.gen.took())
	assert.Equal(t, []string{"a b c d"}, r.digests())
	assert.Equal(t, 4, r.floor())
	assert.Empty(t, r.rows(), "nothing failed")
}

func TestIdeas01_CloudFailureStillKeepsTheFloor(t *testing.T) {
	r := newMailRig(t, "alpha", "poison")
	r.gen.cloud = true
	r.gen.bad["poison"] = errors.New("the reply is not JSON")
	for range 5 {
		err := r.run()
		require.Error(t, err)
		assert.NotErrorIs(t, err, digest.ErrLocalRetry)
	}
	assert.Equal(t, slices.Repeat([]string{"alpha poison"}, 5), r.gen.took(), "a cloud call is not halved")
	assert.Empty(t, r.rows())
	assert.Zero(t, r.floor())
}

// A window the budget cut reaches the cloud exactly as rendered.
func TestIdeas01_CloudMailPromptUnchanged(t *testing.T) {
	r := newMailRig(t, "a", "b", "c")
	r.gen.cloud = true
	msgs, err := r.d.ListGmailThreadsForExtract(r.acct, float64(r.base), 0, 500)
	require.NoError(t, err)
	full, _ := renderEmailBlock(gmailBox(r.acct), groupThreads(msgs), math.MaxInt, 0)
	r.p.cfg = testCfgWithBudget(len(full) - 1)
	want, _ := renderEmailBlock(gmailBox(r.acct), groupThreads(msgs), len(full)-1, 0)
	require.NoError(t, r.run())
	assert.Equal(t, []string{want}, r.gen.users)
	assert.Equal(t, []string{"a b"}, r.gen.took())
}

// The Jira pass shares the call with the mail pass. Its text is not kept on this
// Mac, so its calls go to the cloud and keep today's all or nothing.
func TestIdeas01_JiraPassUnchanged(t *testing.T) {
	d := newTestDB(t)
	acct := seedJiraAccount(t, d)
	from := time.Now().Add(-24 * time.Hour)
	setIdeasJiraFloorRaw(t, d, acct, db.FormatJiraTime(from))
	for i := range 2 {
		seedJiraIssueIdeas(t, d, acct, fmt.Sprintf("WT-%d", i+1), "WT", "issue", "Open", "new", "body",
			db.FormatJiraTime(from.Add(time.Duration(i+1)*time.Hour)))
	}
	before, err := d.IdeasJiraFloor(acct)
	require.NoError(t, err)
	gen := &limitGen{on: func(int) error { return errors.New("the reply is not JSON") }}
	p := New(d, testCfg(), gen, testLogger())
	for range 4 {
		err := p.runJiraDigests(context.Background(), time.Time{})
		require.Error(t, err)
		assert.NotErrorIs(t, err, digest.ErrLocalRetry)
	}
	assert.Len(t, gen.users, 4, "one call a run, never halved")
	assert.Empty(t, localRows(t, d, "ideas.digest_jira"))
	after, err := d.IdeasJiraFloor(acct)
	require.NoError(t, err)
	assert.Equal(t, before, after)

	gen.on = nil
	gen.invent = true
	require.NoError(t, p.runJiraDigests(context.Background(), time.Time{}))
	after, err = d.IdeasJiraFloor(acct)
	require.NoError(t, err)
	assert.NotEqual(t, before, after)
}

// Nothing counts unless the local model failed at the thread.
func TestIdeas01_MailWaitAndDeadlineCountNothing(t *testing.T) {
	for name, failure := range map[string]error{
		"waiting":  &localonly.Waiting{Reason: localonly.ServerDown},
		"deadline": context.DeadlineExceeded,
	} {
		t.Run(name, func(t *testing.T) {
			r := newMailRig(t, "alpha")
			r.gen.on = func(int) error { return failure }
			for range 4 {
				require.ErrorIs(t, r.run(), failure)
			}
			assert.Empty(t, r.rows())
			assert.Zero(t, r.floor())
		})
	}
}

// The model goes away after the first half: that half is kept, and the wait is
// what the run reports, also beside a counted failure.
func TestIdeas01_ModelGoesAwayWhileHalvingMail(t *testing.T) {
	r := newMailRig(t, "a", "poison", "c", "d")
	r.gen.bad["poison"] = badReply()
	r.gen.on = func(call int) error {
		if call == 5 { // all, "a poison", "a", "poison", then "c d"
			return &localonly.Waiting{Reason: localonly.OnBattery}
		}
		return nil
	}
	err := r.run()
	assert.True(t, digest.ProviderDeferred(err), "%v", err)
	assert.Equal(t, []string{"a poison c d", "a poison", "a", "poison", "c d"}, r.gen.took())
	assert.Equal(t, 1, r.floor())
	assert.Equal(t, []string{"a"}, r.digests())
	assert.Len(t, r.rows(), 1)
}

// A local call goes on past the caller's deadline. The next run starts with the
// smaller part instead of failing at the whole list again.
func TestIdeas01_MailCutShortStartsSmaller(t *testing.T) {
	r := newMailRig(t, "a", "b", "c", "d")
	ctx, cancel := context.WithCancel(context.Background())
	r.gen.on = func(int) error {
		cancel()
		return badReply()
	}
	require.ErrorIs(t, r.p.runEmailDigests(ctx), context.Canceled)
	r.gen.took()

	ctx, cancel = context.WithCancel(context.Background())
	r.gen.on = func(int) error {
		cancel()
		return nil
	}
	require.ErrorIs(t, r.p.runEmailDigests(ctx), context.Canceled)
	assert.Equal(t, []string{"a b", "c d"}, r.gen.took())
	assert.Equal(t, 2, r.floor(), "the half that was mined is kept")

	r.gen.on = nil
	require.NoError(t, r.run())
	require.NoError(t, r.run())
	assert.Equal(t, []string{"c d"}, r.gen.took())
	assert.Equal(t, []string{"a b", "c d"}, r.digests())
}

// The switch goes off during the third failure: nothing is counted, and the
// cloud gets the thread in the next run.
func TestIdeas01_SwitchOffDuringTheThirdFailureSkipsNothing(t *testing.T) {
	r := newMailRig(t, "poison")
	r.gen.bad["poison"] = badReply()
	require.Error(t, r.run())
	require.Error(t, r.run())
	r.gen.on = func(int) error {
		r.gen.cloud = true
		return nil
	}
	require.Error(t, r.run())
	assert.Equal(t, []string{fmt.Sprintf("failing gmail:%d:thr-poison@m-poison 2", r.acct)}, r.rows())
	assert.Zero(t, r.floor())

	delete(r.gen.bad, "poison")
	require.NoError(t, r.run())
	assert.Equal(t, 1, r.floor())
	assert.Empty(t, r.rows(), "the success clears it")
}

// A thread skipped while another one holds the floor is the cloud's once mail
// may leave this Mac.
func TestIdeas01_SkippedThreadGoesToTheCloudWhenUnticked(t *testing.T) {
	r := newMailRig(t, "early", "poison")
	r.gen.bad["poison"] = badReply()
	require.Error(t, r.run())
	require.Error(t, r.run())
	r.seed("older", "m-older", 0) // below the floor: not read
	r.gen.bad["early"] = badReply()
	setIdeasEmailFloorRaw(t, r.d, r.acct, float64(r.base))
	require.Error(t, r.run())
	require.Contains(t, r.rows(), fmt.Sprintf("skipped gmail:%d:thr-poison@m-poison 3", r.acct))
	r.gen.took()

	require.Error(t, r.run())
	assert.Equal(t, []string{"early"}, r.gen.took())

	r.gen.cloud = true
	clear(r.gen.bad)
	require.NoError(t, r.run())
	assert.Equal(t, []string{"early poison"}, r.gen.took())
}

// New mail in a skipped thread is a new item.
func TestIdeas01_SkippedThreadWithNewMailIsTriedAgain(t *testing.T) {
	r := newMailRig(t, "poison")
	r.gen.bad["poison"] = badReply()
	require.Error(t, r.run())
	require.Error(t, r.run())
	require.NoError(t, r.run())
	r.gen.took()
	delete(r.gen.bad, "poison")
	r.seed("poison", "m-newer", 5)
	require.NoError(t, r.run())
	assert.Equal(t, []string{"poison"}, r.gen.took())
	assert.Equal(t, 5, r.floor())
}

// A thread too long by itself is not shortened: it counts like any failure,
// once a run.
func TestIdeas01_MailThreadTooLongByItselfIsSkipped(t *testing.T) {
	r := newMailRig(t, "long")
	r.gen.bad["long"] = tooLong()
	require.Error(t, r.run())
	require.Error(t, r.run())
	require.NoError(t, r.run())
	assert.Equal(t, []string{"long", "long", "long"}, r.gen.took())
	assert.Equal(t, 1, r.floor())
}

// A local reply whose every citation is made up counts; the cloud's is dropped
// and the window is done, as before.
func TestIdeas01_InventedMailRefsCountForTheLocalModelOnly(t *testing.T) {
	r := newMailRig(t, "alpha")
	r.gen.invent = true
	require.Error(t, r.run())
	assert.Len(t, r.rows(), 1)
	assert.Zero(t, r.floor())

	cloud := newMailRig(t, "alpha")
	cloud.gen.invent, cloud.gen.cloud = true, true
	require.NoError(t, cloud.run())
	assert.Empty(t, cloud.rows())
	assert.Equal(t, 1, cloud.floor())
}

// Threads of one second are one group for the floor: a failed one holds all of
// them, a skipped one holds none.
func TestIdeas01_LocalFailureInsideOneSecond(t *testing.T) {
	r := newMailRig(t)
	for _, name := range []string{"a", "poison", "c"} {
		r.seed(name, "m-"+name, 1)
	}
	r.p.cfg = testCfgWithBudget(1) // the boundary group is drained past the budget
	r.gen.bad["poison"] = badReply()
	for range 2 {
		require.Error(t, r.run())
		assert.Zero(t, r.floor())
		assert.Empty(t, r.digests())
	}
	require.NoError(t, r.run())
	assert.Equal(t, 1, r.floor())
	assert.Equal(t, []string{"a c"}, r.digests())
}

// One run of a backfill repeats its passes until nothing moves; a thread still
// gets one attempt in it.
func TestIdeas01_BackfillCountsOneAttemptARun(t *testing.T) {
	r := newMailRig(t, "alpha", "poison", "gamma")
	r.gen.bad["poison"] = badReply()
	from, to := time.Unix(r.base, 0), time.Now()
	for run := 1; run <= 2; run++ {
		_, err := r.p.Backfill(context.Background(), from, to, nil)
		require.Error(t, err)
		assert.Equal(t, []string{fmt.Sprintf("failing gmail:%d:thr-poison@m-poison %d", r.acct, run)}, r.rows())
		assert.Empty(t, r.digests(), "the next run starts at from again: a part stored now would be stored twice")
	}
	_, err := r.p.Backfill(context.Background(), from, to, nil)
	require.NoError(t, err)
	assert.Equal(t, 3, r.floor())
	assert.Equal(t, []string{"alpha gamma"}, r.digests())

	b := newMailRig(t, "alpha", "poison")
	b.gen.bad["poison"] = badReply()
	reached, complete, err := b.p.BackfillEmail(context.Background(), b.acct, time.Unix(b.base, 0), to)
	require.ErrorIs(t, err, digest.ErrLocalRetry)
	assert.False(t, complete)
	assert.Equal(t, b.base+60, reached.Unix(), "a retry starts at the thread that failed")
}
