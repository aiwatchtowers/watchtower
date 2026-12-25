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
    private var done: [String: Data] = [:]
    private var applied: [String: Int] = [:]

    /// The answer to `request` on a host that holds the lease (`holder`) or not.
    func answer(_ request: ActRequest, holder: Bool) -> InboxActSettlement {
        let pressID = request.pressID ?? ""
        if let result = done[pressID], !pressID.isEmpty {
            return .applied(result: result)
        }
        guard holder else {
            return .refused(code: .notHolder, sentence: "Another host holds the workspace.")
        }
        let result = Data(#"{"press":"\#(pressID)"}"#.utf8)
        if !pressID.isEmpty { done[pressID] = result }
        applied[pressID, default: 0] += 1
        return .applied(result: result)
    }

    /// Settles `hub`'s action `actionID` (the delivery of `request`) as the host would.
    func settle(_ hub: FakeInboxHub, actionID: String, _ request: ActRequest, holder: Bool) {
        hub.transport.settle(actionID: actionID, answer(request, holder: holder))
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
