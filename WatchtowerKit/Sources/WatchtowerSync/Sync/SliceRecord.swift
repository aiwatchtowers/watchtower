import Foundation

/// The product-slice entity kinds synced through DataZone.
/// rawValue is part of the wire format — never rename existing cases.
///
/// The cases from `briefing` through `jiraAccount` are the pre-POC kinds:
/// kept so an old replica's rows still classify, but no hub publishes them
/// (mobile POC spec §4).
public enum SliceKind: String, Codable, CaseIterable, Sendable {
    case briefing
    case inboxItem = "inbox_item"
    case target
    case track
    case digest
    case digestTopic = "digest_topic"
    case calendarEvent = "calendar_event"
    case personCard = "person_card"
    case situation
    case meetingTranscript = "meeting_transcript"
    case dayPlan = "day_plan"
    case dayPlanItem = "day_plan_item"
    /// Desktop Feature Manager satellite state: one record per registry
    /// feature id, payload `{id, enabled}`. The phone only READS it —
    /// features are never toggled from the phone (owner decision,
    /// 2026-08-17 reanimation plan Workstream 3).
    case featureState = "feature_state"
    case streamDigest = "stream_digest"
    // Connected-accounts status (read-only on the phone by owner decision,
    // 2026-08-17): one record per desktop account row, published as a
    // PROJECTION — identity/label, status, error, enablement; never tokens.
    case slackAccount = "slack_account"
    case googleAccount = "google_account"
    case jiraAccount = "jira_account"
    /// The hub's liveness record (spec §4.1), record name `heartbeat`.
    case heartbeat
    /// The hub's answer to one phone's `device` record (spec §4.13).
    case deviceGrant = "device_grant"
    /// Mac-side progress of one phone recording upload (spec §4.12), record
    /// name `recording_job-<upload id>`.
    case recordingJob = "recording_job"
    // Workbench Remote (spec §4.2–§4.9): resolved, capped projections the
    // hub computes; the phone decodes them with the WatchtowerKit mirrors.
    case workbench
    case workbenchTarget = "workbench_target"
    case workbenchComment = "workbench_comment"
    case terminalSession = "terminal_session"
    case ownerAsk = "owner_ask"
    case sessionReport = "session_report"
    case sessionTimeline = "session_timeline"
    /// The push trigger for a new owner ask (spec §4.7, §7), record name
    /// `ask_alert-<owner_asks.id>`: written once per ask, deleted when the ask
    /// leaves `open` or after 7 days.
    case askAlert = "ask_alert"
    /// A pending Claude Code permission prompt (#517), record name `permission_request-<permission_requests.id>`.
    case permissionRequest = "permission_request"
    /// A session's chat (session-chat-iphone spec), record name
    /// `session_chat-<session id>[-<agent id>]`. Written only while the phone watches it.
    case sessionChat = "session_chat"
    // The main AI chat over the relay (iPhone chat spec §4.6), published
    // only while the phone holds the `chat` grant.
    /// The chat list, one record `chat_list-main`.
    case chatList = "chat_list"
    /// One watched conversation, `chat_feed-<conversation id>`; written only
    /// while the phone watches or prefetches it.
    case chatFeed = "chat_feed"
    /// One page of older messages, `chat_page-<conversation id>-<before message id>`.
    case chatPage = "chat_page"
    /// One search's hits, `chat_search-<query hash>`.
    case chatSearch = "chat_search"
    // The phone Inbox (mobile Inbox spec §6): `inbox.feed` built by the hub, published only while the
    // organization's MobileSync policy allows company data.
    /// One Inbox folder, `inbox_folder-<folder id>` (the generated `Folder` plus `more`, the cards the phone's limit
    /// left out, and `card_ids`, its cards' ids in the feed's order; the root's also the feed's own `setup` and
    /// `folded`).
    case inboxFolder = "inbox_folder"
    /// One Inbox card, `inbox_card-<card id>` (the generated `Card`; a legacy card's `blocks` from the hub).
    case inboxCard = "inbox_card"
    /// One past Morning brief day the phone opens from its History, `inbox_brief_day-<yyyy-MM-dd>` (the generated
    /// day `Card`, as `inbox_card`'s; the root brief card's first seven History dates).
    case inboxBriefDay = "inbox_brief_day"
    /// One watched Inbox Tune chat, `tune_feed-<conversation id>` (inbox redesign spec, "Phone Tune over the hub"):
    /// the chat's messages with their parts, whether a reply runs and whether it is this phone's, its proposals and
    /// the last save notice. Written only while the phone watches it and holds the `chat` grant.
    case tuneFeed = "tune_feed"
    /// Watchman's side of one session, `watchman_session-<session id>`: whether it is handed over, its target's goal
    /// with the criteria, and the merge setting.
    case watchmanSession = "watchman_session"
    /// A workbench's Watchman log, `orchestrator_feed-<workbench id>` (orchestrator spec §6.6): the Watchman day
    /// groups and the merge cards. Published under `workbench_only` too.
    case orchestratorFeed = "orchestrator_feed"
    /// A workbench's project setup, `orchestrator_setup-<workbench id>`: instructions, procedure, columns, the goal
    /// and the Watchman settings (`WatchmanSetup` reads its Watchman part).
    case orchestratorSetup = "orchestrator_setup"
    // `orchestrator_chat` (the console chat) is retired (#3058): a record an older Mac left reads as an unknown kind,
    // stored but never surfaced.
    /// `usage-tower`: plan limits and AI spend; only under `allowed`.
    case usage
    /// `notification_settings-tower`: the owner's notification settings as `notifications.get` answers them (the
    /// catalog with every kind's routes, the global rules, `linked_phones`, `phone_limited_to_agents`). Published
    /// under `workbench_only` too.
    case notificationSettings = "notification_settings"
    /// The Mac's load, published while a phone asks for it (`mac_load_request`): `mac_load-now` as `mac_load.get`
    /// answers it, and `mac_load-history-<period>` (`hour`, `day`, `week`, `year`) as `mac_load.history` does, plus
    /// its `period`. The last records stay when nobody looks: `at` and `end` say how old they are. Published under
    /// `workbench_only` too.
    case macLoad = "mac_load"

    public func recordName(id: String) -> String {
        "\(rawValue)-\(id)"
    }
}

/// One synced slice row: identity + row payload (RowPayloadCoder JSON).
public struct SliceRecord: Equatable {
    public let kind: SliceKind
    public let id: String
    public let modifiedAt: Date
    public let payload: Data
    /// Desktop-computed notification tag (Plan 6 Decision 3): "urgent"
    /// (inbox item that is priority high AND status pending) or "briefing"
    /// (today's briefing row on its first publish into the sync generation).
    /// Record-level metadata like `modifiedAt` — never a row-payload key.
    /// nil (everything else) is omitted from the wire — the `isError`
    /// discipline — so pre-Plan-6 records and untagged records are
    /// indistinguishable and old/new versions interoperate. The phone never
    /// re-derives importance from row contents; this field is the only channel.
    public let notifyLevel: String?

    public var recordName: String { kind.recordName(id: id) }

    public init(kind: SliceKind, id: String, modifiedAt: Date, payload: Data, notifyLevel: String? = nil) {
        self.kind = kind
        self.id = id
        self.modifiedAt = modifiedAt
        self.payload = payload
        self.notifyLevel = notifyLevel
    }
}
