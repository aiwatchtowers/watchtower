package memory

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/llmusage"
)

// gmailPipelineConfig is pipelineTestConfig with the Gmail memory source ON.
func gmailPipelineConfig() config.MemoryConfig {
	cfg := pipelineTestConfig()
	cfg.Sources.Gmail = true
	return cfg
}

// gmailMsgTime renders an RFC3339 internal_date offsetSeconds after an hour ago
// and returns it alongside its whole-second unix value (what strftime yields).
// gmailTestBase is captured once so two gmailMsgTime calls in one test can
// never straddle a wall-clock second (a 1s watermark delta flaked under load).
var gmailTestBase = time.Now().Add(-time.Hour).UTC().Truncate(time.Second)

func gmailMsgTime(offsetSeconds int) (iso string, unix int64) {
	t := gmailTestBase.Add(time.Duration(offsetSeconds) * time.Second)
	return t.Format(time.RFC3339), t.Unix()
}

// emailEpisodeJSON renders a one-episode extractor reply with the given
// mail:<id> refs (each pair is {channel_id, ts}).
func emailEpisodeJSON(title string, refs ...[2]string) string {
	var rb strings.Builder
	for i, r := range refs {
		if i > 0 {
			rb.WriteString(", ")
		}
		fmt.Fprintf(&rb, `{"channel_id": %q, "ts": %q}`, r[0], r[1])
	}
	return fmt.Sprintf(`[{"title": %q, "story": "An email thread.", "outcome": "resolved",
		"participants": ["a@example.com", "b@example.com"],
		"refs": [%s], "entity_hints": []}]`, title, rb.String())
}

// TestGmailExtract_ThreadBecomesOneEpisode: a two-message thread becomes one
// episode with two mail: refs; the refs validate through the registry; the
// Gmail watermark advances to the newest thread message.
func TestGmailExtract_ThreadBecomesOneEpisode(t *testing.T) {
	v, d := newTestVault(t), newTestDB(t)
	seedWorkspaceRow(t, d)
	iso1, u1 := gmailMsgTime(0)
	iso2, u2 := gmailMsgTime(60)
	seedGmailMessage(t, d, "m1", "thr-1", "a@example.com", "Ann", "Budget review", "Can we cut costs?", iso1)
	seedGmailMessage(t, d, "m2", "thr-1", "b@example.com", "Bob", "Re: Budget review", "Yes, done.", iso2)

	gen := &fakeGen{
		usage: digest.Usage{Model: "haiku", Tokens: llmusage.Tokens{Input: 100, Output: 20, CacheRead: 50}},
		reply: func(string) (string, error) {
			return emailEpisodeJSON("Budget cut agreed",
				[2]string{"mail:m1", fmt.Sprintf("%d", u1)},
				[2]string{"mail:m2", fmt.Sprintf("%d", u2)}), nil
		},
	}
	p := NewPipeline(d, v, gen, gmailPipelineConfig(), t.Logf)

	stats, err := p.Run(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 1, stats.GmailEpisodes)
	assert.Zero(t, stats.GmailThreadsFailed)

	// Episode in the vault with both mail refs.
	var epBody string
	nodes, err := d.ListMemoryNodes()
	require.NoError(t, err)
	for _, n := range nodes {
		if n.Type == "episode" {
			node, rerr := v.ReadNode(n.ID)
			require.NoError(t, rerr)
			epBody = node.Body
		}
	}
	assert.Contains(t, epBody, "mail:m1")
	assert.Contains(t, epBody, "mail:m2")

	wm, err := d.MemoryGmailWatermark(gmailTestAccountID)
	require.NoError(t, err)
	assert.Equal(t, float64(u2), wm, "watermark at the newest thread message")

	// The Slack extraction watermark is untouched.
	slackWM, err := d.MemoryWatermark()
	require.NoError(t, err)
	assert.Zero(t, slackWM)
}

// TestGmailExtract_LogsNoWordsOfTheMail: whether the batch failed or was written
// with a hint unresolved, the log and the vault history hold ids and counts,
// never a subject or the words the model took from the mail.
func TestGmailExtract_LogsNoWordsOfTheMail(t *testing.T) {
	iso, unix := gmailMsgTime(0)
	reply := strings.Replace(emailEpisodeJSON("Budget cut", [2]string{"mail:m1", fmt.Sprint(unix)}),
		`"entity_hints": []`, `"entity_hints": ["zzhint"]`, 1)
	for name, tc := range map[string]struct {
		reply  string
		err    error
		logged []string
	}{
		"failed":  {err: errors.New("boom"), logged: []string{"1 thread(s) of account 1: generate: boom"}},
		"written": {reply: reply, logged: []string{"1 entity hint(s) unresolved"}},
	} {
		t.Run(name, func(t *testing.T) {
			v, d := newTestVault(t), newTestDB(t)
			seedWorkspaceRow(t, d)
			seedGmailMessage(t, d, "m1", "thr-1", "a@example.com", "Ann", "zzsubject", "zzbody", iso)
			var log strings.Builder
			gen := &fakeGen{reply: func(string) (string, error) { return tc.reply, tc.err }}
			p := NewPipeline(d, v, gen, gmailPipelineConfig(), func(format string, args ...any) { fmt.Fprintf(&log, format+"\n", args...) })

			_, err := p.Run(context.Background())
			require.NoError(t, err)
			for _, line := range tc.logged {
				assert.Contains(t, log.String(), line)
			}
			assert.NotContains(t, log.String(), "zz")

			commits, err := v.repo.Log(&git.LogOptions{})
			require.NoError(t, err)
			require.NoError(t, commits.ForEach(func(c *object.Commit) error {
				assert.NotContains(t, c.Message, "zz")
				return nil
			}))
		})
	}
}

// TestGmailExtract_ExtraEpisodeForOneThreadKeepsTheOthers: a reply with two
// episodes for the first thread of a two-thread batch still extracts the second
// thread — the extra episode folds into the first thread's node instead of
// pushing the second thread's episode past a positional cap.
func TestGmailExtract_ExtraEpisodeForOneThreadKeepsTheOthers(t *testing.T) {
	v, d := newTestVault(t), newTestDB(t)
	seedWorkspaceRow(t, d)
	iso1, u1 := gmailMsgTime(0)
	iso2, u2 := gmailMsgTime(60)
	iso3, u3 := gmailMsgTime(120)
	seedGmailMessage(t, d, "m1", "thr-1", "a@example.com", "Ann", "Budget", "Q?", iso1)
	seedGmailMessage(t, d, "m2", "thr-1", "b@example.com", "Bob", "Re: Budget", "A.", iso2)
	seedGmailMessage(t, d, "m3", "thr-2", "c@example.com", "Cy", "Offsite", "When?", iso3)

	ep := func(title, ref string, ts int64) string {
		return strings.TrimSuffix(strings.TrimPrefix(emailEpisodeJSON(title, [2]string{ref, fmt.Sprintf("%d", ts)}), "["), "]")
	}
	gen := &fakeGen{usage: digest.Usage{Tokens: llmusage.Tokens{CacheRead: 1}}, reply: func(string) (string, error) {
		return "[" + ep("Budget question", "mail:m1", u1) + ", " + ep("Budget answer", "mail:m2", u2) + ", " +
			ep("Offsite date", "mail:m3", u3) + "]", nil
	}}
	cfg := gmailPipelineConfig()
	cfg.BatchMaxChannels = 2 // both threads share one extraction call
	p := NewPipeline(d, v, gen, cfg, t.Logf)

	_, err := p.Run(context.Background())
	require.NoError(t, err)
	ids := liveEpisodeNodes(t, d)
	require.Len(t, ids, 2, "one episode node per thread")
	var bodies strings.Builder
	for _, id := range ids {
		node, rerr := v.ReadNode(id)
		require.NoError(t, rerr)
		bodies.WriteString(node.Body)
	}
	assert.Contains(t, bodies.String(), "mail:m3", "the second thread's episode is not cut")
	assert.Contains(t, bodies.String(), "mail:m2", "the extra first-thread episode folds into its node")

	wm, err := d.MemoryGmailWatermark(gmailTestAccountID)
	require.NoError(t, err)
	assert.Equal(t, float64(u3), wm)
}

// TestGmailExtract_ShapeDegenerateFreezesWatermark: a zero-ref (schema-drifted)
// thread freezes the Gmail watermark for its batch while a good sibling thread
// commits (BatchMaxChannels=1 → one thread per batch). MEM-04 over threads.
func TestGmailExtract_ShapeDegenerateFreezesWatermark(t *testing.T) {
	v, d := newTestVault(t), newTestDB(t)
	seedWorkspaceRow(t, d)
	iso1, u1 := gmailMsgTime(0)
	iso2, _ := gmailMsgTime(120)
	seedGmailMessage(t, d, "m1", "thr-1", "a@example.com", "Ann", "Alpha thread", "hi", iso1)
	seedGmailMessage(t, d, "m2", "thr-2", "b@example.com", "Bob", "Beta thread", "yo", iso2)

	gen := &fakeGen{
		usage: digest.Usage{Model: "haiku", Tokens: llmusage.Tokens{Input: 100, Output: 20, CacheRead: 50}},
		reply: func(user string) (string, error) {
			if strings.Contains(user, "Beta thread") {
				return `[{"title": "degenerate", "story": "s", "outcome": null, "participants": [], "refs": [], "entity_hints": []}]`, nil
			}
			return emailEpisodeJSON("Alpha done", [2]string{"mail:m1", fmt.Sprintf("%d", u1)}), nil
		},
	}
	p := NewPipeline(d, v, gen, gmailPipelineConfig(), t.Logf)

	stats, err := p.Run(context.Background())
	require.NoError(t, err, "batch isolation: a degenerate thread never fails the run")
	assert.Equal(t, 1, stats.GmailEpisodes, "the good thread committed")
	assert.Equal(t, 1, stats.GmailThreadsFailed)

	// Watermark == thr-1's newest message, never past the failed thr-2.
	wm, err := d.MemoryGmailWatermark(gmailTestAccountID)
	require.NoError(t, err)
	assert.Equal(t, float64(u1), wm)
}

// TestGmailExtract_GateOffNoOp: with memory.sources.gmail false, no Gmail work
// happens even when gmail_messages has rows — watermark unmoved, no episodes.
func TestGmailExtract_GateOffNoOp(t *testing.T) {
	v, d := newTestVault(t), newTestDB(t)
	seedWorkspaceRow(t, d)
	iso1, _ := gmailMsgTime(0)
	seedGmailMessage(t, d, "m1", "thr-1", "a@example.com", "Ann", "Budget", "hi", iso1)

	gen := &fakeGen{reply: func(string) (string, error) {
		return "", fmt.Errorf("generator must not be called for gmail when the gate is off")
	}}
	p := NewPipeline(d, v, gen, pipelineTestConfig(), t.Logf) // gate OFF (default)

	stats, err := p.Run(context.Background())
	require.NoError(t, err)
	assert.Zero(t, stats.GmailEpisodes)

	wm, err := d.MemoryGmailWatermark(gmailTestAccountID)
	require.NoError(t, err)
	assert.Zero(t, wm, "gmail watermark unmoved when the source is dark")
}

// TestGmailExtract_MultiAccount_WatermarksAdvanceIndependently: two connected
// Gmail-enabled accounts each with their own thread at a different timestamp
// — every account's memory_gmail_last_extracted_ts advances to ITS OWN
// newest message, never coupled to the other account's (Task 9).
func TestGmailExtract_MultiAccount_WatermarksAdvanceIndependently(t *testing.T) {
	v, d := newTestVault(t), newTestDB(t)
	seedWorkspaceRow(t, d)

	const acctA, acctB = int64(1), int64(2)
	isoA, uA := gmailMsgTime(0)
	isoB, uB := gmailMsgTime(180)
	seedGmailMessageForAccount(t, d, acctA, "a1", "thr-a", "a@example.com", "Ann", "Account A thread", "hi", isoA)
	seedGmailMessageForAccount(t, d, acctB, "b1", "thr-b", "b@example.com", "Bob", "Account B thread", "yo", isoB)

	gen := &fakeGen{usage: digest.Usage{Tokens: llmusage.Tokens{CacheRead: 1}}, reply: gmailReplyFor("thread")}
	p := NewPipeline(d, v, gen, gmailPipelineConfig(), t.Logf)

	stats, err := p.Run(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 2, stats.GmailEpisodes, "one episode per account's own thread")

	wmA, err := d.MemoryGmailWatermark(acctA)
	require.NoError(t, err)
	assert.Equal(t, float64(uA), wmA, "account A's watermark trails its own newest message")

	wmB, err := d.MemoryGmailWatermark(acctB)
	require.NoError(t, err)
	assert.Equal(t, float64(uB), wmB, "account B's watermark trails its own newest message")
}

// TestGmailExtract_MultiAccount_OneAccountFailureDoesNotBlockOther: account
// B's batch fails (simulated generator error) while account A's succeeds —
// A's watermark still advances, B's stays frozen behind its failed batch, and
// the run itself never fails (per-account batch isolation, MEM-04 extended to
// the account loop).
func TestGmailExtract_MultiAccount_OneAccountFailureDoesNotBlockOther(t *testing.T) {
	v, d := newTestVault(t), newTestDB(t)
	seedWorkspaceRow(t, d)

	const acctA, acctB = int64(1), int64(2)
	isoA, uA := gmailMsgTime(0)
	isoB, _ := gmailMsgTime(180)
	seedGmailMessageForAccount(t, d, acctA, "a1", "thr-a", "a@example.com", "Ann", "Account A thread", "hi", isoA)
	seedGmailMessageForAccount(t, d, acctB, "b1", "thr-b", "b@example.com", "Bob", "Account B thread", "yo", isoB)

	gen := &fakeGen{usage: digest.Usage{Tokens: llmusage.Tokens{CacheRead: 1}}, reply: func(user string) (string, error) {
		if strings.Contains(user, "Account B thread") {
			return "", fmt.Errorf("simulated account B failure")
		}
		return gmailReplyFor("thread")(user)
	}}
	p := NewPipeline(d, v, gen, gmailPipelineConfig(), t.Logf)

	stats, err := p.Run(context.Background())
	require.NoError(t, err, "one account's batch failure never fails the run")
	assert.Equal(t, 1, stats.GmailEpisodes, "account A's episode committed")
	assert.Equal(t, 1, stats.GmailThreadsFailed, "account B's thread failed")

	wmA, err := d.MemoryGmailWatermark(acctA)
	require.NoError(t, err)
	assert.Equal(t, float64(uA), wmA, "account A's watermark advanced")

	wmB, err := d.MemoryGmailWatermark(acctB)
	require.NoError(t, err)
	assert.Zero(t, wmB, "account B's watermark never advances behind its failed batch, and A's success does not leak into it")
}

// TestGmailExtract_MultiAccount_DisabledAccountSkipped: an account whose
// gmail_enabled flag is off is skipped entirely by the extraction loop — its
// generator is never invoked and its watermark is never touched, even though
// memory.sources.gmail is on and it has messages queued.
func TestGmailExtract_MultiAccount_DisabledAccountSkipped(t *testing.T) {
	v, d := newTestVault(t), newTestDB(t)
	seedWorkspaceRow(t, d)

	const acctA, acctDisabled = int64(1), int64(2)
	isoA, uA := gmailMsgTime(0)
	isoD, _ := gmailMsgTime(60)
	seedGmailMessageForAccount(t, d, acctA, "a1", "thr-a", "a@example.com", "Ann", "Account A thread", "hi", isoA)
	seedGmailMessageForAccount(t, d, acctDisabled, "d1", "thr-d", "d@example.com", "Dan", "Disabled thread", "hi", isoD)
	_, err := d.Exec(`UPDATE google_accounts SET gmail_enabled = 0 WHERE id = ?`, acctDisabled)
	require.NoError(t, err)

	gen := &fakeGen{usage: digest.Usage{Tokens: llmusage.Tokens{CacheRead: 1}}, reply: func(user string) (string, error) {
		if strings.Contains(user, "Disabled thread") {
			return "", fmt.Errorf("gmail-disabled account must never reach the generator")
		}
		return gmailReplyFor("thread")(user)
	}}
	p := NewPipeline(d, v, gen, gmailPipelineConfig(), t.Logf)

	stats, err := p.Run(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 1, stats.GmailEpisodes, "only the enabled account's thread extracts")

	wmA, err := d.MemoryGmailWatermark(acctA)
	require.NoError(t, err)
	assert.Equal(t, float64(uA), wmA)

	wmDisabled, err := d.MemoryGmailWatermark(acctDisabled)
	require.NoError(t, err)
	assert.Zero(t, wmDisabled, "disabled account's watermark never touched")
}

// liveEpisodeNodes returns the ids of every non-tombstone episode node.
func liveEpisodeNodes(t *testing.T, d *db.DB) []string {
	t.Helper()
	nodes, err := d.ListMemoryNodes()
	require.NoError(t, err)
	var ids []string
	for _, n := range nodes {
		if n.Type == "episode" && n.Status != "tombstone" {
			ids = append(ids, n.ID)
		}
	}
	return ids
}

// gmailReplyFor returns an extractor reply referencing every mail:<id> shown in
// the user prompt — so a run that only sees the newest messages (a reply, or a
// chunk-cap straddle) refs exactly those.
func gmailReplyFor(title string) func(string) (string, error) {
	return func(user string) (string, error) {
		var refs [][2]string
		for line := range strings.SplitSeq(user, "\n") {
			_, after, ok := strings.Cut(line, "(mail:")
			if !ok {
				continue
			}
			rest := after
			id := rest[:strings.IndexByte(rest, ')')]
			tsStart := strings.IndexByte(line, '[') + 1
			ts := line[tsStart:strings.IndexByte(line, ']')]
			refs = append(refs, [2]string{"mail:" + id, ts})
		}
		if len(refs) == 0 {
			return "[]", nil
		}
		return emailEpisodeJSON(title, refs...), nil
	}
}

// TestMemory_GmailThreadIdempotent_ReplyArrives: a thread extracted in run 1,
// then a reply arrives and run 2 re-extracts it — the SAME episode node id
// survives (no duplicate), and its provenance is the UNION of both runs' refs.
func TestMemory_GmailThreadIdempotent_ReplyArrives(t *testing.T) {
	v, d := newTestVault(t), newTestDB(t)
	seedWorkspaceRow(t, d)
	iso1, _ := gmailMsgTime(0)
	iso2, _ := gmailMsgTime(60)
	seedGmailMessage(t, d, "m1", "thr-1", "a@example.com", "Ann", "Budget", "Q?", iso1)
	seedGmailMessage(t, d, "m2", "thr-1", "b@example.com", "Bob", "Re: Budget", "A.", iso2)

	gen := &fakeGen{usage: digest.Usage{Tokens: llmusage.Tokens{CacheRead: 1}}, reply: gmailReplyFor("Budget thread")}
	p := NewPipeline(d, v, gen, gmailPipelineConfig(), t.Logf)
	_, err := p.Run(context.Background())
	require.NoError(t, err)

	ids1 := liveEpisodeNodes(t, d)
	require.Len(t, ids1, 1, "one episode after run 1")
	firstID := ids1[0]

	// A reply lands with a newer internal_date (above the Gmail watermark).
	iso3, u3 := gmailMsgTime(120)
	seedGmailMessage(t, d, "m3", "thr-1", "a@example.com", "Ann", "Re: Budget", "Thanks.", iso3)

	_, err = p.Run(context.Background())
	require.NoError(t, err)

	ids2 := liveEpisodeNodes(t, d)
	require.Len(t, ids2, 1, "re-extraction UPDATES in place — no second episode")
	assert.Equal(t, firstID, ids2[0], "same node id survives the update")

	node, err := v.ReadNode(firstID)
	require.NoError(t, err)
	assert.Contains(t, node.Body, "mail:m1", "run-1 refs preserved")
	assert.Contains(t, node.Body, "mail:m2")
	assert.Contains(t, node.Body, "mail:m3", "run-2 reply ref unioned in")

	wm, err := d.MemoryGmailWatermark(gmailTestAccountID)
	require.NoError(t, err)
	assert.Equal(t, float64(u3), wm, "watermark trails the reply")
}

// TestMemory_GmailThreadIdempotent_ChunkCapStraddle: a thread whose messages are
// split across two runs by the chunk cap folds into ONE episode (same node id),
// provenance unioned — the straddle case of the thread idempotency contract.
func TestMemory_GmailThreadIdempotent_ChunkCapStraddle(t *testing.T) {
	v, d := newTestVault(t), newTestDB(t)
	seedWorkspaceRow(t, d)
	iso1, _ := gmailMsgTime(0)
	iso2, u2 := gmailMsgTime(60)
	seedGmailMessage(t, d, "m1", "thr-1", "a@example.com", "Ann", "Budget", "Q?", iso1)
	seedGmailMessage(t, d, "m2", "thr-1", "b@example.com", "Bob", "Re: Budget", "A.", iso2)

	cfg := gmailPipelineConfig()
	cfg.MaxChunkMessages = 1 // run 1 loads only m1; run 2 loads m2 (same thread)
	gen := &fakeGen{usage: digest.Usage{Tokens: llmusage.Tokens{CacheRead: 1}}, reply: gmailReplyFor("Budget thread")}
	p := NewPipeline(d, v, gen, cfg, t.Logf)

	_, err := p.Run(context.Background())
	require.NoError(t, err)
	ids1 := liveEpisodeNodes(t, d)
	require.Len(t, ids1, 1)
	firstID := ids1[0]

	_, err = p.Run(context.Background())
	require.NoError(t, err)
	ids2 := liveEpisodeNodes(t, d)
	require.Len(t, ids2, 1, "the straddling thread stays one episode")
	assert.Equal(t, firstID, ids2[0])

	node, err := v.ReadNode(firstID)
	require.NoError(t, err)
	assert.Contains(t, node.Body, "mail:m1")
	assert.Contains(t, node.Body, "mail:m2")

	wm, err := d.MemoryGmailWatermark(gmailTestAccountID)
	require.NoError(t, err)
	assert.Equal(t, float64(u2), wm)
}

// TestMemory_GmailPoisonThreadTruncated: a thread larger than the per-thread cap
// is truncated to its newest N messages, the prompt carries the truncation note,
// and extraction still succeeds.
func TestMemory_GmailPoisonThreadTruncated(t *testing.T) {
	v, d := newTestVault(t), newTestDB(t)
	seedWorkspaceRow(t, d)
	const total = 5
	for i := range total {
		iso, _ := gmailMsgTime(i * 10)
		seedGmailMessage(t, d, fmt.Sprintf("m%d", i), "thr-1", "a@example.com", "Ann", "Big thread", "line", iso)
	}

	cfg := gmailPipelineConfig()
	cfg.MaxWindowMessages = 2 // cap each thread to its newest 2 messages

	var seenPrompt string
	gen := &fakeGen{usage: digest.Usage{Tokens: llmusage.Tokens{CacheRead: 1}}, reply: func(user string) (string, error) {
		seenPrompt = user
		return gmailReplyFor("Big thread")(user)
	}}
	p := NewPipeline(d, v, gen, cfg, t.Logf)

	stats, err := p.Run(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 1, stats.GmailEpisodes, "the truncated thread still extracts")
	assert.Contains(t, seenPrompt, "older message(s) omitted", "prompt carries the truncation note")
	// Only the newest 2 messages are shown (m3, m4); m0-m2 omitted from the prompt.
	assert.Contains(t, seenPrompt, "mail:m4")
	assert.NotContains(t, seenPrompt, "mail:m0")

	// The watermark still trails EVERY loaded message (incl. the truncated older ones).
	_, uLast := gmailMsgTime((total - 1) * 10)
	wm, err := d.MemoryGmailWatermark(gmailTestAccountID)
	require.NoError(t, err)
	assert.Equal(t, float64(uLast), wm, "watermark covers the dropped older messages too")
}

// TestListGmailThreadsForExtract_BoundaryDrain: the same-second boundary is
// fully loaded even when the message limit cuts inside it, so the whole-second
// watermark never skips an unloaded same-second row.
func TestListGmailThreadsForExtract_BoundaryDrain(t *testing.T) {
	d := newTestDB(t)
	iso, _ := gmailMsgTime(0)
	// Three messages sharing one internal_date second.
	seedGmailMessage(t, d, "m1", "t1", "a@example.com", "A", "s", "b", iso)
	seedGmailMessage(t, d, "m2", "t2", "b@example.com", "B", "s", "b", iso)
	seedGmailMessage(t, d, "m3", "t3", "c@example.com", "C", "s", "b", iso)

	msgs, err := d.ListGmailThreadsForExtract(gmailTestAccountID, 0, 0, 2) // limit cuts inside the second
	require.NoError(t, err)
	assert.Len(t, msgs, 3, "boundary second drained past the limit")
}

// TestListGmailThreadsForExtract_UpperBound: a non-zero beforeTS excludes
// messages after it, and a zero beforeTS stays unbounded (parity with the
// pre-bound behavior) — rows straddling the bound prove both directions.
func TestListGmailThreadsForExtract_UpperBound(t *testing.T) {
	d := newTestDB(t)
	isoBefore, unixBefore := gmailMsgTime(0)
	isoAt, unixAt := gmailMsgTime(10)
	isoAfter, _ := gmailMsgTime(20)
	seedGmailMessage(t, d, "m1", "t1", "a@example.com", "A", "s", "b", isoBefore)
	seedGmailMessage(t, d, "m2", "t2", "b@example.com", "B", "s", "b", isoAt)
	seedGmailMessage(t, d, "m3", "t3", "c@example.com", "C", "s", "b", isoAfter)

	bounded, err := d.ListGmailThreadsForExtract(gmailTestAccountID, 0, float64(unixAt), 100)
	require.NoError(t, err)
	require.Len(t, bounded, 2, "only messages at or before the bound must return")
	assert.Equal(t, float64(unixBefore), bounded[0].TSUnix)
	assert.Equal(t, float64(unixAt), bounded[1].TSUnix)

	unbounded, err := d.ListGmailThreadsForExtract(gmailTestAccountID, 0, 0, 100)
	require.NoError(t, err)
	assert.Len(t, unbounded, 3, "a zero bound must return everything, unchanged from the pre-bound behavior")
}

// TestBuildEmailEpisodesPromptNeverStartsWithDash: the email extractor's user
// message must never open with a dash (the claude-CLI argv gotcha, same as the
// Slack extract builders).
func TestBuildEmailEpisodesPromptNeverStartsWithDash(t *testing.T) {
	thr := gmailThread{
		threadID: "t1", subject: "Budget",
		participants: []string{"Ann <a@example.com>"},
		messages:     []gmailExtractMsg{{messageID: "m1", fromName: "Ann", fromEmail: "a@example.com", tsUnix: 100, body: "hi"}},
		tsUnix:       []float64{100},
	}
	_, user := buildEmailEpisodesPrompt("%s %d", "en", []gmailThread{thr}, 1)
	assert.False(t, strings.HasPrefix(user, "-"), "email prompt must not start with '-'")
	assert.Contains(t, user, "mail:m1")
	assert.Contains(t, user, "Budget")
}
