import Foundation
import XCTest
@testable import WatchtowerMobile

/// The subscription screen's every state (relay client Phase 4 Task 9, mockup S20–S29, S42–S46, S57): the mockup's exact
/// texts, what wins when a press and a background outcome disagree, and that **Subscribe** is never offered over a period
/// someone already paid for.
@MainActor
final class RelaySubscriptionModelTests: XCTestCase {
    private typealias Model = RelaySubscriptionModel
    private let price = RelayProduct(id: "relay", displayPrice: "$4.99")
    private let free = RelayAccountCenter.Phase.free(ended: false)
    private let lead = "Changes reach your phone in under a second instead of tens of seconds."
    private let bullets = [
        "Up to 3 towers on this iPhone", "Encrypted end to end: our server can't read anything", "Switch back to iCloud at any time"
    ]
    private let subscribe = "Subscribe — $4.99 / month"
    private let manage = "Manage Subscription"
    private let refused = "Relay couldn't confirm this purchase. Try Restore Purchases."
    private let limit = "This subscription moved too many times this month. Try again later."
    private let noPurchases = "Relay can't take purchases right now. You're not charged again; try again later."
    private let tooOld = "Update Watchtower from the App Store to use Relay."
    private let notReached = "You're subscribed. Relay turns on as soon as Watchtower reaches it."
    private let relayIsOn = "Relay is on. Choose it for each tower in Towers."

    private func model(
        _ purchase: RelayAccountCenter.PurchaseState,
        unconfirmed: RelayAccountCenter.UnconfirmedPurchase? = nil,
        phase: RelayAccountCenter.Phase? = nil,
        config: RelayConfig = RelayConfig(origin: nil),
        product: RelayProduct? = nil,
        updateRequired: Bool = false,
        entitlementPending: Bool = false
    ) -> Model {
        Model(
            purchase: purchase, unconfirmed: unconfirmed, phase: phase ?? free, config: config, product: product,
            updateRequired: updateRequired, entitlementPending: entitlementPending
        )
    }

    func testEveryPurchaseStateHasItsCopy() {
        struct Case {
            let purchase: RelayAccountCenter.PurchaseState
            let primary: String?
            let action: Model.Button.Action?
            let line: String?
            var isError = false
            /// The frame keeps the lead and the bullets (mockup S20's shape).
            var pitches = false
        }
        let cases = [
            Case(purchase: .idle, primary: "Loading the price…", action: nil, line: nil, pitches: true),
            Case(purchase: .loadingProduct, primary: "Loading the price…", action: nil, line: nil, pitches: true),
            Case(purchase: .ready(price), primary: subscribe, action: .subscribe, line: nil, pitches: true),
            Case(
                purchase: .productFailed, primary: "Retry", action: .reloadProduct,
                line: "Couldn't load the subscription. Check your connection.", isError: true
            ),
            Case(purchase: .buying, primary: "Waiting for the App Store…", action: nil, line: nil, pitches: true),
            Case(purchase: .confirming, primary: "Confirming with Relay…", action: nil, line: nil, pitches: true),
            Case(purchase: .restoring, primary: "Restoring…", action: nil, line: nil, pitches: true),
            Case(
                purchase: .noSubscriptionFound, primary: subscribe, action: .subscribe,
                line: "No subscription found on this Apple ID.", pitches: true
            ),
            Case(
                purchase: .accountFailed, primary: "Try Again", action: .retryAccount,
                line: "Couldn't reach Relay. You weren't charged.", isError: true
            ),
            // A Restore's failure says nothing about money: it can follow a real charge.
            Case(purchase: .restoreFailed, primary: "Try Again", action: .retryAccount, line: "Couldn't reach Relay.", isError: true),
            Case(purchase: .pending, primary: nil, action: nil, line: "Waiting for approval. Relay turns on when it's approved."),
            Case(purchase: .boughtNotConfirmed, primary: "Try Again", action: .retryConfirm, line: notReached),
            Case(purchase: .refused, primary: manage, action: .manageSubscription, line: refused, isError: true),
            Case(purchase: .transferLimit, primary: manage, action: .manageSubscription, line: limit, isError: true),
            Case(purchase: .notImplemented, primary: manage, action: .manageSubscription, line: noPurchases, isError: true),
            Case(purchase: .updateRequired, primary: nil, action: nil, line: tooOld),
            Case(
                purchase: .storeFailed, primary: subscribe, action: .subscribe,
                line: "The App Store didn't finish. Nothing changed; you can try again.", isError: true, pitches: true
            ),
            Case(purchase: .done, primary: "Done", action: .done, line: relayIsOn)
        ]
        for item in cases {
            let shown = model(item.purchase, product: price)
            let name = "\(item.purchase)"
            XCTAssertEqual(shown.primary?.title, item.primary, name)
            XCTAssertEqual(shown.primary?.action, item.action, name)
            XCTAssertEqual(shown.line, item.line, name)
            XCTAssertEqual(shown.lineIsError, item.isError, name)
            XCTAssertEqual(shown.lead, item.pitches ? lead : nil, name)
            XCTAssertEqual(shown.bullets, item.pitches ? bullets : [], name)
        }
        XCTAssertEqual(Model.screenTitle, "Relay")
        XCTAssertEqual(Model.restoreTitle, "Restore Purchases")
        XCTAssertEqual(Model.termsTitle, "Terms")
        XCTAssertEqual(Model.privacyTitle, "Privacy")
    }

    private func frames() -> [(RelayAccountCenter.UnconfirmedPurchase, String?, String?)] {
        [
            (.confirming, "Confirming with Relay…", nil),
            (.notReached, "Try Again", notReached),
            (.refused, manage, refused),
            (.transferLimit, manage, limit),
            (.notImplemented, manage, noPurchases),
            (.updateRequired, nil, tooOld)
        ]
    }

    func testAnUnconfirmedPurchaseOffersNoSubscribe() {
        for (unconfirmed, primary, line) in frames() {
            for purchase: RelayAccountCenter.PurchaseState in [.ready(price), .idle, .loadingProduct, .productFailed] {
                let shown = model(purchase, unconfirmed: unconfirmed)
                let name = "\(unconfirmed) over \(purchase)"
                XCTAssertEqual(shown.primary?.title, primary, name)
                XCTAssertEqual(shown.line, line, name)
                XCTAssertNotEqual(shown.primary?.action, .subscribe, name)
                XCTAssertTrue(shown.showsRestore, name)
            }
        }
    }

    func testNoUnconfirmedPurchaseOffersSubscribeAgain() {
        XCTAssertEqual(model(.ready(price)).primary?.title, subscribe)
        // A refusal that no longer holds: the row's period ended, the screen was closed, the product loaded again.
        var shown = model(.refused)
        XCTAssertEqual(shown.primary?.title, manage)
        shown = model(.ready(price), unconfirmed: nil, phase: .free(ended: true))
        XCTAssertEqual(shown.primary?.title, subscribe)
        XCTAssertEqual(shown.primary?.action, .subscribe)
        XCTAssertNil(shown.line)
    }

    func testAPressWinsOverTheBackgroundOutcome() {
        XCTAssertEqual(model(.buying, unconfirmed: .refused).primary?.title, "Waiting for the App Store…")
        XCTAssertEqual(model(.restoring, unconfirmed: .notReached).primary?.title, "Restoring…")
        XCTAssertEqual(model(.confirming, unconfirmed: .refused).primary?.title, "Confirming with Relay…")
        XCTAssertEqual(model(.transferLimit, unconfirmed: .refused).line, limit, "a definite answer about the same thing")
        XCTAssertEqual(model(.boughtNotConfirmed, unconfirmed: .refused).line, notReached)
        let paying = RelayAccountCenter.Phase.paying(grace: false, macs: [])
        XCTAssertEqual(model(.buying, phase: paying).primary?.title, "Waiting for the App Store…", "a running press beats paying too")
        XCTAssertEqual(model(.restoring, phase: paying).primary?.title, "Restoring…")
        XCTAssertEqual(model(.confirming, phase: paying).primary?.title, "Confirming with Relay…")
    }

    /// An owner already charged needs S26 or S27, not "Nothing changed".
    func testAnUnconfirmedPurchaseWinsOverAFailedStoreCall() {
        for (unconfirmed, primary, line) in frames() {
            let shown = model(.storeFailed, unconfirmed: unconfirmed, product: price)
            XCTAssertEqual(shown.primary?.title, primary, "\(unconfirmed)")
            XCTAssertEqual(shown.line, line, "\(unconfirmed)")
            XCTAssertTrue(shown.showsRestore, "\(unconfirmed)")
        }
    }

    /// Each of these says something false, or sells, over a period Apple already sold: "Waiting for approval" after the
    /// approval, **Subscribe** on "No subscription found", "You weren't charged" to a charged owner.
    func testAnUnconfirmedPurchaseWinsOverAResultThatWouldBeFalse() {
        for purchase: RelayAccountCenter.PurchaseState in [.pending, .noSubscriptionFound, .accountFailed, .restoreFailed] {
            for (unconfirmed, primary, line) in frames() {
                let shown = model(purchase, unconfirmed: unconfirmed, product: price)
                let name = "\(unconfirmed) over \(purchase)"
                XCTAssertEqual(shown.primary?.title, primary, name)
                XCTAssertEqual(shown.line, line, name)
                XCTAssertNotEqual(shown.primary?.action, .subscribe, name)
                XCTAssertNotEqual(shown.primary?.action, .retryAccount, name)
                XCTAssertTrue(shown.showsRestore, name)
            }
        }
    }

    /// The latch stops a sale; it does not rewrite an answer. Over these seven a press could lead to a purchase, and Apple
    /// charges before the submit could say the app is too old: S43 first, not after the money.
    func testAnAppTooOldSellsNothing() {
        let selling: [RelayAccountCenter.PurchaseState] = [
            .idle, .loadingProduct, .ready(price), .productFailed, .storeFailed, .noSubscriptionFound, .accountFailed, .restoreFailed
        ]
        for purchase in selling {
            for product in [price, nil] {
                let shown = model(purchase, product: product, updateRequired: true)
                let name = "\(purchase), product \(String(describing: product))"
                XCTAssertEqual(shown.line, tooOld, name)
                XCTAssertNil(shown.primary, name)
                XCTAssertNil(shown.lead, name)
                XCTAssertNil(shown.manageSubscriptionURL, name)
                XCTAssertTrue(shown.showsRestore, name)
            }
        }
        // A press in progress keeps its frame.
        XCTAssertEqual(model(.buying, updateRequired: true).primary?.title, "Waiting for the App Store…")
        XCTAssertEqual(model(.restoring, updateRequired: true).primary?.title, "Restoring…")
        XCTAssertEqual(model(.confirming, updateRequired: true).primary?.title, "Confirming with Relay…")
        // A purchase already made says what happened to it.
        XCTAssertEqual(model(.ready(price), unconfirmed: .notReached, updateRequired: true).line, notReached)
        XCTAssertEqual(model(.ready(price), unconfirmed: .refused, updateRequired: true).line, refused)
        // A paying phone has nothing to sell either way.
        let paying = RelayAccountCenter.Phase.paying(grace: false, macs: [])
        XCTAssertEqual(model(.ready(price), phase: paying, updateRequired: true).line, relayIsOn)
        // Without the latch it sells again.
        XCTAssertEqual(model(.ready(price)).primary?.title, subscribe)
    }

    /// An answer stays as it was, with the same button: an owner refused still needs **Manage Subscription**.
    func testAnAppTooOldKeepsAnAnswer() throws {
        let page = try XCTUnwrap(URL(string: "https://apps.apple.com/account/subscriptions"))
        struct Kept {
            let purchase: RelayAccountCenter.PurchaseState
            let primary: Model.Button?
            let line: String
            var url: URL?
        }
        let manageButton = Model.Button(title: manage, action: .manageSubscription)
        let kept = [
            Kept(purchase: .done, primary: Model.Button(title: "Done", action: .done), line: relayIsOn),
            Kept(purchase: .pending, primary: nil, line: "Waiting for approval. Relay turns on when it's approved."),
            Kept(purchase: .refused, primary: manageButton, line: refused, url: page),
            Kept(purchase: .transferLimit, primary: manageButton, line: limit, url: page),
            Kept(purchase: .notImplemented, primary: manageButton, line: noPurchases, url: page),
            Kept(purchase: .boughtNotConfirmed, primary: Model.Button(title: "Try Again", action: .retryConfirm), line: notReached),
            Kept(purchase: .updateRequired, primary: nil, line: tooOld)
        ]
        for item in kept {
            let shown = model(item.purchase, product: price, updateRequired: true)
            XCTAssertEqual(shown.primary, item.primary, "\(item.purchase)")
            XCTAssertEqual(shown.line, item.line, "\(item.purchase)")
            XCTAssertEqual(shown.manageSubscriptionURL, item.url, "\(item.purchase)")
        }
    }

    func testAPayingPhoneIgnoresUnconfirmed() {
        for (unconfirmed, _, _) in frames() {
            let shown = model(.ready(price), unconfirmed: unconfirmed, phase: .paying(grace: false, macs: ["a"]))
            XCTAssertEqual(shown.line, relayIsOn, "\(unconfirmed)")
            XCTAssertEqual(shown.primary?.action, .done, "\(unconfirmed)")
        }
    }

    func testAPayingPhoneWithNoPressIsDone() {
        for grace in [false, true] {
            let paying = RelayAccountCenter.Phase.paying(grace: grace, macs: [])
            let states: [RelayAccountCenter.PurchaseState] = [
                .idle, .ready(price), .loadingProduct, .productFailed, .noSubscriptionFound, .storeFailed, .accountFailed, .restoreFailed,
                .refused, .done
            ]
            for purchase in states {
                let shown = model(purchase, phase: paying, product: price)
                XCTAssertEqual(shown.line, relayIsOn, "\(purchase)")
                XCTAssertEqual(shown.primary?.title, "Done", "\(purchase)")
                XCTAssertNil(shown.lead, "\(purchase)")
            }
        }
    }

    /// Ask #1954: with no answer from the relay the phone may be paying, so nothing sells and nothing says Relay is on.
    /// "Couldn't check" and **Retry**, which reads the account again.
    func testAnUnknownAccountOffersNoSubscribe() {
        let states: [RelayAccountCenter.PurchaseState] = [.idle, .loadingProduct, .ready(price), .productFailed, .done]
        for purchase in states {
            for product in [price, nil] {
                let shown = model(purchase, phase: .unknown, product: product)
                XCTAssertEqual(shown.primary, Model.Button(title: "Retry", action: .refreshAccount), "\(purchase)")
                XCTAssertEqual(shown.line, "Couldn't check your subscription. Check your connection.", "\(purchase)")
                XCTAssertTrue(shown.lineIsError, "\(purchase)")
                XCTAssertNil(shown.lead, "\(purchase)")
                XCTAssertEqual(shown.bullets, [], "\(purchase)")
                XCTAssertTrue(shown.showsRestore, "\(purchase)")
            }
        }
    }

    /// StoreKit's own answers and a Buy's account failure keep their line under an unknown account; only their button reads
    /// the account again instead of selling or opening the payment sheet.
    func testAnUnknownAccountKeepsAPressLineAndOnlyRetries() {
        let lines: [(RelayAccountCenter.PurchaseState, String, Bool)] = [
            (.noSubscriptionFound, "No subscription found on this Apple ID.", false),
            (.storeFailed, "The App Store didn't finish. Nothing changed; you can try again.", true),
            (.accountFailed, "Couldn't reach Relay. You weren't charged.", true)
        ]
        for (purchase, line, isError) in lines {
            for product in [price, nil] {
                let shown = model(purchase, phase: .unknown, product: product)
                XCTAssertEqual(shown.primary, Model.Button(title: "Retry", action: .refreshAccount), "\(purchase)")
                XCTAssertEqual(shown.line, line, "\(purchase)")
                XCTAssertEqual(shown.lineIsError, isError, "\(purchase)")
                XCTAssertNil(shown.lead, "\(purchase)")
            }
        }
    }

    /// A running press, an unconfirmed purchase, a Restore's failure, the update latch and a refusal keep their own frame.
    func testAnUnknownAccountKeepsThePressAndTheOtherAnswers() {
        XCTAssertEqual(model(.buying, phase: .unknown, product: price).primary?.title, "Waiting for the App Store…")
        XCTAssertEqual(model(.restoring, phase: .unknown).primary?.title, "Restoring…")
        XCTAssertEqual(model(.idle, unconfirmed: .notReached, phase: .unknown).line, notReached)
        XCTAssertEqual(model(.boughtNotConfirmed, phase: .unknown).primary?.action, .retryConfirm)
        XCTAssertEqual(model(.restoreFailed, phase: .unknown).primary?.action, .retryAccount)
        XCTAssertEqual(model(.ready(price), phase: .unknown, updateRequired: true).line, tooOld)
        XCTAssertEqual(model(.refused, phase: .unknown).line, refused)
    }

    /// The first read still out: nothing sells, the frame says it is checking; a press's own line stays.
    func testACheckingAccountSellsNothing() {
        let checking = Model.Button(title: "Checking your subscription…", action: nil)
        for purchase: RelayAccountCenter.PurchaseState in [.idle, .loadingProduct, .ready(price), .productFailed, .done] {
            let shown = model(purchase, phase: .checking, product: price)
            XCTAssertEqual(shown.primary, checking, "\(purchase)")
            XCTAssertNil(shown.line, "\(purchase)")
            XCTAssertNil(shown.lead, "\(purchase)")
        }
        let none = model(.noSubscriptionFound, phase: .checking, product: price)
        XCTAssertEqual(none.primary, checking)
        XCTAssertEqual(none.line, "No subscription found on this Apple ID.")
        XCTAssertEqual(model(.buying, phase: .checking).primary?.title, "Waiting for the App Store…")
    }

    /// #1752: an entitlement no later answer settled shows S26 over any finished press, never **Subscribe**, and its
    /// **Try Again** only checks the account. A running press and a paying answer keep theirs.
    func testAPendingEntitlementNeverSells() {
        let states: [RelayAccountCenter.PurchaseState] = [
            .idle, .ready(price), .boughtNotConfirmed, .noSubscriptionFound, .storeFailed, .updateRequired, .accountFailed,
            .restoreFailed, .done
        ]
        for phase: RelayAccountCenter.Phase in [free, .unknown, .moved] {
            for purchase in states {
                let shown = model(purchase, phase: phase, product: price, entitlementPending: true)
                XCTAssertEqual(shown.line, notReached, "\(phase) \(purchase)")
                XCTAssertEqual(shown.primary, Model.Button(title: "Try Again", action: .refreshAccount), "\(phase) \(purchase)")
                XCTAssertNil(shown.lead, "\(phase) \(purchase)")
            }
        }
        XCTAssertEqual(model(.restoring, entitlementPending: true).primary?.title, "Restoring…")
        XCTAssertEqual(model(.idle, phase: .paying(grace: false, macs: []), entitlementPending: true).primary?.action, .done)
        XCTAssertEqual(model(.boughtNotConfirmed).primary?.action, .retryConfirm, "a charge not reached keeps its Try Again")
    }

    /// Only an answer sells: a known free phone, never subscribed or ended, still sees **Subscribe**.
    func testAKnownFreeAccountStillSells() {
        for phase: RelayAccountCenter.Phase in [.free(ended: false), .free(ended: true)] {
            XCTAssertEqual(model(.ready(price), phase: phase).primary?.action, .subscribe, "\(phase)")
        }
    }

    func testManageSubscriptionOnEveryDefiniteRefusal() throws {
        let url = try XCTUnwrap(URL(string: "https://apps.apple.com/account/subscriptions"))
        for purchase: RelayAccountCenter.PurchaseState in [.refused, .transferLimit, .notImplemented] {
            XCTAssertEqual(model(purchase).manageSubscriptionURL, url, "\(purchase)")
        }
        for unconfirmed: RelayAccountCenter.UnconfirmedPurchase in [.refused, .transferLimit, .notImplemented] {
            XCTAssertEqual(model(.ready(price), unconfirmed: unconfirmed).manageSubscriptionURL, url, "\(unconfirmed)")
        }
        let others: [RelayAccountCenter.PurchaseState] = [
            .idle, .loadingProduct, .productFailed, .ready(price), .buying, .confirming, .pending, .boughtNotConfirmed,
            .accountFailed, .restoreFailed, .restoring, .noSubscriptionFound, .updateRequired, .storeFailed, .done
        ]
        for purchase in others {
            XCTAssertNil(model(purchase).manageSubscriptionURL, "\(purchase)")
            XCTAssertNotEqual(model(purchase).primary?.action, .manageSubscription, "\(purchase)")
        }
        for unconfirmed: RelayAccountCenter.UnconfirmedPurchase in [.confirming, .notReached, .updateRequired] {
            XCTAssertNil(model(.ready(price), unconfirmed: unconfirmed).manageSubscriptionURL, "\(unconfirmed)")
        }
    }

    func testThePriceComesOnlyFromTheProduct() {
        let other = RelayProduct(id: "relay", displayPrice: "€1,23")
        XCTAssertEqual(model(.ready(other)).primary?.title, "Subscribe — €1,23 / month")
        XCTAssertEqual(model(.storeFailed, product: other).primary?.title, "Subscribe — €1,23 / month")
        XCTAssertEqual(model(.noSubscriptionFound, product: other).primary?.title, "Subscribe — €1,23 / month")
    }

    /// A Restore pressed before any load found a price: no **Subscribe** to write, so **Load the Price** in S22's shape.
    /// What ended there was a Restore, not a load: S22's own **Retry** stays for a failed load.
    func testAResultWithNoPriceOffersRetry() {
        let lines: [(RelayAccountCenter.PurchaseState, String, Bool)] = [
            (.noSubscriptionFound, "No subscription found on this Apple ID.", false),
            (.storeFailed, "The App Store didn't finish. Nothing changed; you can try again.", true)
        ]
        XCTAssertEqual(model(.productFailed).primary, Model.Button(title: "Retry", action: .reloadProduct))
        for (purchase, line, isError) in lines {
            let shown = model(purchase)
            XCTAssertEqual(shown.primary, Model.Button(title: "Load the Price", action: .reloadProduct), "\(purchase)")
            XCTAssertEqual(shown.line, line, "\(purchase)")
            XCTAssertEqual(shown.lineIsError, isError, "\(purchase)")
            XCTAssertNil(shown.lead, "\(purchase)")
            XCTAssertEqual(shown.bullets, [], "\(purchase)")
            XCTAssertTrue(shown.showsRestore, "\(purchase)")
        }
    }

    func testRestoreIsDisabledOnlyWhileABuyRuns() {
        let running: [RelayAccountCenter.PurchaseState] = [.buying, .confirming, .restoring]
        for purchase in running {
            XCTAssertFalse(model(purchase).showsRestore, "\(purchase)")
            XCTAssertEqual(model(purchase).restoreTone, .secondary, "\(purchase)")
        }
        let others: [RelayAccountCenter.PurchaseState] = [
            .idle, .loadingProduct, .productFailed, .ready(price), .pending, .boughtNotConfirmed, .accountFailed, .restoreFailed,
            .noSubscriptionFound, .refused, .transferLimit, .notImplemented, .updateRequired, .storeFailed, .done
        ]
        for purchase in others {
            XCTAssertTrue(model(purchase).showsRestore, "\(purchase)")
            XCTAssertEqual(model(purchase).restoreTone, .accent, "\(purchase)")
        }
    }

    func testMissingLinksAreHidden() throws {
        let terms = try XCTUnwrap(URL(string: "https://example.com/terms"))
        let privacy = try XCTUnwrap(URL(string: "https://example.com/privacy"))
        let neither = model(.ready(price))
        XCTAssertNil(neither.termsURL)
        XCTAssertNil(neither.privacyURL)
        let both = model(.ready(price), config: RelayConfig(origin: nil, termsURL: terms, privacyURL: privacy))
        XCTAssertEqual(both.termsURL, terms)
        XCTAssertEqual(both.privacyURL, privacy)
        let one = model(.ready(price), config: RelayConfig(origin: nil, termsURL: terms))
        XCTAssertEqual(one.termsURL, terms)
        XCTAssertNil(one.privacyURL)
    }

    func testAnEmptyProductIsTheRetryState() async {
        let bed = AccountBed()
        let center = bed.makeCenter()
        bed.store.productResult = nil
        await center.loadProduct()
        // A center never started stays `.checking`; the account here is a known free one.
        let shown = model(center.purchase, unconfirmed: center.unconfirmed, product: center.product)
        XCTAssertEqual(shown.line, "Couldn't load the subscription. Check your connection.")
        XCTAssertEqual(shown.primary?.title, "Retry")
        XCTAssertEqual(shown.primary?.action, .reloadProduct)
        XCTAssertTrue(shown.lineIsError)

        bed.store.productResult = price
        await center.loadProduct()
        XCTAssertEqual(center.product, price)
        XCTAssertEqual(model(center.purchase).primary?.title, subscribe)
    }

    func testDoneNamesTheNextStep() {
        XCTAssertEqual(model(.done).line, "Relay is on. Choose it for each tower in Towers.")
        XCTAssertEqual(model(.done).primary, Model.Button(title: "Done", action: .done))
        XCTAssertFalse(model(.done).lineIsError)
    }

    /// The view loads on `.idle` only: a result's frame stays, and the load's own write never re-triggers it.
    func testOnlyAnIdlePurchaseLoadsAgain() {
        XCTAssertTrue(Model.loadsProduct(on: .idle))
        let others: [RelayAccountCenter.PurchaseState] = [
            .loadingProduct, .productFailed, .ready(price), .buying, .confirming, .pending, .boughtNotConfirmed, .accountFailed, .restoreFailed,
            .restoring, .noSubscriptionFound, .refused, .transferLimit, .notImplemented, .updateRequired, .storeFailed, .done
        ]
        for purchase in others {
            XCTAssertFalse(Model.loadsProduct(on: purchase), "\(purchase)")
        }
    }

    func testTonesAreDeclared() {
        let states: [RelayAccountCenter.PurchaseState] = [
            .idle, .loadingProduct, .productFailed, .ready(price), .buying, .confirming, .pending, .boughtNotConfirmed,
            .accountFailed, .restoreFailed, .restoring, .noSubscriptionFound, .refused, .transferLimit, .notImplemented, .updateRequired,
            .storeFailed, .done
        ]
        for purchase in states {
            let shown = model(purchase, product: price)
            XCTAssertTrue(shown.toneUses.allSatisfy { $0.tone != .orange }, "\(purchase)")
            XCTAssertTrue(shown.toneUses.contains { $0.element == "subscription links" && $0.tone == .accent }, "\(purchase)")
            XCTAssertTrue(shown.toneUses.contains { $0.element == "subscription restore" && $0.tone == shown.restoreTone }, "\(purchase)")
            let line = shown.toneUses.first { $0.element == "subscription line" }
            XCTAssertEqual(line?.tone, shown.lineIsError ? .red : nil, "\(purchase)")
        }
    }
}
