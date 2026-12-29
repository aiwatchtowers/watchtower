package slices

import (
	"context"
	"fmt"
	"log"
	"slices"
	"sync"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/hub/wire"
	"watchtower/internal/slackmode"
)

// Heartbeat limits and cadence (the Kit's HeartbeatPayload, the Swift
// MobileHubService).
const (
	// MaxHeartbeatAccounts is HeartbeatPayload.maxAccounts.
	MaxHeartbeatAccounts = 20
	// liveOnlyStatus is the status of the Slack row DBAccounts adds while
	// Slack is Live only; the phone's AccountStatusStyle reads it.
	liveOnlyStatus = "live"
	// MaxAccountLabel is HeartbeatAccount.maxLabelLength, in grapheme
	// clusters (the Swift String.prefix).
	MaxAccountLabel = 80
	// HeartbeatInterval: the heartbeat is restamped at least this often
	// (the phone calls a hub stale after 35 min); a change in its accounts
	// restamps it at once.
	HeartbeatInterval = 15 * time.Minute
	// AOHHeartbeatInterval is HeartbeatInterval on a linked always-on host:
	// the phone calls such a host Away after 5 min without a heartbeat
	// (AOH UI spec D8), so it restamps well inside that.
	AOHHeartbeatInterval = 2 * time.Minute
	// heartbeatAccountsTimeout bounds the heartbeat's accounts read: the main
	// database has one connection, and a stamp must not wait for its queue.
	heartbeatAccountsTimeout = 5 * time.Second
)

// HeartbeatFacts is what the heartbeat carries besides its stamp. Accounts
// reads the account rows (DBAccounts) and must heed its context, which ends
// after heartbeatAccountsTimeout; LastPublishAt, LastRelayAt and
// RelayBacklog may be nil (absent, absent, 0). Recordings reads the recording
// switch (protocol §9); nil carries no capabilities. Clock defaults to
// time.Now.
type HeartbeatFacts struct {
	HubID      string
	MacName    string
	AppVersion string
	Flavor     string
	// HubKind is wire.HubKindMac or wire.HubKindServer ("" = absent).
	HubKind       string
	EnabledAt     time.Time
	Accounts      func(ctx context.Context) ([]wire.HeartbeatAccount, error)
	LastPublishAt func() (time.Time, bool)
	LastRelayAt   func() (time.Time, bool)
	RelayBacklog  func() int
	// StuckSince is Publisher.StuckSince (nil: never stuck); its change
	// restamps the heartbeat at once, so the phone learns of a stuck kind
	// with the next full diff, not the next 15 min stamp (#1873).
	StuckSince func() (time.Time, bool)
	// FirstLoad: the hub sends the first-load hint with the heartbeat's copy
	// (#3549); false carries no capability.
	FirstLoad bool
	// WatchmanStart: the hub starts a session with Watchman from the phone
	// (watchman_start, #3675); false carries no capability.
	WatchmanStart bool
	// MacLoad says whether this Mac's load is measured now; nil or false
	// carries no capability.
	MacLoad    func() bool
	Recordings func() bool
	// Chat says whether the AI chat is on and, when off, why (wire.ChatOff*);
	// nil carries no chat capability.
	Chat func() (on bool, reason string)
	// Inbox says whether the phone Inbox is published (true) or the
	// organization's policy keeps it on the Mac (false: policy_off); nil
	// carries no inbox capability.
	Inbox func() bool
	// InboxTune says whether this hub serves the Inbox Tune kinds; the
	// capability is "on" only while Chat is on too. nil carries none.
	InboxTune func() bool
	// BackgroundAI is a wire.BackgroundAI* value ("" or nil: absent); a
	// change restamps the heartbeat at once, as caps does (#1886).
	BackgroundAI func() string
	// AOHReason is the heartbeat's aoh_reason ("" or nil: absent); a
	// change restamps the heartbeat at once.
	AOHReason func() string
	// AOHLink is the heartbeat's aoh_link (nil, or a nil result: absent); a
	// change restamps the heartbeat at once.
	AOHLink func() *wire.HeartbeatAOHLink
	// AOHHost says this hub is a linked always-on host (nil: it is not):
	// it restamps every AOHHeartbeatInterval.
	AOHHost func() bool
	Clock   func() time.Time
}

// HeartbeatSource is the hub's liveness record, record "heartbeat". It is
// restamped (updated_at and the counters read anew) when its accounts or the
// recording switch change and at least every HeartbeatInterval; between
// those it returns the same payload, so the 60 s full diff saves nothing. A failed accounts read, or
// one longer than heartbeatAccountsTimeout, keeps the accounts last carried
// (none before the first) and does not hold the stamp. owner_user is "" and
// sharing "none": a relay-only hub has no iCloud user and no share (gap 6).
//
// Phase-1 isolation: the accounts come from the database the hub is given;
// the runtime (Task 14) starts the hub only in a hubtest-* test workspace,
// so in phase 1 that is always the test workspace's database.
func HeartbeatSource(f HeartbeatFacts) Source {
	if f.Clock == nil {
		f.Clock = time.Now
	}
	return &heartbeatSource{f: f}
}

type heartbeatSource struct {
	f HeartbeatFacts

	mu       sync.Mutex
	accounts []wire.HeartbeatAccount    // what the current payload carries
	caps     wire.HeartbeatCapabilities // what the current payload carries (zero = none)
	stuck    time.Time                  // the stuck_since the current payload carries (zero = none)
	bgAI     string                     // the background_ai the current payload carries ("" = none)
	aoh      string                     // the aoh_reason the current payload carries ("" = none)
	aohLink  wire.HeartbeatAOHLink      // the aoh_link the current payload carries (zero = none)
	payload  []byte
	stamped  time.Time
	failing  bool // the accounts read failed last time (logged once per streak)
}

func (*heartbeatSource) Kind() Kind { return KindHeartbeat }

// HeartbeatStamper is what HeartbeatSource's source also is: the UpdatedAt of
// the heartbeat it built last, for the copy in each relay phone's mailbox
// (#2771).
type HeartbeatStamper interface {
	Stamped() time.Time
}

// Stamped is the UpdatedAt of the payload built last (zero before the first).
func (h *heartbeatSource) Stamped() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.stamped
}

// restampDue says whether the payload built last is old enough for a restamp.
// It never reads the accounts, only the clock and AOHHost (the link state's
// file); before the first payload there is nothing to restamp.
func (h *heartbeatSource) restampDue() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.payload != nil && h.dueLocked(h.f.Clock())
}

func (h *heartbeatSource) dueLocked(now time.Time) bool {
	every := HeartbeatInterval
	if h.f.AOHHost != nil && h.f.AOHHost() {
		every = AOHHeartbeatInterval
	}
	return now.Sub(h.stamped) >= every
}

func (h *heartbeatSource) Items(ctx context.Context) ([]Item, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	accounts, err := h.readAccounts(ctx)
	now := h.f.Clock() // after the read, which may take heartbeatAccountsTimeout
	if ctx.Err() != nil {
		// The cycle ended (a stop, a pause), not the read's own limit:
		// nothing is stamped.
		return nil, ctx.Err()
	}
	changed := false
	if err != nil {
		if !h.failing {
			log.Printf("hub slices: heartbeat accounts read failed (%s): last accounts kept", errClass(err))
		}
		h.failing = true
		accounts = h.accounts
	} else {
		h.failing = false
		changed = !slices.Equal(accounts, h.accounts)
	}
	var caps wire.HeartbeatCapabilities
	if h.f.Recordings != nil {
		caps = *wire.RecordingsCapability(h.f.Recordings())
	}
	if h.f.Chat != nil {
		if on, reason := h.f.Chat(); on {
			caps.Chat, caps.ChatActions = "on", wire.ChatActionsRetryDismiss
			caps.BuiltinAlways = wire.BuiltinAlwaysOn
			if h.f.InboxTune != nil && h.f.InboxTune() {
				caps.InboxTune = wire.InboxTuneOn
			}
		} else {
			caps.Chat, caps.ChatReason = "off", reason
		}
	}
	if h.f.Inbox != nil {
		if h.f.Inbox() {
			caps.Inbox, caps.BuiltinAlways = wire.InboxOn, wire.BuiltinAlwaysOn
			caps.PressIDs = wire.PressIDsOn
		} else {
			caps.Inbox, caps.InboxReason = wire.InboxPolicyOff, wire.InboxOffPolicy
		}
	}
	if h.f.FirstLoad {
		caps.FirstLoad = wire.FirstLoadOn
	}
	if h.f.WatchmanStart {
		caps.WatchmanStart = wire.WatchmanStartOn
	}
	if h.f.MacLoad != nil && h.f.MacLoad() {
		caps.MacLoad = wire.MacLoadOn
	}
	var stuck time.Time
	if h.f.StuckSince != nil {
		if at, ok := h.f.StuckSince(); ok {
			stuck = at
		}
	}
	var bgAI string
	if h.f.BackgroundAI != nil {
		bgAI = h.f.BackgroundAI()
	}
	var aoh string
	if h.f.AOHReason != nil {
		aoh = h.f.AOHReason()
	}
	var aohLink wire.HeartbeatAOHLink
	if h.f.AOHLink != nil {
		if l := h.f.AOHLink(); l != nil {
			aohLink = *l
		}
	}
	changed = changed || caps != h.caps || !stuck.Equal(h.stuck) || bgAI != h.bgAI || aoh != h.aoh || aohLink != h.aohLink
	if h.payload == nil || changed || h.dueLocked(now) {
		hb := h.build(now, accounts, caps, stuck, bgAI)
		hb.AOHReason = aoh
		if aohLink != (wire.HeartbeatAOHLink{}) {
			l := aohLink
			hb.AOHLink = &l
		}
		payload, err := wire.Marshal(hb)
		if err != nil {
			return nil, fmt.Errorf("slices: encoding the heartbeat: %w", err)
		}
		h.payload, h.accounts, h.caps, h.stuck, h.bgAI, h.aoh, h.aohLink, h.stamped = payload, accounts, caps, stuck, bgAI, aoh, aohLink, now
	}
	return []Item{{Payload: h.payload}}, nil
}

func (h *heartbeatSource) readAccounts(ctx context.Context) ([]wire.HeartbeatAccount, error) {
	if h.f.Accounts == nil {
		return []wire.HeartbeatAccount{}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, heartbeatAccountsTimeout)
	defer cancel()
	got, err := h.f.Accounts(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]wire.HeartbeatAccount, 0, min(len(got), MaxHeartbeatAccounts))
	for _, a := range got[:min(len(got), MaxHeartbeatAccounts)] {
		a.Label = wire.ClipGraphemes(a.Label, MaxAccountLabel)
		out = append(out, a)
	}
	return out, nil
}

func (h *heartbeatSource) build(now time.Time, accounts []wire.HeartbeatAccount, caps wire.HeartbeatCapabilities, stuck time.Time, bgAI string) wire.Heartbeat {
	if accounts == nil {
		accounts = []wire.HeartbeatAccount{} // the Kit's accounts is not optional: [] never null
	}
	hb := wire.Heartbeat{
		UpdatedAt: wire.Time{Time: now}, AppVersion: h.f.AppVersion, HubID: h.f.HubID,
		MacName: wire.ClipMacName(h.f.MacName), Flavor: h.f.Flavor, Accounts: accounts,
		EnabledAt: wire.Time{Time: h.f.EnabledAt}, OwnerUser: "", Sharing: wire.SharingNone,
		HubKind: h.f.HubKind, BackgroundAI: bgAI,
	}
	if caps != (wire.HeartbeatCapabilities{}) {
		hb.Capabilities = &caps
	}
	if h.f.LastPublishAt != nil {
		if at, ok := h.f.LastPublishAt(); ok {
			hb.LastPublishAt = &wire.Time{Time: at}
		}
	}
	if h.f.LastRelayAt != nil {
		if at, ok := h.f.LastRelayAt(); ok {
			hb.LastRelayAt = &wire.Time{Time: at}
		}
	}
	if h.f.RelayBacklog != nil {
		hb.RelayBacklog = h.f.RelayBacklog()
	}
	if !stuck.IsZero() {
		hb.StuckSince = &wire.Time{Time: stuck}
	}
	return hb
}

// accountsSQL reads the kind, label and status of each Slack, Google and
// Jira account, at most MaxHeartbeatAccounts. Only those columns are read,
// so no token can reach the payload.
const accountsSQL = `SELECT kind, label, status FROM (
	SELECT 0 AS ord, id, 'slack' AS kind, COALESCE(NULLIF(label, ''), team_name) AS label, status
	FROM slack_accounts WHERE status != 'removed'
	UNION ALL
	SELECT 1, id, 'google', COALESCE(NULLIF(label, ''), email), status FROM google_accounts
	UNION ALL
	SELECT 2, id, 'jira', COALESCE(NULLIF(label, ''), site_name), status
	FROM jira_accounts WHERE status != 'removed'
) ORDER BY ord, id LIMIT ?`

// DBAccounts reads the heartbeat's account rows from d, the daemon's
// watchtower.db. Phase 1: the runtime refuses to start the hub in any
// workspace but a hubtest-* test workspace (Task 14), so d is always that
// workspace's database, never the owner's live one.
//
// With no listed Slack account and Live on, the list starts with one
// {slack, "Slack", "live"} row (screens spec §2.3): the phone says "Live
// only". Live is slackmode's rule over each provider's newest probe batch
// (SLACKMODE-01).
func DBAccounts(d *db.DB) func(ctx context.Context) ([]wire.HeartbeatAccount, error) {
	return func(ctx context.Context) ([]wire.HeartbeatAccount, error) {
		rows, err := d.QueryContext(ctx, accountsSQL, MaxHeartbeatAccounts)
		if err != nil {
			return nil, fmt.Errorf("slices: reading the accounts: %w", err)
		}
		defer rows.Close()
		out := []wire.HeartbeatAccount{}
		for rows.Next() {
			var a wire.HeartbeatAccount
			if err := rows.Scan(&a.Kind, &a.Label, &a.Status); err != nil {
				return nil, fmt.Errorf("slices: reading the accounts: %w", err)
			}
			out = append(out, a)
		}
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("slices: reading the accounts: %w", err)
		}
		if slices.ContainsFunc(out, func(a wire.HeartbeatAccount) bool { return a.Kind == "slack" }) {
			return out, nil
		}
		probes, err := d.ListSlackLiveStatusContext(ctx)
		if err != nil {
			return nil, fmt.Errorf("slices: reading the Slack Live status: %w", err)
		}
		if slackmode.Derive(false, slackmode.LiveVerdicts(probes)) != slackmode.Live {
			return out, nil
		}
		live := wire.HeartbeatAccount{Kind: "slack", Label: "Slack", Status: liveOnlyStatus}
		out = append([]wire.HeartbeatAccount{live}, out...)
		return out[:min(len(out), MaxHeartbeatAccounts)], nil
	}
}
