package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// The Mac's side of a flow (`watchtower aoh signin`).

// ErrFlowExpired is a flow the Mac saw pass FlowTTL (the AOH away, the
// owner slow in the browser).
var ErrFlowExpired = errors.New("aoh oauth: the sign-in expired before the always-on host answered")

// Event is one step of a sign-in, for --stream.
type Event struct {
	Step    string `json:"step"` // started, authorize, code_sent, redeemed, failed, expired
	Reason  string `json:"reason,omitempty"`
	Account string `json:"account,omitempty"`
}

// Browser runs the provider's browser step on the Mac for the AOH's
// request: it builds the authorize URL from the request's challenge, state
// and redirect (and the Mac's client), opens it, and waits for the
// loopback callback. It returns the code record to send. The Mac's
// loopback handler refuses a callback with another state; the AOH checks
// the state again on redeem (the record's State is the request's).
// Browse's context ends when the flow ends while the browser is open (the
// AOH expired or failed it, relay time past FlowTTL).
type Browser func(ctx context.Context, req RequestRecord) (CodeRecord, error)

// Signin is one sign-in from the Mac.
type Signin struct {
	Zone   Zone
	Start  ClientRecord
	Browse Browser // nil for an ICS flow (no browser step)
	// Poll is the interval between reads of the zone; 0: one second.
	Poll time.Duration
	// Progress gets each step; nil: none.
	Progress func(Event)
}

// Run writes the client record, waits for the AOH's request, runs the
// browser step, sends the code and waits for the AOH's status. It deletes
// the Mac's own records (client, code) once the flow ended, whatever the
// end, so the AOH can delete its request (spec §6.5). The Mac crashing
// mid-flow leaves them: the flow expires after FlowTTL and either side
// cleans it.
func (s Signin) Run(ctx context.Context) (RequestRecord, error) {
	n, err := NewFlowID()
	if err != nil {
		return RequestRecord{}, err
	}
	s.Start.Format = Format
	buf, err := json.Marshal(s.Start)
	if err != nil {
		return RequestRecord{}, err
	}
	if err := s.Zone.Put(ctx, ClientName(n), buf); err != nil {
		return RequestRecord{}, err
	}
	s.emit(Event{Step: "started"})
	defer func() {
		// The Mac's records go whatever happened; a fresh context so a
		// cancelled sign-in still cleans up.
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		_ = s.Zone.Delete(cctx, ClientName(n), CodeName(n))
	}()
	req, err := s.wait(ctx, n, func(r RequestRecord) bool { return r.Final() || r.Status == StatusPending })
	if err != nil || req.Final() {
		return s.end(req, err)
	}
	if s.Browse == nil {
		return s.end(RequestRecord{}, fmt.Errorf("aoh oauth: no browser step for a %s flow", req.Kind))
	}
	s.emit(Event{Step: "authorize"})
	code, ended, err := s.browse(ctx, n, req)
	if ended != nil {
		return s.end(ended.req, ended.err)
	}
	if err != nil {
		return s.end(RequestRecord{}, err)
	}
	code.Format = Format
	if buf, err = json.Marshal(code); err != nil {
		return RequestRecord{}, err
	}
	if err := s.Zone.Put(ctx, CodeName(n), buf); err != nil {
		return s.end(RequestRecord{}, err)
	}
	s.emit(Event{Step: "code_sent"})
	req, err = s.wait(ctx, n, RequestRecord.Final)
	return s.end(req, err)
}

type flowEnd struct {
	req RequestRecord
	err error
}

// browse runs the browser step while it watches the zone: an owner who
// closes the browser leaves no callback, and the flow must still end when
// the AOH ends it or it expires. ended is the flow's end seen while the
// browser was open (Browse then got a cancelled context).
func (s Signin) browse(ctx context.Context, n string, req RequestRecord) (CodeRecord, *flowEnd, error) {
	bctx, cancel := context.WithCancel(ctx)
	defer cancel()
	watched := make(chan flowEnd, 1)
	go func() {
		r, err := s.wait(bctx, n, RequestRecord.Final)
		watched <- flowEnd{r, err}
		if err == nil || errors.Is(err, ErrFlowExpired) {
			cancel()
		}
	}()
	code, err := s.Browse(bctx, req)
	cancel()
	w := <-watched
	if w.err == nil || errors.Is(w.err, ErrFlowExpired) {
		return CodeRecord{}, &w, nil
	}
	return code, nil, err
}

func (s Signin) end(req RequestRecord, err error) (RequestRecord, error) {
	switch {
	case errors.Is(err, ErrFlowExpired):
		s.emit(Event{Step: "expired", Reason: ReasonExpired})
	case err != nil:
		s.emit(Event{Step: "failed", Reason: "error"})
	case req.Status == StatusRedeemed:
		s.emit(Event{Step: "redeemed", Account: req.Account})
	default:
		s.emit(Event{Step: "failed", Reason: req.Reason})
	}
	return req, err
}

func (s Signin) emit(e Event) {
	if s.Progress != nil {
		s.Progress(e)
	}
}

// wait reads the zone until flow n's request satisfies done, the flow
// expires in relay time, or ctx ends.
func (s Signin) wait(ctx context.Context, n string, done func(RequestRecord) bool) (RequestRecord, error) {
	poll := s.Poll
	if poll <= 0 {
		poll = time.Second
	}
	t := time.NewTicker(poll)
	defer t.Stop()
	for {
		entries, now, err := s.Zone.Records(ctx)
		if err == nil {
			f := group(entries)[n]
			switch {
			case f == nil || f.client == nil:
				// Our start is gone: the AOH expired the flow.
				return RequestRecord{}, ErrFlowExpired
			case f.request != nil && done(*f.request):
				return *f.request, nil
			case f.expired(now):
				return RequestRecord{}, ErrFlowExpired
			}
		}
		select {
		case <-ctx.Done():
			return RequestRecord{}, ctx.Err()
		case <-t.C:
		}
	}
}
