import Foundation
import WatchtowerHostedRelay

/// Settings → Macs' Relay card (relay client Phase 4 Task 7, mockup S01–S06, S41, S55): the account's state in
/// the mockup's words. Every text lives here and is asserted in `RelayCardModelTests`.
struct RelayCardModel: Equatable {
    struct Row: Equatable {
        let title: String
        /// Trailing; nil when the row carries no value.
        let value: String?
        /// What pressing this row alone does; nil for a row that only reads.
        var action: Action?
    }

    enum Action: Equatable {
        /// The subscription screen (Task 9).
        case openSubscription
        /// Read the account again.
        case retry
        /// Restore Purchases, on the subscription screen (`RelaySubscriptionPress`).
        case restore
        /// The confirmation of the account's deletion (D2).
        case deleteAccount
        /// The deletion again, confirmed already (D5, D6, D8).
        case retryDeletion
        /// Apple's subscriptions (D4, D7).
        case manageSubscription
        /// The towers in the subscription's slots, each with Remove (#3548).
        case manageTowers
    }

    /// The last row, Delete Relay Account (D1), or Deleting… with a spinner while it runs (D3).
    struct DeleteRow: Equatable {
        let title: String
        /// Running: a spinner, nothing to press.
        let busy: Bool
    }

    static let relayTitle = "Relay"
    static let sectionTitle = "Relay"
    static let subscriptionTitle = "Subscription"
    static let macsTitle = "Towers on this subscription"
    static let notSubscribed = "Not subscribed"
    static let checking = "Checking…"
    static let retry = "Retry"
    static let active = "Active"
    static let grace = "Active. Check your payment in the App Store."
    static let ended = "Ended"
    static let endedLine = "Your subscription ended."
    static let subscribe = "Subscribe"
    static let moved = "Moved"
    static let movedLine = "Your subscription moved to another iPhone."
    static let restore = "Restore Purchases"
    static let notConfirmed = "Not confirmed"
    static let notConfirmedLine = "Your purchase isn't confirmed yet."

    let rows: [Row]
    /// A sentence under the rows (the error, the warning, the unconfirmed purchase).
    let line: String?
    /// What the card offers; the row or the line opens `.openSubscription` when `actionTitle` is nil.
    let action: Action?
    /// The title of the link row that performs `action`; nil when the row or line itself does.
    let actionTitle: String?
    let toneUses: [ToneUse]
    /// nil without an identity (no account to delete) and while the deletion waits (D6: **Try Again** is the same).
    let deleteRow: DeleteRow?
    /// false on Subscribe and Restore Purchases while the deletion runs or waits (`buysBlocked`).
    let actionEnabled: Bool

    /// A deletion runs or waits for the relay's answer: nothing may buy or restore, which would make a new account the
    /// deletion's retry then deletes. A Refused, a not-started and a finished deletion give them back.
    static func buysBlocked(_ deletion: RelayAccountDeletion.State) -> Bool {
        switch deletion {
        case .deleting, .waiting, .finishing: true
        default: false
        }
    }

    /// A deletion that waits for the relay or finishes on this iPhone offers no Delete row: **Try Again** is the same.
    private static func waitsOrFinishes(_ deletion: RelayAccountDeletion.State) -> Bool {
        if case .finishing = deletion { return true }
        return deletion == .waiting
    }

    /// What pressing the card itself does: `action` when no link row performs it.
    var cardAction: Action? { actionTitle == nil ? action : nil }

    /// nil on an unavailable relay: no card at all (a dark build shows nothing of Relay).
    /// `unconfirmedPurchase` (`center.unconfirmed != nil`) replaces the card of `.free` and `.unknown`: the other
    /// phases have their own answer. `deletion` (#3349, D1–D8): a waiting, refused or not-started deletion puts its line
    /// and **Try Again** over the phase's; a finished one with no identity since is a free phone's card with the result,
    /// and **Manage Subscription** unless StoreKit definitely reports none (`subscription` `.inactive`; `.unknown` for a
    /// timed-out or not yet finished read). `hasIdentity`: the phone holds a relay account, so the
    /// delete row shows. `noAnswer` (`center.readNoAnswer`): the line of `.unknown`.
    init?(
        availability: RelayAvailability,
        phase: RelayAccountCenter.Phase,
        unconfirmedPurchase: Bool,
        deletion: RelayAccountDeletion.State = .idle,
        hasIdentity: Bool = false,
        subscription: StoreKitSubscription = .inactive,
        noAnswer: RelayNoAnswer = .unreachable
    ) {
        guard case .available = availability else { return nil }
        var line: String?
        var action: Action?
        var actionTitle: String?
        var lineTone = PhoneTone.secondary
        var cardRows: [Row]
        switch phase {
        case .checking:
            cardRows = [Row(title: Self.relayTitle, value: Self.checking)]
        case .unknown where !unconfirmedPurchase:
            cardRows = [Row(title: Self.relayTitle, value: nil)]
            line = noAnswer.line
            lineTone = .red
            action = .retry
            actionTitle = Self.retry
        case .free(ended: false) where !unconfirmedPurchase:
            cardRows = [Row(title: Self.relayTitle, value: Self.notSubscribed)]
            action = .openSubscription
        case .free where !unconfirmedPurchase:
            cardRows = [Row(title: Self.subscriptionTitle, value: Self.ended)]
            line = Self.endedLine
            action = .openSubscription
            actionTitle = Self.subscribe
        case .unknown, .free:
            cardRows = [Row(title: Self.subscriptionTitle, value: Self.notConfirmed)]
            line = Self.notConfirmedLine
            action = .openSubscription
        case let .paying(grace, macs):
            cardRows = [
                Row(title: Self.subscriptionTitle, value: Self.active),
                // Not while a deletion runs or waits: the slots go with the account.
                Row(
                    title: Self.macsTitle, value: "\(macs.count) of \(HostedRelayLimits.maxMacSlots)",
                    action: macs.isEmpty || Self.buysBlocked(deletion) ? nil : .manageTowers
                )
            ]
            if grace { line = Self.grace }
        case .moved:
            cardRows = [Row(title: Self.subscriptionTitle, value: Self.moved)]
            line = Self.movedLine
            action = .restore
            actionTitle = Self.restore
        }
        var face = Face(rows: cardRows, line: line, lineTone: lineTone, action: action, actionTitle: actionTitle)
        Self.overlay(deletion, hasIdentity: hasIdentity, subscription: subscription, on: &face)
        (cardRows, line, lineTone, action, actionTitle) = (face.rows, face.line, face.lineTone, face.action, face.actionTitle)
        rows = cardRows
        self.line = line
        self.action = action
        self.actionTitle = actionTitle
        let buys = actionTitle != nil && (action == .restore || action == .openSubscription)
        actionEnabled = !(buys && Self.buysBlocked(deletion))
        if hasIdentity, !Self.waitsOrFinishes(deletion) {
            let busy = deletion == .deleting
            deleteRow = DeleteRow(title: busy ? RelayAccountDeletionCopy.deleting : RelayAccountDeletionCopy.deleteRow, busy: busy)
        } else {
            deleteRow = nil
        }
        var uses = [ToneUse(element: "relay card rows", tone: .secondary, role: .info)]
        if line != nil { uses.append(ToneUse(element: "relay card line", tone: lineTone, role: .info)) }
        if let deleteRow {
            uses.append(ToneUse(element: "relay card delete row", tone: deleteRow.busy ? .secondary : .red, role: .info))
        }
        toneUses = uses
    }

    /// The card's rows, line and action, as the phase leaves them and as a deletion overrides them.
    private struct Face {
        var rows: [Row]
        var line: String?
        var lineTone: PhoneTone
        var action: Action?
        var actionTitle: String?
    }

    /// A waiting, refused or not-started deletion puts its line and **Try Again** over the phase's; a finished one with
    /// no identity since is a free phone's card with the result (D4, D7).
    private static func overlay(
        _ deletion: RelayAccountDeletion.State,
        hasIdentity: Bool,
        subscription: StoreKitSubscription,
        on face: inout Face
    ) {
        switch deletion {
        case let .deleted(untold, reset) where !hasIdentity:
            // Only StoreKit's definite none drops Manage Subscription; the line claims an active one only when it says so.
            let manages = subscription != .inactive
            face.rows = [Row(title: relayTitle, value: notSubscribed)]
            face.line = RelayAccountDeletionCopy.deletedLine(
                untold: untold, subscriptionActive: subscription == .active, reset: reset)
            face.lineTone = .secondary
            face.action = manages ? .manageSubscription : .openSubscription
            face.actionTitle = manages ? RelayAccountDeletionCopy.manageSubscription : nil
        case .waiting:
            (face.line, face.lineTone) = (RelayAccountDeletionCopy.waiting, .secondary)
            (face.action, face.actionTitle) = (.retryDeletion, RelayAccountDeletionCopy.tryAgain)
        case let .finishing(reset):
            let line = reset ? RelayAccountDeletionCopy.finishingReset : RelayAccountDeletionCopy.finishingDeleted
            (face.line, face.lineTone) = (line, .secondary)
            (face.action, face.actionTitle) = (.retryDeletion, RelayAccountDeletionCopy.tryAgain)
        case let .refused(unlinked):
            (face.line, face.lineTone) = (RelayAccountDeletionCopy.refusedLine(unlinked: unlinked), .red)
            (face.action, face.actionTitle) = (.retryDeletion, RelayAccountDeletionCopy.tryAgain)
        case .notStarted:
            (face.line, face.lineTone) = (RelayAccountDeletionCopy.notStarted, .red)
            (face.action, face.actionTitle) = (.retryDeletion, RelayAccountDeletionCopy.tryAgain)
        default:
            break
        }
    }
}
