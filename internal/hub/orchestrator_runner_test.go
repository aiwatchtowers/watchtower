package hub

import (
	"errors"
	"slices"
	"testing"
	"time"

	"watchtower/internal/hub/actions/handlers"
	"watchtower/internal/hub/state"
)

// fakeDevices is a deviceReader over one device record.
type fakeDevices struct {
	d      state.Device
	linked bool
	err    error
}

func (f fakeDevices) Device(string) (state.Device, bool, error) { return f.d, f.linked, f.err }

// flagValue is the value after flag in argv, and whether flag is there.
func flagValue(argv []string, flag string) (string, bool) {
	i := slices.Index(argv, flag)
	if i < 0 || i+1 >= len(argv) {
		return "", false
	}
	return argv[i+1], true
}

// TestOrchestratorRunner_HubTurnIsNeverMac: a turn the hub runs for the
// orchestrator chat is always a phone turn, with the device's grants as the
// child starts (every combination, a missing device as none, an unreadable
// record as no --turn-grants at all, which the binding reads as read-only)
// and the phone's send time; never mac.
func TestOrchestratorRunner_HubTurnIsNeverMac(t *testing.T) {
	sent := time.Date(2026, 12, 1, 9, 12, 0, 0, time.FixedZone("x", 3*3600))
	cases := []struct {
		name    string
		devices deviceReader
		want    string // "" = no --turn-grants
	}{
		{"nothing granted", fakeDevices{linked: true}, "none"},
		{"typing", fakeDevices{linked: true, d: state.Device{TypingAllowed: true}}, "typing"},
		{"permissions", fakeDevices{linked: true, d: state.Device{PermissionsAllowed: true}}, "permissions"},
		{"start sessions without typing", fakeDevices{linked: true, d: state.Device{StartSessionsAllowed: true, StartSessionsGranted: true}}, "none"},
		{"start sessions not granted", fakeDevices{linked: true, d: state.Device{TypingAllowed: true, StartSessionsAllowed: true}}, "typing"},
		{"start sessions not allowed", fakeDevices{linked: true, d: state.Device{TypingAllowed: true, StartSessionsGranted: true}}, "typing"},
		{"all", fakeDevices{linked: true, d: state.Device{TypingAllowed: true, StartSessionsAllowed: true, StartSessionsGranted: true, PermissionsAllowed: true}}, "typing,start_sessions,permissions"},
		{"unlinked keeps no grant", fakeDevices{d: state.Device{TypingAllowed: true, PermissionsAllowed: true}}, "none"},
		{"read error", fakeDevices{err: errors.New("disk I/O error")}, ""},
		{"no reader", nil, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			g := newTuneRunnerRig(t)
			g.r.c.Devices = c.devices
			cmd, _, err := g.r.command(handlers.TuneTurn{ConversationID: 5, ContextType: "orchestrator", ContextID: "31",
				TurnID: "hub-K", Text: "x", Device: "dev-1", SentAt: sent})
			if err != nil {
				t.Fatal(err)
			}
			if origin, _ := flagValue(cmd.Args, "--turn-origin"); origin != "phone" {
				t.Fatalf("--turn-origin %q, want phone; argv %q", origin, cmd.Args)
			}
			grants, ok := flagValue(cmd.Args, "--turn-grants")
			if c.want == "" && ok || c.want != "" && grants != c.want {
				t.Fatalf("--turn-grants %q (present %v), want %q", grants, ok, c.want)
			}
			if at, _ := flagValue(cmd.Args, "--turn-sent-at"); at != "2026-12-01T06:12:00Z" {
				t.Fatalf("--turn-sent-at %q", at)
			}
		})
	}
	// Only the orchestrator chat carries the access flags.
	g := newTuneRunnerRig(t)
	g.r.c.Devices = fakeDevices{linked: true, d: state.Device{TypingAllowed: true}}
	cmd, _, err := g.r.command(handlers.TuneTurn{ConversationID: 5, ContextType: "watchman_goal", ContextID: "31", TurnID: "hub-K", Text: "x", SentAt: sent})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"--turn-origin", "--turn-grants", "--turn-sent-at"} {
		if slices.Contains(cmd.Args, f) {
			t.Fatalf("a watchman_goal turn carries %s: %q", f, cmd.Args)
		}
	}
}
