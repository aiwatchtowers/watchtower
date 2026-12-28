package memory

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"watchtower/internal/digest"
	"watchtower/internal/localonly"
	"watchtower/internal/prompts"
)

// A local model that works but cannot do one mail thread must not stop its
// mailbox for good (MEM-04, amendment of 2026-12-24): a failed batch is halved
// down to that thread, and after the thread's third failure the watermark may
// pass it. Only failures of the local model at the thread count
// (ai_local_state, tag memory.extract_email_episodes); every other failure
// freezes the watermark, as it always did. internal/digest/local_limit.go does
// the same for channel digests.

// localMailThread is the prefix of the thread's items in ai_local_state. It
// starts with the account's id, by which an account purge finds it.
func localMailThread(accountID int64, t gmailThread) string {
	return fmt.Sprintf("%d:%s@", accountID, t.threadID)
}

// localMailItem names the thread with its newest message, so new mail in it
// has attempts of its own. Gmail's ids are hexadecimal: neither separator can
// be part of one.
func localMailItem(accountID int64, t gmailThread) string {
	return localMailThread(accountID, t) + t.messages[len(t.messages)-1].messageID
}

// localMailFailing returns the threads an earlier run counted a failure of.
func (p *Pipeline) localMailFailing() map[string]bool {
	items, err := p.db.LocalFailing(prompts.MemoryExtractEmailEpisodes)
	if err != nil {
		p.logf("memory: gmail extract: %v", err)
	}
	failing := make(map[string]bool, len(items))
	for _, item := range items {
		failing[item] = true
	}
	return failing
}

// planLocalMail applies to threads bound for the local model what earlier runs
// found out: which are passed over, and which get a batch of their own, those
// and the ones the model failed at. A run planned for the cloud has neither.
func (p *Pipeline) planLocalMail(local bool, accountID int64, threads []gmailThread, failing map[string]bool) (skipped, alone []bool) {
	skipped, alone = make([]bool, len(threads)), make([]bool, len(threads))
	if !local {
		return skipped, alone
	}
	for i, t := range threads {
		item := localMailItem(accountID, t)
		var err error
		if skipped[i], err = p.db.IsLocalSkipped(prompts.MemoryExtractEmailEpisodes, item); err != nil {
			p.logf("memory: gmail extract: %v", err)
		}
		alone[i] = skipped[i] || failing[item]
	}
	return skipped, alone
}

// planMail decides once where mail calls are to run (digest.PlanFor): their
// input is made for local, and they get the context returned.
func (p *Pipeline) planMail(ctx context.Context) (planned context.Context, local bool) {
	return digest.PlanFor(ctx, p.generator, prompts.MemoryExtractEmailEpisodes)
}

// mailStaysLocal reports whether a mail call would run on the local model now.
func (p *Pipeline) mailStaysLocal(ctx context.Context) bool {
	return digest.StaysLocal(digest.WithSource(ctx, prompts.MemoryExtractEmailEpisodes), p.generator)
}

// smallerMail returns what to ask the local model in place of the batch it
// failed at with err: its halves, or a single thread that is too long without
// the older half of its shown messages. Those never reach memory; the prompt's
// note says how many there are, and the watermark covers them. None when err is
// no failure of the local model, there is nothing smaller, or the thread would
// now go to the cloud, which can read all of it.
func (p *Pipeline) smallerMail(ctx context.Context, threads []gmailThread, idxs []int, err error) [][]int {
	if !localonly.IsItemError(err) {
		return nil
	}
	if mid := len(idxs) / 2; mid > 0 {
		return [][]int{idxs[:mid], idxs[mid:]}
	}
	t := &threads[idxs[0]]
	older := len(t.messages) / 2
	if !tooLongForLocal(err) || older == 0 || !p.mailStaysLocal(ctx) {
		return nil
	}
	if t.whole == nil {
		whole := *t
		t.whole = &whole
	}
	t.messages = t.messages[older:]
	t.truncated += older
	t.participants = distinctSenders(t.messages)
	return [][]int{idxs}
}

// readyMail makes the batch ready for its call. A shortened thread is planned
// anew: it gets its messages back for the cloud. Otherwise the context
// returned says that it is shortened, so the guard keeps it from the cloud
// should the setting change before the call; the next run reads it whole.
func (p *Pipeline) readyMail(ctx context.Context, threads []gmailThread, idxs []int) context.Context {
	t := &threads[idxs[0]] // only a thread alone in its batch is shortened
	if t.whole == nil {
		return ctx
	}
	ctx, local := p.planMail(ctx)
	if local {
		return localonly.WithShortened(ctx)
	}
	*t = *t.whole
	return ctx
}

// sentMail is the windows as the step row of the batch's call shows them: a
// shortened thread with the messages it was sent with.
func sentMail(windows []runWindow, threads []gmailThread, idxs []int) []runWindow {
	t := threads[idxs[0]]
	if t.whole == nil {
		return windows
	}
	sent := slices.Clone(windows)
	w, n := &sent[idxs[0]], len(t.messages)
	w.Messages = w.Messages[len(w.Messages)-n:]
	w.tsUnix = w.tsUnix[len(w.tsUnix)-n:]
	return sent
}

// countLocalMailFailure counts err as an attempt at the thread when it is a
// failure of the local model, and reports whether it was the last one. The
// thread's mail stays stored and searchable. Nothing counts once mail may leave
// this Mac: the cloud gets the thread in the next run. Nor has a thread failed
// that is too long and was not shortened to one message.
func (p *Pipeline) countLocalMailFailure(ctx context.Context, accountID int64, t gmailThread, err error) (skipped bool) {
	if !localonly.IsItemError(err) || !p.mailStaysLocal(ctx) || (tooLongForLocal(err) && len(t.messages) > 1) {
		return false
	}
	attempts, skipped, recordErr := p.db.RecordLocalFailure(prompts.MemoryExtractEmailEpisodes, localMailItem(accountID, t), time.Now())
	if recordErr != nil {
		p.logf("memory: gmail extract: %v", recordErr)
		return false
	}
	if skipped {
		p.logf("memory: gmail thread %s of account %d: the local model failed %d times, passing it over: %v", t.threadID, accountID, attempts, err)
	}
	return skipped
}

// clearLocalMailFailures forgets the attempts at a thread that succeeded, those
// counted before its newest mail came too.
func (p *Pipeline) clearLocalMailFailures(accountID int64, t gmailThread, failing map[string]bool) {
	for item := range failing {
		if !strings.HasPrefix(item, localMailThread(accountID, t)) {
			continue
		}
		if err := p.db.ClearLocalState(prompts.MemoryExtractEmailEpisodes, item); err != nil {
			p.logf("memory: gmail extract: %v", err)
		}
	}
}
