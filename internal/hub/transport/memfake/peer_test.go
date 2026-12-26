package memfake

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"watchtower/internal/hub/secure"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/relay/relayv1"
)

var peer = transport.PeerZone("link-1")

// peerFake is a relay fake whose base view (hub A) created peer, hub B
// joined it as a host member and phone P reads it.
func peerFake(t *testing.T) (a, b, p *Fake) {
	t.Helper()
	ctx := context.Background()
	a = New(transport.KindRelay, clock)
	b, p = a.As("hub-b"), a.AsPhone("phone-p")
	if err := a.CreatePeerZone(ctx, peer); err != nil {
		t.Fatal(err)
	}
	token, _, err := a.InvitePeerHost(ctx, peer)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.JoinPeerZone(ctx, peer, token); err != nil {
		t.Fatal(err)
	}
	if err := a.AddPeerReader(ctx, peer, "phone-p"); err != nil {
		t.Fatal(err)
	}
	return a, b, p
}

func sealPeer(t *testing.T, plain string) secure.Record {
	t.Helper()
	r, err := secure.NewSealer(newTestKeys(t)).Data(peer, plain, "", []byte("x"), nil, "")
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func write(t *testing.T, f *Fake, name string) {
	t.Helper()
	if out, err := f.Write(peer, name, []byte(name), transport.Expect{}); err != nil || !out.Saved {
		t.Fatalf("write %s: %+v, %v", name, out, err)
	}
}

// A save stamps the record with the relay's clock at the write (SavedAt),
// apart from ServerAt; every answer carries the relay's clock then, and every
// member reads the same SavedAt.
func TestPeerZoneSaveCarriesRelayTime(t *testing.T) {
	a, b, p := peerFake(t)
	t1 := fixed.Add(-time.Hour)
	t2 := fixed.Add(time.Hour)
	a.SetRelayNow(t1)
	out := saveOne(t, a, sealPeer(t, "target-1"), absent)
	if !out.Saved || !out.RelayNow.Equal(t1) {
		t.Fatalf("save: %+v, want saved at relay now %v", out, t1)
	}
	a.SetRelayNow(t2)
	for _, f := range []*Fake{a, b, p} {
		batch := changes(t, f, peer, 0)
		if !batch.RelayNow.Equal(t2) || len(batch.Changed) != 1 {
			t.Fatalf("%s: batch %+v, want one record at relay now %v", f.id, batch, t2)
		}
		if got := batch.Changed[0]; !got.SavedAt.Equal(t1) || !got.ServerAt.Equal(fixed) {
			t.Errorf("%s: saved at %v, server at %v; want %v, %v", f.id, got.SavedAt, got.ServerAt, t1, fixed)
		}
	}
	name := changes(t, a, peer, 0).Changed[0].Name
	dels, err := a.Delete(context.Background(), peer, []transport.DeleteItem{{Name: name}})
	if err != nil || len(dels) != 1 || !dels[0].Saved || !dels[0].RelayNow.Equal(t2) {
		t.Errorf("delete: %+v, %v; want deleted at relay now %v", dels, err, t2)
	}
}

// DeleteByTag tombstones every live record whose name ends in "/"+tag,
// whoever wrote it, but the link's own; a retry removes nothing more; members
// hear one zone event; a reader, an outsider and a bad tag are refused, the
// tag before any I/O.
func TestPeerZoneDeleteByTag(t *testing.T) {
	ctx := context.Background()
	a, b, p := peerFake(t)
	for _, n := range []string{"x/t1", "y/t1", "z/t1x", "t1", "applied/t1", "kb/doc/t1", "lease", "config", "x/T1"} {
		write(t, a, n)
	}
	write(t, b, "w/t1")
	drainEvents(a)
	drainEvents(b)
	drainEvents(p)
	before := changes(t, p, peer, 0).NewSeq

	removed, err := a.DeleteByTag(ctx, peer, "t1")
	if err != nil || removed != 3 {
		t.Fatalf("delete by tag: %d, %v; want 3", removed, err)
	}
	batch := changes(t, p, peer, before)
	slices.Sort(batch.Deleted)
	if want := []string{"w/t1", "x/t1", "y/t1"}; !slices.Equal(batch.Deleted, want) || len(batch.Changed) != 0 {
		t.Errorf("reader sees deleted %v, changed %d; want %v", batch.Deleted, len(batch.Changed), want)
	}
	for _, f := range []*Fake{a, b, p} {
		if got := drainEvents(f); len(got) != 1 || got[0].Zone != peer {
			t.Errorf("%s heard %+v, want one zone event", f.id, got)
		}
	}
	if removed, err := b.DeleteByTag(ctx, peer, "t1"); err != nil || removed != 0 {
		t.Errorf("retry: %d, %v; want 0", removed, err)
	}

	outsider := a.As("hub-c")
	for name, f := range map[string]*Fake{"reader": p, "outsider": outsider} {
		if _, err := f.DeleteByTag(ctx, peer, "x"); !errors.Is(err, transport.ErrZoneForbidden) {
			t.Errorf("%s: %v, want ErrZoneForbidden", name, err)
		}
	}
	a.SetAvailable(false)
	for _, tag := range []string{"", "a/b", "a\nb", string(make([]byte, transport.MaxTagBytes+1))} {
		if _, err := a.DeleteByTag(ctx, peer, tag); !errors.Is(err, transport.ErrInvalidTag) {
			t.Errorf("tag %q: %v, want ErrInvalidTag", tag, err)
		}
	}
}

// Only host members write a peer zone: a save naming it from anyone else
// fails as a whole with ErrZoneForbidden and writes nothing, the other items
// too. Readers (a demoted hub, a phone) read; a removed reader neither reads
// nor hears; a deleted zone is gone for everyone and never comes back.
func TestPeerZoneAccess(t *testing.T) {
	ctx := context.Background()
	a, b, p := peerFake(t)
	c := a.As("hub-c")
	k := secure.NewSealer(newTestKeys(t))
	open, err := k.Data(zone, "target-1", "", []byte("x"), nil, "")
	if err != nil {
		t.Fatal(err)
	}

	for name, f := range map[string]*Fake{"outsider": c, "phone": p} {
		_, err := f.Save(ctx, []transport.SaveItem{{Record: open}, {Record: sealPeer(t, "target-2")}})
		if !errors.Is(err, transport.ErrZoneForbidden) {
			t.Errorf("%s save: %v, want ErrZoneForbidden", name, err)
		}
		if _, err := f.Delete(ctx, peer, []transport.DeleteItem{{Name: "x"}}); !errors.Is(err, transport.ErrZoneForbidden) {
			t.Errorf("%s delete: %v, want ErrZoneForbidden", name, err)
		}
	}
	if n := len(changes(t, a, zone, 0).Changed); n != 0 {
		t.Errorf("a refused save wrote %d records into the open zone", n)
	}
	if _, err := c.Changes(ctx, peer, 0); !errors.Is(err, transport.ErrZoneForbidden) {
		t.Errorf("outsider read: %v, want ErrZoneForbidden", err)
	}

	if err := a.DemotePeerHost(ctx, peer, "hub-b"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Save(ctx, []transport.SaveItem{{Record: sealPeer(t, "target-3")}}); !errors.Is(err, transport.ErrZoneForbidden) {
		t.Errorf("demoted save: %v, want ErrZoneForbidden", err)
	}
	write(t, a, "x/t1")
	if n := len(changes(t, b, peer, 0).Changed); n != 1 {
		t.Errorf("demoted reader reads %d records, want 1", n)
	}
	if err := a.DemotePeerHost(ctx, peer, "hub-c"); !errors.Is(err, transport.ErrNotFound) {
		t.Errorf("demote a non-member: %v, want ErrNotFound", err)
	}
	if err := a.AddPeerReader(ctx, peer, "hub-b"); !errors.Is(err, transport.ErrZoneForbidden) {
		t.Errorf("a hub as reader: %v, want ErrZoneForbidden", err)
	}
	if err := b.RemovePeerHost(ctx, peer, "hub-a"); !errors.Is(err, transport.ErrZoneForbidden) {
		t.Errorf("a non-creator removes: %v, want ErrZoneForbidden", err)
	}
	if err := a.RemovePeerHost(ctx, peer, DefaultDeviceID); !errors.Is(err, transport.ErrZoneForbidden) {
		t.Errorf("the creator removes itself: %v, want ErrZoneForbidden", err)
	}

	if err := a.RemovePeerReader(ctx, peer, "phone-p"); err != nil {
		t.Fatal(err)
	}
	drainEvents(p)
	write(t, a, "y/t1")
	if got := drainEvents(p); len(got) != 0 {
		t.Errorf("a removed reader heard %+v", got)
	}
	if _, err := p.Changes(ctx, peer, 0); !errors.Is(err, transport.ErrZoneForbidden) {
		t.Errorf("removed reader read: %v, want ErrZoneForbidden", err)
	}

	if err := b.DeletePeerZone(ctx, peer); !errors.Is(err, transport.ErrZoneForbidden) {
		t.Errorf("a non-creator deletes: %v, want ErrZoneForbidden", err)
	}
	if err := a.DeletePeerZone(ctx, peer); err != nil {
		t.Fatal(err)
	}
	if err := a.DeletePeerZone(ctx, peer); err != nil {
		t.Errorf("delete again: %v, want nil", err)
	}
	for _, f := range []*Fake{a, b} {
		if _, err := f.Changes(ctx, peer, 0); !errors.Is(err, transport.ErrZoneForbidden) {
			t.Errorf("%s reads a deleted zone: %v", f.id, err)
		}
	}
	if err := a.CreatePeerZone(ctx, peer); !errors.Is(err, transport.ErrZoneForbidden) {
		t.Errorf("create a deleted zone: %v, want ErrZoneForbidden", err)
	}
	if err := c.CreatePeerZone(ctx, transport.PeerZone("link-2")); err != nil {
		t.Errorf("create another: %v", err)
	}
	if err := a.CreatePeerZone(ctx, transport.PeerZone("link-2")); !errors.Is(err, transport.ErrZoneForbidden) {
		t.Errorf("create a zone another hub created: %v, want ErrZoneForbidden", err)
	}
}

// An invite is used once and lives 15 minutes of the relay's clock; only the
// creator invites.
func TestPeerInviteSingleUseAndExpiry(t *testing.T) {
	ctx := context.Background()
	a, b, _ := peerFake(t)
	c, d := a.As("hub-c"), a.As("hub-d")
	a.SetRelayNow(fixed)

	token, exp, err := a.InvitePeerHost(ctx, peer)
	if err != nil || !exp.Equal(fixed.Add(15*time.Minute)) {
		t.Fatalf("invite: %v, expires %v", err, exp)
	}
	if err := c.JoinPeerZone(ctx, peer, token); err != nil {
		t.Fatalf("join: %v", err)
	}
	if err := d.JoinPeerZone(ctx, peer, token); !errors.Is(err, transport.ErrZoneForbidden) {
		t.Errorf("second use: %v, want ErrZoneForbidden", err)
	}

	late, _, err := a.InvitePeerHost(ctx, peer)
	if err != nil {
		t.Fatal(err)
	}
	last, _, err := a.InvitePeerHost(ctx, peer)
	if err != nil {
		t.Fatal(err)
	}
	a.SetRelayNow(fixed.Add(15*time.Minute - time.Millisecond))
	if err := d.JoinPeerZone(ctx, peer, last); err != nil {
		t.Errorf("join a millisecond before expiry: %v", err)
	}
	a.SetRelayNow(fixed.Add(15 * time.Minute))
	if err := a.As("hub-e").JoinPeerZone(ctx, peer, late); !errors.Is(err, transport.ErrZoneForbidden) {
		t.Errorf("expired: %v, want ErrZoneForbidden", err)
	}
	if err := d.JoinPeerZone(ctx, peer, "invite-unknown"); !errors.Is(err, transport.ErrZoneForbidden) {
		t.Errorf("unknown token: %v, want ErrZoneForbidden", err)
	}
	if _, _, err := b.InvitePeerHost(ctx, peer); !errors.Is(err, transport.ErrZoneForbidden) {
		t.Errorf("a non-creator invites: %v, want ErrZoneForbidden", err)
	}
	if _, err := d.Save(ctx, []transport.SaveItem{{Record: sealPeer(t, "target-1")}}); err != nil {
		t.Errorf("a joined hub saves: %v", err)
	}
}

// A view shares the store but has its own Events: a zone change reaches
// every view, SendEvent only its own; As of a known id is that view, and the
// base Fake is DefaultDeviceID.
func TestViewsShareTheStoreWithTheirOwnEvents(t *testing.T) {
	f := New(transport.KindRelay, clock)
	v := f.As("phone-1")
	if f.As(DefaultDeviceID) != f || f.As("phone-1") != v {
		t.Fatal("As of a known id is not its view")
	}
	if _, err := f.Write(zone, "r", []byte("x"), transport.Expect{}); err != nil {
		t.Fatal(err)
	}
	if n := len(changes(t, v, zone, 0).Changed); n != 1 {
		t.Errorf("the view reads %d records, want 1", n)
	}
	for _, g := range []*Fake{f, v} {
		if got := drainEvents(g); len(got) != 1 || got[0].Zone != zone {
			t.Errorf("%s heard %+v, want one zone event", g.id, got)
		}
	}
	v.SendEvent(transport.Event{Err: errors.New("x")})
	if got := drainEvents(f); len(got) != 0 {
		t.Errorf("the base heard the view's own event: %+v", got)
	}
	if got := drainEvents(v); len(got) != 1 {
		t.Errorf("the view heard %+v, want its own event", got)
	}
	f.SetAvailable(false)
	if _, err := v.Changes(context.Background(), zone, 0); !errors.Is(err, transport.ErrUnavailable) {
		t.Errorf("an outage is shared: %v", err)
	}
}

// The peer zone name is the relay proto's, and CheckTag takes what the relay's
// validTag takes: 1 to 256 bytes of valid UTF-8 (the proto string field
// takes no other), no "/" and nothing in U+0000–U+001F or U+007F; a C1
// control character (U+0080–U+009F) passes, as on the relay.
func TestPeerZoneNameAndTags(t *testing.T) {
	if got, want := transport.PeerZone("L"), relayv1.PeerZone("L"); got != "peer/L" || got != want {
		t.Errorf("peer zone %q, want %q", got, want)
	}
	for tag, ok := range map[string]bool{
		"t1": true, "Ünïcode": true, strings.Repeat("a", transport.MaxTagBytes): true,
		"a\u0085b": true, "a\u009fb": true,
		"": false, "a/b": false, "a\x00b": false, "a\x1fb": false, "a\x7fb": false, strings.Repeat("a", transport.MaxTagBytes+1): false,
		"a\xffb": false, "a\xc3": false,
	} {
		if err := transport.CheckTag(tag); (err == nil) != ok || (err != nil && !errors.Is(err, transport.ErrInvalidTag)) {
			t.Errorf("CheckTag(%q) = %v, want ok %v", tag, err, ok)
		}
	}
}

// The membership rules the relay keeps beyond the basics: the creator never
// demotes itself; remove_peer_host never takes a phone reader and
// remove_peer_reader never a hub; add_peer_reader takes a registered phone
// only (ErrNotFound for an unknown device, ErrZoneForbidden for a hub, a
// removed one included); a zone name the relay's ParseZone refuses is
// forbidden; at 16 open invites a new one is rate limited until one expires.
func TestPeerZoneMembershipRules(t *testing.T) {
	ctx := context.Background()
	a, b, _ := peerFake(t)
	a.SetRelayNow(fixed)
	if err := a.DemotePeerHost(ctx, peer, DefaultDeviceID); !errors.Is(err, transport.ErrZoneForbidden) {
		t.Errorf("the creator demotes itself: %v, want ErrZoneForbidden", err)
	}
	if err := a.RemovePeerHost(ctx, peer, "phone-p"); !errors.Is(err, transport.ErrZoneForbidden) {
		t.Errorf("remove_peer_host of a phone reader: %v, want ErrZoneForbidden", err)
	}
	if err := b.RemovePeerReader(ctx, peer, DefaultDeviceID); !errors.Is(err, transport.ErrZoneForbidden) {
		t.Errorf("remove_peer_reader of a hub: %v, want ErrZoneForbidden", err)
	}
	if err := b.AddPeerReader(ctx, peer, "never-registered"); !errors.Is(err, transport.ErrNotFound) {
		t.Errorf("an unknown device as reader: %v, want ErrNotFound", err)
	}
	if err := a.RemovePeerHost(ctx, peer, "hub-b"); err != nil {
		t.Fatal(err)
	}
	if err := a.AddPeerReader(ctx, peer, "hub-b"); !errors.Is(err, transport.ErrZoneForbidden) {
		t.Errorf("a removed hub as reader: %v, want ErrZoneForbidden", err)
	}
	for _, bad := range []string{"peer/", "peer/a/b", "peerx/a", "data/h"} {
		if err := a.CreatePeerZone(ctx, bad); !errors.Is(err, transport.ErrZoneForbidden) {
			t.Errorf("create %q: %v, want ErrZoneForbidden", bad, err)
		}
	}

	first := ""
	for i := range maxOpenInvites - 1 { // peerFake's invite was used
		tok, _, err := a.InvitePeerHost(ctx, peer)
		if err != nil {
			t.Fatalf("invite %d: %v", i, err)
		}
		if first == "" {
			first = tok
		}
	}
	if _, _, err := a.InvitePeerHost(ctx, peer); err != nil {
		t.Fatalf("the 16th open invite: %v", err)
	}
	if _, _, err := a.InvitePeerHost(ctx, peer); !errors.Is(err, transport.ErrRateLimited) {
		t.Fatalf("the 17th open invite: %v, want ErrRateLimited", err)
	}
	if err := a.As("hub-c").JoinPeerZone(ctx, peer, first); err != nil {
		t.Errorf("a refused invite dropped an open one: %v", err)
	}
	if _, _, err := a.InvitePeerHost(ctx, peer); err != nil {
		t.Errorf("an invite after one was used: %v", err)
	}
	a.SetRelayNow(fixed.Add(inviteTTL))
	for i := range maxOpenInvites {
		if _, _, err := a.InvitePeerHost(ctx, peer); err != nil {
			t.Fatalf("invite %d once the others expired: %v", i, err)
		}
	}
}

// A peer zone takes no attachment, like a pairing zone: Save refuses that
// item alone, WriteWithAsset the write; nothing is stored.
func TestPeerZoneTakesNoAttachment(t *testing.T) {
	ctx := context.Background()
	a, _, _ := peerFake(t)
	dir := t.TempDir()
	src, sealed := dir+"/plain", dir+"/sealed"
	if err := os.WriteFile(src, []byte("plain"), 0o600); err != nil {
		t.Fatal(err)
	}
	d, err := secure.EncryptAssetFile(src, sealed, secure.ID{1})
	if err != nil {
		t.Fatal(err)
	}
	withAsset, err := secure.NewSealer(newTestKeys(t)).Data(peer, "session_report-9", "", []byte(`{}`), &d, sealed)
	if err != nil {
		t.Fatal(err)
	}
	out, err := a.Save(ctx, []transport.SaveItem{{Record: withAsset}, {Record: sealPeer(t, "target-8")}})
	if err != nil {
		t.Fatal(err)
	}
	if !errors.Is(out[0].Refused, transport.ErrForbidden) || !out[0].RelayNow.IsZero() || !out[1].Saved {
		t.Errorf("outcomes %+v, want the asset item refused ErrForbidden before any request (no RelayNow) and the other saved", out)
	}
	// As on the relay transport: the refused item goes nowhere, so a
	// non-member's save fails whole only when something else is sent.
	c := a.As("hub-c")
	if _, err := c.Save(ctx, []transport.SaveItem{{Record: withAsset}, {Record: sealPeer(t, "target-7")}}); !errors.Is(err, transport.ErrZoneForbidden) {
		t.Errorf("a non-member's save: %v, want ErrZoneForbidden", err)
	}
	if out, err := c.Save(ctx, []transport.SaveItem{{Record: withAsset}}); err != nil || !errors.Is(out[0].Refused, transport.ErrForbidden) {
		t.Errorf("a non-member's save of the refused item alone: %+v, %v; want it refused locally", out, err)
	}
	// Nothing goes out, so a hanging transport does not hold it; the
	// deadline only turns a regression into a failure instead of a hang.
	a.SetHanging(true)
	hctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	out, err = a.Save(hctx, []transport.SaveItem{{Record: withAsset}})
	cancel()
	if errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("the refused item alone waited on the hanging transport")
	}
	if err != nil || !errors.Is(out[0].Refused, transport.ErrForbidden) {
		t.Errorf("the refused item alone on a hanging transport: %+v, %v", out, err)
	}
	a.SetHanging(false)
	if _, err := a.WriteWithAsset(peer, "x/t1", []byte("e"), []byte("a"), transport.Expect{}); !errors.Is(err, transport.ErrForbidden) {
		t.Errorf("WriteWithAsset into a peer zone: %v, want ErrForbidden", err)
	}
	if n := len(a.Attachments()); n != 0 {
		t.Errorf("%d attachments stored", n)
	}
	if n := len(changes(t, a, peer, 0).Changed); n != 1 {
		t.Errorf("%d records in the zone, want 1", n)
	}
}

// CloudKit tells no relay time and has no peer zones.
func TestCloudKitHasNoRelayTimeNorPeerZones(t *testing.T) {
	ctx := context.Background()
	f := New(transport.KindCloudKit, clock)
	r, err := secure.NewSealer(newTestKeys(t)).Data(zone, "target-1", "", []byte("x"), nil, "")
	if err != nil {
		t.Fatal(err)
	}
	out, err := f.Save(ctx, []transport.SaveItem{{Record: r}})
	if err != nil || !out[0].Saved || !out[0].RelayNow.IsZero() {
		t.Fatalf("save %+v, %v: want saved with no RelayNow", out, err)
	}
	b := changes(t, f, zone, 0)
	if !b.RelayNow.IsZero() || len(b.Changed) != 1 || !b.Changed[0].SavedAt.IsZero() {
		t.Errorf("batch %+v: want no relay time", b)
	}
	del, err := f.Delete(ctx, zone, []transport.DeleteItem{{Name: r.WireName()}})
	if err != nil || !del[0].RelayNow.IsZero() {
		t.Errorf("delete %+v, %v: want no RelayNow", del, err)
	}
	// As the CloudKit client's zone resolution: a peer zone fails the whole
	// call, an attachment or not.
	if _, err := f.Save(ctx, []transport.SaveItem{{Record: r}, {Record: sealPeer(t, "target-2")}}); !errors.Is(err, transport.ErrUnsupportedZone) {
		t.Errorf("save into a peer zone on cloudkit: %v, want ErrUnsupportedZone", err)
	}
	if _, err := f.Delete(ctx, peer, []transport.DeleteItem{{Name: "x/t1"}}); !errors.Is(err, transport.ErrUnsupportedZone) {
		t.Errorf("delete in a peer zone on cloudkit: %v, want ErrUnsupportedZone", err)
	}
	if _, err := f.Changes(ctx, peer, 0); !errors.Is(err, transport.ErrUnsupportedZone) {
		t.Errorf("changes of a peer zone on cloudkit: %v, want ErrUnsupportedZone", err)
	}
	if err := f.Download(ctx, peer, "att-1", filepath.Join(t.TempDir(), "out")); !errors.Is(err, transport.ErrUnsupportedZone) {
		t.Errorf("download from a peer zone on cloudkit: %v, want ErrUnsupportedZone", err)
	}
	if _, err := f.Write(peer, "x/t1", []byte("e"), transport.Expect{}); !errors.Is(err, transport.ErrUnsupportedZone) {
		t.Errorf("write into a peer zone on cloudkit: %v, want ErrUnsupportedZone", err)
	}
	if _, err := f.WriteWithAsset(peer, "x/t1", []byte("e"), []byte("a"), transport.Expect{}); !errors.Is(err, transport.ErrUnsupportedZone) {
		t.Errorf("write with asset into a peer zone on cloudkit: %v, want ErrUnsupportedZone", err)
	}
	var pz transport.PeerZones = f
	if err := pz.CreatePeerZone(ctx, peer); !errors.Is(err, transport.ErrUnsupportedZone) {
		t.Errorf("create a peer zone on cloudkit: %v, want ErrUnsupportedZone", err)
	}
	for _, tag := range []string{"t1", "a/b"} {
		if _, err := pz.DeleteByTag(ctx, peer, tag); !errors.Is(err, transport.ErrUnsupportedZone) {
			t.Errorf("delete by tag %q on cloudkit: %v, want ErrUnsupportedZone", tag, err)
		}
	}
}

// The relay's join is an upsert to a host hub member: a demoted hub that
// joins again is a host again.
func TestPeerZoneDemotedHubRejoins(t *testing.T) {
	ctx := context.Background()
	a, b, _ := peerFake(t)
	if err := a.DemotePeerHost(ctx, peer, "hub-b"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Write(peer, "x/t1", []byte("e"), transport.Expect{}); !errors.Is(err, transport.ErrZoneForbidden) {
		t.Fatalf("a demoted hub writes: %v, want ErrZoneForbidden", err)
	}
	token, _, err := a.InvitePeerHost(ctx, peer)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.JoinPeerZone(ctx, peer, token); err != nil {
		t.Fatal(err)
	}
	write(t, b, "x/t2")
}

// Only a hub joins: a phone reader's join is refused before the token is
// spent, so a hub can still use it.
func TestPeerZonePhoneJoinRefused(t *testing.T) {
	ctx := context.Background()
	a, _, p := peerFake(t)
	token, _, err := a.InvitePeerHost(ctx, peer)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.JoinPeerZone(ctx, peer, token); !errors.Is(err, transport.ErrZoneForbidden) {
		t.Fatalf("a phone reader joins: %v, want ErrZoneForbidden", err)
	}
	if err := a.As("hub-c").JoinPeerZone(ctx, peer, token); err != nil {
		t.Errorf("the token the phone presented was spent: %v", err)
	}
}

// A phone stays a phone once its reader rows are gone: its join is refused
// and the token is not spent.
func TestPeerZoneRemovedReaderJoinRefused(t *testing.T) {
	ctx := context.Background()
	a, _, p := peerFake(t)
	if err := a.RemovePeerReader(ctx, peer, "phone-p"); err != nil {
		t.Fatal(err)
	}
	token, _, err := a.InvitePeerHost(ctx, peer)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.JoinPeerZone(ctx, peer, token); !errors.Is(err, transport.ErrZoneForbidden) {
		t.Fatalf("a removed phone reader joins: %v, want ErrZoneForbidden", err)
	}
	if err := a.As("hub-c").JoinPeerZone(ctx, peer, token); err != nil {
		t.Errorf("the token the phone presented was spent: %v", err)
	}
	if err := p.CreatePeerZone(ctx, "peer/link-of-the-phone"); !errors.Is(err, transport.ErrZoneForbidden) {
		t.Errorf("a removed phone reader creates a peer zone: %v, want ErrZoneForbidden", err)
	}
}

// A device's kind is fixed when its view is made (As a hub, AsPhone a
// phone), not inferred from the order of peer ops: a hub that has not yet
// created or joined is no phone, and stays free to create.
func TestPeerZoneDeviceKindIsExplicit(t *testing.T) {
	ctx := context.Background()
	a, _, _ := peerFake(t)
	idle := a.As("hub-idle")
	if err := a.AddPeerReader(ctx, peer, "hub-idle"); !errors.Is(err, transport.ErrZoneForbidden) {
		t.Errorf("an idle hub as reader: %v, want ErrZoneForbidden", err)
	}
	if err := idle.CreatePeerZone(ctx, transport.PeerZone("link-2")); err != nil {
		t.Errorf("the idle hub creates: %v", err)
	}
	fresh := a.AsPhone("phone-fresh")
	if err := fresh.CreatePeerZone(ctx, transport.PeerZone("link-3")); !errors.Is(err, transport.ErrZoneForbidden) {
		t.Errorf("a phone never added as reader creates: %v, want ErrZoneForbidden", err)
	}
	token, _, err := a.InvitePeerHost(ctx, peer)
	if err != nil {
		t.Fatal(err)
	}
	if err := fresh.JoinPeerZone(ctx, peer, token); !errors.Is(err, transport.ErrZoneForbidden) {
		t.Errorf("a phone joins: %v, want ErrZoneForbidden", err)
	}
	if err := a.As("hub-c").JoinPeerZone(ctx, peer, token); err != nil {
		t.Errorf("the phone spent the token: %v", err)
	}
}

// A view's kind is fixed: asking for an existing id as the other kind
// panics (a test's mistake), asking again as the same kind returns the view.
func TestViewKindConflictPanics(t *testing.T) {
	a := New(transport.KindRelay, clock)
	p, h := a.AsPhone("phone-1"), a.As("hub-1")
	if a.AsPhone("phone-1") != p || a.As("hub-1") != h {
		t.Fatal("the same kind again gave another view")
	}
	for name, f := range map[string]func(){
		"As of a phone":    func() { a.As("phone-1") },
		"AsPhone of a hub": func() { a.AsPhone("hub-1") },
		"AsPhone of base":  func() { a.AsPhone(DefaultDeviceID) },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s did not panic", name)
				}
			}()
			f()
		}()
	}
}
