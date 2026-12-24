package digest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"
)

// A local model that works but cannot do one channel (too long, no usable
// reply) must not hold up the others: a failed batch is halved down to that
// channel, a window that is too long is cut (local_split.go), and after the
// third failure at the start of a window what was sent of it is passed over.
// Only failures of the local model count (ai_local_state); every other failed
// call keeps its channels due, as it always did.

// localItemTag is the tag a channel is counted under, whichever of the two
// channel digest calls failed: a batch blames no channel.
const localItemTag = "digest.channel"

// ErrLocalRetry marks a failure of the local model that the pipeline tries
// again up to a limit of its own, so the caller need not count it too.
var ErrLocalRetry = errors.New("tried again on the next run")

// localItemFailure reports whether err is a failure of the local model at one
// item (localonly.ItemError), and whether the model was given the prompt. It
// asks the error itself, as ProviderDeferred does: localonly builds on this
// package.
func localItemFailure(err error) (failed, sent bool) {
	var item localItemError
	if !errors.As(err, &item) {
		return false, false
	}
	_, sent = item.LocalItemFailure()
	return true, sent
}

// tooLongForLocal reports whether the prompt did not fit the local model.
func tooLongForLocal(err error) bool {
	var item localItemError
	if !errors.As(err, &item) {
		return false
	}
	tooLong, _ := item.LocalItemFailure()
	return tooLong
}

type localItemError interface {
	LocalItemFailure() (tooLong, sent bool)
}

func localRetry(err error) error { return fmt.Errorf("%w (%w)", err, ErrLocalRetry) }

// localItem is the channel's window in ai_local_state. It starts with the
// namespaced channel id, by which an account purge finds it. The window of a
// channel without a mark has no fixed start (it moves with the clock), so it
// is 0; a real mark never is. A backfill can open a window where the ordinary
// run does, over other messages, so its items are its own.
func (e batchEntry) localItem() string {
	since := int64(e.since)
	if e.unmarked {
		since = 0
	}
	if e.backfill {
		return fmt.Sprintf("%s@backfill:%d", e.channelID, since)
	}
	return fmt.Sprintf("%s@%d", e.channelID, since)
}

// goesAlone reports whether the entry gets a call of its own: the local model
// failed at it, or at a batch with it that was not halved.
func (p *Pipeline) goesAlone(e batchEntry) bool {
	_, alone := p.aloneThrough(e)
	return alone
}

// aloneThrough also returns where the entry is to be cut, 0 for nowhere.
func (p *Pipeline) aloneThrough(e batchEntry) (tsUnix float64, alone bool) {
	p.aloneMu.Lock()
	defer p.aloneMu.Unlock()
	tsUnix, alone = p.alone[e.localItem()]
	return tsUnix, alone
}

func (p *Pipeline) sendAlone(items ...string) {
	for _, item := range items {
		p.resumeAt(item, 0)
	}
}

// resumeAt sends the item alone the next time, cut at tsUnix when that is not
// 0; a cut known before stays.
func (p *Pipeline) resumeAt(item string, tsUnix float64) {
	p.aloneMu.Lock()
	defer p.aloneMu.Unlock()
	if p.alone == nil {
		p.alone = map[string]float64{}
	}
	if _, known := p.alone[item]; !known || tsUnix > 0 {
		p.alone[item] = tsUnix
	}
}

func (p *Pipeline) forgetAlone(item string) {
	p.aloneMu.Lock()
	defer p.aloneMu.Unlock()
	delete(p.alone, item)
}

// loadLocalFailures makes the channels an earlier run counted go alone.
func (p *Pipeline) loadLocalFailures() {
	items, err := p.db.LocalFailing(localItemTag)
	if err != nil {
		p.logger.Printf("digest: warning: %v", err)
		return
	}
	p.sendAlone(items...)
}

// planLocal applies to entries bound for the local model what earlier runs
// found out: which go alone, where they are cut, which are passed over.
func (p *Pipeline) planLocal(entries []batchEntry) []batchEntry {
	entries = p.passSkipped(entries)
	for i, e := range entries {
		through, alone := p.aloneThrough(e)
		if through > 0 {
			e = e.through(through)
		}
		e.alone = alone
		entries[i] = e
	}
	return entries
}

// passSkipped drops the windows already passed over from a history backfill.
// Its marks last one call, so a chunk that is run again would send them again;
// the receipt of stampSkipped says how far the skip went. `slack backfill`
// does send them: the owner asked for the range anew.
func (p *Pipeline) passSkipped(entries []batchEntry) []batchEntry {
	b := p.backfill
	if b == nil || b.only != nil {
		return entries
	}
	return slices.DeleteFunc(entries, func(e batchEntry) bool {
		skipped, err := p.db.IsLocalSkipped(localItemTag, e.localItem())
		if err != nil {
			p.logger.Printf("digest: warning: %v", err)
		}
		if !skipped {
			return false
		}
		receipts, err := p.db.HistoryBackfillConsidered(b.accountID, b.from, b.to)
		if err != nil {
			p.logger.Printf("digest: warning: reading how far channel %s was passed over: %v", e.channelID, err)
		}
		if receipts[e.channelID] <= e.since {
			return false
		}
		p.stampConsidered(e.channelID, receipts[e.channelID])
		return true
	})
}

// stampSkipped moves the channel's mark past an entry that is given up on.
func (p *Pipeline) stampSkipped(e batchEntry) {
	if b := p.backfill; b != nil && b.only == nil && !b.durable {
		if err := p.db.SetHistoryBackfillConsidered(b.accountID, e.channelID, b.from, b.to, e.consideredThrough); err != nil {
			p.logger.Printf("digest: warning: recording how far channel %s was passed over: %v", e.channelID, err)
		}
	}
	p.stampConsidered(e.channelID, e.consideredThrough)
}

// countLocalFailure counts err as an attempt at the entry when it is a failure
// of the local model. It returns the error the run reports: nil when this was
// the last attempt and the entry is passed over. Its messages stay stored and
// searchable, and the next ones start a window with attempts of its own.
func (p *Pipeline) countLocalFailure(e batchEntry, err error) error {
	if failed, _ := localItemFailure(err); !failed || errors.Is(err, ErrLocalRetry) {
		return err
	}
	item := e.localItem()
	attempts, skipped, recordErr := p.db.RecordLocalFailure(localItemTag, item, time.Now())
	if recordErr != nil {
		return errors.Join(err, recordErr)
	}
	if !skipped {
		cut := 0.0
		if e.behind {
			cut = e.consideredThrough // the same piece again
		}
		p.resumeAt(item, cut)
		return localRetry(err)
	}
	p.logger.Printf("digest: channel %s: the local model failed %d times, passing over %d message(s): %v",
		e.channelID, attempts, len(e.msgs), err)
	p.forgetAlone(item)
	p.stampSkipped(e)
	return nil
}

// clearLocalFailures forgets the attempts at an entry that succeeded.
func (p *Pipeline) clearLocalFailures(e batchEntry) {
	if !p.goesAlone(e) {
		return
	}
	item := e.localItem()
	if err := p.db.ClearLocalState(localItemTag, item); err != nil {
		p.logger.Printf("digest: warning: %v", err)
		return
	}
	p.forgetAlone(item)
}

// halve runs the two halves of a batch the local model failed at with cause.
// It stops when the model goes away (deferred). A half there is no call or no
// time left for is not run: a local call goes on past the caller's deadline,
// so this can be so on every run. Its channels then go alone in the next one.
func (p *Pipeline) halve(ctx context.Context, batch []batchEntry, cause error, total int, agg *batchAggregator, nowUnix float64) (deferred bool) {
	mid := len(batch) / 2
	left := 0
	for _, half := range [][]batchEntry{batch[:mid], batch[mid:]} {
		if !deferred && ctx.Err() == nil && agg.takeCall() {
			deferred = p.processEntries(ctx, half, total, agg, nowUnix)
			continue
		}
		for _, e := range half {
			p.sendAlone(e.localItem())
		}
		left += len(half)
		if deferred { // the wait is what the run reports
			agg.completed.Add(int32(len(half)))
		} else {
			p.failBatch(half, localRetry(cause), agg)
		}
	}
	if left > 0 && p.OnProgress != nil {
		p.lastStepMu.Lock()
		p.OnProgress(int(agg.completed.Load()), total, fmt.Sprintf("%d channels left for the next run", left))
		p.lastStepMu.Unlock()
	}
	return deferred
}
