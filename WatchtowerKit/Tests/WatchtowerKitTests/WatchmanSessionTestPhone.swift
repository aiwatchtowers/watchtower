import Foundation
import XCTest
@testable import WatchtowerSync
@testable import WatchtowerKit

/// One session's Watchman model with a fake outbox, and a clock the test moves by hand.
@MainActor
final class WatchmanSessionTestPhone {
    struct Sent {
        let id: String
        let kind: ActionKind
        let entity: String
        let params: [String: JSONValue]
        let at: Date
    }

    struct NoLink: Error {}

    nonisolated static let sessionID: Int64 = 412
    nonisolated static let targetID: Int64 = 318

    let clock = WatchmanTestClock(now: Date(timeIntervalSince1970: 1_765_000_000))
    private(set) var sent: [Sent] = []
    private(set) var dismissed: [String] = []
    private(set) var withdrawn: [String] = []
    var error: Error?
    private(set) lazy var model = makeModel()

    func makeModel() -> WatchmanSessionViewModel {
        let model = WatchmanSessionViewModel(
            sessionID: Self.sessionID,
            link: .init(
                send: { [weak self] id, kind, entity, params in
                    guard let self else { return }
                    if let error { throw error }
                    sent.append(Sent(id: id, kind: kind, entity: entity, params: params, at: clock.now))
                },
                dismiss: { [weak self] in self?.dismissed.append($0) },
                withdraw: { [weak self] in self?.withdrawn.append($0) },
                sendError: { _ in "Not sent" },
                undelivered: { "Not delivered" }
            ),
            now: { [clock] in clock.now },
            wait: { [clock] in try await clock.wait(until: $0) }
        )
        model.receive(agent: .claudeCode)
        return model
    }

    nonisolated static func record(
        targetID: Int64 = targetID,
        armed: Bool = false,
        armedTargetID: Int64 = 0,
        armedSessionID: Int64 = 0,
        umbrellaSessionID: Int64 = 0,
        instruction: String = "",
        revision: Int? = nil,
        goal: String = "Export settings",
        criteria: [String] = ["Tests pass"],
        reachedAt: Date? = nil,
        merging: WatchmanSession.Merging = .stored(.umbrella),
        reviews: WatchmanReviews? = nil,
        reviewsUnreadable: Bool = false,
        progress: WatchmanProgress? = nil,
        goalTargetID: Int64? = nil
    ) -> WatchmanSession {
        WatchmanSession(
            sessionID: sessionID, targetID: targetID, armed: armed, since: armed ? Date(timeIntervalSince1970: 1_764_990_000) : nil,
            armedTargetID: armedTargetID, armedSessionID: armedSessionID, umbrellaSessionID: umbrellaSessionID, instruction: instruction,
            goal: revision.map { revision in
                .init(
                    targetID: goalTargetID ?? targetID, text: goal, revision: revision, reachedAt: reachedAt,
                    criteria: criteria.enumerated().map { .init(id: Int64($0.offset + 1), text: $0.element, verdict: .open) })
            },
            merging: merging, reviews: reviews, reviewsUnreadable: reviewsUnreadable, progress: progress)
    }

    /// Who approves: a nil one is unset (the default `watchman` in force), shown with its pre-fill.
    nonisolated static func reviews(
        _ stored: [WatchmanReviewer?],
        preFill: [WatchmanReviewer] = [.me, .me, .watchman],
        hint: String = "As last saved"
    ) -> WatchmanReviews {
        func review(_ index: Int) -> WatchmanReview {
            WatchmanReview(value: stored[index] ?? .watchman, isProjectValue: stored[index] != nil, preFill: preFill[index])
        }
        return WatchmanReviews(design: review(0), spec: review(1), plan: review(2), hint: stored.contains(nil) ? hint : "")
    }

    /// Opens the hand-over sheet on a record without a goal, with the draft failed and both fields typed.
    func openFilled(_ record: WatchmanSession = record()) async throws -> WatchmanGoalForm {
        model.receive(record: record)
        model.openHandOver(targetText: "Export")
        await model.sending?.value
        let form = try XCTUnwrap(model.form)
        form.goal = "Typed goal"
        form.criteria = [.init(text: "Typed criterion")]
        return form
    }

    func submit() async {
        model.submit()
        await model.sending?.value
    }

    var last: Sent { sent[sent.count - 1] }

    func action(_ sent: Sent? = nil, result: [String: JSONValue]? = nil) -> ActionRequestPayload {
        let sent = sent ?? last
        var action = ActionRequestPayload(
            id: sent.id, kind: sent.kind, entityID: String(sent.entity.split(separator: "-").last ?? ""),
            params: sent.params, createdAt: sent.at)
        action.result = result
        return action
    }

    func row(
        _ sent: Sent? = nil,
        _ state: PendingAction.State = .pending,
        reason: ActionReason? = nil,
        message: String? = nil,
        code: String? = nil,
        delivery: Delivery? = nil
    ) -> PendingAction {
        let action = action(sent)
        return PendingAction(
            id: action.id, action: action, entityRecordName: (sent ?? last).entity, createdAt: action.createdAt, state: state,
            errorMessage: message, reason: reason, result: code.map { ["code": .string($0)] }, echoStatus: nil,
            actionSeq: nil, epoch: nil, delivery: delivery, undeliveredReason: nil)
    }

    /// Moves the clock and lets the model act on the limit it waits for, which must be due by then.
    func pass(_ seconds: TimeInterval) async {
        let due = model.timer
        clock.advance(seconds)
        await due?.value
        await model.withdrawing?.value
    }
}
