package cmd

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/hub"
	"watchtower/internal/hub/adopt"
	"watchtower/internal/hub/hostkind"
	"watchtower/internal/hub/link"
	"watchtower/internal/hub/state"
	"watchtower/internal/hub/switcher"
	"watchtower/internal/hub/wire"
	"watchtower/internal/policy"
)

// The owner verbs (spec §10): an agent that could run them could link its
// own phone, take one away or hand a phone typing. Refused under every
// agent marker (AGENT-07); Desktop's Settings → Mobile is the path.
const (
	hubUnlinkVerb  = "unlink a phone from the hub"
	hubAllowVerb   = "change a phone's hub grant"
	hubPairVerb    = "pair a phone with the hub"
	hubNameVerb    = "rename the hub"
	hubEnableVerb  = "turn the hub on"
	hubDisableVerb = "turn the hub off"
)

// hubPhoneJSON is one `hub phones --json` element (pinned keys).
type hubPhoneJSON struct {
	DeviceID             string `json:"device_id"`
	Name                 string `json:"name"`
	Scope                string `json:"scope"`
	LinkedAt             string `json:"linked_at"`
	TypingAllowed        bool   `json:"typing_allowed"`
	TypingRequested      bool   `json:"typing_requested"`
	PermissionsAllowed   bool   `json:"permissions_allowed"`
	PermissionsRequested bool   `json:"permissions_requested"`
	StartSessionsAllowed bool   `json:"start_sessions_allowed"`
	StartSessionsGranted bool   `json:"start_sessions_granted"`
	// ChatAllowed is the owner's chat grant (on by default; the Desktop
	// reads a missing key as on).
	ChatAllowed bool `json:"chat_allowed"`
	// NotificationsOff is the phone's notification permission being off, as its
	// device record says (false when on, unknown or from an older phone).
	NotificationsOff     bool   `json:"notifications_off"`
	Ordered              bool   `json:"ordered"`
	LastAppliedActionSeq uint64 `json:"last_applied_action_seq"`
	Transport            string `json:"transport"`
	// The indicators below are null when not known: the read behind them
	// failed (a warning on stderr; the phones are still listed).
	//
	// Paying is whether the relay lists the phone as paying; null unless
	// the hub runs on the relay and knows the account state.
	Paying *bool `json:"paying"`
	// ApnsFailure and ApnsFailureAt: why APNs refuses alerts to the phone and
	// since when (RFC 3339, to the minute), "" when it does not or the status
	// does not know (the status file's apns_failures).
	ApnsFailure   *string `json:"apns_failure"`
	ApnsFailureAt *string `json:"apns_failure_at"`
	// Undelivered is what this Mac's side holds of the phone's actions: the
	// held ones, plus one for an open gap (a resend asked for).
	Undelivered *int `json:"undelivered"`
	// MailboxFull: the phone's relay mailbox refused the hub's write as over
	// quota (the status file's mailbox_full_phones).
	MailboxFull *bool `json:"mailbox_full"`
	// Alerts is the outcome class of the phone's last settled alert push in
	// the last 7 days, "" for none.
	Alerts *string `json:"alerts"`
	// Keys is the key scheme of the phone's relay lane in the current epoch:
	// "ephemeral" when the epoch holds a relay-key row for it, else "static".
	Keys string `json:"keys"`
	// Model and AppVersion are the phone's own (left out when it never said);
	// LastContactAt (RFC 3339 UTC) its last contact the hub stored (left out
	// when unknown). WorkAlertsOff is its "When work stops" switch being off.
	Model         string `json:"model,omitempty"`
	AppVersion    string `json:"app_version,omitempty"`
	LastContactAt string `json:"last_contact_at,omitempty"`
	WorkAlertsOff bool   `json:"work_alerts_off"`
}

// hubUnlinkJSON is `hub unlink --json` (pinned keys).
type hubUnlinkJSON struct {
	DeviceID string `json:"device_id"`
	Unlinked bool   `json:"unlinked"`
}

// hubAllowJSON is `hub allow --json` (pinned keys).
type hubAllowJSON struct {
	DeviceID string `json:"device_id"`
	Grant    string `json:"grant"`
	Allowed  bool   `json:"allowed"`
}

// hubNameJSON is `hub name --json` (pinned keys).
type hubNameJSON struct {
	Name string `json:"name"`
}

// hubEnabledJSON is `hub enable|disable --json` (pinned keys).
type hubEnabledJSON struct {
	Enabled bool `json:"enabled"`
}

// The `hub pair --json --stream` lines (pinned keys).
type (
	hubPairQR struct {
		Event     string `json:"event"`
		URL       string `json:"url"`
		ExpiresAt string `json:"expires_at"`
	}
	hubPairEvent struct {
		Event string `json:"event"`
	}
	hubPairSAS struct {
		Event    string `json:"event"`
		DeviceID string `json:"device_id"`
		Name     string `json:"name"`
		Code     string `json:"code"`
		// MovesToRelay: confirming this phone moves the Mac from iCloud
		// to Relay and cuts off iCloud phones (always present, #2191).
		MovesToRelay bool `json:"moves_to_relay"`
		// Request names the waiting request (opaque; a replacement has a
		// new one even when it drew the same code).
		Request string `json:"request"`
		// TypingRequested: the phone's hello asks to type into sessions
		// (always present, #2865).
		TypingRequested bool `json:"typing_requested"`
		// Grants and LinkedBefore: what the phone may do unless the owner
		// changes it, and whether the hub already knows it. Both absent
		// when the hub sent none (#3547).
		Grants       *link.PhoneGrants `json:"grants,omitempty"`
		LinkedBefore *bool             `json:"linked_before,omitempty"`
	}
	hubPairLinked struct {
		Event    string `json:"event"`
		DeviceID string `json:"device_id"`
	}
	hubPairRefused struct {
		Event  string `json:"event"`
		Reason string `json:"reason"`
	}
	// hubPairConfirm is the owner's answer read from stdin.
	hubPairConfirm struct {
		Confirm *bool `json:"confirm"`
		// Code, MovesToRelay and Request are the sas line answered
		// (optional while one sas line was printed; a yes after a
		// replacement needs Request): the hub refuses a yes or a no
		// code_changed when the request moved on (#2191).
		Code         string `json:"code,omitempty"`
		MovesToRelay *bool  `json:"moves_to_relay,omitempty"`
		Request      string `json:"request,omitempty"`
		// Grants (optional, all four keys) is what the owner lets the
		// phone do, passed to the hub with a yes (#3547). Raw: only a
		// yes decodes it, a no ignores it whatever it holds.
		Grants json.RawMessage `json:"grants,omitempty"`
	}
)

// hubPairAfterConfirm bounds the wait for linked or refused once the
// owner's answer is sent; past it the stream ends refused expired_code.
var hubPairAfterConfirm = time.Minute

// hubPairGrace is how long past the code's expiry a pairing with no phone
// yet waits before it ends refused expired_code.
var hubPairGrace = time.Minute

func init() {
	status := &cobra.Command{Use: "status", Short: "Show whether the hub runs and why not", Args: cobra.NoArgs, RunE: runHubStatus}
	phones := &cobra.Command{Use: "phones", Short: "List the linked phones", Args: cobra.NoArgs, RunE: runHubPhones}
	unlink := &cobra.Command{Use: "unlink <device>", Short: "Unlink a phone", Args: cobra.ExactArgs(1), RunE: runHubUnlink}
	allow := &cobra.Command{Use: "allow <device> typing|permissions|start_sessions|chat", Short: "Give a phone a grant (or take it with --revoke)",
		Args: cobra.ExactArgs(2), RunE: runHubAllow}
	allow.Flags().Bool("revoke", false, "take the grant away")
	pair := &cobra.Command{Use: "pair", Short: "Pair a phone with the running hub", Args: cobra.NoArgs, RunE: runHubPair}
	pair.Flags().Bool("stream", false, "stream the pairing as JSON lines and read the confirmation from stdin")
	name := &cobra.Command{Use: "name <name>", Short: "Set the name phones show for this hub", Args: cobra.ExactArgs(1), RunE: runHubName}
	enable := &cobra.Command{Use: "enable", Short: "Turn the hub on", Args: cobra.NoArgs, RunE: runHubSetEnabled(true)}
	disable := &cobra.Command{Use: "disable", Short: "Turn the hub off", Args: cobra.NoArgs, RunE: runHubSetEnabled(false)}
	for _, c := range []*cobra.Command{status, phones, unlink, allow, pair, name, enable, disable} {
		c.Flags().Bool("json", false, "print JSON")
		hubCmd.AddCommand(c)
	}
}

// hubRelayOriginRemedy is `hub status`'s line for a live hub with no relay
// origin.
const hubRelayOriginRemedy = "Set the relay: watchtower config set hub.relay_origin <origin>"

// hubNoICloudLine is `hub status`'s line for a hub paused because CloudKit,
// its active transport, has no usable iCloud account.
const hubNoICloudLine = "No usable iCloud account on this Mac: Mobile is paused and goes on by itself once iCloud is available."

// runHubStatus prints the hub's status; an off hub shows the reason the
// daemon's would stay off before writing a status, and the facts the
// sidecar holds (the adoption, the identity store, the last switch).
func runHubStatus(cmd *cobra.Command, _ []string) error {
	asJSON, _ := cmd.Flags().GetBool("json")
	dir, mode, host, err := hub.Dir(hostProbe())
	if err != nil {
		return err
	}
	s, err := hub.ReadStatus(dir)
	if err != nil {
		return err
	}
	if s.State == hub.StateOff {
		if r := hubOffReason(dir, mode, host); r != "" {
			s.Reason = r
		}
		hub.FillOffFacts(&s, dir, host == hostkind.Desktop && mode == hub.ModeLive)
	}
	s.Host, s.Mode = string(host), string(mode)
	line := "hub: " + s.State
	if s.Reason != "" {
		line += " (" + s.Reason + ")"
	}
	if s.State == hub.StateRunning {
		line += fmt.Sprintf(", %s%s, %d phone(s)", s.Transport, hubRelayNote(s.Relay, time.Now()), s.Phones)
	}
	rec, err := hubRecordingsValue(dir)
	if err != nil {
		return err
	}
	line += ", recordings " + rec
	// The recordings an adoption kept on the Mac (in the transcriber's
	// folder on a desktop host). Never fails the status.
	var kept *adopt.KeptRecordings
	if keptRec, err := hubRecordingsDir(dir); err == nil {
		kept = hubKeptRecordings(cmd, dir, keptRec)
	}
	if kept != nil {
		line += fmt.Sprintf(", %d recording(s) kept in %s", kept.Count, kept.Dir)
	}
	if mode == hub.ModeLive && s.Reason == hub.ReasonNoRelayOrigin {
		line += "\n" + hubRelayOriginRemedy
	}
	if s.State == hub.StatePaused && s.Reason == hub.ReasonNoICloud {
		line += "\n" + hubNoICloudLine
	}
	out := hubStatusJSON{Status: s, Recordings: rec, KeptRecordings: kept, Name: hub.DisplayName(dir), Transcriber: hubTranscriberSeen(dir)}
	var aohNote string
	out.AOHRemoved, aohNote = aohHubStatusNote(dir, s.AOH)
	line += aohNote
	out.Epoch, out.EpochAgeDays = hubEpochFacts(dir, time.Now())
	return hubPrint(cmd, asJSON, out, line)
}

// hubRelayNote is `hub status`'s note on a relay that is not connected
// (#1873): " unavailable since 15:22 (last saved 15:20)", with "never saved"
// before the first save of this run; "" while connected or with no relay.
// Times are local, with the date when not today; an unreadable time is
// left out rather than failing the status.
func hubRelayNote(r *hub.RelayHealth, now time.Time) string {
	if r == nil || r.State == "" || r.State == hub.RelayConnected {
		return ""
	}
	note := " " + r.State
	if since, err := time.Parse(time.RFC3339, r.Since); err == nil {
		note += " since " + hubClock(since, now)
	}
	if saved, err := time.Parse(time.RFC3339, r.LastSavedAt); err == nil {
		note += " (last saved " + hubClock(saved, now) + ")"
	} else if r.LastSavedAt == "" {
		note += " (never saved since the hub started)"
	}
	return note
}

// hubClock is t in now's zone as "15:04", or "Jan 2 15:04" on another day.
func hubClock(t, now time.Time) string {
	t = t.In(now.Location())
	if y, m, d := t.Date(); y == now.Year() && m == now.Month() && d == now.Day() {
		return t.Format("15:04")
	}
	return t.Format("Jan 2 15:04")
}

// hubStatusJSON is `hub status --json`: the runtime's status plus the
// recording switch, the recordings an adoption kept and the name phones show
// for the hub (additive keys; kept_recordings absent at count 0).
type hubStatusJSON struct {
	hub.Status
	Recordings     string                `json:"recordings"`
	KeptRecordings *adopt.KeptRecordings `json:"kept_recordings,omitempty"`
	Name           string                `json:"name"`
	// Transcriber: a Desktop transcriber ever sent a heartbeat (recordings
	// can be turned on); false before one did or with no sidecar.
	Transcriber bool `json:"transcriber"`
	// Epoch is the current key epoch and EpochAgeDays its age in whole days;
	// null when the sidecar or its epochs cannot be read.
	Epoch        *uint32 `json:"epoch"`
	EpochAgeDays *int    `json:"epoch_age_days"`
	// AOHRemoved: this host was an always-on host removed from the
	// workspace (AOH Task 35, aoh-removed.json).
	AOHRemoved bool `json:"aoh_removed,omitempty"`
}

// hubEpochFacts reads the current epoch and its age from the sidecar
// read-only; nil, nil when there is none.
func hubEpochFacts(dir string, now time.Time) (*uint32, *int) {
	st, err := state.OpenReadOnly(dir)
	if err != nil {
		return nil, nil
	}
	defer func() { _ = st.Close() }()
	epochs, err := st.Epochs()
	if err != nil || len(epochs) == 0 {
		return nil, nil
	}
	cur := epochs[len(epochs)-1]
	days := max(int(now.Sub(cur.CreatedAt)/(24*time.Hour)), 0)
	return &cur.Epoch, &days
}

// hubTranscriberSeen reads whether a Desktop heartbeat ever arrived; any
// failure reads as no.
func hubTranscriberSeen(dir string) bool {
	st, err := state.OpenReadOnly(dir)
	if err != nil {
		return false
	}
	defer func() { _ = st.Close() }()
	_, seen, err := st.DesktopHost(time.Now())
	return err == nil && seen
}

func runHubPhones(cmd *cobra.Command, _ []string) error {
	asJSON, _ := cmd.Flags().GetBool("json")
	dir, err := hubDir()
	if err != nil {
		return err
	}
	out := []hubPhoneJSON{}
	st, err := state.OpenReadOnly(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist): // no sidecar yet: no phones
	case err != nil:
		return err
	default:
		devices, err := st.Devices()
		active, _, aerr := st.Meta(switcher.MetaTransport)
		if err := errors.Join(err, aerr); err != nil {
			_ = st.Close()
			return err
		}
		out = hubPhoneRows(cmd, st, dir, devices, active)
		_ = st.Close()
	}
	if asJSON {
		return hubPrint(cmd, true, out, "")
	}
	if len(out) == 0 {
		_, err := fmt.Fprintln(cmd.OutOrStdout(), "no linked phones")
		return err
	}
	for _, p := range out {
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s  %s  linked %s  %s\n", p.DeviceID, p.Name, p.LinkedAt, p.Transport); err != nil {
			return err
		}
	}
	return nil
}

// hubPhoneRows is the devices as `hub phones` lists them, with the
// indicators. A failed read of the alert ledger, the status file or a
// phone's held actions leaves those indicators null with one warning on
// stderr; the phones are listed either way.
func hubPhoneRows(cmd *cobra.Command, st *state.Store, dir string, devices []state.Device, active string) []hubPhoneJSON {
	warn := func(what string, err error) {
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "hub phones: %s unreadable (%v): shown as unknown\n", what, err)
	}
	alerts, aerr := st.LastAlertOutcomes(time.Now().Add(-hub.AlertOutcomeWindow))
	if aerr != nil {
		warn("the alert outcomes", aerr)
	}
	status, serr := hub.ReadStatus(dir)
	if serr != nil {
		warn("the hub status", serr)
	}
	onRelay := serr == nil && (status.State == hub.StateRunning || status.State == hub.StatePaused) &&
		status.Transport == wire.TransportRelay && status.PayingPhones != nil
	var ephemeral []string
	if epochs, eerr := st.Epochs(); eerr != nil {
		warn("the epochs", eerr)
	} else if len(epochs) > 0 {
		var kerr error
		if ephemeral, kerr = st.EpochRelayKeyDevices(epochs[len(epochs)-1].Epoch); kerr != nil {
			warn("the relay keys", kerr)
		}
	}
	heldWarned := false
	out := make([]hubPhoneJSON, 0, len(devices))
	for _, d := range devices {
		p := hubPhone(d, active)
		p.Keys = "static"
		if slices.ContainsFunc(ephemeral, func(id string) bool { return strings.EqualFold(id, d.ID) }) {
			p.Keys = "ephemeral"
		}
		if n, err := st.HeldCount(d.ID); err == nil {
			if d.ResendRequestedFrom > 0 {
				n++ // the open gap
			}
			p.Undelivered = &n
		} else if !heldWarned {
			heldWarned = true
			warn("the held actions", err)
		}
		if onRelay {
			paying := slices.Contains(status.PayingPhones, d.ID)
			p.Paying = &paying
		}
		if serr == nil {
			f := status.ApnsFailures[d.ID] // nil map (unknown) reads as none
			p.ApnsFailure, p.ApnsFailureAt = &f.Reason, &f.At
			full := slices.Contains(status.MailboxFullPhones, d.ID)
			p.MailboxFull = &full
		}
		if aerr == nil {
			a := alerts[d.ID]
			p.Alerts = &a
		}
		out = append(out, p)
	}
	return out
}

// hubPhoneTransportPending is `hub phones`' transport for a phone linked over
// the relay that the relay has not yet listed as holding the hub in a slot
// (no vouch_hub + promote_pairing seen yet).
const hubPhoneTransportPending = "pending"

// hubPhone is a linked devices row as `hub phones` shows it, with the
// transport the phone is on as the hub knows it: a phone that came over the
// relay has its relay device id (pending until the relay admitted the hub
// for it), one adopted from the Swift hub's sidecar or linked over CloudKit
// does not and is on CloudKit. An admitted relay phone of a hub with two
// transports (active = hub_meta.transport, "" elsewhere) follows the hub's
// switch: it is on CloudKit while the hub is.
func hubPhone(d state.Device, active string) hubPhoneJSON {
	tr := wire.TransportCloudKit
	switch {
	case d.RelayDeviceID != "" && d.RelayAdmittedAt.IsZero():
		tr = hubPhoneTransportPending
	case d.RelayDeviceID != "" && active != wire.TransportCloudKit:
		tr = wire.TransportRelay
	}
	return hubPhoneJSON{
		DeviceID: d.ID, Name: d.Name, Scope: d.Scope, LinkedAt: d.LinkedAt.UTC().Format(time.RFC3339),
		TypingAllowed: d.TypingAllowed, TypingRequested: d.TypingRequested,
		PermissionsAllowed: d.PermissionsAllowed, PermissionsRequested: d.PermissionsRequested,
		StartSessionsAllowed: d.StartSessionsAllowed, StartSessionsGranted: d.StartSessionsGranted,
		NotificationsOff: d.NotificationsOff, ChatAllowed: d.ChatAllowed, Ordered: d.Ordered, LastAppliedActionSeq: d.LastAppliedActionSeq, Transport: tr,
		Model: d.Model, AppVersion: d.AppVersion, LastContactAt: rfc3339OrEmpty(d.LastContactAt), WorkAlertsOff: d.WorkAlertsOff,
	}
}

// rfc3339OrEmpty is t in RFC 3339 UTC, "" for the zero time.
func rfc3339OrEmpty(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func runHubUnlink(cmd *cobra.Command, args []string) error {
	if err := refuseUnderAgent(hubUnlinkVerb); err != nil {
		return err
	}
	asJSON, _ := cmd.Flags().GetBool("json")
	device := strings.ToUpper(args[0])
	_, err := hubWrite(hub.ControlRequest{Op: hub.OpUnlink, Device: device},
		func(dir string, st *state.Store) (hub.ControlAnswer, error) {
			if err := hub.UnlinkOffline(dir, st, device, hubNow); err != nil {
				return hub.ControlAnswer{Error: hub.LinkErrClass(err)}, nil // worded as over the socket
			}
			return hub.ControlAnswer{OK: true, DeviceID: device}, nil
		})
	if err != nil {
		return err
	}
	return hubPrint(cmd, asJSON, hubUnlinkJSON{DeviceID: device, Unlinked: true}, "unlinked "+device)
}

func runHubAllow(cmd *cobra.Command, args []string) error {
	if err := refuseUnderAgent(hubAllowVerb); err != nil {
		return err
	}
	asJSON, _ := cmd.Flags().GetBool("json")
	revoke, _ := cmd.Flags().GetBool("revoke")
	device, grant, on := strings.ToUpper(args[0]), args[1], !revoke
	switch link.Grant(grant) {
	case link.GrantTyping, link.GrantPermissions, link.GrantStartSessions, link.GrantChat:
	default:
		return hubAnswerError(hub.ControlAnswer{Error: hub.ErrClassUnknownGrant})
	}
	_, err := hubWrite(hub.ControlRequest{Op: hub.OpAllow, Device: device, Grant: grant, On: on},
		func(_ string, st *state.Store) (hub.ControlAnswer, error) {
			if err := hub.AllowOffline(st, device, link.Grant(grant), on, hubNow); err != nil {
				return hub.ControlAnswer{Error: hub.LinkErrClass(err)}, nil
			}
			return hub.ControlAnswer{OK: true}, nil
		})
	if err != nil {
		return err
	}
	verb := "allowed"
	if !on {
		verb = "revoked"
	}
	return hubPrint(cmd, asJSON, hubAllowJSON{DeviceID: device, Grant: grant, Allowed: on}, fmt.Sprintf("%s %s for %s", verb, grant, device))
}

func runHubName(cmd *cobra.Command, args []string) error {
	if err := refuseUnderAgent(hubNameVerb); err != nil {
		return err
	}
	asJSON, _ := cmd.Flags().GetBool("json")
	name := strings.TrimSpace(args[0])
	if name == "" || len([]rune(name)) > wire.MaxMacNameLength {
		return fmt.Errorf("the hub name must be 1 to %d characters", wire.MaxMacNameLength)
	}
	_, err := hubWrite(hub.ControlRequest{Op: hub.OpName, Name: name},
		func(_ string, st *state.Store) (hub.ControlAnswer, error) {
			return hub.ControlAnswer{OK: true, Name: name}, st.SetMeta(state.MetaDisplayName, name)
		})
	if err != nil {
		return err
	}
	return hubPrint(cmd, asJSON, hubNameJSON{Name: name}, "hub name set")
}

func runHubSetEnabled(on bool) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, _ []string) error {
		verb := hubDisableVerb
		if on {
			verb = hubEnableVerb
		}
		if err := refuseUnderAgent(verb); err != nil {
			return err
		}
		asJSON, _ := cmd.Flags().GetBool("json")
		if err := setHubEnabled(on); err != nil {
			return err
		}
		line := "hub turned off"
		if on {
			line = "hub turned on"
		}
		return hubPrint(cmd, asJSON, hubEnabledJSON{Enabled: on}, line)
	}
}

// setHubEnabled writes hub_meta.enabled through hubWrite (`hub enable|disable`
// and `service install`); on a headless host it creates the live hub dir.
// The caller has already refused an agent marker.
func setHubEnabled(on bool) error {
	op := hub.OpDisable
	if on {
		op = hub.OpEnable
	}
	_, err := hubWrite(hub.ControlRequest{Op: op},
		func(_ string, st *state.Store) (hub.ControlAnswer, error) {
			// The running hub's own rule: on is refused while the policy is off.
			if on && policy.MobileSync() == policy.MobileOff {
				return hub.ControlAnswer{Error: hub.ErrClassPolicyOff}, nil
			}
			return hub.ControlAnswer{OK: true}, st.SetMeta(state.MetaEnabled, strconv.Itoa(boolInt(on)))
		})
	return err
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// hubPairDial opens the pairing stream: one connection to the running hub
// for the whole pairing, so the confirm is checked against the code this
// stream showed.
func hubPairDial() (*hub.ControlClient, error) {
	dir, err := hubDir()
	if err != nil {
		return nil, err
	}
	c, err := hub.Dial(dir)
	if err != nil {
		return nil, errors.New("the hub is not running")
	}
	if err := c.Send(hub.ControlRequest{Op: hub.OpPair}); err != nil {
		_ = c.Close()
		return nil, errors.New("the hub is not running")
	}
	return c, nil
}

// runHubPair is `hub pair --json --stream` for scripts and the Desktop, or,
// with neither flag, the terminal flow (runHubPairTTY).
func runHubPair(cmd *cobra.Command, _ []string) error {
	if err := refuseUnderAgent(hubPairVerb); err != nil {
		return err
	}
	asJSON, _ := cmd.Flags().GetBool("json")
	stream, _ := cmd.Flags().GetBool("stream")
	if !asJSON && !stream {
		return runHubPairTTY(cmd)
	}
	if !asJSON || !stream {
		return usageError("hub pair takes --json and --stream together")
	}
	c, err := hubPairDial()
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	return pairStream(cmd, c)
}

// pairRead is one read off the pairing stream.
type pairRead struct {
	a   hub.ControlAnswer
	err error
}

// pairStream narrates the pairing on c as JSON lines and hands the owner's
// stdin answer to the hub. The stream is read while the owner decides: a
// sas line is printed again whenever the request of the phone on screen is
// replaced (a new request, code or moves_to_relay). An answer names the
// line it answers ({"confirm":…,"code":…,"moves_to_relay":…,"request":…}
// on stdin), and the hub refuses it, a yes or a no, code_changed when the
// request moved on. A yes may carry the owner's grants ({"grants":{…}}),
// passed to the hub as they are (#3547). Only while a single request was
// printed may a yes leave the line's keys out (that line stands in); after a
// replacement an answer, a yes or a no, without request is ambiguous. Either
// way the current sas line is printed again and the owner answers again. A
// request that moved to another pairing stream, or is gone from the hub,
// ends this one (no_request: refused expired_code); stdin closing without an
// answer ends it with no answer sent (errPairNoAnswer).
func pairStream(cmd *cobra.Command, c *hub.ControlClient) error {
	done := make(chan struct{})
	defer close(done)
	reads := make(chan pairRead)
	go func() {
		for {
			a, err := c.Next()
			select {
			case reads <- pairRead{a, err}:
			case <-done:
				return
			}
			if err != nil {
				return
			}
		}
	}()
	in := bufio.NewScanner(cmd.InOrStdin())
	var (
		device   string          // the phone whose code was shown, once a sas came
		shown    hubPairSAS      // the last sas line printed for device
		answers  chan pairAnswer // the owner's answer being read; nil when none is
		sent     bool            // a confirm is out and not answered yet
		replaced bool            // device's request was replaced after its first sas line
		ask      = func() chan pairAnswer {
			out := make(chan pairAnswer, 1) // never blocks a reader the stream outlived
			go func() { out <- readPairConfirm(in) }()
			return out
		}
	)
	// askAgain prints the current sas line again, then reads a new answer.
	askAgain := func() error {
		sent = false
		_ = c.SetReadDeadline(time.Time{})
		if err := hubPrint(cmd, true, shown, ""); err != nil {
			return err
		}
		answers = ask()
		return nil
	}
	for {
		var r pairRead
		select {
		case ans := <-answers:
			answers = nil
			req, ok, err := pairConfirmRequest(device, shown, replaced, ans)
			if err != nil {
				return err
			}
			if !ok {
				if err := askAgain(); err != nil {
					return err
				}
				continue
			}
			if err := c.Send(req); err != nil {
				return fmt.Errorf("the hub closed the pairing: %w", err)
			}
			sent = true
			_ = c.SetReadDeadline(time.Now().Add(hubPairAfterConfirm))
			continue
		case r = <-reads:
		}
		a, err := r.a, r.err
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				return hubPrint(cmd, true, hubPairRefused{Event: link.EventRefused, Reason: wire.RefusedExpiredCode}, "")
			}
			return fmt.Errorf("the hub closed the pairing: %w", err)
		}
		if a.Event == "" {
			if a.Error == hub.ErrClassHubOff {
				return errors.New("the hub is not running")
			}
			if a.Op == hub.OpConfirm && (a.Error == hub.ErrClassNoCode || a.Error == hub.ErrClassNoRequest) {
				// The request expired while the owner looked at the code.
				return hubPrint(cmd, true, hubPairRefused{Event: link.EventRefused, Reason: wire.RefusedExpiredCode}, "")
			}
			if a.Op == hub.OpConfirm && a.Error == hub.ErrClassCodeChanged {
				// The phone's request was replaced after the line the owner
				// answered: the current line is printed again (a newer one
				// still on its way is printed when it comes), and the owner
				// answers again.
				if err := askAgain(); err != nil {
					return err
				}
				continue
			}
			if err := hubAnswerError(a); err != nil {
				return err
			}
			continue
		}
		switch a.Event {
		case link.EventQR:
			var expires string
			if a.ExpiresAt != nil {
				expires = a.ExpiresAt.UTC().Format(time.RFC3339)
				if device == "" {
					_ = c.SetReadDeadline(a.ExpiresAt.Add(hubPairGrace))
				}
			}
			if err := hubPrint(cmd, true, hubPairQR{Event: a.Event, URL: a.URL, ExpiresAt: expires}, ""); err != nil {
				return err
			}
		case link.EventWaiting:
			if err := hubPrint(cmd, true, hubPairEvent{Event: a.Event}, ""); err != nil {
				return err
			}
		case link.EventSAS:
			if device != "" && !strings.EqualFold(a.DeviceID, device) {
				continue // another phone while this one waits for the owner
			}
			line := hubPairSAS{Event: a.Event, DeviceID: a.DeviceID, Name: a.Name, Code: a.Code, MovesToRelay: a.MovesToRelay,
				Request: a.Request, TypingRequested: a.TypingRequested, Grants: a.Grants, LinkedBefore: a.LinkedBefore}
			if device != "" && reflect.DeepEqual(line, shown) { // by value: the pointers differ
				continue
			}
			// A new name alone is the same request. Defensive: the hub
			// emits no sas for an unchanged request (pendingUnchanged), so
			// a name-only line does not come from it today.
			replaced = replaced || device != "" && (line.Code != shown.Code ||
				line.MovesToRelay != shown.MovesToRelay || line.Request != shown.Request)
			device, shown = a.DeviceID, line
			if !sent {
				_ = c.SetReadDeadline(time.Time{})
			}
			if err := hubPrint(cmd, true, line, ""); err != nil {
				return err
			}
			if answers == nil && !sent {
				answers = ask()
			}
		case link.EventLinked:
			if device == "" || !strings.EqualFold(a.DeviceID, device) {
				continue
			}
			return hubPrint(cmd, true, hubPairLinked{Event: a.Event, DeviceID: a.DeviceID}, "")
		case link.EventRefused:
			if device != "" && !strings.EqualFold(a.DeviceID, device) {
				continue
			}
			return hubPrint(cmd, true, hubPairRefused{Event: a.Event, Reason: a.Reason}, "")
		}
	}
}

// errPairHubTooOld ends a pairing on a running hub older than this command:
// one that sends no request id, so no yes could name the request shown, or
// no grants, so it would drop the owner's choice.
var errPairHubTooOld = errors.New("the hub is out of date: restart Watchtower, then link again")

// errPairNoAnswer ends a pairing whose stdin closed without sending an
// answer: no confirm is sent. The stream's end still abandons its code as
// any closed stream does (a CloudKit code's waiting phones are refused
// not_confirmed).
var errPairNoAnswer = errors.New("stdin closed without sending an answer")

// pairConfirmRequest is the confirm for the owner's answer ans to device,
// whose last printed sas line is shown. An answer that leaves the request
// out is bound to shown's; a yes that leaves the code or moves_to_relay
// out takes shown's too while device's request was never replaced. After a
// replacement an answer, a yes or a no, without request is ambiguous
// (false: nothing is sent), and one with it is sent as given.
//
// Stdin closing first (ans.eof) is errPairNoAnswer: nothing is sent.
// A yes on a hub that names no request (shown.Request empty, a hub older
// than this command) is errPairHubTooOld whatever the answer carries:
// nothing could bind it to the request shown. So is a yes with grants to a
// line without them: the hub would link and ignore the choice (#3547). A no
// still goes through, and never carries grants.
func pairConfirmRequest(device string, shown hubPairSAS, replaced bool, ans pairAnswer) (hub.ControlRequest, bool, error) {
	req := hub.ControlRequest{Op: hub.OpConfirm, Device: device, Confirm: ans.confirm, Code: ans.code,
		MovesToRelay: ans.movesToRelay, Request: ans.request}
	if ans.confirm {
		req.Grants = ans.grants
	}
	switch {
	case ans.eof:
		return hub.ControlRequest{}, false, errPairNoAnswer
	case !ans.confirm:
		if req.Request == "" && shown.Request != "" {
			if replaced {
				return hub.ControlRequest{}, false, nil
			}
			req.Request = shown.Request
		}
		return req, true, nil
	case shown.Request == "", ans.grants != nil && shown.Grants == nil:
		return hub.ControlRequest{}, false, errPairHubTooOld
	case replaced:
		return req, ans.request != "", nil
	}
	if req.Code == "" {
		req.Code = shown.Code
	}
	if req.MovesToRelay == nil {
		moves := shown.MovesToRelay
		req.MovesToRelay = &moves
	}
	if req.Request == "" {
		req.Request = shown.Request
	}
	return req, true, nil
}

// pairAnswer is the owner's answer: confirm, the sas line answered (its
// code, moves_to_relay and request; "" and nil when the answer left them
// out) and the chosen grants. eof: stdin closed before any answer line.
type pairAnswer struct {
	eof          bool
	confirm      bool
	code         string
	movesToRelay *bool
	request      string
	grants       *link.PhoneGrants // nil: none chosen
}

// readPairConfirm reads the owner's
// {"confirm":true|false,"code":…,"moves_to_relay":…,"request":…,"grants":…}
// line (all but confirm optional). grants count on a yes alone, and need all
// four keys there; null or absent is none chosen. Anything else is a no, and
// stdin closing first is eof (no answer).
func readPairConfirm(in *bufio.Scanner) pairAnswer {
	for in.Scan() {
		line := strings.TrimSpace(in.Text())
		if line == "" {
			continue
		}
		var c hubPairConfirm
		if json.Unmarshal([]byte(line), &c) != nil || c.Confirm == nil {
			return pairAnswer{}
		}
		ans := pairAnswer{confirm: *c.Confirm, code: c.Code, movesToRelay: c.MovesToRelay, request: c.Request}
		if ans.confirm && len(c.Grants) > 0 && json.Unmarshal(c.Grants, &ans.grants) != nil {
			return pairAnswer{} // a yes that cannot be read is never a yes
		}
		return ans
	}
	return pairAnswer{eof: true}
}
