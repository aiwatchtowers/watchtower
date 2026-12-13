package relay

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"watchtower/internal/hub/identity"
	"watchtower/internal/hub/relaytest"
	"watchtower/internal/hub/secure"
	"watchtower/internal/hub/state"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/relay/client"
	"watchtower/internal/hub/transport/relay/relayv1"

	"google.golang.org/protobuf/proto"
)

// testKeys is a throwaway KeySource: the relay never opens an envelope, so
// only the Sealer needs it.
type testKeys struct {
	sig        ed25519.PrivateKey
	kx         *ecdh.PrivateKey
	data, meta []byte
	seq        uint64
}

func newTestKeys(t *testing.T) *testKeys {
	t.Helper()
	_, sig, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	kx, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	k := &testKeys{sig: sig, kx: kx, data: make([]byte, 32), meta: make([]byte, 32)}
	_, _ = rand.Read(k.data)
	_, _ = rand.Read(k.meta)
	return k
}

func (k *testKeys) HubID() secure.ID                   { return secure.ID{0xa, 0xb} }
func (k *testKeys) CurrentEpoch() (uint32, error)      { return 1, nil }
func (k *testKeys) NextSeq() (uint64, error)           { k.seq++; return k.seq, nil }
func (k *testKeys) DataKey(uint32) ([]byte, error)     { return bytes.Clone(k.data), nil }
func (k *testKeys) AlertKey(uint32) ([]byte, error)    { return bytes.Clone(k.data), nil }
func (k *testKeys) MetaKey() ([]byte, error)           { return bytes.Clone(k.meta), nil }
func (k *testKeys) RelayDevices() ([]secure.ID, error) { return nil, nil }
func (k *testKeys) Signer() ed25519.PrivateKey         { return k.sig }
func (k *testKeys) Agreement() *ecdh.PrivateKey        { return k.kx }
func (k *testKeys) AcceptsRelayEpoch(uint32, secure.ID) (bool, error) {
	return false, nil
}
func (k *testKeys) RelayKey(secure.Direction, secure.ID, uint32) ([]byte, error) {
	return nil, errors.New("no relay keys")
}
func (k *testKeys) KeyboxRecipient(secure.ID) (*ecdh.PublicKey, error) {
	return nil, errors.New("no devices")
}

// harness is one hub's transport over a fake relay.
type harness struct {
	relay    *relaytest.Server
	store    *state.Store
	sealer   *secure.Sealer
	key      ed25519.PrivateKey
	assetDir string
	tr       *Transport
	data     string          // the hub's data zone
	opts     []client.Option // the relay client's options
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	return newHarnessOn(t, relaytest.Start(t))
}

// newHarnessOn is newHarness over srv, the relay client built with opts.
func newHarnessOn(t *testing.T, srv *relaytest.Server, opts ...client.Option) *harness {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	st, err := state.Open(filepath.Join(t.TempDir(), "hub"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	h := &harness{relay: srv, store: st, sealer: secure.NewSealer(newTestKeys(t)), key: key, assetDir: t.TempDir(), opts: opts}
	h.tr = h.newTransport(t)
	h.data = transport.DataZone(h.tr.c.DeviceID())
	return h
}

// newTransport builds another transport of the same hub (same key, store).
func (h *harness) newTransport(t *testing.T) *Transport {
	t.Helper()
	c := NewClient(h.relay.URL, h.key, h.opts...)
	tr := New(c, Options{
		Origin: h.relay.URL, HubRelayID: c.DeviceID(), Store: h.store, AssetDir: h.assetDir,
		Clock: func() time.Time { return time.UnixMilli(1_700_000_000_000) },
	})
	t.Cleanup(func() { _ = tr.Close() })
	return tr
}

func (h *harness) seal(t *testing.T, plain, payload string) secure.Record {
	t.Helper()
	r, err := h.sealer.Data(h.data, plain, "", []byte(payload), nil, "")
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// sealAsset seals an asset file into dir and a record that carries it.
func (h *harness) sealAsset(t *testing.T, dir, zone string) (secure.Record, string) {
	t.Helper()
	src, sealedPath := filepath.Join(t.TempDir(), "plain"), filepath.Join(dir, "sealed-asset")
	if err := os.WriteFile(src, bytes.Repeat([]byte("ab"), 1000), 0o600); err != nil {
		t.Fatal(err)
	}
	d, err := secure.EncryptAssetFile(src, sealedPath, secure.ID{1})
	if err != nil {
		t.Fatal(err)
	}
	r, err := h.sealer.Data(zone, "session_report-1", "", []byte(`{}`), &d, sealedPath)
	if err != nil {
		t.Fatal(err)
	}
	return r, sealedPath
}

// nextEvent waits for the next transport event.
func nextEvent(t *testing.T, tr *Transport) transport.Event {
	t.Helper()
	return <-tr.Events()
}

// waitZoneEvent waits for a zone event of zone, skipping others.
func waitZoneEvent(t *testing.T, tr *Transport, zone string) {
	t.Helper()
	for {
		if ev := <-tr.Events(); ev.Zone == zone && ev.Err == nil {
			return
		}
	}
}

func TestRelayTransport_RefusesUnsealedRecord(t *testing.T) {
	h := newHarness(t)
	before := h.relay.Hits()
	items := []transport.SaveItem{{Record: h.seal(t, "target-1", `{}`)}, {Record: secure.Record{}}}
	if _, err := h.tr.Save(t.Context(), items); !errors.Is(err, secure.ErrUnsealed) {
		t.Fatalf("save: %v, want ErrUnsealed", err)
	}
	if n := h.relay.Hits() - before; n != 0 {
		t.Fatalf("%d requests reached the relay", n)
	}
}

func TestRelayTransport_SaveConditionalOutcomes(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	a, b := h.seal(t, "target-1", `{"a":1}`), h.seal(t, "target-2", `{"b":1}`)
	out, err := h.tr.Save(ctx, []transport.SaveItem{{Record: a, Expect: transport.Expect{Mode: transport.ExpectAbsent}}, {Record: b}})
	if err != nil || len(out) != 2 || !out[0].Saved || !out[1].Saved || out[0].RecordSeq != 1 || out[1].RecordSeq != 2 {
		t.Fatalf("first save: %+v, %v", out, err)
	}
	saved := h.relay.Requests("save")[0].GetSave().GetItems()
	if saved[0].GetMustNotExist() != true || saved[1].GetExpect() != nil || saved[0].GetRecord().GetClientModifiedAtMs() != 1_700_000_000_000 {
		t.Fatalf("wire items: %v", saved)
	}
	if !bytes.Equal(saved[0].GetRecord().GetEnvelope(), a.Envelope()) || saved[0].GetRecord().GetName() != a.WireName() {
		t.Fatal("the sealed envelope did not go out as is")
	}
	// Second round: item 0 conflicts (absent expected), item 1 is written at its seq.
	out, err = h.tr.Save(ctx, []transport.SaveItem{
		{Record: a, Expect: transport.Expect{Mode: transport.ExpectAbsent}},
		{Record: b, Expect: transport.Expect{Mode: transport.ExpectSeq, Seq: 2}},
	})
	if err != nil || len(out) != 2 {
		t.Fatalf("second save: %+v, %v", out, err)
	}
	if out[0].Saved || out[0].Refused != nil || out[0].Conflict == nil || out[0].Conflict.RecordSeq != 1 ||
		!bytes.Equal(out[0].Conflict.Envelope, a.Envelope()) {
		t.Fatalf("conflict outcome: %+v", out[0])
	}
	if !out[1].Saved || out[1].RecordSeq != 3 {
		t.Fatalf("conditional write: %+v", out[1])
	}
	dout, err := h.tr.Delete(ctx, h.data, []transport.DeleteItem{
		{Name: a.WireName(), Expect: transport.Expect{Mode: transport.ExpectSeq, Seq: 9}},
		{Name: b.WireName()},
	})
	if err != nil || len(dout) != 2 || dout[0].Saved || dout[0].Conflict == nil || !dout[1].Saved {
		t.Fatalf("delete: %+v, %v", dout, err)
	}
	if _, err := h.tr.Delete(ctx, h.data, []transport.DeleteItem{{Name: "x", Expect: transport.Expect{Mode: transport.ExpectAbsent}}}); err == nil {
		t.Fatal("a delete expecting absence was sent")
	}
}

func TestRelayTransport_ZoneTokensPersist(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	for i := range 3 {
		h.relay.Put(h.data, fmt.Sprintf("n%d", i), []byte{byte(i)})
	}
	h.relay.SetPageLimit(2)
	var got []string
	apply := func(b transport.Batch) error {
		for _, s := range b.Changed {
			got = append(got, s.Name)
		}
		return nil
	}
	if err := h.tr.Pull(ctx, h.data, apply); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []string{"n0", "n1", "n2"}) {
		t.Fatalf("pulled %v", got)
	}
	if tok, err := h.store.ZoneToken(h.data); err != nil || tok != 3 {
		t.Fatalf("stored token %d, %v", tok, err)
	}
	// A failed apply keeps the token where it was.
	h.relay.Put(h.data, "n3", []byte{3})
	if err := h.tr.Pull(ctx, h.data, func(transport.Batch) error { return errors.New("boom") }); err == nil {
		t.Fatal("apply error swallowed")
	}
	if tok, _ := h.store.ZoneToken(h.data); tok != 3 {
		t.Fatalf("token moved past an unapplied page: %d", tok)
	}
	// A new transport over the same sidecar resumes from the stored token.
	got = nil
	if err := h.newTransport(t).Pull(ctx, h.data, apply); err != nil {
		t.Fatal(err)
	}
	reqs := h.relay.Requests("changes")
	if last := reqs[len(reqs)-1].GetChanges(); last.GetSinceSeq() != 3 || !slices.Equal(got, []string{"n3"}) {
		t.Fatalf("resumed from %d, got %v", last.GetSinceSeq(), got)
	}
	if tok, _ := h.store.ZoneToken(h.data); tok != 4 {
		t.Fatalf("stored token %d", tok)
	}
}

func TestRelayTransport_TokenExpiredResetsZoneToZero(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	h.relay.Put(h.data, "n0", []byte{0})
	if err := h.store.SetZoneToken(h.data, 7); err != nil {
		t.Fatal(err)
	}
	if _, err := h.tr.Changes(ctx, h.data, 7); !errors.Is(err, transport.ErrTokenExpired) {
		t.Fatalf("changes: %v", err)
	}
	if tok, err := h.store.ZoneToken(h.data); err != nil || tok != 0 {
		t.Fatalf("token after TOKEN_EXPIRED: %d, %v", tok, err)
	}
	// Pull: the stored token expires again, the zone is pulled from 0.
	if err := h.store.SetZoneToken(h.data, 7); err != nil {
		t.Fatal(err)
	}
	var got []string
	var resets []bool
	if err := h.tr.Pull(ctx, h.data, func(b transport.Batch) error {
		resets = append(resets, b.Reset)
		for _, s := range b.Changed {
			got = append(got, s.Name)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var sinces []uint64
	for _, r := range h.relay.Requests("changes") {
		sinces = append(sinces, r.GetChanges().GetSinceSeq())
	}
	if !slices.Equal(resets, []bool{true}) {
		t.Fatalf("Reset flags %v, want the resync page marked", resets)
	}
	if !slices.Equal(sinces, []uint64{7, 7, 0}) || !slices.Equal(got, []string{"n0"}) {
		t.Fatalf("since sequence %v, got %v", sinces, got)
	}
	if tok, _ := h.store.ZoneToken(h.data); tok != 1 {
		t.Fatalf("token after resync: %d", tok)
	}
}

func TestRelayTransport_SaveErrorRereadsZone(t *testing.T) {
	h := newHarness(t)
	box := transport.MailboxZone(h.tr.c.DeviceID(), "phone1")
	h.relay.FailNext("save", relayv1.ErrorCode_ERROR_CODE_HUB_QUOTA_EXCEEDED)
	r2, err := h.sealer.Data(box, "target-2", "", []byte(`{}`), nil, "")
	if err != nil {
		t.Fatal(err)
	}
	_, err = h.tr.Save(t.Context(), []transport.SaveItem{{Record: h.seal(t, "target-1", `{}`)}, {Record: r2}})
	if !errors.Is(err, transport.ErrHubQuota) {
		t.Fatalf("save: %v", err)
	}
	seen := map[string]bool{}
	for range 2 {
		ev := nextEvent(t, h.tr)
		seen[ev.Zone] = true
	}
	if !seen[h.data] || !seen[box] {
		t.Fatalf("re-read events: %v", seen)
	}
}

func TestRelayTransport_ErrorMapping(t *testing.T) {
	pe := func(c relayv1.ErrorCode) error { return &client.Error{E: &relayv1.Error{Code: c}} }
	cases := []struct {
		code relayv1.ErrorCode
		want error
	}{
		{relayv1.ErrorCode_ERROR_CODE_HUB_QUOTA_EXCEEDED, transport.ErrHubQuota},
		{relayv1.ErrorCode_ERROR_CODE_MAILBOX_QUOTA_EXCEEDED, transport.ErrMailboxQuota},
		{relayv1.ErrorCode_ERROR_CODE_ENTITLEMENT_INACTIVE, transport.ErrEntitlementInactive},
		{relayv1.ErrorCode_ERROR_CODE_FORBIDDEN, transport.ErrForbidden},
		{relayv1.ErrorCode_ERROR_CODE_UNAUTHENTICATED, transport.ErrForbidden},
		{relayv1.ErrorCode_ERROR_CODE_TOKEN_EXPIRED, transport.ErrTokenExpired},
		{relayv1.ErrorCode_ERROR_CODE_UNSUPPORTED_VERSION, transport.ErrUnsupportedVersion},
		{relayv1.ErrorCode_ERROR_CODE_RECORD_TOO_LARGE, transport.ErrRecordTooLarge},
		{relayv1.ErrorCode_ERROR_CODE_ATTACHMENT_TOO_LARGE, transport.ErrRecordTooLarge},
		{relayv1.ErrorCode_ERROR_CODE_RATE_LIMITED, transport.ErrRateLimited},
		{relayv1.ErrorCode_ERROR_CODE_TRAFFIC_LIMIT_EXCEEDED, transport.ErrRateLimited},
		{relayv1.ErrorCode_ERROR_CODE_UNAVAILABLE, transport.ErrUnavailable},
		{relayv1.ErrorCode_ERROR_CODE_ATTESTATION_REQUIRED, ErrAttestationRequired},
		{relayv1.ErrorCode_ERROR_CODE_ATTESTATION_FAILED, ErrAttestationFailed},
		{relayv1.ErrorCode_ERROR_CODE_SLOT_LIMIT, ErrSlotLimit},
		{relayv1.ErrorCode_ERROR_CODE_SLOT_REPLACEMENT_LIMIT, ErrSlotLimit},
	}
	for _, c := range cases {
		err := MapError(pe(c.code))
		if !errors.Is(err, c.want) || client.Code(err) != c.code {
			t.Errorf("%s: %v, want %v with the code kept", c.code, err, c.want)
		}
	}
	for _, code := range []relayv1.ErrorCode{relayv1.ErrorCode_ERROR_CODE_ATTESTATION_REQUIRED, relayv1.ErrorCode_ERROR_CODE_ATTESTATION_FAILED} {
		if !errors.Is(MapError(pe(code)), transport.ErrForbidden) {
			t.Errorf("%s does not read as forbidden", code)
		}
	}
	// Only the zone's FORBIDDEN reads as the zone refused (a closed pairing
	// slot); the device's own refusals do not.
	if !errors.Is(MapError(pe(relayv1.ErrorCode_ERROR_CODE_FORBIDDEN)), transport.ErrZoneForbidden) {
		t.Error("FORBIDDEN does not read as the zone refused")
	}
	for _, code := range []relayv1.ErrorCode{relayv1.ErrorCode_ERROR_CODE_UNAUTHENTICATED,
		relayv1.ErrorCode_ERROR_CODE_ATTESTATION_REQUIRED, relayv1.ErrorCode_ERROR_CODE_ATTESTATION_FAILED} {
		if errors.Is(MapError(pe(code)), transport.ErrZoneForbidden) {
			t.Errorf("%s reads as the zone refused", code)
		}
	}
	unmapped := MapError(pe(relayv1.ErrorCode_ERROR_CODE_PAIRING_EXPIRED))
	if client.Code(unmapped) != relayv1.ErrorCode_ERROR_CODE_PAIRING_EXPIRED || errors.Is(unmapped, transport.ErrUnavailable) {
		t.Errorf("unmapped code: %v", unmapped)
	}
	if err := MapError(client.ErrDisconnected); !errors.Is(err, transport.ErrUnavailable) {
		t.Errorf("disconnected: %v", err)
	}
	if err := MapError(errors.New("dial tcp: refused")); !errors.Is(err, transport.ErrUnavailable) {
		t.Errorf("network: %v", err)
	}
	if err := MapError(client.ErrUnsupportedVersion); !errors.Is(err, transport.ErrUnsupportedVersion) {
		t.Errorf("close 4000: %v", err)
	}
	if err := MapError(context.Canceled); !errors.Is(err, context.Canceled) || errors.Is(err, transport.ErrUnavailable) {
		t.Errorf("canceled: %v", err)
	}
	if MapError(nil) != nil {
		t.Error("nil mapped to an error")
	}
	// Through the transport: an op error comes back mapped.
	h := newHarness(t)
	h.relay.FailNext("changes", relayv1.ErrorCode_ERROR_CODE_FORBIDDEN)
	if _, err := h.tr.Changes(t.Context(), h.data, 0); !errors.Is(err, transport.ErrForbidden) {
		t.Errorf("changes forbidden: %v", err)
	}
	h.relay.FailNext("set_hub_readers", relayv1.ErrorCode_ERROR_CODE_ENTITLEMENT_INACTIVE)
	if err := h.tr.SetHubReaders(t.Context(), []string{"p"}); !errors.Is(err, transport.ErrEntitlementInactive) {
		t.Errorf("set_hub_readers: %v", err)
	}
}

// TestRelayTransport_InternalErrorIsUnavailable (#1872): the relay answers
// UNSPECIFIED "internal error" when its device object fails (the Worker's
// catch around the op dispatch, a public op's catch too). That is the relay
// not finishing the op, so it reads as transport.ErrUnavailable (a retry
// later, a cycle-wide stop) and as ErrRelayInternal for the log class, with
// the code kept. Any other UNSPECIFIED answer stays unclassified.
func TestRelayTransport_InternalErrorIsUnavailable(t *testing.T) {
	internal := &relayv1.Error{Code: relayv1.ErrorCode_ERROR_CODE_UNSPECIFIED, Message: "internal error"}
	err := MapError(&client.Error{E: internal})
	if !errors.Is(err, transport.ErrUnavailable) || !errors.Is(err, ErrRelayInternal) || client.Code(err) != relayv1.ErrorCode_ERROR_CODE_UNSPECIFIED {
		t.Errorf("internal error: %v", err)
	}
	for _, msg := range []string{"invalid request", "not implemented", ""} {
		e := MapError(&client.Error{E: &relayv1.Error{Code: relayv1.ErrorCode_ERROR_CODE_UNSPECIFIED, Message: msg}})
		if errors.Is(e, transport.ErrUnavailable) || errors.Is(e, ErrRelayInternal) {
			t.Errorf("UNSPECIFIED %q read as unavailable: %v", msg, e)
		}
	}
	// Through the transport, on the three ops the hub failed on: a mailbox
	// read, the readers and a save.
	h := newHarness(t)
	h.relay.FailNextWith("changes", internal)
	if _, err := h.tr.Changes(t.Context(), h.data, 0); !errors.Is(err, transport.ErrUnavailable) {
		t.Errorf("changes: %v", err)
	}
	h.relay.FailNextWith("set_hub_readers", internal)
	if err := h.tr.SetHubReaders(t.Context(), []string{"p"}); !errors.Is(err, transport.ErrUnavailable) {
		t.Errorf("set_hub_readers: %v", err)
	}
	h.relay.FailNextWith("get_account_state", internal)
	if _, err := h.tr.AccountState(t.Context()); !errors.Is(err, ErrRelayInternal) {
		t.Errorf("get_account_state: %v", err)
	}
	h.relay.FailNextWith("save", internal)
	if _, err := h.tr.Save(t.Context(), h.items(t, 0, 1)); !errors.Is(err, transport.ErrUnavailable) {
		t.Errorf("save: %v", err)
	}
}

func TestRelayTransport_ConnectRegistersSubscribesAndPulls(t *testing.T) {
	h := newHarness(t)
	h.relay.SetAccountState(&relayv1.AccountState{Phones: []*relayv1.SlotHolder{{PhoneDeviceId: "phone1", Paying: true}}})
	box := transport.MailboxZone(h.tr.c.DeviceID(), "phone1")
	if h.tr.Admitted() {
		t.Fatal("admitted before any account state")
	}
	if err := h.tr.Connect(t.Context(), []string{h.data, box}); err != nil {
		t.Fatal(err)
	}
	reg := h.relay.Requests("register")
	if len(reg) != 1 || reg[0].GetRegister().GetDeviceKind() != relayv1.DeviceKind_DEVICE_KIND_HUB || reg[0].GetRegister().GetAttestation() != nil {
		t.Fatalf("register: %v", reg)
	}
	seen := map[string]bool{}
	for range 2 {
		seen[nextEvent(t, h.tr).Zone] = true
	}
	if !seen[h.data] || !seen[box] {
		t.Fatalf("initial pulls: %v", seen)
	}
	if !h.tr.Admitted() || len(h.relay.Requests("get_account_state")) != 1 {
		t.Fatal("account state not read at connect")
	}
	if !slices.Contains(h.relay.Ops(), "ws:subscribe") {
		t.Fatalf("no subscribe: %v", h.relay.Ops())
	}
	if err := h.tr.Connect(t.Context(), nil); err == nil {
		t.Fatal("a second Connect was accepted")
	}
}

func TestRelayTransport_ConnectRefusesOtherHubID(t *testing.T) {
	h := newHarness(t)
	tr := New(NewClient(h.relay.URL, h.key), Options{Origin: h.relay.URL, HubRelayID: "other", Store: h.store})
	t.Cleanup(func() { _ = tr.Close() })
	if err := tr.Connect(t.Context(), []string{h.data}); err == nil {
		t.Fatal("connect with a mismatched hub relay id")
	}
	if h.relay.Hits() != 0 {
		t.Fatal("requests sent")
	}
}

func TestRelayTransport_ZoneChangedWithoutRecordMeansPull(t *testing.T) {
	h := newHarness(t)
	if err := h.tr.Connect(t.Context(), []string{h.data}); err != nil {
		t.Fatal(err)
	}
	waitZoneEvent(t, h.tr, h.data) // the initial pull
	states := len(h.relay.Requests("get_account_state"))
	// The client's reconnect marker: a record-less ZoneChanged with seq 0.
	h.relay.Push(t, &relayv1.Event{Kind: &relayv1.Event_ZoneChanged{ZoneChanged: &relayv1.ZoneChanged{Zone: h.data}}})
	ev := nextEvent(t, h.tr)
	if ev.Zone != h.data || ev.Control != nil || ev.Err != nil || !ev.Resync {
		t.Fatalf("event: %+v", ev)
	}
	h.relay.WaitRequests("get_account_state", states+1) // re-read after a record-less ZoneChanged
	// A ZoneChanged with a record carries its seq and the record as a
	// one-record page (PullEvent decides whether it saves a read).
	h.relay.Push(t, &relayv1.Event{Kind: &relayv1.Event_ZoneChanged{ZoneChanged: &relayv1.ZoneChanged{
		Zone: h.data, Seq: 4, Record: &relayv1.Record{Zone: h.data, Name: "n", Envelope: []byte{1}, RecordSeq: 4}}}})
	ev = nextEvent(t, h.tr)
	if ev.Zone != h.data || ev.Resync || ev.Seq != 4 || ev.Inline == nil || ev.Inline.NewSeq != 4 ||
		len(ev.Inline.Changed) != 1 || ev.Inline.Changed[0].Name != "n" || ev.Inline.Changed[0].RecordSeq != 4 {
		t.Fatalf("event: %+v", ev)
	}
	// A record written at another seq than the event's is not inline.
	h.relay.Push(t, &relayv1.Event{Kind: &relayv1.Event_ZoneChanged{ZoneChanged: &relayv1.ZoneChanged{
		Zone: h.data, Seq: 6, Record: &relayv1.Record{Zone: h.data, Name: "n", RecordSeq: 5}}}})
	if ev = nextEvent(t, h.tr); ev.Seq != 6 || ev.Inline != nil {
		t.Fatalf("event: %+v", ev)
	}
	// Controls come through, mapped.
	h.relay.Push(t, &relayv1.Event{Kind: &relayv1.Event_Control{Control: &relayv1.Control{
		Kind: relayv1.ControlKind_CONTROL_KIND_PAIRING_OPENED, Detail: "slot1"}}})
	ev = nextEvent(t, h.tr)
	if ev.Control == nil || ev.Control.Kind != transport.PairingOpened || ev.Control.Detail != "slot1" {
		t.Fatalf("control: %+v", ev)
	}
	if got := h.tr.PairZoneFor("slot1"); got != "pair/slot1" {
		t.Fatalf("pair zone %q", got)
	}
}

func TestRelayTransport_UploadThenSaveWithAttachment(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	rec, sealedPath := h.sealAsset(t, h.assetDir, h.data)
	want, _ := os.ReadFile(sealedPath)
	out, err := h.tr.Save(ctx, []transport.SaveItem{{Record: rec}})
	if err != nil || len(out) != 1 || !out[0].Saved {
		t.Fatalf("save: %+v, %v", out, err)
	}
	ops := h.relay.Ops()
	if i, j := slices.Index(ops, "create_upload"), slices.Index(ops, "save"); i < 0 || j < i {
		t.Fatalf("op order %v", ops)
	}
	up := h.relay.Uploads()[0]
	if up.GetZone() != h.data || up.GetSize() != uint64(len(want)) {
		t.Fatalf("create_upload: %v", up)
	}
	if blob, _ := h.relay.Blob("att-1"); !bytes.Equal(blob, want) || h.relay.BlobHeaders()[0].Get("X-Test-Upload") != "yes" {
		t.Fatal("the PUT did not carry the sealed file with the upload's headers")
	}
	saved := h.relay.Requests("save")[0].GetSave().GetItems()[0].GetRecord()
	if saved.GetAttachmentId() != "att-1" || bytes.Contains(saved.GetEnvelope(), want[:64]) {
		t.Fatalf("save record: attachment %q", saved.GetAttachmentId())
	}
	b, err := h.tr.Changes(ctx, h.data, 0)
	if err != nil || len(b.Changed) != 1 || b.Changed[0].AttachmentID != "att-1" {
		t.Fatalf("changes: %+v, %v", b, err)
	}
	dst := filepath.Join(t.TempDir(), "out")
	if err := h.tr.Download(ctx, h.data, "att-1", dst); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(dst)
	if info, err := os.Stat(dst); !bytes.Equal(got, want) || err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("download: %d bytes, %v", len(got), err)
	}
	// After a restart (a new transport, nothing pulled) the caller's zone is enough.
	tr2 := h.newTransport(t)
	if err := tr2.Download(ctx, h.data, "att-1", dst); err != nil {
		t.Fatalf("download from a new transport: %v", err)
	}
	// The relay refuses an attachment named through another zone.
	other := transport.MailboxZone(h.tr.c.DeviceID(), "phone1")
	if err := tr2.Download(ctx, other, "att-1", dst); !errors.Is(err, transport.ErrForbidden) {
		t.Fatalf("other zone: %v", err)
	}
}

func TestRelayTransport_DownloadCappedAndRedirectsChecked(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	rec, sealedPath := h.sealAsset(t, h.assetDir, h.data)
	if _, err := h.tr.Save(ctx, []transport.SaveItem{{Record: rec}}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(sealedPath)
	if err != nil {
		t.Fatal(err)
	}
	h.tr.o.MaxAttachmentBytes = info.Size() - 1
	for _, hide := range []bool{false, true} { // with and without Content-Length
		h.relay.SetHideLength(hide)
		dir := t.TempDir()
		dst := filepath.Join(dir, "out")
		if err := h.tr.Download(ctx, h.data, "att-1", dst); !errors.Is(err, transport.ErrRecordTooLarge) {
			t.Fatalf("hide length %v: %v, want ErrRecordTooLarge", hide, err)
		}
		if left, _ := os.ReadDir(dir); len(left) != 0 {
			t.Fatalf("hide length %v: files left: %v", hide, left)
		}
	}
	h.tr.o.MaxAttachmentBytes = info.Size()
	if err := h.tr.Download(ctx, h.data, "att-1", filepath.Join(t.TempDir(), "out")); err != nil {
		t.Fatalf("at the cap: %v", err)
	}

	// An HTTPS download URL that redirects to plain HTTP is refused.
	plain := h.relay.URL + "/blob/att-1"
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plain, http.StatusFound)
	}))
	t.Cleanup(tlsSrv.Close)
	h.relay.SetDownloadBase(tlsSrv.URL)
	tr := New(NewClient(h.relay.URL, h.key), Options{Origin: h.relay.URL, Store: h.store, HTTP: tlsSrv.Client()})
	t.Cleanup(func() { _ = tr.Close() })
	dst := filepath.Join(t.TempDir(), "out")
	if err := tr.Download(ctx, h.data, "att-1", dst); err == nil || !strings.Contains(err.Error(), "leaves HTTPS") {
		t.Fatalf("https→http redirect: %v", err)
	}
	if _, err := os.Stat(dst); !os.IsNotExist(err) {
		t.Fatal("a file was written for a refused redirect")
	}
	if strings.Contains(fmt.Sprint(tr.Download(ctx, h.data, "att-1", dst)), "X-Sig") {
		t.Fatal("the signed URL reached the error")
	}
	// A redirect loop stops at the cap.
	var loop *httptest.Server
	loop = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, loop.URL+"/again", http.StatusFound)
	}))
	t.Cleanup(loop.Close)
	h.relay.SetDownloadBase(loop.URL)
	if err := h.tr.Download(ctx, h.data, "att-1", dst); err == nil || !strings.Contains(err.Error(), "too many redirects") {
		t.Fatalf("redirect loop: %v", err)
	}
}

func TestRelayTransport_MalformedSaveAnswerIsAnError(t *testing.T) {
	cases := map[string]*relayv1.SaveResult{
		"out of range": {Conflicts: []*relayv1.SaveConflict{{Index: 5}}, Saved: []*relayv1.Record{{RecordSeq: 1}}},
		"repeated":     {Conflicts: []*relayv1.SaveConflict{{Index: 0}, {Index: 0}}},
		"short":        {Saved: []*relayv1.Record{{RecordSeq: 1}}},
		"long":         {Saved: []*relayv1.Record{{RecordSeq: 1}, {RecordSeq: 2}, {RecordSeq: 3}}},
	}
	for name, res := range cases {
		out := make([]transport.Outcome, 2)
		if err := saveOutcomes(res, []int{0, 1}, out); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// Through the transport: the reviewer's answer (2 items, conflict index 5, 1 saved).
	h := newHarness(t)
	h.relay.OverrideNextSave(&relayv1.SaveResult{Conflicts: []*relayv1.SaveConflict{{Index: 5}}, Saved: []*relayv1.Record{{RecordSeq: 1}}})
	items := []transport.SaveItem{{Record: h.seal(t, "target-1", `{}`)}, {Record: h.seal(t, "target-2", `{}`)}}
	if _, err := h.tr.Save(t.Context(), items); err == nil {
		t.Fatal("a malformed save answer was accepted")
	}
}

func TestRelayTransport_AssetOutsideSealerDirRefused(t *testing.T) {
	h := newHarness(t)
	outside, _ := h.sealAsset(t, t.TempDir(), h.data)
	// A symlink inside the asset dir that points at a sealed file outside it.
	src, target := filepath.Join(t.TempDir(), "plain"), filepath.Join(t.TempDir(), "real")
	if err := os.WriteFile(src, []byte("ab"), 0o600); err != nil {
		t.Fatal(err)
	}
	d, err := secure.EncryptAssetFile(src, target, secure.ID{2})
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(h.assetDir, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	linked, err := h.sealer.Data(h.data, "session_report-2", "", []byte(`{}`), &d, link)
	if err != nil {
		t.Fatal(err)
	}
	before := h.relay.Hits()
	for name, rec := range map[string]secure.Record{"outside": outside, "symlink": linked} {
		items := []transport.SaveItem{{Record: h.seal(t, "target-1", `{}`)}, {Record: rec}}
		if _, err := h.tr.Save(t.Context(), items); !errors.Is(err, secure.ErrUnsealed) {
			t.Errorf("%s: %v, want ErrUnsealed", name, err)
		}
	}
	if h.relay.Hits() != before {
		t.Fatal("requests sent for a refused asset")
	}
	// No asset dir configured: every asset is refused.
	h.tr.o.AssetDir = ""
	inside, _ := h.sealAsset(t, h.assetDir, h.data)
	if _, err := h.tr.Save(t.Context(), []transport.SaveItem{{Record: inside}}); !errors.Is(err, secure.ErrUnsealed) {
		t.Fatalf("no asset dir: %v", err)
	}
}

func TestRelayTransport_PairZoneAttachmentRefused(t *testing.T) {
	h := newHarness(t)
	pair := h.tr.PairZoneFor("slot1")
	rec, _ := h.sealAsset(t, h.assetDir, pair)
	out, err := h.tr.Save(t.Context(), []transport.SaveItem{{Record: rec}, {Record: h.seal(t, "target-1", `{}`)}})
	if err != nil || len(out) != 2 {
		t.Fatalf("save: %+v, %v", out, err)
	}
	if out[0].Saved || !errors.Is(out[0].Refused, transport.ErrForbidden) || !out[1].Saved || out[1].RecordSeq != 1 {
		t.Fatalf("outcomes: %+v", out)
	}
	if len(h.relay.Uploads()) != 0 || len(h.relay.Requests("save")[0].GetSave().GetItems()) != 1 {
		t.Fatal("the pairing-zone asset went out")
	}
}

func TestRelayTransport_SetHubReadersAndAccountState(t *testing.T) {
	h := newHarness(t)
	if err := h.tr.SetHubReaders(t.Context(), []string{"p1", "p2"}); err != nil {
		t.Fatal(err)
	}
	if got := h.relay.Readers(); len(got) != 1 || !slices.Equal(got[0], []string{"p1", "p2"}) {
		t.Fatalf("readers: %v", got)
	}
	h.relay.SetAccountState(&relayv1.AccountState{Phones: []*relayv1.SlotHolder{{PhoneDeviceId: "p1", Paying: false}}})
	st, err := h.tr.AccountState(t.Context())
	if err != nil || len(st.GetPhones()) != 1 {
		t.Fatalf("account state: %v, %v", st, err)
	}
	if h.tr.Admitted() {
		t.Fatal("admitted with no paying phone")
	}
}

// TestRelayTransport_DeviceIDMatchesIdentity: the hub's own derivation of its
// relay_device_id (put into device_grant and the QR) is the relay client's.
func TestRelayTransport_DeviceIDMatchesIdentity(t *testing.T) {
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if identity.RelayDeviceID(pub) != client.DeviceID(pub) {
		t.Fatal("identity.RelayDeviceID differs from the relay client's DeviceID")
	}
}

// TestCodeClass (#1872): a protocol error is named by its code for a log
// line ("relay_<code>", never its message), so a code the transport has no
// class for is told apart in the hub's log; anything else has none.
func TestCodeClass(t *testing.T) {
	pe := func(c relayv1.ErrorCode, msg string) error {
		return MapError(&client.Error{E: &relayv1.Error{Code: c, Message: msg}})
	}
	cases := []struct {
		err  error
		want string
	}{
		{pe(relayv1.ErrorCode_ERROR_CODE_PAIRING_EXPIRED, ""), "relay_pairing_expired"},
		{pe(relayv1.ErrorCode_ERROR_CODE_NOT_FOUND, "not found"), "relay_not_found"},
		{pe(relayv1.ErrorCode_ERROR_CODE_UNSPECIFIED, "invalid request"), "relay_unspecified"},
		{fmt.Errorf("slices: saving x: %w", pe(relayv1.ErrorCode_ERROR_CODE_CONFLICT, "")), "relay_conflict"},
		{MapError(errors.New("dial tcp: refused")), ""},
		{errors.New("plain"), ""},
		{nil, ""},
	}
	for _, c := range cases {
		if got := CodeClass(c.err); got != c.want {
			t.Errorf("CodeClass(%v) = %q, want %q", c.err, got, c.want)
		}
	}
}

// connectVouched vouches the hub (a phone holds it) and connects its
// transport to the data zone, past the initial pull.
func (h *harness) connectVouched(t *testing.T) {
	t.Helper()
	h.relay.SetAccountState(&relayv1.AccountState{Phones: []*relayv1.SlotHolder{{PhoneDeviceId: "phone1", Paying: true}}})
	if err := h.tr.Connect(t.Context(), []string{h.data}); err != nil {
		t.Fatal(err)
	}
	waitZoneEvent(t, h.tr, h.data)
}

// opsSince is the ops the relay saw after the first n, by name ("ws:save"
// for one over the WebSocket, "save" over HTTPS) → count.
func opsSince(srv *relaytest.Server, n int) map[string]int {
	out := map[string]int{}
	for _, op := range srv.Ops()[n:] {
		out[op]++
	}
	return out
}

// TestTransport_OpsGoOverTheSocketWhenOpen: once connected, the hub's ops go
// over its WebSocket; none goes over HTTPS.
func TestTransport_OpsGoOverTheSocketWhenOpen(t *testing.T) {
	h := newHarness(t)
	h.connectVouched(t)
	ctx := t.Context()
	mark := len(h.relay.Ops())
	a := h.seal(t, "target-1", `{"a":1}`)
	if out, err := h.tr.Save(ctx, []transport.SaveItem{{Record: a}}); err != nil || !out[0].Saved {
		t.Fatalf("save: %+v, %v", out, err)
	}
	if b, err := h.tr.Changes(ctx, h.data, 0); err != nil || len(b.Changed) != 1 {
		t.Fatalf("changes: %+v, %v", b, err)
	}
	if _, err := h.tr.Delete(ctx, h.data, []transport.DeleteItem{{Name: a.WireName()}}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.tr.AccountState(ctx); err != nil {
		t.Fatal(err)
	}
	got := opsSince(h.relay, mark)
	for _, op := range []string{"save", "changes", "delete", "get_account_state"} {
		if got["ws:"+op] != 1 || got[op] != 0 {
			t.Fatalf("%s: %v, want once over the socket and never over HTTPS", op, got)
		}
	}
}

// TestTransport_FallsBackToHTTPSWhenDisconnected: while the socket is down
// ops go over HTTPS, back over the socket once it reconnects, and over HTTPS
// again after Close.
func TestTransport_FallsBackToHTTPSWhenDisconnected(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		srv := relaytest.StartInMemory(t)
		h := newHarnessOn(t, srv, client.WithHTTPClient(srv.HTTPClient()))
		h.connectVouched(t)
		ctx := t.Context()
		changes := func(want string) {
			t.Helper()
			mark := len(srv.Ops())
			if _, err := h.tr.Changes(ctx, h.data, 0); err != nil {
				t.Fatal(err)
			}
			if got := opsSince(srv, mark); got[want] != 1 {
				t.Fatalf("changes went %v, want %s", got, want)
			}
		}
		srv.SetWebSocketDown(true)
		synctest.Wait() // the client noticed and waits to reconnect
		if h.tr.Connected() {
			t.Fatal("connected with the socket down")
		}
		changes("changes")
		srv.SetWebSocketDown(false)
		for !h.tr.Connected() {
			time.Sleep(time.Second) // the bubble's clock: the reconnect backoff
		}
		changes("ws:changes")
		_ = h.tr.Close()
		changes("changes")
	})
}

// TestTransport_SaveResentAfterSocketDropIsIdempotent: a conditional save
// whose socket drops after its frame went out (the relay wrote it) is sent
// again over HTTPS, meets its own record and settles; the zone holds one
// record. A conditional delete is resent the same way.
func TestTransport_SaveResentAfterSocketDropIsIdempotent(t *testing.T) {
	t.Run("save", func(t *testing.T) {
		h := newHarness(t)
		h.connectVouched(t)
		ctx := t.Context()
		a := h.seal(t, "target-1", `{"a":1}`)
		mark := len(h.relay.Ops())
		h.relay.DropAfterNext("save")
		out, err := h.tr.Save(ctx, []transport.SaveItem{{Record: a, Expect: transport.Expect{Mode: transport.ExpectAbsent}}})
		if err != nil || len(out) != 1 || out[0].Conflict == nil || !bytes.Equal(out[0].Conflict.Envelope, a.Envelope()) {
			t.Fatalf("save: %+v, %v; want a conflict on its own record", out, err)
		}
		if got := opsSince(h.relay, mark); got["ws:save"] != 1 || got["save"] != 1 {
			t.Fatalf("ops %v, want the socket's save and one HTTPS resend", got)
		}
		if b, err := h.tr.Changes(ctx, h.data, 0); err != nil || len(b.Changed) != 1 {
			t.Fatalf("zone: %+v, %v; want one record", b, err)
		}
	})
	t.Run("delete", func(t *testing.T) {
		h := newHarness(t)
		h.connectVouched(t)
		ctx := t.Context()
		seq := h.relay.Put(h.data, "target-1", []byte{1})
		mark := len(h.relay.Ops())
		h.relay.DropAfterNext("delete")
		out, err := h.tr.Delete(ctx, h.data, []transport.DeleteItem{{Name: "target-1", Expect: transport.Expect{Mode: transport.ExpectSeq, Seq: seq}}})
		// The resend meets the record already gone: a conflict with no
		// current record, as a caller's own retry got before.
		if err != nil || len(out) != 1 || out[0].Saved || out[0].Conflict != nil {
			t.Fatalf("delete: %+v, %v; want a conflict on the gone record", out, err)
		}
		if got := opsSince(h.relay, mark); got["ws:delete"] != 1 || got["delete"] != 1 {
			t.Fatalf("ops %v, want the socket's delete and one HTTPS resend", got)
		}
		if b, err := h.tr.Changes(ctx, h.data, 0); err != nil || len(b.Changed) != 0 || len(b.Deleted) != 1 {
			t.Fatalf("zone: %+v, %v; want the record deleted once", b, err)
		}
	})
}

// TestTransport_UnconditionalWriteNotResentAfterSocketDrop: an unconditional
// save or delete whose socket drops after its frame went out is not sent
// again; the caller gets transport.ErrUnavailable.
func TestTransport_UnconditionalWriteNotResentAfterSocketDrop(t *testing.T) {
	for _, op := range []string{"save", "delete"} {
		t.Run(op, func(t *testing.T) {
			h := newHarness(t)
			h.connectVouched(t)
			ctx := t.Context()
			a := h.seal(t, "target-1", `{"a":1}`)
			if op == "delete" {
				h.relay.Put(h.data, a.WireName(), a.Envelope())
			}
			mark := len(h.relay.Ops())
			h.relay.DropAfterNext(op)
			var err error
			if op == "save" {
				_, err = h.tr.Save(ctx, []transport.SaveItem{{Record: a}})
			} else {
				_, err = h.tr.Delete(ctx, h.data, []transport.DeleteItem{{Name: a.WireName()}})
			}
			if !errors.Is(err, transport.ErrUnavailable) {
				t.Fatalf("%s: %v, want ErrUnavailable", op, err)
			}
			if got := opsSince(h.relay, mark); got["ws:"+op] != 1 || got[op] != 0 {
				t.Fatalf("ops %v, want the socket's %s alone", got, op)
			}
		})
	}
}

// TestTransport_RefusedBeforeSendFallsBackForAnyOp: with no socket the
// request is never written, so even an unconditional write goes over HTTPS.
func TestTransport_RefusedBeforeSendFallsBackForAnyOp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		srv := relaytest.StartInMemory(t)
		h := newHarnessOn(t, srv, client.WithHTTPClient(srv.HTTPClient()))
		h.connectVouched(t)
		ctx := t.Context()
		srv.SetWebSocketDown(true)
		synctest.Wait()
		mark := len(srv.Ops())
		a := h.seal(t, "target-1", `{"a":1}`)
		if out, err := h.tr.Save(ctx, []transport.SaveItem{{Record: a}}); err != nil || !out[0].Saved {
			t.Fatalf("save: %+v, %v", out, err)
		}
		if _, err := h.tr.Delete(ctx, h.data, []transport.DeleteItem{{Name: a.WireName()}}); err != nil {
			t.Fatal(err)
		}
		if err := h.tr.SetHubReaders(ctx, []string{"phone1"}); err != nil {
			t.Fatal(err)
		}
		got := opsSince(srv, mark)
		for _, op := range []string{"save", "delete", "set_hub_readers"} {
			if got[op] != 1 || got["ws:"+op] != 0 {
				t.Fatalf("%s: %v, want once over HTTPS", op, got)
			}
		}
	})
}

// TestTransport_LargeSaveGoesOverTheSocket: a save far over a WebSocket
// library's default 32 KiB message limit goes over the socket as is.
func TestTransport_LargeSaveGoesOverTheSocket(t *testing.T) {
	h := newHarness(t)
	h.connectVouched(t)
	mark := len(h.relay.Ops())
	big := h.seal(t, "target-1", `{"pad":"`+strings.Repeat("x", 200<<10)+`"}`)
	if out, err := h.tr.Save(t.Context(), []transport.SaveItem{{Record: big}}); err != nil || !out[0].Saved {
		t.Fatalf("save: %+v, %v", out, err)
	}
	if got := opsSince(h.relay, mark); got["ws:save"] != 1 || got["save"] != 0 {
		t.Fatalf("ops %v, want the save once over the socket", got)
	}
}

// TestTransport_UnansweredSocketRequestTimesOut: a request the relay never
// answers on a live socket ends after socketOpTimeout (the HTTPS client's
// timeout) as an unknown outcome: a read is sent again over HTTPS, an
// unconditional write returns ErrUnavailable.
func TestTransport_UnansweredSocketRequestTimesOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		srv := relaytest.StartInMemory(t)
		h := newHarnessOn(t, srv, client.WithHTTPClient(srv.HTTPClient()))
		h.connectVouched(t)
		ctx := t.Context()
		mark, start := len(srv.Ops()), time.Now()
		srv.MuteNext("changes")
		if _, err := h.tr.Changes(ctx, h.data, 0); err != nil {
			t.Fatalf("changes: %v", err)
		}
		if waited := time.Since(start); waited != socketOpTimeout {
			t.Fatalf("waited %s, want %s", waited, socketOpTimeout)
		}
		if got := opsSince(srv, mark); got["ws:changes"] != 1 || got["changes"] != 1 {
			t.Fatalf("ops %v, want the muted socket read and one HTTPS read", got)
		}
		mark = len(srv.Ops())
		srv.MuteNext("save")
		if _, err := h.tr.Save(ctx, []transport.SaveItem{{Record: h.seal(t, "target-1", `{}`)}}); !errors.Is(err, transport.ErrUnavailable) {
			t.Fatalf("save: %v, want ErrUnavailable", err)
		}
		if got := opsSince(srv, mark); got["ws:save"] != 1 || got["save"] != 0 {
			t.Fatalf("ops %v, want the socket's save alone", got)
		}
	})
}

// TestTransport_UnansweredSocketReadLeavesHTTPSATurn: a read whose caller
// has a deadline (the pump's account read, accountTimeout) spends at most
// half of what is left on the socket, so a socket that never answers
// get_account_state still leaves HTTPS its turn inside the caller's budget.
func TestTransport_UnansweredSocketReadLeavesHTTPSATurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		srv := relaytest.StartInMemory(t)
		h := newHarnessOn(t, srv, client.WithHTTPClient(srv.HTTPClient()))
		h.connectVouched(t)
		ctx, cancel := context.WithTimeout(t.Context(), accountTimeout)
		defer cancel()
		mark, start := len(srv.Ops()), time.Now()
		srv.MuteNext("get_account_state")
		st, err := h.tr.AccountState(ctx)
		if err != nil || st == nil {
			t.Fatalf("account state: %v, %v, want the HTTPS answer", st, err)
		}
		if waited := time.Since(start); waited != accountTimeout/2 {
			t.Fatalf("waited %s on the socket, want %s", waited, accountTimeout/2)
		}
		if got := opsSince(srv, mark); got["ws:get_account_state"] != 1 || got["get_account_state"] != 1 {
			t.Fatalf("ops %v, want the muted socket read and one HTTPS read", got)
		}
	})
}

// TestTransport_CancelAfterWriteIsNotResent: the caller's ctx ending while a
// written request waits for its answer returns ctx's error, nothing resent.
func TestTransport_CancelAfterWriteIsNotResent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		srv := relaytest.StartInMemory(t)
		h := newHarnessOn(t, srv, client.WithHTTPClient(srv.HTTPClient()))
		h.connectVouched(t)
		mark := len(srv.Ops())
		srv.MuteNext("changes")
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			_, err := h.tr.Changes(ctx, h.data, 0)
			done <- err
		}()
		synctest.Wait() // written, waiting for the answer
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("changes: %v, want context.Canceled", err)
		}
		if got := opsSince(srv, mark); got["ws:changes"] != 1 || got["changes"] != 0 {
			t.Fatalf("ops %v, want the socket read alone", got)
		}
	})
}

// TestTransport_SocketUnauthenticatedFallsBackToHTTPS: an op the socket's
// session no longer covers goes over HTTPS, which signs in again.
func TestTransport_SocketUnauthenticatedFallsBackToHTTPS(t *testing.T) {
	h := newHarness(t)
	h.connectVouched(t)
	mark := len(h.relay.Ops())
	h.relay.FailNext("save", relayv1.ErrorCode_ERROR_CODE_UNAUTHENTICATED)
	if out, err := h.tr.Save(t.Context(), []transport.SaveItem{{Record: h.seal(t, "target-1", `{}`)}}); err != nil || !out[0].Saved {
		t.Fatalf("save: %+v, %v", out, err)
	}
	if got := opsSince(h.relay, mark); got["ws:save"] != 1 || got["save"] != 1 {
		t.Fatalf("ops %v, want the refused socket save and one over HTTPS", got)
	}
}

func TestResendable(t *testing.T) {
	seq := uint64(3)
	cond := &relayv1.SaveItem{Expect: &relayv1.SaveItem_ExpectedSeq{ExpectedSeq: 3}}
	absent := &relayv1.SaveItem{Expect: &relayv1.SaveItem_MustNotExist{MustNotExist: true}}
	plain := &relayv1.SaveItem{}
	for _, c := range []struct {
		name string
		req  *relayv1.Request
		want bool
	}{
		{"changes", &relayv1.Request{Op: &relayv1.Request_Changes{Changes: &relayv1.Changes{}}}, true},
		{"get_account_state", &relayv1.Request{Op: &relayv1.Request_GetAccountState{GetAccountState: &relayv1.GetAccountState{}}}, true},
		{"get_download", &relayv1.Request{Op: &relayv1.Request_GetDownload{GetDownload: &relayv1.GetDownload{}}}, true},
		{"conditional save", &relayv1.Request{Op: &relayv1.Request_Save{Save: &relayv1.Save{Items: []*relayv1.SaveItem{cond, absent}}}}, true},
		{"mixed save", &relayv1.Request{Op: &relayv1.Request_Save{Save: &relayv1.Save{Items: []*relayv1.SaveItem{cond, plain}}}}, false},
		{"conditional delete", &relayv1.Request{Op: &relayv1.Request_Delete{Delete: &relayv1.Delete{Items: []*relayv1.DeleteItem{{ExpectedSeq: &seq}}}}}, true},
		{"mixed delete", &relayv1.Request{Op: &relayv1.Request_Delete{Delete: &relayv1.Delete{Items: []*relayv1.DeleteItem{{ExpectedSeq: &seq}, {}}}}}, false},
		{"send_alert", &relayv1.Request{Op: &relayv1.Request_SendAlert{SendAlert: &relayv1.SendAlert{}}}, false},
		{"set_hub_readers", &relayv1.Request{Op: &relayv1.Request_SetHubReaders{SetHubReaders: &relayv1.SetHubReaders{}}}, false},
		{"create_upload", &relayv1.Request{Op: &relayv1.Request_CreateUpload{CreateUpload: &relayv1.CreateUpload{}}}, false},
	} {
		if got := resendable(c.req); got != c.want {
			t.Errorf("%s: resendable %v, want %v", c.name, got, c.want)
		}
	}
}

func TestControlOfPushHealthChanged(t *testing.T) {
	c, ok := controlOf(&relayv1.Control{Kind: relayv1.ControlKind_CONTROL_KIND_PUSH_HEALTH_CHANGED, Detail: "phone-a"})
	if !ok || c.Kind != transport.PushHealthChanged || c.Detail != "phone-a" {
		t.Fatalf("controlOf = %+v, %v", c, ok)
	}
}

// An unknown kind (a newer relay) is skipped, never mapped to a zero kind.
func TestControlOfSkipsUnknownKind(t *testing.T) {
	if c, ok := controlOf(&relayv1.Control{Kind: relayv1.ControlKind(99), Detail: "x"}); ok {
		t.Fatalf("an unknown kind mapped to %+v", c)
	}
}

// holdFirstAccountRead is a RoundTripper that lets the first get_account_state
// reach the relay (so its answer is fixed) and holds the answer until release
// is closed; every other request passes through.
type holdFirstAccountRead struct {
	inner   http.RoundTripper
	reached chan struct{} // closed once the first read's answer is held
	release chan struct{}
	once    sync.Once
	reads   atomic.Int32 // get_account_state requests that reached the relay
}

func (h *holdFirstAccountRead) RoundTrip(r *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	var req relayv1.Request
	first := proto.Unmarshal(body, &req) == nil && req.GetGetAccountState() != nil
	if first {
		h.reads.Add(1)
		first = false
		h.once.Do(func() { first = true })
	}
	resp, err := h.inner.RoundTrip(r)
	if first && err == nil {
		close(h.reached)
		<-h.release
	}
	return resp, err
}

// TestAccountStateReadsAreSerialized: while read A is held (the relay fixed
// its "old" answer), a second read B and a third C park on the slot and reach
// no relay; C's cancel returns context.Canceled at once; once A is released A
// returns "old", B "new", the known state is B's and the relay saw two reads.
func TestAccountStateReadsAreSerialized(t *testing.T) {
	srv := relaytest.Start(t)
	hold := &holdFirstAccountRead{inner: http.DefaultTransport, reached: make(chan struct{}), release: make(chan struct{})}
	h := newHarnessOn(t, srv, client.WithHTTPClient(&http.Client{Transport: hold}))
	waiting := make(chan struct{}, 3)
	h.tr.accountWaiting = func() { waiting <- struct{}{} }
	failure := func(f string) *relayv1.AccountState {
		return &relayv1.AccountState{Phones: []*relayv1.SlotHolder{{PhoneDeviceId: "p1", Paying: true, PushFailure: f}}}
	}
	srv.SetAccountState(failure("old"))
	type result struct {
		st  *relayv1.AccountState
		err error
	}
	read := func(ctx context.Context) chan result {
		c := make(chan result, 1)
		go func() {
			st, err := h.tr.AccountState(ctx)
			c <- result{st, err}
		}()
		return c
	}
	release := sync.OnceFunc(func() { close(hold.release) })
	defer release() // a failing test never leaves A held
	waitFor := func(what string, ch chan struct{}) {
		t.Helper()
		select {
		case <-ch:
		case <-t.Context().Done():
			t.Fatalf("%s never happened", what)
		}
	}
	a := read(t.Context())
	<-waiting // A's own pass through the hook
	select {
	case <-hold.reached: // A holds the "old" answer
	case r := <-a:
		t.Fatalf("A finished before being held: %v, %v", r.st, r.err)
	case <-t.Context().Done():
		t.Fatal("A never reached the relay")
	}
	srv.SetAccountState(failure("new"))

	b := read(t.Context())
	waitFor("B reaching the slot", waiting)
	ctxC, cancelC := context.WithCancel(t.Context())
	defer cancelC()
	c := read(ctxC)
	waitFor("C reaching the slot", waiting)
	cancelC()
	select {
	case rc := <-c:
		if !errors.Is(rc.err, context.Canceled) {
			t.Fatalf("cancelled waiter returned %v, %v; want context.Canceled", rc.st, rc.err)
		}
	case rb := <-b:
		t.Fatalf("B finished while A was held: %v, %v", rb.st, rb.err)
	case <-t.Context().Done():
		t.Fatal("the cancelled waiter did not return while A was held")
	}
	if n := hold.reads.Load(); n != 1 {
		t.Fatalf("relay saw %d reads while A was held, want 1", n)
	}

	release()
	ra := <-a
	if ra.err != nil || ra.st.GetPhones()[0].GetPushFailure() != "old" {
		t.Fatalf("A's caller got %v, %v; want its own answer", ra.st, ra.err)
	}
	rb := <-b
	if rb.err != nil || rb.st.GetPhones()[0].GetPushFailure() != "new" {
		t.Fatalf("B's caller got %v, %v; want the newer answer", rb.st, rb.err)
	}
	known, ok := h.tr.KnownAccountState()
	if !ok || known.GetPhones()[0].GetPushFailure() != "new" {
		t.Fatalf("known state = %v, %v; want the later read's", known, ok)
	}
	if n := hold.reads.Load(); n != 2 {
		t.Fatalf("relay saw %d reads in all, want 2", n)
	}
}
