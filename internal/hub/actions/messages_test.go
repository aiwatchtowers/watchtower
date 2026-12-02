package actions

import (
	"testing"
	"time"

	"watchtower/internal/hub/secure"
	"watchtower/internal/hub/wire"
)

// #2570: every failed or expired echo the lane writes itself carries a
// sentence, so the phone never shows its "(no message)" placeholder.
func TestEveryFailedOrExpiredOutcomeCarriesAMessage(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	device := secure.ID{1}
	deviceID := device.String()
	b := mailbox{id: device}
	p := &Processor{}
	request := func(kind string, age time.Duration) wire.ActionRequest {
		return wire.ActionRequest{Kind: kind, DeviceID: &deviceID, CreatedAt: wire.Time{Time: now.Add(-age)}}
	}
	registered := registration{opts: KindOptions{MaxAge: time.Hour}}
	gate := func(a wire.ActionRequest, reg registration, ok bool) Outcome {
		out, _ := p.gate(b, a, reg, ok, now)
		return out
	}
	cases := map[string]Outcome{
		"gate: past its window":       gate(request("target_status", 2*time.Hour), registered, true),
		"gate: dated ahead":           gate(request("target_status", -time.Hour), registered, true),
		"gate: not registered":        gate(request("no_such_kind", 0), registration{}, false),
		"gate: refused kind":          gate(request(firstRefusedKind(t), 0), registered, true),
		"gate: other device":          gate(wire.ActionRequest{Kind: "target_status", CreatedAt: wire.Time{Time: now}}, registered, true),
		"normalize: unknown status":   normalize(Outcome{Status: "bogus"}),
		"normalize: no status":        normalize(Outcome{}),
		"unencodable handler result":  unencodable(device),
		"failed with no message":      failed(reasonWriteFailed, ""),
		"failed unsupported, no text": failed(reasonUnsupported, ""),
		"failed unknown, no text":     failed(reasonOutcomeUnknown, ""),
	}
	for name, out := range cases {
		if out.Status != wire.StatusFailed && out.Status != wire.StatusExpired {
			t.Fatalf("%s: status = %q, want failed or expired", name, out.Status)
		}
		if out.Message == "" {
			t.Errorf("%s: %s/%s carries no message", name, out.Status, out.Reason)
		}
	}
}

// TestFallbackMessagesMatchThePhone pins FallbackMessage's sentences. The
// phone words the same reasons itself for an echo without a message
// (ActionReason.failureText in
// WatchtowerKit/Sources/WatchtowerSync/Replica/ReplicaStore+PendingActions.swift):
// change both together.
func TestFallbackMessagesMatchThePhone(t *testing.T) {
	for reason, want := range map[string]string{
		reasonExpired:        "Your tower did not get this in time — send it again",
		reasonUnsupported:    "Your tower's Watchtower can't do this yet — update it",
		ReasonNotSupported:   "Your tower can't do this from the phone",
		reasonWriteFailed:    "Your tower could not save this",
		reasonOutcomeUnknown: "Your tower may have done this — check it there",
		"not_found":          "Your tower refused this",
	} {
		if got := FallbackMessage(reason); got != want {
			t.Errorf("FallbackMessage(%q) = %q, want %q", reason, got, want)
		}
	}
}

// wantEchoMessage fails t unless e carries msg.
func wantEchoMessage(t *testing.T, e wire.ActionRequest, msg string) {
	t.Helper()
	if e.ErrorMessage == nil || *e.ErrorMessage != msg {
		got := "<none>"
		if e.ErrorMessage != nil {
			got = *e.ErrorMessage
		}
		t.Fatalf("echo message = %q, want %q", got, msg)
	}
}

func firstRefusedKind(t *testing.T) string {
	t.Helper()
	if len(RefusedKinds) == 0 {
		t.Skip("no refused kinds")
	}
	return RefusedKinds[0]
}
