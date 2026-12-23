import Foundation
import WatchtowerInterface
import WatchtowerKit
@testable import WatchtowerSync
@testable import WatchtowerMobile

/// The towers' press lookup (shared press key spec §3.2) for two hubs of one workspace, as the phone sees it: a
/// press id applied on either host is answered from its record, never applied again. Records are shared at once (the
/// journal's ship is not modelled); a press without a `press_id` is keyed by nothing and applies every time.
@MainActor
final class FakePressLedger {
    /// What one delivery got.
    enum Outcome: Equatable {
        /// Applied here, now.
        case applied
        /// Answered from the press's record: nothing ran.
        case stored
        /// Refused `not_holder`: nothing ran, nothing recorded.
        case notHolder
    }

    private var done: [String: Data] = [:]
    private var applied: [String: Int] = [:]
    /// Every delivery, in order: its press id ("" when it had none) and what it got.
    private(set) var log: [(pressID: String, outcome: Outcome)] = []

    /// The answer to `request` on a host that holds the lease (`holder`) or not.
    func answer(_ request: ActRequest, holder: Bool) -> InboxActSettlement {
        let pressID = request.pressID ?? ""
        if let result = done[pressID], !pressID.isEmpty {
            log.append((pressID, .stored))
            return .applied(result: result)
        }
        guard holder else {
            log.append((pressID, .notHolder))
            return .refused(code: .notHolder, sentence: "Another host holds the workspace.")
        }
        let result = Data(#"{"press":"\#(pressID)"}"#.utf8)
        if !pressID.isEmpty { done[pressID] = result }
        applied[pressID, default: 0] += 1
        log.append((pressID, .applied))
        return .applied(result: result)
    }

    /// Settles `hub`'s action `actionID` (the delivery of `request`) as the host would.
    func settle(_ hub: FakeInboxHub, actionID: String, _ request: ActRequest, holder: Bool) {
        hub.transport.settle(actionID: actionID, answer(request, holder: holder))
    }

    /// Settles a live hub's action the same way (the workspace fixture's sessions).
    func settle(_ transport: HubTransport, actionID: String, _ request: ActRequest, holder: Bool) {
        transport.settle(actionID: actionID, answer(request, holder: holder))
    }

    /// How many times the press ran.
    func applies(_ pressID: String) -> Int {
        applied[pressID] ?? 0
    }
}

extension FakeInboxHub {
    /// A queued press's replica row after its hub refused it `not_holder`, nobody waiting on it (the client gave up,
    /// or a relaunch).
    static func notHolderRow(_ request: ActRequest, id: String, at: Date = Date()) throws -> PendingAction {
        PendingAction(
            id: id,
            action: ActionRequestPayload(
                id: id, kind: .inboxAct, entityID: nil, params: try HubTransport.wireParams(request), createdAt: at, deviceID: "phone"
            ),
            entityRecordName: nil, createdAt: at, state: .failed, errorMessage: "Another host holds the workspace.",
            reason: .notSupported, result: ["code": .string("not_holder")], echoStatus: nil, actionSeq: nil, epoch: nil,
            delivery: nil, undeliveredReason: nil
        )
    }
}
