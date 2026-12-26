// Package relaytest is an in-process fake of the hosted relay over the
// copied proto (internal/hub/transport/relay/relayv1): POST /v1/op, the
// WebSocket at /v1/ws (hello, subscribe, pushed events) and opaque blob URLs
// for attachments. It keeps last-version records with a per-zone counter, as
// the relay does, and models the account side the hub depends on: pairing
// slots (open_pairing → Control{PAIRING_OPENED} to the hub, promote_pairing),
// direct slots (add_slot), the phones holding a hub with their paying flag
// (get_account_state), and Control{ENTITLEMENT_EXPIRED} to the hub when a
// phone stops paying (SetPaying).
//
// Vouched hubs (relay proto README, "Vouched hubs"): a hub (DEVICE_KIND_HUB or
// DEVICE_KIND_MAC) in no phone's slot may only run get_account_state,
// subscribe, close_pairing and save/delete/changes on pair/ zones; every
// other op, over HTTP or its open socket, answers HUB_NOT_VOUCHED. A phone
// vouches for a hub with a VOUCH challenge and vouch_hub (checked in the
// relay's order: FORBIDDEN, ENTITLEMENT_INACTIVE, ATTESTATION_FAILED for a
// nonce that is not an unused VOUCH nonce of this phone, NOT_FOUND, SLOT_LIMIT;
// attestation itself is not modelled: FailNext("vouch_hub", …) stands in), and
// the pending vouch lives 10 minutes; promote_pairing and add_slot of a hub
// not yet in the phone's slots consume it or answer HUB_NOT_VOUCHED. A hub
// newly put into a slot gets Control{SLOT_ADDED, detail: the phone's device
// id}, best effort: only on an open socket, dropped otherwise. No quotas (only
// the relay's size limits, MaxRecordBytes and MaxBodyBytes).
//
// Zone access: peer zones (peer/<workspace link>) keep the relay's rules
// (zone/peer.ts, device/ops.ts), after the vouch gate: no peer op is open to
// an unvouched hub but delete_peer_zone, so the creator frees its zone after
// its slot went away. Every peer op answers FORBIDDEN for a name ParseZone
// does not read as peer/<id>. create_peer_zone, invite_peer_host,
// join_peer_zone, remove_peer_host, demote_peer_host and delete_peer_zone
// are hub ops (FORBIDDEN for anyone else); the zone's creator alone invites
// (a single-use token living InviteTTL of the relay clock, at most
// MaxOpenInvites unexpired at once — RATE_LIMITED past it), removes (never
// itself, never a phone reader), demotes (never itself; NOT_FOUND for a
// non-member) and deletes it; host members save, delete, run delete_by_tag
// and add or remove phone readers (add_peer_reader: NOT_FOUND for an
// unregistered device, FORBIDDEN for a hub; remove_peer_reader: FORBIDDEN
// for a hub member); host members, demoted hubs and phone readers read it
// (changes, get_download, subscribe — all of a subscribe's zones or none)
// and hear its ZoneChanged. A hub member reads and hears it only with a
// standing: some phone holding it in a slot pays, or stopped paying
// (SetPaying false) less than PostExpiryReadWindow of the relay clock ago;
// a hub no slot holds, or held only by a canned SetAccountState holder that
// does not pay, has the relay's standing "none". After the FORBIDDEN
// checks, a hub that does not pay gets ENTITLEMENT_INACTIVE on create,
// invite, join, remove, demote, the reader ops, delete_by_tag, save, delete
// and create_upload — never on delete_peer_zone nor on a read. Anyone
// else, and everyone once the zone is deleted, gets FORBIDDEN, a whole save
// naming it too; a deleted name is never created again. A peer zone takes
// no attachment (create_upload: the write check, then FORBIDDEN; a save
// naming one: NOT_FOUND for the whole save, nothing written); nor does a
// pairing zone (the same answers). delete_by_tag checks access first, then
// refuses a bad tag UNSPECIFIED "invalid request", spares the link's own
// records (lease, config, applied/…, kb/…) and removes in batches of name
// order (SetDeleteByTagBatch, CutNextDeleteByTag). Every other zone has
// no access rules beyond the vouch gate and EnforceMailboxRead: every device
// that may write a zone reads and writes every zone.
//
// Time: every answer, errors and subscribe included, carries relay_now_ms
// from SetNow's clock, and a save stamps server_saved_at_ms with it (Put
// does not: its records look saved by a relay before the field).
//
// Pushes (relay push.ts/ops.ts at the pinned commit): register_push keeps a
// phone's token (FORBIDDEN for a non-phone, UNSPECIFIED "invalid request" for
// an empty or non-hex token or no env); send_alert is checked in the relay's
// order after the vouch gate — FORBIDDEN for a caller that is not a hub,
// UNSPECIFIED "not implemented" while SetPushOff(true) (no APNs key),
// FORBIDDEN when the phone does not hold the hub in a slot,
// ENTITLEMENT_INACTIVE when it does not pay, FORBIDDEN when it is not in the
// hub's last set_hub_readers, RECORD_TOO_LARGE when the APNs body would pass
// 4096 bytes, NOT_FOUND without a token — and an accepted alert is kept for
// Alerts (no APNs is modelled). With SetAccountState the slot and paying
// checks read the canned state (see holder). FailNextWith scripts any other
// answer.
//
// Test-only: never imported by production code
// (TestRelaytestIsImportedOnlyByTests).
package relaytest

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"google.golang.org/protobuf/proto"

	"watchtower/internal/hub/transport/relay/client"
	"watchtower/internal/hub/transport/relay/relayv1"
)

// pairingTTL is how long an opened pairing slot lives.
const pairingTTL = 10 * time.Minute

// VouchTTL is how long a phone's pending vouch for a hub lives.
const VouchTTL = 10 * time.Minute

// maxMacs is the hubs one account may hold in its slots.
const maxMacs = 3

// The relay's push limits (apns.ts MAX_PAYLOAD_BYTES, the alert body around
// the base64 envelope, ops.ts MAX_PUSH_TOKEN_CHARS).
const (
	maxPushPayload    = 4096
	alertBodyOverhead = 67
	maxPushTokenChars = 200
)

// The relay's size limits (relay design §8, relay v1 plan Tasks 6 and 9):
// a record's envelope over MaxRecordBytes, or an op body over MaxBodyBytes,
// is refused RECORD_TOO_LARGE as a whole, before anything is written.
const (
	MaxRecordBytes = 1 << 20
	MaxBodyBytes   = MaxRecordBytes + 64<<10
)

// writeTimeout bounds one pushed WebSocket frame.
const writeTimeout = 5 * time.Second

// Server is one fake relay. URL is its origin.
type Server struct {
	URL  string
	srv  *httptest.Server
	hits atomic.Int64 // every HTTP request, the WebSocket and blobs included
	// pipes and pipeClient: StartInMemory's listener and its clients' HTTP.
	pipes      *pipeListener
	pipeClient *http.Client

	mu          sync.Mutex
	ops         []string
	reqs        []*relayv1.Request
	opSeen      chan struct{}                // closed and replaced at each HTTP op (WaitRequests)
	frames      [][]byte                     // every op body, WebSocket frame and blob received
	fail        map[string][]*relayv1.Error  // op → scripted errors, one per call
	failSave    map[string]relayv1.ErrorCode // zone → code for the next save into it
	zones       map[string]*zone
	blobs       map[string][]byte
	blobHeaders []http.Header
	uploads     []*relayv1.CreateUpload
	attZone     map[string]string
	account     *relayv1.AccountState // answered verbatim to every get_account_state when set
	readers     [][]string
	hubReaders  map[string][]string // hub → its last set_hub_readers
	pushTokens  map[string]string   // phone → its register_push token
	pushOff     bool                // send_alert answers "not implemented"
	// enforceMailboxRead: see EnforceMailboxRead.
	enforceMailboxRead bool
	alerts             []Alert // accepted send_alert requests, in order
	subscribed         []string
	pageLimit          int
	hideLength         bool                // blob GETs stream with no Content-Length
	downloadBase       string              // get_download URL base ("" = this server)
	saveOverride       *relayv1.SaveResult // answered to the next save instead
	dropAfter          map[string]int      // op → WebSocket requests to run and then cut unanswered
	mute               map[string]int      // op → WebSocket requests to run and never answer

	kinds    map[string]relayv1.DeviceKind // registered devices
	pairings map[string]pairing            // open pairing slots by id
	slots    map[string][]string           // phone → the hubs (Macs) its account holds, sorted
	paying   map[string]bool               // phone → paying; a phone not here pays
	pushFail map[string]pushFailure        // phone → APNs refusal in its slot holder
	expired  map[string]time.Time          // phone → when SetPaying(false) ended its payment
	deleted  map[string]bool               // phone → its account was deleted (delete_account)
	holds    map[string]*hold              // op → the gate its requests wait at (Hold)
	nextSlot int

	vouches     map[string]map[string]time.Time // phone → hub → when its pending vouch expires
	vouchNonces map[string]string               // unused VOUCH nonce → the phone it was issued to
	nextNonce   int
	now         func() time.Time

	peers    map[string]*peerZone           // peer zone → its membership
	invites  int                            // invite tokens minted
	answers  map[string][]*relayv1.Response // op → scripted whole answers (AnswerNext)
	tagBatch int                            // delete_by_tag batch size (SetDeleteByTagBatch)
	cutTag   int                            // delete_by_tag calls to cut after one batch

	conns      map[string]*conn   // device → its current WebSocket
	all        []*conn            // every WebSocket accepted (closed at cleanup)
	pending    map[string][]frame // device → controls for its next WebSocket
	lastDevice string             // the device that subscribed last (Push)
	ready      chan struct{}      // closed at the first subscribe
	wsDown     bool               // SetWebSocketDown: WebSockets cut and refused
	oldEvents  bool               // DisableRecordsInline: a relay before records_inline
}

type zone struct {
	seq  uint64
	recs map[string]*relayv1.Record
}

type pairing struct{ phone, mac string }

// Start runs a fake relay until the test ends.
func Start(t testing.TB) *Server {
	t.Helper()
	return start(t, false)
}

// StartInMemory is Start served over in-memory pipes: every client must use
// HTTPClient. Created inside a synctest bubble, the relay runs on the
// bubble's clock with everything else in it.
func StartInMemory(t testing.TB) *Server {
	t.Helper()
	return start(t, true)
}

func start(t testing.TB, inMemory bool) *Server {
	t.Helper()
	s := &Server{
		fail: map[string][]*relayv1.Error{}, hubReaders: map[string][]string{}, pushTokens: map[string]string{}, failSave: map[string]relayv1.ErrorCode{}, zones: map[string]*zone{},
		blobs: map[string][]byte{}, attZone: map[string]string{},
		pageLimit: 500, ready: make(chan struct{}), opSeen: make(chan struct{}),
		kinds: map[string]relayv1.DeviceKind{}, pairings: map[string]pairing{},
		slots: map[string][]string{}, paying: map[string]bool{}, pushFail: map[string]pushFailure{}, expired: map[string]time.Time{}, deleted: map[string]bool{}, holds: map[string]*hold{}, conns: map[string]*conn{}, pending: map[string][]frame{},
		vouches: map[string]map[string]time.Time{}, vouchNonces: map[string]string{}, now: time.Now, dropAfter: map[string]int{}, mute: map[string]int{},
		peers: map[string]*peerZone{}, answers: map[string][]*relayv1.Response{},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/op", s.serveOp)
	mux.HandleFunc("/v1/ws", s.serveWS)
	mux.HandleFunc("/blob/", s.serveBlob)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.hits.Add(1)
		mux.ServeHTTP(w, r)
	})
	if inMemory {
		s.pipes = newPipeListener()
		tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return s.pipes.dial(ctx) }}
		s.pipeClient = &http.Client{Transport: tr}
		//nolint:gosec // G112: a test relay over in-memory pipes, as httptest.NewServer's (no header timeout)
		s.srv = &httptest.Server{Listener: s.pipes, Config: &http.Server{Handler: handler}}
		s.srv.Start()
		t.Cleanup(tr.CloseIdleConnections)
	} else {
		s.srv = httptest.NewServer(handler)
	}
	s.URL = s.srv.URL
	t.Cleanup(func() {
		s.mu.Lock()
		conns := slices.Clone(s.all)
		s.mu.Unlock()
		for _, c := range conns {
			_ = c.ws.CloseNow()
		}
		s.srv.Close()
	})
	return s
}

// ---- test controls and reads ----

// Hits is the number of HTTP requests served (the WebSocket and blobs
// included).
func (s *Server) Hits() int64 { return s.hits.Load() }

// FailNext makes the next call of op answer code.
func (s *Server) FailNext(op string, code relayv1.ErrorCode) {
	s.FailNextWith(op, errResp(code).GetError())
}

// FailNextWith makes the next call of op answer e as it is (its message and
// retry_after_s included).
func (s *Server) FailNextWith(op string, e *relayv1.Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fail[op] = append(s.fail[op], proto.Clone(e).(*relayv1.Error))
}

// AnswerNext makes the next call of op answer resp as it is (any result, a
// malformed one included), before FailNext's errors and every check; the
// relay clock is stamped on it. A socket subscribe never reads it, so op
// "subscribe" panics.
func (s *Server) AnswerNext(op string, resp *relayv1.Response) {
	if op == "subscribe" {
		panic("relaytest: AnswerNext(\"subscribe\"): a socket subscribe never reads scripted answers")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answers[op] = append(s.answers[op], proto.Clone(resp).(*relayv1.Response))
}

// Alert is one send_alert the fake accepted.
type Alert struct {
	Hub, Phone string
	Envelope   []byte
}

// Alerts is every accepted send_alert, in order.
func (s *Server) Alerts() []Alert {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Alert, len(s.alerts))
	for i, a := range s.alerts {
		out[i] = Alert{Hub: a.Hub, Phone: a.Phone, Envelope: slices.Clone(a.Envelope)}
	}
	return out
}

// SetPushOff makes send_alert answer UNSPECIFIED "not implemented", as a
// relay with no APNs key does (the local stand).
func (s *Server) SetPushOff(off bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pushOff = off
}

// FailNextSaveIn makes the next save with an item in zone answer code. With
// HUB_NOT_VOUCHED the caller also leaves every slot at that moment, with no
// control, so the account state agrees with the answer.
func (s *Server) FailNextSaveIn(zone string, code relayv1.ErrorCode) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failSave[zone] = code
}

// failSaveInLocked takes a FailNextSaveIn code for caller's req; s.mu is
// held.
func (s *Server) failSaveInLocked(caller string, req *relayv1.Request) (relayv1.ErrorCode, bool) {
	for _, it := range req.GetSave().GetItems() {
		code, found := s.failSave[it.GetRecord().GetZone()]
		if !found {
			continue
		}
		delete(s.failSave, it.GetRecord().GetZone())
		if code == relayv1.ErrorCode_ERROR_CODE_HUB_NOT_VOUCHED {
			for phone, macs := range s.slots {
				s.slots[phone] = slices.DeleteFunc(macs, func(m string) bool { return m == caller })
			}
		}
		return code, true
	}
	return 0, false
}

// Ops is every op seen, in order; WebSocket requests are "ws:<op>".
func (s *Server) Ops() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.ops)
}

// Requests is every request of op, over HTTPS or the WebSocket, in order.
func (s *Server) Requests(op string) []*relayv1.Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requestsLocked(op)
}

// WaitRequests waits until op was requested at least n times (over HTTPS or
// the WebSocket) and returns those requests (no deadline: go test -timeout bounds a hang).
func (s *Server) WaitRequests(op string, n int) []*relayv1.Request {
	for {
		s.mu.Lock()
		got, seen := s.requestsLocked(op), s.opSeen
		s.mu.Unlock()
		if len(got) >= n {
			return got
		}
		<-seen
	}
}

func (s *Server) requestsLocked(op string) []*relayv1.Request {
	var out []*relayv1.Request
	for _, r := range s.reqs {
		if OpName(r) == op {
			out = append(out, r)
		}
	}
	return out
}

// Frames is every message the relay received, as bytes: op request bodies,
// WebSocket frames and uploaded blobs. A test looks for a plaintext marker
// in them (canary capture).
func (s *Server) Frames() [][]byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([][]byte, len(s.frames))
	for i, f := range s.frames {
		out[i] = slices.Clone(f)
	}
	return out
}

// Subscribed is every zone subscribed over any WebSocket, in order.
func (s *Server) Subscribed() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.subscribed)
}

// Readers is every set_hub_readers set, in order.
func (s *Server) Readers() [][]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([][]string, len(s.readers))
	for i, r := range s.readers {
		out[i] = slices.Clone(r)
	}
	return out
}

// Uploads is every create_upload, in order.
func (s *Server) Uploads() []*relayv1.CreateUpload {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.uploads)
}

// Blob is an uploaded blob's bytes.
func (s *Server) Blob(id string) ([]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.blobs[id]
	return slices.Clone(b), ok
}

// BlobHeaders is the headers of every blob upload, in order.
func (s *Server) BlobHeaders() []http.Header {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.blobHeaders)
}

// SetAccountState makes every get_account_state answer st as it is,
// whoever asks (nil = back to the modelled slots and paying flags).
func (s *Server) SetAccountState(st *relayv1.AccountState) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.account = st
}

// EnforceMailboxRead makes a mailbox read follow the Worker's rule for a Mac
// (worker/src/do/zone/acl.ts): a hub whose phone's account no longer holds it
// in a slot gets FORBIDDEN. Off by default, as every other test reads freely.
// The Worker itself is what proves this: see relay-interop-kit-hub.
func (s *Server) EnforceMailboxRead() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.enforceMailboxRead = true
}

// DisableRecordsInline makes this a relay before records_inline (relay PR
// #10): HelloOk lists no capability and a ZoneChanged carries only the old
// single record, for a call that wrote exactly one record of at most 64 KiB
// to the zone. Call it before the first WebSocket.
func (s *Server) DisableRecordsInline() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.oldEvents = true
}

// SetPageLimit caps the records of one changes page.
func (s *Server) SetPageLimit(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pageLimit = n
}

// SetHideLength makes blob downloads stream with no Content-Length.
func (s *Server) SetHideLength(hide bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hideLength = hide
}

// SetDownloadBase points get_download URLs at base ("" = this server).
func (s *Server) SetDownloadBase(base string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.downloadBase = base
}

// OverrideNextSave answers res to the next save instead of saving.
func (s *Server) OverrideNextSave(res *relayv1.SaveResult) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.saveOverride = res
}

// Put writes a record as a phone would, with no op and no event.
func (s *Server) Put(zoneName, name string, env []byte) uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	z := s.zone(zoneName)
	z.seq++
	z.recs[name] = &relayv1.Record{Zone: zoneName, Name: name, Envelope: env, RecordSeq: z.seq, ClientModifiedAtMs: 1}
	return z.seq
}

// Push queues a server event on the current WebSocket of the device that
// subscribed last, waiting for a first subscribe (no deadline: go test
// -timeout bounds a hang). A control pushed while that device has no socket
// waits for its next one.
func (s *Server) Push(t testing.TB, ev *relayv1.Event) {
	t.Helper()
	<-s.ready
	f := frame{b: eventFrame(ev), control: ev.GetControl() != nil}
	s.mu.Lock()
	defer s.mu.Unlock()
	if c := s.conns[s.lastDevice]; c != nil && !c.closed {
		c.enqueueLocked(f)
		return
	}
	s.parkLocked(s.lastDevice, []frame{f})
}

// DropSockets closes every live WebSocket at once (the connection lost from
// the clients' side): each client connects again and resubscribes.
func (s *Server) DropSockets() {
	s.mu.Lock()
	var live []*conn
	for _, c := range s.conns {
		if !c.closed {
			live = append(live, c)
		}
	}
	s.mu.Unlock()
	for _, c := range live {
		_ = c.ws.CloseNow()
	}
}

// SetPaying sets whether phone's account pays (a phone pays until told
// otherwise). Turning it off sends Control{ENTITLEMENT_EXPIRED, detail: the
// phone's device id} to every hub the phone holds in a slot.
func (s *Server) SetPaying(phone string, paying bool) {
	s.mu.Lock()
	s.setPayingLocked(phone, paying)
	s.mu.Unlock()
}

func (s *Server) setPayingLocked(phone string, paying bool) {
	was := s.pays(phone)
	s.paying[phone] = paying
	if paying {
		delete(s.expired, phone)
	} else if was {
		s.expired[phone] = s.now()
	}
	if was && !paying {
		for _, mac := range s.slots[phone] {
			s.controlLocked(mac, relayv1.ControlKind_CONTROL_KIND_ENTITLEMENT_EXPIRED, phone)
		}
	}
}

// hold is the gate Hold puts in front of an op.
type hold struct {
	open   chan struct{}
	parked chan struct{} // closed when the first request parks
	once   sync.Once
}

// Hold makes every request of op (over HTTPS or the WebSocket) wait before
// it is served, until the returned release runs; Parked says when the first
// one waits. A test that has to do something between a hub's request and its
// answer uses it. No clock moves meanwhile: a waiting request is parked on
// a channel. One Hold of an op at a time: a second panics.
func (s *Server) Hold(op string) (release func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.holds[op] != nil {
		panic("relaytest: Hold(" + op + ") while a Hold of it is active; release the first")
	}
	h := &hold{open: make(chan struct{}), parked: make(chan struct{})}
	s.holds[op] = h
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.holds[op] == h {
			delete(s.holds, op)
			close(h.open)
		}
	}
}

// Parked is closed once a request of op waits at the active Hold's gate. It
// needs no clock, so a test waits on it with a select that also has a
// deadline. No Hold of op active: nil (blocks forever).
func (s *Server) Parked(op string) <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if h := s.holds[op]; h != nil {
		return h.parked
	}
	return nil
}

// waitHold parks the caller at op's gate while one stands; s.mu is not held.
func (s *Server) waitHold(op string) {
	s.mu.Lock()
	h := s.holds[op]
	s.mu.Unlock()
	if h == nil {
		return
	}
	h.once.Do(func() { close(h.parked) })
	<-h.open
}

// AccountStateOf is the account state the relay answers device now.
func (s *Server) AccountStateOf(device string) *relayv1.AccountState {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.accountState(device)
}

// EndReadWindow ends the 7 days after phone's account was deleted (erase
// step 6): its slots go and each hub that held it gets Control{SLOT_REMOVED,
// detail: phone}, as RemoveSlot sends it. A hub left in no slot is unvouched.
func (s *Server) EndReadWindow(phone string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, mac := range s.slots[phone] {
		s.controlLocked(mac, relayv1.ControlKind_CONTROL_KIND_SLOT_REMOVED, phone)
	}
	delete(s.slots, phone)
}

// pushFailure is a phone's APNs refusal as the account state carries it.
type pushFailure struct {
	reason string
	atMs   int64
}

// SetPushFailure sets the APNs refusal the account state lists for phone
// ("" clears it); no control goes out (NotifyPushHealth sends it).
func (s *Server) SetPushFailure(phone, reason string, atMs int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pushFail[phone] = pushFailure{reason: reason, atMs: atMs}
}

// NotifyPushHealth sends Control{PUSH_HEALTH_CHANGED} to every hub the phone
// holds in a slot.
func (s *Server) NotifyPushHealth(phone string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, mac := range s.slots[phone] {
		s.controlLocked(mac, relayv1.ControlKind_CONTROL_KIND_PUSH_HEALTH_CHANGED, phone)
	}
}

// DropAfterNext makes the next WebSocket request of op run as usual and then
// cuts its socket before the answer goes out: the client cannot know whether
// the op ran (it did).
func (s *Server) DropAfterNext(op string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dropAfter[op]++
}

// MuteNext makes the next WebSocket request of op run as usual and never get
// an answer; the socket stays open (a relay that hangs on one request).
func (s *Server) MuteNext(op string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mute[op]++
}

// SetWebSocketDown cuts every open WebSocket and refuses new ones (503)
// while down; ops over HTTPS go on. Up again, clients reconnect.
func (s *Server) SetWebSocketDown(down bool) {
	s.mu.Lock()
	s.wsDown = down
	var open []*conn
	if down {
		open = slices.Clone(s.all)
	}
	s.mu.Unlock()
	for _, c := range open {
		_ = c.ws.CloseNow()
	}
}

// SetNow replaces the relay's clock (pending vouch expiry).
func (s *Server) SetNow(now func() time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.now = now
}

// RemoveSlot takes hub out of phone's slots (remove_slot, a subscription
// moving away) and sends the hub Control{SLOT_REMOVED, detail: phone}. A hub
// left in no slot is unvouched again; its registration stays.
func (s *Server) RemoveSlot(phone, hub string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := slices.Index(s.slots[phone], hub); i >= 0 {
		s.slots[phone] = slices.Delete(s.slots[phone], i, i+1)
		s.controlLocked(hub, relayv1.ControlKind_CONTROL_KIND_SLOT_REMOVED, phone)
	}
}

// ---- ops ----

// OpName is the name of req's op field ("save", "open_pairing", …).
func OpName(req *relayv1.Request) string {
	m := req.ProtoReflect()
	fd := m.WhichOneof(m.Descriptor().Oneofs().ByName("op"))
	if fd == nil {
		return ""
	}
	return string(fd.Name())
}

func (s *Server) zone(name string) *zone {
	z := s.zones[name]
	if z == nil {
		z = &zone{recs: map[string]*relayv1.Record{}}
		s.zones[name] = z
	}
	return z
}

func (s *Server) pays(phone string) bool {
	p, ok := s.paying[phone]
	return !ok || p
}

func ok() *relayv1.Response {
	return &relayv1.Response{Result: &relayv1.Response_Ok{Ok: &relayv1.Ok{}}}
}

func errResp(code relayv1.ErrorCode) *relayv1.Response { return errMsg(code, "fake") }

func errMsg(code relayv1.ErrorCode, msg string) *relayv1.Response {
	return &relayv1.Response{Result: &relayv1.Response_Error{Error: &relayv1.Error{Code: code, Message: msg}}}
}

// tokenPrefix makes a session token name its device.
const tokenPrefix = "tok-"

func deviceOfToken(tok string) string { return strings.TrimPrefix(tok, tokenPrefix) }

func (s *Server) serveOp(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	var req relayv1.Request
	if err := proto.Unmarshal(body, &req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	caller := ""
	if tok, found := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); found {
		caller = deviceOfToken(tok)
	}
	s.waitHold(OpName(&req))
	s.mu.Lock()
	s.noteRequestLocked(OpName(&req), &req, body)
	resp := s.answerLocked(caller, &req, len(body))
	s.mu.Unlock()
	b, _ := proto.Marshal(resp)
	w.Header().Set("Content-Type", "application/x-protobuf")
	_, _ = w.Write(b) //nolint:gosec // G705: a protobuf answer (application/x-protobuf), not HTML
}

// noteRequestLocked records one request (logged as logged, its body or
// frame as raw); s.mu is held.
func (s *Server) noteRequestLocked(logged string, req *relayv1.Request, raw []byte) {
	s.ops = append(s.ops, logged)
	r := proto.Clone(req).(*relayv1.Request)
	r.Id = 0 // a WebSocket request's id is the connection's, not the op's
	s.reqs = append(s.reqs, r)
	s.frames = append(s.frames, raw)
	close(s.opSeen)
	s.opSeen = make(chan struct{})
}

// answerLocked answers one op of caller, size bytes on the wire, over HTTPS
// or the WebSocket alike: a scripted failure first, then the size limits,
// then handle; s.mu is held.
func (s *Server) answerLocked(caller string, req *relayv1.Request, size int) *relayv1.Response {
	op := OpName(req)
	if q := s.answers[op]; len(q) > 0 {
		s.answers[op] = q[1:]
		return s.stampLocked(q[0])
	}
	if q := s.fail[op]; len(q) > 0 {
		s.fail[op] = q[1:]
		return s.stampLocked(&relayv1.Response{Result: &relayv1.Response_Error{Error: q[0]}})
	}
	if code, found := s.failSaveInLocked(caller, req); found {
		return s.stampLocked(errResp(code))
	}
	if size > MaxBodyBytes || recordTooLarge(req) {
		return s.stampLocked(errResp(relayv1.ErrorCode_ERROR_CODE_RECORD_TOO_LARGE))
	}
	return s.stampLocked(s.handle(caller, req))
}

// stampLocked sets the relay's clock on resp; s.mu is held.
func (s *Server) stampLocked(resp *relayv1.Response) *relayv1.Response {
	resp.RelayNowMs = s.now().UnixMilli()
	return resp
}

// handle answers one op of caller (a device id, "" before login) and queues
// the events it causes; s.mu is held.
func (s *Server) handle(caller string, req *relayv1.Request) *relayv1.Response {
	if s.isHub(caller) && !s.vouched(caller) && !unvouchedAllowed(req) {
		return errResp(relayv1.ErrorCode_ERROR_CODE_HUB_NOT_VOUCHED)
	}
	if s.answersAccountDeleted(caller, req) {
		return errResp(relayv1.ErrorCode_ERROR_CODE_ACCOUNT_DELETED)
	}
	switch op := req.GetOp().(type) {
	case *relayv1.Request_DeleteAccount:
		return s.deleteAccount(caller)
	case *relayv1.Request_Challenge:
		nonce := []byte("nonce")
		if op.Challenge.GetPurpose() == relayv1.ChallengePurpose_CHALLENGE_PURPOSE_VOUCH {
			s.nextNonce++
			nonce = []byte("vouch-" + strconv.Itoa(s.nextNonce))
			s.vouchNonces[string(nonce)] = op.Challenge.GetDeviceId()
		}
		return &relayv1.Response{Result: &relayv1.Response_Challenge{Challenge: &relayv1.Challenge{Nonce: nonce}}}
	case *relayv1.Request_VouchHub:
		return s.vouchHub(caller, op.VouchHub)
	case *relayv1.Request_Login:
		return &relayv1.Response{Result: &relayv1.Response_Session{Session: &relayv1.Session{
			Token: tokenPrefix + op.Login.GetDeviceId()}}}
	case *relayv1.Request_Register:
		id := client.DeviceID(op.Register.GetAuthPub())
		s.kinds[id] = op.Register.GetDeviceKind()
		reg := &relayv1.DeviceRegistered{DeviceId: id}
		if op.Register.GetDeviceKind() == relayv1.DeviceKind_DEVICE_KIND_PHONE {
			reg.AccountId = "acct-" + id
		}
		return &relayv1.Response{Result: &relayv1.Response_Registered{Registered: reg}}
	case *relayv1.Request_Save:
		if o := s.saveOverride; o != nil {
			s.saveOverride = nil
			return &relayv1.Response{Result: &relayv1.Response_Save{Save: o}}
		}
		for _, it := range op.Save.GetItems() {
			if e := s.peerWriteErr(caller, it.GetRecord().GetZone()); e != nil {
				return e
			}
		}
		// A peer or pairing zone never holds a committed attachment, so a
		// record naming one fails the whole save, nothing written, as the
		// relay's attachment_not_found rolls the call back.
		for _, it := range op.Save.GetItems() {
			if z := it.GetRecord().GetZone(); it.GetRecord().GetAttachmentId() != "" && (isPeer(z) || strings.HasPrefix(z, "pair/")) {
				return errResp(relayv1.ErrorCode_ERROR_CODE_NOT_FOUND)
			}
		}
		return s.save(caller, op.Save)
	case *relayv1.Request_Delete:
		if e := s.peerWriteErr(caller, op.Delete.GetZone()); e != nil {
			return e
		}
		return s.del(caller, op.Delete)
	case *relayv1.Request_Changes:
		if s.enforceMailboxRead && !s.mailboxReadable(caller, op.Changes.GetZone()) {
			return errResp(relayv1.ErrorCode_ERROR_CODE_FORBIDDEN)
		}
		if !s.peerReadable(caller, op.Changes.GetZone()) {
			return errResp(relayv1.ErrorCode_ERROR_CODE_FORBIDDEN)
		}
		return s.changes(op.Changes)
	case *relayv1.Request_SetHubReaders:
		s.readers = append(s.readers, slices.Clone(op.SetHubReaders.GetPhoneDeviceIds()))
		s.hubReaders[caller] = slices.Clone(op.SetHubReaders.GetPhoneDeviceIds())
		return ok()
	case *relayv1.Request_RegisterPush:
		return s.registerPush(caller, op.RegisterPush)
	case *relayv1.Request_SendAlert:
		return s.sendAlert(caller, op.SendAlert)
	case *relayv1.Request_GetAccountState:
		return &relayv1.Response{Result: &relayv1.Response_AccountState{AccountState: s.accountState(caller)}}
	case *relayv1.Request_OpenPairing:
		return s.openPairing(caller, op.OpenPairing.GetMacDeviceId())
	case *relayv1.Request_PromotePairing:
		p, found := s.pairings[op.PromotePairing.GetSlotId()]
		if !found || p.phone != caller {
			return errResp(relayv1.ErrorCode_ERROR_CODE_PAIRING_EXPIRED)
		}
		if code := s.addSlot(caller, p.mac); code != relayv1.ErrorCode_ERROR_CODE_UNSPECIFIED {
			return errResp(code)
		}
		delete(s.pairings, op.PromotePairing.GetSlotId())
		return ok()
	case *relayv1.Request_AddSlot:
		if caller == "" || op.AddSlot.GetMacDeviceId() == "" {
			return errResp(relayv1.ErrorCode_ERROR_CODE_FORBIDDEN)
		}
		if code := s.addSlot(caller, op.AddSlot.GetMacDeviceId()); code != relayv1.ErrorCode_ERROR_CODE_UNSPECIFIED {
			return errResp(code)
		}
		return ok()
	case *relayv1.Request_CreateUpload:
		// The write check first (membership, then standing), then the ban:
		// a peer zone carries only small records, never attachments.
		if e := s.peerWriteErr(caller, op.CreateUpload.GetZone()); e != nil {
			return e
		}
		if z := op.CreateUpload.GetZone(); isPeer(z) || strings.HasPrefix(z, "pair/") {
			return errResp(relayv1.ErrorCode_ERROR_CODE_FORBIDDEN)
		}
		id := "att-" + strconv.Itoa(len(s.uploads)+1)
		s.uploads = append(s.uploads, op.CreateUpload)
		s.attZone[id] = op.CreateUpload.GetZone()
		return &relayv1.Response{Result: &relayv1.Response_Upload{Upload: &relayv1.Upload{
			AttachmentId: id, Url: s.URL + "/blob/" + id + "?X-Sig=opaque%2Fsig",
			Headers: map[string]string{"X-Test-Upload": "yes"},
		}}}
	case *relayv1.Request_GetDownload:
		id := op.GetDownload.GetAttachmentId()
		if s.attZone[id] != op.GetDownload.GetZone() || !s.peerReadable(caller, op.GetDownload.GetZone()) {
			return errResp(relayv1.ErrorCode_ERROR_CODE_FORBIDDEN)
		}
		base := s.downloadBase
		if base == "" {
			base = s.URL
		}
		return &relayv1.Response{Result: &relayv1.Response_Download{Download: &relayv1.Download{Url: base + "/blob/" + id + "?X-Sig=get"}}}
	case *relayv1.Request_CreatePeerZone, *relayv1.Request_InvitePeerHost, *relayv1.Request_JoinPeerZone,
		*relayv1.Request_RemovePeerHost, *relayv1.Request_DemotePeerHost, *relayv1.Request_AddPeerReader,
		*relayv1.Request_RemovePeerReader, *relayv1.Request_DeletePeerZone, *relayv1.Request_DeleteByTag:
		return s.peerOp(caller, req)
	default:
		return errResp(relayv1.ErrorCode_ERROR_CODE_UNSPECIFIED)
	}
}

// answersAccountDeleted: req comes from a deleted phone (any op, a repeat of
// delete_account included), or is the login challenge or the register of one.
func (s *Server) answersAccountDeleted(caller string, req *relayv1.Request) bool {
	switch op := req.GetOp().(type) {
	case *relayv1.Request_Challenge:
		if op.Challenge.GetPurpose() == relayv1.ChallengePurpose_CHALLENGE_PURPOSE_LOGIN && s.deleted[op.Challenge.GetDeviceId()] {
			return true
		}
	case *relayv1.Request_Register:
		if s.deleted[client.DeviceID(op.Register.GetAuthPub())] {
			return true
		}
	}
	return s.deleted[caller]
}

// deleteAccount is a phone's delete_account: its account stops paying (every
// hub holding it gets ENTITLEMENT_EXPIRED, as at a subscription end), its
// slots stay until EndReadWindow, and every later op of it answers
// ACCOUNT_DELETED, a repeat of it too (answersAccountDeleted). A Mac or a hub
// gets FORBIDDEN and nothing changes.
func (s *Server) deleteAccount(caller string) *relayv1.Response {
	if s.kinds[caller] != relayv1.DeviceKind_DEVICE_KIND_PHONE {
		return errResp(relayv1.ErrorCode_ERROR_CODE_FORBIDDEN)
	}
	s.deleted[caller] = true
	s.setPayingLocked(caller, false)
	return ok()
}

// accountState is a phone's (its hubs and entitlement) or a hub's (the
// phones holding it, sorted, with their paying flag) account state.
func (s *Server) accountState(caller string) *relayv1.AccountState {
	if s.account != nil {
		return proto.Clone(s.account).(*relayv1.AccountState)
	}
	if s.kinds[caller] == relayv1.DeviceKind_DEVICE_KIND_PHONE {
		state := relayv1.EntitlementKind_ENTITLEMENT_KIND_ACTIVE
		if !s.pays(caller) {
			state = relayv1.EntitlementKind_ENTITLEMENT_KIND_EXPIRED
		}
		return &relayv1.AccountState{
			Entitlement:  &relayv1.EntitlementState{State: state},
			MacDeviceIds: slices.Clone(s.slots[caller]),
		}
	}
	st := &relayv1.AccountState{}
	phones := make([]string, 0, len(s.slots))
	for phone := range s.slots {
		phones = append(phones, phone)
	}
	sort.Strings(phones)
	for _, phone := range phones {
		if slices.Contains(s.slots[phone], caller) {
			st.Phones = append(st.Phones, &relayv1.SlotHolder{PhoneDeviceId: phone, Paying: s.pays(phone), PushFailure: s.pushFail[phone].reason, PushFailureAt: s.pushFail[phone].atMs})
		}
	}
	return st
}

// registerPush is a phone's register_push (ops.ts registerPush).
func (s *Server) registerPush(caller string, r *relayv1.RegisterPushToken) *relayv1.Response {
	if s.kinds[caller] != relayv1.DeviceKind_DEVICE_KIND_PHONE {
		return errResp(relayv1.ErrorCode_ERROR_CODE_FORBIDDEN)
	}
	tok := r.GetToken()
	env := r.GetEnv()
	if _, err := hex.DecodeString(tok); err != nil || tok == "" || len(tok) > maxPushTokenChars ||
		(env != relayv1.PushEnv_PUSH_ENV_SANDBOX && env != relayv1.PushEnv_PUSH_ENV_PRODUCTION) {
		return errMsg(relayv1.ErrorCode_ERROR_CODE_UNSPECIFIED, "invalid request")
	}
	s.pushTokens[caller] = tok
	return ok()
}

// sendAlert is a hub's send_alert, checked in the relay's order (ops.ts
// requireKind, push.ts alertSender, the phone's enqueueAlert); the vouch
// gate ran before it in handle.
func (s *Server) sendAlert(caller string, a *relayv1.SendAlert) *relayv1.Response {
	phone := a.GetPhoneDeviceId()
	switch {
	case !s.isHub(caller):
		return errResp(relayv1.ErrorCode_ERROR_CODE_FORBIDDEN)
	case s.pushOff:
		return errMsg(relayv1.ErrorCode_ERROR_CODE_UNSPECIFIED, "not implemented")
	}
	held, paying := s.holder(phone, caller)
	switch {
	case !held:
		return errResp(relayv1.ErrorCode_ERROR_CODE_FORBIDDEN)
	case !paying:
		return errResp(relayv1.ErrorCode_ERROR_CODE_ENTITLEMENT_INACTIVE)
	case !slices.Contains(s.hubReaders[caller], phone):
		return errResp(relayv1.ErrorCode_ERROR_CODE_FORBIDDEN)
	case alertBodyOverhead+base64.StdEncoding.EncodedLen(len(a.GetEnvelope())) > maxPushPayload:
		return errMsg(relayv1.ErrorCode_ERROR_CODE_RECORD_TOO_LARGE, "record too large")
	case s.kinds[phone] != relayv1.DeviceKind_DEVICE_KIND_PHONE || s.pushTokens[phone] == "":
		return errMsg(relayv1.ErrorCode_ERROR_CODE_NOT_FOUND, "not found")
	}
	s.alerts = append(s.alerts, Alert{Hub: caller, Phone: phone, Envelope: slices.Clone(a.GetEnvelope())})
	return ok()
}

// holder is push.ts:216–217's snapshot check: whether phone holds hub in a
// slot, and whether it pays. With SetAccountState it reads the canned state:
// the phone's SlotHolder (its Paying flag), for hub only when the state's
// MacDeviceIds lists it (an empty list stands for the asking hub alone, as
// get_account_state answers each hub its own holders).
func (s *Server) holder(phone, hub string) (held, paying bool) {
	if st := s.account; st != nil {
		if macs := st.GetMacDeviceIds(); len(macs) > 0 && !slices.Contains(macs, hub) {
			return false, false
		}
		for _, h := range st.GetPhones() {
			if h.GetPhoneDeviceId() == phone {
				return true, h.GetPaying()
			}
		}
		return false, false
	}
	return slices.Contains(s.slots[phone], hub), s.pays(phone)
}

func (s *Server) openPairing(caller, mac string) *relayv1.Response {
	if caller == "" || mac == "" {
		return errResp(relayv1.ErrorCode_ERROR_CODE_FORBIDDEN)
	}
	s.nextSlot++
	slot := "slot" + strconv.Itoa(s.nextSlot)
	s.pairings[slot] = pairing{phone: caller, mac: mac}
	s.controlLocked(mac, relayv1.ControlKind_CONTROL_KIND_PAIRING_OPENED, slot)
	return &relayv1.Response{Result: &relayv1.Response_PairingSlot{PairingSlot: &relayv1.PairingSlot{
		SlotId: slot, ExpiresAtMs: time.Now().Add(pairingTTL).UnixMilli(),
	}}}
}

// addSlot puts mac into phone's slots (add_slot, promote_pairing). A hub
// already there is idempotent and needs no vouch; otherwise the account must
// have room (SLOT_LIMIT, the vouch kept) and a live pending vouch of this
// phone for it, which it consumes (HUB_NOT_VOUCHED). The hub gets SLOT_ADDED
// on its open socket. It returns UNSPECIFIED on success.
func (s *Server) addSlot(phone, mac string) relayv1.ErrorCode {
	if slices.Contains(s.slots[phone], mac) {
		return relayv1.ErrorCode_ERROR_CODE_UNSPECIFIED
	}
	if len(s.slots[phone]) >= maxMacs {
		return relayv1.ErrorCode_ERROR_CODE_SLOT_LIMIT
	}
	if exp, found := s.vouches[phone][mac]; !found || !s.now().Before(exp) {
		return relayv1.ErrorCode_ERROR_CODE_HUB_NOT_VOUCHED
	}
	delete(s.vouches[phone], mac)
	s.slots[phone] = append(s.slots[phone], mac)
	slices.Sort(s.slots[phone])
	s.liveControlLocked(mac, relayv1.ControlKind_CONTROL_KIND_SLOT_ADDED, phone)
	return relayv1.ErrorCode_ERROR_CODE_UNSPECIFIED
}

// vouchHub is a phone's vouch_hub, checked in the relay's order.
func (s *Server) vouchHub(caller string, v *relayv1.VouchHub) *relayv1.Response {
	if s.kinds[caller] != relayv1.DeviceKind_DEVICE_KIND_PHONE {
		return errResp(relayv1.ErrorCode_ERROR_CODE_FORBIDDEN)
	}
	if !s.pays(caller) {
		return errResp(relayv1.ErrorCode_ERROR_CODE_ENTITLEMENT_INACTIVE)
	}
	issued, found := s.vouchNonces[string(v.GetNonce())]
	delete(s.vouchNonces, string(v.GetNonce())) // spent, whatever follows
	if !found || issued != caller {
		return errResp(relayv1.ErrorCode_ERROR_CODE_ATTESTATION_FAILED)
	}
	hub := v.GetHubDeviceId()
	if len(v.GetAuthPub()) == 0 || client.DeviceID(v.GetAuthPub()) != hub || !s.isHub(hub) {
		return errResp(relayv1.ErrorCode_ERROR_CODE_NOT_FOUND)
	}
	if !slices.Contains(s.slots[caller], hub) && len(s.slots[caller]) >= maxMacs {
		return errResp(relayv1.ErrorCode_ERROR_CODE_SLOT_LIMIT)
	}
	if s.vouches[caller] == nil {
		s.vouches[caller] = map[string]time.Time{}
	}
	s.vouches[caller][hub] = s.now().Add(VouchTTL)
	return ok()
}

// isHub: device registered as a hub (either hub kind).
func (s *Server) isHub(device string) bool {
	k := s.kinds[device]
	return k == relayv1.DeviceKind_DEVICE_KIND_HUB || k == relayv1.DeviceKind_DEVICE_KIND_MAC
}

// vouched: the hub is in some phone's slot (or, with SetAccountState, the
// answered state lists a phone).
func (s *Server) vouched(hub string) bool {
	if s.account != nil {
		return len(s.account.GetPhones()) > 0
	}
	for _, macs := range s.slots {
		if slices.Contains(macs, hub) {
			return true
		}
	}
	return false
}

// subscribeLocked adds every zone to c or none, as the relay's subscribe:
// each peer zone must pass its read check (a member), or the whole call
// answers FORBIDDEN; s.mu is held.
func (s *Server) subscribeLocked(c *conn, zones []string) *relayv1.Response {
	for _, z := range zones {
		if kind, _, err := relayv1.ParseZone(z); isPeer(z) && (err != nil || kind != relayv1.ZonePeer || !s.peerReadable(c.device, z)) {
			return errResp(relayv1.ErrorCode_ERROR_CODE_FORBIDDEN)
		}
	}
	s.subscribed = append(s.subscribed, zones...)
	for _, z := range zones {
		c.zones[z] = true
	}
	s.lastDevice = c.device
	return ok()
}

// unvouchedAllowed is what an unvouched hub may run (the relay's list): its
// sign-in, its account state, subscribe, close_pairing, vouch_hub (which
// answers a hub FORBIDDEN) and zone ops on pair/ zones only.
func unvouchedAllowed(req *relayv1.Request) bool {
	pair := func(zone string) bool { return strings.HasPrefix(zone, "pair/") }
	switch op := req.GetOp().(type) {
	case *relayv1.Request_Challenge, *relayv1.Request_Register, *relayv1.Request_Login,
		*relayv1.Request_GetAccountState, *relayv1.Request_Subscribe, *relayv1.Request_ClosePairing,
		*relayv1.Request_VouchHub, *relayv1.Request_DeletePeerZone, *relayv1.Request_DeleteAccount:
		// delete_peer_zone: the creator frees its peer zone even after its
		// slot went away. delete_account: the worker refuses a hub FORBIDDEN, not
		// HUB_NOT_VOUCHED.
		return true
	case *relayv1.Request_Save:
		if len(op.Save.GetItems()) == 0 {
			return false
		}
		for _, it := range op.Save.GetItems() {
			if !pair(it.GetRecord().GetZone()) {
				return false
			}
		}
		return true
	case *relayv1.Request_Delete:
		return pair(op.Delete.GetZone())
	case *relayv1.Request_Changes:
		return pair(op.Changes.GetZone())
	default:
		return false
	}
}

// recordTooLarge reports a save with an envelope over MaxRecordBytes.
func recordTooLarge(req *relayv1.Request) bool {
	for _, it := range req.GetSave().GetItems() {
		if len(it.GetRecord().GetEnvelope()) > MaxRecordBytes {
			return true
		}
	}
	return false
}

func live(r *relayv1.Record) bool { return r != nil && !r.GetDeleted() }

func (s *Server) save(caller string, sv *relayv1.Save) *relayv1.Response {
	res := &relayv1.SaveResult{}
	ch := changed{}
	defer ch.announce(s, caller)
	for i, it := range sv.GetItems() {
		rec := it.GetRecord()
		z := s.zone(rec.GetZone())
		cur := z.recs[rec.GetName()]
		conflict := false
		switch e := it.GetExpect().(type) {
		case *relayv1.SaveItem_MustNotExist:
			conflict = live(cur)
		case *relayv1.SaveItem_ExpectedSeq:
			conflict = !live(cur) || cur.GetRecordSeq() != e.ExpectedSeq
		}
		if conflict {
			c := &relayv1.SaveConflict{Index: uint32(i)}
			if live(cur) {
				c.Current = proto.Clone(cur).(*relayv1.Record)
			}
			res.Conflicts = append(res.Conflicts, c)
			continue
		}
		z.seq++
		stored := proto.Clone(rec).(*relayv1.Record)
		stored.RecordSeq = z.seq
		stored.ServerSavedAtMs = s.now().UnixMilli()
		z.recs[rec.GetName()] = stored
		meta := proto.Clone(stored).(*relayv1.Record)
		meta.Envelope = nil
		res.Saved = append(res.Saved, meta)
		ch.add(rec.GetZone(), z.seq, stored)
	}
	return &relayv1.Response{Result: &relayv1.Response_Save{Save: res}}
}

func (s *Server) del(caller string, d *relayv1.Delete) *relayv1.Response {
	res := &relayv1.DeleteResult{}
	z := s.zone(d.GetZone())
	ch := changed{}
	defer ch.announce(s, caller)
	for i, it := range d.GetItems() {
		cur := z.recs[it.GetName()]
		if it.ExpectedSeq != nil && (!live(cur) || cur.GetRecordSeq() != it.GetExpectedSeq()) {
			c := &relayv1.DeleteConflict{Index: uint32(i)}
			if live(cur) {
				c.Current = proto.Clone(cur).(*relayv1.Record)
			}
			res.Conflicts = append(res.Conflicts, c)
			continue
		}
		if live(cur) {
			z.seq++
			z.recs[it.GetName()] = &relayv1.Record{Zone: d.GetZone(), Name: it.GetName(), RecordSeq: z.seq, Deleted: true}
			ch.add(d.GetZone(), z.seq, nil)
		}
	}
	return &relayv1.Response{Result: &relayv1.Response_Delete{Delete: res}}
}

// mailboxReadable is the Worker's read rule for the mailbox relay/<hub>/<phone>;
// any other zone, and the phone's own read, stay as they are here.
func (s *Server) mailboxReadable(caller, zone string) bool {
	parts := strings.Split(zone, "/")
	if len(parts) != 3 || parts[0] != "relay" || caller != parts[1] {
		return true
	}
	return slices.Contains(s.slots[parts[2]], parts[1])
}

func (s *Server) changes(c *relayv1.Changes) *relayv1.Response {
	z := s.zone(c.GetZone())
	if c.GetSinceSeq() > z.seq {
		return errResp(relayv1.ErrorCode_ERROR_CODE_TOKEN_EXPIRED)
	}
	var recs []*relayv1.Record
	for _, r := range z.recs {
		if r.GetRecordSeq() > c.GetSinceSeq() {
			recs = append(recs, r)
		}
	}
	sort.Slice(recs, func(i, j int) bool { return recs[i].GetRecordSeq() < recs[j].GetRecordSeq() })
	res := &relayv1.ChangesResult{NewSeq: z.seq}
	if len(recs) > s.pageLimit {
		recs, res.More = recs[:s.pageLimit], true
		res.NewSeq = recs[len(recs)-1].GetRecordSeq()
	}
	for _, r := range recs {
		if r.GetDeleted() {
			res.Deleted = append(res.Deleted, r.GetName())
		} else {
			res.Changed = append(res.Changed, proto.Clone(r).(*relayv1.Record))
		}
	}
	return &relayv1.Response{Result: &relayv1.Response_Changes{Changes: res}}
}

func (s *Server) serveBlob(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/blob/")
	s.mu.Lock()
	defer s.mu.Unlock()
	switch r.Method {
	case http.MethodPut:
		b, _ := io.ReadAll(r.Body)
		s.blobs[id] = b
		s.blobHeaders = append(s.blobHeaders, r.Header.Clone())
		s.frames = append(s.frames, b)
	case http.MethodGet:
		b, found := s.blobs[id]
		if !found {
			http.NotFound(w, r)
			return
		}
		if s.hideLength {
			w.(http.Flusher).Flush() // headers out first: chunked, no Content-Length
		} else {
			w.Header().Set("Content-Length", strconv.Itoa(len(b)))
		}
		_, _ = w.Write(b)
	default:
		http.Error(w, "method", http.StatusMethodNotAllowed)
	}
}

// ---- the WebSocket ----
//
// Every device has at most one current WebSocket (a new one replaces the
// old for events). Server events go through the connection's queue, written
// by one goroutine in the order they were queued under s.mu (op order), so
// a socket sees zone events in seq order whoever wrote. A control is never
// lost: queued while the device has no socket, and put back when a write
// fails or the socket ends before it went out, it goes to the device's next
// socket. A zone event on a dead socket is dropped: a reconnecting client
// resubscribes and pulls every zone anyway.

// frame is one queued server event.
type frame struct {
	b       []byte
	control bool
}

// conn is one open WebSocket, the zones it subscribed and its queue.
type conn struct {
	ws     *websocket.Conn
	device string
	zones  map[string]bool
	queue  []frame       // s.mu
	queued int           // s.mu: event frames ever queued here (tests)
	closed bool          // s.mu: ended; nothing more is queued here
	wake   chan struct{} // cap 1: the queue grew
	done   chan struct{} // closed when the socket ends
}

func eventFrame(ev *relayv1.Event) []byte {
	b, _ := proto.Marshal(&relayv1.Frame{Kind: &relayv1.Frame_Event{Event: ev}})
	return b
}

// enqueueLocked queues frames on c; s.mu is held and c is open.
func (c *conn) enqueueLocked(fs ...frame) {
	c.queue = append(c.queue, fs...)
	c.queued += len(fs)
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// parkLocked hands the controls among fs to device's current socket, or
// holds them for its next one; zone events are dropped. s.mu is held.
func (s *Server) parkLocked(device string, fs []frame) {
	var controls []frame
	for _, f := range fs {
		if f.control {
			controls = append(controls, f)
		}
	}
	if len(controls) == 0 {
		return
	}
	if c := s.conns[device]; c != nil && !c.closed {
		c.enqueueLocked(controls...)
		return
	}
	s.pending[device] = append(s.pending[device], controls...)
}

// controlLocked sends a control to device; s.mu is held.
func (s *Server) controlLocked(device string, kind relayv1.ControlKind, detail string) {
	b := eventFrame(&relayv1.Event{Kind: &relayv1.Event_Control{Control: &relayv1.Control{Kind: kind, Detail: detail}}})
	s.parkLocked(device, []frame{{b: b, control: true}})
}

// liveControlLocked sends a best-effort control: on device's open socket,
// dropped when it has none (the relay's SLOT_ADDED); s.mu is held.
func (s *Server) liveControlLocked(device string, kind relayv1.ControlKind, detail string) {
	if c := s.conns[device]; c != nil && !c.closed {
		b := eventFrame(&relayv1.Event{Kind: &relayv1.Event_Control{Control: &relayv1.Control{Kind: kind, Detail: detail}}})
		c.enqueueLocked(frame{b: b, control: true})
	}
}

// zoneChangedLocked tells every device's current socket subscribed to
// zoneName that it changed up to seq, the writer's too, as the relay does;
// records go with it, and rec (nil = none) as the old single record; s.mu is
// held.
func (s *Server) zoneChangedLocked(_, zoneName string, seq uint64, rec *relayv1.Record, records []*relayv1.Record) {
	for _, c := range s.conns {
		if !c.closed && c.zones[zoneName] && s.peerReadable(c.device, zoneName) {
			c.enqueueLocked(frame{b: eventFrame(&relayv1.Event{Kind: &relayv1.Event_ZoneChanged{
				ZoneChanged: &relayv1.ZoneChanged{Zone: zoneName, Seq: seq, Record: rec, Records: records}}})})
		}
	}
}

// capabilities is what HelloOk lists (relay ws.ts CAPABILITIES).
var capabilities = []string{"records_inline"}

const (
	// maxInlineRecord is the largest envelope the old single record field
	// carries (64 KiB).
	maxInlineRecord = 64 << 10
	// maxInlineFrame is the most framed bytes (frameBytes) of the records
	// one event carries (relay MAX_INLINE_FRAME_BYTES, 256 KiB).
	maxInlineFrame = 256 << 10
)

// frameBytes is what a record of zone costs in an event (relay
// recordFrameBytes): envelope, name, zone and attachment id, plus a fixed
// 40 per record (relay fanout.ts RECORD_OVERHEAD_BYTES).
func frameBytes(zone string, r *relayv1.Record) int {
	return len(r.GetEnvelope()) + len(r.GetName()) + len(zone) + len(r.GetAttachmentId()) + 40
}

// changed collects one write call's changes per zone, in zone order of
// first write, and announces them as the relay does (relay zone.ts
// announce): the saved records, in seq order, go with the change, split by
// record into several ZoneChanged where their framed sizes pass 256 KiB; a
// record over that alone goes in an event of its own without its body, and a
// call with a delete in the zone goes as one bare event at the zone's last
// seq. The old single record goes with an event of exactly one record of at
// most 64 KiB. The relay's lane merging of a slow recipient's changes is not
// modelled: each event is queued as it is.
type changed struct {
	zones []string
	last  map[string]uint64
	recs  map[string][]*relayv1.Record // nil entries: deletes
}

func (c *changed) add(zone string, seq uint64, rec *relayv1.Record) {
	if c.last == nil {
		c.last, c.recs = map[string]uint64{}, map[string][]*relayv1.Record{}
	}
	if _, ok := c.last[zone]; !ok {
		c.zones = append(c.zones, zone)
	}
	c.last[zone] = seq
	c.recs[zone] = append(c.recs[zone], rec)
}

// announce sends the collected changes; s.mu is held.
func (c *changed) announce(s *Server, writer string) {
	for _, z := range c.zones {
		recs := c.recs[z]
		if slices.Contains(recs, nil) {
			s.zoneChangedLocked(writer, z, c.last[z], nil, nil)
			continue
		}
		if s.oldEvents {
			var single *relayv1.Record
			if len(recs) == 1 && len(recs[0].GetEnvelope()) <= maxInlineRecord {
				single = proto.Clone(recs[0]).(*relayv1.Record)
			}
			s.zoneChangedLocked(writer, z, c.last[z], single, nil)
			continue
		}
		var chunk []*relayv1.Record
		bytes := 0
		flush := func() {
			if len(chunk) == 0 {
				return
			}
			var single *relayv1.Record
			if len(chunk) == 1 && len(chunk[0].GetEnvelope()) <= maxInlineRecord {
				single = chunk[0]
			}
			s.zoneChangedLocked(writer, z, chunk[len(chunk)-1].GetRecordSeq(), single, chunk)
			chunk, bytes = nil, 0
		}
		for _, r := range recs {
			size := frameBytes(z, r)
			if size > maxInlineFrame {
				flush()
				s.zoneChangedLocked(writer, z, r.GetRecordSeq(), nil, nil)
				continue
			}
			if bytes+size > maxInlineFrame {
				flush()
			}
			chunk = append(chunk, proto.Clone(r).(*relayv1.Record))
			bytes += size
		}
		flush()
	}
}

// writeLoop writes c's queue in order until the socket ends or a write
// fails; what was not written goes back to c's queue (or, once c ended, is
// parked) and the socket is closed.
func (s *Server) writeLoop(c *conn) {
	for {
		select {
		case <-c.wake:
		case <-c.done:
			return
		}
		s.mu.Lock()
		batch := c.queue
		c.queue = nil
		s.mu.Unlock()
		for i, f := range batch {
			ctx, cancel := context.WithTimeout(context.Background(), writeTimeout)
			err := c.ws.Write(ctx, websocket.MessageBinary, f.b)
			cancel()
			if err != nil {
				s.mu.Lock()
				if c.closed {
					s.parkLocked(c.device, batch[i:])
				} else {
					c.queue = append(slices.Clone(batch[i:]), c.queue...)
				}
				s.mu.Unlock()
				_ = c.ws.CloseNow() // the reader ends and parks the queue
				return
			}
		}
	}
}

// end retires c: no longer current, its unsent controls parked.
func (s *Server) end(c *conn) {
	s.mu.Lock()
	c.closed = true
	if s.conns[c.device] == c {
		delete(s.conns, c.device)
	}
	s.parkLocked(c.device, c.queue)
	c.queue = nil
	s.mu.Unlock()
	close(c.done)
}

// wsReadLimit is the largest WebSocket message the fake reads: an op body
// up to MaxBodyBytes plus its frame's envelope (the relay checks a socket
// frame against its record cap plus its extra frame bytes, as an HTTPS body).
// A frame over MaxBodyBytes that fits is answered RECORD_TOO_LARGE, as over
// HTTPS.
const wsReadLimit = MaxBodyBytes + 4<<10

func (s *Server) serveWS(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	down := s.wsDown
	s.mu.Unlock()
	if down {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return
	}
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	ws.SetReadLimit(wsReadLimit)
	ctx := context.Background()
	_, b, err := ws.Read(ctx)
	if err != nil {
		return
	}
	var hello relayv1.Frame
	_ = proto.Unmarshal(b, &hello)
	s.mu.Lock()
	caps := capabilities
	if s.oldEvents {
		caps = nil
	}
	s.mu.Unlock()
	helloOK, _ := proto.Marshal(&relayv1.Frame{Kind: &relayv1.Frame_HelloOk{HelloOk: &relayv1.HelloOk{ConnectionId: "c", Capabilities: caps}}})
	if ws.Write(ctx, websocket.MessageBinary, helloOK) != nil {
		return
	}
	c := &conn{
		ws: ws, device: deviceOfToken(hello.GetHello().GetSessionToken()), zones: map[string]bool{},
		wake: make(chan struct{}, 1), done: make(chan struct{}),
	}
	s.mu.Lock()
	s.frames = append(s.frames, b)
	s.all = append(s.all, c)
	s.conns[c.device] = c // replaces an older socket of the device
	if held := s.pending[c.device]; len(held) > 0 {
		delete(s.pending, c.device)
		c.enqueueLocked(held...)
	}
	s.mu.Unlock()
	go s.writeLoop(c)
	defer s.end(c)
	for {
		_, b, err := ws.Read(ctx)
		if err != nil {
			return
		}
		var fr relayv1.Frame
		if proto.Unmarshal(b, &fr) != nil || fr.GetRequest() == nil {
			continue
		}
		req := fr.GetRequest()
		op := OpName(req)
		s.waitHold(op)
		s.mu.Lock()
		s.noteRequestLocked("ws:"+op, req, b)
		var answer *relayv1.Response
		first := false
		if sub := req.GetSubscribe(); sub != nil {
			answer = s.stampLocked(s.subscribeLocked(c, sub.GetZones())) // an unvouched hub may subscribe too
			first = len(s.subscribed) > 0
		} else {
			// Every other op is served as over HTTPS, the vouch gate
			// included: it holds on a socket opened while the hub was
			// vouched.
			answer = s.answerLocked(c.device, req, len(b))
		}
		drop, mute := s.dropAfter[op] > 0, s.mute[op] > 0
		if drop {
			s.dropAfter[op]--
		} else if mute {
			s.mute[op]--
		}
		s.mu.Unlock()
		if drop {
			_ = ws.CloseNow()
			return
		}
		if mute {
			continue
		}
		answer = proto.Clone(answer).(*relayv1.Response)
		answer.Id = req.GetId()
		out, _ := proto.Marshal(&relayv1.Frame{Kind: &relayv1.Frame_Response{Response: answer}})
		if ws.Write(ctx, websocket.MessageBinary, out) != nil {
			return
		}
		if first {
			select {
			case <-s.ready:
			default:
				close(s.ready)
			}
		}
	}
}
