package hub

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"watchtower/internal/hub/hubtest"
	"watchtower/internal/hub/link"
	"watchtower/internal/hub/secure"
	hubslices "watchtower/internal/hub/slices"
	"watchtower/internal/hub/state"
	"watchtower/internal/hub/transport"
)

// The owner's grants chosen before Link, over the control socket (#3547).

// sidecarExec runs query on the hub's sidecar in dir through a second handle.
func sidecarExec(t *testing.T, dir, query string) {
	t.Helper()
	st, err := state.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	if err := st.WithTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(query)
		return err
	}); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

// sidecarDevice is phone's row in the sidecar in dir.
func sidecarDevice(t *testing.T, dir string, phone *hubtest.Phone) (state.Device, bool) {
	t.Helper()
	st, err := state.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	d, linked, err := st.Device(phone.ID().String())
	if err != nil {
		t.Fatal(err)
	}
	return d, linked
}

// TestConfirmRequestGrantsObject: no grants object and a null one are "no
// grants given"; one with a key missing is a line the hub cannot read.
func TestConfirmRequestGrantsObject(t *testing.T) {
	for _, line := range []string{`{"op":"confirm"}`, `{"op":"confirm","grants":null}`} {
		var r ControlRequest
		if err := json.Unmarshal([]byte(line), &r); err != nil || r.Grants != nil {
			t.Errorf("%s: grants %+v, %v, want none", line, r.Grants, err)
		}
	}
	var r ControlRequest
	if err := json.Unmarshal([]byte(`{"op":"confirm","grants":{"chat":true,"typing":true,"permissions":false}}`), &r); err == nil {
		t.Errorf("grants without start_sessions decode to %+v", r.Grants)
	}
}

func TestConfirmRefusesStartWithoutTyping(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r, _, c := startPairDesk(t, transport.KindRelay)
		sas, phone := slotSAS(t, r, c)
		if sas.Grants == nil || *sas.Grants != (link.PhoneGrants{Chat: true}) || sas.LinkedBefore == nil || *sas.LinkedBefore {
			t.Fatalf("a new phone's sas: grants %+v, linked before %v", sas.Grants, sas.LinkedBefore)
		}
		req := ControlRequest{Op: OpConfirm, Device: phone.ID().String(), Confirm: true, Code: sas.Code, Request: sas.Request,
			Grants: &link.PhoneGrants{StartSessions: true}}
		if a := confirmAnswer(t, c, req); a.Error != ErrClassBadRequest {
			t.Fatalf("starting without typing: %+v, want %s", a, ErrClassBadRequest)
		}
		if _, linked := sidecarDevice(t, r.dir, phone); linked {
			t.Fatal("the refused choice linked the phone")
		}
		// The request still waits: a corrected yes links with its grants.
		req.Grants = &link.PhoneGrants{Typing: true, StartSessions: true}
		if a := confirmAnswer(t, c, req); !a.OK {
			t.Fatalf("the corrected yes: %+v", a)
		}
		if d, linked := sidecarDevice(t, r.dir, phone); !linked || !d.TypingAllowed || !d.StartSessionsGranted || d.PermissionsAllowed {
			t.Fatalf("after the corrected yes: linked %v, %+v", linked, d)
		}
	})
}

func TestAFailedLinkAnswersFailed(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r, _, c := startPairDesk(t, transport.KindRelay)
		sas, phone := slotSAS(t, r, c)
		sidecarExec(t, r.dir, `CREATE TRIGGER fail_grants BEFORE UPDATE OF chat_allowed ON devices BEGIN SELECT RAISE(ABORT, 'test'); END`)
		a := confirmAnswer(t, c, ControlRequest{Op: OpConfirm, Device: phone.ID().String(), Confirm: true, Code: sas.Code,
			Grants: &link.PhoneGrants{Chat: true}})
		if a.Error != ErrClassFailed {
			t.Fatalf("a link whose grants fail to save: %+v, want %s", a, ErrClassFailed)
		}
		if _, linked := sidecarDevice(t, r.dir, phone); linked {
			t.Fatal("the phone is linked without its grants")
		}
	})
}

// nudgeSource records the hard nudges of its kind: PublishPastRetry's and
// PublishNow's, never PublishSoon's.
type nudgeSource struct {
	kind hubslices.Kind
	hard *[]hubslices.Kind
}

func (s nudgeSource) Kind() hubslices.Kind                          { return s.kind }
func (nudgeSource) Items(context.Context) ([]hubslices.Item, error) { return nil, nil }
func (s nudgeSource) Nudged(hard bool) {
	if hard {
		*s.hard = append(*s.hard, s.kind)
	}
}

// A link with grants may turn chat off, so the kinds a chat grant covers go
// at once, past a failure's retry, as after Allow; an answer that saved no
// grants moves none of them.
func TestLinkWithGrantsRepublishesChat(t *testing.T) {
	r := newRelayKeysRig(t, "relay")
	var hard []hubslices.Kind
	var srcs []hubslices.Source
	for _, k := range hubslices.AllKinds {
		srcs = append(srcs, nudgeSource{kind: k, hard: &hard})
	}
	h := &hubRuntime{sup: &supervisor{o: Options{}}, st: r.st, kr: r.kr, tr: r.tr}
	h.center = link.NewCenter(link.Config{Store: r.st, Keys: r.kr, Opener: secure.NewOpener(r.kr, r.kr), Clock: r.clock,
		Host: link.HostInfo{Name: "acme-host", RelayDeviceID: "relaydeviceidacme", RelayAuthPub: "cmVsYXktYXV0aC1wdWItYWNtZQ"}})
	h.pub = hubslices.NewPublisher(hubslices.Config{Store: r.st, Transport: r.tr, Sealer: secure.NewSealer(r.kr),
		DataZone: "data/hubtest-acme", Sources: srcs, Clock: r.clock})

	var phone *hubtest.Phone
	// answer has the phone ask again under a new code and the owner answer.
	answer := func(yes bool, g *link.PhoneGrants) []hubslices.Kind {
		t.Helper()
		lp, _, err := h.center.Issue()
		if err != nil {
			t.Fatal(err)
		}
		if phone == nil {
			phone, err = hubtest.FromLink(lp, r.tr, r.clock)
		} else {
			err = phone.UseLink(lp)
		}
		if err != nil {
			t.Fatal(err)
		}
		zone := transport.PairZone("slot1")
		if err := phone.Hello(zone); err != nil {
			t.Fatal(err)
		}
		batch, err := r.tr.Changes(context.Background(), zone, 0)
		if err != nil || len(batch.Changed) == 0 {
			t.Fatalf("the hello in the pairing slot: %d records, %v", len(batch.Changed), err)
		}
		rec := batch.Changed[len(batch.Changed)-1]
		p, err := h.center.HandleHello(zone, rec.Name, rec.Envelope)
		if err != nil || p.Code == "" {
			t.Fatalf("HandleHello = %+v, %v", p, err)
		}
		pl := &pairListener{codes: map[string]pairShown{strings.ToUpper(p.DeviceID): {code: p.Code, request: p.Request, nonce: lp.Nonce}}}
		hard = nil
		if a := h.confirm(ControlRequest{Op: OpConfirm, Device: p.DeviceID, Confirm: yes, Grants: g}, pl); !a.OK {
			t.Fatalf("confirm = %+v", a)
		}
		return hard
	}

	if got := answer(true, nil); len(got) != 0 {
		t.Errorf("a link without grants republished %v", got)
	}
	got := answer(true, &link.PhoneGrants{})
	want := slices.Clone(grantKinds)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("a re-link with chat off republished %v, want %v", got, want)
	}
	if got := answer(false, &link.PhoneGrants{Chat: true}); len(got) != 0 {
		t.Errorf("a refusal with grants republished %v", got)
	}
}
