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
// channel, and after its third failure the channel's window is passed over.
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
	var item interface{ LocalItemFailure() (sent bool) }
	if !errors.As(err, &item) {
		return false, false
	}
	return true, item.LocalItemFailure()
}

func localRetry(err error) error { return fmt.Errorf("%w (%w)", err, ErrLocalRetry) }

// localItem is the channel's window in ai_local_state. It starts with the
// namespaced channel id, by which an account purge finds it. The window of a
// channel without a mark has no fixed start (it moves with the clock), so it
// is 0; a real mark never is.
func (e batchEntry) localItem() string {
	since := int64(e.since)
	if e.unmarked {
		since = 0
	}
	return fmt.Sprintf("%s@%d", e.channelID, since)
}

// goesAlone reports whether the entry gets a call of its own: the local model
// failed at it, or at a batch with it that was not halved.
func (p *Pipeline) goesAlone(e batchEntry) bool {
	p.aloneMu.Lock()
	defer p.aloneMu.Unlock()
	return p.alone[e.localItem()]
}

func (p *Pipeline) sendAlone(items ...string) {
	p.aloneMu.Lock()
	defer p.aloneMu.Unlock()
	if p.alone == nil {
		p.alone = map[string]bool{}
	}
	for _, item := range items {
		p.alone[item] = true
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

// passSkipped drops the windows already passed over from a history backfill.
// Its marks last one call, so a chunk that is run again would send them again.
// `slack backfill` does send them: the owner asked for the range anew.
func (p *Pipeline) passSkipped(entries []batchEntry) []batchEntry {
	if p.backfill == nil || p.backfill.only != nil {
		return entries
	}
	return slices.DeleteFunc(entries, func(e batchEntry) bool {
		skipped, err := p.db.IsLocalSkipped(localItemTag, e.localItem())
		if err != nil {
			p.logger.Printf("digest: warning: %v", err)
		}
		if skipped {
			p.stampConsidered(e.channelID, e.consideredThrough)
		}
		return skipped
	})
}

// countLocalFailure counts err as an attempt at the entry when it is a failure
// of the local model. It returns the error the run reports: nil when this was
// the last attempt and the entry is passed over. Its messages stay stored and
// searchable, and the next ones start a window with attempts of its own.
func (p *Pipeline) countLocalFailure(e batchEntry, err error) error {
	if failed, _ := localItemFailure(err); !failed {
		return err
	}
	item := e.localItem()
	attempts, skipped, recordErr := p.db.RecordLocalFailure(localItemTag, item, time.Now())
	if recordErr != nil {
		return errors.Join(err, recordErr)
	}
	if !skipped {
		p.sendAlone(item)
		return localRetry(err)
	}
	p.logger.Printf("digest: channel %s: the local model failed %d times, passing over %d message(s): %v",
		e.channelID, attempts, len(e.msgs), err)
	p.forgetAlone(item)
	p.stampConsidered(e.channelID, e.consideredThrough)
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
	for _, half := range [][]batchEntry{batch[:mid], batch[mid:]} {
		if !deferred && ctx.Err() == nil && agg.takeCall() {
			deferred = p.processEntries(ctx, half, total, agg, nowUnix)
			continue
		}
		for _, e := range half {
			p.sendAlone(e.localItem())
		}
		if !deferred { // else the wait is what the run reports
			p.failBatch(half, localRetry(cause), agg)
		}
	}
	return deferred
}
