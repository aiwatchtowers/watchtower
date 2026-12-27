package localonly

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"time"

	"watchtower/internal/config"
	"watchtower/internal/harness/localserver"
	"watchtower/internal/policy"
	"watchtower/internal/providers"
)

const (
	// outageOpens is how long the local model is missing before ticked data
	// may be sent.
	outageOpens = 30 * time.Minute
	// lookEvery is how often the daemon looks for the local model.
	lookEvery = time.Minute
	// lookLimit bounds one look.
	lookLimit = 10 * time.Second
	// lookGap is the longest time between two looks that still counts as
	// watching, and how long the last look is good for.
	lookGap = 2 * time.Minute
	// clearLimit bounds the wait for the database when the count ends. The
	// daemon's start resets twice, and may wait 5 seconds in all.
	clearLimit = 2500 * time.Millisecond
)

// Outage is how long the local model has been missing, by the wall clock.
type Outage struct {
	Since time.Time
	Seen  time.Time // the last look that found it missing
	// Server (serverKey) and Model are what was looked for.
	Server, Model string
}

// OpensAt is when ticked data may be sent if the model stays missing.
func (o Outage) OpensAt() time.Time { return o.Since.Add(outageOpens) }

// Open reports whether the outage goes on and has lasted for long enough.
func (o Outage) Open(now time.Time, baseURL, model string) bool {
	return o.GoesOn(now, baseURL, model) && !now.Round(0).Before(o.OpensAt())
}

// GoesOn reports whether model on the server at baseURL, as the caller's own
// settings name them, was still missing a moment ago. The caller's environment
// may name another server than the daemon's, and nobody watched that one. An
// empty model matches none.
func (o Outage) GoesOn(now time.Time, baseURL, model string) bool {
	server := serverKey(baseURL)
	return server != "" && model != "" && o.Server == server && localserver.Registered().SameModel(o.Model, model) && watched(o.Seen, now.Round(0))
}

// serverKey is the form in which server addresses are stored and compared. It
// leaves out a user and password, which do not belong in the database. An
// empty address is the default one, as for the Ollama client; an unreadable
// one has no key.
func serverKey(baseURL string) string {
	if baseURL == "" {
		baseURL = localserver.DefaultBaseURL
	}
	u, err := url.Parse(baseURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	return strings.ToLower(u.Scheme+"://"+u.Host) + strings.TrimRight(u.EscapedPath(), "/")
}

// watched reports whether a look at seen still says something at now. A sleep,
// a daemon that did not run and a changed clock all show as a gap, or as a
// look in the future.
func watched(seen, now time.Time) bool {
	return !now.Before(seen) && now.Sub(seen) <= lookGap
}

// SendingAllowed reports whether ticked data may go to Claude or Codex once
// the local model has been missing for long enough. ai comes from
// config.ReadLocalOnly. The environment may name another provider than the
// file, and other processes may run without it, so both must allow it. On the
// always-on host the answer is always no, and the caller has to see to that.
func SendingAllowed(ai config.AIConfig) bool {
	on := ai.LocalOnly
	if !on.Enabled || len(on.Sources) == 0 || !on.SendsWhenUnavailable() || ai.InFile == nil {
		return false
	}
	for _, routing := range []config.AIConfig{ai, *ai.InFile} {
		if routing.Validate() != nil || SendingForbidden(routing) || !providers.TakesTicked(routing.ConfiguredProviderID()) {
			return false
		}
	}
	return true
}

// SendingForbidden reports whether the organization forbids sending ticked
// data, local AI, or the main provider. An allowed reserve does not help: the
// router never goes from a forbidden main provider to it.
func SendingForbidden(ai config.AIConfig) bool {
	return providers.Allowed(ai.ConfiguredProviderID()) != nil || providers.Allowed(string(localserver.Registered().ID())) != nil ||
		!policy.Current().CloudWhenLocalUnavailableAllowed()
}

// OutageWatch records how long the local model has been missing. Only the
// daemon runs it. A count that runs too fast would let ticked data out too
// early, so whatever is unclear ends it or begins it anew. Every field is
// required; the methods must not run at the same time.
type OutageWatch struct {
	Settings func() (config.AIConfig, error)
	Allowed  func(ai config.AIConfig) bool // SendingAllowed, and not the always-on host
	Check    func(ctx context.Context, baseURL, model string) (localserver.State, error)
	Save     func(Outage) error
	// Extend records a later look at o; false when the row is no longer o.
	Extend func(o Outage, seen time.Time) (bool, error)
	Clear  func(ctx context.Context) error
	Now    func() time.Time
	Logf   func(format string, args ...any)

	// saved is the row this watch wrote last. Any other row, such as one that
	// could not be cleared, is not counted on.
	saved   Outage
	trouble string // logged last, so that it is not repeated every minute
}

// Reset ends the count, also one an earlier daemon left: nobody watched in
// between. The daemon calls it before any work starts, and after Run.
func (w *OutageWatch) Reset() { w.stop(nil) }

// Run looks once a minute until ctx ends.
func (w *OutageWatch) Run(ctx context.Context) {
	tick := time.NewTicker(lookEvery)
	defer tick.Stop()
	for ctx.Err() == nil {
		w.Look(ctx)
		select {
		case <-ctx.Done():
		case <-tick.C:
		}
	}
}

// Look asks once whether the model is missing, and keeps, begins or ends the
// count.
func (w *OutageWatch) Look(ctx context.Context) {
	ai, err := w.Settings()
	if err != nil || !w.Allowed(ai) {
		w.stop(err)
		return
	}
	server, model := serverKey(localserver.Registered().ServerAddress(ai)), ai.LocalOnly.Model
	checkCtx, cancel := context.WithTimeout(ctx, lookLimit)
	defer cancel()
	answer := localserver.AnswerFrom(w.Check(checkCtx, localserver.Registered().ServerAddress(ai), model))
	if ctx.Err() != nil {
		return // the daemon stops: the check was cut off and says nothing
	}
	// A row without a server would open for nobody.
	if server == "" || (answer != localserver.AnswerRefused && answer != localserver.AnswerNoModel) {
		w.stop(nil)
		return
	}

	// Read after the check, so that a sleep during it shows as a gap.
	now := w.Now().Round(0)
	// The row holds whole seconds. Since is rounded up and Seen down: neither
	// may open sending early or keep it open longer.
	seen := now.Truncate(time.Second)
	if w.saved.Server == server && localserver.Registered().SameModel(w.saved.Model, model) && watched(w.saved.Seen, now) {
		extended, err := w.Extend(w.saved, seen)
		if err != nil {
			w.log(err)
			return
		}
		if extended {
			w.saved.Seen, w.trouble = seen, ""
			return
		}
	}
	next := Outage{Since: now.Add(time.Second - 1).Truncate(time.Second), Seen: seen, Server: server, Model: model}
	if err := w.Save(next); err != nil {
		w.log(err)
		return
	}
	w.saved, w.trouble = next, ""
}

// stop ends the count; cause is the trouble that ended it, nil when none did.
// A row that cannot be cleared is too old to open anything after lookGap.
func (w *OutageWatch) stop(cause error) {
	w.saved = Outage{}
	// Not the daemon's context: the row has to go when that one ends, too.
	ctx, cancel := context.WithTimeout(context.Background(), clearLimit)
	defer cancel()
	if err := errors.Join(cause, w.Clear(ctx)); err != nil {
		w.log(err)
		return
	}
	w.trouble = ""
}

func (w *OutageWatch) log(err error) {
	if err.Error() == w.trouble {
		return
	}
	w.trouble = err.Error()
	w.Logf("watching for the local model: %v", err)
}
