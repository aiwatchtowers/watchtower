package all

import (
	"errors"
	"testing"

	"watchtower/internal/harness"
)

// capsOverride is a registered session agent under another id with its
// AppSessionID capability set by the test: the kind check follows the
// capability, never the module's name.
type capsOverride struct {
	harness.Harness
	harness.SessionAgent
	id    harness.ID
	appID bool
}

func (c capsOverride) ID() harness.ID { return c.id }
func (c capsOverride) Caps() harness.Caps {
	session := c.Harness.Caps().Session
	session.AppSessionID = c.appID
	session.NativeRoute = "" // the fake implements no NativeLines
	return harness.Caps{Session: session}
}

// TestValidKind_AppSessionIDByCapability: a row of a harness whose session
// id the app chooses is refused without the id and accepted with it; a
// harness without the capability is accepted either way; shell needs none.
// Two fake modules built over one real session agent differ only in the
// capability, so the answer cannot come from a name.
func TestValidKind_AppSessionIDByCapability(t *testing.T) {
	var base harness.Harness
	for _, h := range harness.All() {
		if _, ok := harness.As[harness.SessionAgent](h); ok {
			base = h
			break
		}
	}
	if base == nil {
		t.Fatal("no registered session agent")
	}
	agent, _ := harness.As[harness.SessionAgent](base)
	for _, c := range []struct {
		id    harness.ID
		appID bool
	}{{"fake-app-id", true}, {"fake-own-id", false}} {
		unregister := harness.RegisterTemporary(capsOverride{Harness: base, SessionAgent: agent, id: c.id, appID: c.appID})
		t.Cleanup(unregister)
	}

	if err := validKind("fake-app-id", ""); !errors.Is(err, errAppSessionIDMissing) {
		t.Errorf("app-chosen id missing: err = %v, want errAppSessionIDMissing", err)
	}
	if err := validKind("fake-app-id", "s-1"); err != nil {
		t.Errorf("app-chosen id given: %v", err)
	}
	if err := validKind("fake-own-id", ""); err != nil {
		t.Errorf("agent-minted id not yet known: %v", err)
	}
	if err := validKind(shellKind, ""); err != nil {
		t.Errorf("shell: %v", err)
	}
	// Every real module answers by its own capability.
	for _, h := range harness.With[harness.SessionAgent]() {
		err := validKind(string(h.ID()), "")
		if want := h.Caps().Session.AppSessionID; (err != nil) != want {
			t.Errorf("%s with no id: err = %v, AppSessionID = %v", h.ID(), err, want)
		}
	}
}

// TestCopilotKindAccepted: copilot's session agent (plan
// 2026-12-14-copilot-harness, Task C2) makes kind copilot a valid
// terminal_sessions row kind.
func TestCopilotKindAccepted(t *testing.T) {
	if _, err := harness.Lookup("copilot"); err != nil {
		t.Fatal(err)
	}
	if err := validKind("copilot", "s-1"); err != nil {
		t.Fatalf("validKind(copilot, s-1) = %v, want nil", err)
	}
	// The app chooses copilot's session id (--session-id), so a row
	// without one is refused like every AppSessionID agent's.
	if err := validKind("copilot", ""); err == nil {
		t.Fatal(`validKind(copilot, "") = nil, want a refusal`)
	}
}

// TestAgyKindAccepted: agy makes its own conversation id, so a row is valid
// before that id is known.
func TestAgyKindAccepted(t *testing.T) {
	for _, id := range []string{"", "s-1"} {
		if err := validKind("agy", id); err != nil {
			t.Errorf("validKind(agy, %q) = %v, want nil", id, err)
		}
	}
}
