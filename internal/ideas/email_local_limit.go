package ideas

import (
	"context"
	"errors"
	"maps"
	"math"
	"slices"
	"strings"

	"watchtower/internal/db"
	"watchtower/internal/localonly"
	"watchtower/internal/prompts"
)

// localMailItem names the thread in ai_local_state: its ref tag, by which an
// account purge finds it, and its newest message shown, so new mail in the
// thread has attempts of its own.
func localMailItem(mb mailbox, th emailThread) string {
	return emailThreadTag(mb, th.threadID) + "@" + th.messages[len(th.messages)-1].MessageID
}

// passedMail returns the ref tags of the threads the local model gave up on.
// A pass planned for the cloud has none: it gets every thread.
func (p *Pipeline) passedMail(local bool, mb mailbox, threads []emailThread) map[string]bool {
	passed := map[string]bool{}
	if !local {
		return passed
	}
	for _, th := range threads {
		if p.localSkipped(prompts.IdeasDigestEmail, localMailItem(mb, th)) {
			passed[emailThreadTag(mb, th.threadID)] = true
		}
	}
	return passed
}

// mailBatches splits the threads into the calls a pass starts with: one, and on
// the local model one more for each thread it failed at before. After a pass
// that was cut short once it was halved, a call holds no more threads than its
// halves did: a local call goes on past the caller's deadline, so starting with
// all of them again could use up every run. That number serves one local pass; a
// pass planned for the cloud leaves it, as it may end up waiting for this one.
func (p *Pipeline) mailBatches(local bool, mb mailbox, threads []emailThread, failing map[string]bool) [][]emailThread {
	if !local {
		return [][]emailThread{threads}
	}
	defer delete(p.mailBatch, mb)
	var batches [][]emailThread
	open := false // the last batch takes more
	for _, th := range threads {
		alone := failing[localMailItem(mb, th)]
		if last := len(batches) - 1; open && !alone && len(batches[last]) != p.mailBatch[mb] {
			batches[last] = append(batches[last], th)
			continue
		}
		batches = append(batches, []emailThread{th})
		open = !alone
	}
	return batches
}

// mineMail asks for the topics of the shown threads, in one call or, when the
// local model fails at it, in smaller ones. done holds the ref tags of the
// threads the floor may pass: passed and those mined or given up on now. With an
// error some are missing. ctx and local are the pass's plan (planFor).
func (p *Pipeline) mineMail(ctx context.Context, local bool, mb mailbox, shown []emailThread, passed map[string]bool) (topics []streamTopic, done map[string]bool, err error) {
	done = maps.Clone(passed)
	if len(shown) == 0 {
		return nil, done, nil // every thread is passed over
	}
	failing := p.localFailing(prompts.IdeasDigestEmail)
	batches := p.mailBatches(local, mb, shown, failing)

	var failed error
	largest := 0 // the largest call that worked, or may still
	for len(batches) > 0 {
		batch := batches[0]
		block, tags := renderEmailBlock(mb, batch, math.MaxInt, 0)
		got, err := p.mineStreamTopics(ctx, prompts.IdeasDigestEmail, mb.what(), block, mb.refPrefix(), tags)
		switch {
		case err != nil && !localonly.IsItemError(err):
			// Nothing more can be asked now. What was counted before is logged and
			// stored, and would hide that the work waits.
			for _, b := range batches {
				largest = max(largest, len(b))
			}
			if largest < len(shown) {
				p.rememberMailBatch(mb, largest)
			}
			return topics, done, err
		case err != nil && len(batch) > 1:
			p.logf("ideas: %s: %d threads: %v; trying less at once", mb.what(), len(batch), err)
			mid := len(batch) / 2
			batches = slices.Concat([][]emailThread{batch[:mid], batch[mid:]}, batches[1:])
			continue
		case err != nil:
			err = p.countLocalFailure(ctx, prompts.IdeasDigestEmail, localMailItem(mb, batch[0]), err)
			if err != nil {
				p.logf("ideas: %v", err)
				failed = errors.Join(failed, err)
				batches = batches[1:]
				continue
			}
		default:
			topics = append(topics, got...)
			largest = max(largest, len(batch))
			p.clearLocalMail(mb, batch, failing)
		}
		maps.Copy(done, tags)
		batches = batches[1:]
	}
	return topics, done, failed
}

func (p *Pipeline) rememberMailBatch(mb mailbox, threads int) {
	if p.mailBatch == nil {
		p.mailBatch = map[mailbox]int{}
	}
	p.mailBatch[mb] = threads
}

// clearLocalMail forgets the attempts at threads that succeeded, those counted
// before their newest mail came too.
func (p *Pipeline) clearLocalMail(mb mailbox, threads []emailThread, failing map[string]bool) {
	for item := range failing {
		if slices.ContainsFunc(threads, func(th emailThread) bool {
			return strings.HasPrefix(item, emailThreadTag(mb, th.threadID)+"@")
		}) {
			p.clearLocalFailure(prompts.IdeasDigestEmail, item)
		}
	}
}

// minedPrefix is the part of a pass with an error that may be committed: the
// window up to the first message of a thread that is not done, and the topics of
// the threads that begin in it. The later ones are mined again. The window is
// not ok when there is no such part, as after a failed cloud call.
func minedPrefix(mb mailbox, msgs []db.GmailExtractMessage, threads []emailThread, done map[string]bool, topics []streamTopic) ([]streamTopic, emailWindow) {
	win := renderedEmailWindow(msgs, renderedEmailMessages(mb, threads, done))
	if !win.ok {
		return nil, win
	}
	inside := map[string]bool{}
	for _, th := range threads {
		if tag := emailThreadTag(mb, th.threadID); done[tag] && th.messages[0].TSUnix <= win.maxTS {
			inside[tag] = true
		}
	}
	return validateRefs(topics, inside), win
}
