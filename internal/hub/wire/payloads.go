package wire

import (
	"crypto/ecdh"
	"encoding/json"
)

// Action echo statuses (RC §5): final ones end an action, non-final ones are
// progress.
const (
	StatusPending   = "pending"
	StatusReceived  = "received"
	StatusHeld      = "held"
	StatusApplied   = "applied"
	StatusFailed    = "failed"
	StatusExpired   = "expired"
	StatusCancelled = "cancelled"
)

// Control record kinds (`c-<uuid>`).
const (
	ControlResendFrom     = "resend_from"
	ControlSkipTo         = "skip_to"
	ControlEpochAck       = "epoch_ack"
	ControlSwitch         = "transport_switch"
	ControlSwitched       = "transport_switched"
	ControlSwitchRejected = "transport_switch_rejected"
	ControlHubOnRelay     = "hub_on_relay"

	// SwitchedByEntitlement is transport_switched's by when the relay
	// entitlement lapsed rather than a phone asking.
	SwitchedByEntitlement = "entitlement_expired"
	// The transport_switch_rejected reasons: within the anti-flap window
	// (with retry_after_s); toward the relay from a phone the relay account
	// does not list as paying (owner decision pending, ask #941); the hub
	// could not record the request (with retry_after_s: ask again), or toward
	// CloudKit its last polls failed (the same answer); a hub that cannot
	// switch (no second transport).
	SwitchTooSoon      = "too_soon"
	SwitchNotPaying    = "not_paying"
	SwitchUnavailable  = "unavailable"
	SwitchNotSupported = "not supported yet"
)

// Heartbeat flavors and sharing states.
const (
	FlavorDefault    = "default"
	FlavorCorp       = "corp"
	SharingAvailable = "available"
	SharingNone      = "none"
	SharingUnavail   = "unavailable"
)

// Heartbeat hub kinds (#1783): what the phone calls the hub. "mac" is a hub
// run beside the Watchtower app (the app's menus exist there); "server" is a
// headless hub. An older hub sends no kind, which the phone reads as "mac".
const (
	HubKindMac    = "mac"
	HubKindServer = "server"
)

// FlavorOf is the heartbeat flavor of a build flavor (the build profile's
// BUILD_FLAVOR, Desktop's WTBuildFlavor; HubIdentity.flavor): none or "dev"
// is the default build, any other is a corporate build.
func FlavorOf(buildFlavor string) string {
	if buildFlavor == "" || buildFlavor == "dev" {
		return FlavorDefault
	}
	return FlavorCorp
}

// ActionRequest is a phone action and, rewritten by the hub, its echo. The
// kind stays a string: an unknown kind is answered, not rejected on decode.
type ActionRequest struct {
	ID           string                     `json:"id"`
	Kind         string                     `json:"kind"`
	EntityID     *string                    `json:"entity_id,omitempty"`
	Params       map[string]json.RawMessage `json:"params"`
	CreatedAt    Time                       `json:"created_at"`
	Status       string                     `json:"status"`
	ErrorMessage *string                    `json:"error_message,omitempty"`
	DeviceID     *string                    `json:"device_id,omitempty"`
	HubID        *string                    `json:"hub_id,omitempty"`
	Reason       *string                    `json:"reason,omitempty"`
	Result       map[string]json.RawMessage `json:"result,omitempty"`
	// ActionSeq is the per-phone order number inside the sealed payload; nil
	// takes the legacy (unordered) path.
	ActionSeq *uint64 `json:"action_seq,omitempty"`
}

// Control is the sealed body of a control record `c-<uuid>` (relay design
// §4.2, sim rules 9-12; relay client spec §5). Fields by kind:
//
//	resend_from, skip_to           Seq
//	epoch_ack                      Epoch (NextKX: the phone's offered relay key)
//	transport_switch               Target (phone -> hub; Reason on entitlement_expired)
//	transport_switched             Target, Epoch, By, At, Keybox (the new epoch's sealed keybox)
//	transport_switch_rejected      Reason, RetryAfterS
//	hub_on_relay                   none
type Control struct {
	ID       string  `json:"id"`
	Kind     string  `json:"kind"`
	DeviceID *string `json:"device_id,omitempty"`
	HubID    *string `json:"hub_id,omitempty"`
	Seq      *uint64 `json:"seq,omitempty"`
	Epoch    *uint32 `json:"epoch,omitempty"`
	// Target is a transport: TransportRelay or TransportCloudKit.
	Target *string `json:"target,omitempty"`
	// By is the device id of the phone whose switch this answers, or
	// SwitchedByEntitlement.
	By *string `json:"by,omitempty"`
	At *Time   `json:"at,omitempty"`
	// Keybox, inside transport_switched, is the unpadded base64url of the
	// sealed keybox-<DEVICE_ID> envelope of the new epoch for that phone
	// (signed by hub_sig, sealed to its dev_kx: the bytes the data zone
	// would carry). A phone reads a value that is not a string as no keybox.
	Keybox *string `json:"keybox,omitempty"`
	Reason *string `json:"reason,omitempty"`
	// RetryAfterS is whole seconds (the relay proto's retry_after_s).
	RetryAfterS *uint32 `json:"retry_after_s,omitempty"`
	// NextKX, inside epoch_ack, is the phone's offered ephemeral X25519
	// public key for its next relay keys (relay client Phase 5), unpadded
	// base64url of 32 bytes. Absent from a phone that offers none; a hub that
	// predates it ignores the key.
	NextKX *string `json:"next_kx,omitempty"`
}

// Marker is the transport marker's payload for a transport_switched c
// (protocol §7.6, phone contract point 4): c without its keybox and
// device_id, the same for every phone.
func (c Control) Marker() Control {
	c.Keybox, c.DeviceID = nil, nil
	return c
}

// Transport marker record: plain kind "transport", id "marker", in a
// transport's data zone.
const (
	MarkerKind  = "transport"
	MarkerPlain = MarkerKind + "-marker"
)

// HeartbeatAccount is one read-only account row: label and status only.
type HeartbeatAccount struct {
	Kind   string `json:"kind"`
	Label  string `json:"label"`
	Status string `json:"status"`
}

// HeartbeatStamp is the heartbeat's copy in a relay phone's mailbox (#2771,
// record and kind "heartbeat", sealed hub → phone): the stamp of the data
// zone's Heartbeat, so a phone that reads its mailbox's tail first learns the
// Mac is alive before it catches the data tail up, and the first-load hint.
type HeartbeatStamp struct {
	UpdatedAt Time `json:"updated_at"`
	// FirstLoad is absent from an older hub (HeartbeatCapabilities.FirstLoad),
	// and when the hub could not tell.
	FirstLoad *FirstLoad `json:"first_load,omitempty"`
}

// FirstLoad tells a newly linked phone how much the data zone will hold and
// when all of it is there (#3549).
type FirstLoad struct {
	// Link is the phone's link nonce: a hint of an earlier link is not this one's.
	Link string `json:"link"`
	// Epoch is the hub's key epoch the hint is about; a rotation starts anew.
	Epoch uint32 `json:"epoch"`
	// Ready: every record is in the zone, but for the kinds in Missing.
	Ready bool `json:"ready"`
	// Kinds is the number of records to expect per kind; absent before the
	// hub counted them.
	Kinds map[string]int `json:"kinds,omitempty"`
	// Missing names the kinds Ready did not wait for.
	Missing []string `json:"missing,omitempty"`
}

// Heartbeat is the hub's liveness record (record name "heartbeat").
type Heartbeat struct {
	UpdatedAt     Time               `json:"updated_at"`
	AppVersion    string             `json:"app_version"`
	HubID         string             `json:"hub_id"`
	MacName       string             `json:"mac_name"`
	Flavor        string             `json:"flavor"`
	LastPublishAt *Time              `json:"last_publish_at,omitempty"`
	LastRelayAt   *Time              `json:"last_relay_at,omitempty"`
	RelayBacklog  int                `json:"relay_backlog"`
	Accounts      []HeartbeatAccount `json:"accounts"`
	EnabledAt     Time               `json:"enabled_at"`
	OwnerUser     string             `json:"owner_user"`
	Sharing       string             `json:"sharing"`
	// HubKind is HubKindMac or HubKindServer; absent from an older hub.
	HubKind string `json:"hub_kind,omitempty"`
	// Capabilities is the host's switches (protocol §9); absent from an
	// older hub, which the phone reads as every capability on.
	Capabilities *HeartbeatCapabilities `json:"capabilities,omitempty"`
	// StuckSince is when the oldest kind still not going through whole
	// (a failed save, a refused or oversized record) first failed; absent
	// while every kind goes through and from an older hub (#1873).
	StuckSince *Time `json:"stuck_since,omitempty"`
	// BackgroundAI is whether background AI runs on the hub's Mac
	// (BackgroundAI* values, #1886); absent from an older hub and when the
	// hub reports none.
	BackgroundAI string `json:"background_ai,omitempty"`
	// AOHReason is why the always-on hub needs the owner (the first reason
	// of its status block, AOH Task 26: format_mismatch, relay_unavailable,
	// clock_unsynced, llm_route_refused, llm_login_expired, needs_relay,
	// account_unmapped, reseeding, removed_suspected); absent when none and
	// from a hub with no always-on link.
	AOHReason string `json:"aoh_reason,omitempty"`
	// AOHLink is the hub's finished always-on link (AOH Task 31): what the
	// phone pairs its two hubs into one workspace by; absent with no
	// finished link and from an older hub.
	AOHLink *HeartbeatAOHLink `json:"aoh_link,omitempty"`
}

// HeartbeatAOHLink is the heartbeat's aoh_link. HostID and PeerHostID are
// the link's host ids (aoh.json's hub_id: the ids the peer zone's lease
// names its holder and last writer by), not the heartbeat's hub_id. The
// phone forms a workspace only from two of its hubs that name each other
// under one WorkspaceLinkID, one primary and one aoh.
type HeartbeatAOHLink struct {
	WorkspaceLinkID string `json:"workspace_link_id"`
	// Role is this hub's role in the link: primary | aoh.
	Role       string `json:"role"`
	HostID     string `json:"host_id"`
	PeerHostID string `json:"peer_host_id"`
}

// The heartbeat's background_ai values: allowed runs; paused is the owner's
// (or an unanswered) state; organization is a pause the organization forces.
const (
	BackgroundAIAllowed      = "allowed"
	BackgroundAIPaused       = "paused"
	BackgroundAIOrganization = "organization"
)

// HeartbeatCapabilities is the heartbeat's capabilities object. Recordings
// is "on" or "off"; an unknown value reads as not off. Chat is the AI chat
// from the phone (iPhone chat §4.8): "on" only while the hub runs on the
// relay with the daemon's chat engine; the phone shows chat only on an
// explicit "on" (an absent key is an older hub). ChatReason says why it is
// "off": not_relay, runner_down or policy (an older hub may still send
// desktop_too_old, which the phone keeps reading).
//
// Inbox is the phone Inbox (mobile Inbox spec §6): InboxOn, or
// InboxPolicyOff with InboxReason InboxOffPolicy under the organization's
// workbench_only policy; an absent key is an older hub, as for chat.
type HeartbeatCapabilities struct {
	Recordings string `json:"recordings,omitempty"`
	Chat       string `json:"chat,omitempty"`
	ChatReason string `json:"chat_reason,omitempty"`
	// ChatActions names the chat approval decisions beyond approve and
	// reject that chat_action_answer takes (mobile Inbox spec §12.9):
	// ChatActionsRetryDismiss while chat is on; absent from an older hub,
	// whose phone then offers no Retry or Dismiss in the chat.
	ChatActions string `json:"chat_actions,omitempty"`
	Inbox       string `json:"inbox,omitempty"`
	InboxReason string `json:"inbox_reason,omitempty"`
	// InboxTune is the Inbox Tune chat over the relay (#2427, ask #1997):
	// InboxTuneOn from a hub that serves the tune_* kinds while chat is on;
	// absent otherwise and from an older hub, which answers the kinds as
	// unknown.
	InboxTune string `json:"inbox_tune,omitempty"`
	// BuiltinAlways is Allow always on a chat's built-in call card (#2595):
	// BuiltinAlwaysOn from a hub whose chat_action_answer and inbox.act take
	// `always`, while chat or the Inbox is on; absent from an older hub,
	// whose phone then offers only Allow and Deny.
	BuiltinAlways string `json:"builtin_always,omitempty"`
	// PressIDs says the hub's inbox.act honours the phone's press_id (#3277):
	// PressIDsOn while the Inbox is on; absent otherwise and from an older
	// hub, whose phone then does not resend a press under the same id.
	PressIDs string `json:"press_ids,omitempty"`
	// FirstLoad says the hub sends the first-load hint in the phone's
	// heartbeat copy (#3549): FirstLoadOn; absent from an older hub, whose
	// phone then does not wait for a hint.
	FirstLoad string `json:"first_load,omitempty"`
	// WatchmanStart says the hub takes watchman_start and
	// watchman_start_draft (#3675): WatchmanStartOn; absent without Watchman
	// and from an older hub, whose phone then does not offer the start.
	WatchmanStart string `json:"watchman_start,omitempty"`
	// MacLoad says the hub measures its Mac's load and takes
	// mac_load_request: MacLoadOn while the owner's switch is on; absent
	// otherwise and from an older hub, whose phone then shows no Mac load.
	MacLoad string `json:"mac_load,omitempty"`
}

// MacLoadOn is the mac_load capability of a hub that measures its Mac's load.
const MacLoadOn = "on"

// WatchmanStartOn is the watchman_start capability of a hub that starts a
// session with Watchman.
const WatchmanStartOn = "on"

// FirstLoadOn is the first_load capability of a hub that sends the first-load
// hint.
const FirstLoadOn = "on"

// PressIDsOn is the press_ids capability of a hub that dedupes Inbox presses
// by press_id.
const PressIDsOn = "on"

// BuiltinAlwaysOn is the builtin_always capability of a hub that takes
// Allow always.
const BuiltinAlwaysOn = "on"

// InboxTuneOn is the inbox_tune capability of a hub that serves the Tune
// kinds.
const InboxTuneOn = "on"

// The inbox capability's values and its off reason.
const (
	InboxOn        = "on"
	InboxPolicyOff = "policy_off"
	InboxOffPolicy = "policy"
)

// ChatActionsRetryDismiss is the chat_actions capability of a hub whose
// chat_action_answer takes retry and dismiss.
const ChatActionsRetryDismiss = "retry_dismiss"

// The chat capability's off reasons.
const (
	ChatOffNotRelay   = "not_relay"
	ChatOffRunnerDown = "runner_down"
	ChatOffPolicy     = "policy"
)

// RecordingsCapability is the capabilities object for the switch: "on" or
// "off". The phone offers recording unless it reads "off".
func RecordingsCapability(on bool) *HeartbeatCapabilities {
	if on {
		return &HeartbeatCapabilities{Recordings: "on"}
	}
	return &HeartbeatCapabilities{Recordings: "off"}
}

// DevicePayload is the phone's link record (the hello's plain device part).
// RelayDeviceID, RelayAuthPub and RelayIDSig are an upgraded phone's relay
// identity in its own device record (protocol §5.5): its hosted-relay
// device id, its relay_auth Ed25519 public key and that key's signature
// over link.RelayIDProofMessage, each unpadded base64url; the hub stores the
// id only when link.VerifyRelayIDProof accepts the three. Absent from older
// phones and from a phone with no relay identity.
type DevicePayload struct {
	DeviceID             string  `json:"device_id"`
	Name                 string  `json:"name"`
	Model                string  `json:"model"`
	AppVersion           string  `json:"app_version"`
	Scope                string  `json:"scope"`
	UserRecordName       string  `json:"user_record_name"`
	LinkNonce            *string `json:"link_nonce,omitempty"`
	Unlinked             *bool   `json:"unlinked,omitempty"`
	TypingRequested      bool    `json:"typing_requested"`
	StartSessions        bool    `json:"start_sessions"`
	PermissionsRequested *bool   `json:"permissions_requested,omitempty"`
	SeenAt               *Time   `json:"seen_at,omitempty"`
	UpdatedAt            Time    `json:"updated_at"`
	RelayDeviceID        string  `json:"relay_device_id,omitempty"`
	RelayAuthPub         string  `json:"relay_auth_pub,omitempty"`
	RelayIDSig           string  `json:"relay_id_sig,omitempty"`
	// WorkAlertsOff is the phone's "When work stops" switch being off (true or
	// absent, protocol §5.5): the hub sends this phone no relay alert.
	WorkAlertsOff *bool `json:"work_alerts_off,omitempty"`
	// NotificationsOff is the phone's iOS notification permission being off
	// (true; absent means on or unknown): the hub stores it and serves it
	// through `hub phones`, it never gates a push on it.
	NotificationsOff *bool `json:"notifications_off,omitempty"`
}

// DeviceHello is the plain payload of a hello, sealed to the hub's key.
// RelayDeviceID is the phone's own hosted-relay device id (lower-case
// unpadded base32 of SHA-256 of its relay_auth key), sent by a phone linking
// over the hosted relay so the hub can name it in set_hub_readers; absent on
// the CloudKit route and from phones that predate it. A phone that sends it
// also proves it in Device (relay_device_id, relay_auth_pub, relay_id_sig,
// as in its device record, #2387); only a proven id makes a pairing-slot
// hello a Relay link (link's slotRelayIDProof), an unproven one links
// without the move to Relay.
type DeviceHello struct {
	Device        DevicePayload `json:"device"`
	SigningKey    string        `json:"signing_key"`
	AgreementKey  string        `json:"agreement_key"`
	RelayDeviceID string        `json:"relay_device_id,omitempty"`
}

// KeyboxKeys are the epoch keys of a keybox, base64url of 32 bytes each.
type KeyboxKeys struct {
	Epoch            uint32  `json:"epoch"`
	DataKey          string  `json:"data_key"`
	AlertKey         string  `json:"alert_key"`
	MetaKey          string  `json:"meta_key"`
	PreviousEpoch    *uint32 `json:"previous_epoch,omitempty"`
	PreviousDataKey  *string `json:"previous_data_key,omitempty"`
	PreviousAlertKey *string `json:"previous_alert_key,omitempty"`
	// RelayKX names the ephemeral pair of this epoch's wt/relay/v2/ relay
	// keys; nil means the static wt/relay/v1/ keys (a phone with no offer, or
	// a hub that predates Phase 5).
	RelayKX *KeyboxRelayKX `json:"relay_kx,omitempty"`
	// PreviousRelayKX is RelayKX of PreviousEpoch.
	PreviousRelayKX *KeyboxRelayKX `json:"previous_relay_kx,omitempty"`
}

// KeyboxRelayKX is the ephemeral pair of one epoch's relay keys: the hub's
// drawn hub_eph public and the phone's offered dev_eph public it answers,
// unpadded base64url of 32 bytes each. The phone finds its private half by
// DevicePub.
type KeyboxRelayKX struct {
	HubPub    string `json:"hub_pub"`
	DevicePub string `json:"device_pub"`
}

// Keybox is the plain payload of a keybox: the grant plus, once the owner
// confirmed, the keys (a revoked keybox carries the grant only).
type Keybox struct {
	Grant DeviceGrant `json:"grant"`
	Keys  *KeyboxKeys `json:"keys,omitempty"`
	// To is the key the keybox is sealed to, read with it (never encoded):
	// a re-link landing between the read and the seal never moves a linked
	// keybox, keys and all, to the hello's unconfirmed key. nil: looked up
	// at seal time.
	To *ecdh.PublicKey `json:"-"`
}
