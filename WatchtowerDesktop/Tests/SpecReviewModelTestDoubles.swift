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

    func deliverSpecReviewQuestion(
        _ line: String,
        questionID: Int64,
        sessionID: Int64,
        onHeldEvent: @escaping (SessionLineDelivery.HeldEvent) -> Void
    ) async -> SessionLineDelivery.Delivery {
        calls += 1
        if calls > 1 { await park.hold() }
        return .held
    }

    func forgetSpecReviewQuestion(questionID: Int64) {}
}

/// The session's line delivery, every try parked until `open()`;
/// `waiting` (the tries parked now) is observable.
@MainActor
@Observable
final class GatedDelivery: SpecReviewQuestionDelivering {
    private(set) var waiting = 0
    @ObservationIgnored private var parked: [CheckedContinuation<Void, Never>] = []

    func deliverSpecReviewQuestion(
        _ line: String,
        questionID: Int64,
        sessionID: Int64,
        onHeldEvent: @escaping (SessionLineDelivery.HeldEvent) -> Void
    ) async -> SessionLineDelivery.Delivery {
        await withCheckedContinuation { continuation in
            parked.append(continuation)
            waiting += 1
        }
        return .held
    }

    func forgetSpecReviewQuestion(questionID: Int64) {}

    func open() {
        waiting = 0
        let released = parked
        parked = []
        released.forEach { $0.resume() }
    }
}

/// A flag on Observation: a test waits for a task's end, or for something
/// else, with `untilObserved`.
@MainActor
@Observable
final class TaskDone {
    var isSet = false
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
