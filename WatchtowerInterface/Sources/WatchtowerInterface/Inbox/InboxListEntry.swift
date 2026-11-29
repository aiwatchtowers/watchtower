import Foundation

/// A row's hue (Inbox redesign D10): muted, not grey. Each client maps it to
/// its own colours; blue is also the unread dot's, red is kept for `high`.
public enum InboxTone: Sendable {
    case amber, blue, purple, green, teal, pink, tertiary
}

/// One row of the Inbox list (Inbox redesign spec §2 "Rows", mockup
/// `final.html`): a waiting row in the sessions panel's ask style, or a
/// session-style row for Today and Earlier. Words only; the clients draw it.
public struct InboxListEntry: Identifiable, Equatable, Sendable {
    public enum Style: Sendable {
        /// A Waiting for you row (the sessions panel's ask row).
        case ask
        /// A Today or Earlier row (the sessions panel's session row).
        case session
    }

    public enum Dot: Sendable {
        /// Amber: the card waits, read or not (`Card.waiting` comes from the data).
        case waiting
        case unread
        /// Hollow.
        case read
    }

    /// The card id, or "<card id>#<ref kind>:<ref id>" for an exploded row (P3).
    public let id: String
    public let cardID: String
    /// `InboxRefRowModel.key` of an exploded row; nil for a card's own row.
    public let refKey: String?
    public let style: Style
    public let dot: Dot
    /// An SF Symbol.
    public let symbol: String
    public let tint: InboxTone
    public let title: String
    /// An ask row's "agent · 12 min", "Slack · 25 min", "today 4:00 PM"; a
    /// session row's time ("08:00", "Nov 14").
    public let meta: String
    /// An ask row's coloured next step ("Approve or reject", "Reply",
    /// "Review the edit", "Done"); nil on a session row.
    public let nextStep: String?
    /// A session row's status ("Daily brief", "Journal", "Read"); nil on an ask row.
    public let status: String?
    /// The colour of `nextStep` or `status`.
    public let statusTone: InboxTone
    /// The one description line.
    public let detail: String
    /// The brief's "30 days"; nil when there is no history to open.
    public let historyLink: String?
    /// Approve and Reject may be drawn in the row: false for an approval
    /// whose content must be seen first (a Confluence edit) and for every
    /// non-approval.
    public let canDecideInline: Bool
    /// An exploded row's ref.
    private let ref: RefFacts?

    /// The tools whose proposal is approved only with its content in view:
    /// their rows read "Review the edit" and offer no inline Approve.
    static let contentMustBeSeen: Set = ["edit_confluence_page"]

    /// The ref `inbox.act` request of `verb` on an exploded row's ref (P3b):
    /// a thread row's Reply, Snooze, Done and Dismiss act on that row only,
    /// never on the card. nil on a card's own row.
    public func refRequest(_ verb: RefVerb, requestID: String, until: String? = nil) -> ActRequest? {
        ref.map { InboxRefRowModel.request(verb, facts: $0, cardID: cardID, requestID: requestID, until: until, eventID: nil) }
    }
}

// MARK: - Building the rows

extension InboxListEntry {
    /// The fields every ask row shares.
    private init(
        waiting card: Card,
        ref: RefFacts? = nil,
        symbol: String,
        tint: InboxTone,
        title: String,
        meta: String,
        nextStep: String?,
        detail: String,
        canDecideInline: Bool = false
    ) {
        let key = ref.map(InboxRefRowModel.key)
        self.init(
            id: key.map { "\(card.id)#\($0)" } ?? card.id, cardID: card.id, refKey: key, style: .ask, dot: .waiting,
            symbol: symbol, tint: tint, title: title, meta: meta, nextStep: nextStep, status: nil, statusTone: tint,
            detail: detail, historyLink: nil, canDecideInline: canDecideInline, ref: ref
        )
    }

    /// An approval: "<proposer> · <age>", "Approve or reject" (or "Review the edit"), the reason.
    static func approval(_ card: Card, now: Date) -> Self {
        let approval = card.approval
        let inline = approval.map { !contentMustBeSeen.contains($0.tool) } ?? false
        let proposer = approval?.proposer ?? ""
        return Self(
            waiting: card, symbol: "checkmark.circle", tint: .amber,
            title: nonEmpty(approval?.title, card.title),
            meta: joined(proposer.isEmpty ? card.sourceLine : proposer, age(card, now: now)),
            nextStep: inline ? TowerText.approveOrReject : TowerText.reviewTheEdit,
            detail: nonEmpty(approval?.reason, approval?.summary, card.preview),
            canDecideInline: inline
        )
    }

    /// A due reminder: "today 4:00 PM", "Done", "reminder".
    static func reminder(_ card: Card, now: Date, timeZone: TimeZone) -> Self {
        Self(
            waiting: card, symbol: "clock", tint: .blue, title: card.title,
            meta: InboxTime.parse(card.stamp).map { TowerText.reminderDue($0, now: now, timeZone: timeZone) } ?? "",
            nextStep: TowerText.done, detail: TowerText.reminderDetail
        )
    }

    /// One waiting ref row of a card (P3): its own words, "<source> · <age>"
    /// (a row carries no time of its own, so the age is the card's last
    /// write), "Reply" or "Done".
    static func thread(_ card: Card, ref: RefFacts, now: Date) -> Self {
        Self(
            waiting: card, ref: ref, symbol: ref.reply ? "quote.bubble" : "bolt", tint: .blue,
            title: nonEmpty(ref.title, card.title),
            meta: joined(TowerText.sourceName(trigger: ref.triggerType), age(card, now: now)),
            nextStep: ref.reply ? TowerText.replyStep : TowerText.done, detail: ref.subtitle
        )
    }

    /// A waiting card with no waiting row to explode (its rows are not on the
    /// wire): one row, opened to act.
    static func waitingCard(_ card: Card, now: Date) -> Self {
        Self(
            waiting: card, symbol: symbol(card), tint: tint(card), title: card.title,
            meta: joined(card.sourceLine, age(card, now: now)), nextStep: nil, detail: card.preview
        )
    }

    /// A Today or Earlier row: dot, title, time, status, description.
    static func session(_ card: Card, now: Date, timeZone: TimeZone) -> Self {
        let words = sessionWords(card)
        return Self(
            id: card.id, cardID: card.id, refKey: nil, style: .session, dot: card.unread ? .unread : .read,
            symbol: symbol(card), tint: tint(card), title: card.title,
            meta: InboxTime.parse(card.stamp).map { InboxTime.stamped($0, now: now, timeZone: timeZone) } ?? "",
            nextStep: nil, status: words.status, statusTone: words.tone, detail: words.detail,
            historyLink: historyLink(card), canDecideInline: false, ref: nil
        )
    }

    /// A session row's status and description by kind: the brief and
    /// Watchman keep their own status; another card reads "Read" once read,
    /// else its source (or its count line, "2 unread", when it has no source).
    private static func sessionWords(_ card: Card) -> (status: String, tone: InboxTone, detail: String) {
        switch card.legacy?.kind {
        case .morningBrief?:
            return (TowerText.dailyBrief, .blue, briefSummary(card.legacy))
        case .watchman?:
            // Go's night line ("Tonight · 4 decided · 1 unsure"); the card
            // carries no unsure count of its own.
            return (TowerText.journal, .purple, nonEmpty(card.sourceLine, card.preview))
        default:
            break
        }
        let items = (card.legacy?.items ?? []).prefix(2).map(\.title).joined(separator: " · ")
        if !card.unread {
            return (TowerText.read, .tertiary, nonEmpty(card.preview, items))
        }
        if !card.sourceLine.isEmpty {
            return (card.sourceLine, .blue, nonEmpty(card.preview, items))
        }
        return (card.preview, .blue, items)
    }

    /// The day in one line, as Go titles a History day: its time blocks (a
    /// plan item with a start) and its high attention items.
    private static func briefSummary(_ legacy: LegacySection?) -> String {
        let meetings = legacy?.items.filter { $0.refKind == .planItem && !$0.stamp.isEmpty }.count ?? 0
        let urgent = legacy?.attention.filter { $0.priority == "high" }.count ?? 0
        return TowerText.briefSummary(meetings: meetings, urgent: urgent)
    }

    /// The brief's "N days" (at most a page, 30); nil without history. No
    /// field carries Watchman's nights (P5), so its row has no link.
    private static func historyLink(_ card: Card) -> String? {
        guard card.legacy?.kind == .morningBrief, let n = card.legacy?.history.count, n > 0 else { return nil }
        return TowerText.historyDays(min(30, n))
    }

    private static func symbol(_ card: Card) -> String {
        if card.approval != nil || card.cardKind == .approvalNative { return "checkmark.circle" }
        if card.cardKind == .reminder { return "clock" }
        switch card.legacy?.kind {
        case .morningBrief?: return "sun.max"
        case .watchman?: return "eye"
        case .ideas?: return "sparkles"
        default: return "bolt"
        }
    }

    private static func tint(_ card: Card) -> InboxTone {
        if card.approval != nil || card.cardKind == .approvalNative { return .amber }
        switch card.legacy?.kind {
        case .morningBrief?: return .blue
        case .watchman?: return .purple
        case .ideas?: return .pink
        default: return card.cardKind == .reminder ? .blue : .teal
        }
    }

    /// "12 min", "2 h" since the card's stamp; "" without one.
    private static func age(_ card: Card, now: Date) -> String {
        InboxTime.parse(card.stamp).map { InboxTime.relative(now.timeIntervalSince($0)) } ?? ""
    }

    private static func joined(_ parts: String...) -> String {
        parts.filter { !$0.isEmpty }.joined(separator: " · ")
    }

    private static func nonEmpty(_ values: String?...) -> String {
        values.lazy.compactMap { $0 }.first { !$0.isEmpty } ?? ""
    }
}
