package localonly

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	"watchtower/internal/config"
	"watchtower/internal/digest"
	"watchtower/internal/harness/localserver"
	"watchtower/internal/policy"
	"watchtower/internal/providers"
)

// While the local model has been missing for long enough, and the owner allowed
// it, a call of ticked data goes to Claude or Codex instead. Such a call tries
// the local model first, holds the lock of a local call, and is decided for the
// last time right before the provider gets the text (cloudSend.check).

// SentEntry is one call of ticked data given to a provider because the local
// model was missing. It holds no text.
type SentEntry struct {
	At       time.Time
	Tag      string
	Sources  []string // the ticked ones the call may hold
	Provider string
	Reason   string    // ServerDown or ModelMissing
	Outage   time.Time // Outage.Since
}

// outageErrLogged keeps the line about an unreadable outage to one a process.
var outageErrLogged atomic.Bool

// sendingOpen returns the outage because of which the call on ctx may go to the
// cloud now, with the settings ai; false when it may not. Whatever is unclear
// is a no.
func (g guard) sendingOpen(ctx context.Context, ai config.AIConfig) (Outage, bool) {
	if g.cloud == nil || isShortened(ctx) || !SendingAllowed(ai) || g.d.HostWaits() {
		return Outage{}, false
	}
	o, ok, err := g.d.Outage(ctx)
	if err != nil {
		if outageErrLogged.CompareAndSwap(false, true) {
			g.d.Logf("local model: how long it has been missing can't be read, so nothing is sent instead: %v", err)
		}
		return Outage{}, false
	}
	return o, ok && o.Open(time.Now(), localserver.Registered().ServerAddress(ai), ai.LocalOnly.Model)
}

// PlanCall lets pipelines size their work (digest.PlanCall): for the cloud, and
// marked so, while sending is open.
func (g guard) PlanCall(ctx context.Context) (planned context.Context, local bool) {
	ai, kept, err := g.keptHere(ctx)
	if err != nil || len(kept) == 0 {
		return ctx, false
	}
	if _, open := g.sendingOpen(ctx, ai); open {
		return digest.WithCloudPlan(ctx), false
	}
	return ctx, true
}

// missing is the Waiting of a call that may go to the cloud because of it, nil
// for any other error.
func (c *localCall) missing(err error) *Waiting {
	var wait *Waiting
	if !errors.As(err, &wait) || !wait.Missing {
		return nil
	}
	if _, open := c.sendingOpen(c.run, c.ai); !open {
		return nil
	}
	return wait
}

type sendKey struct{}

// cloudSend is one call of ticked data on its way to the cloud. Only the guard
// puts it on a context, for CheckLeaving to know its own send by.
type cloudSend struct {
	call *localCall
	away *Waiting // why the call cannot run here

	provider string // noted for the attempt that runs now
	noted    bool
	refused  error // the last check's no; it holds for every later attempt
	probing  bool  // CheckLeaving asks whether check is there
	reached  bool  // and it is
}

// send gives the call to the cloud. ctx ends callLimit after the lock was
// taken, the wait for a free worker and a try with the reserve included.
func (c *localCall) send(ctx context.Context, away *Waiting) (string, *digest.Usage, string, error) {
	s := &cloudSend{call: c, away: away}
	out := context.WithValue(ctx, sendKey{}, s)
	out = digest.WithProviderNote(out, func(provider string) {
		digest.NoteProvider(ctx, provider)
		s.provider, s.noted = provider, true
	})
	out = digest.WithSendCheck(out, func() error { return s.check(ctx) })
	out, markCap := digest.WithCapMark(out)

	text, usage, next, err := c.toCloud(out, c.system, c.user, c.session)
	deadline, _ := ctx.Deadline()
	switch {
	case err == nil:
		return text, usage, next, nil
	case s.refused != nil:
		return "", usage, "", s.refused
	case errors.Is(err, policy.ErrNotAllowed):
		return "", usage, "", s.forbidden(err)
	case c.run.Err() == nil && !time.Now().Before(deadline):
		if err = markCap(digest.LimitError(callLimit, err)); !digest.HitCallCap(err) {
			return "", usage, "", away // it was never sent
		}
	}
	return text, usage, next, err
}

// check is the last look before a provider gets the text, asked once for each
// attempt. It writes the list entry; a call without one is not sent.
func (s *cloudSend) check(ctx context.Context) error {
	if s.probing {
		s.reached = true
		return errProbed
	}
	if s.refused != nil {
		return s.refused
	}
	provider, noted := s.provider, s.noted
	s.noted = false // the next attempt has to name its own
	if err := digest.CheckSend(ctx); err != nil {
		return err
	}
	c := s.call
	kept, outage, err := s.stillOpen()
	if err != nil {
		return s.refuse(err)
	}
	if len(kept) == 0 {
		return nil // unticked meanwhile: a cloud call like any other
	}
	if !noted || !providers.TakesTicked(provider) {
		c.logWaiting(c.run, s.away.Reason, "the provider was not named, or takes no ticked data")
		return s.refuse(s.away)
	}
	if provider == "" {
		provider = config.DefaultAIProvider
	}
	// The call may have ended during the reads, or ends during the write. The
	// text does not go then; an entry already written stays.
	if err := ctx.Err(); err != nil {
		return err
	}
	tag, _ := digest.SourceFromContext(c.run)
	if err := c.d.RecordSent(c.run, SentEntry{
		At: time.Now(), Tag: tag, Sources: kept, Provider: provider,
		Reason: string(s.away.Reason), Outage: outage.Since,
	}); err != nil {
		c.logWaiting(c.run, s.away.Reason, err.Error())
		return s.refuse(s.away)
	}
	return ctx.Err()
}

// stillOpen reads the settings and the outage again: the sources of the call
// that are ticked now, none when it is a cloud call like any other, and the
// outage because of which it may go; or why it waits.
func (s *cloudSend) stillOpen() (kept []string, outage Outage, err error) {
	c := s.call
	ai, kept, err := c.keptHere(c.run)
	if err != nil || len(kept) == 0 {
		return nil, Outage{}, err
	}
	outage, open := c.sendingOpen(c.run, ai)
	if open && serverKey(localserver.Registered().ServerAddress(ai)) == serverKey(localserver.Registered().ServerAddress(c.ai)) && localserver.Registered().SameModel(ai.LocalOnly.Model, c.ai.LocalOnly.Model) {
		return kept, outage, nil
	}
	if digest.CloudPlanned(c.run) {
		return nil, Outage{}, c.waiting(c.run, ModelBack, nil)
	}
	return nil, Outage{}, s.away
}

// forbidden is what the caller gets when the organization forbids the provider
// that was to be called. The provider's leaf and the router find that out
// before they ask check. Ticked text waits; for a source unticked meanwhile
// refusal stands, as for any cloud call.
func (s *cloudSend) forbidden(refusal error) error {
	kept, _, err := s.stillOpen()
	switch {
	case err != nil:
		return err
	case len(kept) == 0:
		return refusal
	}
	// Only the reserve is forbidden, and the main provider is out of quota.
	s.call.logWaiting(s.call.run, s.away.Reason, refusal.Error())
	return s.away
}

func (s *cloudSend) refuse(err error) error {
	s.refused = err
	return err
}

var errProbed = errors.New("the guard's last check was reached")

// leaving is CheckLeaving for the guard's own send: check decides it, if ctx
// still leads there. Were it lost on the way, the text would leave unchecked,
// so the call is refused, and not in a way that has the guard decide again.
func (s *cloudSend) leaving(ctx context.Context) error {
	s.probing, s.reached = true, false
	_ = digest.CheckSend(ctx) // only reached counts: another check may stand there
	s.probing = false
	if !s.reached {
		s.call.logWaiting(s.call.run, s.away.Reason, "the last check was lost on the way")
		return s.refuse(s.away)
	}
	return nil
}
