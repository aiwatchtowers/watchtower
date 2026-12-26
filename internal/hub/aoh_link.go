package hub

import (
	"context"
	"errors"
	"log"
	"sync"
	"time"

	"watchtower/internal/aoh/link"
	"watchtower/internal/aoh/peer"
	"watchtower/internal/hub/identity"
)

// The workspace link (always-on hub spec §5, internal/aoh/link) runs inside
// the hub: only the running hub holds the relay transport (and the sidecar
// it needs), so `watchtower aoh link` and `aoh accept` drive it over the
// control socket as `hub pair` does. One connection runs at most one link;
// closing the connection, or the hub stopping, cancels it.
//
//	aoh_link    (the AOH)     → {ok}, then events aoh_code (Code, ExpiresAt), aoh_sas (Code), aoh_done
//	aoh_accept  (the primary, Code = the link code; none resumes an
//	            unfinished link) → {ok}, then aoh_sas, aoh_done
//	aoh_confirm (Confirm, Code = the SAS the owner was shown) → the owner's
//	            answer to the aoh_sas on screen
//
// An aoh_confirm is refused no_request with no aoh_sas shown on this
// connection's link, no_code for a yes without the SAS, code_changed for
// another SAS than the one shown, and answered once one answer is taken.
//
// aoh_done carries OK (NoKey: the linked phones that got no workspace key,
// with the reason), or Error (an AOHErr… class or failed) with Reason, the
// link's error text: it never holds a code, a SAS or a key, and a relay
// refusal in it is the relay's own words (link's relayError).
// waiting_for_aoh is not a failure: the keys are out and the primary waits
// for the AOH's ack; aoh_accept with no code finishes it later.
const (
	OpAOHLink    = "aoh_link"
	OpAOHAccept  = "aoh_accept"
	OpAOHConfirm = "aoh_confirm"

	EventAOHCode = "aoh_code"
	EventAOHSAS  = "aoh_sas"
	EventAOHDone = "aoh_done"
)

// The error classes of aoh_done.
const (
	AOHErrRefused         = "refused"
	AOHErrCodeUnusable    = "code_unusable"
	AOHErrBadCode         = "bad_code"
	AOHErrAlreadyLinked   = "already_linked"
	AOHErrLinkedElsewhere = "linked_elsewhere"
	AOHErrIsAOH           = "is_aoh"
	AOHErrBusy            = "busy"
	AOHErrNoRelay         = "no_relay"
	AOHErrAnswered        = "answered"
	AOHErrNoLinkToResume  = "no_link_to_resume"
	AOHErrWaiting         = "waiting_for_aoh"
)

// aohLinkState is the workspace link a hub start read (link.Open): st and
// keys on a linked host, err when aoh.json or the key ring is unreadable.
// Nothing reads it before Task 12, whose lease gate must treat err as a link
// it cannot vouch for (fail closed: no gated phase), never as no link.
type aohLinkState struct {
	st   *link.State
	keys *peer.KeyStore
	err  error
}

// loadAOHLink reads the workspace link at a hub start (Task 10's restart
// case). The log names the role or the error class, never ids or paths.
func loadAOHLink(dir string) aohLinkState {
	st, ks, err := link.Open(dir)
	switch {
	case errors.Is(err, link.ErrNotLinked):
		return aohLinkState{}
	case err != nil:
		log.Printf("hub: the workspace link is unreadable (%s); always-on work stays off", errClass(err))
		return aohLinkState{err: err}
	}
	log.Printf("hub: workspace link loaded (%s)", st.Role)
	return aohLinkState{st: &st, keys: ks}
}

// aohSession is a connection's running link. mu guards shown (the SAS on
// screen, "" before the first aoh_sas) and answered: the link's ask writes
// them, the connection's aoh_confirm reads them.
type aohSession struct {
	confirm chan bool
	cancel  context.CancelFunc
	done    chan struct{}

	mu       sync.Mutex
	shown    string
	answered bool
}

// answer hands the owner's answer to the waiting prompt: refused unless it
// names the SAS shown and is the first answer to it.
func (a *aohSession) answer(r ControlRequest) ControlAnswer {
	a.mu.Lock()
	defer a.mu.Unlock()
	switch {
	case a.shown == "":
		return ControlAnswer{Error: ErrClassNoRequest}
	case a.answered:
		return ControlAnswer{Error: AOHErrAnswered}
	case r.Code == "" && r.Confirm:
		return ControlAnswer{Error: ErrClassNoCode}
	case r.Code != "" && r.Code != a.shown:
		return ControlAnswer{Error: ErrClassCodeChanged}
	}
	a.answered = true
	a.confirm <- r.Confirm // buffered, and only one answer is ever taken
	return ControlAnswer{OK: true}
}

// stop cancels the link and waits for it to end.
func (a *aohSession) stop() {
	if a == nil {
		return
	}
	a.cancel()
	<-a.done
}

// aohControl handles the workspace link ops of one connection; ok is false
// for any other op. cur is the connection's session. run, when not nil,
// starts the link: the caller calls it once the answer is written, so the
// link's events never come before it. A run not called (the connection
// went away) leaves the session to be stopped by the connection's end.
func (s *supervisor) aohControl(ctx context.Context, r ControlRequest, w *answerWriter, cur **aohSession) (a ControlAnswer, run func(), ok bool) {
	switch r.Op {
	case OpAOHConfirm:
		if *cur == nil {
			return ControlAnswer{Error: ErrClassNoRequest}, nil, true
		}
		return (*cur).answer(r), nil, true
	case OpAOHLink, OpAOHAccept:
	default:
		return ControlAnswer{}, nil, false
	}
	if *cur != nil {
		select {
		case <-(*cur).done:
		default:
			return ControlAnswer{Error: AOHErrBusy}, nil, true
		}
	}
	var (
		rt    *hubRuntime
		relay link.Relay
	)
	if a := s.withHub(func(h *hubRuntime) ControlAnswer {
		lr, ok := h.relayT().(link.Relay)
		if !ok || lr == nil {
			return ControlAnswer{Error: AOHErrNoRelay}
		}
		h.wg.Add(1) // under hubMu: stop has not begun; it waits for us
		rt, relay = h, lr
		return ControlAnswer{OK: true}
	}); a.Error != "" {
		return a, nil, true
	}
	sctx, cancel := context.WithCancel(ctx)
	stopWithHub := context.AfterFunc(rt.ctx, cancel)
	sess := &aohSession{confirm: make(chan bool, 1), cancel: cancel, done: make(chan struct{})}
	*cur = sess
	self := link.Host{Identity: rt.id, RelayID: rt.relayID}
	op := r.Op
	send := func(a ControlAnswer) { a.Op = op; w.write(a) }
	ask := func(ctx context.Context, sas string) (bool, error) {
		sess.mu.Lock()
		sess.shown, sess.answered = sas, false
		sess.mu.Unlock()
		send(ControlAnswer{Event: EventAOHSAS, Code: sas})
		select {
		case yes := <-sess.confirm:
			return yes, nil
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
	body := func() {
		defer close(sess.done)
		defer rt.wg.Done()
		defer stopWithHub()
		defer cancel()
		var (
			err   error
			noKey []link.PhoneSkip
		)
		if op == OpAOHLink {
			l := &link.Link{HubDir: s.o.Dir, Self: self, Relay: relay, Confirm: ask,
				ShowCode: func(code string, exp time.Time) {
					send(ControlAnswer{Event: EventAOHCode, Code: code, ExpiresAt: &exp})
				},
				// The seed start (Task 17) hooks in here.
				OnLinked: nil,
			}
			_, err = l.Run(sctx)
		} else {
			a := &link.Accept{HubDir: s.o.Dir, Self: self, Relay: relay, Code: r.Code, Confirm: ask,
				Phones: func() ([]link.Phone, error) { return linkedPhones(rt) },
				// Re-read before a phone becomes a reader and before its
				// keybox: an unlink in between keeps it out (a later one
				// is Task 34's).
				PhoneLinked: func(id string) (bool, error) { return phoneLinked(rt, id) }}
			var res link.Result
			res, err = a.Run(sctx)
			noKey = res.NoKey
		}
		if err != nil {
			class := aohErrClass(err)
			log.Printf("hub: workspace link ended (%s)", class)
			send(ControlAnswer{Event: EventAOHDone, Error: class, Reason: err.Error(), NoKey: noKey})
			return
		}
		send(ControlAnswer{Event: EventAOHDone, OK: true, NoKey: noKey})
	}
	return ControlAnswer{OK: true}, func() { go body() }, true
}

// linkedPhones is the hub's linked phones with what a keybox needs.
func linkedPhones(h *hubRuntime) ([]link.Phone, error) {
	devs, err := h.st.Devices()
	if err != nil {
		return nil, err
	}
	out := make([]link.Phone, 0, len(devs))
	for _, d := range devs {
		out = append(out, link.Phone{DeviceID: d.ID, Name: d.Name, RelayID: d.RelayDeviceID, AgreementKey: d.AgreementKey})
	}
	return out, nil
}

// phoneLinked says whether the phone is still linked to this hub.
func phoneLinked(h *hubRuntime, id string) (bool, error) {
	devs, err := h.st.Devices()
	if err != nil {
		return false, err
	}
	for _, d := range devs {
		if d.ID == id {
			return true, nil
		}
	}
	return false, nil
}

func aohErrClass(err error) string {
	for _, c := range []struct {
		err   error
		class string
	}{
		// ErrLinkedElsewhere first: that refusal may carry another link
		// error from finishing the old link.
		{link.ErrLinkedElsewhere, AOHErrLinkedElsewhere},
		{link.ErrRefused, AOHErrRefused}, {link.ErrCodeUnusable, AOHErrCodeUnusable}, {link.ErrBadCode, AOHErrBadCode},
		{link.ErrAlreadyLinked, AOHErrAlreadyLinked},
		{link.ErrIsAOH, AOHErrIsAOH}, {link.ErrBusy, AOHErrBusy}, {identity.ErrNoIdentity, ErrClassNoIdentity},
		{link.ErrNoLinkToResume, AOHErrNoLinkToResume}, {link.ErrWaitingForAOH, AOHErrWaiting},
	} {
		if errors.Is(err, c.err) {
			return c.class
		}
	}
	return ErrClassFailed
}
