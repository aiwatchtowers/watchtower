package relaytest_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"google.golang.org/protobuf/proto"

	"watchtower/internal/hub/relaytest"
	"watchtower/internal/hub/transport/relay/relayv1"
)

// postOp posts req as device over HTTPS and decodes the whole answer (the
// client keeps only an error's Error, not its relay_now_ms).
func postOp(t *testing.T, srv *relaytest.Server, device string, req *relayv1.Request) *relayv1.Response {
	t.Helper()
	b, _ := proto.Marshal(req)
	hr, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/v1/op", bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	hr.Header.Set("Authorization", "Bearer tok-"+device)
	res, err := srv.HTTPClient().Do(hr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	var resp relayv1.Response
	if err := proto.Unmarshal(body, &resp); err != nil {
		t.Fatal(err)
	}
	return &resp
}

// wsOp sends req over ws and reads its answer.
func wsOp(t *testing.T, ws *websocket.Conn, req *relayv1.Request) *relayv1.Response {
	t.Helper()
	req.Id = 7
	b, _ := proto.Marshal(&relayv1.Frame{Kind: &relayv1.Frame_Request{Request: req}})
	if err := ws.Write(t.Context(), websocket.MessageBinary, b); err != nil {
		t.Fatal(err)
	}
	for {
		fr := readFrame(t, ws)
		if fr == nil {
			t.Fatal("socket ended before the answer")
		}
		if r := fr.GetResponse(); r != nil {
			return r
		}
	}
}

func createPeer(zone string) *relayv1.Request {
	return &relayv1.Request{Op: &relayv1.Request_CreatePeerZone{CreatePeerZone: &relayv1.CreatePeerZone{Zone: zone}}}
}

// Every answer carries the relay's clock — an Ok, a result, an error, a
// scripted failure and the subscribe answer, over HTTPS and the WebSocket —
// and a save stamps the record's server_saved_at_ms with it.
func TestRelayNowOnEveryAnswer(t *testing.T) {
	srv := relaytest.Start(t)
	now := time.UnixMilli(1_800_000_000_123)
	srv.SetNow(func() time.Time { return now })
	h := newHub(t, srv)
	_, store := newPhone(t, srv, h)
	addSlot(t, store, h)
	zone := relayv1.PeerZone("link-1")
	want := now.UnixMilli()

	save := &relayv1.Request{Op: &relayv1.Request_Save{Save: &relayv1.Save{Items: []*relayv1.SaveItem{{
		Record: &relayv1.Record{Zone: zone, Name: "r", Envelope: []byte{1}}}}}}}
	srv.FailNext("changes", relayv1.ErrorCode_ERROR_CODE_RATE_LIMITED)
	for name, resp := range map[string]*relayv1.Response{
		"ok":        postOp(t, srv, h.relayID, createPeer(zone)),
		"forbidden": postOp(t, srv, "outsider", save),
		"scripted":  postOp(t, srv, h.relayID, &relayv1.Request{Op: &relayv1.Request_Changes{Changes: &relayv1.Changes{Zone: zone}}}),
		"save":      postOp(t, srv, h.relayID, save),
	} {
		if resp.GetRelayNowMs() != want {
			t.Errorf("https %s: relay_now_ms %d, want %d (%v)", name, resp.GetRelayNowMs(), want, resp)
		}
	}
	page := postOp(t, srv, h.relayID, &relayv1.Request{Op: &relayv1.Request_Changes{Changes: &relayv1.Changes{Zone: zone}}})
	if got := page.GetChanges().GetChanged(); len(got) != 1 || got[0].GetServerSavedAtMs() != want {
		t.Errorf("saved record %v, want server_saved_at_ms %d", got, want)
	}

	ws := dialWS(t, srv, h.relayID)
	sub := wsOp(t, ws, &relayv1.Request{Op: &relayv1.Request_Subscribe{Subscribe: &relayv1.Subscribe{Zones: []string{zone}}}})
	forbidden := wsOp(t, ws, &relayv1.Request{Op: &relayv1.Request_JoinPeerZone{JoinPeerZone: &relayv1.JoinPeerZone{Zone: zone, Token: "nope"}}})
	if forbidden.GetError().GetCode() != relayv1.ErrorCode_ERROR_CODE_FORBIDDEN {
		t.Errorf("join with an unknown token: %v, want FORBIDDEN", forbidden)
	}
	for name, resp := range map[string]*relayv1.Response{"subscribe": sub, "forbidden": forbidden} {
		if resp.GetRelayNowMs() != want {
			t.Errorf("ws %s: relay_now_ms %d, want %d", name, resp.GetRelayNowMs(), want)
		}
	}
}

// The peer ops are gated for an unvouched hub like any non-pair op, and a
// phone may not create or join a peer zone.
func TestPeerOpsAreHubOpsBehindTheVouchGate(t *testing.T) {
	srv := relaytest.Start(t)
	h := newHub(t, srv)
	_, store := newPhone(t, srv, h)
	zone := relayv1.PeerZone("link-1")
	if got := postOp(t, srv, h.relayID, createPeer(zone)).GetError().GetCode(); got != relayv1.ErrorCode_ERROR_CODE_HUB_NOT_VOUCHED {
		t.Errorf("unvouched create: %v, want HUB_NOT_VOUCHED", got)
	}
	if got := postOp(t, srv, store.C.DeviceID(), createPeer(zone)).GetError().GetCode(); got != relayv1.ErrorCode_ERROR_CODE_FORBIDDEN {
		t.Errorf("a phone creates: %v, want FORBIDDEN", got)
	}
	addSlot(t, store, h)
	if resp := postOp(t, srv, h.relayID, createPeer(zone)); resp.GetError() != nil {
		t.Errorf("vouched create: %v", resp.GetError())
	}
}

// invitePeer and joinPeer build the peer ops the tests below post.
func invitePeer(zone string) *relayv1.Request {
	return &relayv1.Request{Op: &relayv1.Request_InvitePeerHost{InvitePeerHost: &relayv1.InvitePeerHost{Zone: zone}}}
}

func joinPeer(zone, token string) *relayv1.Request {
	return &relayv1.Request{Op: &relayv1.Request_JoinPeerZone{JoinPeerZone: &relayv1.JoinPeerZone{Zone: zone, Token: token}}}
}

func code(resp *relayv1.Response) relayv1.ErrorCode { return resp.GetError().GetCode() }

// peerSetup: hubs A (creator) and B (joined host member), both vouched and
// paying through phone P, which reads the zone; the clock is the test's.
func peerSetup(t *testing.T) (srv *relaytest.Server, a, b *hub, phone string, clock *atomic.Int64) {
	t.Helper()
	srv = relaytest.Start(t)
	clock = &atomic.Int64{}
	clock.Store(1_800_000_000_000)
	srv.SetNow(func() time.Time { return time.UnixMilli(clock.Load()) })
	a, b = newHub(t, srv), newHub(t, srv)
	_, store := newPhone(t, srv, a)
	addSlot(t, store, a)
	addSlot(t, store, b)
	phone = store.C.DeviceID()
	zone := relayv1.PeerZone("link-1")
	if resp := postOp(t, srv, a.relayID, createPeer(zone)); resp.GetError() != nil {
		t.Fatal(resp)
	}
	inv := postOp(t, srv, a.relayID, invitePeer(zone))
	if resp := postOp(t, srv, b.relayID, joinPeer(zone, inv.GetPeerInvite().GetToken())); resp.GetError() != nil {
		t.Fatal(resp)
	}
	if resp := postOp(t, srv, a.relayID, &relayv1.Request{Op: &relayv1.Request_AddPeerReader{AddPeerReader: &relayv1.AddPeerReader{
		Zone: zone, PhoneDeviceId: phone}}}); resp.GetError() != nil {
		t.Fatal(resp)
	}
	return srv, a, b, phone, clock
}

// The membership rules of zone/peer.ts and device/ops.ts: no self-demotion;
// remove_peer_host never takes a phone, remove_peer_reader never a hub;
// add_peer_reader is NOT_FOUND for an unregistered device and FORBIDDEN for
// a hub; a name ParseZone refuses is FORBIDDEN; a peer zone takes no
// upload; delete_by_tag checks access before the tag; at MaxOpenInvites
// open tokens an invite is RATE_LIMITED until one expires.
func TestPeerZoneMembershipRules(t *testing.T) {
	srv, a, b, phone, clock := peerSetup(t)
	zone := relayv1.PeerZone("link-1")
	forbidden, notFound := relayv1.ErrorCode_ERROR_CODE_FORBIDDEN, relayv1.ErrorCode_ERROR_CODE_NOT_FOUND
	for name, tc := range map[string]struct {
		device string
		req    *relayv1.Request
		want   relayv1.ErrorCode
	}{
		"demote self": {a.relayID, &relayv1.Request{Op: &relayv1.Request_DemotePeerHost{DemotePeerHost: &relayv1.DemotePeerHost{
			Zone: zone, HubDeviceId: a.relayID}}}, forbidden},
		"remove_peer_host of a phone": {a.relayID, &relayv1.Request{Op: &relayv1.Request_RemovePeerHost{RemovePeerHost: &relayv1.RemovePeerHost{
			Zone: zone, HubDeviceId: phone}}}, forbidden},
		"remove_peer_reader of a hub": {b.relayID, &relayv1.Request{Op: &relayv1.Request_RemovePeerReader{RemovePeerReader: &relayv1.RemovePeerReader{
			Zone: zone, PhoneDeviceId: a.relayID}}}, forbidden},
		"add_peer_reader of a hub": {b.relayID, &relayv1.Request{Op: &relayv1.Request_AddPeerReader{AddPeerReader: &relayv1.AddPeerReader{
			Zone: zone, PhoneDeviceId: a.relayID}}}, forbidden},
		"add_peer_reader of an unknown device": {b.relayID, &relayv1.Request{Op: &relayv1.Request_AddPeerReader{AddPeerReader: &relayv1.AddPeerReader{
			Zone: zone, PhoneDeviceId: "never-registered"}}}, notFound},
		"create peer/":    {a.relayID, createPeer("peer/"), forbidden},
		"create peer/a/b": {a.relayID, createPeer("peer/a/b"), forbidden},
		"create_upload": {a.relayID, &relayv1.Request{Op: &relayv1.Request_CreateUpload{CreateUpload: &relayv1.CreateUpload{
			Zone: zone, Size: 10}}}, forbidden},
		"bad tag of an outsider": {phone, &relayv1.Request{Op: &relayv1.Request_DeleteByTag{DeleteByTag: &relayv1.DeleteByTag{
			Zone: zone, Tag: "a/b"}}}, forbidden},
		"bad tag of a host": {b.relayID, &relayv1.Request{Op: &relayv1.Request_DeleteByTag{DeleteByTag: &relayv1.DeleteByTag{
			Zone: zone, Tag: "a/b"}}}, relayv1.ErrorCode_ERROR_CODE_UNSPECIFIED},
	} {
		resp := postOp(t, srv, tc.device, tc.req)
		if resp.GetError() == nil || code(resp) != tc.want {
			t.Errorf("%s: %v, want %v", name, resp, tc.want)
		}
	}

	var first string
	for i := range relaytest.MaxOpenInvites {
		resp := postOp(t, srv, a.relayID, invitePeer(zone))
		if resp.GetError() != nil {
			t.Fatalf("invite %d: %v", i, resp)
		}
		if i == 0 {
			first = resp.GetPeerInvite().GetToken()
		}
	}
	if got := code(postOp(t, srv, a.relayID, invitePeer(zone))); got != relayv1.ErrorCode_ERROR_CODE_RATE_LIMITED {
		t.Errorf("an invite past the cap: %v, want RATE_LIMITED", got)
	}
	c := newHub(t, srv)
	_, store := newPhone(t, srv, c)
	addSlot(t, store, c)
	if resp := postOp(t, srv, c.relayID, joinPeer(zone, first)); resp.GetError() != nil {
		t.Errorf("the refused invite dropped an open one: %v", resp)
	}
	clock.Add(relaytest.InviteTTL.Milliseconds())
	for i := range relaytest.MaxOpenInvites {
		if resp := postOp(t, srv, a.relayID, invitePeer(zone)); resp.GetError() != nil {
			t.Fatalf("invite %d once the others expired: %v", i, resp)
		}
	}
}

// Peer writes, create_upload and membership ops need a paying hub
// (ENTITLEMENT_INACTIVE after the FORBIDDEN checks); a read needs only a
// slot holding the hub, and delete_peer_zone nothing — it passes the vouch
// gate too: the creator frees its zone after its slot went away.
func TestPeerZoneStanding(t *testing.T) {
	srv, a, _, phone, _ := peerSetup(t)
	zone := relayv1.PeerZone("link-1")
	inactive := relayv1.ErrorCode_ERROR_CODE_ENTITLEMENT_INACTIVE
	srv.SetPaying(phone, false)
	save := &relayv1.Request{Op: &relayv1.Request_Save{Save: &relayv1.Save{Items: []*relayv1.SaveItem{{
		Record: &relayv1.Record{Zone: zone, Name: "x/t1", Envelope: []byte{1}}}}}}}
	for name, req := range map[string]*relayv1.Request{
		"invite":        invitePeer(zone),
		"save":          save,
		"delete_by_tag": {Op: &relayv1.Request_DeleteByTag{DeleteByTag: &relayv1.DeleteByTag{Zone: zone, Tag: "t1"}}},
		"create_upload": {Op: &relayv1.Request_CreateUpload{CreateUpload: &relayv1.CreateUpload{Zone: zone, Size: 10}}},
	} {
		if got := code(postOp(t, srv, a.relayID, req)); got != inactive {
			t.Errorf("%s of a hub that does not pay: %v, want ENTITLEMENT_INACTIVE", name, got)
		}
	}
	if resp := postOp(t, srv, a.relayID, &relayv1.Request{Op: &relayv1.Request_Changes{Changes: &relayv1.Changes{Zone: zone}}}); resp.GetError() != nil {
		t.Errorf("a read of a hub that does not pay: %v", resp)
	}

	srv.RemoveSlot(phone, a.relayID)
	// No slot holds it: the relay's standing "none" reads nothing, a
	// subscribe included.
	sub := &relayv1.Request{Op: &relayv1.Request_Subscribe{Subscribe: &relayv1.Subscribe{Zones: []string{zone}}}}
	if got := code(wsOp(t, dialWS(t, srv, a.relayID), sub)); got != relayv1.ErrorCode_ERROR_CODE_FORBIDDEN {
		t.Errorf("a hub no slot holds subscribes: %v, want FORBIDDEN", got)
	}
	if got := code(postOp(t, srv, a.relayID, invitePeer(zone))); got != relayv1.ErrorCode_ERROR_CODE_HUB_NOT_VOUCHED {
		t.Errorf("an unvouched creator invites: %v, want HUB_NOT_VOUCHED", got)
	}
	del := &relayv1.Request{Op: &relayv1.Request_DeletePeerZone{DeletePeerZone: &relayv1.DeletePeerZone{Zone: zone}}}
	if resp := postOp(t, srv, a.relayID, del); resp.GetError() != nil || resp.GetOk() == nil {
		t.Errorf("the unvouched creator deletes its zone: %v, want Ok", resp)
	}
}

// subscribe adds all of its zones or none: a peer zone the caller may not
// read refuses the whole call FORBIDDEN, and a member subscribes.
func TestSubscribePeerZoneAllOrNothing(t *testing.T) {
	srv, a, _, _, _ := peerSetup(t)
	zone := relayv1.PeerZone("link-1")
	outsider := newHub(t, srv)
	sub := func(zones ...string) *relayv1.Request {
		return &relayv1.Request{Op: &relayv1.Request_Subscribe{Subscribe: &relayv1.Subscribe{Zones: zones}}}
	}
	own := relayv1.DataZone(outsider.relayID)
	if got := code(wsOp(t, dialWS(t, srv, outsider.relayID), sub(own, zone))); got != relayv1.ErrorCode_ERROR_CODE_FORBIDDEN {
		t.Errorf("an outsider subscribes to the peer zone: %v, want FORBIDDEN", got)
	}
	if got := srv.Subscribed(); len(got) != 0 {
		t.Errorf("a refused subscribe added %v", got)
	}
	if resp := wsOp(t, dialWS(t, srv, a.relayID), sub(zone)); resp.GetError() != nil {
		t.Errorf("a member subscribes: %v", resp)
	}
}

// A socket subscribe never reads scripted answers, so scripting one panics.
func TestAnswerNextRefusesSubscribe(t *testing.T) {
	srv := relaytest.Start(t)
	defer func() {
		if recover() == nil {
			t.Error("AnswerNext(\"subscribe\") did not panic")
		}
	}()
	srv.AnswerNext("subscribe", &relayv1.Response{})
}

// heardBefore reads ws's events up to the first ZoneChanged of marker and
// tells whether one of zone came before it: both ride the socket's one
// event queue in fan-out order, so no wall-clock wait is needed.
func heardBefore(t *testing.T, ws *websocket.Conn, zone, marker string) bool {
	t.Helper()
	heard := false
	// The deadline only bounds a regression that drops the marker; the
	// order of the two events on the socket decides the answer.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for {
		_, b, err := ws.Read(ctx)
		if err != nil {
			t.Fatalf("the marker event never arrived: %v", err)
		}
		var fr relayv1.Frame
		if err := proto.Unmarshal(b, &fr); err != nil {
			t.Fatal(err)
		}
		switch fr.GetEvent().GetZoneChanged().GetZone() {
		case marker:
			return heard
		case zone:
			heard = true
		}
	}
}

// A subscribed hub whose standing fell to none (its slot removed) keeps its
// socket but hears no more of the peer zone's changes (the relay's
// mayReceive).
func TestPeerZoneFanOutNeedsStanding(t *testing.T) {
	srv, a, b, phone, _ := peerSetup(t)
	zone, marker := relayv1.PeerZone("link-1"), relayv1.DataZone(b.relayID)
	ws := dialWS(t, srv, b.relayID)
	sub := &relayv1.Request{Op: &relayv1.Request_Subscribe{Subscribe: &relayv1.Subscribe{Zones: []string{zone, marker}}}}
	if resp := wsOp(t, ws, sub); resp.GetError() != nil {
		t.Fatal(resp)
	}
	save := func(z, name string) {
		t.Helper()
		req := &relayv1.Request{Op: &relayv1.Request_Save{Save: &relayv1.Save{Items: []*relayv1.SaveItem{{
			Record: &relayv1.Record{Zone: z, Name: name, Envelope: []byte{1}}}}}}}
		if resp := postOp(t, srv, a.relayID, req); resp.GetError() != nil {
			t.Fatal(resp)
		}
	}
	save(zone, "x/t1")
	save(marker, "m1")
	if !heardBefore(t, ws, zone, marker) {
		t.Fatal("a held hub heard nothing")
	}
	srv.RemoveSlot(phone, b.relayID)
	save(zone, "x/t2")
	save(marker, "m2")
	if heardBefore(t, ws, zone, marker) {
		t.Error("a hub no slot holds heard the peer zone change")
	}
}

// A held hub that stopped paying reads for PostExpiryReadWindow of the
// relay clock, then nothing; a canned holder that does not pay with no end
// of payment known is the relay's standing "none".
func TestPeerZoneReadWindow(t *testing.T) {
	srv, a, _, phone, clock := peerSetup(t)
	zone := relayv1.PeerZone("link-1")
	read := &relayv1.Request{Op: &relayv1.Request_Changes{Changes: &relayv1.Changes{Zone: zone}}}
	srv.SetPaying(phone, false)
	clock.Add(relaytest.PostExpiryReadWindow.Milliseconds() - 1)
	if resp := postOp(t, srv, a.relayID, read); resp.GetError() != nil {
		t.Errorf("a read inside the window: %v", resp)
	}
	clock.Add(1)
	if got := code(postOp(t, srv, a.relayID, read)); got != relayv1.ErrorCode_ERROR_CODE_FORBIDDEN {
		t.Errorf("a read past the window: %v, want FORBIDDEN", got)
	}

	srv2, c, _, phone2, _ := peerSetup(t)
	srv2.SetPaying(phone2, false) // an end of payment the canned holder must not borrow
	srv2.SetAccountState(&relayv1.AccountState{Phones: []*relayv1.SlotHolder{{PhoneDeviceId: phone2, Paying: false}}})
	if got := code(postOp(t, srv2, c.relayID, read)); got != relayv1.ErrorCode_ERROR_CODE_FORBIDDEN {
		t.Errorf("a canned holder that does not pay: %v, want FORBIDDEN", got)
	}
}

// create_upload into a pairing zone is FORBIDDEN: it takes no attachment.
func TestCreateUploadPairZoneForbidden(t *testing.T) {
	srv, a, _, _, _ := peerSetup(t)
	req := &relayv1.Request{Op: &relayv1.Request_CreateUpload{CreateUpload: &relayv1.CreateUpload{
		Zone: relayv1.PairZone("slot-1"), Size: 10}}}
	if got := code(postOp(t, srv, a.relayID, req)); got != relayv1.ErrorCode_ERROR_CODE_FORBIDDEN {
		t.Errorf("create_upload into a pairing zone: %v, want FORBIDDEN", got)
	}
	if n := len(srv.Uploads()); n != 0 {
		t.Errorf("%d uploads recorded", n)
	}
}

// delete_by_tag removes in batches of name order, each kept on its own: a
// call cut after one committed batch keeps it, and a retry removes exactly
// the rest.
func TestDeleteByTagBatchesSurviveACut(t *testing.T) {
	srv, _, b, _, _ := peerSetup(t)
	zone := relayv1.PeerZone("link-1")
	for _, n := range []string{"a/t1", "b/t1", "c/t1", "d/t1", "e/t1", "f/t2"} {
		srv.Put(zone, n, []byte(n))
	}
	srv.SetDeleteByTagBatch(2)
	srv.CutNextDeleteByTag()
	del := &relayv1.Request{Op: &relayv1.Request_DeleteByTag{DeleteByTag: &relayv1.DeleteByTag{Zone: zone, Tag: "t1"}}}
	// The relay's answer to a request cut part way: an internal error,
	// which the client does not retry by itself.
	if e := postOp(t, srv, b.relayID, del).GetError(); e.GetCode() != relayv1.ErrorCode_ERROR_CODE_UNSPECIFIED || e.GetMessage() != "internal error" {
		t.Fatalf("the cut call: %v, want UNSPECIFIED internal error", e)
	}
	deleted := func() []string {
		t.Helper()
		resp := postOp(t, srv, b.relayID, &relayv1.Request{Op: &relayv1.Request_Changes{Changes: &relayv1.Changes{Zone: zone}}})
		out := slices.Clone(resp.GetChanges().GetDeleted())
		slices.Sort(out)
		return out
	}
	if got := deleted(); !slices.Equal(got, []string{"a/t1", "b/t1"}) {
		t.Fatalf("after the cut: %v deleted, want the first batch", got)
	}
	if resp := postOp(t, srv, b.relayID, del); resp.GetDeleteByTag().GetRemoved() != 3 {
		t.Fatalf("retry: %v, want 3 removed", resp)
	}
	if got := deleted(); len(got) != 5 || slices.Contains(got, "f/t2") {
		t.Errorf("after the retry: %v deleted", got)
	}
}

// A save naming an attachment in a peer zone fails whole, nothing written:
// such a zone never holds a committed attachment, so the relay answers
// attachment_not_found (NOT_FOUND) and rolls the call back.
func TestSavePeerZoneAttachmentRefusedWhole(t *testing.T) {
	srv, _, b, _, _ := peerSetup(t)
	zone := relayv1.PeerZone("link-1")
	req := &relayv1.Request{Op: &relayv1.Request_Save{Save: &relayv1.Save{Items: []*relayv1.SaveItem{
		{Record: &relayv1.Record{Zone: zone, Name: "a/t1", Envelope: []byte{1}}},
		{Record: &relayv1.Record{Zone: zone, Name: "b/t1", Envelope: []byte{1}, AttachmentId: "att-1"}},
	}}}}
	if got := code(postOp(t, srv, b.relayID, req)); got != relayv1.ErrorCode_ERROR_CODE_NOT_FOUND {
		t.Errorf("save with an attachment into a peer zone: %v, want NOT_FOUND", got)
	}
	resp := postOp(t, srv, b.relayID, &relayv1.Request{Op: &relayv1.Request_Changes{Changes: &relayv1.Changes{Zone: zone}}})
	if n := len(resp.GetChanges().GetChanged()); n != 0 {
		t.Errorf("%d records written", n)
	}
}

// A scripted answer (AnswerNext) goes out stamped with the relay's clock,
// as every answer does.
func TestAnswerNextIsStamped(t *testing.T) {
	srv, _, b, _, clock := peerSetup(t)
	clock.Add(1234)
	srv.AnswerNext("delete_by_tag", &relayv1.Response{Result: &relayv1.Response_Ok{Ok: &relayv1.Ok{}}})
	resp := postOp(t, srv, b.relayID, &relayv1.Request{Op: &relayv1.Request_DeleteByTag{DeleteByTag: &relayv1.DeleteByTag{
		Zone: relayv1.PeerZone("link-1"), Tag: "t1"}}})
	if resp.GetOk() == nil || resp.GetRelayNowMs() != clock.Load() {
		t.Errorf("scripted answer %v, want Ok at relay_now_ms %d", resp, clock.Load())
	}
}

// delete_by_tag announces each batch as it is kept, as the relay does: a
// subscriber hears one ZoneChanged per non-empty batch, at its last seq.
func TestDeleteByTagAnnouncesEachBatch(t *testing.T) {
	srv, a, b, _, _ := peerSetup(t)
	zone, marker := relayv1.PeerZone("link-1"), relayv1.DataZone(a.relayID)
	var last uint64
	for _, n := range []string{"a/t1", "b/t1", "c/t1", "d/t1", "e/t1"} {
		last = srv.Put(zone, n, []byte(n))
	}
	ws := dialWS(t, srv, a.relayID)
	sub := &relayv1.Request{Op: &relayv1.Request_Subscribe{Subscribe: &relayv1.Subscribe{Zones: []string{zone, marker}}}}
	if resp := wsOp(t, ws, sub); resp.GetError() != nil {
		t.Fatal(resp)
	}
	srv.SetDeleteByTagBatch(2)
	del := &relayv1.Request{Op: &relayv1.Request_DeleteByTag{DeleteByTag: &relayv1.DeleteByTag{Zone: zone, Tag: "t1"}}}
	if resp := postOp(t, srv, b.relayID, del); resp.GetDeleteByTag().GetRemoved() != 5 {
		t.Fatalf("delete_by_tag: %v", resp)
	}
	mark := &relayv1.Request{Op: &relayv1.Request_Save{Save: &relayv1.Save{Items: []*relayv1.SaveItem{{
		Record: &relayv1.Record{Zone: marker, Name: "m1", Envelope: []byte{1}}}}}}}
	if resp := postOp(t, srv, a.relayID, mark); resp.GetError() != nil {
		t.Fatal(resp)
	}
	var seqs []uint64
	for {
		fr := readFrame(t, ws)
		if fr == nil {
			t.Fatal("socket ended before the marker")
		}
		zc := fr.GetEvent().GetZoneChanged()
		if zc.GetZone() == marker {
			break
		}
		if zc.GetZone() == zone {
			seqs = append(seqs, zc.GetSeq())
		}
	}
	if want := []uint64{last + 2, last + 4, last + 5}; !slices.Equal(seqs, want) {
		t.Errorf("ZoneChanged seqs %v, want %v (one per batch)", seqs, want)
	}
}
