package hub

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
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

// TestOrchestratorRunner_HubTurnIsNeverMac: a turn the hub runs for a
// Watchman goal chat (spec 2026-12-13-watchman-chat-session-control §4; the
// project console it was written for went in #3058) is always a phone turn, with the device's grants as the
// child starts — all sixteen combinations of the four device bits, against a
// computed expectation (start_sessions needs the owner's grant, the device's
// allow and typing) — and the phone's send time; never mac. An unreadable
// record starts nothing (TestOrchestratorRunner_UnreadableDeviceStartsNothing).
func TestOrchestratorRunner_HubTurnIsNeverMac(t *testing.T) {
	sent := time.Date(2026, 12, 1, 9, 12, 0, 900_000_000, time.FixedZone("x", 3*3600))
	type tc struct {
		name    string
		devices deviceReader
		want    string // "" = no --turn-grants
	}
	var cases []tc
	for bits := range 16 {
		d := state.Device{ChatAllowed: true, TypingAllowed: bits&1 != 0, StartSessionsAllowed: bits&2 != 0,
			StartSessionsGranted: bits&4 != 0, PermissionsAllowed: bits&8 != 0}
		var want []string
		if d.TypingAllowed {
			want = append(want, "typing")
		}
		if d.TypingAllowed && d.StartSessionsAllowed && d.StartSessionsGranted {
			want = append(want, "start_sessions")
		}
		if d.PermissionsAllowed {
			want = append(want, "permissions")
		}
		if len(want) == 0 {
			want = []string{"none"}
		}
		cases = append(cases, tc{fmt.Sprintf("bits %04b", bits), fakeDevices{linked: true, d: d}, strings.Join(want, ",")})
	}
	cases = append(cases, tc{"no reader", nil, ""})
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			g := newTuneRunnerRig(t)
			g.r.c.Devices = c.devices
			cmd, _, err := g.r.command(handlers.TuneTurn{ConversationID: 5, ContextType: "watchman_goal", ContextID: "31",
				TurnID: "hub-K", Text: "x", Device: "dev-1", SentAt: sent})
			if err != nil {
				t.Fatal(err)
			}
			if origin, _ := flagValue(cmd.Args, "--turn-origin"); origin != "phone" {
				t.Fatalf("--turn-origin %q, want phone; argv %q", origin, cmd.Args)
			}
			if slices.Contains(cmd.Args, "mac") {
				t.Fatalf("a hub turn names the Mac: %q", cmd.Args)
			}
			grants, ok := flagValue(cmd.Args, "--turn-grants")
			if c.want == "" && ok || c.want != "" && grants != c.want {
				t.Fatalf("--turn-grants %q (present %v), want %q", grants, ok, c.want)
			}
			if at, _ := flagValue(cmd.Args, "--turn-sent-at"); at != "2026-12-01T06:12:00.9Z" { // the fraction kept: a cut one ages the turn
				t.Fatalf("--turn-sent-at %q", at)
			}
		})
	}
	// The Inbox Tune chat carries no access flags.
	g := newTuneRunnerRig(t)
	cmd, _, err := g.r.command(handlers.TuneTurn{ConversationID: 6, ContextType: "inbox_tuning", ContextID: "3", TurnID: "hub-T",
		Text: "x", Device: "dev-1", SentAt: sent})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"--turn-origin", "--turn-grants", "--turn-sent-at"} {
		if slices.Contains(cmd.Args, f) {
			t.Fatalf("an inbox_tuning turn carries %s: %q", f, cmd.Args)
		}
	}
}

// TestOrchestratorRunner_RevokedChatIsRefusedAtSpawn: the device record is
// read again at the spawn, so a phone unlinked, or whose Chat the owner
// turned off, while its turn waited is refused (handlers.ErrTuneNotAllowed)
// and no child is taken or forked — even with every other grant on. An
// unlinked phone is told apart (handlers.ErrTuneUnlinked): its next step is
// to link it again, not a grant.
func TestOrchestratorRunner_RevokedChatIsRefusedAtSpawn(t *testing.T) {
	all := state.Device{TypingAllowed: true, StartSessionsAllowed: true, StartSessionsGranted: true, PermissionsAllowed: true}
	chatOn := all
	chatOn.ChatAllowed = true
	for _, c := range []struct {
		name    string
		devices deviceReader
		want    error
	}{
		{"unlinked", fakeDevices{d: chatOn}, handlers.ErrTuneUnlinked},
		{"chat off", fakeDevices{linked: true, d: all}, handlers.ErrTuneNotAllowed},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := newTuneRunnerRig(t)
			g.r.c.Devices = c.devices
			forked := false
			g.r.beforeFork = func() { forked = true }
			_, err := g.r.Start(context.Background(), handlers.TuneTurn{ConversationID: 5, ContextType: "watchman_goal",
				ContextID: "31", TurnID: "hub-K", Text: "x", Device: "dev-1", SentAt: time.Now()})
			if !errors.Is(err, c.want) {
				t.Fatalf("Start = %v, want %v", err, c.want)
			}
			if forked || len(g.r.children) != 0 {
				t.Fatalf("a refused turn took a slot (forked %v, %d children)", forked, len(g.r.children))
			}
		})
	}
}

// TestOrchestratorRunner_UnreadableDeviceStartsNothing: while the device
// record cannot be read nobody knows whether the phone is still linked or may
// chat, so no child starts, and the refusal is neither of the two that end the
// message: the queue tries it again. The next start, the record readable,
// runs.
func TestOrchestratorRunner_UnreadableDeviceStartsNothing(t *testing.T) {
	broken := errors.New("disk I/O error")
	g := newTuneRunnerRig(t)
	g.r.c.Devices = fakeDevices{err: broken}
	forked := false
	g.r.beforeFork = func() { forked = true }
	turn := handlers.TuneTurn{ConversationID: 5, ContextType: "watchman_goal", ContextID: "31", TurnID: "hub-K", Text: "x",
		Device: "dev-1", SentAt: time.Now()}
	_, err := g.r.Start(context.Background(), turn)
	if !errors.Is(err, broken) || errors.Is(err, handlers.ErrTuneUnlinked) || errors.Is(err, handlers.ErrTuneNotAllowed) {
		t.Fatalf("Start = %v, want the read's error", err)
	}
	if forked || len(g.r.children) != 0 {
		t.Fatalf("a refused turn took a slot (forked %v, %d children)", forked, len(g.r.children))
	}
	g.r.c.Devices = fakeDevices{linked: true, d: state.Device{ChatAllowed: true}}
	if _, _, err := g.r.command(turn); err != nil {
		t.Fatalf("the record is readable again: %v", err)
	}
}
