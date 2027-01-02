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
    /// The card's class as the list ranks it (P4): an approval, a reminder, or
    /// the rest; the phone's swipes read it.
    public let cardClass: InboxCardClass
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
    /// Approve and Reject may be drawn in the row: true only for a pending
    /// approval whose content need not be seen first; false for a Confluence
    /// edit or a claude.ai connector call (`contentMustBeSeen`) and a
    /// save_automation (its row opens the draft), for an
    /// approval that is not pending (failed, settled) and for every
    /// non-approval.
    public let canDecideInline: Bool
    /// The row is older than 7 days, as Go flagged it at the read (Home
    /// switches §8): a thread row from its ref (`RefFacts.older`), every other
    /// row from its card (`Card.waitingOlder > 0`). Swift never recomputes
    /// the cutoff; an older tower's rows read false.
    public let older: Bool
    /// The row's own time: a thread row's ref stamp, an approval's proposal
    /// time (`approvalStamp`), every other row's card stamp; nil when empty
    /// or unparseable.
    public let stamp: Date?
    /// An exploded row's ref.
    private let ref: RefFacts?

    /// The row is one message (an inbox item).
    public var isMessage: Bool { ref?.kind == .inboxItem }
    /// One of the owner's Inbox rules raises the message (`RefFacts.top`):
    /// it comes first among the messages.
    public var top: Bool { ref?.top == true }

    /// The tools whose proposal is approved only with its content in view (a
    /// Confluence edit, an assistant connector call): their rows read "Review
    /// the edit" and offer no inline Approve. Fails closed: an approval with
    /// no `tool_class` (an older tower) before the connector-call names are
    /// known (`setConnectorCallToolNames`) must be seen too.
    static func contentMustBeSeen(_ approval: Approval) -> Bool {
        approval.tool == "edit_confluence_page" || !connectorCallKnown(approval) || isConnectorCall(approval)
    }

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
        stamp: String? = nil,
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
            id: key.map { "\(card.id)#\($0)" } ?? card.id, cardID: card.id, cardClass: InboxCardClass(card), refKey: key, style: .ask,
            dot: .waiting,
            symbol: symbol, tint: tint, title: title, meta: meta, nextStep: nextStep, status: nil, statusTone: tint,
            detail: detail, historyLink: nil, canDecideInline: canDecideInline,
            older: ref?.older ?? (card.waitingOlder > 0), stamp: InboxTime.parse(stamp ?? ref?.stamp ?? card.stamp), ref: ref
        )
    }

    /// An approval: "<proposer> · <age>", the reason, and its next step by
    /// state: a pending one "Approve or reject" (or "Review the edit" when its
    /// content must be seen, "Review" for a save_automation, whose row opens
    /// its draft); a failed one by `failedStep`: "Retry", as
    /// `InboxApprovalModel` offers it (none on a superseded row), but a
    /// connector call gets "Dismiss" or nothing; never an inline decision but
    /// on a pending one.
    static func approval(_ card: Card, now: Date) -> Self {
        let approval = card.approval
        let pending = approval?.status == "pending"
        let opensDraft = approval?.tool == "save_automation"
        let inline = pending && !opensDraft && approval.map { !contentMustBeSeen($0) } == true
        let nextStep: String? = switch approval?.status {
        case "pending"? where opensDraft: TowerText.reviewStep
        case "pending"?: inline ? TowerText.approveOrReject : TowerText.reviewTheEdit
        case "failed"?: failedStep(approval)
        default: nil
        }
        let proposer = approval?.proposer ?? ""
        let stamp = approvalStamp(card)
        return Self(
            waiting: card, stamp: stamp, symbol: "checkmark.circle", tint: .amber,
            title: nonEmpty(approval?.title, card.title),
            meta: joined(proposer.isEmpty ? card.sourceLine : proposer, age(stamp, now: now)),
            nextStep: nextStep,
            detail: nonEmpty(approval?.reason, approval?.summary, card.preview),
            canDecideInline: inline
        )
    }

    /// The time an approval is aged by (Home switches §1 "The split", Go's
    /// `approvalStamp`): its proposal's `created_at`. A native card is
    /// stamped with it; a card the Needs approval recipe draws is stamped
    /// with its artifact's write, which every redraw moves forward, so it
    /// reads the stamp of the action ref `Approval.actionID` names, else
    /// (no such ref, or an empty stamp) the card's.
    static func approvalStamp(_ card: Card) -> String {
        guard card.cardKind != .approvalNative, let id = card.approval?.actionID,
              let action = card.refFacts.first(where: { $0.kind == .action && $0.id == id }),
              !action.stamp.isEmpty else { return card.stamp }
        return action.stamp
    }

    /// A failed approval's step, as the Mac's card offers it
    /// (`ChatUI.AgentActionCard.settledOffer`, mirrored: WatchtowerChat is not
    /// a dependency here): a session-applied connector call whose session
    /// ended mid-call (`ConnectorCallProposal.awaitsDismissal`; the feed lists
    /// it only until dismissed) is dismissed, never retried; another
    /// connector call has no step; a no-retry tool's row
    /// (`InboxApprovalModel.noRetryTools`) is dismissed; any other tool
    /// retries unless superseded. A row whose class is unknown (no
    /// `tool_class`, names unset) loses only the generic Retry: it may be a
    /// connector call, which never retries; a no-retry tool (one of ours,
    /// never a connector call) is still dismissed.
    private static func failedStep(_ approval: Approval?) -> String? {
        guard let approval else { return nil }
        if InboxApprovalModel.noRetryTools.contains(approval.tool) {
            return TowerText.dismiss
        }
        guard connectorCallKnown(approval) else { return nil }
        if isConnectorCall(approval) {
            return approval.error == sessionEndedWhileRunning ? TowerText.dismiss : nil
        }
        return approval.superseded ? nil : TowerText.retry
    }

    /// The approval records one assistant connector call: its `tool_class`
    /// says so (a current tower); without one, its stored name is the floor
    /// (`connectorCallFloor`) or among the registry's connector-call names;
    /// false when neither is known (`connectorCallKnown`).
    static func isConnectorCall(_ approval: Approval) -> Bool {
        if let toolClass = approval.toolClass { return toolClass == connectorCallClass }
        return approval.tool == connectorCallFloor || connectorCallToolNames()?.contains(approval.tool) == true
    }

    /// Whether `isConnectorCall` can tell: the approval carries a class, its
    /// tool is the floor, or the names are set.
    static func connectorCallKnown(_ approval: Approval) -> Bool {
        approval.toolClass != nil || approval.tool == connectorCallFloor || connectorCallToolNames() != nil
    }

    /// The neutral class of a connector call's tool (Go's `harness.ToolClassConnectorCall`).
    static let connectorCallClass = "connector_call"

    /// The stored tool name every connector-call row keeps whatever the
    /// registry says: Go's floor in `db.ConnectorCallTools` (ChatWire's
    /// `ConnectorCallProposal.tool`; WatchtowerChat is not a dependency here).
    static let connectorCallFloor = "claude_ai_connector_call"

    private static let namesLock = NSLock()
    nonisolated(unsafe) private static var names: Set<String>?

    /// Sets the stored tool names of class `connector_call` (the harness
    /// registry's `tool_classes`). The top of each app calls it before any
    /// inbox decode: the phone from the Kit's bundled file, the Mac from its
    /// registry; a later registry only adds names.
    public static func setConnectorCallToolNames(_ toolNames: Set<String>) {
        namesLock.lock(); defer { namesLock.unlock() }
        names = (names ?? []).union(toolNames)
    }

    /// Forgets the names (tests only).
    static func resetConnectorCallToolNames() {
        namesLock.lock(); defer { namesLock.unlock() }
        names = nil
    }

    /// The names set so far; nil before any call.
    public static func connectorCallToolNames() -> Set<String>? {
        namesLock.lock(); defer { namesLock.unlock() }
        return names
    }

    /// `ConnectorCallProposal.sessionEndedWhileRunning` (WatchtowerChat).
    static let sessionEndedWhileRunning = "session ended while the call ran; outcome unknown"

    /// A due reminder, "reminder". A native reminder's stamp is its due time
    /// ("today 4:00 PM") and it offers Done; the Needs approval recipe's card
    /// shows an age instead (`reminderStamp`), and offers Done only when it
    /// carries the reminder's ref (else no step).
    static func reminder(_ card: Card, now: Date, timeZone: TimeZone) -> Self {
        let native = card.cardKind == .reminder
        let stamp = reminderStamp(card)
        let meta = native
            ? InboxTime.parse(stamp).map { TowerText.reminderDue($0, now: now, timeZone: timeZone) } ?? ""
            : age(stamp, now: now)
        let hasRef = native || card.refFacts.contains { $0.kind == .reminder }
        return Self(
            waiting: card, stamp: stamp, symbol: "clock", tint: .blue, title: card.title,
            meta: meta, nextStep: hasRef ? TowerText.done : nil, detail: TowerText.reminderDetail
        )
    }

    /// The time a reminder is aged by (Home switches §1 "The split", Go's
    /// `approvalStamp`): its `remind_at`. A native card is stamped with it;
    /// a card the Needs approval recipe draws is stamped with its artifact's
    /// write, so it reads the stamp of its reminder ref (Go's `remind_at`),
    /// else (no such ref, or an empty stamp) the card's.
    static func reminderStamp(_ card: Card) -> String {
        guard card.cardKind != .reminder,
              let ref = card.refFacts.first(where: { $0.kind == .reminder && !$0.stamp.isEmpty }) else { return card.stamp }
        return ref.stamp
    }

    /// One waiting ref row of a card (P3): its own words and its source
    /// ("Slack"). The meta carries no age: a ref row has no time of its own
    /// on the wire, and the card's last write would put one age on every row.
    /// The title is Go's row title whole ("Colleague A in #release-acme"):
    /// a client never parses Go's display strings.
    static func thread(_ card: Card, ref: RefFacts) -> Self {
        Self(
            waiting: card, ref: ref, symbol: ref.kind == .idea ? "sparkles" : ref.reply ? "quote.bubble" : "bolt", tint: .blue,
            title: nonEmpty(ref.title, card.title),
            meta: TowerText.sourceName(trigger: ref.triggerType),
            nextStep: threadStep(ref), detail: ref.subtitle
        )
    }

    /// A ref row's next step, from the buttons the row offers
    /// (`InboxRefRowModel.macButtons`): Reply while it can be replied to and
    /// no reply waits; an idea awaiting a verdict its verdicts; Done where
    /// the row has it; else Open.
    private static func threadStep(_ ref: RefFacts) -> String {
        let buttons = InboxRefRowModel.macButtons(ref)
        if buttons.contains(.reply), !ref.replyWaiting { return TowerText.replyStep }
        if ref.kind == .idea, ref.waits { return buttons.contains(.notNow) ? TowerText.approveNotNowOrReject : TowerText.approveOrReject }
        if buttons.contains(.done) || buttons.contains(.check) { return TowerText.done }
        return TowerText.openStep
    }

    /// A waiting card with no waiting row to explode (its rows are not on the
    /// wire): one row, opened to act.
    static func waitingCard(_ card: Card, now: Date) -> Self {
        Self(
            waiting: card, symbol: symbol(card), tint: tint(card), title: card.title,
            meta: joined(card.sourceLine, age(card.stamp, now: now)), nextStep: nil, detail: card.preview
        )
    }

    /// A Today or Earlier row: dot, title, time, status, description.
    static func session(_ card: Card, now: Date, timeZone: TimeZone) -> Self {
        let words = sessionWords(card)
        return Self(
            id: card.id, cardID: card.id, cardClass: InboxCardClass(card), refKey: nil, style: .session,
            dot: card.unread ? .unread : .read,
            symbol: symbol(card), tint: tint(card), title: card.title,
            meta: InboxTime.parse(card.stamp).map { InboxTime.stamped($0, now: now, timeZone: timeZone) } ?? "",
            nextStep: nil, status: words.status, statusTone: words.tone, detail: words.detail,
            historyLink: historyLink(card), canDecideInline: false,
            older: card.waitingOlder > 0, stamp: InboxTime.parse(card.stamp), ref: nil
        )
    }

    /// A row of "Folded by your rules": the message's title, then the label
    /// of the rule that folds it. It waits for nothing, so it is drawn read
    /// and names no step; its presses act on its message, as a thread row's do.
    static func folded(_ card: Card, item: LegacyItem, ref: RefFacts, now: Date, timeZone: TimeZone) -> Self {
        let key = InboxRefRowModel.key(ref)
        let stamp = InboxTime.parse(item.stamp)
        return Self(
            id: "\(card.id)#\(key)", cardID: card.id, cardClass: .other, refKey: key, style: .session, dot: .read,
            symbol: "bolt", tint: .tertiary, title: nonEmpty(item.title, ref.title),
            meta: stamp.map { InboxTime.stamped($0, now: now, timeZone: timeZone) } ?? "",
            nextStep: nil, status: nil, statusTone: .tertiary, detail: item.rule ?? "", historyLink: nil,
            canDecideInline: false, older: ref.older, stamp: stamp, ref: ref
        )
    }

    /// A session row's status and description by kind: the brief and
    /// Watchman keep their own status; another card reads "Read" once read,
    /// else its source (or its count line, "2 unread", when it has no source).
    private static func sessionWords(_ card: Card) -> (status: String, tone: InboxTone, detail: String) {
        switch card.legacy?.kind {
        case .morningBrief?:
            // Go's own title of the day (`LegacySection.dayTitle`, the one
            // History gives it once past); "" from an older tower.
            return (TowerText.dailyBrief, .blue, card.legacy?.dayTitle ?? "")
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

    /// The brief's "N days" (at most a page, 30); nil without history. No
    /// field carries Watchman's nights (P5), so its row has no link.
    private static func historyLink(_ card: Card) -> String? {
        guard card.legacy?.kind == .morningBrief, let n = card.legacy?.history.count, n > 0 else { return nil }
        return TowerText.historyDays(min(30, n))
    }

    private static func symbol(_ card: Card) -> String {
        switch InboxCardClass(card) {
        case .approval: return "checkmark.circle"
        case .reminder: return "clock"
        case .other: break
        }
        switch card.legacy?.kind {
        case .morningBrief?: return "sun.max"
        case .watchman?: return "eye"
        case .ideas?: return "sparkles"
        default: return "bolt"
        }
    }

    private static func tint(_ card: Card) -> InboxTone {
        switch InboxCardClass(card) {
        case .approval: return .amber
        case .reminder: return .blue
        case .other: break
        }
        switch card.legacy?.kind {
        case .morningBrief?: return .blue
        case .watchman?: return .purple
        case .ideas?: return .pink
        default: return .teal
        }
    }

    /// "12 min", "2 h" since `stamp`; "" without one.
    private static func age(_ stamp: String, now: Date) -> String {
        InboxTime.parse(stamp).map { InboxTime.relative(now.timeIntervalSince($0)) } ?? ""
    }

    private static func joined(_ parts: String...) -> String {
        parts.filter { !$0.isEmpty }.joined(separator: " · ")
    }

    private static func nonEmpty(_ values: String?...) -> String {
        values.lazy.compactMap { $0 }.first { !$0.isEmpty } ?? ""
    }
}
