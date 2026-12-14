package devpack

import (
	"strings"
	"sync"
	"testing"

	"watchtower/internal/harness"
	"watchtower/internal/sessionagent"
)

// fakeWorkbenchHooks is a module's hook table for the registry's failure
// paths; its rows never reach the program's registry.
type fakeWorkbenchHooks struct{}

func (fakeWorkbenchHooks) HookSpecs() []sessionagent.HookSpec { return nil }

// panicText runs f and returns what it panicked with, "" when it did not.
func panicText(t *testing.T, f func()) (msg string) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			if err, ok := r.(error); ok {
				msg = err.Error()
			} else {
				msg, _ = r.(string)
			}
		}
	}()
	f()
	return ""
}

// TestWorkbenchHooks_NoneRegisteredPanics: a binary or test where no module
// called UseWorkbenchHooks gets a panic naming the missing registration on
// first use, and the same panic on the next one — never an empty install.
func TestWorkbenchHooks_NoneRegisteredPanics(t *testing.T) {
	r := newWorkbenchHookRegistry()
	for i := range 2 {
		msg := panicText(t, func() { r.spec() })
		if !strings.Contains(msg, "no module called UseWorkbenchHooks") {
			t.Fatalf("use %d: panic = %q, want the missing registration named", i+1, msg)
		}
	}
}

// TestWorkbenchHooks_SecondRegistrationPanics: a second module registering
// panics naming both ids, and the first registration stays.
func TestWorkbenchHooks_SecondRegistrationPanics(t *testing.T) {
	r := newWorkbenchHookRegistry()
	r.use("first-agent", fakeWorkbenchHooks{})
	msg := panicText(t, func() { r.use("second-agent", fakeWorkbenchHooks{}) })
	if !strings.Contains(msg, `"first-agent"`) || !strings.Contains(msg, `"second-agent"`) {
		t.Fatalf("panic = %q, want both ids named", msg)
	}
	if r.id != "first-agent" {
		t.Fatalf("registration = %q after the refused second one, want first-agent", r.id)
	}
}

// TestWorkbenchHooks_UnknownRowPanicsNamingTheModule: a module whose rows lack
// a hook the install needs is a programming error naming the module's id.
func TestWorkbenchHooks_UnknownRowPanicsNamingTheModule(t *testing.T) {
	r := newWorkbenchHookRegistry()
	r.use(WorkbenchAgent(), fakeWorkbenchHooks{})
	msg := panicText(t, func() { r.spec() })
	if !strings.Contains(msg, `"`+string(WorkbenchAgent())+`"`) || !strings.Contains(msg, "SessionStart hook running workbench brief --workbench") {
		t.Fatalf("panic = %q, want the module id and the missing row named", msg)
	}
}

// TestWorkbenchHooks_UnregisteredModulePanics: a registration whose id the
// harness registry does not know cannot map its lines to generic hooks.
func TestWorkbenchHooks_UnregisteredModulePanics(t *testing.T) {
	r := newWorkbenchHookRegistry()
	r.use(harness.ID("no-such-agent"), fakeWorkbenchHooks{})
	if msg := panicText(t, func() { r.spec() }); !strings.Contains(msg, `"no-such-agent"`) {
		t.Fatalf("panic = %q, want the id named", msg)
	}
}

// TestWorkbenchHooks_ConcurrentFirstUseBuildsOnce: first use from many
// goroutines builds one table that all of them see (run under -race).
func TestWorkbenchHooks_ConcurrentFirstUseBuildsOnce(t *testing.T) {
	r := newWorkbenchHookRegistry()
	r.use(WorkbenchAgent(), workbenchHooks.hooks)
	const n = 8
	got := make([]*hookTable, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() { got[i] = r.spec() })
	}
	wg.Wait()
	for i, tb := range got {
		if tb != got[0] {
			t.Fatalf("goroutine %d saw table %p, goroutine 0 saw %p", i, tb, got[0])
		}
	}
	if got[0].sessionStartSpec != hookSpecs().sessionStartSpec || len(got[0].ownedHookSpecs) != len(hookSpecs().ownedHookSpecs) {
		t.Fatal("the rebuilt table differs from the program's")
	}
}

// TestWorkbenchHooks_NilRegistrationPanics: a registration with an empty id
// panics and records nothing; one with no hooks panics naming the id, and a second registration after it still panics
// naming both ids.
func TestWorkbenchHooks_NilRegistrationPanics(t *testing.T) {
	r := newWorkbenchHookRegistry()
	if msg := panicText(t, func() { r.use("", fakeWorkbenchHooks{}) }); !strings.Contains(msg, "UseWorkbenchHooks with an empty id") {
		t.Fatalf("panic = %q, want the empty id refused", msg)
	}
	if msg := panicText(t, func() { r.use("first-agent", nil) }); !strings.Contains(msg, `"first-agent"`) || !strings.Contains(msg, "no hooks") {
		t.Fatalf("panic = %q, want the id and the missing hooks named", msg)
	}
	msg := panicText(t, func() { r.use("second-agent", fakeWorkbenchHooks{}) })
	if !strings.Contains(msg, `"first-agent"`) || !strings.Contains(msg, `"second-agent"`) {
		t.Fatalf("panic = %q, want both ids named", msg)
	}
}

// TestWorkbenchHooks_RegistrationAfterBuildPanics: a registration after the
// table was built — successfully or not — would be ignored by the cached
// table, so it panics naming the id.
func TestWorkbenchHooks_RegistrationAfterBuildPanics(t *testing.T) {
	built := newWorkbenchHookRegistry()
	built.use(WorkbenchAgent(), workbenchHooks.hooks)
	built.spec()
	failed := newWorkbenchHookRegistry()
	panicText(t, func() { failed.spec() })
	for name, c := range map[string]struct {
		r    *workbenchHookRegistry
		want string
	}{
		"built":        {built, `UseWorkbenchHooks("late-agent") after the hook table was built for "` + string(WorkbenchAgent()) + `"`},
		"failed build": {failed, `UseWorkbenchHooks("late-agent") after the hook table was built`},
	} {
		msg := panicText(t, func() { c.r.use("late-agent", fakeWorkbenchHooks{}) })
		if !strings.Contains(msg, c.want) {
			t.Errorf("%s: panic = %q, want %q", name, msg, c.want)
		}
	}
}
