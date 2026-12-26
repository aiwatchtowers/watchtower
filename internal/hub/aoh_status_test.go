package hub

import (
	"crypto/ed25519"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"watchtower/internal/aoh/link"
	"watchtower/internal/hub/wire"
)

// linkedAOHDir is a hub dir with a finished link id (aoh.json).
func linkedAOHDir(t *testing.T, id string) string {
	t.Helper()
	return linkDir(t, link.State{WorkspaceLinkID: id, Role: link.RoleAOH})
}

// linkDir writes st (hub ids and the relay key filled in) as dir's link.
func linkDir(t *testing.T, st link.State) string {
	t.Helper()
	dir := t.TempDir()
	st.Version = 1
	st.Primary, st.AOH = link.HostKeys{HubID: "hub-mac"}, link.HostKeys{HubID: "hub-aoh"}
	st.PrimaryRelayAuthKey = make(ed25519.PublicKey, ed25519.PublicKeySize)
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, link.StateFileName), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestAOHSortReasons(t *testing.T) {
	got := SortAOHReasons([]string{"zzz_new", AOHReasonAccountUnmapped, "", AOHReasonFormatMismatch, AOHReasonAccountUnmapped, AOHReasonRelayUnavailable})
	want := []string{AOHReasonFormatMismatch, AOHReasonRelayUnavailable, AOHReasonAccountUnmapped, "zzz_new"}
	if !slices.Equal(got, want) {
		t.Fatalf("SortAOHReasons = %v, want %v", got, want)
	}
	if got := SortAOHReasons(nil); len(got) != 0 {
		t.Fatalf("nil = %v", got)
	}
}

// TestAOHHeartbeatReasonFreshOnly: the heartbeat's aoh_reason is the
// block's first reason while the block is fresh; no block, a healthy
// block, a block of another link (or no link), a damaged one or one a
// stopped runner left (older than
// aohReasonFresh) give "".
func TestAOHHeartbeatReasonFreshOnly(t *testing.T) {
	dir := linkedAOHDir(t, "link-1")
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	if got := aohHeartbeatReason(dir, now); got != "" {
		t.Fatalf("no block: %q", got)
	}
	write := func(reasons []string, asOf time.Time) {
		t.Helper()
		if err := WriteAOHStatus(dir, AOHStatus{WorkspaceLinkID: "link-1", Role: "aoh", Reasons: reasons, AsOf: asOf.Format(time.RFC3339)}); err != nil {
			t.Fatal(err)
		}
	}
	write(nil, now)
	if got := aohHeartbeatReason(dir, now); got != "" {
		t.Fatalf("healthy: %q", got)
	}
	write([]string{AOHReasonClockUnsynced, AOHReasonAccountUnmapped}, now.Add(-time.Minute))
	if got := aohHeartbeatReason(dir, now); got != AOHReasonClockUnsynced {
		t.Fatalf("fresh: %q", got)
	}
	if got := aohHeartbeatReason(t.TempDir(), now); got != "" {
		t.Fatalf("no link: %q", got)
	}
	if err := WriteAOHStatus(dir, AOHStatus{WorkspaceLinkID: "link-old", Reasons: []string{AOHReasonClockUnsynced}, AsOf: now.Format(time.RFC3339)}); err != nil {
		t.Fatal(err)
	}
	if got := aohHeartbeatReason(dir, now); got != "" {
		t.Fatalf("a block of another link: %q", got)
	}
	write([]string{AOHReasonClockUnsynced}, now.Add(-aohReasonFresh-time.Second))
	if got := aohHeartbeatReason(dir, now); got != "" {
		t.Fatalf("stale: %q", got)
	}
	if err := os.WriteFile(filepath.Join(dir, AOHStatusFileName), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := aohHeartbeatReason(dir, now); got != "" {
		t.Fatalf("damaged: %q", got)
	}
}

// TestAOHStatusRoundTripNeverNull: what WriteAOHStatus writes ReadAOHStatus
// reads back; reasons and stalled_accounts read as empty, never nil.
func TestAOHStatusRoundTripNeverNull(t *testing.T) {
	dir := t.TempDir()
	if _, ok, err := ReadAOHStatus(dir); ok || err != nil {
		t.Fatalf("no block: %v %v", ok, err)
	}
	in := AOHStatus{Role: "primary", Lease: AOHLease{State: AOHLeaseHeld, Holder: AOHHolderAOH, Epoch: 3, HandbackRequested: true},
		PeerName: "pi", PeerKind: AOHKindPi, LLMRoute: AOHLLMRoutePlan, AsOf: "2026-12-14T12:00:00Z"}
	if err := WriteAOHStatus(dir, in); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(filepath.Join(dir, AOHStatusFileName))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode: %v %v", fi, err)
	}
	got, ok, err := ReadAOHStatus(dir)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	if got.Reasons == nil || got.StalledAccounts == nil || got.Lease != in.Lease || got.PeerName != "pi" {
		t.Fatalf("read back %+v", got)
	}
}

// TestAOHIsLinkedAOH: only a finished link with the AOH role makes this hub
// the always-on host (its heartbeat restamps every 2 min).
func TestAOHIsLinkedAOH(t *testing.T) {
	if !isLinkedAOH(linkedAOHDir(t, "link-1")) {
		t.Fatal("a linked AOH")
	}
	if isLinkedAOH(t.TempDir()) {
		t.Fatal("no link")
	}
	if isLinkedAOH(linkDir(t, link.State{WorkspaceLinkID: "link-1", Role: link.RolePrimary})) {
		t.Fatal("the primary is no always-on host")
	}
	if isLinkedAOH(linkDir(t, link.State{WorkspaceLinkID: "link-1", Role: link.RoleAOH, Linking: "pending"})) {
		t.Fatal("a link still being made")
	}
	pending := linkDir(t, link.State{WorkspaceLinkID: "link-1", Role: link.RoleAOH, Linking: "pending"})
	if err := WriteAOHStatus(pending, AOHStatus{WorkspaceLinkID: "link-1", Reasons: []string{}}); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := ReadLinkedAOHStatus(pending); err != nil || ok {
		t.Fatalf("a block shown while the link is being made: ok=%v err=%v", ok, err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, link.StateFileName), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if isLinkedAOH(dir) {
		t.Fatal("a damaged link")
	}
}

// TestAOHHeartbeatLinkFromFinishedLink (Task 31): the heartbeat's aoh_link
// names the finished link's id, this host's role, its link host id and its
// peer's — the ids the lease record names holders by — so the phone pairs
// the two hubs it holds into one workspace. No link, a link under way or an
// unreadable aoh.json give nil: the phone then shows the hub alone.
func TestAOHHeartbeatLinkFromFinishedLink(t *testing.T) {
	aoh := aohHeartbeatLink(linkedAOHDir(t, "link-1"))
	if aoh == nil || *aoh != (wire.HeartbeatAOHLink{WorkspaceLinkID: "link-1", Role: "aoh", HostID: "hub-aoh", PeerHostID: "hub-mac"}) {
		t.Fatalf("aoh side = %+v", aoh)
	}
	primary := aohHeartbeatLink(linkDir(t, link.State{WorkspaceLinkID: "link-1", Role: link.RolePrimary}))
	if primary == nil || *primary != (wire.HeartbeatAOHLink{WorkspaceLinkID: "link-1", Role: "primary", HostID: "hub-mac", PeerHostID: "hub-aoh"}) {
		t.Fatalf("primary side = %+v", primary)
	}
	if got := aohHeartbeatLink(t.TempDir()); got != nil {
		t.Fatalf("no link: %+v", got)
	}
	if got := aohHeartbeatLink(linkDir(t, link.State{WorkspaceLinkID: "link-1", Role: link.RolePrimary, Linking: "zone"})); got != nil {
		t.Fatalf("a link under way: %+v", got)
	}
	damaged := t.TempDir()
	if err := os.WriteFile(filepath.Join(damaged, link.StateFileName), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := aohHeartbeatLink(damaged); got != nil {
		t.Fatalf("damaged: %+v", got)
	}
}
