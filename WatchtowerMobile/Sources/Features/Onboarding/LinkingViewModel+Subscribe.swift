import Foundation
import Observation

/// Subscribe on a refusal a Relay subscription lifts (#2488): the screen leads with **Subscribe** while the scanned code
/// is kept, and the kept code opens again as soon as the Relay account center says this phone pays, whether the
/// subscription sheet is still open, was closed during the purchase (Ask to Buy, a slow confirm), or was never the one
/// that bought (a restore, a purchase finished by the center's next pass).
extension LinkingViewModel {
    /// Whether the failure screen leads with Subscribe: a refusal a subscription lifts, its code kept to open again, and
    /// the app's Relay account center (built only while the relay is available, `AppRoot.wireRelayAccount`; a dark build
    /// has none).
    func offersSubscribe(hasAccountCenter: Bool) -> Bool {
        guard hasAccountCenter, case let .failed(failure) = phase, failure.liftedBySubscribing else { return false }
        return retryCode != nil
    }

    /// Follows `center` for the life of the app: every change of its purchase or phase is handed to
    /// `subscriptionMoved`. Observation re-arms before the answer is acted on, so no change is missed meanwhile.
    func followSubscription(_ center: RelayAccountCenter) {
        withObservationTracking {
            _ = center.purchase
            _ = center.phase
        } onChange: { [weak self, weak center] in
            Task { @MainActor in
                guard let self, let center else { return }
                self.followSubscription(center)
                await self.subscriptionMoved(purchase: center.purchase, phase: center.phase)
            }
        }
    }

    /// The account center's answer moved: once it says this phone pays (a purchase `.done`, bought or restored, or the
    /// phase `.paying`), a Subscribe refusal's kept code opens again, so the route reads paying and links over Relay.
    /// Any other answer (cancelled, pending, refused, not confirmed) leaves the refusal as it is.
    func subscriptionMoved(purchase: RelayAccountCenter.PurchaseState, phase centerPhase: RelayAccountCenter.Phase) async {
        let pays: Bool = if case .paying = centerPhase { true } else { purchase == .done }
        guard pays, offersSubscribe(hasAccountCenter: true) else { return }
        await retryFailedCode()
    }
}
