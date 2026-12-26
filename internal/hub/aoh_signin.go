package hub

import (
	"context"
	"errors"
	"log"

	"watchtower/internal/aoh/link"
	"watchtower/internal/aoh/oauth"
	"watchtower/internal/hub/transport"
)

// Signing the always-on host in (Task 24, spec §5.1), on the primary.
//
// `watchtower aoh signin` sends aoh_signin with the flow's client record;
// the hub writes it into the peer zone and streams aoh_signin_step events:
// the AOH's request (challenge, state, redirect) comes as step "authorize"
// with OAuthRequest set, the CLI runs the browser and sends the callback
// back with aoh_signin_code, and aoh_signin_done ends the stream with the
// AOH's status. The browser and the loopback listener stay in the CLI: the
// hub never opens a browser. The client secret crosses only this local
// socket and the sealed oauth/<n>/client record.
//
// Failures: the connection closing mid-flow cancels the sign-in, and its
// own records are deleted (oauth.Signin's deferred cleanup); the hub
// stopping does the same; the AOH away leaves the flow to expire after
// oauth.FlowTTL of relay time, reported as reason "expired".
const (
	OpAOHSignin     = "aoh_signin"
	OpAOHSigninCode = "aoh_signin_code"
	OpAOHAccounts   = "aoh_accounts"

	EventAOHSigninStep = "aoh_signin_step"
	EventAOHSigninDone = "aoh_signin_done"

	AOHErrNotLinked = "not_linked"
)

// aohSigninSession is a connection's running sign-in.
type aohSigninSession struct {
	code   chan oauth.CodeRecord // buffered 1: one callback per flow
	cancel context.CancelFunc
	done   chan struct{}
}

func (a *aohSigninSession) stop() {
	if a == nil {
		return
	}
	a.cancel()
	<-a.done
}

// aohPeer is what a sign-in or an accounts read needs: the relay, the
// workspace link's peer zone and keys, read fresh (a link made since the
// hub started counts).
type aohPeer struct {
	rt   *hubRuntime
	t    transport.Transport
	zone string
	keys oauth.Keys
	aoh  string // the AOH's hub id
}

func (s *supervisor) aohPeerOf(hold bool) (aohPeer, ControlAnswer) {
	st, ks, err := link.Open(s.o.Dir)
	switch {
	case errors.Is(err, link.ErrNotLinked):
		return aohPeer{}, ControlAnswer{Error: AOHErrNotLinked}
	case err != nil:
		return aohPeer{}, ControlAnswer{Error: aohErrClass(err)}
	case st.Role != link.RolePrimary || st.Linking != "":
		return aohPeer{}, ControlAnswer{Error: AOHErrNotLinked}
	}
	var p aohPeer
	a := s.withHub(func(h *hubRuntime) ControlAnswer {
		t := h.relayT()
		if t == nil {
			return ControlAnswer{Error: AOHErrNoRelay}
		}
		if hold {
			h.wg.Add(1) // under hubMu: stop has not begun; it waits for us
		}
		p = aohPeer{rt: h, t: t, zone: transport.PeerZone(st.WorkspaceLinkID), keys: ks, aoh: st.AOH.HubID}
		return ControlAnswer{OK: true}
	})
	return p, a
}

// aohSigninControl handles the sign-in ops of one connection; ok is false
// for any other op. run, when not nil, starts the sign-in once its answer
// is written.
func (s *supervisor) aohSigninControl(ctx context.Context, r ControlRequest, w *answerWriter, cur **aohSigninSession) (a ControlAnswer, run func(), ok bool) {
	switch r.Op {
	case OpAOHAccounts:
		return s.aohAccounts(ctx), nil, true
	case OpAOHSigninCode:
		if *cur == nil || r.OAuthCode == nil {
			return ControlAnswer{Error: ErrClassNoRequest}, nil, true
		}
		select {
		case (*cur).code <- *r.OAuthCode:
			return ControlAnswer{OK: true}, nil, true
		default:
			return ControlAnswer{Error: AOHErrAnswered}, nil, true
		}
	case OpAOHSignin:
	default:
		return ControlAnswer{}, nil, false
	}
	if r.OAuthStart == nil {
		return ControlAnswer{Error: ErrClassBadRequest}, nil, true
	}
	if *cur != nil {
		select {
		case <-(*cur).done:
		default:
			return ControlAnswer{Error: AOHErrBusy}, nil, true
		}
	}
	p, ans := s.aohPeerOf(true)
	if ans.Error != "" {
		return ans, nil, true
	}
	sctx, cancel := context.WithCancel(ctx)
	stopWithHub := context.AfterFunc(p.rt.ctx, cancel)
	sess := &aohSigninSession{code: make(chan oauth.CodeRecord, 1), cancel: cancel, done: make(chan struct{})}
	*cur = sess
	send := func(a ControlAnswer) { a.Op = OpAOHSignin; w.write(a) }
	start := *r.OAuthStart
	body := func() {
		defer close(sess.done)
		defer p.rt.wg.Done()
		defer stopWithHub()
		defer cancel()
		sg := oauth.Signin{
			Zone:  &oauth.TransportZone{T: p.t, Zone: p.zone, Keys: p.keys},
			Start: start,
			Browse: func(ctx context.Context, req oauth.RequestRecord) (oauth.CodeRecord, error) {
				send(ControlAnswer{Event: EventAOHSigninStep, OK: true, Reason: "authorize", OAuthRequest: &req})
				select {
				case c := <-sess.code:
					return c, nil
				case <-ctx.Done():
					return oauth.CodeRecord{}, ctx.Err()
				}
			},
			Progress: func(e oauth.Event) {
				if e.Step == "started" || e.Step == "code_sent" {
					send(ControlAnswer{Event: EventAOHSigninStep, OK: true, Reason: e.Step})
				}
			},
		}
		if start.Kind == oauth.KindICS {
			sg.Browse = nil
		}
		req, err := sg.Run(sctx)
		switch {
		case errors.Is(err, oauth.ErrFlowExpired):
			send(ControlAnswer{Event: EventAOHSigninDone, Error: oauth.ReasonExpired})
		case err != nil:
			class := aohErrClass(err)
			log.Printf("hub: always-on sign-in ended (%s)", class)
			send(ControlAnswer{Event: EventAOHSigninDone, Error: class})
		case req.Status == oauth.StatusRedeemed:
			send(ControlAnswer{Event: EventAOHSigninDone, OK: true, Name: req.Account})
		default:
			send(ControlAnswer{Event: EventAOHSigninDone, Error: req.Reason})
		}
	}
	return ControlAnswer{OK: true}, func() { go body() }, true
}

// aohAccounts answers the AOH's own sign-ins from applied/<aoh>.
func (s *supervisor) aohAccounts(ctx context.Context) ControlAnswer {
	p, ans := s.aohPeerOf(false)
	if ans.Error != "" {
		return ans
	}
	l, err := oauth.ReadHostList(ctx, p.t, p.zone, p.keys, p.aoh)
	if err != nil {
		return ControlAnswer{Error: aohErrClass(err)}
	}
	return ControlAnswer{OK: true, AOHAccounts: &l}
}
