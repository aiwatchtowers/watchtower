package tracks

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/localonly"
	"watchtower/internal/prompts"
)

// A batch the local model failed at is asked again at once in halves, down to
// one digest; one too long for it also by the topics of a digest. Only what
// cannot be split has failed.
// A digest gets three attempts of the local model (ai_local_state): until then
// it stays in the retry set, after the last one it is passed over and counted
// as skipped. Cloud failures keep the attempts of the retry set itself.
// internal/digest/local_limit.go does the same for channel digests.

// maxHalvingCalls is how many calls a run may spend on the parts of batches the
// local model failed at, on top of its planned batches. It is the number of
// digest's budget of calls (batchAggregator.spare). The planned batches are not
// taken off here: tracks have no cap on them, and a run must always get down to
// a digest it can charge, or the same batch would fail for ever.
const maxHalvingCalls = config.DefaultMaxBatchesPerRun

// maxTimeouts is how many calls in a row may time out on the local model before
// a run stops halving. Each has cost it the whole time of a call.
const maxTimeouts = 3

// partsAfter returns what to ask in place of a batch that failed with err, none
// when the batch has failed for good. A cloud batch is never split.
func partsAfter(err error, batch []digestEntry) [][]digestEntry {
	if tooLongForLocal(err) || localonly.IsItemError(err) && digestsWithTopics(batch) > 1 {
		return smallerBatch(batch)
	}
	return nil
}

func digestsWithTopics(batch []digestEntry) int {
	n := 0
	for _, e := range batch {
		n += len(e.withTopics(e.topics).digests)
	}
	return n
}

// smallerBatch returns what to ask the local model in place of a batch it
// failed at, none when it cannot be made smaller.
func smallerBatch(batch []digestEntry) [][]digestEntry {
	if mid := len(batch) / 2; mid > 0 {
		return [][]digestEntry{batch[:mid], batch[mid:]}
	}
	e := batch[0]
	if mid := len(e.topics) / 2; mid > 0 {
		return [][]digestEntry{{e.withTopics(e.topics[:mid])}, {e.withTopics(e.topics[mid:])}}
	}
	// The summaries of digests with no topic here are only context.
	if less := e.withTopics(e.topics); len(less.digests) > 0 && len(less.digests) < len(e.digests) {
		return [][]digestEntry{{less}}
	}
	return nil
}

// withTopics is the entry with these of its topics and the digests they are from.
func (e digestEntry) withTopics(topics []db.DigestTopic) digestEntry {
	e.topics, e.topicCount = topics, len(topics)
	e.digests = slices.DeleteFunc(slices.Clone(e.digests), func(d db.Digest) bool {
		return !slices.ContainsFunc(topics, func(t db.DigestTopic) bool { return t.DigestID == d.ID })
	})
	return e
}

// oneDigest returns the batch with only its first digest that has topics, and
// the digests left out. Nothing when it has just one.
func oneDigest(batch []digestEntry) (one []digestEntry, rest []db.Digest) {
	if digestsWithTopics(batch) < 2 {
		return nil, nil
	}
	e := batch[slices.IndexFunc(batch, func(e digestEntry) bool { return len(e.withTopics(e.topics).digests) > 0 })]
	id := e.withTopics(e.topics).digests[0].ID
	of := slices.DeleteFunc(slices.Clone(e.topics), func(t db.DigestTopic) bool { return t.DigestID != id })
	rest = slices.DeleteFunc(batchDigests(batch), func(d db.Digest) bool { return d.ID == id })
	return []digestEntry{e.withTopics(of)}, rest
}

// cutRuns is what the next run has to know when runs of the local model are
// ended before their last batch, from outside or by a wait. The Track my
// threads built-in has 15 minutes, a call may take 10: halving never gets down
// to one digest there, and a slow model never gets to the last batches.
// It is kept in memory: after a restart one run more is lost. A run that goes to
// the cloud has none (nil) and behaves as if there were nothing.
type cutRuns struct {
	oneFirst bool            // after a timeout: ask about one digest alone before anything else
	read     map[string]bool // localItem of those read meanwhile: the watermark has not moved
}

// askOneFirst puts one digest of the first batch before the batches, after a run
// that was cut off.
func (c *cutRuns) askOneFirst(batches [][]digestEntry) [][]digestEntry {
	if c == nil || !c.oneFirst || len(batches) == 0 {
		return batches
	}
	one, _ := oneDigest(batches[0])
	if one == nil {
		return batches
	}
	id := one[0].digests[0].ID
	var rest []digestEntry
	for _, e := range batches[0] {
		others := slices.DeleteFunc(slices.Clone(e.topics), func(t db.DigestTopic) bool { return t.DigestID == id })
		if len(others) > 0 {
			rest = append(rest, e.withTopics(others))
		}
	}
	return slices.Concat([][]digestEntry{one, rest}, batches[1:])
}

// withoutRead leaves out the digests read by runs that were cut off.
func (c *cutRuns) withoutRead(digests []db.Digest) []db.Digest {
	if c == nil || len(c.read) == 0 {
		return digests
	}
	return slices.DeleteFunc(digests, func(d db.Digest) bool { return c.read[localItem(d)] })
}

// remember is called at the end of a run, for the next one. A run that ended
// well moves the watermark and forgets. stillLocal is false when the source was
// unticked meanwhile: the cloud may have read the last of it.
func (c *cutRuns) remember(res trackBatchResult, err error, stillLocal bool) {
	if c == nil {
		return
	}
	if err == nil {
		*c = cutRuns{}
		return
	}
	c.oneFirst = res.aborted != nil && (c.oneFirst || res.timedOut)
	if res.aborted == nil || !stillLocal {
		return
	}
	open := map[int]bool{}
	for _, d := range slices.Concat(res.unreached, res.localFailed, res.unsplit) {
		open[d.ID] = true
	}
	if c.read == nil {
		c.read = map[string]bool{}
	}
	for _, d := range res.succeededDigests {
		if !open[d.ID] {
			c.read[localItem(d)] = true
		}
	}
}

func tooLongForLocal(err error) bool { return localKind(err) == localonly.TooLong }

// localKind is how the local model failed, empty for any other error.
func localKind(err error) localonly.ItemKind {
	var item *localonly.ItemError
	if errors.As(err, &item) {
		return item.Kind
	}
	return ""
}

// localItem is the digest in ai_local_state. It starts with the namespaced
// channel id, by which an account purge finds it. A digest made anew keeps its
// id and gets a new time, and with it attempts of its own.
func localItem(d db.Digest) string { return fmt.Sprintf("%s@%d:%s", d.ChannelID, d.ID, d.CreatedAt) }

// staysLocal reports whether a batch would run on the local model now.
func (p *Pipeline) staysLocal(ctx context.Context) bool {
	return digest.StaysLocal(digest.WithSource(ctx, prompts.TracksExtractBatch), p.generator)
}

// withoutSkipped leaves out the digests the local model gave up on. The cloud
// gets every one.
func (p *Pipeline) withoutSkipped(ctx context.Context, digests []db.Digest) []db.Digest {
	if !p.staysLocal(ctx) {
		return digests
	}
	return slices.DeleteFunc(digests, func(d db.Digest) bool {
		skipped, err := p.db.IsLocalSkipped(prompts.TracksExtractBatch, localItem(d))
		if err != nil {
			p.logger.Printf("tracks: warning: %v", err)
		}
		return skipped
	})
}

// chargeLocalFailure counts one attempt for each digest the local model failed
// at in this run, however many pieces of it failed. It does so at once: the run
// may be ended any moment. The ones with attempts left go to res.owed. Nothing
// counts once the source may leave this Mac: the cloud gets them next.
func (p *Pipeline) chargeLocalFailure(ctx context.Context, res *trackBatchResult, digests []db.Digest) {
	ctx = context.WithoutCancel(ctx)
	for _, d := range digests {
		if slices.ContainsFunc(res.localFailed, func(f db.Digest) bool { return f.ID == d.ID }) {
			continue
		}
		res.localFailed = append(res.localFailed, d)
		if p.staysLocal(ctx) {
			attempts, skipped, err := p.db.RecordLocalFailure(prompts.TracksExtractBatch, localItem(d), time.Now())
			if err != nil {
				p.logger.Printf("tracks: warning: %v", err)
			}
			if skipped {
				p.logger.Printf("tracks: digest %d of channel %s: the local model failed %d times, passing it over", d.ID, d.ChannelID, attempts)
				continue
			}
		}
		res.owed = append(res.owed, d.ID)
	}
}

// settleLocalFailures adds the digests no call was left for to res.owed,
// without an attempt, and forgets the attempts at those that succeeded.
func (p *Pipeline) settleLocalFailures(res *trackBatchResult) {
	failed := map[int]bool{}
	for _, d := range res.localFailed {
		failed[d.ID] = true
	}
	for _, d := range res.unsplit {
		if !failed[d.ID] {
			failed[d.ID] = true
			res.owed = append(res.owed, d.ID)
		}
	}

	if res.aborted != nil {
		return // a digest may have succeeded only in part
	}
	failing, err := p.db.LocalFailing(prompts.TracksExtractBatch)
	if err != nil {
		p.logger.Printf("tracks: warning: %v", err)
	}
	if len(failing) == 0 {
		return
	}
	for _, d := range res.succeededDigests {
		if item := localItem(d); !failed[d.ID] && slices.Contains(failing, item) {
			if err := p.db.ClearLocalState(prompts.TracksExtractBatch, item); err != nil {
				p.logger.Printf("tracks: warning: %v", err)
			}
		}
	}
}
