package slices

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/wire"
	"watchtower/internal/logcanary"
)

// The heartbeat's stamp waits neither for the other kinds nor for a slow main
// database (spec 2026-12-28 switch under a starved hub, G2).

// decodeHeartbeat decodes a heartbeat payload.
func decodeHeartbeat(t *testing.T, payload []byte) wire.Heartbeat {
	t.Helper()
	var hb wire.Heartbeat
	if err := json.Unmarshal(payload, &hb); err != nil {
		t.Fatal(err)
	}
	return hb
}

// liveHeartbeat is the heartbeat in the zone; ok is false when there is none.
func (r *rig) liveHeartbeat() (hb wire.Heartbeat, ok bool) {
	r.t.Helper()
	env, ok := r.live()["heartbeat"]
	if !ok {
		return wire.Heartbeat{}, false
	}
	return decodeHeartbeat(r.t, r.opened(env, "heartbeat").Payload), true
}

// An accounts read that hangs, or fails, does not hold a due stamp: it goes
// out with the accounts last read (none on a hub just started) after at most
// heartbeatAccountsTimeout. The next good read is carried at once.
func TestHeartbeatStampsWhenTheAccountsReadHangs(t *testing.T) {
	hang := func(ctx context.Context) ([]wire.HeartbeatAccount, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	fail := func(context.Context) ([]wire.HeartbeatAccount, error) { return nil, errors.New("db gone") }
	acme := []wire.HeartbeatAccount{{Kind: "slack", Label: "acme", Status: "ok"}}
	for _, tc := range []struct {
		name      string
		restarted bool // the first read is the bad one
		read      func(context.Context) ([]wire.HeartbeatAccount, error)
		took      time.Duration
		logged    string
	}{
		{"hangs", false, hang, 5 * time.Second, "(deadline)"},
		{"hangs after a restart", true, hang, 5 * time.Second, "(deadline)"},
		{"fails", false, fail, 0, "accounts read failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				logs := logcanary.Capture(t)
				good := func(context.Context) ([]wire.HeartbeatAccount, error) { return slices.Clone(acme), nil }
				read := good
				src := HeartbeatSource(heartbeatFacts(time.Now, func(ctx context.Context) ([]wire.HeartbeatAccount, error) { return read(ctx) }))
				want := []wire.HeartbeatAccount{}
				if !tc.restarted {
					onlyItem(t, src)
					want = acme
					time.Sleep(HeartbeatInterval) // the bubble's clock: the restamp is due
				}

				read = tc.read
				// Without a bound of its own the read ends with the cycle's
				// context, here after an hour.
				ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
				defer cancel()
				due := time.Now()
				items, err := src.Items(ctx)
				if err != nil || len(items) != 1 {
					t.Fatalf("Items = %d items, %v; want the stamp", len(items), err)
				}
				if took := time.Since(due); took != tc.took {
					t.Errorf("the stamp took %v, want %v", took, tc.took)
				}
				hb := decodeHeartbeat(t, items[0].Payload)
				if hb.UpdatedAt.Before(due) || !slices.Equal(hb.Accounts, want) {
					t.Errorf("heartbeat stamped %v with %v, want a stamp at %v or later with %v", hb.UpdatedAt, hb.Accounts, due, want)
				}
				if !strings.Contains(logs.String(), tc.logged) {
					t.Errorf("log = %q, want %q", logs.String(), tc.logged)
				}

				acme[0].Status = "revoked"
				defer func() { acme[0].Status = "ok" }()
				read = good
				if hb := decodeHeartbeat(t, onlyItem(t, src).Payload); !slices.Equal(hb.Accounts, acme) {
					t.Errorf("after the read recovered the heartbeat carries %v, want %v", hb.Accounts, acme)
				}
			})
		})
	}
}

// The same over the real read: somebody else holds the main database's only
// connection for good.
func TestHeartbeatStampsWhileTheMainDatabaseIsHeld(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := db.OpenTestDB(t)
		if n := d.Stats().MaxOpenConnections; n != 1 {
			t.Fatalf("the main database has %d connections, want the one this test holds", n)
		}
		if _, err := d.Exec(`INSERT INTO slack_accounts (team_name, label, status) VALUES ('Acme', '', 'ok')`); err != nil {
			t.Fatal(err)
		}
		src := HeartbeatSource(heartbeatFacts(time.Now, DBAccounts(d)))
		first := decodeHeartbeat(t, onlyItem(t, src).Payload)
		time.Sleep(HeartbeatInterval)

		conn, err := d.Conn(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()
		ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
		defer cancel()
		due := time.Now()
		items, err := src.Items(ctx)
		if err != nil || len(items) != 1 {
			t.Fatalf("Items = %d items, %v; want the stamp", len(items), err)
		}
		if took := time.Since(due); took > heartbeatAccountsTimeout {
			t.Errorf("the stamp waited %v for the held database", took)
		}
		hb := decodeHeartbeat(t, items[0].Payload)
		if hb.UpdatedAt.Before(due) || len(hb.Accounts) != 1 || !slices.Equal(hb.Accounts, first.Accounts) {
			t.Errorf("heartbeat = %v with %v, want a new stamp with %v", hb.UpdatedAt, hb.Accounts, first.Accounts)
		}
	})
}

// A later kind whose read blocks, urgent or not, finds the heartbeat already
// in the zone: on a running hub whose restamp is due and in the first cycle
// after a restart.
func TestABlockedLaterKindDoesNotDelayTheHeartbeat(t *testing.T) {
	for _, kind := range []Kind{"target", "owner_ask"} {
		for _, restart := range []bool{false, true} {
			name := string(kind)
			if restart {
				name += " after a restart"
			}
			t.Run(name, func(t *testing.T) {
				r := newRig(t, transport.KindRelay)
				later := &fakeSource{kind: kind}
				later.set(item("1", `{"v":1}`))
				start := func() *Publisher { return r.publisher(later, HeartbeatSource(heartbeatFacts(r.clock, nil))) }
				p := start()
				r.cycle(p)
				if restart {
					r.advance(time.Minute) // no restamp is due but the restart's own
					p = start()
				} else {
					r.advance(HeartbeatInterval)
				}

				blocked, release := make(chan struct{}), make(chan struct{})
				later.during = func() {
					close(blocked)
					<-release
				}
				done := make(chan error, 1)
				go func() {
					_, err := p.Cycle(context.Background(), nil)
					done <- err
				}()
				<-blocked
				hb, ok := r.liveHeartbeat()
				close(release)
				if err := <-done; err != nil {
					t.Fatal(err)
				}
				if !ok || !hb.UpdatedAt.Equal(r.clock()) {
					t.Errorf("while %s was read the zone's heartbeat was stamped %v (there: %v), want %v", kind, hb.UpdatedAt, ok, r.clock())
				}
			})
		}
	}
}

// A pause during the heartbeat's accounts read is no slow read: nothing is
// stamped, written or logged as a failure, and the cycle after Resume stamps.
func TestPauseDuringTheHeartbeatsAccountsReadStampsNothing(t *testing.T) {
	logs := logcanary.Capture(t)
	r := newRig(t, transport.KindRelay)
	var p *Publisher
	during, paused := pauseOnce(&p)
	hang := true
	src := HeartbeatSource(heartbeatFacts(r.clock, func(ctx context.Context) ([]wire.HeartbeatAccount, error) {
		if hang {
			during()
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return []wire.HeartbeatAccount{{Kind: "slack", Label: "acme", Status: "ok"}}, nil
	}))
	later := &fakeSource{kind: "target"}
	later.set(item("1", `{"v":1}`))
	p = r.publisher(src, later)

	rep, err := p.Cycle(context.Background(), nil)
	<-paused
	if err != nil || !rep.Aborted || !slices.Equal(rep.Unfinished, []Kind{KindHeartbeat, "target"}) {
		t.Errorf("Cycle = %+v, %v; want a paused cycle with both kinds left", rep, err)
	}
	if at := src.(HeartbeatStamper).Stamped(); !at.IsZero() {
		t.Errorf("a read cut by a pause stamped the heartbeat at %v", at)
	}
	if n := len(r.tr.Frames()); n != 0 {
		t.Errorf("%d frames went out", n)
	}
	if strings.Contains(logs.String(), "accounts read failed") {
		t.Errorf("the pause was logged as a failed read: %q", logs.String())
	}

	hang = false
	p.ResumeFor("switch")
	r.advance(time.Second)
	r.cycle(p)
	if hb, ok := r.liveHeartbeat(); !ok || !hb.UpdatedAt.Equal(r.clock()) || len(hb.Accounts) != 1 {
		t.Errorf("heartbeat after Resume = %+v (there: %v), want one stamped %v with its account", hb, ok, r.clock())
	}
}

// The heartbeat leads a full diff without being urgent (a nudge of the urgent
// kinds does not restamp it); a newly linked phone's cycle still answers the
// link first (first_load.go).
func TestHeartbeatPlaceInThePublishOrder(t *testing.T) {
	if publishOrder[0] != KindHeartbeat || slices.Contains(UrgentKinds, KindHeartbeat) {
		t.Errorf("publishOrder = %v, UrgentKinds = %v; want the heartbeat first and not urgent", publishOrder, UrgentKinds)
	}
	if got := slices.Index(fillOrder, KindHeartbeat); got != len(UrgentKinds) {
		t.Errorf("the heartbeat is at %d of fillOrder %v, want right after the %d urgent kinds", got, fillOrder, len(UrgentKinds))
	}
	for name, order := range map[string][]Kind{"publishOrder": publishOrder, "fillOrder": fillOrder} {
		if got, want := slices.Sorted(slices.Values(order)), slices.Sorted(slices.Values(AllKinds)); !slices.Equal(got, want) {
			t.Errorf("%s = %v, want every kind once", name, order)
		}
	}
}
