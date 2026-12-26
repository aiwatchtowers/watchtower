import Foundation
import WatchtowerHostedRelay
import XCTest
@testable import WatchtowerMobile

/// #3529: "Couldn't reach Relay" is only for a relay that did not answer; every other failure says what it is.
@MainActor
final class RelayNoAnswerTests: XCTestCase {
    private let until = Date(timeIntervalSince1970: 1_000)

    func testEveryErrorHasItsReason() {
        let table: [(any Error, RelayNoAnswer)] = [
            (RelaySubmitRefusal.unreachable, .unreachable),
            (HostedRelayPairing.Refusal.unreachable, .unreachable),
            (HostedRelayError.unreachable, .unreachable),
            (HostedRelayError.server(code: .unavailable, retryAfter: nil), .unreachable),
            (HostedRelayError.undecodable(status: 503), .unreachable),
            (RelaySubmitRefusal.attestationBackoff(until: until), .attestation),
            (HostedRelayPairing.Refusal.attestationBackoff(until: until), .attestation),
            (HostedRelayError.attestation(.retryLater(after: .seconds(1))), .attestation),
            (HostedRelayError.attestation(.notSupported), .attestation),
            (RelaySubmitRefusal.updateRequired, .updateRequired),
            (HostedRelayPairing.Refusal.updateRequired, .updateRequired),
            (HostedRelayError.attestation(.updateRequired), .updateRequired),
            (HostedRelayError.undecodable(status: 200), .failed),
            (HostedRelayError.server(code: .unspecified, retryAfter: nil), .failed),
            (HostedRelayPairing.Refusal.replacementLimit, .failed),
            (RelayRegistrationBlocked(), .failed),
            (RelayRegistrationFailed(refusal: .unreachable), .unreachable),
            (RelayRegistrationFailed(refusal: .attestationBackoff(until: until)), .attestation),
            (RelayRegistrationFailed(refusal: .updateRequired), .updateRequired),
            (RelayRegistrationFailed(refusal: nil), .failed),
            (RelayRegistrationFailed(refusal: nil, cause: HostedRelayError.attestation(.notSupported)), .attestation),
            (RelayRegistrationFailed(refusal: nil, cause: HostedRelayError.server(code: .forbidden, retryAfter: nil)), .failed)
        ]
        for (error, reason) in table {
            XCTAssertEqual(RelayNoAnswer(error), reason, "\(error)")
        }
    }

    func testOnlyNoAnswerSaysCouldntReachRelay() {
        let lines: [(RelayNoAnswer, String, LinkFailure)] = [
            (.unreachable, "Couldn't reach Relay.", .relayUnreachable),
            (.attestation, "Couldn't verify this iPhone with Apple. Try again later.", .relayNotVerified),
            (.updateRequired, "Update Watchtower to use Relay.", .updateApp),
            (.failed, "Something went wrong with Relay. Try again later.", .relayFailed)
        ]
        for (reason, line, failure) in lines {
            XCTAssertEqual(reason.line, line)
            XCTAssertEqual(reason.linkFailure, failure)
        }
    }

    func testTheLinkScreensNewCopy() {
        let copy: [(LinkFailure, String, String)] = [
            (.relayNotVerified, "Couldn't verify this iPhone with Apple", "Wait a few minutes and scan again"),
            (.relayFailed, "Something went wrong with Relay", "Wait a few minutes and scan again")
        ]
        for (failure, title, hint) in copy {
            XCTAssertEqual(failure.title, title)
            XCTAssertEqual(failure.hint, hint)
            XCTAssertTrue(failure.offersScan, "\(failure): Scan again")
        }
    }

    func testEveryScreenShowsTheReason() throws {
        for reason in [RelayNoAnswer.unreachable, .attestation, .updateRequired, .failed] {
            let card = try XCTUnwrap(RelayCardModel(
                availability: .available(try RelayOrigin("https://relay.example.com")), phase: .unknown,
                unconfirmedPurchase: false, noAnswer: reason
            ))
            XCTAssertEqual(card.line, reason.line)
            XCTAssertEqual(screen(.accountFailed, press: reason).line, "\(reason.line) You weren't charged.")
            XCTAssertEqual(screen(.restoreFailed, press: reason).line, reason.line)
        }
        XCTAssertEqual(
            screen(.idle, phase: .unknown, read: .unreachable).line, "Couldn't check your subscription. Check your connection."
        )
        XCTAssertEqual(screen(.idle, phase: .unknown, read: .failed).line, RelayNoAnswer.failed.line)
    }

    private func screen(
        _ purchase: RelayAccountCenter.PurchaseState,
        phase: RelayAccountCenter.Phase = .free(ended: false),
        read: RelayNoAnswer = .unreachable,
        press: RelayNoAnswer = .unreachable
    ) -> RelaySubscriptionModel {
        RelaySubscriptionModel(
            purchase: purchase, unconfirmed: nil, phase: phase, config: RelayConfig(origin: nil),
            readNoAnswer: read, pressNoAnswer: press
        )
    }

    // MARK: - The account center

    private func started(_ bed: AccountBed) async -> RelayAccountCenter {
        let center = bed.makeCenter()
        center.start()
        await center.foreground()?.value
        return center
    }

    /// The owner's phone: Apple would not attest, the relay was up, and both presses said "Couldn't reach Relay".
    func testAPressAppleDidNotVouchForIsNotUnreachable() async {
        let presses: [((RelayAccountCenter) -> () async -> Void, RelayAccountCenter.PurchaseState)] = [
            (RelayAccountCenter.buy, .accountFailed), (RelayAccountCenter.restore, .restoreFailed)
        ]
        for (press, ended) in presses {
            let bed = AccountBed()
            let center = await started(bed)
            bed.attest.script(.attestKey, failures: [.serverUnavailable])

            await press(center)()

            XCTAssertEqual(center.pressNoAnswer, .attestation)
            XCTAssertEqual(center.purchase, ended)
            XCTAssertEqual(bed.store.accountTokens, [], "nothing was charged")
            XCTAssertFalse(bed.ops.contains("register"), "the relay was not asked")
        }
    }

    func testAPressTheRelayAnsweredWithAnErrorIsNotUnreachable() async {
        let bed = AccountBed()
        let center = await started(bed)
        bed.fake.failNext("register", with: .unspecified)

        await center.buy()

        XCTAssertEqual(center.purchase, .accountFailed)
        XCTAssertEqual(center.pressNoAnswer, .failed)
    }

    /// A read's reason follows the last read: an error answer, then a relay that is down.
    func testAReadKeepsWhyItFailed() async throws {
        let bed = AccountBed()
        _ = try await bed.register()
        bed.fake.failNext("getAccountState", with: .unspecified)
        let center = await started(bed)
        XCTAssertEqual(center.phase, .unknown)
        XCTAssertEqual(center.readNoAnswer, .failed)

        bed.fake.crash()
        await center.recheck()
        XCTAssertEqual(center.phase, .unknown)
        XCTAssertEqual(center.readNoAnswer, .unreachable)

        bed.fake.restart()
        await center.recheck()
        XCTAssertEqual(center.phase, .free(ended: false))
    }

    /// A restart with a locked Keychain: this iPhone failed, the relay was not asked.
    func testALockedKeychainAtLaunchIsNotUnreachable() async throws {
        let bed = AccountBed()
        _ = try await bed.register()
        bed.identityLocked = true
        let center = bed.makeCenter()
        center.start()
        XCTAssertEqual(center.phase, .unknown)
        XCTAssertEqual(center.readNoAnswer, .failed)
    }
}
