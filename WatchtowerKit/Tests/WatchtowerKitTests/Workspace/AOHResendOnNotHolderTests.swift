import Foundation
import WatchtowerKit
import XCTest

/// A write refused `not_holder` goes again, once, to the hub holding the lease now — never twice, never to the
/// old holder (spec §6.4, plan Task 28). Mid hand-back it waits for the lease instead of failing.
final class AOHResendOnNotHolderTests: XCTestCase {
    private let tap = Date(timeIntervalSince1970: 1_000)

    private func decide(
        _ tried: [String], _ workspace: AOHWorkspace, code: String = "not_holder", after seconds: TimeInterval = 5
    ) -> AOHResendPolicy.Decision {
        AOHResendPolicy.decide(refusalCode: code, triedHubIDs: tried, workspace: workspace, createdAt: tap, now: tap + seconds)
    }

    func testResendsOnceToTheNewHolder() {
        XCTAssertEqual(decide([AOHTest.primary], AOHTest.held(by: AOHTest.aoh)), .resend(toHubID: AOHTest.aoh))
        XCTAssertEqual(decide([AOHTest.aoh], AOHTest.held(by: AOHTest.primary)), .resend(toHubID: AOHTest.primary))
        // The resend is refused too (the lease moved back to the first hub): it settles, it does not go a second
        // time, and never back to the old holder.
        XCTAssertEqual(decide([AOHTest.primary, AOHTest.aoh], AOHTest.held(by: AOHTest.primary)), .settle)
        XCTAssertEqual(decide([AOHTest.primary, AOHTest.aoh], AOHTest.held(by: AOHTest.aoh)), .settle)
    }

    /// A crash after the resend row was written and before the original settled: the original's refusal is
    /// processed again on restart, the outbox already lists both hubs, so nothing is sent twice.
    func testAResendSurvivingACrashIsNotRepeated() {
        XCTAssertEqual(decide([AOHTest.primary, AOHTest.aoh], AOHTest.held(by: AOHTest.aoh)), .settle)
    }

    /// Never to a hub already tried: a lease read older than the refusal still names the hub that refused.
    func testNeverToAHubAlreadyTried() {
        let workspaces = [
            AOHTest.held(by: AOHTest.aoh), AOHTest.held(by: AOHTest.primary), AOHTest.held(by: "other-hub"),
            AOHTest.free(lastWriter: AOHTest.aoh), AOHTest.free(lastWriter: AOHTest.primary),
            AOHTest.free(lastWriter: AOHTest.aoh, releasedForHandback: true),
            AOHTest.workspace(.gone), AOHTest.workspace(.unavailable(removed: [])),
            AOHTest.workspace(.readable(lease: nil, removed: [])),
            AOHTest.unreadable(.unknownEpoch(3)), AOHTest.unreadable(.tampered)
        ]
        for workspace in workspaces {
            for tried in [[AOHTest.primary], [AOHTest.aoh], [AOHTest.primary, AOHTest.aoh], [AOHTest.aoh, AOHTest.primary]] {
                if case let .resend(hub) = decide(tried, workspace) {
                    XCTAssertFalse(tried.contains(hub), "\(workspace.mode) \(tried)")
                    XCTAssertEqual(tried.count, 1, "\(workspace.mode) \(tried)")
                }
            }
        }
        // A stale read naming the refuser: read the lease again, do not settle and do not loop back.
        XCTAssertEqual(decide([AOHTest.aoh], AOHTest.held(by: AOHTest.aoh)), .recheckLease)
    }

    /// Mid hand-back the lease is free (released, not taken yet) or names no hub the workspace knows: the act
    /// stays pending and the lease is read again; the overlay's 600 s expiry bounds the wait.
    func testAFreeLeaseWaitsForTheNextHolder() {
        let freeStates = [
            AOHTest.free(lastWriter: AOHTest.aoh, releasedForHandback: true), // the Pi let go for the Mac
            AOHTest.free(lastWriter: AOHTest.primary, releasedForHandback: true), // the go vector free_last_writer_primary
            AOHTest.free(lastWriter: AOHTest.aoh), AOHTest.free(lastWriter: nil), AOHTest.held(by: "other-hub"),
            AOHTest.unreadable(.unknownEpoch(4))
        ]
        for workspace in freeStates {
            XCTAssertEqual(decide([AOHTest.aoh], workspace), .recheckLease, "\(workspace.mode)")
        }
        // The next read shows the requester holding: the resend goes there.
        XCTAssertEqual(decide([AOHTest.aoh], AOHTest.held(by: AOHTest.primary)), .resend(toHubID: AOHTest.primary))
    }

    /// The wait is bounded here, not in the glue: a lease that never names a new holder (a record no keybox opens,
    /// a stale read of a dead holder) settles at the overlay's expiry.
    func testTheRecheckEndsAtTheOverlayExpiry() {
        for workspace in [AOHTest.free(lastWriter: AOHTest.aoh), AOHTest.unreadable(.tampered), AOHTest.held(by: AOHTest.aoh)] {
            XCTAssertEqual(decide([AOHTest.aoh], workspace, after: 599), .recheckLease, "\(workspace.mode)")
            XCTAssertEqual(decide([AOHTest.aoh], workspace, after: 600), .settle, "\(workspace.mode)")
        }
        // A holder found late still gets the act, as long as it is before the expiry.
        XCTAssertEqual(decide([AOHTest.aoh], AOHTest.held(by: AOHTest.primary), after: 599), .resend(toHubID: AOHTest.primary))
        // After it the act has failed visibly: it is never resent behind the owner's back.
        XCTAssertEqual(decide([AOHTest.aoh], AOHTest.held(by: AOHTest.primary), after: 600), .settle)
    }

    /// A failed zone read is no evidence there is no workspace — the refusal proves a lease exists — so the act
    /// waits for the next read instead of failing.
    func testAnUnavailableZoneRechecks() {
        XCTAssertEqual(decide([AOHTest.primary], AOHTest.workspace(.unavailable(removed: []))), .recheckLease)
        XCTAssertEqual(decide([AOHTest.primary], AOHTest.workspace(.gone)), .settle)
        XCTAssertEqual(decide([AOHTest.primary], AOHTest.workspace(.readable(lease: nil, removed: []))), .settle)
    }

    /// Waiting for a keybox: the last lease opened may be stale, so the one resend waits for the key instead of
    /// going to a hub that may have lost the lease.
    func testAKeyWaitRechecksInsteadOfResending() {
        let known = AOHLeaseRecord(holder: AOHTest.aoh, epoch: 3, lastWriter: AOHTest.aoh)
        let waiting = AOHTest.unreadable(.unknownEpoch(4), lastKnown: known)
        XCTAssertEqual(decide([AOHTest.primary], waiting), .recheckLease)
        XCTAssertEqual(decide([AOHTest.primary], waiting, after: 600), .settle)
    }

    func testOtherRefusalsSettle() {
        for code in ["not_found", "changed", "args_changed", "reply_waiting", "not_permitted", "unsupported", ""] {
            XCTAssertEqual(decide([AOHTest.primary], AOHTest.held(by: AOHTest.aoh), code: code), .settle, code)
        }
        // No hub tried is not a refusal the glue can have.
        XCTAssertEqual(decide([], AOHTest.held(by: AOHTest.aoh)), .settle)
    }

    /// The code is the tower's (Go `api.CodeNotHolder`; the generated `RefusalCode.notHolder`).
    func testTheCodeIsTheTowers() throws {
        let envelope = try String(
            contentsOf: AOHTest.repoRoot.appendingPathComponent("internal/tower/api/envelope.go"), encoding: .utf8
        )
        let pattern = #"CodeNotHolder\s+RefusalCode\s*=\s*"([a-z_]+)""#
        let regex = try NSRegularExpression(pattern: pattern)
        let match = try XCTUnwrap(regex.firstMatch(in: envelope, range: NSRange(envelope.startIndex..., in: envelope)))
        let value = try XCTUnwrap(Range(match.range(at: 1), in: envelope))
        XCTAssertEqual(String(envelope[value]), AOHResendPolicy.notHolderCode)
    }
}
