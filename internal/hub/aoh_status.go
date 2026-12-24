package hub

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"watchtower/internal/aoh/link"
	"watchtower/internal/fsutil"
	"watchtower/internal/hub/wire"
)

// The always-on hub's status block (AOH Task 26, UI spec §2.2 and §7):
// `hub status --json` shows it as "aoh", `watchtower aoh status --json`
// reads it without the hub, and the heartbeat carries its first reason as
// aoh_reason.
//
// One writer: the daemon's host runner (cmd/aoh_runner.go) writes
// AOHStatusFileName in the hub dir after every tick, atomically, on the
// runner's own goroutine; one runner per hub dir (its flock). The hub
// only reads it — it imports no daemon code (BGAI-02). A crash mid-write
// leaves the previous file (the rename is atomic); a runner that stopped
// leaves its last status, which as_of dates. The block names the link it
// was written for (workspace_link_id); a reader shows it only while that
// link is this host's finished link, so a block left from a lost or
// replaced link never shows (ReadLinkedAOHStatus).

// AOHStatusFileName is the status block's file in the hub dir.
const AOHStatusFileName = "aoh-status.json"

// The block's reasons, in the order the host row shows them (UI spec §2.2).
// Each is the AOH's own: on the primary they come from the AOH's applied
// record (its last report) and the lease record.
const (
	AOHReasonFormatMismatch   = "format_mismatch"
	AOHReasonRelayUnavailable = "relay_unavailable"
	AOHReasonClockUnsynced    = "clock_unsynced"
	AOHReasonLLMRouteRefused  = "llm_route_refused"
	AOHReasonLLMLoginExpired  = "llm_login_expired"
	AOHReasonNeedsRelay       = "needs_relay"
	AOHReasonAccountUnmapped  = "account_unmapped"
	AOHReasonReseeding        = "reseeding"
	AOHReasonRemovedSuspected = "removed_suspected"
)

// aohReasonOrder is the reasons' display order; a reason not in it sorts last.
var aohReasonOrder = []string{
	AOHReasonFormatMismatch, AOHReasonRelayUnavailable, AOHReasonClockUnsynced,
	AOHReasonLLMRouteRefused, AOHReasonLLMLoginExpired, AOHReasonNeedsRelay,
	AOHReasonAccountUnmapped, AOHReasonReseeding, AOHReasonRemovedSuspected,
}

// SortAOHReasons orders rs by the display order, dropping duplicates and "".
func SortAOHReasons(rs []string) []string {
	rank := func(r string) int {
		if i := slices.Index(aohReasonOrder, r); i >= 0 {
			return i
		}
		return len(aohReasonOrder)
	}
	out := make([]string, 0, len(rs))
	for _, r := range rs {
		if r != "" && !slices.Contains(out, r) {
			out = append(out, r)
		}
	}
	slices.SortStableFunc(out, func(a, b string) int { return rank(a) - rank(b) })
	return out
}

// Lease states in the block.
const (
	AOHLeaseHeld        = "held"          // this host holds the lease
	AOHLeaseHeldByOther = "held_by_other" // the peer holds it
	AOHLeaseFree        = "free"
	AOHLeaseUnknown     = "unknown" // the relay was not read
)

// Lease holders, by role.
const (
	AOHHolderPrimary = "primary"
	AOHHolderAOH     = "aoh"
)

// LLM routes the AOH reports (UI spec §2.6).
const (
	AOHLLMRouteKey  = "key"
	AOHLLMRoutePlan = "plan"
	AOHLLMRouteNone = "none"
)

// Peer kinds.
const (
	AOHKindPi     = "pi"
	AOHKindServer = "server"
	AOHKindMac    = "mac"
)

// AOHLease is the lease as the block shows it.
type AOHLease struct {
	State string `json:"state"`
	// Holder is the holding host's role (AOHHolder*), "" when free or unknown.
	Holder string `json:"holder,omitempty"`
	Epoch  uint64 `json:"epoch"`
	// HandbackRequested: the primary asked for the workspace back and the
	// AOH has not released it yet (the "Handing back…" chip).
	HandbackRequested bool `json:"handback_requested,omitempty"`
}

// AOHStatus is the block. Times are RFC 3339 UTC; "" is none.
type AOHStatus struct {
	// WorkspaceLinkID is the link the block was written for.
	WorkspaceLinkID string `json:"workspace_link_id"`
	// Role is this host's role in the link (primary | aoh).
	Role  string   `json:"role"`
	Lease AOHLease `json:"lease"`
	// Reasons is the AOH's state, in display order (SortAOHReasons); [] is
	// healthy.
	Reasons []string `json:"reasons"`
	// RelayUnavailableSince is when the AOH last stopped reaching the
	// relay, while it still does not.
	RelayUnavailableSince string `json:"relay_unavailable_since,omitempty"`
	// Version is this build, PeerVersion the peer's (from its last report).
	Version     string `json:"version"`
	PeerVersion string `json:"peer_version,omitempty"`
	// StalledAccounts is the accounts whose changes wait until they are
	// signed in on the AOH (account_unmapped), by display name.
	StalledAccounts []string `json:"stalled_accounts"`
	// PrimaryStalledAccounts (the primary only) is the accounts whose
	// changes from the AOH wait until they are signed in on the primary:
	// not the AOH's to fix, so no reason of the block names them.
	PrimaryStalledAccounts []string `json:"primary_stalled_accounts,omitempty"`
	// PeerName and PeerKind (AOHKind*) name the peer host; LinkedAt is the
	// link's time; PeerLastSeen the relay time of the peer's last report.
	PeerName     string `json:"peer_name,omitempty"`
	PeerKind     string `json:"peer_kind,omitempty"`
	LinkedAt     string `json:"linked_at,omitempty"`
	PeerLastSeen string `json:"peer_last_seen,omitempty"`
	// PeerIgnoresLocalOnly (the primary only): the AOH's last report comes
	// from a build that does not know On This Mac Only.
	PeerIgnoresLocalOnly bool `json:"peer_ignores_local_only,omitempty"`
	// LLMRoute is the AOH's model route (AOHLLMRoute*), "" when not known.
	LLMRoute string `json:"llm_route,omitempty"`
	// BackgroundAI is the AOH's own background-AI consent (wire.BackgroundAI*).
	BackgroundAI string `json:"background_ai,omitempty"`
	// Unlinking: a removal of the AOH is under way (Task 35; never set yet).
	Unlinking bool `json:"unlinking,omitempty"`
	// AsOf is when the runner wrote this block.
	AsOf string `json:"as_of"`
}

// WriteAOHStatus writes s as dir's status block, atomically (0600). The
// host runner is its one writer.
func WriteAOHStatus(dir string, s AOHStatus) error {
	raw, err := json.Marshal(s)
	if err != nil {
		return fmt.Errorf("hub: encoding the aoh status: %w", err)
	}
	if err := fsutil.WriteFileAtomic(filepath.Join(dir, AOHStatusFileName), raw, 0o600); err != nil {
		return fmt.Errorf("hub: writing the aoh status: %w", err)
	}
	return nil
}

// ReadAOHStatus reads dir's status block; ok false when none was written.
// A damaged file is an error.
func ReadAOHStatus(dir string) (s AOHStatus, ok bool, err error) {
	raw, err := os.ReadFile(filepath.Join(dir, AOHStatusFileName))
	if errors.Is(err, fs.ErrNotExist) {
		return AOHStatus{}, false, nil
	}
	if err != nil {
		return AOHStatus{}, false, fmt.Errorf("hub: reading the aoh status: %w", err)
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		return AOHStatus{}, false, fmt.Errorf("hub: reading the aoh status: %w", err)
	}
	if s.Reasons == nil {
		s.Reasons = []string{}
	}
	if s.StalledAccounts == nil {
		s.StalledAccounts = []string{}
	}
	return s, true, nil
}

// ReadLinkedAOHStatus is ReadAOHStatus while dir's finished link is the
// one the block was written for; ok false otherwise (no link, a link
// under way, another link: the block is stale). An unreadable link is an
// error.
func ReadLinkedAOHStatus(dir string) (AOHStatus, bool, error) {
	st, linked, err := link.Load(dir)
	if err != nil {
		return AOHStatus{}, false, fmt.Errorf("hub: reading the aoh link: %w", err)
	}
	if !linked || st.Linking != "" {
		return AOHStatus{}, false, nil
	}
	s, ok, err := ReadAOHStatus(dir)
	if err != nil || !ok || s.WorkspaceLinkID != st.WorkspaceLinkID {
		return AOHStatus{}, false, err
	}
	return s, true, nil
}

// aohHeartbeatReason is the heartbeat's aoh_reason: the block's first
// reason; "" with no block, a healthy one, or one older than
// aohReasonFresh (a runner that stopped: its reason no longer says
// anything). The heartbeat's background_ai is this host's own already.
func aohHeartbeatReason(dir string, now time.Time) string {
	s, ok, err := ReadLinkedAOHStatus(dir)
	if err != nil || !ok || len(s.Reasons) == 0 {
		return ""
	}
	at, err := time.Parse(time.RFC3339, s.AsOf)
	if err != nil || now.Sub(at) > aohReasonFresh {
		return ""
	}
	return s.Reasons[0]
}

// aohReasonFresh is how old a status block the heartbeat still reports.
const aohReasonFresh = 5 * time.Minute

// aohHeartbeatLink is the heartbeat's aoh_link: dir's finished link, nil
// with none, a link under way or an unreadable aoh.json (the phone then
// shows the hub alone).
func aohHeartbeatLink(dir string) *wire.HeartbeatAOHLink {
	st, ok, err := link.Load(dir)
	if err != nil || !ok || st.Linking != "" {
		return nil
	}
	self, peer := st.Primary.HubID, st.AOH.HubID
	if st.Role == link.RoleAOH {
		self, peer = peer, self
	}
	return &wire.HeartbeatAOHLink{WorkspaceLinkID: st.WorkspaceLinkID, Role: st.Role, HostID: self, PeerHostID: peer}
}

// isLinkedAOH says dir's finished link makes this hub the always-on host;
// an unreadable link reads as not.
func isLinkedAOH(dir string) bool {
	st, ok, err := link.Load(dir)
	return err == nil && ok && st.Linking == "" && st.Role == link.RoleAOH
}
