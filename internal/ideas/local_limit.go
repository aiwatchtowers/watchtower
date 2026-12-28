package ideas

import (
	"context"
	"errors"
	"fmt"
	"time"

	"watchtower/internal/digest"
	"watchtower/internal/localonly"
)

// A local model that works but cannot do one mail thread or one unit must not
// hold the ideas floors for good (IDEA-01, amendment of 2026-12-24): a failed
// input is halved down to that item, and after the item's third failure the
// floor may pass it. Only failures of the local model at the item count
// (ai_local_state, under the tag of the call); every other failure keeps the
// floor, as it always did. internal/digest/local_limit.go and
// internal/memory/gmail_local_limit.go do the same for their calls.

// errNothingShownCited: every ref of a reply is made up.
var errNothingShownCited = errors.New("the reply cites nothing it was shown")

// staysLocal reports whether a call of the tag would run on the local model now.
func (p *Pipeline) staysLocal(ctx context.Context, tag string) bool {
	return digest.StaysLocal(digest.WithSource(ctx, tag), p.generator)
}

// planFor decides once where the calls of the tag are to run (digest.PlanFor):
// their input is made for local, and they get the context returned.
func (p *Pipeline) planFor(ctx context.Context, tag string) (planned context.Context, local bool) {
	return digest.PlanFor(ctx, p.generator, tag)
}

// localBadReply turns err, a reply that cannot be used, into a failure of the
// local model when it gave the reply. Nothing in the reply names who did, so the
// setting is read on both sides of the call (local is the one before): a change
// during it counts nothing.
func (p *Pipeline) localBadReply(ctx context.Context, tag string, local bool, err error) error {
	if !local || !p.staysLocal(ctx, tag) {
		return err
	}
	return &localonly.ItemError{Kind: localonly.BadReply, Cause: err, Sent: true}
}

func tooLongForLocal(err error) bool {
	var item *localonly.ItemError
	return errors.As(err, &item) && item.Kind == localonly.TooLong
}

// localFailing returns the tag's items an earlier run counted a failure of.
func (p *Pipeline) localFailing(tag string) map[string]bool {
	items, err := p.db.LocalFailing(tag)
	if err != nil {
		p.logf("ideas: %v", err)
	}
	failing := make(map[string]bool, len(items))
	for _, item := range items {
		failing[item] = true
	}
	return failing
}

func (p *Pipeline) localSkipped(tag, item string) bool {
	skipped, err := p.db.IsLocalSkipped(tag, item)
	if err != nil {
		p.logf("ideas: %v", err)
	}
	return skipped
}

func (p *Pipeline) clearLocalFailure(tag, item string) {
	if err := p.db.ClearLocalState(tag, item); err != nil {
		p.logf("ideas: %v", err)
	}
}

// countLocalFailure counts err, a failure of the local model at one item. It
// returns nil when this was the last attempt and the item is passed over, else
// the error the run reports. Nothing counts once the source may leave this Mac:
// the cloud gets the item in the next run.
func (p *Pipeline) countLocalFailure(ctx context.Context, tag, item string, err error) error {
	retry := fmt.Errorf("%s: %w (%w)", item, err, digest.ErrLocalRetry)
	if !p.staysLocal(ctx, tag) {
		return retry
	}
	attempts, skipped, recordErr := p.db.RecordLocalFailure(tag, item, time.Now())
	if recordErr != nil {
		return errors.Join(retry, recordErr)
	}
	if !skipped {
		return retry
	}
	p.logf("ideas: %s: the local model failed %d times, passing it over: %v", item, attempts, err)
	return nil
}
