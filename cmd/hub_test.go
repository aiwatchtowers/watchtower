package cmd

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"watchtower/internal/config"
	"watchtower/internal/hub"
	"watchtower/internal/hub/hostkind"
	"watchtower/internal/hub/hubtest"
	"watchtower/internal/hub/identity"
	"watchtower/internal/hub/link"
	"watchtower/internal/hub/state"
	"watchtower/internal/hub/switcher"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/memfake"
	"watchtower/internal/hub/transport/relay/relayv1"
	"watchtower/internal/hub/wire"
	"watchtower/internal/policy/policytest"
)

// hubShortDir is a hub dir with a short path (a unix socket path is capped
// near 104 bytes, which a t.TempDir path can pass on macOS), set as
// WATCHTOWER_HUB_DIR with every agent marker cleared.
func hubShortDir(t *testing.T) string {
	t.Helper()
	base, err := os.MkdirTemp("/tmp", "hubc")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	dir := filepath.Join(base, "h")
	t.Setenv(hubDirEnv, dir)
	for _, m := range agentEnvMarkers {
		t.Setenv(m, "")
	}
	hubOnGOOS(t, "darwin")
	return dir
}

// linkTestPhone writes a linked phone straight into dir's sidecar.
func linkTestPhone(t *testing.T, dir string) string {
	t.Helper()
	return linkTestPhoneWith(t, dir, func(*state.Device) {})
}

// linkTestPhoneWith links a phone whose row edit changed first.
func linkTestPhoneWith(t *testing.T, dir string, edit func(*state.Device)) string {
	t.Helper()
	p, err := hubtest.New(hubtest.Config{})
	require.NoError(t, err)
	st, err := state.Open(dir)
	require.NoError(t, err)
	defer func() { _ = st.Close() }()
	d := p.Device()
	edit(&d)
	require.NoError(t, st.WithTx(context.Background(), func(tx *sql.Tx) error { return state.LinkDevice(tx, d) }))
	return strings.ToUpper(p.ID().String())
}

func setHubMeta(t *testing.T, dir, key, value string) {
	t.Helper()
	st, err := state.Open(dir)
	require.NoError(t, err)
	defer func() { _ = st.Close() }()
	require.NoError(t, st.SetMeta(key, value))
}

func hubMeta(t *testing.T, dir, key string) string {
	t.Helper()
	st, err := state.OpenReadOnly(dir)
	require.NoError(t, err)
	defer func() { _ = st.Close() }()
	v, _, err := st.Meta(key)
	require.NoError(t, err)
	return v
}

// startTestHub runs hub.Run over a memfake relay until the test ends and
// waits for its control socket.
func startTestHub(t *testing.T, dir string) *memfake.Fake {
	t.Helper()
	fake := memfake.New(transport.KindRelay, nil)
	startTestHubOn(t, dir, fake)
	return fake
}

// startTestHubOn is startTestHub over the transport tr.
func startTestHubOn(t *testing.T, dir string, tr transport.Transport) {
	t.Helper()
	policytest.Set(t, nil)
	o := hub.Options{Dir: dir}.WithTransport(func(context.Context, identity.Identity, *state.Store, []string) (transport.Transport, error) {
		return tr, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- hub.Run(ctx, o) }()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	waitFor(t, "the control socket", func() bool {
		_, err := os.Stat(filepath.Join(dir, hub.SocketName))
		return err == nil
	})
}

// waitFor polls cond until it holds; the string names what is awaited for
// the reader. It has no deadline of its own: a condition that never holds
// hangs the run into go test's -timeout, which dumps every goroutine.
func waitFor(t *testing.T, _ string, cond func() bool) {
	t.Helper()
	for !cond() {
		time.Sleep(10 * time.Millisecond)
	}
}

func waitHubState(t *testing.T, dir, want string) {
	t.Helper()
	waitFor(t, "hub state "+want, func() bool {
		s, err := hub.ReadStatus(dir)
		return err == nil && s.State == want
	})
}

// hubTestConfig points flagConfig at a config whose active workspace is ws.
func hubTestConfig(t *testing.T, ws string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte("active_workspace: "+ws+"\n"), 0o600))
	orig := flagConfig
	flagConfig = path
	t.Cleanup(func() { flagConfig = orig })
}

func TestHubStatusJSONKeys(t *testing.T) {
	dir := hubTestDir(t)
	hubTestConfig(t, "hubtest-x")
	t.Setenv(hub.EnvTestWorkspace, "hubtest-x")
	t.Setenv(hub.EnvRelayOrigin, "https://relay.example.com")
	out, err := runHub(t, "status", "--json")
	require.NoError(t, err)
	m := decodeKeys(t, out)
	// Off, relay is absent (no runtime facts) and the lists are empty.
	assert.ElementsMatch(t, []string{"state", "reason", "hub_id", "relay_device_id", "transport", "impl", "dir", "phones", "recordings", "host", "mode",
		"adoption", "bridge", "identity", "switched_at", "switched_by", "name", "cloudkit", "off_delete", "transcriber",
		"paying_phones", "mailbox_full_phones", "apns_failures", "epoch", "epoch_age_days"}, hubKeysOf(m))
	assert.Nil(t, m["paying_phones"], "no hub runs: who pays is unknown")
	assert.Nil(t, m["apns_failures"], "no hub runs: refusals are unknown")
	assert.Equal(t, []any{}, m["mailbox_full_phones"])
	od, ok := m["off_delete"].(map[string]any)
	require.True(t, ok, "off_delete is an object")
	assert.ElementsMatch(t, []string{"state", "at"}, hubKeysOf(od))
	assert.Equal(t, false, m["transcriber"], "no Desktop heartbeat yet")
	ck, ok := m["cloudkit"].(map[string]any)
	require.True(t, ok, "cloudkit is an object")
	assert.ElementsMatch(t, []string{"account", "throttled_since", "signed"}, hubKeysOf(ck))
	assert.Equal(t, hub.AdoptionNone, m["adoption"])
	assert.Equal(t, hub.StateOff, m["state"])
	assert.Equal(t, "", m["reason"])
	assert.Equal(t, dir, m["dir"])
	assert.Equal(t, string(hub.ModeTest), m["mode"])

	// The daemon's hub would refuse this workspace before writing a status:
	// status says so itself.
	t.Setenv(hub.EnvTestWorkspace, "")
	out, err = runHub(t, "status", "--json")
	require.NoError(t, err)
	assert.Equal(t, hub.ReasonNotTestWorkspace, decodeKeys(t, out)["reason"])
	t.Setenv(hub.EnvTestWorkspace, "hubtest-y") // not the active workspace
	out, err = runHub(t, "status", "--json")
	require.NoError(t, err)
	assert.Equal(t, hub.ReasonNotTestWorkspace, decodeKeys(t, out)["reason"])

	// A running hub on the relay: relay with every key of its own.
	running := hubShortDir(t)
	setHubMeta(t, running, state.MetaEnabled, "1")
	startTestHub(t, running)
	waitHubState(t, running, hub.StateRunning)
	waitFor(t, "the relay indicators", func() bool {
		s, err := hub.ReadStatus(running)
		return err == nil && s.Relay != nil
	})
	out, err = runHub(t, "status", "--json")
	require.NoError(t, err)
	m = decodeKeys(t, out)
	assert.Contains(t, hubKeysOf(m), "relay")
	assert.Contains(t, hubKeysOf(m), "paying_phones")
	assert.Contains(t, hubKeysOf(m), "mailbox_full_phones")
	relay, ok := m["relay"].(map[string]any)
	require.True(t, ok, "relay is an object")
	assert.ElementsMatch(t, []string{"state", "since", "quota_hub", "push_off", "last_saved_at"}, hubKeysOf(relay))
	assert.Contains(t, []any{hub.RelayConnected, hub.RelayConnecting, hub.RelayUnavailable}, relay["state"])
}

// hubLiveCLI is a CLI run with no WATCHTOWER_HUB_DIR on a host p: a short
// fresh HOME (the live dir's control socket must fit sockaddr_un), a config
// file, no relay origin, no policy and no agent marker. It returns the live
// hub dir and the config path.
func hubLiveCLI(t *testing.T, p hostkind.Probe) (live, cfgPath string) {
	t.Helper()
	base, err := os.MkdirTemp("/tmp", "hubv")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	t.Setenv("HOME", base)
	t.Setenv(hubDirEnv, "")
	t.Setenv(hub.EnvRelayOrigin, "")
	for _, m := range agentEnvMarkers {
		t.Setenv(m, "")
	}
	policytest.Set(t, nil)
	origProbe, origConfig := hostProbe, flagConfig
	hostProbe = func() hostkind.Probe { return p }
	cfgPath = filepath.Join(base, "config.yaml")
	require.NoError(t, os.WriteFile(cfgPath, []byte("active_workspace: acme\n"), 0o600))
	flagConfig = cfgPath
	t.Cleanup(func() { hostProbe, flagConfig = origProbe, origConfig })
	live, err = hub.DefaultDir()
	require.NoError(t, err)
	return live, cfgPath
}

func linuxProbe() hostkind.Probe {
	return hostkind.Probe{GOOS: "linux", Stat: os.Stat, ReadFile: os.ReadFile}
}

func TestHubStatusPrintsTheNoRelayOriginRemedy(t *testing.T) {
	live, cfgPath := hubLiveCLI(t, linuxProbe())
	setHubMeta(t, live, state.MetaEnabled, "1")
	out, err := runHub(t, "status")
	require.NoError(t, err)
	assert.Contains(t, out, "hub: off (no_relay_origin)")
	assert.Contains(t, out, "Set the relay: watchtower config set hub.relay_origin <origin>")

	out, err = runHub(t, "status", "--json")
	require.NoError(t, err)
	m := decodeKeys(t, out)
	assert.Equal(t, hub.ReasonNoRelayOrigin, m["reason"])
	assert.Equal(t, string(hub.ModeLive), m["mode"])
	assert.Equal(t, string(hostkind.Headless), m["host"])
	assert.Equal(t, live, m["dir"])

	// Set, the remedy goes.
	require.NoError(t, os.WriteFile(cfgPath, []byte("active_workspace: acme\nhub:\n  relay_origin: https://relay.example.com\n"), 0o600))
	out, err = runHub(t, "status")
	require.NoError(t, err)
	assert.NotContains(t, out, "Set the relay")
	assert.NotContains(t, out, "no_relay_origin")
}

// A hub paused because CloudKit has no usable iCloud account says so in
// both forms: state paused, reason no_icloud, and the text form's line.
func TestHubStatusShowsTheNoICloudPause(t *testing.T) {
	dir := hubTestDir(t)
	hubTestConfig(t, "hubtest-x")
	t.Setenv(hub.EnvTestWorkspace, "hubtest-x")
	raw := fmt.Sprintf(`{"state":%q,"reason":%q,"transport":"cloudkit","cloudkit":{"account":"no_account"},"pid":%d,"run":"r"}`,
		hub.StatePaused, hub.ReasonNoICloud, os.Getpid())
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "status.json"), []byte(raw), 0o600))

	out, err := runHub(t, "status")
	require.NoError(t, err)
	assert.Contains(t, out, "hub: paused (no_icloud)")
	assert.Contains(t, out, hubNoICloudLine)

	out, err = runHub(t, "status", "--json")
	require.NoError(t, err)
	m := decodeKeys(t, out)
	assert.Equal(t, hub.StatePaused, m["state"])
	assert.Equal(t, hub.ReasonNoICloud, m["reason"])
	assert.NotContains(t, out, hubNoICloudLine, "the JSON form carries no sentence")
}

// desktopAppProbe is a darwin probe whose /Applications holds the app.
func desktopAppProbe() hostkind.Probe {
	return hostkind.Probe{GOOS: "darwin", Stat: os.Stat, ReadFile: func(p string) ([]byte, error) {
		if p == "/Applications/Watchtower.app/Contents/Info.plist" {
			return []byte("<key>CFBundleIdentifier</key><string>" + hostkind.BundleID + "</string>"), nil
		}
		return nil, fs.ErrNotExist
	}}
}

// TestHubCLIRefusesWritesBeforeAdoptionOnADesktopHost is Review Focus 1 on
// the CLI (never two hubs): beside the Swift hub's state a desktop host's
// status says awaiting_adoption — even over a Go sidecar with enabled = 1
// written by hand — and every write exits 1 and writes nothing; with no Go
// sidecar, nothing is created under the live dir (a sidecar there would
// make the adoption refuse it).
func TestHubCLIRefusesWritesBeforeAdoptionOnADesktopHost(t *testing.T) {
	hubOnGOOS(t, "darwin") // the desktop verbs are a Mac's; CI also runs on Linux
	live, _ := hubLiveCLI(t, desktopAppProbe())
	support, err := config.AppSupportDir()
	require.NoError(t, err)
	mobile := filepath.Join(support, "MobileHub")
	require.NoError(t, os.MkdirAll(mobile, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(mobile, state.FileName), []byte("swift"), 0o600))
	out, err := runHub(t, "status", "--json")
	require.NoError(t, err)
	m := decodeKeys(t, out)
	assert.Equal(t, hub.StateOff, m["state"])
	assert.Equal(t, hub.ReasonAwaitingAdoption, m["reason"])
	assert.Equal(t, string(hostkind.Desktop), m["host"])
	assert.Equal(t, string(hub.ModeLive), m["mode"])
	assert.Equal(t, live, m["dir"])
	for _, args := range [][]string{
		{"enable"}, {"disable"}, {"name", "acme"}, {"unlink", "X"}, {"allow", "X", "typing"},
		{"desktop", "heartbeat"}, {"recordings", "on"},
	} {
		_, err := runHub(t, args...)
		require.Error(t, err, "%v", args)
		assert.Equal(t, "Mobile on this Mac is run by the Watchtower app.", err.Error(), "%v", args)
	}
	out, err = runHub(t, "phones", "--json")
	require.NoError(t, err)
	assert.Equal(t, "[]", strings.TrimSpace(out))
	_, err = os.Stat(live)
	assert.True(t, errors.Is(err, fs.ErrNotExist), "the live dir was created beside the Swift hub's state")

	// A Go sidecar with enabled = 1 written by hand changes nothing.
	setHubMeta(t, live, state.MetaEnabled, "1")
	out, err = runHub(t, "status", "--json")
	require.NoError(t, err)
	assert.Equal(t, hub.ReasonSwiftBesideGo, decodeKeys(t, out)["reason"])
	for _, args := range [][]string{{"name", "acme"}, {"disable"}, {"desktop", "heartbeat"}} {
		_, err := runHub(t, args...)
		require.Error(t, err, "%v", args)
		assert.Equal(t, "Mobile on this Mac is run by the Watchtower app.", err.Error(), "%v", args)
	}
	assert.Equal(t, "1", hubMeta(t, live, state.MetaEnabled))
	assert.Equal(t, "", hubMeta(t, live, state.MetaDisplayName))
	require.NoError(t, os.RemoveAll(live))

	// With no Swift state (a Mac that never ran it), the owner turns it on.
	require.NoError(t, os.RemoveAll(mobile))
	_, err = runHub(t, "enable")
	require.NoError(t, err)
	assert.Equal(t, "1", hubMeta(t, live, state.MetaEnabled))
}

func TestHubEnableCreatesTheLiveDirOnAHeadlessHost(t *testing.T) {
	live, _ := hubLiveCLI(t, linuxProbe())
	out, err := runHub(t, "status", "--json")
	require.NoError(t, err)
	assert.Equal(t, hub.ReasonDisabled, decodeKeys(t, out)["reason"])
	_, err = os.Stat(live)
	require.True(t, errors.Is(err, fs.ErrNotExist), "status created the live dir")

	_, err = runHub(t, "enable")
	require.NoError(t, err)
	fi, err := os.Stat(live)
	require.NoError(t, err)
	assert.True(t, fi.IsDir())
	assert.Equal(t, os.FileMode(0o700), fi.Mode().Perm())
	assert.Equal(t, "1", hubMeta(t, live, state.MetaEnabled))
}

func TestHubEnableOnAnUnwritableDataRootFails(t *testing.T) {
	live, _ := hubLiveCLI(t, linuxProbe())
	root := filepath.Dir(live)
	require.NoError(t, os.MkdirAll(root, 0o700))
	require.NoError(t, os.Chmod(root, 0o500))
	t.Cleanup(func() { _ = os.Chmod(root, 0o700) })
	home, err := os.UserHomeDir()
	require.NoError(t, err)
	before := hubTree(t, home)

	_, err = runHub(t, "enable")
	require.Error(t, err)
	assert.Equal(t, before, hubTree(t, home), "a failed enable wrote something")
}

// hubTree is every path under root, less the config write lock file
// (<config.yaml>.lock): the root pre-run's schema-format bump creates it on
// the CLI's first config write, whatever the hub command does.
func hubTree(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	require.NoError(t, filepath.WalkDir(root, func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if strings.HasSuffix(path, "config.yaml.lock") {
			return nil
		}
		out = append(out, path)
		return nil
	}))
	return out
}

func TestHubPhonesJSONKeys(t *testing.T) {
	dir := hubTestDir(t)
	out, err := runHub(t, "phones", "--json")
	require.NoError(t, err)
	assert.Equal(t, "[]", strings.TrimSpace(out), "no sidecar yet reads as no phones")
	_, statErr := os.Stat(dir)
	assert.True(t, os.IsNotExist(statErr), "a read creates nothing")

	id := linkTestPhone(t, dir)
	out, err = runHub(t, "phones", "--json")
	require.NoError(t, err)
	var list []map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &list), out)
	require.Len(t, list, 1)
	assert.ElementsMatch(t, []string{"device_id", "name", "scope", "linked_at", "typing_allowed", "typing_requested",
		"permissions_allowed", "permissions_requested", "start_sessions_allowed", "start_sessions_granted", "chat_allowed",
		"ordered", "last_applied_action_seq", "transport", "paying", "undelivered", "mailbox_full", "alerts", "keys", "notifications_off",
		"apns_failure", "apns_failure_at", "work_alerts_off"},
		hubKeysOf(list[0]), "a bare phone has no model, app_version or last_contact_at")
	assert.Equal(t, true, list[0]["chat_allowed"], "the chat grant is on by default")
	assert.Equal(t, id, list[0]["device_id"])
	// No hub runs: paying is null; nothing held, no flag, no alert yet.
	assert.Nil(t, list[0]["paying"])
	assert.Equal(t, float64(0), list[0]["undelivered"])
	assert.Equal(t, false, list[0]["mailbox_full"])
	assert.Equal(t, "", list[0]["alerts"])
	assert.Equal(t, false, list[0]["work_alerts_off"])

	// transport takes each of cloudkit|relay|pending: a relay link not yet
	// admitted is pending; an admitted one is on the relay, or on CloudKit
	// while a hub with both transports is; a CloudKit (or adopted) link is
	// on CloudKit.
	transportOf := func() map[string]any {
		t.Helper()
		out, err := runHub(t, "phones", "--json")
		require.NoError(t, err)
		var list []map[string]any
		require.NoError(t, json.Unmarshal([]byte(out), &list), out)
		got := map[string]any{}
		for _, p := range list {
			got[p["device_id"].(string)] = p["transport"]
		}
		return got
	}
	assert.Equal(t, "pending", transportOf()[id])
	ck := linkTestPhoneWith(t, dir, func(d *state.Device) { d.RelayDeviceID = "" })
	assert.Equal(t, "cloudkit", transportOf()[ck])
	st, err := state.Open(dir)
	require.NoError(t, err)
	devices, err := st.Devices()
	require.NoError(t, err)
	for _, d := range devices {
		if d.RelayDeviceID != "" {
			_, err = st.MarkRelayAdmitted([]string{d.RelayDeviceID}, time.Now())
			require.NoError(t, err)
		}
	}
	require.NoError(t, st.SetMeta(switcher.MetaTransport, "relay"))
	require.NoError(t, st.Close())
	assert.Equal(t, map[string]any{id: "relay", ck: "cloudkit"}, transportOf())
	setHubMeta(t, dir, switcher.MetaTransport, "cloudkit")
	assert.Equal(t, map[string]any{id: "cloudkit", ck: "cloudkit"}, transportOf())
}

// A phone linked over the relay shows transport "pending" until the relay
// lists it holding the hub in a slot (relay_admitted_at), "relay" after.
func TestHubPhonesTransportPendingUntilAdmitted(t *testing.T) {
	dir := hubTestDir(t)
	linkTestPhone(t, dir)
	transportOf := func() any {
		t.Helper()
		out, err := runHub(t, "phones", "--json")
		require.NoError(t, err)
		var list []map[string]any
		require.NoError(t, json.Unmarshal([]byte(out), &list), out)
		require.Len(t, list, 1)
		return list[0]["transport"]
	}
	assert.Equal(t, "pending", transportOf())

	st, err := state.Open(dir)
	require.NoError(t, err)
	devices, err := st.Devices()
	require.NoError(t, err)
	_, err = st.MarkRelayAdmitted([]string{devices[0].RelayDeviceID}, time.Now())
	require.NoError(t, err)
	require.NoError(t, st.Close())
	assert.Equal(t, "relay", transportOf())
}

// hubPhonesByID is `hub phones --json` keyed by device id.
func hubPhonesByID(t *testing.T) map[string]map[string]any {
	t.Helper()
	out, err := runHub(t, "phones", "--json")
	require.NoError(t, err)
	var list []map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &list), out)
	got := map[string]map[string]any{}
	for _, p := range list {
		got[p["device_id"].(string)] = p
	}
	return got
}

// TestUndeliveredCountsHeldAndGap: undelivered is this Mac's side — the
// phone's held actions plus one for an open gap.
func TestUndeliveredCountsHeldAndGap(t *testing.T) {
	dir := hubTestDir(t)
	id := linkTestPhone(t, dir)
	other := linkTestPhone(t, dir)
	st, err := state.Open(dir)
	require.NoError(t, err)
	devices, err := st.Devices()
	require.NoError(t, err)
	var dev string
	for _, d := range devices {
		if strings.EqualFold(d.ID, id) {
			dev = d.ID
		}
	}
	require.NoError(t, st.HoldAction(dev, 5, "act-5", []byte("sealed")))
	require.NoError(t, st.HoldAction(dev, 6, "act-6", []byte("sealed")))
	require.NoError(t, st.Close())
	got := hubPhonesByID(t)
	assert.Equal(t, float64(2), got[id]["undelivered"])
	assert.Equal(t, float64(0), got[other]["undelivered"])

	st, err = state.Open(dir)
	require.NoError(t, err)
	require.NoError(t, st.WithTx(context.Background(), func(tx *sql.Tx) error { return state.SetResendRequested(tx, dev, 3, time.Now()) }))
	require.NoError(t, st.Close())
	assert.Equal(t, float64(3), hubPhonesByID(t)[id]["undelivered"], "held + 1 for the open gap")
}

// TestHubPhonesPayingMailboxAndAlerts: on a hub running on the relay paying
// is a bool; mailbox_full follows the status file (restored from hub_meta);
// alerts is the last settled push outcome of the phone.
func TestHubPhonesPayingMailboxAndAlerts(t *testing.T) {
	dir := hubShortDir(t)
	setHubMeta(t, dir, state.MetaEnabled, "1")
	id := linkTestPhone(t, dir)
	st, err := state.Open(dir)
	require.NoError(t, err)
	devices, err := st.Devices()
	require.NoError(t, err)
	dev := devices[0].ID
	full, err := json.Marshal([]string{dev})
	require.NoError(t, err)
	require.NoError(t, st.SetMeta(state.MetaMailboxFullPhones, string(full)))
	now := time.Now()
	_, err = st.BeginAlertPushes("ask-1", []string{dev}, now.Add(-time.Minute))
	require.NoError(t, err)
	_, err = st.SettleAlertPush("ask-1", dev, state.AlertNoToken, "", 1, now.Add(-time.Minute))
	require.NoError(t, err)
	require.NoError(t, st.Close())
	assert.Equal(t, state.AlertNoToken, hubPhonesByID(t)[id]["alerts"])

	assert.Nil(t, hubPhonesByID(t)[id]["paying"], "no hub runs: unknown")

	fake := &accountFake{Fake: memfake.New(transport.KindRelay, nil)}
	startTestHubOn(t, dir, fake)
	waitHubState(t, dir, hub.StateRunning)
	waitFor(t, "the mailbox flag in the status", func() bool {
		s, err := hub.ReadStatus(dir)
		return err == nil && len(s.MailboxFullPhones) == 1
	})
	p := hubPhonesByID(t)[id]
	assert.Nil(t, p["paying"], "running on the relay with no account state known: unknown, not false")
	assert.Equal(t, true, p["mailbox_full"])
	assert.Equal(t, state.AlertNoToken, p["alerts"])

	payingOf := func(paying bool) any {
		t.Helper()
		fake.set(&relayv1.AccountState{Phones: []*relayv1.SlotHolder{{PhoneDeviceId: devices[0].RelayDeviceID, Paying: paying}}})
		waitFor(t, "the paying list in the status", func() bool {
			s, err := hub.ReadStatus(dir)
			return err == nil && s.PayingPhones != nil && slices.Contains(s.PayingPhones, dev) == paying
		})
		return hubPhonesByID(t)[id]["paying"]
	}
	assert.Equal(t, false, payingOf(false), "known, not paying")
	assert.Equal(t, true, payingOf(true), "known, paying")
}

// TestHubPhonesApnsFailure: the APNs refusal of a phone goes from the
// account state through the status file to `hub phones`; "" for a phone
// with none or while the status does not know.
func TestHubPhonesApnsFailure(t *testing.T) {
	dir := hubShortDir(t)
	setHubMeta(t, dir, state.MetaEnabled, "1")
	id := linkTestPhone(t, dir)
	st, err := state.Open(dir)
	require.NoError(t, err)
	devices, err := st.Devices()
	require.NoError(t, err)
	require.NoError(t, st.Close())
	assert.Equal(t, "", hubPhonesByID(t)[id]["apns_failure"], "no hub runs")

	fake := &accountFake{Fake: memfake.New(transport.KindRelay, nil)}
	startTestHubOn(t, dir, fake)
	waitHubState(t, dir, hub.StateRunning)
	assert.Equal(t, "", hubPhonesByID(t)[id]["apns_failure"], "unknown")
	at := time.Date(2026, 12, 1, 14, 5, 37, 0, time.UTC)
	fake.set(&relayv1.AccountState{Phones: []*relayv1.SlotHolder{{
		PhoneDeviceId: devices[0].RelayDeviceID, Paying: true, PushFailure: "BadTopic", PushFailureAt: at.UnixMilli()}}})
	waitFor(t, "the refusal in the status", func() bool {
		s, err := hub.ReadStatus(dir)
		return err == nil && s.ApnsFailures[id].Reason == "BadTopic"
	})
	p := hubPhonesByID(t)[id]
	assert.Equal(t, "BadTopic", p["apns_failure"])
	assert.Equal(t, "2026-12-01T14:05:00Z", p["apns_failure_at"])
}

// TestHubPhonesListedWhenTheStatusIsUnreadable: a status file that does not
// parse leaves the status-backed indicators null; the phones are listed and
// the other indicators read.
func TestHubPhonesListedWhenTheStatusIsUnreadable(t *testing.T) {
	dir := hubTestDir(t)
	id := linkTestPhone(t, dir)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "status.json"), []byte("{not json"), 0o600))
	p := hubPhonesByID(t)[id]
	require.NotNil(t, p, "the phone is listed")
	assert.Nil(t, p["mailbox_full"])
	assert.Nil(t, p["paying"])
	assert.Equal(t, float64(0), p["undelivered"])
	assert.Equal(t, "", p["alerts"])
}

// accountFake is a memfake relay whose account state is known once set
// (relay.Transport's KnownAccountState).
type accountFake struct {
	*memfake.Fake
	mu   sync.Mutex
	acct *relayv1.AccountState
}

func (f *accountFake) set(st *relayv1.AccountState) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.acct = st
}

func (f *accountFake) KnownAccountState() (*relayv1.AccountState, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.acct == nil {
		return &relayv1.AccountState{}, false
	}
	return proto.Clone(f.acct).(*relayv1.AccountState), true
}

func TestHubDiagnosticsJSONKeys(t *testing.T) {
	dir := hubTestDir(t)
	linkTestPhone(t, dir) // creates the sidecar
	st, err := state.Open(dir)
	require.NoError(t, err)
	now := time.Now()
	var xs []state.LatencySample
	for i, ms := range []int64{100, 200, 300, 400} {
		at := now.Add(-time.Duration(i) * time.Minute)
		xs = append(xs,
			state.LatencySample{At: at, Transport: "relay", Step: "read_applied", MS: ms},
			state.LatencySample{At: at, Transport: "relay", Step: "read_saved", MS: ms * 2})
	}
	xs = append(xs, state.LatencySample{At: now.Add(-3 * 24 * time.Hour), Transport: "cloudkit", Step: "read_saved", MS: 900})
	require.NoError(t, st.AddLatencySamples(xs))
	_, err = st.BeginAlertPushes("ask-1", []string{"phone-a", "phone-b"}, now)
	require.NoError(t, err)
	_, err = st.SettleAlertPushes([]state.AlertPushSettle{
		{Key: "ask-1", Device: "phone-a", Outcome: state.AlertExpired, Reason: state.ReasonOverflow},
		{Key: "ask-1", Device: "phone-b", Outcome: state.AlertExpired, Reason: state.ReasonOverflow},
	}, now)
	require.NoError(t, err)
	require.NoError(t, st.Close())

	out, err := runHub(t, "diagnostics", "--json")
	require.NoError(t, err)
	m := decodeKeys(t, out)
	assert.ElementsMatch(t, []string{"window_days", "rows", "push_overflow_expired"}, hubKeysOf(m))
	assert.Equal(t, float64(7), m["window_days"])
	assert.Equal(t, float64(2), m["push_overflow_expired"])
	rows, ok := m["rows"].([]any)
	require.True(t, ok, "rows is a list")
	require.Len(t, rows, 3)
	var readSaved map[string]any
	for _, r := range rows {
		row := r.(map[string]any)
		assert.ElementsMatch(t, []string{"step", "transport", "kind", "p50_ms", "p90_ms", "samples"}, hubKeysOf(row))
		if row["step"] == "read_saved" && row["transport"] == "relay" {
			readSaved = row
		}
	}
	require.NotNil(t, readSaved, "a read_saved row on the relay")
	assert.Equal(t, float64(4), readSaved["samples"])
	assert.Equal(t, float64(400), readSaved["p50_ms"])
	assert.Equal(t, float64(800), readSaved["p90_ms"])

	// One day leaves the 3-day-old sample out.
	out, err = runHub(t, "diagnostics", "--days", "1", "--json")
	require.NoError(t, err)
	m = decodeKeys(t, out)
	assert.Equal(t, float64(1), m["window_days"])
	assert.Len(t, m["rows"], 2)
	for _, bad := range []string{"0", "8"} {
		_, err := runHub(t, "diagnostics", "--days", bad, "--json")
		assert.Error(t, err, "--days %s", bad)
	}
}

// TestHubDiagnostics_RowsByKind: a step on a transport is its all-kinds row
// (kind "", first, so a reader of the old rows keeps its numbers) and then
// one row per action kind, in the JSON (additive key kind) and in the text.
func TestHubDiagnostics_RowsByKind(t *testing.T) {
	dir := hubTestDir(t)
	linkTestPhone(t, dir) // creates the sidecar
	st, err := state.Open(dir)
	require.NoError(t, err)
	now := time.Now()
	var xs []state.LatencySample
	for _, k := range []string{"ask_answer", "board_target_create"} {
		for _, step := range []string{state.StepReadApplied, state.StepNudgeSaved} {
			xs = append(xs, state.LatencySample{At: now, Transport: "relay", Step: step, Kind: k, MS: 10})
		}
	}
	require.NoError(t, st.AddLatencySamples(xs))
	require.NoError(t, st.Close())

	out, err := runHub(t, "diagnostics", "--json")
	require.NoError(t, err)
	rows, ok := decodeKeys(t, out)["rows"].([]any)
	require.True(t, ok, "rows is a list")
	perStep := map[string][]string{}
	for _, r := range rows {
		row := r.(map[string]any)
		perStep[row["step"].(string)] = append(perStep[row["step"].(string)], row["kind"].(string))
		if row["kind"] == "" {
			assert.Equal(t, float64(2), row["samples"], "the all-kinds row of %v", row["step"])
		}
	}
	want := []string{"", "ask_answer", "board_target_create"}
	assert.Equal(t, map[string][]string{state.StepNudgeSaved: want, state.StepReadApplied: want}, perStep)

	out, err = runHub(t, "diagnostics")
	require.NoError(t, err)
	assert.Contains(t, out, "nudge_saved on relay (board_target_create)")
}

// TestHubDiagnostics_SidecarBefore00018: a CLI newer than the sidecar (the
// hub has not reopened it, and a read-only open never migrates) still prints
// the all-kinds rows and the overflow count; there are no per-kind rows.
func TestHubDiagnostics_SidecarBefore00018(t *testing.T) {
	dir := hubTestDir(t)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	raw, err := sql.Open("sqlite3", filepath.Join(dir, state.FileName))
	require.NoError(t, err)
	migrations, err := state.Migrations()
	require.NoError(t, err)
	p, err := goose.NewProvider(goose.DialectSQLite3, raw, migrations, goose.WithDisableGlobalRegistry(true))
	require.NoError(t, err)
	_, err = p.UpTo(context.Background(), 17)
	require.NoError(t, err)
	now := float64(time.Now().UnixNano()) / 1e9
	_, err = raw.Exec(`INSERT INTO latency_samples (at, transport, step, ms) VALUES (?, 'relay', 'read_saved', 120), (?, 'relay', 'read_saved', 80)`, now, now)
	require.NoError(t, err)
	require.NoError(t, raw.Close())

	out, err := runHub(t, "diagnostics", "--json")
	require.NoError(t, err)
	m := decodeKeys(t, out)
	rows, ok := m["rows"].([]any)
	require.True(t, ok, "rows is a list")
	require.Len(t, rows, 1)
	row := rows[0].(map[string]any)
	assert.Equal(t, "read_saved", row["step"])
	assert.Equal(t, "", row["kind"])
	assert.Equal(t, float64(2), row["samples"])
	assert.Equal(t, float64(0), m["push_overflow_expired"])
}

func TestHubDiagnosticsWithoutSidecarIsEmpty(t *testing.T) {
	dir := hubTestDir(t)
	out, err := runHub(t, "diagnostics", "--json")
	require.NoError(t, err)
	assert.JSONEq(t, `{"window_days":7,"rows":[],"push_overflow_expired":0}`, out)
	_, statErr := os.Stat(dir)
	assert.True(t, os.IsNotExist(statErr), "a read creates nothing")
	out, err = runHub(t, "diagnostics")
	require.NoError(t, err)
	assert.Contains(t, out, "no timings yet")
}

func TestHubAllowJSONKeys(t *testing.T) {
	dir := hubTestDir(t)
	id := linkTestPhone(t, dir)
	out, err := runHub(t, "allow", strings.ToLower(id), "typing", "--json")
	require.NoError(t, err)
	m := decodeKeys(t, out)
	assert.ElementsMatch(t, []string{"device_id", "grant", "allowed"}, hubKeysOf(m))
	assert.Equal(t, id, m["device_id"])
	assert.Equal(t, true, m["allowed"])

	out, err = runHub(t, "allow", id, "typing", "--revoke", "--json")
	require.NoError(t, err)
	assert.Equal(t, false, decodeKeys(t, out)["allowed"])

	// The chat grant (iPhone chat D9): on by default, taken with --revoke,
	// shown by `hub phones` (the Desktop's Settings → Mobile toggle).
	out, err = runHub(t, "allow", id, "chat", "--revoke", "--json")
	require.NoError(t, err)
	m = decodeKeys(t, out)
	assert.Equal(t, "chat", m["grant"])
	assert.Equal(t, false, m["allowed"])
	out, err = runHub(t, "phones", "--json")
	require.NoError(t, err)
	var phones []map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &phones), out)
	require.Len(t, phones, 1)
	assert.Equal(t, false, phones[0]["chat_allowed"])
	_, err = runHub(t, "allow", id, "chat", "--json")
	require.NoError(t, err)

	_, err = runHub(t, "allow", id, "admin")
	assert.ErrorContains(t, err, "unknown grant")
	_, err = runHub(t, "allow", "00000000-0000-0000-0000-000000000000", "typing")
	assert.ErrorContains(t, err, "no such phone")
}

func TestHubUnlinkNameEnableJSONKeys(t *testing.T) {
	dir := hubTestDir(t)
	policytest.Set(t, nil)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	ident, err := identity.New()
	require.NoError(t, err)
	require.NoError(t, identity.FileStore{Path: filepath.Join(dir, identity.FileName)}.Save(ident))
	id := linkTestPhone(t, dir)

	out, err := runHub(t, "unlink", id, "--json")
	require.NoError(t, err)
	m := decodeKeys(t, out)
	assert.ElementsMatch(t, []string{"device_id", "unlinked"}, hubKeysOf(m))
	assert.Equal(t, true, m["unlinked"])
	out, err = runHub(t, "phones", "--json")
	require.NoError(t, err)
	assert.Equal(t, "[]", strings.TrimSpace(out))

	out, err = runHub(t, "name", "Build box", "--json")
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"name"}, hubKeysOf(decodeKeys(t, out)))
	assert.Equal(t, "Build box", hubMeta(t, dir, state.MetaDisplayName))
	_, err = runHub(t, "name", strings.Repeat("n", 61))
	assert.Error(t, err)

	out, err = runHub(t, "disable", "--json")
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"enabled"}, hubKeysOf(decodeKeys(t, out)))
	assert.Equal(t, "0", hubMeta(t, dir, state.MetaEnabled))
}

func TestHubEnableWritesDirectlyWhenNoHubRuns(t *testing.T) {
	dir := hubTestDir(t)
	policytest.Set(t, nil)
	out, err := runHub(t, "enable", "--json")
	require.NoError(t, err)
	assert.Equal(t, true, decodeKeys(t, out)["enabled"])
	assert.Equal(t, "1", hubMeta(t, dir, state.MetaEnabled))

	setHubMeta(t, dir, state.MetaEnabled, "0")
	policytest.Set(t, map[string]any{"MobileSync": "off"})
	_, err = runHub(t, "enable")
	assert.ErrorContains(t, err, "policy is off")
	assert.Equal(t, "0", hubMeta(t, dir, state.MetaEnabled))
}

func TestHubOwnerVerbsRefusedUnderAgent(t *testing.T) {
	verbs := [][]string{
		{"unlink", "DEV"},
		{"allow", "DEV", "typing"},
		{"pair", "--json", "--stream"},
		{"name", "x"},
		{"enable"},
		{"disable"},
	}
	for _, v := range verbs {
		t.Run(v[0], func(t *testing.T) {
			dir := hubTestDir(t)
			t.Setenv("CLAUDECODE", "1")
			_, err := runHub(t, v...)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "under an AI agent")
			_, statErr := os.Stat(dir)
			assert.True(t, os.IsNotExist(statErr), "nothing written")
		})
	}
}

func TestHubPairWithoutRunningHubFails(t *testing.T) {
	hubShortDir(t)
	_, err := runHub(t, "pair", "--json", "--stream")
	assert.ErrorContains(t, err, "the hub is not running")
	_, err = runHub(t, "pair")
	assert.Error(t, err, "not a terminal")
}

func TestHubCLIWriteGoesThroughRunningHub(t *testing.T) {
	dir := hubShortDir(t)
	setHubMeta(t, dir, state.MetaEnabled, "1")
	id := linkTestPhone(t, dir)
	startTestHub(t, dir)
	waitHubState(t, dir, hub.StateRunning)

	var opens atomic.Int32
	orig := hubOpenState
	hubOpenState = func(d string) (*state.Store, error) { opens.Add(1); return orig(d) }
	t.Cleanup(func() { hubOpenState = orig })

	out, err := runHub(t, "allow", id, "typing", "--json")
	require.NoError(t, err)
	assert.Equal(t, true, decodeKeys(t, out)["allowed"])
	out, err = runHub(t, "name", "Build box", "--json")
	require.NoError(t, err)
	assert.Equal(t, "Build box", decodeKeys(t, out)["name"])
	assert.Zero(t, opens.Load(), "the CLI never opened the sidecar for writing")

	out, err = runHub(t, "phones", "--json")
	require.NoError(t, err)
	var list []hubPhoneJSON
	require.NoError(t, json.Unmarshal([]byte(out), &list))
	require.Len(t, list, 1)
	assert.True(t, list[0].TypingAllowed)
	assert.Equal(t, "Build box", hubMeta(t, dir, state.MetaDisplayName))

	_, err = runHub(t, "allow", "00000000-0000-0000-0000-000000000000", "typing")
	assert.ErrorContains(t, err, "no such phone")
}

// pairRun is one `hub pair --json --stream` run with a scripted stdin.
type pairRun struct {
	out   *bufio.Reader
	in    *io.PipeWriter
	done  chan error
	mu    sync.Mutex
	lines []string // the output lines read so far (next, pairLines)
}

// seen records line as read and returns every line read so far.
func (p *pairRun) seen(line string) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if line != "" {
		p.lines = append(p.lines, line)
	}
	return slices.Clone(p.lines)
}

func startPair(t *testing.T) *pairRun {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	p := &pairRun{out: bufio.NewReader(outR), in: inW, done: make(chan error, 1)}
	rootCmd.SetIn(inR)
	rootCmd.SetOut(outW)
	rootCmd.SetErr(io.Discard)
	rootCmd.SetArgs([]string{"hub", "pair", "--json", "--stream"})
	go func() {
		err := rootCmd.Execute()
		_ = outW.Close()
		p.done <- err
	}()
	t.Cleanup(func() {
		_ = inW.Close()
		_ = outR.Close()
		rootCmd.SetIn(nil)
		rootCmd.SetArgs(nil)
		for _, c := range hubCmd.Commands() {
			c.LocalNonPersistentFlags().VisitAll(func(f *pflag.Flag) { _ = f.Value.Set(f.DefValue); f.Changed = false })
		}
	})
	return p
}

func (p *pairRun) next(t *testing.T) map[string]any {
	t.Helper()
	line, err := p.out.ReadString('\n')
	require.NoError(t, err, "pair output so far: %v", p.seen(""))
	p.seen(line)
	var m map[string]any
	require.NoError(t, json.Unmarshal([]byte(line), &m), line)
	return m
}

func (p *pairRun) wait(t *testing.T) error {
	t.Helper()
	return <-p.done
}

// pairPhone drives a pairing up to the sas line: the phone reads the QR's
// link code and says hello in a pairing slot the relay opens.
func pairPhone(t *testing.T, p *pairRun, fake *memfake.Fake) (string, map[string]any) {
	t.Helper()
	qr := p.next(t)
	assert.ElementsMatch(t, []string{"event", "url", "expires_at"}, hubKeysOf(qr))
	assert.Equal(t, "qr", qr["event"])
	waiting := p.next(t)
	assert.Equal(t, map[string]any{"event": "waiting"}, waiting)
	lp, err := wire.ParseLinkURL(qr["url"].(string))
	require.NoError(t, err)
	phone, err := hubtest.FromLink(lp, fake, nil)
	require.NoError(t, err)
	require.NoError(t, phone.Hello(transport.PairZone("slot1")))
	fake.SendEvent(transport.Event{Control: &transport.Control{Kind: transport.PairingOpened, Detail: "slot1"}})
	sas := p.next(t)
	assert.ElementsMatch(t, []string{"event", "device_id", "name", "code", "moves_to_relay", "request", "typing_requested", "grants", "linked_before"}, hubKeysOf(sas))
	assert.Equal(t, "sas", sas["event"])
	assert.Len(t, sas["request"], 16, "the waiting request's id")
	assert.Equal(t, false, sas["moves_to_relay"], "a headless hub never moves to Relay")
	assert.Equal(t, false, sas["typing_requested"], "the test phone asks for no typing")
	assert.True(t, strings.EqualFold(phone.ID().String(), sas["device_id"].(string)))
	assert.Len(t, sas["code"], 4)
	return phone.ID().String(), sas
}

func TestHubPairStreamEvents(t *testing.T) {
	dir := hubShortDir(t)
	setHubMeta(t, dir, state.MetaEnabled, "1")
	fake := startTestHub(t, dir)
	waitHubState(t, dir, hub.StateRunning)

	t.Run("linked", func(t *testing.T) {
		p := startPair(t)
		device, _ := pairPhone(t, p, fake)
		_, err := io.WriteString(p.in, `{"confirm":true}`+"\n")
		require.NoError(t, err)
		linked := p.next(t)
		assert.ElementsMatch(t, []string{"event", "device_id"}, hubKeysOf(linked))
		assert.Equal(t, "linked", linked["event"])
		assert.True(t, strings.EqualFold(device, linked["device_id"].(string)))
		require.NoError(t, p.wait(t))
	})

	t.Run("refused", func(t *testing.T) {
		p := startPair(t)
		pairPhone(t, p, fake)
		_, err := io.WriteString(p.in, `{"confirm":false}`+"\n")
		require.NoError(t, err)
		refused := p.next(t)
		assert.ElementsMatch(t, []string{"event", "reason"}, hubKeysOf(refused))
		assert.Equal(t, "refused", refused["event"])
		assert.Equal(t, wire.RefusedNotConfirmed, refused["reason"])
		require.NoError(t, p.wait(t))
	})

	// #2191: the hub's moves_to_relay reaches the sas line as true too.
	t.Run("moves to relay", func(t *testing.T) {
		dir := hubShortDir(t)
		_, before := fakePairOpening(t, time.Now().Add(10*time.Minute), "acme phone")
		before[len(before)-1].MovesToRelay = true
		before[len(before)-1].Request = "r1"
		before[len(before)-1].TypingRequested = true
		before[len(before)-1].Grants, before[len(before)-1].LinkedBefore = newPhoneGrants()
		f := startFakePairHub(t, dir, before, []hub.ControlAnswer{{Event: link.EventLinked, DeviceID: fakePairDevice}})
		p := startPair(t)
		p.next(t) // qr
		p.next(t) // waiting
		sas := p.next(t)
		assert.ElementsMatch(t, []string{"event", "device_id", "name", "code", "moves_to_relay", "request", "typing_requested", "grants", "linked_before"}, hubKeysOf(sas))
		assert.Equal(t, true, sas["moves_to_relay"])
		assert.Equal(t, true, sas["typing_requested"], "the phone's typing request reaches the sas line")
		p.answer(`{"confirm":true}`)
		// One sas line printed: a yes without code or moves_to_relay names it.
		req := pairGot(t, p, f.confirms)
		assert.Equal(t, "4827", req.Code, "the confirm names the code printed")
		require.NotNil(t, req.MovesToRelay)
		assert.True(t, *req.MovesToRelay, "the confirm names the moves_to_relay printed")
		assert.Equal(t, "r1", req.Request, "the confirm names the request printed")
		assert.Equal(t, "linked", p.next(t)["event"])
		require.NoError(t, p.wait(t))
	})
}

// answer writes the owner's stdin line without blocking the test: a CLI
// that stopped reading leaves the write to the pipe's close at cleanup.
func (p *pairRun) answer(line string) {
	go func() { _, _ = io.WriteString(p.in, line+"\n") }()
}

// pairGot is the CLI's next request to a fake hub; the CLI ending first
// fails the test at once.
func pairGot(t *testing.T, p *pairRun, got <-chan hub.ControlRequest) hub.ControlRequest {
	t.Helper()
	select {
	case r := <-got:
		return r
	case err := <-p.done:
		t.Fatalf("the CLI ended (%v) before its request; output: %v", err, p.seen(""))
		return hub.ControlRequest{}
	}
}

// pairSend hands the fake hub's next line to the CLI; the CLI ending first
// fails the test at once.
func pairSend(t *testing.T, p *pairRun, f *scriptedPairHub, a hub.ControlAnswer) {
	t.Helper()
	select {
	case f.send <- a:
	case err := <-p.done:
		t.Fatalf("the CLI ended (%v) before %+v; output: %v", err, a, p.seen(""))
	}
}

// scriptedPairHub serves one pairing stream on dir's control socket: the
// test writes its lines (send) and reads the CLI's requests after the pair
// request (got); eof closes once the CLI hung up and every request it sent
// is in got.
type scriptedPairHub struct {
	send chan hub.ControlAnswer
	got  chan hub.ControlRequest
	// raw holds each request line as the CLI wrote it, queued before the
	// request reaches got: decoding drops a no's grants.
	raw chan string
	eof chan struct{}
}

func startScriptedPairHub(t *testing.T, dir string) *scriptedPairHub {
	t.Helper()
	require.NoError(t, os.MkdirAll(dir, 0o700))
	l, err := net.Listen("unix", filepath.Join(dir, hub.SocketName))
	require.NoError(t, err)
	f := &scriptedPairHub{send: make(chan hub.ControlAnswer), got: make(chan hub.ControlRequest, 4), raw: make(chan string, 16), eof: make(chan struct{})}
	stop, served := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(served)
		conn, err := l.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		dec, enc := json.NewDecoder(conn), json.NewEncoder(conn)
		var req hub.ControlRequest
		if dec.Decode(&req) != nil || req.Op != hub.OpPair {
			return
		}
		go func() {
			defer close(f.eof)
			for {
				var line json.RawMessage
				var r hub.ControlRequest
				if dec.Decode(&line) != nil || json.Unmarshal(line, &r) != nil {
					return
				}
				f.raw <- string(line)
				f.got <- r
			}
		}()
		for {
			select {
			case a := <-f.send:
				_ = enc.Encode(a)
			case <-stop:
				return
			}
		}
	}()
	t.Cleanup(func() { close(stop); _ = l.Close(); <-served })
	return f
}

// pairLines reads the CLI's output lines in the background; the channel
// closes when the CLI's output does (it ended).
func pairLines(p *pairRun) <-chan map[string]any {
	out := make(chan map[string]any, 64)
	go func() {
		defer close(out)
		for {
			line, err := p.out.ReadString('\n')
			if err != nil {
				return
			}
			p.seen(line)
			var m map[string]any
			if json.Unmarshal([]byte(line), &m) != nil {
				m = map[string]any{"unparsed": line}
			}
			out <- m
		}
	}()
	return out
}

// pairLine is the CLI's next output line. The CLI ending first, or a
// request reaching the fake hub first, fails the test at once.
func pairLine(t *testing.T, lines <-chan map[string]any, f *scriptedPairHub) map[string]any {
	t.Helper()
	select {
	case m, ok := <-lines:
		if !ok {
			t.Fatal("the CLI ended before its next line")
		}
		return m
	case r := <-f.got:
		t.Fatalf("a request reached the hub before the CLI's next line: %+v", r)
		return nil
	}
}

// macAnswer is the Mac's yes to a printed sas line: every key of it.
func macAnswer(t *testing.T, line map[string]any) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"confirm": true, "code": line["code"],
		"moves_to_relay": line["moves_to_relay"], "request": line["request"]})
	require.NoError(t, err)
	return string(b)
}

// newPhoneGrants is a sas event's starting values for a phone with no row,
// in pointers of its own.
func newPhoneGrants() (*link.PhoneGrants, *bool) {
	return &link.PhoneGrants{Chat: true}, new(bool)
}

// scriptedSAS is the scripted hub's first sas (code 1111, request r1).
func scriptedSAS() hub.ControlAnswer {
	a := hub.ControlAnswer{Event: link.EventSAS, DeviceID: fakePairDevice, Name: "acme phone", Code: "1111", Request: "r1"}
	a.Grants, a.LinkedBefore = newPhoneGrants()
	return a
}

// startScriptedPair opens a pairing stream to a scripted hub up to the
// phone's first sas (code 1111, request r1).
func startScriptedPair(t *testing.T) (*scriptedPairHub, *pairRun, <-chan map[string]any, map[string]any) {
	t.Helper()
	dir := hubShortDir(t)
	f := startScriptedPairHub(t, dir)
	exp := time.Now().Add(10 * time.Minute)
	p := startPair(t)
	lines := pairLines(p)
	pairSend(t, p, f, hub.ControlAnswer{Event: link.EventQR, URL: testLinkURL(t), ExpiresAt: &exp})
	pairSend(t, p, f, hub.ControlAnswer{Event: link.EventWaiting})
	pairSend(t, p, f, scriptedSAS())
	assert.Equal(t, "qr", pairLine(t, lines, f)["event"])
	assert.Equal(t, "waiting", pairLine(t, lines, f)["event"])
	first := pairLine(t, lines, f)
	assert.Equal(t, map[string]any{"event": "sas", "device_id": fakePairDevice, "name": "acme phone", "code": "1111",
		"moves_to_relay": false, "request": "r1", "typing_requested": false,
		"grants":        map[string]any{"chat": true, "typing": false, "start_sessions": false, "permissions": false},
		"linked_before": false}, first)
	return f, p, lines, first
}

// scriptedGot is the CLI's next request to the scripted hub. A line
// printed first (the CLI asking again) or the CLI ending fails the test at
// once.
func scriptedGot(t *testing.T, f *scriptedPairHub, lines <-chan map[string]any) hub.ControlRequest {
	t.Helper()
	select {
	case r := <-f.got:
		return r
	case m, ok := <-lines:
		t.Fatalf("the CLI printed %v (open %v) instead of sending its request", m, ok)
		return hub.ControlRequest{}
	}
}

// linkScripted ends a scripted pairing: the hub accepts and links.
func linkScripted(t *testing.T, f *scriptedPairHub, p *pairRun, lines <-chan map[string]any) {
	t.Helper()
	pairSend(t, p, f, hub.ControlAnswer{Op: hub.OpConfirm, OK: true, DeviceID: fakePairDevice})
	pairSend(t, p, f, hub.ControlAnswer{Event: link.EventLinked, DeviceID: fakePairDevice})
	assert.Equal(t, map[string]any{"event": "linked", "device_id": fakePairDevice}, pairLine(t, lines, f))
	require.NoError(t, p.wait(t))
}

// #2191 review: the stream prints a sas line again when the phone's
// request is replaced (an unchanged repeat is not printed). A yes names the
// line it answers; the hub's code_changed prints the current line again
// before the owner answers again; after a replacement a yes without the
// request id is ambiguous: nothing is sent, the current line is printed
// again. The Mac's yes (every key of the last line) links.
func TestHubPairStreamReprintsAReplacedRequest(t *testing.T) {
	f, p, lines, _ := startScriptedPair(t)

	// A replacement that drew the same code: only moves_to_relay and the
	// request differ.
	replaced := hub.ControlAnswer{Event: link.EventSAS, DeviceID: fakePairDevice, Name: "acme phone", Code: "1111",
		MovesToRelay: true, Request: "r2"}
	replaced.Grants, replaced.LinkedBefore = newPhoneGrants()
	pairSend(t, p, f, replaced)
	pairSend(t, p, f, replaced) // unchanged: not printed again
	second := pairLine(t, lines, f)
	assert.Equal(t, true, second["moves_to_relay"])
	assert.Equal(t, "r2", second["request"])

	// The owner answered the first line: the hub refuses it, the CLI prints
	// the current line again and asks again.
	p.answer(`{"confirm":true,"code":"1111","moves_to_relay":false,"request":"r1"}`)
	no := false
	assert.Equal(t, hub.ControlRequest{Op: hub.OpConfirm, Device: fakePairDevice, Confirm: true, Code: "1111",
		MovesToRelay: &no, Request: "r1"}, scriptedGot(t, f, lines))
	pairSend(t, p, f, hub.ControlAnswer{Op: hub.OpConfirm, Error: hub.ErrClassCodeChanged})
	assert.Equal(t, second, pairLine(t, lines, f), "code_changed prints the current line before the next answer")

	// After a replacement a yes without the request id is ambiguous, even
	// with the code and moves_to_relay.
	p.answer(`{"confirm":true,"code":"1111","moves_to_relay":true}`)
	assert.Equal(t, second, pairLine(t, lines, f), "an ambiguous yes prints the current line again")

	// A bare no after a replacement is just as ambiguous: it could be the
	// answer to the earlier line.
	p.answer(`{"confirm":false}`)
	assert.Equal(t, second, pairLine(t, lines, f), "an ambiguous no prints the current line again")

	// The Mac's yes: every key of the last line printed.
	p.answer(macAnswer(t, second))
	yes := true
	assert.Equal(t, hub.ControlRequest{Op: hub.OpConfirm, Device: fakePairDevice, Confirm: true, Code: "1111",
		MovesToRelay: &yes, Request: "r2"}, scriptedGot(t, f, lines))
	linkScripted(t, f, p, lines)
}

// A sas line that only renames the phone is printed, but it is the same
// request: a bare yes still names that one request.
func TestHubPairStreamANewNameIsNoReplacement(t *testing.T) {
	f, p, lines, _ := startScriptedPair(t)
	renamed := scriptedSAS()
	renamed.Name = "acme phone 2"
	pairSend(t, p, f, renamed)
	assert.Equal(t, "acme phone 2", pairLine(t, lines, f)["name"])
	p.answer(`{"confirm":true}`)
	no := false
	assert.Equal(t, hub.ControlRequest{Op: hub.OpConfirm, Device: fakePairDevice, Confirm: true, Code: "1111",
		MovesToRelay: &no, Request: "r1"}, scriptedGot(t, f, lines))
	linkScripted(t, f, p, lines)
}

// A running hub older than the command sends sas lines without a request
// id: no yes could be bound to the request shown, so a yes ends the pairing
// with an error, whether or not the request was replaced, and nothing is
// confirmed. A no still goes through.
func TestHubPairStreamFailsClosedOnAnOldHub(t *testing.T) {
	for name, tc := range map[string]struct {
		replaced bool
		yes      string
	}{
		// Even a yes that carries a request id of its own: the line shown
		// has none.
		"one line":             {false, `{"confirm":true}`},
		"replaced, no request": {true, `{"confirm":true,"code":"2222","moves_to_relay":false,"request":""}`},
		"replaced, a request":  {true, `{"confirm":true,"code":"2222","moves_to_relay":false,"request":"r2"}`},
		"one line, a request":  {false, `{"confirm":true,"code":"1111","moves_to_relay":false,"request":"r1"}`},
	} {
		t.Run(name, func(t *testing.T) {
			f, p, lines := startOldHubPair(t, tc.replaced)
			p.answer(tc.yes)
			select {
			case m, open := <-lines:
				if open {
					t.Fatalf("a line after the yes on an old hub: %v", m)
				}
			case r := <-f.got:
				t.Fatalf("a confirm reached the old hub: %+v", r)
			}
			require.ErrorIs(t, p.wait(t), errPairHubTooOld)
			assertNothingMoreSent(t, f)
		})
	}
	t.Run("no", func(t *testing.T) {
		f, p, lines := startOldHubPair(t, true)
		p.answer(`{"confirm":false}`)
		assert.Equal(t, hub.ControlRequest{Op: hub.OpConfirm, Device: fakePairDevice}, scriptedGot(t, f, lines))
		pairSend(t, p, f, hub.ControlAnswer{Op: hub.OpConfirm, OK: true, DeviceID: fakePairDevice})
		pairSend(t, p, f, hub.ControlAnswer{Event: link.EventRefused, DeviceID: fakePairDevice, Reason: wire.RefusedNotConfirmed})
		assert.Equal(t, map[string]any{"event": "refused", "reason": wire.RefusedNotConfirmed}, pairLine(t, lines, f))
		require.NoError(t, p.wait(t))
	})
}

// grantsAnswer is an owner's answer line with the chosen grants.
func grantsAnswer(t *testing.T, confirm bool, grants any) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"confirm": confirm, "grants": grants})
	require.NoError(t, err)
	return string(b)
}

// #3547: the owner's choice reaches the hub as it is, all off included.
func TestHubPairStreamPassesTheChosenGrants(t *testing.T) {
	for name, g := range map[string]link.PhoneGrants{
		"all on":                 {Chat: true, Typing: true, StartSessions: true, Permissions: true},
		"all off":                {},
		"only chat":              {Chat: true},
		"typing and permissions": {Typing: true, Permissions: true},
	} {
		t.Run(name, func(t *testing.T) {
			f, p, lines, _ := startScriptedPair(t)
			p.answer(grantsAnswer(t, true, g))
			no := false
			assert.Equal(t, hub.ControlRequest{Op: hub.OpConfirm, Device: fakePairDevice, Confirm: true, Code: "1111",
				MovesToRelay: &no, Request: "r1", Grants: &g}, scriptedGot(t, f, lines))
			linkScripted(t, f, p, lines)
		})
	}
}

// A no carries no grants, whatever its line holds.
func TestHubPairRefusalSendsNoGrants(t *testing.T) {
	f, p, lines, _ := startScriptedPair(t)
	p.answer(grantsAnswer(t, false, link.PhoneGrants{Chat: true, Typing: true}))
	assert.Equal(t, hub.ControlRequest{Op: hub.OpConfirm, Device: fakePairDevice, Request: "r1"}, scriptedGot(t, f, lines))
	assert.NotContains(t, <-f.raw, "grants")
}

// A no ignores its grants, unusable ones too: it keeps the request it names,
// which after a replacement is the only way it reaches the hub.
func TestHubPairANoWithUnusableGrantsStillRefuses(t *testing.T) {
	for name, grants := range map[string]string{
		"partial":    `{"chat":true}`,
		"wrong type": `"all"`,
	} {
		t.Run(name, func(t *testing.T) {
			f, p, lines, _ := startScriptedPair(t)
			replaced := scriptedSAS()
			replaced.Request = "r2"
			pairSend(t, p, f, replaced)
			assert.Equal(t, "r2", pairLine(t, lines, f)["request"])
			p.answer(`{"confirm":false,"request":"r2","grants":` + grants + `}`)
			assert.Equal(t, hub.ControlRequest{Op: hub.OpConfirm, Device: fakePairDevice, Request: "r2"}, scriptedGot(t, f, lines))
			assert.NotContains(t, <-f.raw, "grants")
		})
	}
}

// The hub answers a request it cannot decode with no op: the stream ends
// with that error instead of waiting for linked or refused.
func TestHubPairStreamEndsOnABadRequestWithoutOp(t *testing.T) {
	f, p, lines, _ := startScriptedPair(t)
	p.answer(`{"confirm":true}`)
	scriptedGot(t, f, lines)
	pairSend(t, p, f, hub.ControlAnswer{Error: hub.ErrClassBadRequest})
	require.EqualError(t, p.wait(t), "the hub refused the request as malformed")
}

// A yes whose grants lack a key is a line the CLI cannot read: a no.
func TestHubPairPartialGrantsIsANo(t *testing.T) {
	for _, missing := range []string{"chat", "typing", "start_sessions", "permissions"} {
		t.Run(missing, func(t *testing.T) {
			g := map[string]any{"chat": true, "typing": true, "start_sessions": true, "permissions": true}
			delete(g, missing)
			f, p, lines, _ := startScriptedPair(t)
			p.answer(grantsAnswer(t, true, g))
			assert.Equal(t, hub.ControlRequest{Op: hub.OpConfirm, Device: fakePairDevice, Request: "r1"}, scriptedGot(t, f, lines))
			assert.NotContains(t, <-f.raw, "grants")
		})
	}
}

// A hub that sends no starting values would link and drop the owner's
// choice: a yes with grants ends the pairing, one without goes on as today.
func TestHubPairGrantsNeedAHubThatTakesThem(t *testing.T) {
	start := func(t *testing.T) (*scriptedPairHub, *pairRun, <-chan map[string]any) {
		t.Helper()
		dir := hubShortDir(t)
		f := startScriptedPairHub(t, dir)
		p := startPair(t)
		lines := pairLines(p)
		old := scriptedSAS()
		old.Grants, old.LinkedBefore = nil, nil
		pairSend(t, p, f, old)
		sas := pairLine(t, lines, f)
		assert.NotContains(t, sas, "grants")
		assert.NotContains(t, sas, "linked_before")
		return f, p, lines
	}
	t.Run("grants", func(t *testing.T) {
		f, p, lines := start(t)
		p.answer(grantsAnswer(t, true, link.PhoneGrants{Chat: true}))
		select {
		case m, open := <-lines:
			if open {
				t.Fatalf("a line after the yes on an old hub: %v", m)
			}
		case r := <-f.got:
			t.Fatalf("a confirm reached the old hub: %+v", r)
		}
		require.ErrorIs(t, p.wait(t), errPairHubTooOld)
		assertNothingMoreSent(t, f)
	})
	t.Run("no grants", func(t *testing.T) {
		f, p, lines := start(t)
		p.answer(`{"confirm":true}`)
		no := false
		assert.Equal(t, hub.ControlRequest{Op: hub.OpConfirm, Device: fakePairDevice, Confirm: true, Code: "1111",
			MovesToRelay: &no, Request: "r1"}, scriptedGot(t, f, lines))
		linkScripted(t, f, p, lines)
	})
}

// The starting values are pointers: an equal sas is still one line.
func TestHubPairEqualSASPrintsOnce(t *testing.T) {
	f, p, lines, _ := startScriptedPair(t)
	pairSend(t, p, f, scriptedSAS())
	// A second line, printed before linked, would fail linkScripted.
	p.answer(`{"confirm":true}`)
	scriptedGot(t, f, lines)
	linkScripted(t, f, p, lines)
}

// assertNothingMoreSent waits until the CLI hung up on the scripted hub and
// every request it sent was read, then checks none is left unread.
func assertNothingMoreSent(t *testing.T, f *scriptedPairHub) {
	t.Helper()
	<-f.eof
	select {
	case r := <-f.got:
		t.Fatalf("a request reached the hub: %+v", r)
	default:
	}
}

// startOldHubPair opens a pairing stream to a scripted hub that sends no
// request ids, up to the phone's sas line (code 1111) or, replaced, up to
// the replacement's (code 2222).
func startOldHubPair(t *testing.T, replaced bool) (*scriptedPairHub, *pairRun, <-chan map[string]any) {
	t.Helper()
	dir := hubShortDir(t)
	f := startScriptedPairHub(t, dir)
	exp := time.Now().Add(10 * time.Minute)
	p := startPair(t)
	lines := pairLines(p)
	pairSend(t, p, f, hub.ControlAnswer{Event: link.EventQR, URL: testLinkURL(t), ExpiresAt: &exp})
	pairSend(t, p, f, hub.ControlAnswer{Event: link.EventWaiting})
	pairSend(t, p, f, hub.ControlAnswer{Event: link.EventSAS, DeviceID: fakePairDevice, Name: "acme phone", Code: "1111"})
	want := []string{"qr", "waiting", "sas"}
	if replaced {
		pairSend(t, p, f, hub.ControlAnswer{Event: link.EventSAS, DeviceID: fakePairDevice, Name: "acme phone", Code: "2222"})
		want = append(want, "sas")
	}
	for _, w := range want {
		assert.Equal(t, w, pairLine(t, lines, f)["event"])
	}
	return f, p, lines
}

// The phone's request moved to another pairing stream (it paired again
// through that stream's code): the hub answers no_request, and the stream
// ends refused expired_code instead of asking again.
func TestHubPairStreamEndsWhenTheRequestMovedToAnotherStream(t *testing.T) {
	f, p, lines, first := startScriptedPair(t)
	p.answer(macAnswer(t, first))
	no := false
	assert.Equal(t, hub.ControlRequest{Op: hub.OpConfirm, Device: fakePairDevice, Confirm: true, Code: "1111",
		MovesToRelay: &no, Request: "r1"}, scriptedGot(t, f, lines))
	pairSend(t, p, f, hub.ControlAnswer{Op: hub.OpConfirm, Error: hub.ErrClassNoRequest})
	assert.Equal(t, map[string]any{"event": "refused", "reason": wire.RefusedExpiredCode}, pairLine(t, lines, f))
	require.NoError(t, p.wait(t))
	assertNothingMoreSent(t, f)
}

// A bare no is bound to the line shown: it names that line's request, so a
// newer request (another window's) is never refused by it.
func TestHubPairStreamABareNoNamesTheRequestShown(t *testing.T) {
	f, p, lines, _ := startScriptedPair(t)
	p.answer(`{"confirm":false}`)
	assert.Equal(t, hub.ControlRequest{Op: hub.OpConfirm, Device: fakePairDevice, Request: "r1"}, scriptedGot(t, f, lines))
	pairSend(t, p, f, hub.ControlAnswer{Op: hub.OpConfirm, OK: true, DeviceID: fakePairDevice})
	pairSend(t, p, f, hub.ControlAnswer{Event: link.EventRefused, DeviceID: fakePairDevice, Reason: wire.RefusedNotConfirmed})
	assert.Equal(t, map[string]any{"event": "refused", "reason": wire.RefusedNotConfirmed}, pairLine(t, lines, f))
	require.NoError(t, p.wait(t))
}

// Stdin closing is no answer: after a code_changed the CLI asks again, and
// stdin closing then ends the run with nothing more sent, no refusal.
func TestHubPairStreamStdinClosingRefusesNothing(t *testing.T) {
	f, p, lines, first := startScriptedPair(t)
	p.answer(macAnswer(t, first))
	scriptedGot(t, f, lines)
	pairSend(t, p, f, hub.ControlAnswer{Op: hub.OpConfirm, Error: hub.ErrClassCodeChanged})
	assert.Equal(t, first, pairLine(t, lines, f), "code_changed prints the line again")
	require.NoError(t, p.in.Close())
	select {
	case m, open := <-lines:
		if open {
			t.Fatalf("a line after stdin closed: %v", m)
		}
	case r := <-f.got:
		t.Fatalf("stdin closing sent %+v", r)
	}
	require.ErrorIs(t, p.wait(t), errPairNoAnswer)
	assertNothingMoreSent(t, f)
}

// countStateOpens counts direct sidecar opens for writing until the test ends.
func countStateOpens(t *testing.T) *atomic.Int32 {
	t.Helper()
	var opens atomic.Int32
	orig := hubOpenState
	hubOpenState = func(d string) (*state.Store, error) { opens.Add(1); return orig(d) }
	t.Cleanup(func() { hubOpenState = orig })
	return &opens
}

// TestHubDesktopVerbsGoThroughRunningHub: spec §8 p. 4a — while a hub runs
// it writes Desktop's heartbeat and the recording jobs, so the sidecar keeps
// one writer.
func TestHubDesktopVerbsGoThroughRunningHub(t *testing.T) {
	dir := hubShortDir(t)
	setHubMeta(t, dir, state.MetaEnabled, "1")
	queueJob(t, dir, "u-1")
	startTestHub(t, dir)
	waitHubState(t, dir, hub.StateRunning)
	opens := countStateOpens(t)

	out, err := runHub(t, "desktop", "heartbeat", "--json")
	require.NoError(t, err)
	assert.NotEmpty(t, decodeKeys(t, out)["desktop_at"])
	st, err := state.OpenReadOnly(dir)
	require.NoError(t, err)
	fresh, seen, err := st.DesktopHost(time.Now())
	_ = st.Close()
	require.NoError(t, err)
	assert.True(t, fresh && seen, "the heartbeat landed")

	out, err = runHub(t, "recording", "claim", "--upload", "u-1", "--json")
	require.NoError(t, err)
	m := decodeKeys(t, out)
	assert.Equal(t, state.RecordingClaimed, m["status"])
	assert.Equal(t, filepath.Join(dir, "recordings", "u-1.m4a"), m["audio_path"])
	out, err = runHub(t, "recording", "finish", "--upload", "u-1", "--transcript", "7", "--json")
	require.NoError(t, err)
	m = decodeKeys(t, out)
	assert.Equal(t, state.RecordingDone, m["status"])
	assert.EqualValues(t, 7, m["transcript_id"])
	_, err = runHub(t, "recording", "claim", "--upload", "nope")
	assert.ErrorContains(t, err, "no recording job")
	assert.Zero(t, opens.Load(), "the CLI never opened the sidecar for writing")
}

// TestHubLinkVerbsWhileHubDisabled: the lock holder runs no hub (disabled),
// so allow and unlink are decided offline by it — never hub_off, still one
// writer.
func TestHubLinkVerbsWhileHubDisabled(t *testing.T) {
	dir := hubShortDir(t)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	ident, err := identity.New()
	require.NoError(t, err)
	require.NoError(t, identity.FileStore{Path: filepath.Join(dir, identity.FileName)}.Save(ident))
	id := linkTestPhone(t, dir)
	startTestHub(t, dir)
	waitFor(t, "the hub off (disabled)", func() bool {
		s, err := hub.ReadStatus(dir)
		return err == nil && s.State == hub.StateOff && s.Reason == hub.ReasonDisabled
	})
	opens := countStateOpens(t)

	out, err := runHub(t, "allow", id, "permissions", "--json")
	require.NoError(t, err)
	assert.Equal(t, true, decodeKeys(t, out)["allowed"])
	out, err = runHub(t, "unlink", id, "--json")
	require.NoError(t, err)
	assert.Equal(t, true, decodeKeys(t, out)["unlinked"])
	_, err = runHub(t, "unlink", id)
	assert.ErrorContains(t, err, "no such phone")
	assert.Zero(t, opens.Load(), "the CLI never opened the sidecar for writing")
	out, err = runHub(t, "phones", "--json")
	require.NoError(t, err)
	assert.Equal(t, "[]", strings.TrimSpace(out))
}

// TestHubUnlinkRefusalWordedAlikeOffline: the direct path words a refusal
// through the socket's class, so both read the same.
func TestHubUnlinkRefusalWordedAlikeOffline(t *testing.T) {
	dir := hubTestDir(t)
	linkTestPhone(t, dir) // no identity file
	_, err := runHub(t, "unlink", "00000000-0000-0000-0000-000000000000")
	assert.EqualError(t, err, hubAnswerError(hub.ControlAnswer{Error: hub.ErrClassNoDevice}).Error())
	id := linkTestPhone(t, dir)
	_, err = runHub(t, "unlink", id)
	assert.EqualError(t, err, hubAnswerError(hub.ControlAnswer{Error: hub.ErrClassNoIdentity}).Error())
}

// TestHubPhonesDeviceFacts: a phone's model, app version, last contact and
// work-alerts switch reach `hub phones --json` (#2865); a bare phone has
// none of the three strings and work_alerts_off false.
func TestHubPhonesDeviceFacts(t *testing.T) {
	dir := hubTestDir(t)
	full := linkTestPhoneWith(t, dir, func(d *state.Device) { d.Model, d.AppVersion = "iPhone 18 Pro", "0.31.0" })
	bare := linkTestPhone(t, dir)
	at := time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC)
	st, err := state.Open(dir)
	require.NoError(t, err)
	require.NoError(t, st.SavePhoneContacts(time.Time{}, map[string]time.Time{full: at}))
	require.NoError(t, st.WithTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE devices SET work_alerts_off = 1 WHERE device_id = ? COLLATE NOCASE`, full)
		return err
	}))
	require.NoError(t, st.Close())

	got := hubPhonesByID(t)
	assert.Equal(t, "iPhone 18 Pro", got[full]["model"])
	assert.Equal(t, "0.31.0", got[full]["app_version"])
	assert.Equal(t, "2026-12-01T09:30:00Z", got[full]["last_contact_at"])
	assert.Equal(t, true, got[full]["work_alerts_off"])
	for _, k := range []string{"model", "app_version", "last_contact_at"} {
		assert.NotContains(t, hubKeysOf(got[bare]), k)
	}
	assert.Equal(t, false, got[bare]["work_alerts_off"])
}
