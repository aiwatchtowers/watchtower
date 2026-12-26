package relay

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"watchtower/internal/hub/relaytest"
	"watchtower/internal/hub/secure"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/relay/client"
	"watchtower/internal/hub/transport/relay/relayv1"
)

var peerZone = transport.PeerZone("link-1")

// relayClock is the fake relay's clock a test moves while the relay reads it.
type relayClock struct{ ms atomic.Int64 }

func newRelayClock(t time.Time) *relayClock {
	c := &relayClock{}
	c.set(t)
	return c
}

func (c *relayClock) set(t time.Time) { c.ms.Store(t.UnixMilli()) }
func (c *relayClock) get() time.Time  { return time.UnixMilli(c.ms.Load()) }

// peerPair is two connected, vouched hubs on one fake relay, the first the
// creator of peerZone and the second a host member through an invite.
func peerPair(t *testing.T, now *relayClock) (a, b *harness) {
	t.Helper()
	srv := relaytest.Start(t)
	srv.SetNow(now.get)
	a, b = newHarnessOn(t, srv), newHarnessOn(t, srv)
	a.connectVouched(t)
	b.connectVouched(t)
	ctx := t.Context()
	if err := a.tr.CreatePeerZone(ctx, peerZone); err != nil {
		t.Fatal(err)
	}
	token, exp, err := a.tr.InvitePeerHost(ctx, peerZone)
	if err != nil || !exp.Equal(now.get().Add(relaytest.InviteTTL)) {
		t.Fatalf("invite: %v, expires %v", err, exp)
	}
	if err := b.tr.JoinPeerZone(ctx, peerZone, token); err != nil {
		t.Fatal(err)
	}
	return a, b
}

func (h *harness) sealPeer(t *testing.T, plain string) secure.Record {
	t.Helper()
	r, err := h.sealer.Data(peerZone, plain, "", []byte(plain), nil, "")
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// phoneClient is a registered phone on srv.
func phoneClient(t *testing.T, srv *relaytest.Server) *client.Client {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	c := client.New(srv.URL, key, relayv1.DeviceKind_DEVICE_KIND_PHONE, client.WithHTTPClient(srv.HTTPClient()))
	if _, err := c.Register(t.Context()); err != nil {
		t.Fatal(err)
	}
	return c
}

// Two hubs share a peer zone over the socket: a save carries the relay's
// clock (RelayNow) and the record its saved-at, the same for every reader;
// a record the relay saved before it kept the time reads saved-at zero; a
// phone reader reads; an outsider's save fails whole with ErrZoneForbidden
// and writes nothing; DeleteByTag removes the tag's records once; the error
// classes map.
func TestRelayTransportPeerRoundTrip(t *testing.T) {
	t0 := time.UnixMilli(1_800_000_000_000)
	now := newRelayClock(t0)
	a, b := peerPair(t, now)
	ctx := t.Context()
	mark := len(a.relay.Ops())

	out, err := a.tr.Save(ctx, []transport.SaveItem{{Record: a.sealPeer(t, "target-1")}})
	if err != nil || len(out) != 1 || !out[0].Saved || !out[0].RelayNow.Equal(t0) {
		t.Fatalf("save: %+v, %v; want saved at relay now %v", out, err, t0)
	}
	a.relay.Put(peerZone, "old/t9", []byte{1})
	later := t0.Add(time.Hour)
	now.set(later)
	page, err := b.tr.Changes(ctx, peerZone, 0)
	if err != nil || len(page.Changed) != 2 || !page.RelayNow.Equal(later) {
		t.Fatalf("changes: %+v, %v; want two records at relay now %v", page, err, later)
	}
	for _, r := range page.Changed {
		want := t0
		if r.Name == "old/t9" {
			want = time.Time{}
		}
		if !r.SavedAt.Equal(want) {
			t.Errorf("%s saved at %v, want %v", r.Name, r.SavedAt, want)
		}
	}
	if got := opsSince(a.relay, mark); got["ws:save"] != 1 || got["save"] != 0 {
		t.Errorf("ops %v, want the save over the socket", got)
	}

	phone := phoneClient(t, a.relay)
	if err := b.tr.AddPeerReader(ctx, peerZone, phone.DeviceID()); err != nil {
		t.Fatal(err)
	}
	resp, err := phone.Do(ctx, &relayv1.Request{Op: &relayv1.Request_Changes{Changes: &relayv1.Changes{Zone: peerZone}}})
	if err != nil || len(resp.GetChanges().GetChanged()) != 2 {
		t.Fatalf("phone reader: %v, %v", resp, err)
	}

	c := newHarnessOn(t, a.relay)
	c.connectVouched(t)
	_, err = c.tr.Save(ctx, []transport.SaveItem{{Record: c.seal(t, "target-2", `{}`)}, {Record: c.sealPeer(t, "target-3")}})
	if !errors.Is(err, transport.ErrZoneForbidden) {
		t.Fatalf("outsider save: %v, want ErrZoneForbidden", err)
	}
	if page, err := c.tr.Changes(ctx, c.data, 0); err != nil || len(page.Changed) != 0 {
		t.Errorf("the refused save wrote into the outsider's own zone: %+v, %v", page, err)
	}
	if _, err := c.tr.Changes(ctx, peerZone, 0); !errors.Is(err, transport.ErrZoneForbidden) {
		t.Errorf("outsider read: %v, want ErrZoneForbidden", err)
	}
	if err := a.tr.DemotePeerHost(ctx, peerZone, c.tr.c.DeviceID()); !errors.Is(err, transport.ErrNotFound) {
		t.Errorf("demote a non-member: %v, want ErrNotFound", err)
	}
	if err := a.tr.AddPeerReader(ctx, peerZone, c.tr.c.DeviceID()); !errors.Is(err, transport.ErrZoneForbidden) {
		t.Errorf("a hub as reader: %v, want ErrZoneForbidden", err)
	}
	if err := a.tr.AddPeerReader(ctx, peerZone, "never-registered"); !errors.Is(err, transport.ErrNotFound) {
		t.Errorf("an unknown reader: %v, want ErrNotFound", err)
	}

	for _, n := range []string{"x/t1", "y/t1", "applied/t1", "x/t1x"} {
		a.relay.Put(peerZone, n, []byte(n))
	}
	if removed, err := b.tr.DeleteByTag(ctx, peerZone, "t1"); err != nil || removed != 2 {
		t.Fatalf("delete by tag: %d, %v; want 2", removed, err)
	}
	if removed, err := b.tr.DeleteByTag(ctx, peerZone, "t1"); err != nil || removed != 0 {
		t.Errorf("retry: %d, %v; want 0", removed, err)
	}
	if _, err := c.tr.DeleteByTag(ctx, peerZone, "t1"); !errors.Is(err, transport.ErrZoneForbidden) {
		t.Errorf("outsider delete by tag: %v, want ErrZoneForbidden", err)
	}
	mark = len(a.relay.Ops())
	if _, err := b.tr.DeleteByTag(ctx, peerZone, "a/b"); !errors.Is(err, transport.ErrInvalidTag) {
		t.Errorf("bad tag: %v, want ErrInvalidTag", err)
	}
	if got := len(a.relay.Ops()) - mark; got != 0 {
		t.Errorf("a bad tag sent %d ops, want none", got)
	}

	if err := b.tr.DeletePeerZone(ctx, peerZone); !errors.Is(err, transport.ErrZoneForbidden) {
		t.Errorf("a non-creator deletes: %v, want ErrZoneForbidden", err)
	}
	if err := a.tr.DeletePeerZone(ctx, peerZone); err != nil {
		t.Fatal(err)
	}
	if _, err := b.tr.Changes(ctx, peerZone, 0); !errors.Is(err, transport.ErrZoneForbidden) {
		t.Errorf("read after delete: %v, want ErrZoneForbidden", err)
	}
}

// An invite is used once and lives 15 minutes of the relay's clock.
func TestRelayTransportPeerInviteSingleUseAndExpiry(t *testing.T) {
	t0 := time.UnixMilli(1_800_000_000_000)
	now := newRelayClock(t0)
	a, b := peerPair(t, now)
	ctx := t.Context()
	c := newHarnessOn(t, a.relay)
	c.connectVouched(t)

	used, _, err := a.tr.InvitePeerHost(ctx, peerZone)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.tr.JoinPeerZone(ctx, peerZone, used); err != nil {
		t.Fatal(err)
	}
	if err := b.tr.JoinPeerZone(ctx, peerZone, used); !errors.Is(err, transport.ErrZoneForbidden) {
		t.Errorf("second use: %v, want ErrZoneForbidden", err)
	}
	if _, _, err := b.tr.InvitePeerHost(ctx, peerZone); !errors.Is(err, transport.ErrZoneForbidden) {
		t.Errorf("a non-creator invites: %v, want ErrZoneForbidden", err)
	}
	late, _, err := a.tr.InvitePeerHost(ctx, peerZone)
	if err != nil {
		t.Fatal(err)
	}
	now.set(t0.Add(relaytest.InviteTTL))
	d := newHarnessOn(t, a.relay)
	d.connectVouched(t)
	if err := d.tr.JoinPeerZone(ctx, peerZone, late); !errors.Is(err, transport.ErrZoneForbidden) {
		t.Errorf("expired: %v, want ErrZoneForbidden", err)
	}
	if _, err := d.tr.Save(ctx, []transport.SaveItem{{Record: d.sealPeer(t, "target-1")}}); !errors.Is(err, transport.ErrZoneForbidden) {
		t.Errorf("a hub with an expired invite saves: %v", err)
	}
}

// A conditional peer save whose socket drops after it went out is sent
// again over HTTPS and comes back as a conflict on the hub's own record,
// with its saved-at.
func TestRelayTransportPeerSaveResentAfterSocketDrop(t *testing.T) {
	t0 := time.UnixMilli(1_800_000_000_000)
	now := newRelayClock(t0)
	a, _ := peerPair(t, now)
	ctx := t.Context()
	r := a.sealPeer(t, "target-1")
	mark := len(a.relay.Ops())
	a.relay.DropAfterNext("save")
	out, err := a.tr.Save(ctx, []transport.SaveItem{{Record: r, Expect: transport.Expect{Mode: transport.ExpectAbsent}}})
	if err != nil || len(out) != 1 || out[0].Conflict == nil || !bytes.Equal(out[0].Conflict.Envelope, r.Envelope()) {
		t.Fatalf("save: %+v, %v; want a conflict on its own record", out, err)
	}
	if !out[0].Conflict.SavedAt.Equal(t0) || !out[0].RelayNow.Equal(t0) {
		t.Errorf("conflict saved at %v, relay now %v; want %v", out[0].Conflict.SavedAt, out[0].RelayNow, t0)
	}
	if got := opsSince(a.relay, mark); got["ws:save"] != 1 || got["save"] != 1 {
		t.Fatalf("ops %v, want the socket's save and one HTTPS resend", got)
	}
}

// At relaytest.MaxOpenInvites open tokens an invite maps to ErrRateLimited.
func TestRelayTransportPeerInviteCap(t *testing.T) {
	a, _ := peerPair(t, newRelayClock(time.UnixMilli(1_800_000_000_000)))
	for i := range relaytest.MaxOpenInvites - 1 { // peerPair's invite was used
		if _, _, err := a.tr.InvitePeerHost(t.Context(), peerZone); err != nil {
			t.Fatalf("invite %d: %v", i, err)
		}
	}
	if _, _, err := a.tr.InvitePeerHost(t.Context(), peerZone); err != nil {
		t.Fatalf("the 16th open invite: %v", err)
	}
	if _, _, err := a.tr.InvitePeerHost(t.Context(), peerZone); !errors.Is(err, transport.ErrRateLimited) {
		t.Errorf("past the cap: %v, want ErrRateLimited", err)
	}
}

// An answer that lacks its op's result is an error, never a zero value.
func TestRelayTransportPeerAnswerWithoutResult(t *testing.T) {
	a, _ := peerPair(t, newRelayClock(time.UnixMilli(1_800_000_000_000)))
	okResp := &relayv1.Response{Result: &relayv1.Response_Ok{Ok: &relayv1.Ok{}}}
	a.relay.AnswerNext("delete_by_tag", okResp)
	if n, err := a.tr.DeleteByTag(t.Context(), peerZone, "t1"); err == nil {
		t.Errorf("delete_by_tag without a result: %d, nil", n)
	}
	a.relay.AnswerNext("invite_peer_host", okResp)
	if tok, _, err := a.tr.InvitePeerHost(t.Context(), peerZone); err == nil {
		t.Errorf("invite without peer_invite: %q, nil", tok)
	}
	// An Ok-only op takes nothing but Ok.
	notOk := &relayv1.Response{Result: &relayv1.Response_DeleteByTag{DeleteByTag: &relayv1.DeleteByTagResult{}}}
	a.relay.AnswerNext("add_peer_reader", notOk)
	if err := a.tr.AddPeerReader(t.Context(), peerZone, "phone-1"); err == nil {
		t.Error("add_peer_reader answered with another op's result: nil")
	}
	a.relay.AnswerNext("delete_peer_zone", &relayv1.Response{})
	if err := a.tr.DeletePeerZone(t.Context(), peerZone); err == nil {
		t.Error("delete_peer_zone answered with no result: nil")
	}
}

// A peer zone takes no attachment: the record carrying one is refused
// locally (ErrForbidden), nothing uploads, the rest of the save goes.
func TestRelayTransportPeerZoneAttachmentRefused(t *testing.T) {
	a, _ := peerPair(t, newRelayClock(time.UnixMilli(1_800_000_000_000)))
	rec, _ := a.sealAsset(t, a.assetDir, peerZone)
	out, err := a.tr.Save(t.Context(), []transport.SaveItem{{Record: rec}, {Record: a.sealPeer(t, "target-1")}})
	if err != nil || len(out) != 2 {
		t.Fatalf("save: %+v, %v", out, err)
	}
	if out[0].Saved || !errors.Is(out[0].Refused, transport.ErrForbidden) || !out[1].Saved {
		t.Fatalf("outcomes: %+v", out)
	}
	if len(a.relay.Uploads()) != 0 {
		t.Fatal("the peer-zone asset went out")
	}
}

// A delete_by_tag the relay cuts after one committed batch fails (the
// client does not retry the relay's internal error by itself); the caller's
// retry removes exactly the rest, and another tag's record stays.
func TestRelayTransportPeerDeleteByTagCutThenRetry(t *testing.T) {
	a, _ := peerPair(t, newRelayClock(time.UnixMilli(1_800_000_000_000)))
	ctx := t.Context()
	for _, n := range []string{"a/t1", "b/t1", "c/t1", "d/t1", "e/t1", "f/t2"} {
		a.relay.Put(peerZone, n, []byte(n))
	}
	a.relay.SetDeleteByTagBatch(2)
	a.relay.CutNextDeleteByTag()
	if n, err := a.tr.DeleteByTag(ctx, peerZone, "t1"); err == nil {
		t.Fatalf("the cut call: %d removed, nil", n)
	}
	if n, err := a.tr.DeleteByTag(ctx, peerZone, "t1"); err != nil || n != 3 {
		t.Fatalf("retry: %d, %v; want 3 removed", n, err)
	}
	b, err := a.tr.Changes(ctx, peerZone, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Changed) != 1 || b.Changed[0].Name != "f/t2" {
		t.Errorf("live after the retry: %+v, want only f/t2", b.Changed)
	}
}
