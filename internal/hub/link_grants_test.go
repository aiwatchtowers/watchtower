package hub

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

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
// grants given"; in a yes, one with a key missing is a line the hub cannot
// read.
func TestConfirmRequestGrantsObject(t *testing.T) {
	for _, line := range []string{`{"op":"confirm"}`, `{"op":"confirm","grants":null}`} {
		var r ControlRequest
		if err := json.Unmarshal([]byte(line), &r); err != nil || r.Grants != nil {
			t.Errorf("%s: grants %+v, %v, want none", line, r.Grants, err)
		}
	}
	var r ControlRequest
	if err := json.Unmarshal([]byte(`{"op":"confirm","confirm":true,"grants":{"chat":true,"typing":true,"permissions":false}}`), &r); err == nil {
		t.Errorf("grants without start_sessions decode to %+v", r.Grants)
	}
}

// badGrants are grants values no choice can be read from.
var badGrants = map[string]string{
	"missing key": `{"chat":true,"typing":true,"permissions":false}`,
	"null key":    `{"chat":true,"typing":null,"start_sessions":false,"permissions":false}`,
	"no object":   `"all"`,
}

// rawConfirm sends the owner's answer to sas with grants as written and reads
// the hub's next line that is no pairing event.
func rawConfirm(t *testing.T, c *ControlClient, sas ControlAnswer, yes bool, grants string) ControlAnswer {
	t.Helper()
	line := fmt.Sprintf(`{"op":"confirm","device":%q,"confirm":%v,"code":%q,"request":%q,"grants":%s}`+"\n",
		sas.DeviceID, yes, sas.Code, sas.Request, grants)
	if _, err := io.WriteString(c.c, line); err != nil {
		t.Fatal(err)
	}
	_ = c.SetReadDeadline(time.Now().Add(time.Minute))
	defer func() { _ = c.SetReadDeadline(time.Time{}) }()
	for {
		a, err := c.Next()
		if err != nil {
			t.Fatalf("waiting for the confirm's answer: %v", err)
		}
		if a.Event == "" {
			return a
		}
	}
}

// A no refuses the phone whatever its grants say (spec §2: ignored).
func TestANoIgnoresItsGrants(t *testing.T) {
	for name, grants := range badGrants {
		t.Run(name, func(t *testing.T) {
			bubble(t, func(t *testing.T) {
				r, _, c := startPairDesk(t, transport.KindRelay)
				sas, phone := slotSAS(t, r, c)
				if a := rawConfirm(t, c, sas, false, grants); !a.OK || a.Op != OpConfirm {
					t.Fatalf("a no with grants %s: %+v, want ok", grants, a)
				}
				yes := ControlRequest{Op: OpConfirm, Device: phone.ID().String(), Confirm: true, Code: sas.Code, Request: sas.Request}
				if a := confirmAnswer(t, c, yes); a.OK {
					t.Fatalf("a yes after the no: %+v, want it refused", a)
				}
				if _, linked := sidecarDevice(t, r.dir, phone); linked {
					t.Fatal("the refused phone is linked")
				}
			})
		})
	}
}

// A yes whose grants cannot be read changes nothing: bad_request, the stream
// stays open and the request waits for a corrected yes.
func TestAYesWithUnreadableGrantsIsRefused(t *testing.T) {
	for name, grants := range badGrants {
		t.Run(name, func(t *testing.T) {
			bubble(t, func(t *testing.T) {
				r, _, c := startPairDesk(t, transport.KindRelay)
				sas, phone := slotSAS(t, r, c)
				if a := rawConfirm(t, c, sas, true, grants); a.OK || a.Error != ErrClassBadRequest {
					t.Fatalf("a yes with grants %s: %+v, want %s", grants, a, ErrClassBadRequest)
				}
				if _, linked := sidecarDevice(t, r.dir, phone); linked {
					t.Fatal("the unreadable yes linked the phone")
				}
				good := `{"chat":false,"typing":true,"start_sessions":false,"permissions":false}`
				if a := rawConfirm(t, c, sas, true, good); !a.OK {
					t.Fatalf("the corrected yes on the same stream: %+v", a)
				}
				if d, linked := sidecarDevice(t, r.dir, phone); !linked || !d.TypingAllowed {
					t.Fatalf("after the corrected yes: linked %v, %+v", linked, d)
				}
			})
		})
	}
}

// A sas whose grants cannot be read still reaches the reader, without grants
// and with the rest of its line; no value is guessed.
func TestNextReadsASASWithUnusableGrants(t *testing.T) {
	const full = `{"chat":true,"typing":false,"start_sessions":false,"permissions":true}`
	lines := map[string]string{"null": "null", "full": full}
	maps.Copy(lines, badGrants)
	for name, grants := range lines {
		t.Run(name, func(t *testing.T) {
			stream := `{"event":"sas","ok":true,"device_id":"PHONE-A","name":"iPhone A","code":"1234","request":"req-1","linked_before":true,"grants":` +
				grants + `}` + "\n" + `{"event":"linked","ok":true,"device_id":"PHONE-A"}` + "\n"
			c := &ControlClient{dec: json.NewDecoder(strings.NewReader(stream))}
			a, err := c.Next()
			if err != nil {
				t.Fatalf("Next: %v", err)
			}
			if a.Event != link.EventSAS || !a.OK || a.DeviceID != "PHONE-A" || a.Name != "iPhone A" || a.Code != "1234" ||
				a.Request != "req-1" || a.LinkedBefore == nil || !*a.LinkedBefore {
				t.Errorf("the rest of the line: %+v", a)
			}
			if name == "full" {
				if a.Grants == nil || *a.Grants != (link.PhoneGrants{Chat: true, Permissions: true}) {
					t.Errorf("grants %+v, want the four sent", a.Grants)
				}
			} else if a.Grants != nil {
				t.Errorf("grants %+v, want none", *a.Grants)
			}
			if a, err := c.Next(); err != nil || a.Event != link.EventLinked {
				t.Errorf("the next line: %+v, %v", a, err)
			}
		})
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

// asksAgain has phone ask once more, under a new code of stream c through
// slot, and returns the new question's sas.
func asksAgain(t *testing.T, r *deskRig, c *ControlClient, phone *hubtest.Phone, slot string) ControlAnswer {
	t.Helper()
	if err := phone.UseLink(pairCode(t, c)); err != nil {
		t.Fatal(err)
	}
	if err := phone.Hello(transport.PairZone(slot)); err != nil {
		t.Fatal(err)
	}
	r.fake.SendEvent(transport.Event{Control: &transport.Control{Kind: transport.PairingOpened, Detail: slot}})
	_ = c.SetReadDeadline(time.Now().Add(time.Minute))
	defer func() { _ = c.SetReadDeadline(time.Time{}) }()
	a, err := c.Next()
	if err != nil || a.Event != link.EventSAS || !strings.EqualFold(a.DeviceID, phone.ID().String()) {
		t.Fatalf("waiting for the new sas: %+v, %v", a, err)
	}
	return a
}

// A yes with grants names the request it was chosen for: without it the
// stream's newest request would take a choice made for the one it replaced.
func TestConfirmWithGrantsNeedsTheRequest(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r, _, c := startPairDesk(t, transport.KindRelay)
		first, phone := slotSAS(t, r, c)
		now := asksAgain(t, r, c, phone, "slot2")
		if now.Request == "" || now.Request == first.Request {
			t.Fatalf("the request was not replaced: %q, then %q", first.Request, now.Request)
		}
		chosen := link.PhoneGrants{Typing: true, Permissions: true}
		req := ControlRequest{Op: OpConfirm, Device: phone.ID().String(), Confirm: true, Grants: &chosen}
		if a := confirmAnswer(t, c, req); a.Error != ErrClassBadRequest {
			t.Errorf("a yes with grants and no request: %+v, want %s", a, ErrClassBadRequest)
		}
		if d, linked := sidecarDevice(t, r.dir, phone); linked {
			t.Fatalf("it linked the phone: %+v", d)
		}
		// The request still waits for a yes that names it.
		req.Request = now.Request
		if a := confirmAnswer(t, c, req); !a.OK {
			t.Fatalf("the yes that names the request: %+v", a)
		}
		d, linked := sidecarDevice(t, r.dir, phone)
		if got := (link.PhoneGrants{Chat: d.ChatAllowed, Typing: d.TypingAllowed, StartSessions: d.StartSessionsGranted,
			Permissions: d.PermissionsAllowed}); !linked || got != chosen {
			t.Fatalf("linked %v with %+v, want %+v", linked, got, chosen)
		}
		// Without grants the stream's last request still stands in.
		asksAgain(t, r, c, phone, "slot3")
		if a := confirmAnswer(t, c, ControlRequest{Op: OpConfirm, Device: phone.ID().String(), Confirm: true}); !a.OK {
			t.Fatalf("a yes without grants and request: %+v", a)
		}
	})
}

// Unlink takes the waiting request with it, whether the phone was linked
// before or not: the owner's yes then finds no request and creates no phone.
func TestUnlinkWhileARequestWaitsLeavesNothingToLink(t *testing.T) {
	for _, linkedBefore := range []bool{false, true} {
		t.Run(fmt.Sprintf("linked before %v", linkedBefore), func(t *testing.T) {
			bubble(t, func(t *testing.T) {
				r, _, c := startPairDesk(t, transport.KindRelay)
				sas, phone := slotSAS(t, r, c)
				yes := ControlRequest{Op: OpConfirm, Device: phone.ID().String(), Confirm: true, Code: sas.Code, Request: sas.Request,
					Grants: &link.PhoneGrants{Chat: true, Typing: true}}
				if linkedBefore {
					if a := confirmAnswer(t, c, yes); !a.OK {
						t.Fatalf("the first link: %+v", a)
					}
					sas = asksAgain(t, r, c, phone, "slot2")
					yes.Code, yes.Request = sas.Code, sas.Request
				}
				if sas.LinkedBefore == nil || *sas.LinkedBefore != linkedBefore {
					t.Fatalf("the sas says linked before %v, want %v", sas.LinkedBefore, linkedBefore)
				}
				other := r.dial()
				t.Cleanup(func() { _ = other.Close() })
				if a, err := other.Do(ControlRequest{Op: OpUnlink, Device: yes.Device}); err != nil || !a.OK {
					t.Fatalf("unlink: %+v, %v", a, err)
				}
				if a := confirmAnswer(t, c, yes); a.Error != ErrClassNoRequest {
					t.Errorf("a yes after the unlink: %+v, want %s", a, ErrClassNoRequest)
				}
				if d, linked := sidecarDevice(t, r.dir, phone); linked {
					t.Errorf("the unlinked phone has a row: %+v", d)
				}
			})
		})
	}
}

func TestAFailedLinkAnswersFailed(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r, _, c := startPairDesk(t, transport.KindRelay)
		sas, phone := slotSAS(t, r, c)
		sidecarExec(t, r.dir, `CREATE TRIGGER fail_grants BEFORE UPDATE OF chat_allowed ON devices BEGIN SELECT RAISE(ABORT, 'test'); END`)
		a := confirmAnswer(t, c, ControlRequest{Op: OpConfirm, Device: phone.ID().String(), Confirm: true, Code: sas.Code,
			Request: sas.Request, Grants: &link.PhoneGrants{Chat: true}})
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

// linkDesk is a hub runtime whose owner answers one phone's link requests.
type linkDesk struct {
	t     *testing.T
	r     *relayKeysRig
	h     *hubRuntime
	phone *hubtest.Phone
}

// newLinkDesk is a linkDesk publishing srcs.
func newLinkDesk(t *testing.T, srcs ...hubslices.Source) *linkDesk {
	t.Helper()
	r := newRelayKeysRig(t, "relay")
	h := &hubRuntime{sup: &supervisor{o: Options{}}, st: r.st, kr: r.kr, tr: r.tr}
	h.center = link.NewCenter(link.Config{Store: r.st, Keys: r.kr, Opener: secure.NewOpener(r.kr, r.kr), Clock: r.clock,
		Host: link.HostInfo{Name: "acme-host", RelayDeviceID: "relaydeviceidacme", RelayAuthPub: "cmVsYXktYXV0aC1wdWItYWNtZQ"}})
	h.pub = hubslices.NewPublisher(hubslices.Config{Store: r.st, Transport: r.tr, Sealer: secure.NewSealer(r.kr),
		DataZone: "data/hubtest-acme", Sources: srcs})
	return &linkDesk{t: t, r: r, h: h}
}

// answer has the phone ask (again) under a new code and the owner answer.
func (d *linkDesk) answer(yes bool, g *link.PhoneGrants) {
	d.t.Helper()
	lp, _, err := d.h.center.Issue()
	if err != nil {
		d.t.Fatal(err)
	}
	if d.phone == nil {
		d.phone, err = hubtest.FromLink(lp, d.r.tr, d.r.clock)
	} else {
		err = d.phone.UseLink(lp)
	}
	if err != nil {
		d.t.Fatal(err)
	}
	zone := transport.PairZone("slot1")
	if err := d.phone.Hello(zone); err != nil {
		d.t.Fatal(err)
	}
	batch, err := d.r.tr.Changes(context.Background(), zone, 0)
	if err != nil || len(batch.Changed) == 0 {
		d.t.Fatalf("the hello in the pairing slot: %d records, %v", len(batch.Changed), err)
	}
	rec := batch.Changed[len(batch.Changed)-1]
	p, err := d.h.center.HandleHello(zone, rec.Name, rec.Envelope)
	if err != nil || p.Code == "" {
		d.t.Fatalf("HandleHello = %+v, %v", p, err)
	}
	pl := &pairListener{codes: map[string]pairShown{strings.ToUpper(p.DeviceID): {code: p.Code, request: p.Request, nonce: lp.Nonce}}}
	if a := d.h.confirm(ControlRequest{Op: OpConfirm, Device: p.DeviceID, Confirm: yes, Request: p.Request, Grants: g}, pl); !a.OK {
		d.t.Fatalf("confirm = %+v", a)
	}
}

// failingSource counts the reads of its kind and fails while failing is set.
type failingSource struct {
	kind    hubslices.Kind
	failing *atomic.Bool
	reads   *atomic.Int32
}

func (s failingSource) Kind() hubslices.Kind { return s.kind }
func (s failingSource) Items(context.Context) ([]hubslices.Item, error) {
	s.reads.Add(1)
	if s.failing.Load() {
		return nil, errors.New("test: unreadable")
	}
	return nil, nil
}

// The kinds a link with grants moves do not wait out a failure's retry: a
// plain PublishNow would.
func TestLinkWithGrantsPublishesPastARetryHold(t *testing.T) {
	bubble(t, func(t *testing.T) {
		var failing atomic.Bool
		failing.Store(true)
		reads := map[hubslices.Kind]*atomic.Int32{}
		var srcs []hubslices.Source
		for _, k := range grantKinds {
			reads[k] = new(atomic.Int32)
			srcs = append(srcs, failingSource{kind: k, failing: &failing, reads: reads[k]})
		}
		d := newLinkDesk(t, srcs...)
		d.answer(true, nil)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- d.h.pub.Run(ctx) }()
		t.Cleanup(func() {
			cancel()
			<-done
		})
		// The bubble's clock stands still from here on: nothing below waits
		// on time, so the retry hold (RetryFirst) never runs out.
		started := time.Now()
		wantReads := func(when string, want int32) {
			t.Helper()
			synctest.Wait()
			for k, n := range reads {
				if got := n.Load(); got != want {
					t.Errorf("%s: %s read %d times, want %d", when, k, got, want)
				}
			}
		}
		wantReads("the failed first cycle", 1)
		failing.Store(false)
		d.h.pub.PublishNow(grantKinds...)
		wantReads("a PublishNow inside the retry hold", 1)
		d.answer(true, &link.PhoneGrants{})
		wantReads("a link with grants inside the retry hold", 2)
		if waited := time.Since(started); waited != 0 {
			t.Errorf("the clock moved %v: the hold may have run out", waited)
		}
	})
}

// A link with grants may turn chat off, so the kinds a chat grant covers go
// at once, past a failure's retry, as after Allow; an answer that saved no
// grants moves none of them.
func TestLinkWithGrantsRepublishesChat(t *testing.T) {
	var hard []hubslices.Kind
	var srcs []hubslices.Source
	for _, k := range hubslices.AllKinds {
		srcs = append(srcs, nudgeSource{kind: k, hard: &hard})
	}
	d := newLinkDesk(t, srcs...)
	answer := func(yes bool, g *link.PhoneGrants) []hubslices.Kind {
		t.Helper()
		hard = nil
		d.answer(yes, g)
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
