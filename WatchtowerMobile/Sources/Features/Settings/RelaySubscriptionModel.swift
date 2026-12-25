import Foundation
import WatchtowerHostedRelay

/// The Relay subscription screen (relay client Phase 4 Task 9, mockup S20–S29, S42–S46, S57): which frame shows for a press
/// and the account's state, in the mockup's words. Every text lives here and is asserted in `RelaySubscriptionModelTests`.
///
/// **What shows.** A running press wins. Then a paying phone is done (S29): the screen has nothing to sell. Then a purchase
/// the relay has not confirmed, over any state that would sell or say something false about it: **Subscribe** is not offered
/// during a period someone already paid for, and an owner already charged is not told "Nothing changed", "You weren't
/// charged" or "Waiting for approval". A press's own answer about the same thing (S26, S27, S28, S42, S43) and S29 keep
/// their frame. Then an app too old for the relay (S43), before Apple can charge: over the states whose press can lead to a
/// purchase only, because the latch stops a sale and does not rewrite an answer. Then the press's result, except that an
/// account the relay gave no answer about (`.unknown`) sells nothing and says nothing is done: the phone may be paying
/// (ask #1954, board #1752). The frames that would become "Couldn't check" with **Retry**; StoreKit's own answers (S45,
/// S57) and a Buy's account failure (S46) keep their line, and their button becomes that **Retry** too. While the first
/// read is out (`.checking`) the same frames show "Checking your subscription…" in its place.
struct RelaySubscriptionModel: Equatable {
    struct Button: Equatable {
        enum Action: Equatable {
            case subscribe
            /// `reloadProduct()`: S22, and S45 and S57 with no price.
            case reloadProduct
            /// `retryAccount()`, S46: the press that stopped at the account.
            case retryAccount
            /// `retryConfirm()`, S26.
            case retryConfirm
            /// `recheck()`: the account read again, on the frames of an unknown account.
            case refreshAccount
            case manageSubscription
            case done
        }

        let title: String
        /// nil: the frame's progress label, nothing to press.
        let action: Action?
    }

    static let screenTitle = "Relay"
    static let restoreTitle = "Restore Purchases"
    static let termsTitle = "Terms"
    static let privacyTitle = "Privacy"
    /// Apple's own page for the owner's subscriptions: this screen imports no StoreKit.
    static let manageSubscriptionPage = URL(string: "https://apps.apple.com/account/subscriptions")

    private static let leadLine = "Changes reach your phone in under a second instead of tens of seconds."
    private static let pitchBullets = [
        "Up to \(HostedRelayLimits.maxMacSlots) towers on this iPhone",
        "Encrypted end to end: our server can't read anything",
        "Switch back to iCloud at any time"
    ]

    /// The frames that still sell have the lead and the bullets; a frame that answers one question does not.
    let lead: String?
    let bullets: [String]
    let primary: Button?
    let line: String?
    let lineIsError: Bool
    /// **Restore Purchases** can be pressed. While a press runs the link stays in place, dimmed (mockup S23).
    let showsRestore: Bool
    let restoreTone: PhoneTone
    let manageSubscriptionURL: URL?
    let termsURL: URL?
    let privacyURL: URL?
    let toneUses: [ToneUse]

    /// `product`: the center's last loaded one, for the frames with **Subscribe** that carry none of their own (S45, S57).
    /// Without it they offer **Load the Price** in S22's shape: no price is written in code. `updateRequired`: the center's latch.
    /// `entitlementPending`: the relay entitled a press and no later answer settled it (`pendingEntitlementSince != nil`):
    /// S26 over any finished press, never **Subscribe**, and its **Try Again** only checks the account (#1752).
    /// `buysBlocked`: a deletion of the account runs or waits for its answer (`RelayCardModel.buysBlocked`, #3349):
    /// **Subscribe** and **Restore Purchases** stay in place, dimmed.
    /// `readNoAnswer`, `pressNoAnswer` (the center's): why the account is `.unknown`, and why S46 and S46b stopped.
    init(
        purchase: RelayAccountCenter.PurchaseState,
        unconfirmed: RelayAccountCenter.UnconfirmedPurchase?,
        phase: RelayAccountCenter.Phase,
        config: RelayConfig,
        product: RelayProduct? = nil,
        updateRequired: Bool = false,
        entitlementPending: Bool = false,
        buysBlocked: Bool = false,
        readNoAnswer: RelayNoAnswer = .unreachable,
        pressNoAnswer: RelayNoAnswer = .unreachable
    ) {
        let shown = Self.shown(purchase, unconfirmed, phase, updateRequired: updateRequired, entitlementPending: entitlementPending)
        var own = Self.frame(of: shown, product: product, pressNoAnswer: pressNoAnswer)
        if entitlementPending, own.primary?.action == .retryConfirm {
            own.primary = Button(title: "Try Again", action: .refreshAccount)
        }
        let frame: Frame
        switch phase {
        case .unknown: frame = Self.unchecked(shown, own, with: Self.retryCheck, noAnswer: readNoAnswer)
        case .checking: frame = Self.unchecked(shown, own, with: Self.checking, noAnswer: readNoAnswer)
        default: frame = own
        }
        lead = frame.sells ? Self.leadLine : nil
        bullets = frame.sells ? Self.pitchBullets : []
        if buysBlocked, let button = frame.primary, button.action == .subscribe || button.action == .retryAccount {
            primary = Button(title: button.title, action: nil)
        } else {
            primary = frame.primary
        }
        line = frame.line
        lineIsError = frame.isError
        switch purchase {
        case .buying, .confirming, .restoring: showsRestore = false
        default: showsRestore = !buysBlocked
        }
        restoreTone = showsRestore ? .accent : .secondary
        manageSubscriptionURL = frame.primary?.action == .manageSubscription ? Self.manageSubscriptionPage : nil
        termsURL = config.termsURL
        privacyURL = config.privacyURL
        var uses = [
            ToneUse(element: "subscription links", tone: .accent, role: .info),
            ToneUse(element: "subscription restore", tone: restoreTone, role: .info)
        ]
        if frame.isError {
            uses.append(ToneUse(element: "subscription line", tone: .red, role: .info))
        }
        toneUses = uses
    }

    /// The view loads again on this while on screen (`.onChange(of: purchase)`). Never on the load's own writes.
    static func loadsProduct(on purchase: RelayAccountCenter.PurchaseState) -> Bool {
        purchase == .idle
    }

    private static func isPaying(_ phase: RelayAccountCenter.Phase) -> Bool {
        if case .paying = phase { return true }
        return false
    }

    /// The state whose frame shows: see "What shows" above.
    private static func shown(
        _ purchase: RelayAccountCenter.PurchaseState,
        _ unconfirmed: RelayAccountCenter.UnconfirmedPurchase?,
        _ phase: RelayAccountCenter.Phase,
        updateRequired: Bool,
        entitlementPending: Bool
    ) -> RelayAccountCenter.PurchaseState {
        switch purchase {
        case .buying, .confirming, .restoring: return purchase
        default: break
        }
        if isPaying(phase) { return .done }
        if entitlementPending { return .boughtNotConfirmed }
        guard let unconfirmed else {
            return updateRequired && canLeadToAPurchase(purchase) ? .updateRequired : purchase
        }
        switch purchase {
        case .idle, .loadingProduct, .productFailed, .ready, .storeFailed, .pending, .noSubscriptionFound, .accountFailed, .restoreFailed:
            switch unconfirmed {
            case .confirming: return .confirming
            case .notReached: return .boughtNotConfirmed
            case .refused: return .refused
            case .transferLimit: return .transferLimit
            case .notImplemented: return .notImplemented
            case .updateRequired: return .updateRequired
            }
        default:
            return purchase
        }
    }

    /// **Subscribe**, or a press on the way to it (a load, **Try Again** on S46 and S46b). The rest are answers: `updateRequired` leaves them.
    private static func canLeadToAPurchase(_ purchase: RelayAccountCenter.PurchaseState) -> Bool {
        switch purchase {
        case .idle, .loadingProduct, .ready, .productFailed, .storeFailed, .noSubscriptionFound, .accountFailed, .restoreFailed: true
        default: false
        }
    }

    private static let retryCheck = Button(title: "Retry", action: .refreshAccount)
    private static let checking = Button(title: "Checking your subscription…", action: nil)

    /// An account with no answer yet (`.unknown`, or `.checking` while the first read is out): nothing sells, nothing
    /// says Relay is on, and a Buy's retry opens no payment sheet. `button` is **Retry**, or the check's progress label.
    private static func unchecked(
        _ shown: RelayAccountCenter.PurchaseState, _ own: Frame, with button: Button, noAnswer: RelayNoAnswer
    ) -> Frame {
        switch shown {
        case .idle, .loadingProduct, .ready, .productFailed, .done:
            guard button.action != nil else { return Frame(primary: button) }
            let line = noAnswer == .unreachable ? "Couldn't check your subscription. Check your connection." : noAnswer.line
            return Frame(primary: button, line: line, isError: true)
        case .noSubscriptionFound, .storeFailed, .accountFailed:
            return Frame(primary: button, line: own.line, isError: own.isError)
        default:
            return own
        }
    }

    private struct Frame {
        var sells = false
        var primary: Button?
        var line: String?
        var isError = false
    }

    /// S45 and S57 with no price: a Restore ended there, so "Retry" would not say what the press does.
    private static let loadPrice = Button(title: "Load the Price", action: .reloadProduct)

    private static func frame(
        of state: RelayAccountCenter.PurchaseState, product: RelayProduct?, pressNoAnswer: RelayNoAnswer
    ) -> Frame {
        func subscribe(_ product: RelayProduct?) -> Button? {
            product.map { Button(title: "Subscribe — \($0.displayPrice) / month", action: .subscribe) }
        }
        func busy(_ title: String) -> Frame {
            Frame(sells: true, primary: Button(title: title, action: nil))
        }
        switch state {
        case .idle, .loadingProduct:
            return busy("Loading the price…")
        case .ready(let own):
            return Frame(sells: true, primary: subscribe(own))
        case .buying:
            return busy("Waiting for the App Store…")
        case .confirming:
            return busy("Confirming with Relay…")
        case .restoring:
            return busy("Restoring…")
        case .noSubscriptionFound:
            return Frame(
                sells: product != nil, primary: subscribe(product) ?? loadPrice, line: "No subscription found on this Apple ID."
            )
        case .storeFailed:
            return Frame(
                sells: product != nil, primary: subscribe(product) ?? loadPrice,
                line: "The App Store didn't finish. Nothing changed; you can try again.", isError: true
            )
        case .productFailed, .accountFailed, .restoreFailed, .pending, .boughtNotConfirmed, .refused, .transferLimit, .notImplemented,
             .updateRequired, .done:
            return answer(state, pressNoAnswer: pressNoAnswer)
        }
    }

    /// The frames that answer one question and sell nothing. The selling states never reach it.
    private static func answer(_ state: RelayAccountCenter.PurchaseState, pressNoAnswer: RelayNoAnswer) -> Frame {
        func manage(_ line: String) -> Frame {
            Frame(primary: Button(title: "Manage Subscription", action: .manageSubscription), line: line, isError: true)
        }
        switch state {
        case .productFailed:
            return Frame(
                primary: Button(title: "Retry", action: .reloadProduct),
                line: "Couldn't load the subscription. Check your connection.", isError: true
            )
        case .accountFailed:
            return Frame(
                primary: Button(title: "Try Again", action: .retryAccount),
                line: "\(pressNoAnswer.line) You weren't charged.", isError: true
            )
        case .restoreFailed:
            return Frame(
                primary: Button(title: "Try Again", action: .retryAccount), line: pressNoAnswer.line, isError: true
            )
        case .pending:
            return Frame(line: "Waiting for approval. Relay turns on when it's approved.")
        case .boughtNotConfirmed:
            return Frame(
                primary: Button(title: "Try Again", action: .retryConfirm),
                line: "You're subscribed. Relay turns on as soon as Watchtower reaches it."
            )
        case .refused:
            return manage("Relay couldn't confirm this purchase. Try Restore Purchases.")
        case .transferLimit:
            return manage("This subscription moved too many times this month. Try again later.")
        case .notImplemented:
            return manage("Relay can't take purchases right now. You're not charged again; try again later.")
        case .updateRequired:
            return Frame(line: "Update Watchtower from the App Store to use Relay.")
        case .done:
            return Frame(primary: Button(title: "Done", action: .done), line: "Relay is on. Choose it for each tower in Towers.")
        default:
            return Frame()
        }
    }
}

/// The deletion's confirmation as shown (D2): its message and the relay ids it lists as unlinked, one value, so Delete
/// tells the Macs of the dialog on screen (H4).
struct RelayDeletionConfirmation: Equatable {
    let message: String
    let unlinkedIDs: [String]
}

/// A press on the Relay card, apart from the view; Now's banner (Task 10) restores the same way. Returns the work it started,
/// for a test to await. `confirmDeletion` asks before the deletion (D2); **Try Again** goes on with a set marker's Macs at
/// once, and with none set asks again (`RelayAccountDeletion.tryAgainAsks`, H1). A Restore ends the Deleted card's message (`dismissDeleted`).
@MainActor
enum RelaySubscriptionPress {
    @discardableResult
    static func card(
        _ action: RelayCardModel.Action,
        center: RelayAccountCenter?,
        deletion: RelayAccountDeletion? = nil,
        open: () -> Void,
        confirmDeletion: () -> Void = {},
        manage: () -> Void = {},
        manageTowers: () -> Void = {}
    ) -> Task<Void, Never>? {
        switch action {
        case .openSubscription:
            open()
            return nil
        case .retry:
            return Task { await center?.recheck() }
        case .restore:
            return restore(center: center, deletion: deletion, open: open)
        case .deleteAccount:
            confirmDeletion()
            return nil
        case .retryDeletion:
            guard let deletion else { return nil }
            guard !deletion.tryAgainAsks else {
                confirmDeletion()
                return nil
            }
            return Task { await deletion.retry() }
        case .manageSubscription:
            manage()
            return nil
        case .manageTowers:
            manageTowers()
            return nil
        }
    }

    /// The deletion's confirmation (D2) for the Macs as they read now.
    static func confirmation(_ deletion: RelayAccountDeletion) async -> RelayDeletionConfirmation {
        let macs = await deletion.confirmationMacs()
        return RelayDeletionConfirmation(
            message: RelayAccountDeletionCopy.message(unlinked: macs.unlinked, onICloud: macs.onICloud),
            unlinkedIDs: macs.unlinkedIDs
        )
    }

    /// Delete in the confirmation on screen: the deletion tells the Macs that one lists, never a later read (H4).
    @discardableResult
    static func delete(_ shown: RelayDeletionConfirmation, deletion: RelayAccountDeletion?) -> Task<Void, Never>? {
        guard let deletion else { return nil }
        return Task { await deletion.start(confirmed: shown.unlinkedIDs) }
    }

    /// Every Buy and Restore asks first (#3349): false while a deletion runs or waits (`RelayCardModel.buysBlocked`), as a
    /// purchase then would make the account the deletion's retry deletes; otherwise a finished deletion's Deleted message
    /// ends (`dismissDeleted`) and the press goes on.
    static func mayBuy(_ deletion: RelayAccountDeletion?) -> Bool {
        guard let deletion else { return true }
        guard !RelayCardModel.buysBlocked(deletion.state) else { return false }
        deletion.dismissDeleted()
        return true
    }

    /// The restore starts and the screen opens at once, so its S44 and then its result show there. The product's load goes
    /// first: the restore takes over the state and the load only keeps the price, which S45 and S57 sell with. nil, with
    /// nothing started or opened, while `deletion` blocks it (`mayBuy`).
    @discardableResult
    static func restore(center: RelayAccountCenter?, deletion: RelayAccountDeletion? = nil, open: () -> Void) -> Task<Void, Never>? {
        guard mayBuy(deletion) else { return nil }
        let load = Task { await center?.loadProduct() }
        let restore = Task { await center?.restore() }
        open()
        return Task {
            await load.value
            await restore.value
        }
    }
}
