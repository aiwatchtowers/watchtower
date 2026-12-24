package link

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"watchtower/internal/hub/wire"
)

// The owner chooses what a phone may do before Link (#3547): the sas carries
// the starting grants, and a yes saves the owner's choice in the transaction
// that links the phone.

// storedGrants is what a confirm may write of p's row.
type storedGrants struct {
	grants         PhoneGrants
	decided        sql.NullFloat64
	permsRequested bool
}

// grantsOf reads p's stored grants; found is false without a row.
func (r *rig) grantsOf(p phone) (g storedGrants, found bool) {
	r.t.Helper()
	err := r.st.ReadTx(context.Background(), func(tx *sql.Tx) error {
		return tx.QueryRow(`SELECT chat_allowed, typing_allowed, start_sessions_granted, permissions_allowed, decided_at, permissions_requested
			FROM devices WHERE device_id = ? COLLATE NOCASE`, p.id.String()).Scan(
			&g.grants.Chat, &g.grants.Typing, &g.grants.StartSessions, &g.grants.Permissions, &g.decided, &g.permsRequested)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return storedGrants{}, false
	}
	if err != nil {
		r.t.Fatalf("reading the grants: %v", err)
	}
	return g, true
}

func (r *rig) mustGrants(p phone) storedGrants {
	r.t.Helper()
	g, found := r.grantsOf(p)
	if !found {
		r.t.Fatal("the phone has no row")
	}
	return g
}

func (r *rig) exec(query string, args ...any) {
	r.t.Helper()
	if err := r.st.WithTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(query, args...)
		return err
	}); err != nil {
		r.t.Fatalf("%s: %v", query, err)
	}
}

// asks makes p's request wait under a fresh code.
func (r *rig) asks(p phone, edit ...func(*wire.DeviceHello)) Pending {
	r.t.Helper()
	got := r.handle(p, r.issue().Nonce, edit...)
	if got.Code == "" {
		r.t.Fatalf("hello not waiting: %+v", got)
	}
	return got
}

// yes is the owner's Link on the waiting request w with grants g.
func (r *rig) yes(p phone, w Pending, g *PhoneGrants) {
	r.t.Helper()
	linked, err := r.c.ConfirmRequest(p.id.String(), w.Code, w.Request, true, g)
	if err != nil || !linked {
		r.t.Fatalf("ConfirmRequest = %v, %v, want linked", linked, err)
	}
}

// linkWith links p (again) with grants g.
func (r *rig) linkWith(p phone, g *PhoneGrants) {
	r.t.Helper()
	r.yes(p, r.asks(p), g)
}

func wantsPermissions(d *wire.DevicePayload) {
	on := true
	d.PermissionsRequested = &on
}

func TestSASEventCarriesStartingGrants(t *testing.T) {
	for _, tc := range []struct {
		name string
		// set prepares the stored row; empty = the hub has none.
		set    string
		want   PhoneGrants
		before bool
	}{
		{name: "new phone", want: PhoneGrants{Chat: true}},
		{name: "stored grants",
			set:  `UPDATE devices SET chat_allowed = 0, typing_allowed = 1, start_sessions_granted = 0, permissions_allowed = 1`,
			want: PhoneGrants{Typing: true, Permissions: true}, before: true},
		{name: "start with typing",
			set:  `UPDATE devices SET typing_allowed = 1, start_sessions_granted = 1`,
			want: PhoneGrants{Chat: true, Typing: true, StartSessions: true}, before: true},
		{name: "start without typing grants nothing",
			set:  `UPDATE devices SET typing_allowed = 0, start_sessions_granted = 1`,
			want: PhoneGrants{Chat: true}, before: true},
		{name: "id stored in another case",
			set:  `UPDATE devices SET device_id = lower(device_id), chat_allowed = 0, typing_allowed = 1`,
			want: PhoneGrants{Typing: true}, before: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			p := newPhone(t)
			if tc.set != "" {
				r.confirmLinked(p)
				r.exec(tc.set)
			}
			drain(r.c)
			r.asks(p)
			ev := sasEvent(t, r.c)
			if ev.Grants != tc.want || ev.LinkedBefore != tc.before {
				t.Fatalf("sas grants %+v, linked before %v; want %+v, %v", ev.Grants, ev.LinkedBefore, tc.want, tc.before)
			}
		})
	}
}

func TestLinkSavesTheChosenGrants(t *testing.T) {
	r := newRig(t)
	p := newPhone(t)
	want := PhoneGrants{Chat: false, Typing: true, StartSessions: true, Permissions: true}
	r.linkWith(p, &want)
	got := r.mustGrants(p)
	if got.grants != want {
		t.Errorf("stored %+v, want %+v", got.grants, want)
	}
	if !got.decided.Valid || got.decided.Float64 != secs(r.clock()) {
		t.Errorf("decided_at %+v, want %v", got.decided, secs(r.clock()))
	}
}

func TestAllGrantsOffIsStillAChoice(t *testing.T) {
	r := newRig(t)
	p := newPhone(t)
	r.linkWith(p, &PhoneGrants{Chat: true, Typing: true, StartSessions: true, Permissions: true})
	r.linkWith(p, &PhoneGrants{})
	if got := r.mustGrants(p).grants; got != (PhoneGrants{}) {
		t.Errorf("stored %+v, want every grant off", got)
	}
}

func TestARelinkCanTakeTypingAway(t *testing.T) {
	typing := PhoneGrants{Chat: true, Typing: true}
	for _, tc := range []struct {
		name          string
		before, after *PhoneGrants
		revokes       int
	}{
		{"typing off", &typing, &PhoneGrants{Chat: true}, 1},
		{"typing kept", &typing, &typing, 0},
		{"new phone with typing off", nil, &PhoneGrants{Chat: true}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			p := newPhone(t)
			var revoked []string
			r.c.OnRevoke(func(device string) { revoked = append(revoked, device) })
			if tc.before != nil {
				r.linkWith(p, tc.before)
			}
			r.linkWith(p, tc.after)
			if got := r.mustGrants(p).grants.Typing; got != tc.after.Typing {
				t.Errorf("typing_allowed = %v, want %v", got, tc.after.Typing)
			}
			if len(revoked) != tc.revokes {
				t.Fatalf("onRevoke called with %v, want %d calls", revoked, tc.revokes)
			}
			if tc.revokes == 1 && !strings.EqualFold(revoked[0], p.id.String()) {
				t.Errorf("onRevoke told of %s, want %s", revoked[0], p.id)
			}
		})
	}
}

// A row whose id differs only in letter case is the phone's own: a re-link
// moves that row's grants and takes its typing, and adds no second row.
func TestARelinkSavesGrantsOnTheRowInAnotherCase(t *testing.T) {
	r := newRig(t)
	p := newPhone(t)
	r.linkWith(p, &PhoneGrants{Chat: true, Typing: true})
	r.exec(`UPDATE devices SET device_id = lower(device_id)`)
	var revoked []string
	r.c.OnRevoke(func(device string) { revoked = append(revoked, device) })
	want := PhoneGrants{Permissions: true}
	r.linkWith(p, &want)
	var rows int
	if err := r.st.ReadTx(context.Background(), func(tx *sql.Tx) error {
		return tx.QueryRow(`SELECT COUNT(*) FROM devices`).Scan(&rows)
	}); err != nil {
		t.Fatal(err)
	}
	if rows != 1 {
		t.Fatalf("%d devices rows, want 1", rows)
	}
	if got := r.mustGrants(p).grants; got != want {
		t.Errorf("stored %+v, want %+v", got, want)
	}
	if len(revoked) != 1 || !strings.EqualFold(revoked[0], p.id.String()) {
		t.Errorf("onRevoke called with %v, want once with %s", revoked, p.id)
	}
}

func TestAFailedGrantWriteLinksNothing(t *testing.T) {
	r := newRig(t)
	p := newPhone(t)
	w := r.asks(p)
	drain(r.c)
	want := PhoneGrants{Typing: true, Permissions: true}
	r.exec(`CREATE TRIGGER fail_grants BEFORE UPDATE OF chat_allowed ON devices BEGIN SELECT RAISE(ABORT, 'test'); END`)
	if linked, err := r.c.ConfirmRequest(p.id.String(), w.Code, w.Request, true, &want); err == nil || linked {
		t.Fatalf("ConfirmRequest = %v, %v, want an error", linked, err)
	}
	if _, found := r.grantsOf(p); found {
		t.Error("the phone is linked without its grants")
	}
	if n := r.count(`SELECT COUNT(*) FROM link_codes WHERE used_by_device IS NOT NULL`); n != 0 {
		t.Errorf("%d codes used, want none", n)
	}
	if ids := pendingIDs(t, r.c); !slices.Equal(ids, sortedIDs(p)) {
		t.Errorf("waiting requests %v, want the phone's", ids)
	}
	for ev := range drain(r.c) {
		if ev.Kind == EventLinked {
			t.Error("a linked event without a link")
		}
	}

	r.exec(`DROP TRIGGER fail_grants`)
	r.yes(p, w, &want)
	if got := r.mustGrants(p).grants; got != want {
		t.Errorf("stored after the retry %+v, want %+v", got, want)
	}
}

func TestAnAnswerThatDoesNotLinkGrantsNothing(t *testing.T) {
	other := &PhoneGrants{Typing: true, StartSessions: true, Permissions: true}
	for _, tc := range []struct {
		name   string
		answer func(t *testing.T, r *rig, p phone)
	}{
		{"refuse", func(t *testing.T, r *rig, p phone) {
			w := r.asks(p)
			if linked, err := r.c.ConfirmRequest(p.id.String(), w.Code, w.Request, false, other); err != nil || linked {
				t.Fatalf("a no = %v, %v", linked, err)
			}
		}},
		{"replaced request", func(t *testing.T, r *rig, p phone) {
			code := r.issue()
			old := r.handle(p, code.Nonce)
			replaced := phoneWith(t, p.sig)
			now := r.handle(replaced, code.Nonce)
			if now.Request == old.Request {
				t.Fatal("the request was not replaced")
			}
			if _, err := r.c.ConfirmRequest(p.id.String(), now.Code, old.Request, true, other); !errors.Is(err, ErrCodeChanged) {
				t.Fatalf("a yes for the replaced request: %v", err)
			}
		}},
		{"expired code", func(t *testing.T, r *rig, p phone) {
			w := r.asks(p)
			r.advance(time.Hour)
			if linked, err := r.c.ConfirmRequest(p.id.String(), w.Code, w.Request, true, other); err != nil || linked {
				t.Fatalf("a yes under an expired code = %v, %v", linked, err)
			}
		}},
		{"second confirm", func(t *testing.T, r *rig, p phone) {
			w := r.asks(p)
			r.yes(p, w, nil)
			r.advance(time.Second)
			if linked, err := r.c.ConfirmRequest(p.id.String(), w.Code, w.Request, true, other); !errors.Is(err, ErrNoRequest) || linked {
				t.Fatalf("a second yes = %v, %v", linked, err)
			}
		}},
		{"code already used by this phone", func(t *testing.T, r *rig, p phone) {
			code := r.issue()
			w := r.handle(p, code.Nonce)
			r.exec(`UPDATE link_codes SET used_by_device = ?, used_at = ? WHERE nonce = ?`, p.id.String(), secs(r.clock()), code.Nonce)
			if linked, err := r.c.ConfirmRequest(p.id.String(), w.Code, w.Request, true, other); err != nil || linked {
				t.Fatalf("a yes under the phone's own used code = %v, %v", linked, err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			p := newPhone(t)
			r.linkWith(p, &PhoneGrants{Chat: true})
			before := r.mustGrants(p)
			r.advance(time.Second)
			tc.answer(t, r, p)
			if after := r.mustGrants(p); after != before {
				t.Errorf("grants %+v, want unchanged %+v", after, before)
			}
		})
	}
}

func TestNoTypingAskAfterTheOwnersChoice(t *testing.T) {
	for _, tc := range []struct {
		name   string
		grants *PhoneGrants
		asks   int
	}{
		{"typing off chosen", &PhoneGrants{Chat: true}, 0},
		{"no choice", nil, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			p := newPhone(t)
			asked := 0
			r.c.OnTypingRequest(func(string, string) { asked++ })
			r.yes(p, r.asks(p, func(h *wire.DeviceHello) { h.Device.TypingRequested = true }), tc.grants)
			if asked != tc.asks {
				t.Fatalf("asked %d times on the link, want %d", asked, tc.asks)
			}
			r.rewriteRecord(p, func(d *wire.DevicePayload) { d.TypingRequested = true })
			if asked != tc.asks {
				t.Fatalf("asked %d times after the same request again, want %d", asked, tc.asks)
			}
		})
	}
}

func TestLinkAndAllowLastWriteWins(t *testing.T) {
	r := newRig(t)
	p := newPhone(t)
	r.confirmLinked(p)
	chatOff := func() {
		t.Helper()
		if err := r.c.Allow(p.id.String(), GrantChat, false); err != nil {
			t.Fatal(err)
		}
	}
	w := r.asks(p)
	chatOff()
	r.yes(p, w, &PhoneGrants{Chat: true})
	if !r.mustGrants(p).grants.Chat {
		t.Error("an Allow before the Link won over it")
	}
	chatOff()
	if r.mustGrants(p).grants.Chat {
		t.Error("the Link won over an Allow after it")
	}
}

func TestAPhoneCanStillWithdrawChosenTyping(t *testing.T) {
	r := newRig(t)
	p := newPhone(t)
	r.yes(p, r.asks(p, func(h *wire.DeviceHello) { h.Device.TypingRequested = true }),
		&PhoneGrants{Typing: true, Permissions: true})
	r.rewriteRecord(p, func(d *wire.DevicePayload) {
		d.TypingRequested = true
		wantsPermissions(d)
	})
	if got := r.mustGrants(p).grants; !got.Typing || !got.Permissions {
		t.Fatalf("a record that asks took a grant away: %+v", got)
	}
	r.rewriteRecord(p, wantsPermissions)
	if got := r.mustGrants(p).grants; got.Typing || !got.Permissions {
		t.Fatalf("typing withdrawn: %+v, want typing off and permissions on", got)
	}
	r.rewriteRecord(p, nil)
	if got := r.mustGrants(p).grants; got.Permissions {
		t.Fatalf("permissions withdrawn: %+v, want off", got)
	}
}

// The permission request stored under the old link says nothing about the
// new one: the phone's first record, sent before its owner turned the
// request on again, is no withdrawal of what the hub's owner just allowed.
func TestAStaleRequestDoesNotTakeChosenPermissions(t *testing.T) {
	stored := func(t *testing.T) (*rig, phone) {
		r := newRig(t)
		p := newPhone(t)
		r.confirmLinked(p)
		r.rewriteRecord(p, wantsPermissions)
		if !r.mustGrants(p).permsRequested {
			t.Fatal("the request is not stored")
		}
		return r, p
	}
	t.Run("first record without the request", func(t *testing.T) {
		r, p := stored(t)
		r.linkWith(p, &PhoneGrants{Permissions: true})
		r.rewriteRecord(p, nil)
		if !r.mustGrants(p).grants.Permissions {
			t.Error("the first record took the chosen grant away")
		}
	})
	t.Run("first record with the request", func(t *testing.T) {
		r, p := stored(t)
		r.linkWith(p, &PhoneGrants{Permissions: true})
		r.rewriteRecord(p, wantsPermissions)
		if got := r.mustGrants(p); !got.grants.Permissions || !got.permsRequested {
			t.Errorf("stored %+v, want the grant and the request", got)
		}
	})
	t.Run("link without grants", func(t *testing.T) {
		r, p := stored(t)
		r.linkWith(p, nil)
		if !r.mustGrants(p).permsRequested {
			t.Error("a link without grants forgot the request")
		}
	})
}

func TestStartWithoutTypingIsRefused(t *testing.T) {
	r := newRig(t)
	p := newPhone(t)
	w := r.asks(p)
	bad := &PhoneGrants{StartSessions: true}
	if linked, err := r.c.ConfirmRequest(p.id.String(), w.Code, w.Request, true, bad); !errors.Is(err, ErrStartNeedsTyping) || linked {
		t.Fatalf("ConfirmRequest = %v, %v, want ErrStartNeedsTyping", linked, err)
	}
	if ids := pendingIDs(t, r.c); !slices.Equal(ids, sortedIDs(p)) {
		t.Fatalf("waiting requests %v, want the phone's", ids)
	}
	// A no saves no grant, so it is not checked.
	if _, err := r.c.ConfirmRequest(p.id.String(), w.Code, w.Request, false, bad); err != nil {
		t.Fatalf("a no with the same grants: %v", err)
	}
}

func TestGrantsJSONNeedsEveryKey(t *testing.T) {
	full := PhoneGrants{Chat: true, StartSessions: true}
	b, err := json.Marshal(full)
	if err != nil {
		t.Fatal(err)
	}
	var back PhoneGrants
	if err := json.Unmarshal(b, &back); err != nil || back != full {
		t.Fatalf("%s decodes to %+v, %v", b, back, err)
	}
	for _, key := range []string{"chat", "typing", "start_sessions", "permissions"} {
		for name, edit := range map[string]func(map[string]any){
			"missing": func(m map[string]any) { delete(m, key) },
			"null":    func(m map[string]any) { m[key] = nil },
		} {
			m := map[string]any{"chat": true, "typing": true, "start_sessions": true, "permissions": true}
			edit(m)
			raw, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			var g PhoneGrants
			if err := json.Unmarshal(raw, &g); err == nil {
				t.Errorf("%s %s: %s decodes to %+v, want an error", key, name, raw, g)
			}
		}
	}
}
