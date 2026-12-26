package automations

import (
	"errors"
	"testing"

	"watchtower/internal/db"
)

// TestAOHEffectFenceNilWithoutLink: a run on an install with no always-on
// hub link (the lease held at epoch 0) gets no Binding.Fence, so its
// end writes stay autocommit as without the feature; a workbench recipe's
// run gets none either; a linked run's fence refuses once the lease moves.
func TestAOHEffectFenceNilWithoutLink(t *testing.T) {
	lease := HostLease{Held: true}
	e := NewExecutor(nil, Backends{}, ExecutorOptions{LeaseNow: func() HostLease { return lease }})
	personal := &db.Automation{Scope: string(ScopePersonal)}
	workbench := &db.Automation{Scope: string(ScopeWorkbench)}

	if e.effectFence(personal, claimKind{}) != nil {
		t.Fatal("unlinked install: want no fence")
	}
	lease = HostLease{Held: true, Epoch: 3}
	if e.effectFence(workbench, claimKind{epoch: 3}) != nil {
		t.Fatal("workbench recipe: want no fence")
	}
	fence := e.effectFence(personal, claimKind{epoch: 3})
	if fence == nil {
		t.Fatal("linked install: want a fence")
	}
	if err := fence(); err != nil {
		t.Fatalf("held at the claim's epoch: %v", err)
	}
	lease = HostLease{Held: true, Epoch: 4}
	if err := fence(); !errors.Is(err, errLeaseMoved) {
		t.Fatalf("lease moved: got %v, want errLeaseMoved", err)
	}
}
