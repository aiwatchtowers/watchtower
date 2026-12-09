import Foundation
import Observation
@testable import WatchtowerDesktop
import WatchtowerCore

// Test doubles for SpecReviewModelTests, kept apart so that file stays
// under the length limit.

/// The session's line delivery: holds the question's first line (it goes
/// again on the next pass), then parks the next try in `park`.
@MainActor
final class ParkedDelivery: SpecReviewQuestionDelivering {
    let park = FetchPark()
    private(set) var calls = 0

    func deliverSpecReviewQuestion(_ line: String, questionID: Int64, sessionID: Int64) async -> SessionLineDelivery.Delivery {
        calls += 1
        if calls > 1 { await park.hold() }
        return .held
    }

    func forgetSpecReviewQuestion(questionID: Int64) {}
}

/// Files every question at once and keeps the ask each was filed against,
/// on Observation.
@MainActor
@Observable
final class RecordingFiling: SpecReviewQuestionFiling {
    private(set) var askIDs: [Int64] = []

    func specReviewQuestion(askID: Int64, itemKey: String, question: String) async throws -> Int64 {
        askIDs.append(askID)
        return Int64(askIDs.count)
    }

    func specReviewCloseQuestion(id: Int64, reason: String) async throws {}
}

/// Parks the first CLI call it is handed until `open()`; `parked` is
/// observable, so a test waits for it with `untilObserved`.
@MainActor
@Observable
final class FetchPark {
    private(set) var parked = false
    @ObservationIgnored private var release: CheckedContinuation<Void, Never>?
    @ObservationIgnored private var used = false

    func hold() async {
        guard !used else { return }
        used = true
        await withCheckedContinuation { continuation in
            release = continuation
            parked = true
        }
    }

    func open() {
        release?.resume()
        release = nil
    }
}
