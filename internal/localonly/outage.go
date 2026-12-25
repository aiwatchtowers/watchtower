package localonly

import (
	"context"
	"errors"
	"time"

	"watchtower/internal/config"
	"watchtower/internal/ollama"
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
)

// Outage is how long the local model has been missing, by the wall clock.
type Outage struct {
	Since time.Time
	Seen  time.Time // the last look that found it missing
}

// OpensAt is when ticked data may be sent if the model stays missing.
func (o Outage) OpensAt() time.Time { return o.Since.Add(outageOpens) }

// Open reports whether the model has been missing for long enough, and was
// still missing a moment ago.
func (o Outage) Open(now time.Time) bool {
	now = now.Round(0)
	return !now.Before(o.OpensAt()) && watched(o.Seen, now)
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
// data, local AI, or every provider that could be called. The reserve is one
// of those only while it is on.
func SendingForbidden(ai config.AIConfig) bool {
	callable := providers.Allowed(ai.ConfiguredProviderID()) == nil ||
		(ai.Fallback.Enabled && providers.Allowed(ai.Fallback.Provider) == nil)
	return !callable || providers.Allowed("ollama") != nil || !policy.Current().CloudWhenLocalUnavailableAllowed()
}

// OutageWatch records how long the local model has been missing. Only the
// daemon runs it. A count that runs too fast would let ticked data out too
// early, so whatever is unclear ends it or begins it anew. Every field is
// required; the methods are for one goroutine.
type OutageWatch struct {
	Settings func() (config.AIConfig, error)
	Allowed  func(ai config.AIConfig) bool // SendingAllowed, and not the always-on host
	Check    func(ctx context.Context, baseURL, model string) (ollama.State, error)
	Load     func() (Outage, bool, error)
	Save     func(Outage) error
	Clear    func() error
	Now      func() time.Time
	Logf     func(format string, args ...any)

	// saved is the row this watch wrote last, about the model at url. Any
	// other row, such as one that could not be cleared, is not counted on.
	saved      Outage
	url, model string
	trouble    string // logged last, so that it is not repeated every minute
}

// Run looks once a minute until ctx ends. What an earlier daemon counted does
// not hold: nobody watched in between.
func (w *OutageWatch) Run(ctx context.Context) {
	w.stop(nil)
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
	url, model := ai.OllamaURL, ai.LocalOnly.Model
	checkCtx, cancel := context.WithTimeout(ctx, lookLimit)
	defer cancel()
	answer := ollama.AnswerFrom(w.Check(checkCtx, url, model))
	if ctx.Err() != nil {
		return // the daemon stops: the check was cut off and says nothing
	}
	if answer != ollama.AnswerRefused && answer != ollama.AnswerNoModel {
		w.stop(nil)
		return
	}

	// Read after the check, so that a sleep during it shows as a gap.
	now := w.Now().Round(0)
	row, ok, err := w.Load()
	if err != nil {
		w.stop(err)
		return
	}
	// The row holds whole seconds. Since is rounded up and Seen down: neither
	// may open sending early or keep it open longer.
	next := Outage{Since: now.Add(time.Second - 1).Truncate(time.Second), Seen: now.Truncate(time.Second)}
	if ok && w.wrote(row) && w.url == url && w.model == model && watched(row.Seen, now) {
		next.Since = row.Since
	}
	if err := w.Save(next); err != nil {
		w.log(err)
		return
	}
	w.saved, w.url, w.model = next, url, model
	w.trouble = ""
}

func (w *OutageWatch) wrote(row Outage) bool {
	return !w.saved.Since.IsZero() && row.Since.Equal(w.saved.Since) && row.Seen.Equal(w.saved.Seen)
}

// stop ends the count; cause is the trouble that ended it, nil when none did.
// A row that cannot be cleared is too old to open anything after lookGap.
func (w *OutageWatch) stop(cause error) {
	w.saved = Outage{}
	if err := errors.Join(cause, w.Clear()); err != nil {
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
