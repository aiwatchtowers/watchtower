package tower

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"watchtower/internal/tower/api"
)

// holderFixture registers test.replicated (a guarded insert) and test.rep_once
// (a non-idempotent one), both Spec.Replicated, under a Holder the test sets.
func holderFixture(t *testing.T) (*fixture, *bool) {
	t.Helper()
	held := true
	var f *fixture
	f = newFixtureWith(t, func(r *Registry, o *Options) {
		o.Holder = func() bool { return held }
		g := r.cmds["test.guarded"]
		g.Spec.Replicated = true
		g.Spec.PressKeyFor = testPressKey
		g.Name = "test.replicated"
		r.cmds["test.replicated"] = g
		once := r.cmds["test.once"]
		once.Spec.Replicated = true
		once.Spec.PressKeyFor = testPressKey
		once.Name = "test.rep_once"
		r.cmds["test.rep_once"] = once
		// A guarded replicated command whose handler writes on its own
		// handle and never calls Write (inbox.act's reminder verbs, a
		// reply proposal).
		Register(r, "test.rep_nowrite", func(ctx context.Context, c *Ctx, p testParams) (testResult, error) {
			f.ran("test.rep_nowrite")
			if f.beforeWrite != nil {
				f.beforeWrite()
			}
			out, err := c.DB.ExecContext(ctx, `INSERT INTO test_rows (note) VALUES (?)`, p.Note)
			if err != nil {
				return testResult{}, err
			}
			id, err := out.LastInsertId()
			return testResult{RowID: id, Note: p.Note}, err
		}, Spec{Idempotent: true, Replicated: true, PressKeyFor: testPressKey, ChangeTables: []string{"test_rows"}})
	})
	return f, &held
}

// testPressKey is the replicated test commands' Spec.PressKeyFor: the
// target and verb of testParams.
func testPressKey(params json.RawMessage) (target, verb string, err error) {
	var p testParams
	if err := json.Unmarshal(params, &p); err != nil {
		return "", "", err
	}
	return p.Target, p.Verb, nil
}

// pressFrom calls command from transport as the phone's press pressID
// delivered under requestID, on target "x" with verb "done".
func (f *fixture) pressFrom(transport, command, requestID, pressID, note string) api.Response {
	f.t.Helper()
	p := write(requestID, note)
	p.PressID, p.Target, p.Verb = pressID, "x", "done"
	return f.callFrom(transport, command, p)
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

// TestAOHTowerLocalCallSkipsTheLease (owner ask #2728): a replicated call
// from the hub that Spec.LocalFor finds writes only never-journalled rows
// runs on a host without the lease, its write's re-check included; any
// other call of the same command is still refused not_holder with nothing
// written; a LocalFor error fails the call before it runs.
func TestAOHTowerLocalCallSkipsTheLease(t *testing.T) {
	for _, cmd := range []string{"test.replicated", "test.rep_once"} {
		t.Run(cmd, func(t *testing.T) {
			f, held := holderFixture(t)
			c := f.tower.opts.Registry.cmds[cmd]
			c.Spec.LocalFor = func(_ context.Context, _ *Ctx, params json.RawMessage) (bool, error) {
				var p testParams
				if err := json.Unmarshal(params, &p); err != nil {
					return false, err
				}
				if p.Note == "broken" {
					return false, errors.New("reading the row failed")
				}
				return p.Note == "local", nil
			}
			f.tower.opts.Registry.cmds[cmd] = c
			*held = false
			f.beforeWrite = func() { *held = false }

			wantStatus(t, f.callFrom("hub", cmd, write("l1", "local")), api.StatusOK)
			if f.rows() != 1 {
				t.Fatalf("rows=%d, want the local call's write", f.rows())
			}
			r := f.callFrom("hub", cmd, write("l2", "shared"))
			if r.Status != api.StatusRefused || r.Refusal.Code != api.CodeNotHolder || f.rows() != 1 || f.ledger("l2") != nil {
				t.Fatalf("status %s refusal %+v rows=%d ledger=%+v", r.Status, r.Refusal, f.rows(), f.ledger("l2"))
			}
			if r := f.callFrom("hub", cmd, write("l3", "broken")); r.Status == api.StatusOK || f.rows() != 1 {
				t.Fatalf("status %s rows=%d: a LocalFor error ran the call", r.Status, f.rows())
			}
		})
	}
}
