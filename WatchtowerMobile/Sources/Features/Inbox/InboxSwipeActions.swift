import Foundation
import WatchtowerInterface

/// A list row's swipe (Inbox redesign spec §3, mockup final.html §5). No case approves, rejects or retries: a
/// proposal's content is seen in its card first.
enum InboxSwipe: CaseIterable, Equatable {
    case open, reply, snooze, done, markRead
}

/// What a pressed swipe does: push the card, open the reply sheet on the row, or send one `inbox.act` through
/// `InboxCenter.press` (built from its request_id), so its state and optimistic hide are the row's own.
enum InboxSwipePress {
    case open(InboxRoute)
    case reply(InboxRefRowModel)
    case send(@Sendable (String) -> ActRequest)
}

/// The way out of a row whose press is stuck (it goes, could not be confirmed, or was not delivered): Refresh, or
/// the named Retry of that same action ("Retry Done", one request_id).
enum InboxRowRecovery: Equatable {
    case refresh
    case retry(title: String, InboxRetry)

    var title: String {
        switch self {
        case .refresh: InboxText.refresh
        case let .retry(title, _): title
        }
    }
}

/// The list's swipe table (spec §3):
///
/// | Row | leading | trailing |
/// |---|---|---|
/// | approval | Open | — |
/// | thread row (P3) | Reply | Snooze |
/// | due reminder | Done | Snooze |
/// | any other card | Mark as Read | Done, where its screen has Done |
///
/// Each swipe is offered only where the row (or its screen) offers the same press on the phone: Reply while the
/// row can be replied to from here, a row verb only from the row's own menu (P3b: on that row, never the card's
/// done/dismiss), Mark as Read only while unread and where the tower marks it (an artifact, the brief). The tower
/// has no unread verb, so a read card has no Mark as Unread; nothing only the Mac sends is ever a swipe.
enum InboxSwipeActions {
    private enum Row {
        case approval
        case thread(InboxRefRowModel)
        case reminder(InboxRefRowModel?)
        case card
    }

    static func leading(_ entry: InboxListEntry, card: InboxCardModel) -> [InboxSwipe] {
        switch row(entry, card) {
        case .approval?: [.open]
        case let .thread(ref)?: ref.canReply ? [.reply] : []
        case let .reminder(ref)?: doneVerb(ref) == nil ? [] : [.done]
        case .card?: card.card.unread && marksRead(card.card) ? [.markRead] : []
        case nil: []
        }
    }

    static func trailing(_ entry: InboxListEntry, card: InboxCardModel) -> [InboxSwipe] {
        switch row(entry, card) {
        case .approval?, nil: []
        case let .thread(ref)?, let .reminder(ref?)?: ref.menu.contains(.snooze) ? [.snooze] : []
        case .reminder(nil)?: []
        case .card?: InboxCardDetailView.hasDone(card.card) ? [.done] : []
        }
    }

    /// What `swipe` does on `entry`; nil when the row does not offer it.
    static func press(_ swipe: InboxSwipe, _ entry: InboxListEntry, card: InboxCardModel, now: Date) -> InboxSwipePress? {
        guard (leading(entry, card: card) + trailing(entry, card: card)).contains(swipe), let row = row(entry, card) else { return nil }
        let cardID = card.id
        switch (swipe, row) {
        case (.open, _):
            return .open(.card(cardID))
        case let (.reply, .thread(ref)):
            return .reply(ref)
        case let (.snooze, .thread(ref)), let (.snooze, .reminder(ref?)):
            let until = InboxRefVerbs.defaultSnooze(.snooze, kind: ref.facts.kind)?.until(from: now)
            return .send { ref.request(.snooze, cardID: cardID, requestID: $0, until: until) }
        case let (.done, .reminder(ref?)):
            guard let verb = doneVerb(ref) else { return nil }
            return .send { ref.request(verb, cardID: cardID, requestID: $0) }
        case (.done, .card):
            return .send { card.request(.done, requestID: $0) }
        case (.markRead, .card):
            return .send { card.request(.read, requestID: $0) }
        default:
            return nil
        }
    }

    /// The rows a press of `entry`'s swipes shows on (`InboxCenter.rowState`): a decision's proposal, a thread's or
    /// reminder's ref row, a card's own id and its read mark.
    static func pressRows(_ entry: InboxListEntry, card: InboxCardModel) -> [String] {
        switch row(entry, card) {
        case .approval?: [InboxApprovalCard.pressRow(card.card)]
        case let .thread(ref)?, let .reminder(ref?)?: [ref.key]
        case .reminder(nil)?, nil: []
        case .card?: [card.id, InboxPress.row(of: card.request(.read, requestID: ""))]
        }
    }

    /// The row's press state: that of the first of its press rows (`pressRows`) that has one.
    @MainActor
    static func state(_ rows: [String], center: InboxCenter) -> InboxRowState? {
        rows.lazy.compactMap(center.rowState).first
    }

    /// A blocked row's recovery (`InboxRowRecovery`), from its own press state: Refresh when a press could not be
    /// confirmed or a read the hub applied still waits for its card (`awaitsCard`), the named Retry when it was not
    /// delivered. Nil when the row's swipes are live (a refusal included: a new press supersedes it), and for a
    /// press still on its way — queued in the outbox while the Mac sleeps, which the outbox line explains.
    static func recovery(_ state: InboxRowState?, awaitsCard: Bool) -> InboxRowRecovery? {
        switch state {
        case .busy?: awaitsCard ? .refresh : nil
        case .unknown?: .refresh
        case let .refused(_, retry)? where state?.isUndelivered == true: .retry(title: state?.retryTitle ?? InboxText.retry, retry)
        case .refused?, nil: nil
        }
    }

    static func title(_ swipe: InboxSwipe) -> String {
        switch swipe {
        case .open: InboxText.openStep
        case .reply: InboxText.replyStep
        case .snooze: InboxPhoneText.later
        case .done: InboxText.done
        case .markRead: InboxPhoneText.markAsRead
        }
    }

    /// Never orange: that is waiting-for-you's (mockup §5: Reply blue, Later grey).
    static func tone(_ swipe: InboxSwipe) -> PhoneTone {
        switch swipe {
        case .open, .reply, .markRead: .blue
        case .snooze: .gray
        case .done: .green
        }
    }

    /// The entry's kind: an exploded row is its ref row (nil once that row is gone from the card); else the class
    /// the list model gave its card (`InboxListEntry.cardClass`).
    private static func row(_ entry: InboxListEntry, _ card: InboxCardModel) -> Row? {
        if let key = entry.refKey {
            return card.refRows.first { $0.key == key }.map(Row.thread)
        }
        switch entry.cardClass {
        case .approval: return .approval
        case .reminder: return .reminder(card.refRows.first { $0.facts.kind == .reminder })
        case .other: return .card
        }
    }

    /// A reminder row's Done verb, when its menu has it.
    private static func doneVerb(_ ref: InboxRefRowModel?) -> RefVerb? {
        ref?.menu.first { [.done, .resolve].contains($0) }
    }

    /// The tower marks it read: an artifact (`o<id>`) or a brief day. Opening a Watchman night or a legacy list
    /// writes nothing there, so a read swipe would be refused. Opening such a card marks it read too
    /// (`InboxCardDetailView.marksReadOnOpen`).
    static func marksRead(_ card: InboxCard) -> Bool {
        card.cardKind == .artifact || card.legacy?.kind == .morningBrief
    }
}
