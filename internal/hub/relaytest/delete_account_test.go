package relaytest_test

import (
	"testing"

	"watchtower/internal/hub/relaytest"
	"watchtower/internal/hub/transport/relay/relayv1"
)

// delete_account: a Mac or a hub (an unvouched one too) gets FORBIDDEN and nothing changes; a phone's
// answers Ok (a repeat, like every later op, ACCOUNT_DELETED), its account stops paying with the slot kept
// until EndReadWindow, and every later op of it answers ACCOUNT_DELETED.
func TestDeleteAccount(t *testing.T) {
	phoneState := &relayv1.Request{Op: &relayv1.Request_GetAccountState{GetAccountState: &relayv1.GetAccountState{}}}
	srv := relaytest.Start(t)
	h := newHub(t, srv)
	_, store := newPhone(t, srv, h)
	// Not slotted yet: the vouch gate lets delete_account through, so the
	// answer is FORBIDDEN (the worker's), not HUB_NOT_VOUCHED.
	if err := h.c.DeleteAccount(t.Context()); codeOf(err) != relayv1.ErrorCode_ERROR_CODE_FORBIDDEN {
		t.Fatalf("an unvouched hub's delete_account: %v, want FORBIDDEN", err)
	}
	addSlot(t, store, h)

	if err := h.c.DeleteAccount(t.Context()); codeOf(err) != relayv1.ErrorCode_ERROR_CODE_FORBIDDEN {
		t.Fatalf("a hub's delete_account: %v, want FORBIDDEN", err)
	}
	if _, err := store.C.Do(t.Context(), phoneState); err != nil {
		t.Fatalf("the phone after a hub's try: %v", err)
	}

	if err := store.C.DeleteAccount(t.Context()); err != nil {
		t.Fatalf("delete_account: %v", err)
	}
	// A repeat by the marked phone is refused, as the worker's refuseDeleted does.
	if err := store.C.DeleteAccount(t.Context()); codeOf(err) != relayv1.ErrorCode_ERROR_CODE_ACCOUNT_DELETED {
		t.Fatalf("a repeated delete_account: %v, want ACCOUNT_DELETED", err)
	}
	if st, err := h.tr.AccountState(t.Context()); err != nil || len(st.GetPhones()) != 1 || st.GetPhones()[0].GetPaying() {
		t.Fatalf("the hub's account state inside the window: %v, %v (the slot stays, not paying)", st, err)
	}
	if _, err := store.C.Do(t.Context(), phoneState); codeOf(err) != relayv1.ErrorCode_ERROR_CODE_ACCOUNT_DELETED {
		t.Fatalf("a deleted phone's op: %v, want ACCOUNT_DELETED", err)
	}
	if err := store.C.Login(t.Context()); codeOf(err) != relayv1.ErrorCode_ERROR_CODE_ACCOUNT_DELETED {
		t.Fatalf("a deleted phone's login challenge: %v, want ACCOUNT_DELETED", err)
	}

	srv.EndReadWindow(store.C.DeviceID())
	if st, err := h.tr.AccountState(t.Context()); err != nil || len(st.GetPhones()) != 0 {
		t.Fatalf("the hub's account state after the window: %v, %v", st, err)
	}
}

// A second Hold of an op while one is active is a test bug (the first gate
// would be lost with its parked request): it panics.
func TestHoldTwicePanics(t *testing.T) {
	srv := relaytest.Start(t)
	release := srv.Hold("changes")
	defer release()
	defer func() {
		if recover() == nil {
			t.Fatal("a second Hold(changes) did not panic")
		}
	}()
	srv.Hold("changes")
}
