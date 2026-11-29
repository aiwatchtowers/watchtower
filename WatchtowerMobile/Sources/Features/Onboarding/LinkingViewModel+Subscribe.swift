import Foundation
import Observation

/// The Relay account center's answer as Subscribe on a refusal reads it (#2488).
struct RelayCenterAnswer: Equatable {
    var purchase: RelayAccountCenter.PurchaseState
    var phase: RelayAccountCenter.Phase

    init(purchase: RelayAccountCenter.PurchaseState, phase: RelayAccountCenter.Phase) {
        self.purchase = purchase
        self.phase = phase
    }

    @MainActor init(_ center: RelayAccountCenter) {
        self.init(purchase: center.purchase, phase: center.phase)
    }

    var done: Bool { purchase == .done }

    var paying: Bool {
        if case .paying = phase { return true }
        return false
    }

    /// The phone became paying since `before`: a purchase that turned `.done`, or a phase that turned `.paying`. A
    /// `.done` left over from an earlier press, or a `.paying` that was already there, is no news.
    func paysNewly(since before: Self?) -> Bool {
        (done && before?.done != true) || (paying && before?.paying != true)
    }
}

/// Subscribe's state on the link model: the sheet over the refusal, and the account center's last answer seen.
@MainActor @Observable
final class LinkSubscription {
    /// The subscription sheet over a refusal's Subscribe. The model closes it when the kept code opens again, so the
    /// open's own answer (`.expired`, a new refusal, the link) is never hidden under it.
    var sheetShown = false
    /// The center's answer last handed to `subscriptionMoved`: only a change into paying since it opens the code.
    @ObservationIgnored var lastAnswer: RelayCenterAnswer?
    /// The center's answer when the current scan began: a refusal compares with it (`retryIfPayingSinceTheScan`).
    @ObservationIgnored var answerAtScan: RelayCenterAnswer?
    /// The center followed (`followSubscription`); nil in a dark build.
    @ObservationIgnored weak var center: RelayAccountCenter?
}

/// Subscribe on a refusal a Relay subscription lifts (#2488): the screen leads with **Subscribe** while the scanned code
/// is kept, and the kept code opens again as soon as the Relay account center turns paying, whether the subscription
/// sheet is still open, was closed during the purchase (Ask to Buy, a slow confirm), or was never the one that bought
/// (a restore, a purchase finished by the center's next pass).
extension LinkingViewModel {
    /// Whether the failure screen leads with Subscribe: a refusal a subscription lifts, its code kept to open again, and
    /// the app's Relay account center (built only while the relay is available, `AppRoot.wireRelayAccount`; a dark build
    /// has none).
    func offersSubscribe(hasAccountCenter: Bool) -> Bool {
        guard hasAccountCenter, case let .failed(failure) = phase, failure.liftedBySubscribing else { return false }
        return retryCode != nil
    }

    /// Follows `center` for the life of the app: its answer now is the baseline, and every change of its purchase or
    /// phase is handed to `subscriptionMoved`. Observation re-arms before the answer is acted on, so no change is missed.
    func followSubscription(_ center: RelayAccountCenter) {
        subscription.center = center
        subscription.lastAnswer = RelayCenterAnswer(center)
        observe(center)
    }

    /// A new scan (`open`): the kept code and the sheet go, and the center's answer now is what a refusal of this
    /// scan compares with.
    func subscriptionScanStarted() {
        retryCode = nil
        subscription.sheetShown = false
        subscription.answerAtScan = subscription.center.map { RelayCenterAnswer($0) }
    }

    /// A refusal that kept its code, just shown: when the center turned paying while this scan read the account (a
    /// purchase that landed during the read, whose move `subscriptionMoved` could not act on), the kept code opens
    /// again at once. A paying answer older than the scan does not (the read said free); the retry is a new scan whose
    /// baseline is paying, so it happens at most once per code.
    func retryIfPayingSinceTheScan() async {
        guard let center = subscription.center, offersSubscribe(hasAccountCenter: true),
              RelayCenterAnswer(center).paysNewly(since: subscription.answerAtScan) else { return }
        await retryFailedCode()
    }

    private func observe(_ center: RelayAccountCenter) {
        withObservationTracking {
            _ = center.purchase
            _ = center.phase
        } onChange: { [weak self, weak center] in
            Task { @MainActor in
                guard let self, let center else { return }
                self.observe(center)
                await self.subscriptionMoved(to: RelayCenterAnswer(center))
            }
        }
    }

    /// The account center's answer moved: when it turned paying since the last answer (`RelayCenterAnswer.paysNewly`),
    /// a Subscribe refusal's kept code opens again (the sheet closed first), so the route reads paying and links over
    /// Relay. Any other move (the sheet loading its price, a cancel, Ask to Buy, a refusal, a stale answer) leaves the
    /// refusal as it is.
    func subscriptionMoved(to answer: RelayCenterAnswer) async {
        let before = subscription.lastAnswer
        subscription.lastAnswer = answer
        guard answer.paysNewly(since: before), offersSubscribe(hasAccountCenter: true) else { return }
        subscription.sheetShown = false
        await retryFailedCode()
    }
}
