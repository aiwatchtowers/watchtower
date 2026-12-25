package wire_test

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"watchtower/internal/hub/identity"
	"watchtower/internal/hub/link"
	"watchtower/internal/hub/secure"
	"watchtower/internal/hub/wire"
)

type fixture struct {
	DeviceGrant []struct {
		Name          string          `json:"name"`
		RelayAuthSeed string          `json:"relay_auth_seed"`
		JSON          json.RawMessage `json:"json"`
		Expect        json.RawMessage `json:"expect"`
	} `json:"device_grant"`
	LinkPayload []struct {
		Name          string          `json:"name"`
		RelayAuthSeed string          `json:"relay_auth_seed"`
		URL           string          `json:"url"`
		Expect        json.RawMessage `json:"expect"`
		Error         string          `json:"error"`
	} `json:"link_payload"`
	DeviceHello []struct {
		Name          string          `json:"name"`
		RelayAuthSeed string          `json:"relay_auth_seed"`
		JSON          json.RawMessage `json:"json"`
		RelayCoder    string          `json:"relay_coder"`
	} `json:"device_hello"`
	Encoding []struct {
		Name        string          `json:"name"`
		Kind        string          `json:"kind"`
		Value       json.RawMessage `json:"value"`
		RelayCoder  string          `json:"relay_coder"`
		LinkEncoder string          `json:"link_encoder"`
	} `json:"encoding"`
	Heartbeat         []contractCase `json:"heartbeat"`
	UploadEcho        []contractCase `json:"upload_echo"`
	WorkbenchUpload   []contractCase `json:"workbench_upload"`
	TransportSwitched []contractCase `json:"transport_switched"`
	SwitchRejected    []contractCase `json:"transport_switch_rejected"`
	Action            []contractCase `json:"action"`
	Control           []contractCase `json:"control"`
	EpochAck          []contractCase `json:"epoch_ack"`
	Keybox            []contractCase `json:"keybox"`
	DevicePayload     []struct {
		Name          string          `json:"name"`
		RelayAuthSeed string          `json:"relay_auth_seed"`
		HubID         string          `json:"hub_id"`
		JSON          json.RawMessage `json:"json"`
		RelayCoder    string          `json:"relay_coder"`
		Proof         bool            `json:"proof"`
		Kit           struct {
			RelayDeviceID *string `json:"relay_device_id"`
		} `json:"kit"`
	} `json:"device_payload"`
}

// contractCase is a {name, json, expect, kit} case: json decoded and
// re-encoded by Go gives expect's bytes (the fixture writes it in Go's sorted
// key order); kit is the phone's reading.
type contractCase struct {
	Name   string          `json:"name"`
	JSON   json.RawMessage `json:"json"`
	Expect json.RawMessage `json:"expect"`
	Kit    map[string]any  `json:"kit"`
}

// names lists the cases' names in fixture order.
func names(cs []contractCase) []string {
	var out []string
	for _, c := range cs {
		out = append(out, c.Name)
	}
	return out
}

// recordingsOffered is the phone's reading (protocol §9): recording is
// offered unless the heartbeat says "off"; absent capabilities, unknown
// values and unknown keys read as on.
func recordingsOffered(hb wire.Heartbeat) bool {
	return hb.Capabilities == nil || hb.Capabilities.Recordings != "off"
}

// isMac is the phone's reading of the hub kind (#1783): an older hub sends
// none and is a Mac; "server" and an unknown kind are not.
func isMac(hb wire.Heartbeat) bool {
	return hb.HubKind == "" || hb.HubKind == wire.HubKindMac
}

func compact(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var b bytes.Buffer
	require.NoError(t, json.Compact(&b, raw))
	return b.String()
}

func errFor(t *testing.T, s string) error {
	t.Helper()
	switch s {
	case "newer_version":
		return wire.ErrNewerVersion
	case "older_version":
		return wire.ErrOlderVersion
	case "bad_hub_key":
		return wire.ErrBadHubKey
	case "missing_field":
		return wire.ErrMissingField
	}
	t.Fatalf("unknown error %q in fixture", s)
	return nil
}

// relayPair is the relay identity a case derives from its fixed seed: the
// base64url `relay_auth` public key and its relay device id.
func relayPair(t *testing.T, seed string) (pub, id string) {
	t.Helper()
	raw, err := base64.RawURLEncoding.DecodeString(seed)
	require.NoError(t, err)
	key := ed25519.NewKeyFromSeed(raw).Public().(ed25519.PublicKey)
	return base64.RawURLEncoding.EncodeToString(key), identity.RelayDeviceID(key)
}

// requireCoherentRelay checks that a case's relay_auth_pub and relay_device_id
// are the pair its seed derives (the hub derives both from one key).
func requireCoherentRelay(t *testing.T, seed, gotPub, gotID string) {
	t.Helper()
	if seed == "" {
		return
	}
	pub, id := relayPair(t, seed)
	require.Equal(t, pub, gotPub, "relay_auth_pub derives from the case's seed")
	require.Equal(t, id, gotID, "relay_device_id derives from the case's seed")
}

func TestHubContractFixture(t *testing.T) {
	raw, err := os.ReadFile("../../../WatchtowerKit/Tests/Fixtures/link/hub_contract_cases.json")
	require.NoError(t, err)
	var f fixture
	require.NoError(t, json.Unmarshal(raw, &f))
	require.NotEmpty(t, f.DeviceGrant)
	require.NotEmpty(t, f.LinkPayload)
	require.Len(t, f.DeviceHello, 5)

	for _, c := range f.DeviceGrant {
		t.Run("grant/"+c.Name, func(t *testing.T) {
			var g wire.DeviceGrant
			require.NoError(t, json.Unmarshal(c.JSON, &g))
			out, err := wire.Marshal(g)
			require.NoError(t, err)
			require.JSONEq(t, string(c.Expect), string(out))
			// The re-encoding is stable.
			var g2 wire.DeviceGrant
			require.NoError(t, json.Unmarshal(out, &g2))
			require.Equal(t, g, g2)
			requireCoherentRelay(t, c.RelayAuthSeed, g.RelayAuthPub, g.RelayDeviceID)
		})
	}
	for _, c := range f.LinkPayload {
		t.Run("link/"+c.Name, func(t *testing.T) {
			p, err := wire.ParseLinkURL(c.URL)
			if c.Error != "" {
				require.ErrorIs(t, err, errFor(t, c.Error))
				return
			}
			require.NoError(t, err)
			out, err := wire.Marshal(p)
			require.NoError(t, err)
			require.JSONEq(t, string(c.Expect), string(out))
			u, err := p.URL()
			require.NoError(t, err)
			p2, err := wire.ParseLinkURL(u)
			require.NoError(t, err)
			require.Equal(t, p, p2)
			require.Equal(t, c.URL, u, "Go writes the fixture's link bytes")
			requireCoherentRelay(t, c.RelayAuthSeed, p.RelayAuthPub, p.RelayDeviceID)
		})
	}
	for _, c := range f.DeviceHello {
		t.Run("hello/"+c.Name, func(t *testing.T) {
			var h wire.DeviceHello
			require.NoError(t, json.Unmarshal(c.JSON, &h))
			out, err := wire.Marshal(h)
			require.NoError(t, err)
			require.JSONEq(t, string(c.JSON), string(out))
			if c.RelayCoder != "" {
				require.Equal(t, c.RelayCoder, string(out), "Go writes the Kit's hello bytes")
			}
			switch c.Name {
			case "with_relay_id":
				_, id := relayPair(t, c.RelayAuthSeed)
				require.Equal(t, wire.DeviceHello{
					Device: h.Device, SigningKey: h.SigningKey, AgreementKey: h.AgreementKey, RelayDeviceID: id,
				}, h)
				require.Empty(t, h.Device.RelayIDSig, "an older phone's hello: no proof (#2387)")
			case "with_proven_relay_id", "proof_of_another_id":
				// The device data proves the seed's id (#2387); the hub's link
				// pins which hello it marks (TestHelloFixtureRelayIDRule).
				requireCoherentRelay(t, c.RelayAuthSeed, h.Device.RelayAuthPub, h.Device.RelayDeviceID)
				require.NotEmpty(t, h.Device.RelayIDSig)
				require.Equal(t, c.Name == "with_proven_relay_id", h.RelayDeviceID == h.Device.RelayDeviceID)
			case "without_relay_id":
				require.Empty(t, h.RelayDeviceID)
			case "bad_relay_id":
				// Decodes; the hub's link drops it (pinned in internal/hub/link's TestHelloFixtureRelayIDRule).
				require.NotEmpty(t, h.RelayDeviceID)
			default:
				t.Fatalf("unknown hello case %q", c.Name)
			}
		})
	}
	require.NotEmpty(t, f.Encoding)
	for _, c := range f.Encoding {
		t.Run("encoding/"+c.Name, func(t *testing.T) {
			var v any
			switch c.Kind {
			case "strings":
				v = map[string]string{}
			case "dates":
				v = map[string]wire.Time{}
			default:
				t.Fatalf("unknown kind %q", c.Kind)
			}
			require.NoError(t, json.Unmarshal(c.Value, &v))
			out, err := wire.Marshal(v)
			require.NoError(t, err)
			require.Equal(t, c.RelayCoder, string(out))
			if c.LinkEncoder != "" {
				out, err = wire.MarshalUnescapedSlashes(v)
				require.NoError(t, err)
				require.Equal(t, c.LinkEncoder, string(out))
			}
		})
	}
}

// TestHubContractFixture_RecordingSwitch: the heartbeat's capabilities and
// the upload echo's reason (protocol §7.7, §9).
func TestHubContractFixture_RecordingSwitch(t *testing.T) {
	raw, err := os.ReadFile("../../../WatchtowerKit/Tests/Fixtures/link/hub_contract_cases.json")
	require.NoError(t, err)
	var f fixture
	require.NoError(t, json.Unmarshal(raw, &f))
	require.ElementsMatch(t, []string{"capabilities_on", "capabilities_off", "capabilities_absent",
		"capabilities_unknown_value", "unknown_capability_key",
		"hub_kind_mac", "hub_kind_server", "hub_kind_unknown_value", "chat_on", "chat_actions_retry_dismiss", "builtin_always_on", "first_load_on", "chat_off_runner_down",
		"inbox_on", "inbox_policy_off", "stuck_since", "background_ai_organization", "aoh_link_and_reason"}, names(f.Heartbeat))
	require.ElementsMatch(t, []string{"failed_not_supported", "failed_expired", "received",
		"failed_legacy_no_reason"}, names(f.UploadEcho))
	for _, c := range f.Heartbeat {
		t.Run("heartbeat/"+c.Name, func(t *testing.T) {
			var hb wire.Heartbeat
			require.NoError(t, json.Unmarshal(c.JSON, &hb))
			out, err := wire.Marshal(hb)
			require.NoError(t, err)
			require.Equal(t, compact(t, c.Expect), string(out), "Go writes the fixture's heartbeat bytes")
			require.Equal(t, c.Kit["recordings_offered"], recordingsOffered(hb))
			require.Equal(t, c.Kit["is_mac"], isMac(hb))
			// #1873: stuck_since is absent unless a kind is stuck.
			if want, ok := c.Kit["stuck_since"].(float64); ok {
				require.NotNil(t, hb.StuckSince)
				require.Equal(t, int64(want), hb.StuckSince.Unix())
			} else {
				require.Nil(t, hb.StuckSince)
			}
			// #1886: background_ai is optional and travels as the fixture wrote it.
			bgAI, _ := c.Kit["background_ai"].(string)
			require.Equal(t, bgAI, hb.BackgroundAI)
			// AOH Task 31: aoh_reason and aoh_link are optional and travel as written.
			reason, _ := c.Kit["aoh_reason"].(string)
			require.Equal(t, reason, hb.AOHReason)
			if want, ok := c.Kit["aoh_link"].([]any); ok {
				require.NotNil(t, hb.AOHLink)
				require.Equal(t, want, []any{hb.AOHLink.WorkspaceLinkID, hb.AOHLink.Role, hb.AOHLink.HostID, hb.AOHLink.PeerHostID})
			} else {
				require.Nil(t, hb.AOHLink)
			}
			if want, ok := c.Kit["chat"]; ok {
				// iPhone chat §4.8: the phone shows chat only on an explicit "on".
				require.NotNil(t, hb.Capabilities)
				require.Equal(t, want, hb.Capabilities.Chat)
				reason, _ := c.Kit["chat_reason"].(string)
				require.Equal(t, reason, hb.Capabilities.ChatReason)
			}
			if want, ok := c.Kit["chat_actions"]; ok {
				// Mobile Inbox §12.9: the chat's Retry and Dismiss.
				require.NotNil(t, hb.Capabilities)
				require.Equal(t, want, hb.Capabilities.ChatActions)
			}
			if want, ok := c.Kit["builtin_always"]; ok {
				// #2595: Allow always on a chat's built-in call card.
				require.NotNil(t, hb.Capabilities)
				require.Equal(t, want, hb.Capabilities.BuiltinAlways)
			}
			if want, ok := c.Kit["press_ids"]; ok {
				// #3277: the hub honours the phone's press_id on an Inbox press.
				require.NotNil(t, hb.Capabilities)
				require.Equal(t, want, hb.Capabilities.PressIDs)
			}
			if want, ok := c.Kit["first_load"]; ok {
				// #3549: the hub sends the first-load hint in the heartbeat copy.
				require.NotNil(t, hb.Capabilities)
				require.Equal(t, want, hb.Capabilities.FirstLoad)
				require.Equal(t, wire.FirstLoadOn, hb.Capabilities.FirstLoad)
			}
			if want, ok := c.Kit["inbox"]; ok {
				// Mobile Inbox §6: "on", or "policy_off" with the reason.
				require.NotNil(t, hb.Capabilities)
				require.Equal(t, want, hb.Capabilities.Inbox)
				reason, _ := c.Kit["inbox_reason"].(string)
				require.Equal(t, reason, hb.Capabilities.InboxReason)
			}
			if c.Name == "capabilities_on" || c.Name == "capabilities_off" {
				// Go's own capabilities, built rather than decoded, are these bytes.
				hb.Capabilities = wire.RecordingsCapability(c.Name == "capabilities_on")
				out, err := wire.Marshal(hb)
				require.NoError(t, err)
				require.Equal(t, compact(t, c.Expect), string(out))
			}
		})
	}
	for _, c := range f.UploadEcho {
		t.Run("upload_echo/"+c.Name, func(t *testing.T) {
			// The hub echoes an upload as a key map: every key the phone wrote kept.
			var m map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(c.JSON, &m))
			out, err := wire.Marshal(m)
			require.NoError(t, err)
			require.Equal(t, compact(t, c.Expect), string(out))
			var echo struct {
				Status string  `json:"status"`
				Reason *string `json:"reason"`
			}
			require.NoError(t, json.Unmarshal(out, &echo))
			require.Equal(t, c.Kit["status"], echo.Status)
			if c.Kit["reason"] == nil {
				require.Nil(t, echo.Reason, "no reason key")
			} else {
				require.NotNil(t, echo.Reason)
				require.Equal(t, c.Kit["reason"], *echo.Reason)
			}
			require.Equal(t, c.Kit["keeps_audio"], echo.Status != wire.StatusReceived)
		})
	}
}

// TestHubContractFixture_WorkbenchUpload: the workbench_upload record the
// phone writes and the hub echoes (phone image paste spec §3): every key the
// phone wrote kept, the status and the closed reason.
func TestHubContractFixture_WorkbenchUpload(t *testing.T) {
	raw, err := os.ReadFile("../../../WatchtowerKit/Tests/Fixtures/link/hub_contract_cases.json")
	require.NoError(t, err)
	var f fixture
	require.NoError(t, json.Unmarshal(raw, &f))
	require.ElementsMatch(t, []string{"pending", "applied", "failed_not_an_image"}, names(f.WorkbenchUpload))
	for _, c := range f.WorkbenchUpload {
		t.Run(c.Name, func(t *testing.T) {
			var m map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(c.JSON, &m))
			out, err := wire.Marshal(m)
			require.NoError(t, err)
			require.Equal(t, compact(t, c.Expect), string(out))
			var echo struct {
				UploadID string  `json:"upload_id"`
				Status   string  `json:"status"`
				Reason   *string `json:"reason"`
			}
			require.NoError(t, json.Unmarshal(out, &echo))
			require.NotEmpty(t, echo.UploadID)
			require.Equal(t, c.Kit["status"], echo.Status)
			if c.Kit["reason"] == nil {
				require.Nil(t, echo.Reason, "no reason key")
			} else {
				require.NotNil(t, echo.Reason)
				require.Equal(t, c.Kit["reason"], *echo.Reason)
			}
		})
	}
}

func TestParseLinkURL_Refusals(t *testing.T) {
	_, err := wire.ParseLinkURL("https://example.com/link?d=e30")
	require.ErrorIs(t, err, wire.ErrNotALink)
	_, err = wire.ParseLinkURL("watchtower://link?d=e30=")
	require.ErrorIs(t, err, wire.ErrBadEncoding)
	_, err = wire.ParseLinkURL("watchtower://link?d=e30") // {}
	require.ErrorIs(t, err, wire.ErrMissingField)
	// {"v":4}: a required key is named.
	_, err = wire.ParseLinkURL("watchtower://link?d=eyJ2Ijo0fQ")
	require.ErrorIs(t, err, wire.ErrMissingField)
	require.ErrorContains(t, err, "hub_sig") // the Kit reads the hub keys first

	// "v": null is a missing v (the Kit's missingField), not an older version.
	_, err = wire.ParseLinkURL(linkURL(t, `{"v":null}`))
	require.ErrorIs(t, err, wire.ErrMissingField)
	require.ErrorContains(t, err, "v")

	// Kit order: a zero hub key is reported before a missing hub_id.
	zero := base64.RawURLEncoding.EncodeToString(make([]byte, 32))
	one := base64.RawURLEncoding.EncodeToString(append(make([]byte, 31), 1))
	_, err = wire.ParseLinkURL(linkURL(t, `{"v":4,"hub_sig":"`+zero+`","hub_kx":"`+one+`"}`))
	require.ErrorIs(t, err, wire.ErrBadHubKey)
	_, err = wire.ParseLinkURL(linkURL(t, `{"v":4,"hub_sig":"`+one+`","hub_kx":"`+one+`"}`))
	require.ErrorContains(t, err, "hub_id")
}

// TestHubContractFixture_TransportSwitched pins transport_switched (phone
// contract point 3): keybox is a base64url string of the sealed keybox
// envelope (a phone reads any other value as no keybox; the hub never writes
// one and refuses to read one), and the transport marker (point 4) is the
// control without keybox and device_id.
func TestHubContractFixture_TransportSwitched(t *testing.T) {
	raw, err := os.ReadFile("../../../WatchtowerKit/Tests/Fixtures/link/hub_contract_cases.json")
	require.NoError(t, err)
	var f fixture
	require.NoError(t, json.Unmarshal(raw, &f))
	byName := map[string]contractCase{}
	for _, c := range f.TransportSwitched {
		byName[c.Name] = c
	}
	require.Len(t, byName, 4)
	for _, c := range f.TransportSwitched {
		t.Run(c.Name, func(t *testing.T) {
			var ctl wire.Control
			err := json.Unmarshal(c.JSON, &ctl)
			if string(c.Expect) == "null" {
				require.Error(t, err, "Go never reads a keybox that is not a string")
				require.Nil(t, c.Kit["keybox"], "the phone reads it as no keybox")
				return
			}
			require.NoError(t, err)
			out, err := wire.Marshal(ctl)
			require.NoError(t, err)
			require.Equal(t, compact(t, c.Expect), string(out), "Go writes the fixture's bytes")
			require.Equal(t, wire.ControlSwitched, ctl.Kind)
			require.Equal(t, c.Kit["target"], *ctl.Target)
			require.InDelta(t, c.Kit["epoch"], float64(*ctl.Epoch), 0)
			if c.Kit["keybox"] == nil {
				require.Nil(t, ctl.Keybox)
			} else {
				require.Equal(t, c.Kit["keybox"], *ctl.Keybox)
				_, err := base64.RawURLEncoding.DecodeString(*ctl.Keybox)
				require.NoError(t, err, "unpadded base64url")
			}
		})
	}
	var switched wire.Control
	require.NoError(t, json.Unmarshal(byName["switched_with_keybox"].JSON, &switched))
	out, err := wire.Marshal(switched.Marker())
	require.NoError(t, err)
	require.Equal(t, compact(t, byName["transport_marker"].Expect), string(out), "the marker is the control minus keybox and device_id")
}

// TestHubContractFixture_SwitchRejected pins every
// transport_switch_rejected reason the hub writes and its retry_after_s.
func TestHubContractFixture_SwitchRejected(t *testing.T) {
	raw, err := os.ReadFile("../../../WatchtowerKit/Tests/Fixtures/link/hub_contract_cases.json")
	require.NoError(t, err)
	var f fixture
	require.NoError(t, json.Unmarshal(raw, &f))
	var reasons []string
	for _, c := range f.SwitchRejected {
		t.Run(c.Name, func(t *testing.T) {
			var ctl wire.Control
			require.NoError(t, json.Unmarshal(c.JSON, &ctl))
			out, err := wire.Marshal(ctl)
			require.NoError(t, err)
			require.Equal(t, compact(t, c.Expect), string(out))
			require.Equal(t, wire.ControlSwitchRejected, ctl.Kind)
			require.Equal(t, c.Kit["reason"], *ctl.Reason)
			if c.Kit["retry_after_s"] == nil {
				require.Nil(t, ctl.RetryAfterS)
			} else {
				require.InDelta(t, c.Kit["retry_after_s"], float64(*ctl.RetryAfterS), 0)
			}
		})
		reasons = append(reasons, c.Kit["reason"].(string))
	}
	require.ElementsMatch(t, []string{wire.SwitchTooSoon, wire.SwitchNotPaying, wire.SwitchUnavailable, wire.SwitchNotSupported}, reasons)
}

func linkURL(t *testing.T, js string) string {
	t.Helper()
	return "watchtower://link?d=" + base64.RawURLEncoding.EncodeToString([]byte(js))
}

// TestDevicePayloadCases pins a device record's relay id fields (Task 23) and
// its "When work stops" switch (work_alerts_off, Open decision 1, option A):
// Go reads and writes the Kit's bytes, and the hub's proof check
// (link.VerifyRelayIDProof) gives each case's `proof` verdict, which the Kit's
// RelayIDProof.verify gives too.
func TestDevicePayloadCases(t *testing.T) {
	raw, err := os.ReadFile("../../../WatchtowerKit/Tests/Fixtures/link/hub_contract_cases.json")
	require.NoError(t, err)
	var f fixture
	require.NoError(t, json.Unmarshal(raw, &f))
	names := map[string]bool{}
	for _, c := range f.DevicePayload {
		names[c.Name] = true
		t.Run(c.Name, func(t *testing.T) {
			var p wire.DevicePayload
			require.NoError(t, json.Unmarshal(c.JSON, &p))
			out, err := wire.Marshal(p)
			require.NoError(t, err)
			require.JSONEq(t, string(c.JSON), string(out))
			if c.RelayCoder != "" {
				require.Equal(t, c.RelayCoder, string(out), "Go writes the Kit's device record bytes")
			}
			hub, err := secure.ParseID(c.HubID)
			require.NoError(t, err)
			device, err := secure.ParseID(p.DeviceID)
			require.NoError(t, err)
			id, ok := link.VerifyRelayIDProof(hub, device, p)
			require.Equal(t, c.Proof, ok)
			if c.Proof {
				require.Equal(t, p.RelayDeviceID, id)
				requireCoherentRelay(t, c.RelayAuthSeed, p.RelayAuthPub, p.RelayDeviceID)
				require.NotNil(t, c.Kit.RelayDeviceID)
				require.Equal(t, *c.Kit.RelayDeviceID, id, "the Kit reads the id the hub takes")
			}
		})
	}
	for _, c := range f.DevicePayload {
		if c.Name != "work_alerts_off" {
			continue
		}
		var p wire.DevicePayload
		require.NoError(t, json.Unmarshal(c.JSON, &p))
		require.NotNil(t, p.WorkAlertsOff, "Go reads the Kit's key")
		require.True(t, *p.WorkAlertsOff)
	}
	for _, n := range []string{"with_proven_relay_id", "without_relay_id", "invalid_relay_id_reads_as_none",
		"wrong_key", "bad_signature", "other_hub", "work_alerts_off"} {
		require.True(t, names[n], "missing case %s", n)
	}
}

// TestHubContractFixture_EpochAckOffer pins epoch_ack with and without the
// phone's next relay key offer (next_kx, unpadded base64url of 32 bytes).
func TestHubContractFixture_EpochAckOffer(t *testing.T) {
	raw, err := os.ReadFile("../../../WatchtowerKit/Tests/Fixtures/link/hub_contract_cases.json")
	require.NoError(t, err)
	var f fixture
	require.NoError(t, json.Unmarshal(raw, &f))
	require.Equal(t, []string{"epoch_ack_with_offer", "epoch_ack_without_offer"}, names(f.EpochAck))
	for _, c := range f.EpochAck {
		t.Run(c.Name, func(t *testing.T) {
			var ctl wire.Control
			require.NoError(t, json.Unmarshal(c.JSON, &ctl))
			out, err := wire.Marshal(ctl)
			require.NoError(t, err)
			require.Equal(t, compact(t, c.Expect), string(out), "Go writes the fixture's bytes")
			require.Equal(t, wire.ControlEpochAck, ctl.Kind)
			require.InDelta(t, c.Kit["epoch"], float64(*ctl.Epoch), 0)
			if c.Kit["next_kx"] == nil {
				require.Nil(t, ctl.NextKX)
				return
			}
			require.Equal(t, c.Kit["next_kx"], *ctl.NextKX)
			pub, err := base64.RawURLEncoding.DecodeString(*ctl.NextKX)
			require.NoError(t, err, "unpadded base64url")
			require.Len(t, pub, 32)
		})
	}
}

// TestEpochAckOfferUnknownToOlderHubDecodes pins that a control decoder
// without next_kx (an older hub's wire.Control) and today's decoder both
// read an epoch_ack carrying fields they do not know: the offer costs an older
// hub nothing. json.Unmarshal into wire.Control is the hub's real decode path
// for a phone control (internal/hub/actions decodes, used by readControl and
// the standby reader); a stricter decoder there (DisallowUnknownFields) would
// drop every Phase 5 epoch_ack and must not be added.
func TestEpochAckOfferUnknownToOlderHubDecodes(t *testing.T) {
	payload := []byte(`{"device_id":"BBBBBBBB-0000-4000-8000-000000000002","epoch":3,` +
		`"future_field":{"x":1},"hub_id":"AAAAAAAA-0000-4000-8000-000000000001",` +
		`"id":"DDDDDDDD-0000-4000-8000-000000000004","kind":"epoch_ack",` +
		`"next_kx":"ISIjJCUmJygpKissLS4vMDEyMzQ1Njc4OTo7PD0-P0A"}`)
	var older struct {
		ID       string  `json:"id"`
		Kind     string  `json:"kind"`
		DeviceID *string `json:"device_id,omitempty"`
		HubID    *string `json:"hub_id,omitempty"`
		Epoch    *uint32 `json:"epoch,omitempty"`
	}
	require.NoError(t, json.Unmarshal(payload, &older))
	require.Equal(t, wire.ControlEpochAck, older.Kind)
	require.Equal(t, uint32(3), *older.Epoch)

	var ctl wire.Control
	require.NoError(t, json.Unmarshal(payload, &ctl), "the unknown future_field is ignored")
	require.Equal(t, uint32(3), *ctl.Epoch)
	require.NotNil(t, ctl.NextKX)
}

// TestHubContractFixture_KeyboxRelayKX pins the keybox's relay_kx and
// previous_relay_kx, and that an old-shape keybox decodes with both nil.
func TestHubContractFixture_KeyboxRelayKX(t *testing.T) {
	raw, err := os.ReadFile("../../../WatchtowerKit/Tests/Fixtures/link/hub_contract_cases.json")
	require.NoError(t, err)
	var f fixture
	require.NoError(t, json.Unmarshal(raw, &f))
	require.Equal(t, []string{"keybox_with_relay_kx", "keybox_old_shape"}, names(f.Keybox))
	pair := func(t *testing.T, want any, got *wire.KeyboxRelayKX) {
		t.Helper()
		if want == nil {
			require.Nil(t, got)
			return
		}
		require.NotNil(t, got)
		w := want.(map[string]any)
		require.Equal(t, w["hub_pub"], got.HubPub)
		require.Equal(t, w["device_pub"], got.DevicePub)
	}
	for _, c := range f.Keybox {
		t.Run(c.Name, func(t *testing.T) {
			var kb wire.Keybox
			require.NoError(t, json.Unmarshal(c.JSON, &kb))
			out, err := wire.Marshal(kb)
			require.NoError(t, err)
			require.Equal(t, compact(t, c.Expect), string(out), "Go writes the fixture's bytes")
			require.NotNil(t, kb.Keys)
			pair(t, c.Kit["relay_kx"], kb.Keys.RelayKX)
			pair(t, c.Kit["previous_relay_kx"], kb.Keys.PreviousRelayKX)
		})
	}
}

// TestHubContractFixture_ActionControl pins the action and control sections:
// each case's json decodes, and Go's re-encoding is the case's expect bytes
// (unknown keys dropped). The phone's reading (kit) is the Swift side's.
func TestHubContractFixture_ActionControl(t *testing.T) {
	raw, err := os.ReadFile("../../../WatchtowerKit/Tests/Fixtures/link/hub_contract_cases.json")
	require.NoError(t, err)
	var f fixture
	require.NoError(t, json.Unmarshal(raw, &f))
	require.Equal(t, []string{"ordered_pending", "legacy_pending", "ordered_echo_applied",
		"session_start_with_images", "unknown_future_key", "session_input_images",
		"board_target_create_uploads", "automation_run_with_input"}, names(f.Action))
	require.Equal(t, []string{"skip_to", "resend_from", "transport_switch_rejected",
		"transport_switched_with_keybox", "unknown_kind"}, names(f.Control))
	for _, c := range f.Action {
		t.Run("action/"+c.Name, func(t *testing.T) {
			var a wire.ActionRequest
			require.NoError(t, json.Unmarshal(c.JSON, &a))
			out, err := wire.Marshal(a)
			require.NoError(t, err)
			require.JSONEq(t, string(c.Expect), string(out))
		})
	}
	for _, c := range f.Control {
		t.Run("control/"+c.Name, func(t *testing.T) {
			var ctl wire.Control
			require.NoError(t, json.Unmarshal(c.JSON, &ctl))
			out, err := wire.Marshal(ctl)
			require.NoError(t, err)
			require.JSONEq(t, string(c.Expect), string(out))
		})
	}
}

// The heartbeat copy's first_load (#3549) is the record the phone's decoder
// reads: the fixture is shared with the Kit. Without a hint the stamp is what
// an older hub sends.
func TestFirstLoadStamp_MatchesTheSharedFixture(t *testing.T) {
	want, err := os.ReadFile("../../../WatchtowerKit/Tests/Fixtures/link/first_load_stamp.json")
	require.NoError(t, err)
	stamp := wire.HeartbeatStamp{
		UpdatedAt: wire.Time{Time: time.Unix(1_798_106_400, 0)},
		FirstLoad: &wire.FirstLoad{
			Link: "bGluay1ub25jZQ", Epoch: 3, Ready: true,
			Kinds:   map[string]int{"inbox_card": 240, "workbench": 3},
			Missing: []string{"calendar_event"},
		},
	}
	got, err := wire.Marshal(stamp)
	require.NoError(t, err)
	require.JSONEq(t, string(want), string(got))

	stamp.FirstLoad = nil
	got, err = wire.Marshal(stamp)
	require.NoError(t, err)
	require.Equal(t, `{"updated_at":1798106400}`, string(got))
}
