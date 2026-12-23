package cmd

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/host"
	"watchtower/internal/aoh/journal"
	"watchtower/internal/aoh/lease"
	"watchtower/internal/aoh/link"
	"watchtower/internal/hub"
	"watchtower/internal/providers"
)

func statusLink(role string) link.State {
	return link.State{Version: 1, WorkspaceLinkID: "link-1", Role: role,
		Primary: link.HostKeys{HubID: "hub-mac"}, AOH: link.HostKeys{HubID: "hub-aoh"},
		PrimaryRelayAuthKey: make(ed25519.PublicKey, ed25519.PublicKeySize),
		LinkedAt:            time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}
}

// TestAOHStatusReasons (UI spec §2.2): every reason and field of the block,
// on the AOH (its own) and on the primary (the AOH's report plus what only
// the primary sees; the primary's own model and relay stay out).
func TestAOHStatusReasons(t *testing.T) {
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	seen := now.Add(-90 * time.Second)
	peerReport := &journal.HostStatus{Name: "pi-den", Kind: hub.AOHKindPi, Version: "1.2.0",
		Reasons: []string{hub.AOHReasonLLMLoginExpired}, LLMRoute: hub.AOHLLMRoutePlan,
		BackgroundAI: "paused", Stalled: []string{"slack:T2"}}
	held := func(holder string, handback bool) host.Snapshot {
		return host.Snapshot{Lease: lease.Held, RecordOK: true,
			Record: lease.Record{Holder: holder, Epoch: 4, HandbackRequested: handback}}
	}
	for _, tc := range []struct {
		name  string
		role  string
		in    func(*aohStatusInput)
		check func(t *testing.T, s hub.AOHStatus, r journal.HostStatus)
	}{
		{"aoh clean", link.RoleAOH, func(*aohStatusInput) {}, func(t *testing.T, s hub.AOHStatus, r journal.HostStatus) {
			assert.Equal(t, []string{}, s.Reasons)
			assert.Equal(t, []string{}, s.StalledAccounts)
			assert.Equal(t, hub.AOHLease{State: hub.AOHLeaseHeld, Holder: hub.AOHHolderAOH, Epoch: 4}, s.Lease)
			assert.Equal(t, "2026-12-01T09:00:00Z", s.LinkedAt)
			assert.Equal(t, "2026-12-14T12:00:00Z", s.AsOf)
			assert.Equal(t, "2.0.0", s.Version)
			assert.Equal(t, hub.AOHLLMRouteKey, s.LLMRoute)
			assert.Equal(t, "on", s.BackgroundAI)
			assert.Equal(t, journal.HostStatus{Name: "aoh-1", Kind: hub.AOHKindServer, Version: "2.0.0", Reasons: []string{},
				LLMRoute: hub.AOHLLMRouteKey, BackgroundAI: "on"}, r)
		}},
		{"aoh relay down since", link.RoleAOH, func(in *aohStatusInput) {
			in.Snap.Status.Reasons = []string{host.ReasonRelayUnreachable}
			in.RelayDownSince = now.Add(-10 * time.Minute)
		}, func(t *testing.T, s hub.AOHStatus, _ journal.HostStatus) {
			assert.Equal(t, []string{hub.AOHReasonRelayUnavailable}, s.Reasons)
			assert.Equal(t, "2026-12-14T11:50:00Z", s.RelayUnavailableSince)
		}},
		{"aoh not admitted, clock, format", link.RoleAOH, func(in *aohStatusInput) {
			in.Snap.Status.Reasons = []string{host.ReasonFormatMismatch, host.ReasonNotAdmitted, host.ReasonClockUnsynced, host.ReasonShipPending}
		}, func(t *testing.T, s hub.AOHStatus, r journal.HostStatus) {
			assert.Equal(t, []string{hub.AOHReasonFormatMismatch, hub.AOHReasonClockUnsynced, hub.AOHReasonNeedsRelay}, s.Reasons, "display order; ship_pending is no block reason")
			assert.Equal(t, s.Reasons, r.Reasons)
			assert.Empty(t, s.RelayUnavailableSince)
		}},
		{"aoh route refused", link.RoleAOH, func(in *aohStatusInput) { in.LLMReason = hub.AOHReasonLLMRouteRefused },
			func(t *testing.T, s hub.AOHStatus, _ journal.HostStatus) {
				assert.Equal(t, []string{hub.AOHReasonLLMRouteRefused}, s.Reasons)
			}},
		{"aoh stalled", link.RoleAOH, func(in *aohStatusInput) { in.Stalled = []string{"slack:T1"} },
			func(t *testing.T, s hub.AOHStatus, r journal.HostStatus) {
				assert.Equal(t, []string{hub.AOHReasonAccountUnmapped}, s.Reasons)
				assert.Equal(t, []string{"slack:T1"}, s.StalledAccounts)
				assert.Equal(t, []string{"slack:T1"}, r.Stalled)
			}},
		{"aoh peer fields", link.RoleAOH, func(in *aohStatusInput) {
			in.Snap.Peer = &journal.HostStatus{Name: "mac", Kind: hub.AOHKindMac, Version: "1.9.0", Reasons: []string{hub.AOHReasonLLMLoginExpired}}
			in.Snap.PeerSeen = seen
		}, func(t *testing.T, s hub.AOHStatus, _ journal.HostStatus) {
			assert.Equal(t, "mac", s.PeerName)
			assert.Equal(t, hub.AOHKindMac, s.PeerKind)
			assert.Equal(t, "1.9.0", s.PeerVersion)
			assert.Equal(t, "2026-12-14T11:58:30Z", s.PeerLastSeen)
			assert.Equal(t, []string{}, s.Reasons, "the primary's reasons are not the AOH's")
		}},
		{"primary merges the aoh report", link.RolePrimary, func(in *aohStatusInput) {
			in.Snap = held("hub-aoh", true)
			in.Snap.Peer, in.Snap.PeerSeen = peerReport, seen
			in.Snap.Status.Reasons = []string{host.ReasonRelayUnreachable, host.ReasonClockUnsynced, host.ReasonNotAdmitted}
			in.LLMReason = hub.AOHReasonLLMRouteRefused
			in.Stalled = []string{"slack:T1", "slack:T2"}
		}, func(t *testing.T, s hub.AOHStatus, r journal.HostStatus) {
			assert.ElementsMatch(t, []string{hub.AOHReasonLLMLoginExpired, hub.AOHReasonNeedsRelay}, s.Reasons,
				"the primary's relay, clock, model and stalls stay out")
			assert.Equal(t, []string{"slack:T2"}, s.StalledAccounts, "the AOH's stalls")
			assert.Equal(t, []string{"slack:T1", "slack:T2"}, s.PrimaryStalledAccounts, "the primary's own, apart")
			assert.Equal(t, hub.AOHLLMRoutePlan, s.LLMRoute, "the AOH's route")
			assert.Equal(t, "paused", s.BackgroundAI, "the AOH's background AI")
			assert.Equal(t, hub.AOHLease{State: hub.AOHLeaseHeld, Holder: hub.AOHHolderAOH, Epoch: 4, HandbackRequested: true}, s.Lease)
			assert.Equal(t, "pi-den", s.PeerName)
			assert.Equal(t, "1.2.0", s.PeerVersion)
			assert.Equal(t, "link-1", s.WorkspaceLinkID)
			assert.Empty(t, s.RelayUnavailableSince, "only the AOH says so")
			assert.NotContains(t, r.Reasons, hub.AOHReasonRelayUnavailable, "relay_unavailable never leaves its host")
			assert.Contains(t, r.Reasons, hub.AOHReasonClockUnsynced, "the report carries the primary's own reasons")
		}},
		{"primary drops a report's relay_unavailable", link.RolePrimary, func(in *aohStatusInput) {
			in.Snap.Peer = &journal.HostStatus{Reasons: []string{hub.AOHReasonRelayUnavailable, hub.AOHReasonClockUnsynced}}
			in.Snap.PeerSeen = seen
		}, func(t *testing.T, s hub.AOHStatus, _ journal.HostStatus) {
			assert.Equal(t, []string{hub.AOHReasonClockUnsynced}, s.Reasons, "an AOH that reported is reachable")
		}},
		{"primary ages out an away aoh's reasons", link.RolePrimary, func(in *aohStatusInput) {
			in.Snap.Peer, in.Snap.PeerSeen = peerReport, now.Add(-aohPeerFresh-time.Second)
		}, func(t *testing.T, s hub.AOHStatus, _ journal.HostStatus) {
			assert.Equal(t, []string{}, s.Reasons, "Away from peer_last_seen instead")
			assert.Equal(t, []string{}, s.StalledAccounts)
			assert.Equal(t, "pi-den", s.PeerName, "the peer's names stay")
			assert.Equal(t, hub.AOHLLMRoutePlan, s.LLMRoute)
		}},
		{"aoh report leaves relay_unavailable out", link.RoleAOH, func(in *aohStatusInput) {
			in.Snap.Status.Reasons = []string{host.ReasonRelayUnreachable, host.ReasonClockUnsynced}
		}, func(t *testing.T, s hub.AOHStatus, r journal.HostStatus) {
			assert.Equal(t, []string{hub.AOHReasonRelayUnavailable, hub.AOHReasonClockUnsynced}, s.Reasons)
			assert.Equal(t, []string{hub.AOHReasonClockUnsynced}, r.Reasons)
		}},
		{"primary format mismatch, no report yet", link.RolePrimary, func(in *aohStatusInput) {
			in.Snap = host.Snapshot{Lease: lease.Unknown}
			in.Snap.Status.Reasons = []string{host.ReasonFormatMismatch}
		}, func(t *testing.T, s hub.AOHStatus, _ journal.HostStatus) {
			assert.Equal(t, []string{hub.AOHReasonFormatMismatch}, s.Reasons)
			assert.Equal(t, hub.AOHLease{State: hub.AOHLeaseUnknown}, s.Lease)
			assert.Empty(t, s.LLMRoute)
			assert.Empty(t, s.PeerLastSeen)
		}},
		{"removed suspected", link.RoleAOH, func(in *aohStatusInput) {
			in.Snap.Status.Reasons = []string{host.ReasonRemovedSuspected}
		}, func(t *testing.T, s hub.AOHStatus, _ journal.HostStatus) {
			assert.Equal(t, []string{hub.AOHReasonRemovedSuspected}, s.Reasons, "Task 35: the relay refuses this host")
		}},
		{"hand-back released shows none", link.RolePrimary, func(in *aohStatusInput) {
			in.Snap = held("hub-aoh", true)
			in.Snap.Record.ReleasedForHandback = true
		}, func(t *testing.T, s hub.AOHStatus, _ journal.HostStatus) {
			assert.False(t, s.Lease.HandbackRequested)
		}},
		{"held by the primary, seen from the aoh", link.RoleAOH, func(in *aohStatusInput) {
			in.Snap = held("hub-mac", false)
			in.Snap.Lease = lease.HeldByOther
		}, func(t *testing.T, s hub.AOHStatus, _ journal.HostStatus) {
			assert.Equal(t, hub.AOHLease{State: hub.AOHLeaseHeldByOther, Holder: hub.AOHHolderPrimary, Epoch: 4}, s.Lease)
		}},
		{"free", link.RoleAOH, func(in *aohStatusInput) {
			in.Snap = host.Snapshot{Lease: lease.Free, RecordOK: true, Record: lease.Record{Epoch: 5}}
		}, func(t *testing.T, s hub.AOHStatus, _ journal.HostStatus) {
			assert.Equal(t, hub.AOHLease{State: hub.AOHLeaseFree, Epoch: 5}, s.Lease)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := aohStatusInput{Link: statusLink(tc.role), Snap: held("hub-aoh", false), Version: "2.0.0",
				Name: "aoh-1", Kind: hub.AOHKindServer, LLMRoute: hub.AOHLLMRouteKey, BackgroundAI: "on", Now: now}
			tc.in(&in)
			s, r := buildAOHStatus(in)
			assert.Equal(t, tc.role, s.Role)
			tc.check(t, s, r)
			raw, err := json.Marshal(s)
			require.NoError(t, err)
			assert.Contains(t, string(raw), `"reasons":[`, "reasons is never null")
			assert.Contains(t, string(raw), `"stalled_accounts":[`, "stalled_accounts is never null")
		})
	}
}

func statusWriter(t *testing.T, role string) (*aohStatusWriter, *[]string, *error, *bytes.Buffer) {
	t.Helper()
	stalled, stallErr := []string{}, error(nil)
	var logs bytes.Buffer
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	w := &aohStatusWriter{dir: t.TempDir(), link: statusLink(role), version: "2.0.0", logger: log.New(&logs, "", 0),
		facts: aohStatusFacts{
			name: func() string { return "aoh-1" }, kind: func() string { return hub.AOHKindServer },
			llmRoute: func(bool) string { return hub.AOHLLMRouteKey }, llmReason: func() string { return "" },
			backgroundAI: func() string { return "on" },
			stalled:      func(context.Context) ([]string, error) { return stalled, stallErr },
			now:          func() time.Time { now = now.Add(time.Minute); return now },
		}}
	return w, &stalled, &stallErr, &logs
}

// TestAOHStatusWriterKeepsLastStalledAndTracksRelayDown: a failed stalled
// read keeps the last list (logged once, not per tick); relay_unavailable_since
// is the first unreachable tick and resets when the relay is back; the
// report is nil before the first tick.
func TestAOHStatusWriterKeepsLastStalledAndTracksRelayDown(t *testing.T) {
	w, stalled, stallErr, logs := statusWriter(t, link.RoleAOH)
	assert.Nil(t, w.reportNow(), "no report before the first tick")
	*stalled = []string{"slack:T1"}
	w.afterTick(t.Context(), host.Snapshot{})
	*stalled, *stallErr = nil, errors.New("db locked")
	down := host.Snapshot{Status: host.Status{Reasons: []string{host.ReasonRelayUnreachable}}}
	w.afterTick(t.Context(), down)
	w.afterTick(t.Context(), down)
	s, ok, err := hub.ReadAOHStatus(w.dir)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, []string{"slack:T1"}, s.StalledAccounts, "the last list kept")
	assert.Equal(t, "2026-12-14T12:02:00Z", s.RelayUnavailableSince, "the first unreachable tick")
	assert.Equal(t, "2026-12-14T12:03:00Z", s.AsOf)
	assert.Equal(t, 1, bytes.Count(logs.Bytes(), []byte("db locked")), "logged once")
	require.NotNil(t, w.reportNow())
	assert.Equal(t, []string{"slack:T1"}, w.reportNow().Stalled)

	*stallErr = nil
	w.afterTick(t.Context(), host.Snapshot{})
	s, _, err = hub.ReadAOHStatus(w.dir)
	require.NoError(t, err)
	assert.Empty(t, s.RelayUnavailableSince, "relay back")
	assert.Equal(t, []string{}, s.StalledAccounts, "a good read replaces the list")
}

// TestAOHStatusWriteFailureLoggedOnce: a hub dir that cannot take the file
// is logged once until a write succeeds (the error names a random temp
// file); the report still updates (the peer hears about the host even when
// the local file fails).
func TestAOHStatusWriteFailureLoggedOnce(t *testing.T) {
	w, _, _, logs := statusWriter(t, link.RoleAOH)
	w.dir = filepath.Join(w.dir, "missing", "dir")
	w.afterTick(t.Context(), host.Snapshot{})
	w.afterTick(t.Context(), host.Snapshot{})
	assert.Equal(t, 1, bytes.Count(logs.Bytes(), []byte("\n")), logs.String())
	assert.NotNil(t, w.reportNow())
}

func TestAOHHostKind(t *testing.T) {
	model := func(s string, err error) func(string) ([]byte, error) {
		return func(p string) ([]byte, error) {
			assert.Equal(t, "/proc/device-tree/model", p)
			return []byte(s), err
		}
	}
	assert.Equal(t, hub.AOHKindMac, aohHostKind("darwin", model("", errors.New("no"))))
	assert.Equal(t, hub.AOHKindPi, aohHostKind("linux", model("Raspberry Pi 5 Model B Rev 1.0\x00", nil)))
	assert.Equal(t, hub.AOHKindServer, aohHostKind("linux", model("", os.ErrNotExist)))
	assert.Equal(t, hub.AOHKindServer, aohHostKind("linux", model("QEMU", nil)))
}

// TestAOHLLMRoute: the daemon provider's route — key when its stored key
// loads or its key env var is set, plan when codex's sign-in file is
// there, else the CLI's own answer for claude (whose sign-in is never
// looked at, PLANUSAGE-01), none otherwise; another provider's key or
// sign-in does not count, a directory in a sign-in file's place is no
// sign-in, codex ignores a CLI answer, a local provider has no route, and
// a key the loader refuses is named (only the provider's own).
func TestAOHLLMRoute(t *testing.T) {
	home := t.TempDir()
	keys := filepath.Join(home, "keys")
	route := func(provider, keyDir, home, codexHome, cli string) string {
		getenv := func(name string) string {
			if name == "CODEX_HOME" {
				return codexHome
			}
			return ""
		}
		r, _ := aohLLMRoute(provider, keyDir, getenv, home, cli)
		return r
	}
	assert.Empty(t, route("claude", keys, home, "", ""), "no CLI answer yet: not known")
	assert.Equal(t, hub.AOHLLMRouteNone, route("codex", "", "", "", ""), "no home: none")
	assert.Empty(t, route("ollama", keys, home, "", hub.AOHLLMRoutePlan), "a local server has no route")
	assert.Equal(t, hub.AOHLLMRoutePlan, route("claude", keys, home, "", hub.AOHLLMRoutePlan), "claude says it is signed in to a plan")
	assert.Equal(t, hub.AOHLLMRouteKey, route("claude", keys, home, "", hub.AOHLLMRouteKey), "claude says it uses a key")
	assert.Equal(t, hub.AOHLLMRouteNone, route("claude", keys, home, "", hub.AOHLLMRouteNone), "claude says it is signed out")
	assert.Equal(t, hub.AOHLLMRouteNone, route("codex", keys, home, "", hub.AOHLLMRoutePlan), "codex goes by its file, not a CLI answer")

	require.NoError(t, os.MkdirAll(filepath.Join(home, ".codex", "auth.json"), 0o700))
	assert.Equal(t, hub.AOHLLMRouteNone, route("codex", "", home, "", ""), "a directory is no sign-in")

	codex := filepath.Join(home, "codex-home")
	require.NoError(t, os.MkdirAll(codex, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(codex, "auth.json"), []byte("{}"), 0o600))
	assert.Equal(t, hub.AOHLLMRoutePlan, route("codex", "", home, codex, ""), "CODEX_HOME's sign-in")
	assert.Empty(t, route("claude", "", home, codex, ""), "codex's sign-in is not claude's")

	require.NoError(t, providers.WriteAPIKey(keys, "codex", []byte("sk-codex-test"))) // leak-check:allow
	assert.Equal(t, hub.AOHLLMRouteKey, route("codex", keys, home, "", ""), "codex's stored key")
	assert.Empty(t, route("claude", keys, t.TempDir(), "", ""), "codex's key is not claude's")

	env := func(name string) string {
		if name == "ANTHROPIC_API_KEY" {
			return "set"
		}
		return ""
	}
	r, _ := aohLLMRoute("claude", "", env, t.TempDir(), "")
	assert.Equal(t, hub.AOHLLMRouteKey, r, "claude's key in the daemon's env")
	r, _ = aohLLMRoute("codex", "", env, t.TempDir(), "")
	assert.Equal(t, hub.AOHLLMRouteNone, r, "claude's env key is not codex's")

	require.NoError(t, os.WriteFile(providers.APIKeyPath(keys, "claude"), []byte("sk-x"), 0o644)) // leak-check:allow
	_, problem := aohLLMRoute("codex", keys, nil, home, "")
	assert.Empty(t, problem, "another provider's refused key is not codex's problem")
	r, problem = aohLLMRoute("claude", keys, nil, t.TempDir(), hub.AOHLLMRouteNone)
	assert.Equal(t, hub.AOHLLMRouteNone, r, "a refused key and a signed-out CLI")
	assert.NotEmpty(t, problem, "a key the loader refuses is named")
	r, problem = aohLLMRoute("claude", keys, env, t.TempDir(), "")
	assert.Equal(t, hub.AOHLLMRouteKey, r, "the env key works")
	assert.NotEmpty(t, problem, "a refused stored key is still named next to an env key")
}

// TestAOHStatusWithHubStopped (UI spec §2): with the hub off, `aoh status
// --json` and hub.ReadStatus still show the runner's last block with its
// as_of; no link reads not linked; a block of another link is not shown;
// a damaged block is left out of the hub
// status and fails `aoh status`.
func TestAOHStatusWithHubStopped(t *testing.T) {
	dir := aohHubDir(t, "")
	v, err := readAOHStatusView(dir)
	require.NoError(t, err)
	assert.Equal(t, aohStatusView{Linked: true, Role: link.RolePrimary}, v, "linked, nothing reported yet")

	w, _, _, _ := statusWriter(t, link.RolePrimary)
	w.dir = dir
	st, _, err := link.Load(dir)
	require.NoError(t, err)
	w.link = st
	w.afterTick(t.Context(), host.Snapshot{Lease: lease.HeldByOther, RecordOK: true,
		Record: lease.Record{Holder: "hub-aoh", Epoch: 2},
		Peer:   &journal.HostStatus{Name: "pi-den", Kind: hub.AOHKindPi, BackgroundAI: "paused"}})
	v, err = readAOHStatusView(dir)
	require.NoError(t, err)
	require.NotNil(t, v.Status)
	assert.Equal(t, "2026-12-14T12:01:00Z", v.Status.AsOf)
	assert.Equal(t, "paused", v.Status.BackgroundAI)

	hs, err := hub.ReadStatus(dir)
	require.NoError(t, err)
	assert.Equal(t, "off", hs.State)
	require.NotNil(t, hs.AOH, "the block with the hub off")
	assert.Equal(t, v.Status.AsOf, hs.AOH.AsOf)
	assert.Equal(t, hub.AOHHolderAOH, hs.AOH.Lease.Holder)

	w.link.WorkspaceLinkID = "link-old"
	w.afterTick(t.Context(), host.Snapshot{Lease: lease.Free})
	v, err = readAOHStatusView(dir)
	require.NoError(t, err)
	assert.Nil(t, v.Status, "a block of another link is stale")
	hs, err = hub.ReadStatus(dir)
	require.NoError(t, err)
	assert.Nil(t, hs.AOH, "nor does the hub status show it")

	require.NoError(t, os.WriteFile(filepath.Join(dir, hub.AOHStatusFileName), []byte("{"), 0o600))
	hs, err = hub.ReadStatus(dir)
	require.NoError(t, err, "a damaged block does not fail the hub status")
	assert.Nil(t, hs.AOH)
	_, err = readAOHStatusView(dir)
	assert.Error(t, err)

	none, err := readAOHStatusView(t.TempDir())
	require.NoError(t, err)
	assert.Equal(t, aohStatusView{}, none)
	raw, err := json.Marshal(none)
	require.NoError(t, err)
	assert.JSONEq(t, `{"linked":false,"status":null}`, string(raw))

	linking, err := readAOHStatusView(aohHubDir(t, "pending"))
	require.NoError(t, err)
	assert.False(t, linking.Linked, "a link still being made is not linked")
}
