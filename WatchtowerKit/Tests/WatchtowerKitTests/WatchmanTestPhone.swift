import Foundation
@testable import WatchtowerSync
@testable import WatchtowerKit

/// One workbench's Watchman model with a fake record source and outbox, and a clock the test moves by hand.
@MainActor
final class WatchmanTestPhone {
    struct Sent {
        let id: String
        let params: WatchmanSettingsSetParams
        let at: Date
    }

    nonisolated static let tapped = Date(timeIntervalSince1970: 1_765_000_000)

    let source = FakeWatchmanSetupSource()
    let clock: WatchmanTestClock
    private(set) var sent: [Sent] = []
    private(set) var dismissed: [String] = []
    private(set) var withdrawn: [String] = []
    var error: Error?
    private let workbenchID: Int64
    private(set) lazy var model = WatchmanSettingsModel(
        workbenchID: workbenchID,
        link: .init(
            send: { [weak self] id, params in
                guard let self else { return }
                if let error { throw error }
                sent.append(Sent(id: id, params: params, at: clock.now))
            },
            dismiss: { [weak self] in self?.dismissed.append($0) },
            withdraw: { [weak self] in self?.withdrawn.append($0) },
            sendError: { _ in "Not sent" },
            undelivered: { "Not delivered" }
        ),
        now: { [clock] in clock.now },
        wait: { [clock] in try await clock.wait(until: $0) }
    )

    init(
        workbenchID: Int64 = 7,
        value: String = "all",
        source kind: String = "default",
        goal: String = "",
        preFill: String = "umbrella",
        hint: String = "Skip it.",
        armed: Bool = false,
        reviews: [String?]? = nil,
        checkin: String? = nil,
        sessions: String? = nil,
        publishes: Bool = true,
        now: Date = WatchmanTestPhone.tapped
    ) {
        self.workbenchID = workbenchID
        clock = WatchmanTestClock(now: now)
        model.read(from: source)
        if publishes {
            source.publish(Self.payload(
                value: value, source: kind, goal: goal, preFill: preFill, hint: hint, armed: armed, reviews: reviews,
                checkin: checkin, sessions: sessions))
        }
    }

    /// Moves the clock by `seconds` and lets the model act on the limit it waits for, which must be due by then.
    func passLimit(_ seconds: TimeInterval = 600) async {
        let due = model.timer
        clock.advance(seconds)
        await due?.value
        await model.withdrawing?.value
    }

    /// A save's row in the outbox: the last one's, or the one at `index`.
    func row(
        _ state: PendingAction.State = .pending,
        at index: Int? = nil,
        id: String? = nil,
        createdAt: Date? = nil,
        reason: ActionReason? = nil,
        message: String? = nil,
        delivery: Delivery? = nil
    ) -> PendingAction {
        let save = sent[index ?? sent.count - 1]
        let action = ActionRequestPayload(
            id: id ?? save.id, kind: .watchmanAct, entityID: nil,
            params: (try? save.params.wireParams()) ?? [:], createdAt: createdAt ?? save.at)
        return Self.row(action, state, reason: reason, message: message, delivery: delivery)
    }

    static func row(
        _ action: ActionRequestPayload,
        _ state: PendingAction.State,
        reason: ActionReason? = nil,
        message: String? = nil,
        delivery: Delivery? = nil
    ) -> PendingAction {
        PendingAction(
            id: action.id, action: action, entityRecordName: nil, createdAt: action.createdAt, state: state,
            errorMessage: message, reason: reason, result: nil, echoStatus: nil,
            actionSeq: nil, epoch: nil, delivery: delivery, undeliveredReason: nil)
    }

    static func payload(
        value: String = "all",
        source: String = "default",
        goal: String = "",
        preFill: String = "umbrella",
        hint: String = "Skip it.",
        armed: Bool = false,
        limits: String = "[]",
        reviews: [String?]? = nil,
        reviewPreFill: [String] = ["me", "me", "watchman"],
        reviewHint: String = "As last saved",
        checkin: String? = nil,
        checkinSource: String = "default",
        sessions: String? = nil,
        sessionsSource: String = "default"
    ) -> Data {
        var settings = #""auto_merge":{"value":"\#(value)","source":"\#(source)"}"#
        if let checkin { settings += #","checkin_every":{"value":"\#(checkin)","source":"\#(checkinSource)"}"# }
        if let sessions { settings += #","parallel_sessions":{"value":"\#(sessions)","source":"\#(sessionsSource)"}"# }
        var preFills = ""
        if let reviews {
            for (doc, stored) in zip(["design", "spec", "plan"], reviews) {
                settings += #","review_\#(doc)":{"value":"\#(stored ?? "watchman")","source":"\#(stored == nil ? "default" : "project")"}"#
            }
            preFills = #","review_pre_fill":{"design":"\#(reviewPreFill[0])","spec":"\#(reviewPreFill[1])","#
                + #""plan":"\#(reviewPreFill[2])","hint":"\#(reviewHint)"}"#
        }
        return Data("""
        {"workbench_id":7,"instructions":"","procedure":null,"columns":[],"goal":"\(goal)","watchman":{
        "settings":{\(settings)},"last_saved":null,"armed":\(armed),
        "pre_fill":"\(preFill)","pre_fill_hint":"\(hint)","limits":\(limits),"learning_line":"Not learning on this project yet"\(preFills)}}
        """.utf8)
    }
}

@MainActor
final class FakeWatchmanSetupSource: WatchmanSetupReading {
    private var onChange: (@MainActor (Data?) -> Void)?

    func observeSetup(workbenchID: Int64, onChange: @escaping @MainActor (Data?) -> Void) -> AnyObject {
        self.onChange = onChange
        return NSObject()
    }

    func publish(_ payload: Data?) { onChange?(payload) }
}

/// A clock that stands still until `advance`; a wait ends once the clock is at its moment.
@MainActor
final class WatchmanTestClock {
    private struct Waiter {
        let moment: Date
        let continuation: CheckedContinuation<Void, Error>
    }

    private(set) var now: Date
    private var waiters: [UUID: Waiter] = [:]

    init(now: Date) {
        self.now = now
    }

    func advance(_ seconds: TimeInterval) {
        now += seconds
        for (id, waiter) in waiters where waiter.moment <= now {
            waiters[id] = nil
            waiter.continuation.resume()
        }
    }

    func wait(until moment: Date) async throws {
        let id = UUID()
        try await withTaskCancellationHandler {
            try await withCheckedThrowingContinuation { (continuation: CheckedContinuation<Void, Error>) in
                if Task.isCancelled {
                    continuation.resume(throwing: CancellationError())
                } else if moment <= now {
                    continuation.resume()
                } else {
                    waiters[id] = Waiter(moment: moment, continuation: continuation)
                }
            }
        } onCancel: {
            Task { @MainActor in
                self.waiters.removeValue(forKey: id)?.continuation.resume(throwing: CancellationError())
            }
        }
    }
}
