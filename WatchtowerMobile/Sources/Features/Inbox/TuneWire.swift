import ChatWire
import Foundation
import os
import WatchtowerKit
import WatchtowerSync

// The phone's types for the Inbox Tune kinds (inbox redesign spec, "Phone Tune over the hub"): each turn runs on
// the Mac as its own Tune panel runs it, and the hub publishes the chat as the `tune_feed` record. They live here,
// beside `ChatWireKitConformances.swift`, because ChatWire imports nothing of ours. The params are snake_case as the
// hub reads them (`internal/hub/actions/handlers/tune.go`); `WatchtowerKit/Tests/Fixtures/chat/tune.json` pins both
// sides (`TestTuneKinds_MatchTheKitFixture`, `TestTuneFeed_PayloadMatchesTheKitFixture`, `TuneWireTests`).

/// `tune_start`: the newest Tune chat of any folder (`new` false), or a new one in `folderID`. A resend with the
/// same `clientKey` answers the first conversation. Applied result: `conversation_id`.
struct TuneStartParams: ActionParams {
    static let actionKind = ActionKind.tuneStart

    let folderID: Int64
    let new: Bool
    let clientKey: String

    enum CodingKeys: String, CodingKey {
        case folderID = "folderId"
        case new, clientKey
    }
}

/// `tune_turn`: one owner message. The hub's turn id is `hub-<clientKey>`, so a resend with the same key answers
/// the first turn (`already: true`). Applied result: `conversation_id`, `turn_id`, `owner_message_id`, `already`.
/// A Watchman goal chat also edits an owner message (`mode` edit, `messageID` the message, `text` its new words) or
/// regenerates a reply (`mode` regenerate, `messageID` the reply, no text, no files) (#3014 D8b); a plain send
/// carries neither key, as before, so a tower without modes reads it unchanged.
struct TuneTurnParams: ActionParams {
    static let actionKind = ActionKind.tuneTurn

    let conversationID: Int64
    /// At most `ChatLimits.maxTextScalars` Unicode scalars, as the hub counts.
    let text: String
    let clientKey: String
    /// The Watchman chat's uploaded files (`chat_attachment` ids); nil, and the key absent, when none.
    let attachmentIDs: [Int64]?
    /// `edit` or `regenerate`; nil, and the key absent, for a send.
    let mode: String?
    /// The edited owner message or the regenerated reply; nil for a send.
    let messageID: Int64?
    /// The Watchman goal chat's model pick for this turn (#3014 D-M5); the key is absent without one. The hub stores
    /// it before it spawns the turn.
    let routing: ChatRouting?

    enum CodingKeys: String, CodingKey {
        case conversationID = "conversationId"
        case text, clientKey
        case attachmentIDs = "attachmentIds"
        case mode
        case messageID = "messageId"
        case routing
    }

    init(
        conversationID: Int64,
        text: String,
        clientKey: String,
        attachmentIDs: [Int64] = [],
        mode: ChatTurnMode = .send,
        messageID: Int64? = nil,
        routing: ChatRouting? = nil
    ) {
        self.routing = routing
        self.conversationID = conversationID
        self.text = text
        self.clientKey = clientKey
        self.attachmentIDs = attachmentIDs.isEmpty ? nil : attachmentIDs
        self.mode = mode == .send ? nil : mode.rawValue
        self.messageID = mode == .send ? nil : messageID
    }

    /// The turn's mode: a send when the key is absent.
    var turnMode: ChatTurnMode { mode.flatMap(ChatTurnMode.init(rawValue:)) ?? .send }
}

/// `tune_branch_select`: a Watchman goal chat shows the branch `messageID` is on (the Mac's branch switcher, #3014
/// D8b). Idempotent; never refused mid-turn (the running turn's branch stays its own). Any other chat is `not_found`.
/// Applied result: none.
struct TuneBranchSelectParams: ActionParams {
    static let actionKind = ActionKind.tuneBranchSelect

    let conversationID: Int64
    let messageID: Int64

    enum CodingKeys: String, CodingKey {
        case conversationID = "conversationId"
        case messageID = "messageId"
    }
}

/// `tune_cancel`: stops this phone's own running turn; a turn of the Mac or of another phone is `not_permitted`
/// with the sentence to show. Applied result: `already`.
struct TuneCancelParams: ActionParams {
    static let actionKind = ActionKind.tuneCancel

    let conversationID: Int64
    let turnID: String
    /// A Take back: only the message that still waits, never the turn it became. Absent (nil) on a Stop.
    var waiting: Bool? // swiftlint:disable:this discouraged_optional_boolean

    enum CodingKeys: String, CodingKey {
        case conversationID = "conversationId"
        case turnID = "turnId"
        case waiting
    }
}

/// `tune_feed_request`: publish the `tune_feed` record. `open` keeps it watched for 5 min (repeat every 60 s while
/// the sheet stays open); `prefetch` for 2 min.
struct TuneFeedRequestParams: ActionParams {
    static let actionKind = ActionKind.tuneFeedRequest

    let conversationID: Int64
    let purpose: ChatFeedPurpose

    enum CodingKeys: String, CodingKey {
        case conversationID = "conversationId"
        case purpose
    }
}

/// The `tune_feed` slice, record `tune_feed-<conversation id>`: one watched Tune chat (Go
/// `sources.TuneFeedPayload`). `feed` is ChatWire's `ChatFeed` with full parts on every message; an owner message's
/// `remember_mark` carries the outcome its turn recorded.
struct TuneFeed: SliceMirror {
    fileprivate static let logger = Logger(subsystem: "WatchtowerMobile", category: "TuneFeed")

    /// One `agent_actions` proposal of the conversation, oldest first.
    struct Proposal: Decodable, Hashable, Sendable {
        let actionID: Int64
        let tool: String
        /// The proposal's `agent_actions` status (`pending`, `executed`, `declined`, …), shown as it is.
        let status: String
        /// The reply that proposed it.
        let messageID: Int64
        /// A goal chat row's outcome line; "" for any other row and from a tower one version behind.
        let line: String
        /// What an applied goal chat goal or instruction write replaced, as the Mac card's "Was:" row (Go clips it to
        /// 512 bytes, "…" when cut); "" for any other row, when nothing was replaced and from a tower one version behind.
        let previous: String
        /// What became of the line an applied `watchman_agent_line` queued ("delivered 12:31"), in Go's words; "" for
        /// any other row, for a line whose row is gone and from a tower one version behind.
        let stateText: String
        /// A pending proposal's Needs approval card as the Inbox draws it (Go `inbox.Card` JSON in the record's
        /// `card` string, `folder_id` 0), so the strip can approve it before the phone's Inbox holds that card
        /// (#2985); nil once decided, past the newest ten, dropped for the record's budget, or undecodable.
        let carriedCard: InboxCard?

        init(
            actionID: Int64,
            tool: String,
            status: String,
            messageID: Int64,
            line: String = "",
            previous: String = "",
            stateText: String = "",
            card: String? = nil
        ) {
            self.actionID = actionID
            self.tool = tool
            self.status = status
            self.messageID = messageID
            self.line = line
            self.previous = previous
            self.stateText = stateText
            carriedCard = Self.decodeCard(card, actionID: actionID)
        }

        init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            try self.init(
                actionID: c.decode(Int64.self, forKey: .actionID),
                tool: c.decode(String.self, forKey: .tool),
                status: c.decode(String.self, forKey: .status),
                messageID: c.decode(Int64.self, forKey: .messageID),
                line: c.decodeIfPresent(String.self, forKey: .line) ?? "",
                previous: c.decodeIfPresent(String.self, forKey: .previous) ?? "",
                stateText: c.decodeIfPresent(String.self, forKey: .stateText) ?? "",
                card: c.decodeIfPresent(String.self, forKey: .card)
            )
        }

        /// Decoded once per record with the interface's own snake_case keys (not the relay decoder). One that does
        /// not decode is logged (a Go/Swift drift would bring back the bare status line) and reads as none.
        private static func decodeCard(_ card: String?, actionID: Int64) -> InboxCard? {
            guard let card else { return nil }
            do {
                return try JSONDecoder().decode(InboxCard.self, from: Data(card.utf8))
            } catch {
                TuneFeed.logger.error("proposal \(actionID, privacy: .public): its card does not decode: \(error, privacy: .public)")
                return nil
            }
        }

        enum CodingKeys: String, CodingKey {
            case actionID = "actionId"
            case tool, status, line, previous, stateText
            case messageID = "messageId"
            case card
        }
    }

    static let sliceKind = SliceKind.tuneFeed

    let feed: ChatFeed
    /// A turn holds the conversation, the Mac's or a phone's.
    let running: Bool
    /// The running turn is the hub's; only the phone that sent it (`startedBy`) shows Stop.
    let stoppable: Bool
    /// The hub's running turn, while `stoppable`.
    let turnID: String?
    /// The device id of the phone that sent the hub's running turn.
    let startedBy: String?
    let proposals: [Proposal]
    /// The hub child's last save error, shown as it is.
    let notice: String?
    /// Older messages were cut to fit the record.
    let more: Bool
    /// A Watchman goal chat on a tower that edits, regenerates and switches branches (#3014 D8b): the only gate for
    /// those controls. False from an older tower and for any other chat, whose `siblings` (`{1,1}` there) never
    /// turn them on.
    let branches: Bool
    /// The reply the running turn writes, while `running` (a goal chat's turn on a tower that names it); nil otherwise.
    let runningMessageID: Int64?
    /// The shown rows that are Watchman notes or goal reports, no turn's answer: no Regenerate or Retry on them, and a
    /// trailing one does not hide Retry on the newest failed reply. Empty from an older tower and for any other chat.
    let notes: Set<Int64>
    /// A Watchman goal chat's model pick as its next turn runs it (#3014 D-M5), and the models it may pick from; nil
    /// from an older tower and for any other chat, which show no pill.
    let routing: ChatRouting?
    let models: [ChatList.Model]?
    /// A Watchman goal chat's messages the Mac has taken, oldest first: they wait for their turn, or could not start
    /// (`error`). Nil from an older Mac and for any other chat: the phone queues behind a running turn itself.
    let taken: [Taken]?
    /// The running turn is Watchman's own check, no answer to the owner.
    let checking: Bool

    /// One message the Mac has taken and not made a turn of.
    struct Taken: Decodable, Hashable, Sendable {
        let turnID: String
        let text: String
        let createdAt: Date
        /// The device id of the phone that sent it.
        let startedBy: String
        /// Why it could not start; "" while it waits.
        let error: String

        /// This phone sent it: only then may it be taken back here, or its text return here.
        func isOwn(deviceID: String?) -> Bool {
            deviceID.map { startedBy.caseInsensitiveCompare($0) == .orderedSame } ?? false
        }

        enum CodingKeys: String, CodingKey {
            case turnID = "turnId"
            case text, createdAt, startedBy, error
        }
    }

    init(
        feed: ChatFeed,
        running: Bool,
        stoppable: Bool,
        turnID: String?,
        startedBy: String?,
        proposals: [Proposal],
        notice: String?,
        more: Bool,
        branches: Bool = false,
        runningMessageID: Int64? = nil,
        notes: Set<Int64> = [],
        routing: ChatRouting? = nil,
        models: [ChatList.Model]? = nil,
        taken: [Taken]? = nil,
        checking: Bool = false
    ) {
        self.taken = taken
        self.checking = checking
        self.routing = routing
        self.models = models
        self.feed = feed
        self.running = running
        self.stoppable = stoppable
        self.turnID = turnID
        self.startedBy = startedBy
        self.proposals = proposals
        self.notice = notice
        self.more = more
        self.branches = branches
        self.runningMessageID = runningMessageID
        self.notes = notes
    }

    /// The running turn's id when it is the hub's and was sent from `deviceID`: only then does this phone show Stop (the hub
    /// refuses any other phone's Stop with `not_permitted`).
    func ownTurnID(deviceID: String?) -> String? {
        guard stoppable, let turnID, !turnID.isEmpty, let deviceID, let startedBy,
              startedBy.caseInsensitiveCompare(deviceID) == .orderedSame else { return nil }
        return turnID
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        feed = try c.decode(ChatFeed.self, forKey: .feed)
        running = try c.decodeIfPresent(Bool.self, forKey: .running) ?? false
        stoppable = try c.decodeIfPresent(Bool.self, forKey: .stoppable) ?? false
        turnID = try c.decodeIfPresent(String.self, forKey: .turnID)
        startedBy = try c.decodeIfPresent(String.self, forKey: .startedBy)
        // A Go nil slice encodes as null.
        proposals = try c.decodeIfPresent([Proposal].self, forKey: .proposals) ?? []
        notice = try c.decodeIfPresent(String.self, forKey: .notice)
        more = try c.decodeIfPresent(Bool.self, forKey: .more) ?? false
        branches = try c.decodeIfPresent(Bool.self, forKey: .branches) ?? false
        runningMessageID = try c.decodeIfPresent(Int64.self, forKey: .runningMessageID)
        notes = Set(try c.decodeIfPresent([Int64].self, forKey: .notes) ?? [])
        routing = try c.decodeIfPresent(ChatRouting.self, forKey: .routing)
        models = try c.decodeIfPresent([ChatList.Model].self, forKey: .models)
        taken = try c.decodeIfPresent([Taken].self, forKey: .taken)
        checking = try c.decodeIfPresent(Bool.self, forKey: .checking) ?? false
    }

    enum CodingKeys: String, CodingKey {
        case feed, running, stoppable
        case turnID = "turnId"
        case startedBy, proposals, notice, more, branches, notes, routing, models, taken, checking
        case runningMessageID = "runningMessageId"
    }

    /// `tune_feed-<conversation id>`.
    static func recordName(conversationID: Int64) -> String {
        SliceKind.tuneFeed.recordName(id: "\(conversationID)")
    }
}
