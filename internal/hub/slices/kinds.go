// Package slices is the Go hub's slice publisher (spec §9): it diffs each
// DataZone slice against the payload hashes last pushed (state.slice_state),
// seals what changed through secure.Sealer, saves it on the transport and
// deletes the records that left the slice. Plan 1a ships the core with the
// two hub-own slices, device_grant and heartbeat; Plan 1b adds the database
// sources behind the same Source seam and calls PublishSoon on change.
package slices

import "slices"

// Kind is a raw value of the Kit's SliceKind ("device_grant", "heartbeat",
// "owner_ask", …): a record of kind k is named "<k>-<id>", the heartbeat
// alone is named "heartbeat".
type Kind string

// The kinds the hub's own code names.
const (
	KindDeviceGrant Kind = "device_grant"
	KindHeartbeat   Kind = "heartbeat"
	KindAskAlert    Kind = "ask_alert"
	KindSessionChat Kind = "session_chat"
	KindChatList    Kind = "chat_list"
	KindChatFeed    Kind = "chat_feed"
	KindChatPage    Kind = "chat_page"
	KindChatSearch  Kind = "chat_search"
	// KindInboxFolder and KindInboxCard are the phone Inbox (#1170): one
	// record per folder and per card of inbox.feed. KindInboxBriefDay is one
	// past Morning brief day the phone opens from its History (#2427).
	KindInboxFolder   Kind = "inbox_folder"
	KindInboxCard     Kind = "inbox_card"
	KindInboxBriefDay Kind = "inbox_brief_day"
	// KindTuneFeed is one watched Inbox Tune chat (#2427, ask #1997):
	// published like chat_feed, only while the phone watches it.
	KindTuneFeed Kind = "tune_feed"
	// KindWatchmanSession is what Watchman has of one session: the arming,
	// the goal with its criteria, the merging setting (#2732).
	KindWatchmanSession Kind = "watchman_session"

	// KindOrchestratorFeed and KindOrchestratorSetup are a workbench's
	// Watchman (#2731): its log with the merge cards, and the setup card.
	KindOrchestratorFeed  Kind = "orchestrator_feed"
	KindOrchestratorSetup Kind = "orchestrator_setup"

	// KindUsage is the tower's plan limits and AI spend (#2819): one
	// record, usage-tower, published only under "allowed".
	KindUsage Kind = "usage"

	// KindNotificationSettings is the owner's notification settings as
	// notifications.get reads them: one record, notification_settings-tower,
	// published under both MobileSync modes.
	KindNotificationSettings Kind = "notification_settings"
	// KindMacLoad is this Mac's load: mac_load-now and a
	// mac_load-history-<period> for each chart a phone asked for.
	KindMacLoad Kind = "mac_load"
)

// AllKinds is the Kit's SliceKind.allCases, in its order. A new Kit kind is
// added here and in secure's dataKinds in the same change.
var AllKinds = []Kind{
	"briefing", "inbox_item", "target", "track", "digest", "digest_topic", "calendar_event", "person_card",
	"situation", "meeting_transcript", "day_plan", "day_plan_item", "feature_state", "stream_digest",
	"slack_account", "google_account", "jira_account", KindHeartbeat, KindDeviceGrant, "recording_job",
	"workbench", "workbench_target", "workbench_comment", "terminal_session", "owner_ask", "session_report",
	"session_timeline", KindAskAlert, "permission_request", KindSessionChat, KindChatList, KindChatFeed,
	KindChatPage, KindChatSearch, KindInboxFolder, KindInboxCard, KindInboxBriefDay, KindTuneFeed,
	KindWatchmanSession,
	KindOrchestratorFeed, KindOrchestratorSetup,
	KindUsage, KindNotificationSettings, KindMacLoad,
}

// RetiredKinds are kinds no source publishes any more whose records an
// earlier build may have left on the relay: every wipe walks them besides
// AllKinds, and the hub's housekeeping deletes them under any policy, so an
// old phone falls back to waiting for the Mac instead of showing them.
// orchestrator_chat is the project console's chat, removed in #3058.
var RetiredKinds = []Kind{"orchestrator_chat"}

// UrgentKinds is what the owner waits for at once (the Swift hub's
// urgentKinds): a cycle diffs them before every other kind but the heartbeat.
var UrgentKinds = []Kind{"owner_ask", KindAskAlert, KindDeviceGrant, "permission_request", KindSessionChat, KindChatFeed, KindTuneFeed}

// UnlinkedKinds is all a cycle publishes while no phone is linked: the link
// flow's answer.
var UnlinkedKinds = []Kind{KindDeviceGrant}

// nearLiveKinds are the urgent kinds a cycle diffs after the ask kinds: the
// session chat and the AI chat's and the Inbox Tune chat's feeds, which
// change while a turn runs.
var nearLiveKinds = []Kind{KindSessionChat, KindChatFeed, KindTuneFeed}

// publishOrder is the order a cycle diffs kinds in: the heartbeat, so that no
// other kind's slow read or save delays its stamp (its own read is bounded by
// heartbeatAccountsTimeout; a restamp that falls due later in the cycle goes
// out at its end, Publisher.heartbeatDueAgain), then the urgent kinds in AllKinds order with the
// near-live chats after the ask kinds, then the rest in AllKinds order. The
// heartbeat is not urgent: a nudge of the urgent kinds does not diff it.
var publishOrder = func() []Kind {
	var urgent, rest []Kind
	for _, k := range AllKinds {
		switch {
		case k == KindHeartbeat, slices.Contains(nearLiveKinds, k):
		case slices.Contains(UrgentKinds, k):
			urgent = append(urgent, k)
		default:
			rest = append(rest, k)
		}
	}
	return slices.Concat([]Kind{KindHeartbeat}, urgent, nearLiveKinds, rest)
}()

// recordName is the plain record name of kind's item id: "<kind>-<id>", and
// "heartbeat" for the heartbeat, whose id must be empty. ok is false for an
// empty id of any other kind and a non-empty heartbeat id: neither names a
// record the phone reads.
func recordName(k Kind, id string) (string, bool) {
	if k == KindHeartbeat {
		return string(k), id == ""
	}
	return string(k) + "-" + id, id != ""
}
