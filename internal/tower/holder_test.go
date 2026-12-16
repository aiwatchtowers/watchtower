package tower

import (
	"context"
	"encoding/json"
	"testing"

	"watchtower/internal/tower/api"
)

// holderFixture registers test.replicated (a guarded insert) and test.rep_once
// (a non-idempotent one), both Spec.Replicated, under a Holder the test sets.
func holderFixture(t *testing.T) (*fixture, *bool) {
	t.Helper()
	held := true
	f := newFixtureWith(t, func(r *Registry, o *Options) {
		o.Holder = func() bool { return held }
		g := r.cmds["test.guarded"]
		g.Spec.Replicated = true
		g.Name = "test.replicated"
		r.cmds["test.replicated"] = g
		once := r.cmds["test.once"]
		once.Spec.Replicated = true
		once.Name = "test.rep_once"
		r.cmds["test.rep_once"] = once
	})
	return f, &held
}

func (f *fixture) callFrom(transport, command string, params any) api.Response {
	f.t.Helper()
	raw, err := json.Marshal(params)
	if err != nil {
		f.t.Fatal(err)
	}
	return f.tower.Call(context.Background(), api.Request{V: api.EnvelopeVersion, ID: "c1", Command: command, Params: raw},
		Origin{Transport: transport})
}

// TestAOHTowerRefusesActAfterLeaseExpiry (AOH Review Focus 1, spec P1): a
// replicated write from the hub on a host whose lease has run out is
// refused not_holder and writes nothing, no ledger row either (a resend
// here after the lease comes back runs it); the lease lost between the
// call's start and its write transaction is refused inside the
// transaction; the Mac's socket call is not checked (P17).
func TestAOHTowerRefusesActAfterLeaseExpiry(t *testing.T) {
	for _, cmd := range []string{"test.replicated", "test.rep_once"} {
		t.Run(cmd, func(t *testing.T) {
			f, held := holderFixture(t)
			*held = false
			r := f.callFrom("hub", cmd, write("h1", "a"))
			wantStatus(t, r, api.StatusRefused)
			if r.Refusal.Code != api.CodeNotHolder {
				t.Fatalf("refusal %+v, want not_holder", r.Refusal)
			}
			if f.rows() != 0 || f.ledger("h1") != nil {
				t.Fatalf("rows=%d ledger=%+v, want nothing written", f.rows(), f.ledger("h1"))
			}
			// The lease is back: the same id runs.
			*held = true
			wantStatus(t, f.callFrom("hub", cmd, write("h1", "a")), api.StatusOK)
			if f.rows() != 1 {
				t.Fatalf("rows=%d after the lease came back", f.rows())
			}
			// The socket is never asked.
			*held = false
			wantStatus(t, f.callFrom("socket", cmd, write("s1", "b")), api.StatusOK)
			if f.rows() != 2 {
				t.Fatalf("rows=%d, want the socket's write", f.rows())
			}
		})
	}
	for _, cmd := range []string{"test.replicated", "test.rep_once"} {
		t.Run("lost before the write transaction/"+cmd, func(t *testing.T) {
			f, held := holderFixture(t)
			f.beforeWrite = func() { *held = false }
			r := f.callFrom("hub", cmd, write("h2", "a"))
			wantStatus(t, r, api.StatusRefused)
			if r.Refusal.Code != api.CodeNotHolder || f.rows() != 0 || f.ledger("h2") != nil {
				t.Fatalf("refusal %+v rows=%d ledger=%+v", r.Refusal, f.rows(), f.ledger("h2"))
			}
			// No refusal is kept for the id (a non-guarded command's begun
			// row is dropped): once the lease is back the resend runs.
			f.beforeWrite = nil
			*held = true
			wantStatus(t, f.callFrom("hub", cmd, write("h2", "a")), api.StatusOK)
			if f.rows() != 1 {
				t.Fatalf("rows=%d after the resend", f.rows())
			}
		})
	}
	t.Run("not replicated", func(t *testing.T) {
		f, held := holderFixture(t)
		*held = false
		wantStatus(t, f.callFrom("hub", "test.guarded", write("h3", "a")), api.StatusOK)
	})
}
