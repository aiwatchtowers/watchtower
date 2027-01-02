package sources

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"slices"
	"strings"
	"testing"
	"time"

	"watchtower/internal/hub/identity"
	"watchtower/internal/hub/relaytest"
	"watchtower/internal/hub/secure"
	hubslices "watchtower/internal/hub/slices"
	"watchtower/internal/hub/state"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/relay"
	"watchtower/internal/hub/transport/relay/relayv1"
)

// FEED-05 on the Relay: the chat record of a watch that ended is deleted from
// the Relay server itself, not only from the source's window. The relay here
// is the fake server behind the real relay transport and publisher.

// chatRelay is one hub's lasting side (identity, sidecar, relay server). hub
// starts a process of it; what a hub keeps in memory goes with the old one.
type chatRelay struct {
	t    *testing.T
	srv  *relaytest.Server
	st   *state.Store
	id   identity.Identity
	key  ed25519.PrivateKey
	zone string
	tr   *relay.Transport
}

func newChatRelay(t *testing.T) *chatRelay {
	t.Helper()
	id, err := identity.New()
	if err != nil {
		t.Fatal(err)
	}
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	srv := relaytest.Start(t)
	// A phone holds a slot, so the relay admits the hub's writes.
	srv.SetAccountState(&relayv1.AccountState{Phones: []*relayv1.SlotHolder{{PhoneDeviceId: "phone1", Paying: true}}})
	return &chatRelay{t: t, srv: srv, st: openSidecar(t), id: id, key: key}
}

// hub starts a hub process over r's clock and watches: a new relay client,
// keyring, chat source and publisher.
func (f *chatRelay) hub(r *chatRig) (*SessionChatSource, *hubslices.Publisher) {
	f.t.Helper()
	c := relay.NewClient(f.srv.URL, f.key)
	if _, err := c.Register(f.t.Context()); err != nil {
		f.t.Fatal(err)
	}
	f.tr = relay.New(c, relay.Options{Origin: f.srv.URL, HubRelayID: c.DeviceID(), Store: f.st, AssetDir: f.t.TempDir(), Clock: r.clock.Now})
	f.t.Cleanup(func() { _ = f.tr.Close() })
	f.zone = transport.DataZone(c.DeviceID())
	kr, err := identity.NewKeyring(f.id, f.st, r.clock.Now)
	if err != nil {
		f.t.Fatal(err)
	}
	s := r.source(nil, ChatTiming{})
	return s, hubslices.NewPublisher(hubslices.Config{
		Store: f.st, Transport: f.tr, Sealer: secure.NewSealer(kr), DataZone: f.zone, Clock: r.clock.Now, Sources: []hubslices.Source{s},
	})
}

// onRelay is the live and the deleted record names in the hub's data zone, as
// a phone that reads the zone from the start gets them.
func (f *chatRelay) onRelay() (live, deleted []string) {
	f.t.Helper()
	b, err := f.tr.Changes(f.t.Context(), f.zone, 0)
	if err != nil {
		f.t.Fatal(err)
	}
	for _, s := range b.Changed {
		if bytes.Contains(s.Envelope, []byte("Hello")) || strings.Contains(s.Name, "session_chat") {
			f.t.Fatalf("record %s is readable on the relay", s.Name)
		}
		live = append(live, s.Name)
	}
	return live, b.Deleted
}

// publishChat opens a watch on session 7 and publishes its chat, which must
// be the zone's only record; it returns the record's wire name.
func (f *chatRelay) publishChat(r *chatRig, s *SessionChatSource, pub *hubslices.Publisher) string {
	f.t.Helper()
	r.watch(7, "", "")
	s.RunDue(f.t.Context())
	rep, err := pub.Cycle(f.t.Context(), nil)
	if err != nil || rep.Saved != 1 {
		f.t.Fatalf("publishing the chat: %+v, %v", rep, err)
	}
	live, _ := f.onRelay()
	if len(live) != 1 {
		f.t.Fatalf("live on the relay %v, want the chat record", live)
	}
	return live[0]
}

// wantDeleted fails unless the relay holds no live record and name is deleted.
func (f *chatRelay) wantDeleted(name string) {
	f.t.Helper()
	live, deleted := f.onRelay()
	if len(live) != 0 || !slices.Equal(deleted, []string{name}) {
		f.t.Fatalf("relay: live %v, deleted %v; want %s deleted", live, deleted, name)
	}
}

// wantLive fails unless name is still the relay's one live record.
func (f *chatRelay) wantLive(name string) {
	f.t.Helper()
	if live, _ := f.onRelay(); !slices.Equal(live, []string{name}) {
		f.t.Fatalf("relay: live %v, want %s", live, name)
	}
}

func chatCycle(t *testing.T, pub *hubslices.Publisher) hubslices.CycleReport {
	t.Helper()
	rep, err := pub.Cycle(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func TestFeed05_ExpiredWatchDeletesTheRecordFromTheRelay(t *testing.T) {
	r, f := newChatRig(t), newChatRelay(t)
	s, pub := f.hub(r)
	name := f.publishChat(r, s, pub)

	r.clock.advance(299 * time.Second)
	chatCycle(t, pub)
	f.wantLive(name)
	if n := len(f.srv.Requests("delete")); n != 0 {
		t.Fatalf("%d deletes while the chat is requested", n)
	}

	r.clock.advance(2 * time.Second)
	if rep := chatCycle(t, pub); rep.Deleted != 1 {
		t.Fatalf("cycle after the watch ended: %+v", rep)
	}
	f.wantDeleted(name)
	if n := len(f.srv.Requests("delete")); n != 1 {
		t.Fatalf("%d deletes reached the relay, want 1", n)
	}
}

// A delete the relay did not do leaves the record known, so a later cycle
// deletes it, in this process or in the next one.
func TestFeed05_FailedRelayDeleteIsRetried(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(map[bool]string{false: "same hub", true: "after a restart"}[restart], func(t *testing.T) {
			r, f := newChatRig(t), newChatRelay(t)
			s, pub := f.hub(r)
			name := f.publishChat(r, s, pub)

			r.clock.advance(301 * time.Second)
			f.srv.FailNext("delete", relayv1.ErrorCode_ERROR_CODE_TRAFFIC_LIMIT_EXCEEDED)
			if rep, err := pub.Cycle(t.Context(), nil); rep.Deleted != 0 {
				t.Fatalf("a refused delete counted as done: %+v, %v", rep, err)
			}
			if n := len(f.srv.Requests("delete")); n != 1 {
				t.Fatalf("%d deletes reached the relay, want the refused one", n)
			}
			f.wantLive(name)

			if restart {
				_ = f.tr.Close()
				next := newChatRig(t)
				next.clock = r.clock
				_, pub = f.hub(next)
			}
			r.clock.advance(time.Minute)
			chatCycle(t, pub)
			f.wantDeleted(name)
		})
	}
}

// The watches live in the hub's memory: a hub that stops while a chat is
// published has none after the start, and its first cycle deletes the record.
func TestFeed05_RestartStillDeletesTheRecordFromTheRelay(t *testing.T) {
	r, f := newChatRig(t), newChatRelay(t)
	s, pub := f.hub(r)
	name := f.publishChat(r, s, pub)
	_ = f.tr.Close()

	next := newChatRig(t)
	next.clock = r.clock
	_, pub = f.hub(next)
	f.wantLive(name)
	chatCycle(t, pub)
	f.wantDeleted(name)
}
