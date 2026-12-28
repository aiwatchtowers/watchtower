package providerrouting

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"watchtower/internal/config"
	"watchtower/internal/digest"
	"watchtower/internal/llmusage"
	"watchtower/internal/providerhealth"
	"watchtower/internal/providers"
)

// GeneratorOptions is supplied by the host factory. Legacy is returned exactly
// when routing is off/pinned. Leaves must share the host's existing worker pool;
// they must not install separate per-attempt deadlines.
type GeneratorOptions struct {
	Timeout  time.Duration // Nonpositive uses DaemonAICallTimeout on enabled routes only.
	Pinned   bool
	Router   *Router
	Identity func(provider string) string
}

// WrapGenerator enables only isolated text/image calls. SDK automation remains
// on Legacy until Task7 installs an explicit attempt meter via WithAttemptHook.
// Factory is lazy construction only; it does not check auth or invoke a CLI.
func WrapGenerator(cfg *config.Config, legacy digest.Generator, factory func(string) digest.Generator, opts GeneratorOptions) digest.Generator {
	if !cfg.AI.FallbackOn() || opts.Pinned { // a pair a custom peers list breaks is fallback off
		return legacy
	}
	if err := cfg.AI.Validate(); err != nil {
		return digest.RefusedGenerator{Err: err}
	}
	// Raw safe callers (for example chat.title) may have no deadline. Supply
	// one total bound so an actual pending request can claim a due recovery
	// lease; shorter caller deadlines still win. Excluded SDK calls return
	// Legacy before applying this bound in Generate/GenerateWithImage.
	if opts.Timeout <= 0 {
		opts.Timeout = digest.DaemonAICallTimeout
	}
	r := opts.Router
	if r == nil {
		health, err := providerhealth.Installation()
		r = &Router{Health: health, Diagnostic: func(err error) { log.Printf("AI routing: %v", err) }}
		r.diagnostic(err)
	}
	models := map[string][2]string{}
	for _, id := range []string{cfg.AI.Provider, cfg.AI.Fallback.Provider} {
		l, s := providers.ResolveModelsFor(cfg, id)
		models[id] = [2]string{l, s}
	}
	return &generator{legacy: legacy, factory: factory, router: r, preferred: cfg.AI.Provider, reserve: cfg.AI.Fallback.Provider, peers: cfg.AI.Fallback.PeerList(), revision: providers.RoutingRevision(cfg), models: models, identity: opts.Identity, timeout: opts.Timeout}
}

type generator struct {
	timeout                      time.Duration
	dropEnv                      []string
	legacy                       digest.Generator
	factory                      func(string) digest.Generator
	router                       *Router
	preferred, reserve, revision string
	peers                        []string
	models                       map[string][2]string
	identity                     func(string) string
}
type hookKey struct{}

// WithAttemptHook opts an automation call into routing only after its meter can
// admit/debit every attempt. Other factory users need no hook.
// A hook may implement RoutingStarted() to distinguish a routed zero-child
// refusal from a legacy generator that never used the hook.
func WithAttemptHook(ctx context.Context, h AttemptHook) context.Context {
	return context.WithValue(ctx, hookKey{}, h)
}
func (g *generator) excluded(ctx context.Context) bool {
	if h, _ := ctx.Value(hookKey{}).(AttemptHook); h != nil {
		return false
	}
	_, _, automation := llmusage.AutomationFrom(ctx)
	source, _ := digest.SourceFromContext(ctx)
	return automation || strings.HasPrefix(source, "automation.")
}
func (g *generator) request(ctx context.Context, profile providers.InvocationProfile, leaves map[string]digest.Generator) Request {
	tier := digest.TierForContext(ctx)
	// Routed image leaves use strong for both providers without changing purpose.
	if profile == providers.Image {
		tier = digest.TierStrong
	}
	hook, _ := ctx.Value(hookKey{}).(AttemptHook)
	return Request{Preferred: g.preferred, Reserve: g.reserve, Peers: g.peers, Mode: PreferredReserve, Tier: tier, Profile: profile, Retry: Isolated, Revision: g.revision, Identity: g.identity, Hook: hook,
		Model: func(p string, t digest.Tier) string {
			if t == digest.TierLight {
				return g.models[p][0]
			}
			return g.models[p][1]
		},
		Capable: func(p string, profile providers.InvocationProfile) bool {
			if profile != providers.Image {
				return profile == providers.BatchText
			}
			_, ok := digest.ImageCapable(leaves[p])
			return ok
		}}
}
func (g *generator) leaves() map[string]digest.Generator {
	leaves := map[string]digest.Generator{g.preferred: g.factory(g.preferred), g.reserve: g.factory(g.reserve)}
	for _, leaf := range leaves {
		if s, ok := leaf.(interface{ SetIsolatedChild(...string) }); ok {
			s.SetIsolatedChild(g.dropEnv...)
		}
	}
	return leaves
}
func (g *generator) Generate(ctx context.Context, system, user, session string) (string, *digest.Usage, string, error) {
	if g.excluded(ctx) {
		return g.legacy.Generate(ctx, system, user, session)
	}
	parent := ctx
	if g.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, g.timeout)
		defer cancel()
	}
	if observer, ok := ctx.Value(hookKey{}).(interface{ RoutingStarted() }); ok {
		observer.RoutingStarted()
	}
	leaves := g.leaves()
	req := g.request(ctx, providers.BatchText, leaves)
	req.InputBytes = len(system) + len(user)
	markCap := func(err error) error { return err }
	result, err := g.router.Run(ctx, req, func(ctx context.Context, a Attempt) (Result, error) {
		// Of the attempt that runs now: the reserve may still wait for a worker.
		ctx, markCap = digest.WithCapMark(ctx)
		// Isolated attempts never exchange provider-native session identifiers.
		text, usage, id, err := leaves[a.Provider].Generate(ctx, system, user, "")
		return Result{Text: text, Usage: usage, SessionID: id}, err
	})
	// Only the mark is added: callers see the bare deadline error as before.
	if errors.Is(err, context.DeadlineExceeded) && errors.Is(ctx.Err(), context.DeadlineExceeded) && parent.Err() == nil {
		err = markCap(err)
	}
	return result.Text, result.Usage, result.SessionID, err
}

// ImageCapability is consumed by digest.ImageCapable without bypassing policy.
func (g *generator) ImageCapability() bool {
	_, ok := digest.ImageCapable(g.factory(g.preferred))
	return ok
}
func (g *generator) GenerateWithImage(ctx context.Context, system, user, path, media string) (string, *digest.Usage, error) {
	if g.excluded(ctx) {
		inner, ok := digest.ImageCapable(g.legacy)
		if !ok {
			return "", nil, providers.CapabilityError(g.preferred, providers.Image, nil)
		}
		return inner.GenerateWithImage(ctx, system, user, path, media)
	}
	if g.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, g.timeout)
		defer cancel()
	}
	ctx = digest.WithModelTier(ctx, digest.TierStrong)
	leaves := g.leaves()
	result, err := g.router.Run(ctx, g.request(ctx, providers.Image, leaves), func(ctx context.Context, a Attempt) (Result, error) {
		inner, ok := digest.ImageCapable(leaves[a.Provider])
		if !ok {
			return Result{}, providers.CapabilityError(a.Provider, providers.Image, nil)
		}
		text, usage, err := inner.GenerateWithImage(ctx, system, user, path, media)
		return Result{Text: text, Usage: usage}, err
	})
	return result.Text, result.Usage, err
}

// SetIsolatedChild retains host environment scrubbing on both physical leaves.
func (g *generator) SetIsolatedChild(dropEnv ...string) {
	g.dropEnv = append([]string(nil), dropEnv...)
	if s, ok := g.legacy.(interface{ SetIsolatedChild(...string) }); ok {
		s.SetIsolatedChild(dropEnv...)
	}
}
func (g *generator) CallTimeout() (time.Duration, bool) { return g.timeout, g.timeout > 0 }

// Preflight is a metadata-only scheduler seam. Legacy generators have no new
// health gate; routed generators recheck atomically when the real call starts.
func Preflight(ctx context.Context, gen digest.Generator) error {
	return digest.Preflight(ctx, gen)
}
func (g *generator) RoutingPreflight(ctx context.Context) error {
	if g.excluded(ctx) {
		return nil
	}
	leaves := g.leaves()
	return g.router.Check(ctx, g.request(ctx, providers.BatchText, leaves))
}

// ContextGenerator delegates to the immutable generator selected by a logical
// job's context. It adds no source, deadline, retry, attempt hook or usage row.
// Hosts install the resolver once, before publishing the dispatcher.
type ContextGenerator struct {
	resolve func(context.Context) digest.Generator
}

func NewContextGenerator(resolve func(context.Context) digest.Generator) *ContextGenerator {
	return &ContextGenerator{resolve: resolve}
}

// GeneratorForContext also preserves optional capabilities: callers must inspect
// the selected generation rather than the dispatcher's own method set.
func (g *ContextGenerator) GeneratorForContext(ctx context.Context) digest.Generator {
	return g.resolve(ctx)
}

func (g *ContextGenerator) Generate(ctx context.Context, system, user, session string) (string, *digest.Usage, string, error) {
	return g.resolve(ctx).Generate(ctx, system, user, session)
}

func (g *ContextGenerator) GenerateWithImage(ctx context.Context, system, user, path, media string) (string, *digest.Usage, error) {
	inner, ok := digest.ImageCapable(g.resolve(ctx), ctx)
	if !ok {
		return "", nil, fmt.Errorf("provider does not support images")
	}
	return inner.GenerateWithImage(ctx, system, user, path, media)
}
