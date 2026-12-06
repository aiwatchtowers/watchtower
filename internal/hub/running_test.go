package hub

import (
	"context"
	"database/sql"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"watchtower/internal/hub/actions/handlers"
	"watchtower/internal/hub/state"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/wire"
)

// The runtime's side of the actions running past their handler's deadline
// (#2572): the supervisor's handlers.Running is the one every hub of the
// process uses, a hub attaches it after its write gate and detaches it when
// it stops.

// TestTheWiringAttachesTheSupervisorsRunningAndCloseDetachesIt: the handlers
// use the supervisor's set, and closing the wiring detaches the hub's
// late-echo writer before its processor goes.
func TestTheWiringAttachesTheSupervisorsRunningAndCloseDetachesIt(t *testing.T) {
	d, _ := fileDB(t)
	running := handlers.NewRunning()
	_, w := wiringRig(t, Options{DB: d, running: running})

	w.handlers.StartRunning()
	if !running.Attached() {
		t.Fatal("the hub's start did not attach the supervisor's running set")
	}
	w.close()
	if running.Attached() {
		t.Fatal("the hub's stop left its late-echo writer attached")
	}
}

// TestALeftoverRunningActionWaitsForThePausedHub: a running action left by a
// stopped process is echoed outcome_unknown only once the hub may write: a
// hub paused from its start (no paying phone) writes nothing, and the echo
// goes once it resumes.
func TestALeftoverRunningActionWaitsForThePausedHub(t *testing.T) {
	bubble(t, func(t *testing.T) {
		d, _ := fileDB(t)
		var relayID string
		r := startRelayOnly(t, true, notPaying(), false, func(o *Options) {
			o.DB = d
			p := linkPhoneDirectly(t, o.Dir)
			relayID = p.RelayDeviceID()
			seedRunning(t, o.Dir, p.ID().String())
		})
		r.waitState(StatePaused, ReasonNeedsRelay)
		r.settled()
		synctest.Wait()
		if n := r.ct.hubWrites(); n != 0 {
			t.Fatalf("a paused hub wrote %d records", n)
		}

		r.fake.SetAccountState(onePaying())
		if d := r.clock.waitArmed(t); d != NeedsRelayPoll {
			t.Fatalf("poll armed for %v", d)
		}
		r.clock.Advance(NeedsRelayPoll)
		r.waitState(StateRunning, "")
		s, err := ReadStatus(r.dir)
		if err != nil {
			t.Fatal(err)
		}
		mailbox := transport.MailboxZone(s.RelayDeviceID, relayID)
		eventually(t, "the outcome_unknown echo in the phone's mailbox", func() bool {
			return len(liveRecords(t, r.fake, mailbox)) > 0
		})
	})
}

// seedRunning writes what a process stopped mid-start leaves for device's
// action 1: its ledger row done with a held echo, and its running row.
func seedRunning(t *testing.T, dir, device string) {
	t.Helper()
	st, err := state.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	dev, _, err := st.Device(device)
	if err != nil {
		t.Fatal(err)
	}
	record := "a-" + device + "-1"
	link := dev.LinkedAt.UnixMilli()
	key := record + "@" + strconv.FormatInt(link, 10)
	now := time.Now()
	err = st.WithTx(context.Background(), func(tx *sql.Tx) error {
		if err := state.Begin(tx, key, now); err != nil {
			return err
		}
		if err := state.MarkDone(tx, key, wire.StatusHeld, []byte(`{"status":"held"}`), nil, now); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO running_actions
			(record_name, linked_at, device_id, action_id, kind, entity_id, action_seq, created_at)
			VALUES (?, ?, ?, 'act-1', 'session_start', '7', 1, ?)`, record, link, device, float64(now.UnixMilli())/1000)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}
