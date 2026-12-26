package oauth

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log"
	"time"

	"watchtower/internal/aoh/accounts"
	"watchtower/internal/auth"
)

// MCPSigner signs a Quick Connection in on the AOH: discovery and dynamic
// registration of the AOH's own public PKCE client with the Mac's loopback
// redirect, then the redeem.
type MCPSigner interface {
	// Register discovers the server's OAuth metadata and registers a
	// client; meta is kept with the flow for Exchange. A server without
	// dynamic registration: ErrRegistrationUnsupported.
	Register(ctx context.Context, env Env, srv MCPServer, redirect string) (az Authorize, c Client, meta []byte, err error)
	Exchange(ctx context.Context, env Env, srv MCPServer, meta []byte, r Redeem) (Grant, error)
}

// ICSAdder adds an ICS feed as a calendar account on the AOH.
type ICSAdder interface {
	Add(ctx context.Context, env Env, feed ICSFeed) (Grant, error)
}

// Host runs the AOH's side of the flows. The host runner calls Tick on
// every tick in any role (the grants are HostLocal: no lease needed).
// Tick is not safe for concurrent calls; the runner is its one caller.
type Host struct {
	Env       Env
	Zone      Zone
	Providers Providers
	MCP       MCPSigner
	ICS       ICSAdder
	// Logf logs a flow's class (never a code, a state or a token); nil:
	// log.Printf.
	Logf func(format string, args ...any)
}

func (h *Host) logf(format string, args ...any) {
	if h.Logf != nil {
		h.Logf(format, args...)
		return
	}
	log.Printf(format, args...)
}

// Tick reads the oauth/ records and moves every flow one step:
//   - a client record without a request: draw the PKCE pair and the
//     state (an MCP server: register a client), write the flow file, then
//     the pending request;
//   - a flow file without its request record (a crash between the two, or
//     the status write lost): write the request again from the file;
//   - a pending request with a code: check the state, redeem, check the
//     identity against the Mac's ExpectKey, store the account, call
//     accounts.Verify, record the outcome in the file, then the status;
//   - a finished request whose client and code are gone: delete it and the
//     file; a request whose client went before it finished (the Mac gave
//     up): the same;
//   - a flow past FlowTTL: delete its three records and the file.
//
// A failed step is logged by class and retried on the next tick; one
// flow's failure does not stop the others.
func (h *Host) Tick(ctx context.Context) error {
	entries, now, err := h.Zone.Records(ctx)
	if err != nil {
		return err
	}
	flows := group(entries)
	store := newPendingStore(h.Env.HubDir)
	var errs []error
	for n, f := range flows {
		if err := h.step(ctx, store, now, f); err != nil {
			h.logf("aoh oauth: flow %s: %v", n, err)
			errs = append(errs, err)
		}
	}
	// A flow file with no record left (the records deleted, the file not):
	// the flow is over.
	ids, err := store.list()
	if err != nil {
		errs = append(errs, err)
	}
	for _, n := range ids {
		if flows[n] == nil {
			if err := store.remove(n); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

func (h *Host) step(ctx context.Context, store pendingStore, now time.Time, f *flow) error {
	p, have, err := store.load(f.n)
	if err != nil {
		// A damaged file cannot redeem: the flow ends failed.
		failed := RequestRecord{Format: Format, Status: StatusFailed, Reason: ReasonRedeemFailed}
		if f.request == nil || !f.request.Final() {
			err = errors.Join(err, h.putRequest(ctx, f.n, failed))
		}
		return errors.Join(err, store.remove(f.n))
	}
	if f.expired(now) {
		return h.expire(ctx, store, f)
	}
	if f.request != nil && f.request.Final() && f.client == nil && f.code == nil {
		if err := h.Zone.Delete(ctx, RequestName(f.n)); err != nil {
			return err
		}
		return store.remove(f.n)
	}
	if f.client == nil {
		if f.request != nil && !f.request.Final() {
			// The Mac withdrew its start: the flow is over.
			if err := h.Zone.Delete(ctx, RequestName(f.n)); err != nil {
				return err
			}
			return store.remove(f.n)
		}
		return nil
	}
	if !have {
		if f.request != nil {
			// A request with no file here: the verifier is lost (the file
			// was removed, another install wrote it). It cannot redeem.
			if f.request.Final() {
				return nil
			}
			return h.putRequest(ctx, f.n, RequestRecord{Format: Format, Kind: f.request.Kind, Provider: f.request.Provider, Status: StatusFailed, Reason: ReasonRedeemFailed})
		}
		return h.start(ctx, store, f)
	}
	if p.Status != StatusPending {
		// Ended here; the status record may be lost: write it again.
		if f.request == nil || f.request.Status != p.Status {
			return h.putRequest(ctx, f.n, p.request())
		}
		return nil
	}
	if p.Stored != nil {
		// Stored, not yet mapped (Verify failed, a restart): map it. An ICS
		// flow has no code to wait for, so this comes before the code.
		return h.mapAccount(ctx, store, f, p)
	}
	if f.request == nil || f.request.Status != StatusPending || f.request.State != p.State {
		return h.putRequest(ctx, f.n, p.request())
	}
	if f.code == nil {
		return nil
	}
	return h.finish(ctx, store, f, p)
}

// start opens a flow for a new client record.
func (h *Host) start(ctx context.Context, store pendingStore, f *flow) error {
	c := *f.client
	p := pending{Kind: c.Kind, Provider: c.Provider, Status: StatusPending, Created: time.Now().UTC(), Redirect: c.Redirect}
	fail := func(reason string) error {
		p.Status, p.Reason = StatusFailed, reason
		p.Verifier, p.State, p.Challenge, p.Authorize, p.MCPClient, p.MCPMeta = "", "", "", nil, nil, nil
		if err := store.save(f.n, p); err != nil {
			return err
		}
		return h.putRequest(ctx, f.n, p.request())
	}
	if err := c.validate(); err != nil {
		return fail(ReasonBadRequest)
	}
	switch c.Kind {
	case KindICS:
		// No browser step: add the feed now.
		if h.ICS == nil {
			return fail(ReasonUnknownProvider)
		}
		g, err := h.ICS.Add(ctx, h.Env, *c.ICS)
		if err != nil {
			h.logf("aoh oauth: flow %s: adding the feed: %s", f.n, errClass(err))
			return fail(ReasonStoreFailed)
		}
		return h.complete(ctx, store, f, p, g)
	case KindProvider:
		if h.Providers[c.Provider] == nil {
			return fail(ReasonUnknownProvider)
		}
	case KindMCP:
		if h.MCP == nil {
			return fail(ReasonUnknownProvider)
		}
	}
	pair, err := auth.NewPKCEPair()
	if err != nil {
		return err
	}
	state, err := auth.RandomState()
	if err != nil {
		return err
	}
	p.Verifier, p.Challenge, p.State = pair.Verifier, pair.Challenge, state
	if c.Kind == KindMCP {
		az, cl, meta, err := h.MCP.Register(ctx, h.Env, *c.MCP, c.Redirect)
		if err != nil {
			h.logf("aoh oauth: flow %s: registering with the server: %s", f.n, errClass(err))
			return fail(reasonOf(err))
		}
		p.Authorize, p.MCPClient, p.MCPMeta = &az, &cl, meta
	}
	// The file first: a crash before the request rewrites the same pair.
	if err := store.save(f.n, p); err != nil {
		return err
	}
	return h.putRequest(ctx, f.n, p.request())
}

// finish redeems the code of a pending flow.
func (h *Host) finish(ctx context.Context, store pendingStore, f *flow, p pending) error {
	code := *f.code
	end := func(reason string) error {
		p.Status, p.Reason = StatusFailed, reason
		p.Verifier, p.MCPClient, p.MCPMeta = "", nil, nil
		if err := store.save(f.n, p); err != nil {
			return err
		}
		return h.putRequest(ctx, f.n, p.request())
	}
	if subtle.ConstantTimeCompare([]byte(code.State), []byte(p.State)) != 1 {
		return end(ReasonStateMismatch)
	}
	if code.Error != "" || code.Code == "" {
		return end(ReasonDenied)
	}
	if p.Redeeming {
		// The last redeem did not finish here: the code may be spent.
		h.logf("aoh oauth: flow %s: a redeem was interrupted; not sending the code again", f.n)
		return end(ReasonCodeRejected)
	}
	p.Redeeming = true
	if err := store.save(f.n, p); err != nil {
		return err
	}
	r := Redeem{Code: code.Code, Verifier: p.Verifier, Redirect: p.Redirect, Client: f.client.Client}
	var g Grant
	var err error
	switch p.Kind {
	case KindMCP:
		if p.MCPClient != nil {
			r.Client = *p.MCPClient
		}
		g, err = h.MCP.Exchange(ctx, h.Env, *f.client.MCP, p.MCPMeta, r)
	default:
		g, err = h.Providers[p.Provider].Exchange(ctx, h.Env, r)
	}
	if err != nil {
		h.logf("aoh oauth: flow %s: redeeming: %s", f.n, errClass(err))
		return end(reasonOf(err))
	}
	return h.complete(ctx, store, f, p, g)
}

// complete checks the grant's identity, stores it and maps the account.
func (h *Host) complete(ctx context.Context, store pendingStore, f *flow, p pending, g Grant) error {
	if want := f.client.ExpectKey; want != "" && g.Key() != want {
		return h.end(ctx, store, f, p, StatusFailed, ReasonIdentityMismatch)
	}
	source, id, identity, err := g.Store(ctx, h.Env)
	if err != nil {
		h.logf("aoh oauth: flow %s: storing the account: %s", f.n, errClass(err))
		return h.end(ctx, store, f, p, StatusFailed, ReasonStoreFailed)
	}
	p.Stored = &storedRef{Source: source, ID: id, Identity: identity, Display: g.Display()}
	p.Verifier, p.MCPClient, p.MCPMeta = "", nil, nil
	if err := store.save(f.n, p); err != nil {
		return err // Redeeming stays: a retry ends code_rejected, the row stays stored
	}
	return h.mapAccount(ctx, store, f, p)
}

// mapAccount maps the stored account (Verify) and ends the flow redeemed.
// A transient failure returns: the next tick maps again, never redeems.
func (h *Host) mapAccount(ctx context.Context, store pendingStore, f *flow, p pending) error {
	s := p.Stored
	// An MCP connection is no account (source ""): nothing to map.
	if s.Source == "" {
		p.Account = s.Display
		return h.end(ctx, store, f, p, StatusRedeemed, "")
	}
	if err := verifyAccount(ctx, h.Env.DB.DB, s.Source, s.ID, s.Identity); err != nil {
		h.logf("aoh oauth: flow %s: mapping the account: %s", f.n, errClass(err))
		if errors.Is(err, accounts.ErrAccountGone) {
			return h.end(ctx, store, f, p, StatusFailed, ReasonAccountGone)
		}
		if errors.Is(err, accounts.ErrIdentityMismatch) {
			return h.end(ctx, store, f, p, StatusFailed, ReasonIdentityMismatch)
		}
		return err // the next tick maps again (Stored is saved)
	}
	p.Account = s.Display
	return h.end(ctx, store, f, p, StatusRedeemed, "")
}

// verifyAccount maps a stored account (a test seam).
var verifyAccount = accounts.Verify

// end records a flow's outcome in its file, then the status record.
func (h *Host) end(ctx context.Context, store pendingStore, f *flow, p pending, status, reason string) error {
	p.Status, p.Reason = status, reason
	p.Verifier, p.MCPClient, p.MCPMeta = "", nil, nil
	if err := store.save(f.n, p); err != nil {
		return err
	}
	return h.putRequest(ctx, f.n, p.request())
}

// expire ends a flow past FlowTTL: the AOH deletes all three records (the
// Mac's too, spec §6.5 "cleaned by whichever side sees it expired") and
// its file.
func (h *Host) expire(ctx context.Context, store pendingStore, f *flow) error {
	names := []string{RequestName(f.n), ClientName(f.n), CodeName(f.n)}
	if err := h.Zone.Delete(ctx, names...); err != nil {
		return err
	}
	return store.remove(f.n)
}

func (h *Host) putRequest(ctx context.Context, n string, r RequestRecord) error {
	buf, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return h.Zone.Put(ctx, RequestName(n), buf)
}

// errClass is an error's class for a log line: the sentinel it wraps, never
// its text (a provider's answer can quote the code or a token).
func errClass(err error) string {
	switch {
	case errors.Is(err, ErrCodeRejected):
		return ReasonCodeRejected
	case errors.Is(err, ErrDPoPUnsupported):
		return ReasonDPoPUnsupported
	case errors.Is(err, ErrRegistrationUnsupported):
		return ReasonRegistrationUnsup
	case errors.Is(err, accounts.ErrAccountGone):
		return ReasonAccountGone
	case errors.Is(err, accounts.ErrIdentityMismatch):
		return ReasonIdentityMismatch
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return "canceled"
	}
	return "error"
}
