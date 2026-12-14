package harness

import (
	"sync/atomic"
	"testing"
)

// fakePresenter is a test module with the Presenter facet; it counts the
// reads of its Presentation.
type fakePresenter struct {
	fake
	classes map[string]string
	reads   *atomic.Int32
}

func (f fakePresenter) Presentation() Presentation {
	f.reads.Add(1)
	return Presentation{ToolClasses: f.classes}
}

// The tool-class map is built once per registry state: many reads call
// each module's Presentation once, and a change to the registry rebuilds it.
func TestToolClassesBuiltOncePerRegistryState(t *testing.T) {
	r := &registry{}
	var reads atomic.Int32
	r.register(fakePresenter{fake: fake{id: "alpha"}, classes: map[string]string{"alpha_call": "connector_call"}, reads: &reads})
	for range 5 {
		if got := classOf(r, "alpha_call"); got != "connector_call" {
			t.Fatalf("classOf = %q", got)
		}
	}
	if n := reads.Load(); n != 1 {
		t.Fatalf("Presentation read %d times, want 1", n)
	}

	var beta atomic.Int32
	r.register(fakePresenter{fake: fake{id: "beta"}, classes: map[string]string{"beta_call": "connector_call"}, reads: &beta})
	if got := toolNames(r, "connector_call"); len(got) != 2 {
		t.Fatalf("after a register: names %v, want both", got)
	}
	r.unregister("beta")
	if got := classOf(r, "beta_call"); got != "" {
		t.Fatalf("after unregister: classOf(beta_call) = %q, want \"\"", got)
	}
	if n := reads.Load(); n != 3 {
		t.Fatalf("Presentation read %d times, want one per registry state (3)", n)
	}
}
