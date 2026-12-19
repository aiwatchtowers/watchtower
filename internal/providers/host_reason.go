package providers

import (
	"context"
	"errors"
	"sync"
)

// Host reasons a failed model call gives the always-on hub's status (spec
// §5.1 and §11a; hub status and the heartbeat carry them, Task 26).
const (
	// ReasonRouteRefused: the provider refused this route for background
	// work (an HTTP 403 or a permission/policy refusal of the credential).
	ReasonRouteRefused = "llm_route_refused"
	// ReasonLoginExpired: the provider refused the sign-in or API key
	// (401, authentication_error, invalid_api_key, the CLI's "not logged in").
	ReasonLoginExpired = "llm_login_expired"
)

// HostReason names the host reason err carries, with ok false for any other
// failure: a content filter is a refusal of the content and a local policy
// block (AllowedAIProviders) is the organisation's, not the provider's, so
// neither is a refused route; quota, rate limits and transport failures have
// reasons of their own.
func HostReason(err error) (reason string, ok bool) {
	var f *Failure
	if !errors.As(err, &f) {
		return "", false
	}
	// A provider with no sign-in or key (a local server) has neither reason:
	// its 401/403 is the server's own.
	if _, ok := APIKeyEnv(f.Provider); !ok {
		return "", false
	}
	switch {
	case f.Category == Auth:
		return ReasonLoginExpired, true
	case f.Category == Policy && f.route:
		return ReasonRouteRefused, true
	}
	return "", false
}

// lastHost is each provider's newest model-call outcome: its host reason
// and, for a success, when it was (a counter of notes, not a clock).
var lastHost struct {
	mu     sync.Mutex
	seq    uint64
	reason map[string]hostNote
	ok     map[string]uint64
}

type hostNote struct {
	reason string
	seq    uint64
}

// NoteHostOutcome records one call's outcome on provider for the always-on
// hub's status (Task 26): a call that succeeded clears that provider's
// reason (its route works now), a failure HostReason names sets it, any
// other failure leaves it as it was. A success on one provider never
// clears another's refusal. Writers: the leaves that run a provider's CLI
// (digest, ai, codex, through NoteHostCall) and the routing layer's Run,
// each after its call returns; per provider the newest outcome wins (the leaf and Run note the
// same outcome, so the order between them does not matter). Process memory
// only: a restart starts clear, and the next refused call sets it again.
// Limit: a provider's plan sign-in and its API key are one route here, so
// a success over the one clears a refusal of the other.
func NoteHostOutcome(provider string, err error) {
	if provider == "" {
		return
	}
	reason, ok := "", err == nil
	if !ok {
		reason, ok = HostReason(err)
	}
	if !ok {
		return
	}
	lastHost.mu.Lock()
	defer lastHost.mu.Unlock()
	if lastHost.reason == nil {
		lastHost.reason, lastHost.ok = map[string]hostNote{}, map[string]uint64{}
	}
	lastHost.seq++
	if reason == "" {
		delete(lastHost.reason, provider)
		lastHost.ok[provider] = lastHost.seq
		return
	}
	lastHost.reason[provider] = hostNote{reason: reason, seq: lastHost.seq}
}

// NoteHostCall is NoteHostOutcome for a leaf that notes its raw error:
// a call its own context cut (a timeout, a cancel) says nothing about the
// route, so a 401 its killed child printed on the way out is not a sign-in
// that expired, and it is not noted.
func NoteHostCall(ctx context.Context, provider string, err error) {
	if err != nil && ctx.Err() != nil {
		return
	}
	NoteHostOutcome(provider, err)
}

// LastHostReason is the reason NoteHostOutcome holds ("" none) for the
// providers the daemon routes to now, with an expired sign-in before a
// refused route. primary's own reason always counts; fallback's ("" none:
// fallback off) only while it is newer than primary's last success, so a
// fallback no longer called cannot keep the host red. Any other provider's
// (one the daemon used before a routing change) does not count.
func LastHostReason(primary, fallback string) string {
	lastHost.mu.Lock()
	defer lastHost.mu.Unlock()
	got := ""
	for p, n := range lastHost.reason {
		switch {
		case p == primary:
		case p != "" && p == fallback && n.seq >= lastHost.ok[primary]:
		default:
			continue
		}
		if n.reason == ReasonLoginExpired {
			return n.reason
		}
		got = n.reason
	}
	return got
}

// resetHostOutcomes clears every provider's reason (tests).
func resetHostOutcomes() {
	lastHost.mu.Lock()
	defer lastHost.mu.Unlock()
	lastHost.reason, lastHost.ok, lastHost.seq = nil, nil, 0
}
