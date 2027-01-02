import Foundation
import WatchtowerKit
@testable import WatchtowerSync
@testable import WatchtowerMobile

/// `orchestrator_feed` records for the merge cards' tests and shots (acme-web, feature/billing).
enum WatchmanFeedFixture {
    static let workbenchID: Int64 = 7
    /// 2026-12-12 14:02 UTC: "today" in the fixtures.
    static let now = Date(timeIntervalSince1970: 1_797_084_120)

    static func record(_ entries: [String], workbenchID: Int64 = workbenchID) -> OrchestratorRecord? {
        let head = #"{"workbench_id":\#(workbenchID),"more":false,"#
        return OrchestratorRecord.decode(Data((head + #""entries":["# + entries.joined(separator: ",") + "]}").utf8))
    }

    /// A Watchman group: on Sessions it draws nothing.
    static func group(_ id: Int64, at: String, session: Int64) -> String {
        #"""
        {"id":"w\#(id)","at":"\#(at)","kind":"watchman","sort_key":"\#(at)",
        "watchman":{"session_id":\#(session),"target_id":3,"session_title":"feature/search","day":"\#(at.prefix(10))",
        "items":[{"id":\#(id),"source":"item","kind":"ask","state":"done","outcome":"answered"}]}}
        """#
    }

    static func merge(
        _ item: Int64,
        at: String,
        pr: Int,
        base: String = "main",
        branch: String = "feature/billing",
        title: String = "Billing",
        hasCI: Bool = true,
        notLanded: String = "",
        ask: String = "",
        prURL: String? = nil,
        settleHeld: Bool = false,
        reason: String? = nil
    ) -> String {
        let extra = (prURL.map { #","pr_url":"\#($0)""# } ?? "") + (settleHeld ? #","settle_held":true"# : "")
            + (reason.map { #","reason":"\#($0)""# } ?? "")
        return #"""
        {"id":"g\#(item)","at":"\#(at)","kind":"merge","sort_key":"\#(at)",
        "merge":{"item_id":\#(item),"session_id":57,"target_id":3,"since":"\#(at)",
        "card":{"pr":\#(pr),"base":"\#(base)","branch":"\#(branch)","title":"\#(title)","has_ci":\#(hasCI),
        "not_landed_at":"\#(notLanded)"\#(extra)},"ask":"\#(ask)"}}
        """#
    }
}

/// The client's outbox, in memory: what was enqueued, what was dismissed, and a switch that makes a write fail.
@MainActor
final class FakeWatchmanOutbox {
    var enqueued: [(id: String, kind: ActionKind, params: [String: JSONValue])] = []
    var dismissed: [String] = []
    var failWrites = false

    struct WriteFailed: Error {}

    var link: WatchmanChatClient.Link {
        WatchmanChatClient.Link(
            enqueue: { [weak self] id, kind, params in
                guard let self else { return }
                if failWrites { throw WriteFailed() }
                enqueued.append((id, kind, params))
            },
            dismiss: { [weak self] id in self?.dismissed.append(id) },
            sendError: { _ in "Not saved on this iPhone" })
    }

    /// The enqueued rows as the replica holds them: pending, failed with `reason` and the hub's `message`, or listed
    /// under Not delivered (`undelivered`: the local line, as `markUndelivered` writes it).
    func rows(
        failing ids: [String: (ActionReason?, String?)] = [:], undelivered: [String: String] = [:]
    ) -> [PendingAction] {
        enqueued.enumerated().map { index, entry in
            let failure = ids[entry.id]
            let notDelivered = undelivered[entry.id]
            return PendingAction(
                id: entry.id,
                action: ActionRequestPayload(
                    id: entry.id, kind: entry.kind, entityID: nil, params: entry.params,
                    createdAt: WatchmanFeedFixture.now, deviceID: "phone"),
                entityRecordName: nil, createdAt: WatchmanFeedFixture.now,
                state: failure == nil && notDelivered == nil ? .pending : .failed,
                errorMessage: notDelivered ?? failure?.1, reason: failure?.0, result: nil, echoStatus: nil,
                actionSeq: notDelivered == nil ? nil : UInt64(index + 1), epoch: nil,
                delivery: notDelivered == nil ? nil : .undelivered, undeliveredReason: notDelivered == nil ? nil : .noAnswer)
        }
    }
}
