// Package localonly keeps raw text of the sources the owner ticked
// (ai.local_only) on this Mac: it stands before the cloud generator and sends
// each call that may hold such text to a local model, or makes it wait. Only
// when the owner allowed it, and the local model has been missing for 30
// minutes, does such a call go to Claude or Codex (send.go).
package localonly

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/google/jsonschema-go/jsonschema"

	"watchtower/internal/aiconsent"
	"watchtower/internal/config"
	"watchtower/internal/digest"
	"watchtower/internal/harness/localserver"
	"watchtower/internal/powerstate"
	"watchtower/internal/providers"
)

// Deps is what the guard asks. Settings and Schema are required; every other
// nil field gets the real implementation.
type Deps struct {
	// Settings reads the AI settings. It is asked before every call that may
	// hold raw text; an error means the call goes nowhere.
	Settings func() (config.AIConfig, error)
	// Schema is the fixed reply schema of a call tag, nil when it has none. A
	// call whose reply differs from call to call brings its own
	// (digest.WithReplySchema).
	Schema func(tag string) *jsonschema.Schema

	Consent   func(ctx context.Context) error // background-AI consent
	Allowed   func() error                    // the organization's policy on local AI
	OnBattery func() (bool, error)
	// CheckLocal, CheckLoaded and CheckOnThisMac are localserver.Server's
	// methods of these names.
	CheckLocal     func(ctx context.Context, baseURL, model string) (localserver.State, error)
	CheckLoaded    func(ctx context.Context, baseURL, model string) (localserver.State, error)
	CheckOnThisMac func(ctx context.Context, baseURL, model string) (localserver.State, error)
	NewLocal       func(baseURL, model string) digest.Generator
	Logf           func(format string, args ...any)

	// The three below let ticked data go to the cloud while the local model is
	// missing (sendingOpen). A guard without them never sends.

	// HostWaits: ticked data always waits on this host, the always-on one.
	HostWaits func() bool
	// Outage is how long the local model has been missing; false when it is not.
	Outage func(ctx context.Context) (Outage, bool, error)
	// RecordSent writes a call to the list of what was sent, before it is.
	RecordSent func(ctx context.Context, e SentEntry) error
}

func (d Deps) withDefaults() Deps {
	if d.Consent == nil {
		d.Consent = aiconsent.Check
	}
	if d.Allowed == nil {
		d.Allowed = func() error { return providers.Allowed(string(localserver.Registered().ID())) }
	}
	if d.OnBattery == nil {
		d.OnBattery = powerstate.OnBattery
	}
	if d.CheckLocal == nil {
		d.CheckLocal = localserver.Registered().CheckLocal
	}
	if d.CheckLoaded == nil {
		d.CheckLoaded = localserver.Registered().CheckLoaded
	}
	if d.CheckOnThisMac == nil {
		d.CheckOnThisMac = localserver.Registered().CheckOnThisMac
	}
	if d.NewLocal == nil {
		d.NewLocal = localserver.Registered().NewServerGenerator
	}
	if d.Logf == nil {
		d.Logf = log.Printf
	}
	if d.HostWaits == nil {
		d.HostWaits = func() bool { return true }
	}
	if d.Outage == nil {
		d.Outage = func(context.Context) (Outage, bool, error) { return Outage{}, false, nil }
	}
	if d.RecordSent == nil {
		d.RecordSent = func(context.Context, SentEntry) error { return errors.New("there is no list to write to") }
	}
	return d
}

// Wrap returns cloud behind the guard, also while the main switch is off: a
// long job may live to see it turned on. The guard reads the setting anew for
// every call; with the switch off it only passes calls through. Nothing in it
// depends on the workspace, the locks included.
func Wrap(_ *config.Config, cloud digest.Generator, d Deps) digest.Generator {
	return guard{d: d.withDefaults()}.around(cloud)
}

// guard makes the choice from the call's own context on every call, so a
// caller that resolved its generator early, or without a tag, is checked too.
type guard struct {
	cloud digest.Generator
	d     Deps
}

// around is the guard of cloud with cloud's optional capabilities: having
// RoutingPreflight alone changes how pipelines behave, so the guard has it
// only when cloud does.
func (g guard) around(cloud digest.Generator) digest.Generator {
	g.cloud = cloud
	if s, ok := cloud.(selector); ok {
		return contextGuard{guard: g, selector: s}
	}
	if digest.RoutingEnabled(cloud) {
		return routedGuard{g}
	}
	return g
}

// selector is a generator that picks another one by the context
// (digest.ResolveGenerator).
type selector interface {
	digest.Generator
	GeneratorForContext(ctx context.Context) digest.Generator
}

// contextGuard guards a selector: whatever it picks is handed out guarded.
type contextGuard struct {
	guard
	selector selector
}

func (g contextGuard) GeneratorForContext(ctx context.Context) digest.Generator {
	return g.around(digest.ResolveGenerator(ctx, g.selector))
}

// routedGuard guards a generator with the quota router inside.
type routedGuard struct{ guard }

// RoutingPreflight asks the cloud router, except for a call that will not go
// to the cloud: Claude and Codex being out of quota never holds back local
// work, which makes its own checks. An untagged preflight names no call, so it
// asks the router.
func (g routedGuard) RoutingPreflight(ctx context.Context) error {
	if tag, _ := digest.SourceFromContext(ctx); tag != "" {
		ai, kept, err := g.keptHere(ctx)
		if err != nil {
			return err
		}
		if len(kept) > 0 {
			if _, open := g.sendingOpen(ctx, ai); !open {
				return nil
			}
		}
	}
	return digest.Preflight(ctx, g.cloud)
}

// keptHere is the sources ticked now whose raw text the call on ctx may hold,
// with the settings it read; none when the call may leave this Mac. Err is a
// Waiting: the settings cannot be read, so nothing says that the call may leave;
// or a CloudOnly: it carries such text and has no local form. A call that holds
// nothing raw does not depend on the settings and reads nothing.
func (g guard) keptHere(ctx context.Context) (ai config.AIConfig, kept []string, err error) {
	raw := digest.RawSourcesFor(ctx)
	if len(raw) == 0 {
		return ai, nil, nil
	}
	ai, err = g.d.Settings()
	if err != nil {
		return ai, nil, g.waiting(ctx, SettingsUnread, err)
	}
	for _, s := range raw {
		if ai.LocalOnly.Covers(string(s)) {
			kept = append(kept, string(s))
		}
	}
	if len(kept) == 0 {
		return ai, nil, nil
	}
	// Only carried text makes a call with an empty row stay: the table has no
	// reply shape for it, so no local model can run it.
	tag, _ := digest.SourceFromContext(ctx)
	if row, ok := digest.LocalCallFor(tag); ok && len(row.Raw) == 0 {
		return ai, nil, &CloudOnly{Sources: kept}
	}
	return ai, kept, nil
}

// StaysLocal lets pipelines plan their calls (digest.StaysLocal). Generate
// decides anew.
func (g guard) StaysLocal(ctx context.Context) bool {
	_, local := g.PlanCall(ctx)
	return local
}

type shortenedKey struct{}

// WithShortened says that the prompt of the call on ctx leaves out text because
// the local model could not take all of it. Such a call never goes to the
// cloud, which could: when it may leave this Mac by now, it is deferred, and
// its caller starts again with the whole text.
func WithShortened(ctx context.Context) context.Context {
	return context.WithValue(ctx, shortenedKey{}, true)
}

func isShortened(ctx context.Context) bool {
	shortened, _ := ctx.Value(shortenedKey{}).(bool)
	return shortened
}

// heldBack defers a call to the cloud that the guard stops there, and says why.
// It is no Waiting: the work does not wait for the local model.
type heldBack string

const (
	shortenedText heldBack = "a text shortened for the local model does not go to the cloud"
	tickedInQueue heldBack = "a source of this call was set to stay on this Mac before the call was sent"
)

func (h heldBack) Error() string { return string(h) }

// Unwrap implements errors.Unwrap.
func (heldBack) Unwrap() error { return digest.ErrAICall }

// ProviderDeferred makes digest.ProviderDeferred true.
func (heldBack) ProviderDeferred() bool { return true }

// CheckLeaving is asked by a cloud provider right before it sends the call on
// ctx, which may be long after the guard let it go: a worker was awaited, or the
// first provider refused and the reserve one gets the prompt. It is an error
// when a source of the call is ticked by then: Generate decides such a text
// anew, an image waits. A call that holds nothing raw reads no settings. A text
// the guard itself sends to the cloud (cloudSend) is left to the guard's last
// check, which the provider asks next (digest.CheckSend).
func CheckLeaving(ctx context.Context, settings func() (config.AIConfig, error), image bool) error {
	if s, ok := ctx.Value(sendKey{}).(*cloudSend); ok && !image {
		return s.leaving(ctx)
	}
	_, kept, err := guard{d: Deps{Settings: settings}.withDefaults()}.keptHere(ctx)
	switch {
	case err != nil || len(kept) == 0:
		return err
	case image:
		return &Waiting{Reason: ImageHeld}
	}
	return tickedInQueue
}

// Generate implements digest.Generator. A call that was ticked before the cloud
// got it is decided once more, so its caller sees what any call of a ticked
// source gives: a local reply, or a Waiting.
func (g guard) Generate(ctx context.Context, system, user, session string) (string, *digest.Usage, string, error) {
	text, usage, next, err := g.decide(ctx, system, user, session)
	if !errors.Is(err, tickedInQueue) {
		return text, usage, next, err
	}
	text, usage, next, err = g.decide(ctx, system, user, session)
	if errors.Is(err, tickedInQueue) {
		// Unticked and ticked again meanwhile: no third look. None of the
		// reasons is about this; Busy too is gone by the next try.
		return "", nil, "", g.waiting(ctx, Busy, err)
	}
	return text, usage, next, err
}

// decide runs the call where the setting of the moment sends it.
func (g guard) decide(ctx context.Context, system, user, session string) (string, *digest.Usage, string, error) {
	ai, kept, err := g.keptHere(ctx)
	if err != nil {
		return "", nil, "", err
	}
	if len(kept) == 0 {
		if isShortened(ctx) {
			return "", nil, "", shortenedText
		}
		// The provider asks again before it sends (CheckLeaving): there may be a
		// worker pool or the router on the way.
		if err := digest.CheckSend(ctx); err != nil {
			return "", nil, "", err
		}
		return g.toCloud(ctx, system, user, session)
	}
	return g.generateLocal(ctx, ai, system, user, session)
}

// toCloud is the one place where the guard hands a text to the cloud: an
// ordinary call, or one of ticked data (localCall.send). It must stay a pure
// forwarder of the caller's context, tag included: the scan for untagged calls
// (LOCAL-02) skips this file and does not see who calls toCloud.
func (g guard) toCloud(ctx context.Context, system, user, session string) (string, *digest.Usage, string, error) {
	return g.cloud.Generate(ctx, system, user, session)
}

// GenerateWithImage implements digest.ImageGenerator. The local provider takes
// no images, so one that must stay on this Mac waits.
func (g guard) GenerateWithImage(ctx context.Context, system, user, path, mediaType string) (string, *digest.Usage, error) {
	_, kept, err := g.keptHere(ctx)
	if err != nil {
		return "", nil, err
	}
	if len(kept) > 0 {
		return "", nil, &Waiting{Reason: ImageHeld}
	}
	inner, ok := digest.ImageCapable(g.cloud, ctx)
	if !ok {
		return "", nil, providers.CapabilityError("", providers.Image, nil)
	}
	return inner.GenerateWithImage(ctx, system, user, path, mediaType)
}

// ImageCapability reports whether the cloud generator takes images
// (digest.ImageCapable).
func (g guard) ImageCapability() bool {
	_, ok := digest.ImageCapable(g.cloud)
	return ok
}

// CallTimeout is the cloud generator's bound (digest.CallTimeout).
func (g guard) CallTimeout() (time.Duration, bool) { return digest.CallTimeout(g.cloud) }

// SetIsolatedChild passes the host's isolation on to the cloud generator.
func (g guard) SetIsolatedChild(dropEnv ...string) {
	if s, ok := g.cloud.(interface{ SetIsolatedChild(...string) }); ok {
		s.SetIsolatedChild(dropEnv...)
	}
}
