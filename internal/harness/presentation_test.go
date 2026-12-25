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
	dirs    []string
	reads   *atomic.Int32
}

func (f fakePresenter) Presentation() Presentation {
	f.reads.Add(1)
	p := Presentation{ToolClasses: f.classes}
	if f.dirs != nil {
		p.Session = &SessionProfile{SettingsDirs: f.dirs}
	}
	return p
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

// The settings-directory set is built once per registry state too: a guarded
// walk asks it for every entry, and a module that comes or goes is seen.
func TestSettingsDirsBuiltOncePerRegistryState(t *testing.T) {
	r := &registry{}
	var alpha, beta atomic.Int32
	r.register(fakePresenter{fake: fake{id: "alpha"}, dirs: []string{".alpha", ".Shared"}, reads: &alpha})
	for range 5 {
		if !isSettingsDir(r, ".alpha") || !isSettingsDir(r, ".SHARED") || isSettingsDir(r, ".beta") {
			t.Fatal("want alpha's directories, whatever the case, and no other")
		}
	}
	if n := alpha.Load(); n != 1 {
		t.Fatalf("Presentation read %d times, want 1", n)
	}
	r.register(fakePresenter{fake: fake{id: "beta"}, dirs: []string{".beta"}, reads: &beta})
	if !isSettingsDir(r, ".beta") {
		t.Fatal("after a register: .beta is not known")
	}
	r.unregister("beta")
	if isSettingsDir(r, ".beta") {
		t.Fatal("after unregister: .beta is still known")
	}
	if n := alpha.Load(); n != 3 {
		t.Fatalf("Presentation read %d times, want one per registry state (3)", n)
	}
}

// The connector call a chat's assistant-connector gate records is the tool
// the module with assistant connectors declares, never another module's
// connector name; no such module, or two, is an error.
func TestAssistantConnectorCallTool(t *testing.T) {
	var reads atomic.Int32
	r := &registry{}
	if _, err := assistantConnectorCallTool(r); err == nil {
		t.Fatal("no module: want an error")
	}
	r.register(fakePresenter{fake: fake{id: "other"}, classes: map[string]string{"other_call": ToolClassConnectorCall}, reads: &reads})
	r.register(fakePresenter{fake: fake{id: "owner", caps: Caps{AssistantConnectors: true}},
		classes: map[string]string{"owner_call": ToolClassConnectorCall, "plain": ""}, reads: &reads})
	got, err := assistantConnectorCallTool(r)
	if err != nil || got != "owner_call" {
		t.Fatalf("assistantConnectorCallTool = %q, %v; want owner_call", got, err)
	}
	r.register(fakePresenter{fake: fake{id: "second", caps: Caps{AssistantConnectors: true}},
		classes: map[string]string{"second_call": ToolClassConnectorCall}, reads: &reads})
	if _, err := assistantConnectorCallTool(r); err == nil {
		t.Fatal("two modules with assistant connectors: want an error")
	}
}
