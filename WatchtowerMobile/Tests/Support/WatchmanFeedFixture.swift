import Foundation
import WatchtowerKit
@testable import WatchtowerSync
@testable import WatchtowerMobile

/// `orchestrator_feed` / `orchestrator_chat` records for the segment's tests and shots (acme-web, feature/billing).
enum WatchmanFeedFixture {
    static let workbenchID: Int64 = 7
    /// 2026-12-12 14:02 UTC: "today" in the fixtures.
    static let now = Date(timeIntervalSince1970: 1_797_084_120)

    static var utc: Calendar {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = TimeZone(identifier: "UTC") ?? .current
        return calendar
    }

    static func record(
        _ entries: [String], chat: Bool = false, now: String? = nil, more: Bool = false, turnRunning: Bool = false
    ) -> OrchestratorRecord? {
        var head = #"{"workbench_id":7,"more":\#(more),"#
        if chat {
            let card = now ?? #"{"body":"Two sessions run; #57 waits for review.","built_at":"2026-12-12T14:02:00Z","error":"","paused":false}"#
            head += #""conversation_id":12,"turn_running":\#(turnRunning),"now":\#(card),"#
        }
        return OrchestratorRecord.decode(Data((head + #""entries":["# + entries.joined(separator: ",") + "]}").utf8))
    }

    static func message(_ id: Int64, at: String, text: String, role: String = "user", status: String = "done") -> String {
        #"""
        {"id":"m\#(id)","at":"\#(at)","kind":"message","sort_key":"\#(at)",
        "message":{"message_id":\#(id),"role":"\#(role)","text":"\#(text)","status":"\#(status)","turn_id":"t1"}}
        """#
    }

    /// `text` as a JSON string's content.
    static func escaped(_ text: String) -> String {
        text.replacingOccurrences(of: "\\", with: "\\\\").replacingOccurrences(of: "\"", with: "\\\"")
    }

    static func action(
        _ id: Int64,
        at: String,
        tool: String = "restart_session",
        status: String = "applied",
        result: String = "",
        undo: String? = nil,
        sha: String = "",
        interrupted: String = "",
        args: String = "{}",
        cleared: Bool = false
    ) -> String {
        let undoJSON = undo.map { #","undo":{"kind":"\#(tool)","undone_at":"\#($0)"}"# } ?? ""
        return #"""
        {"id":"a\#(id)","at":"\#(at)","kind":"action","sort_key":"\#(at)",
        "action":{"action_id":\#(id),"tool":"\#(tool)","args_json":"\#(escaped(args))","reason":"","status":"\#(status)",
        "result_json":"\#(escaped(result))","error":"","turn_id":"t1","cleared":\#(cleared),"moved_from":0,
        "args_sha256":"\#(sha)","interrupted":"\#(interrupted)"\#(undoJSON)}}
        """#
    }

    static func group(_ id: Int64, at: String, session: Int64, title: String, items: [String]) -> String {
        #"""
        {"id":"w\#(id)","at":"\#(at)","kind":"watchman","sort_key":"\#(at)",
        "watchman":{"session_id":\#(session),"target_id":3,"session_title":"\#(title)","day":"\#(at.prefix(10))",
        "items":[\#(items.joined(separator: ","))]}}
        """#
    }

    static func item(
        _ id: Int64,
        source: String = "item",
        kind: String = "ask",
        outcome: String = "answered",
        state: String = "done",
        unsure: Bool = false,
        feedback: String = "",
        question: String = "",
        decision: String = "",
        park: String = ""
    ) -> String {
        #"""
        {"id":\#(id),"source":"\#(source)","kind":"\#(kind)","state":"\#(state)","outcome":"\#(outcome)",
        "unsure":\#(unsure),"feedback":"\#(feedback)","question":"\#(question)","decision":"\#(decision)","park_reason":"\#(park)"}
        """#
    }

    static func merge(
        _ item: Int64,
        at: String,
        pr: Int,
        base: String = "main",
        branch: String = "feature/billing",
        hasCI: Bool = true,
        notLanded: String = "",
        ask: String = "",
        prURL: String? = nil
    ) -> String {
        let url = prURL.map { #","pr_url":"\#($0)""# } ?? ""
        return #"""
        {"id":"g\#(item)","at":"\#(at)","kind":"merge","sort_key":"\#(at)",
        "merge":{"item_id":\#(item),"session_id":57,"target_id":3,"since":"\#(at)",
        "card":{"pr":\#(pr),"base":"\#(base)","branch":"\#(branch)","title":"Billing","has_ci":\#(hasCI),
        "not_landed_at":"\#(notLanded)"\#(url)},"ask":"\#(ask)"}}
        """#
    }

    static func coach(_ id: Int64, at: String) -> String {
        #"""
        {"id":"c\#(id)","at":"\#(at)","kind":"coach","sort_key":"\#(at)",
        "coach":{"proposal_id":\#(id),"title":"Run the linter before review","why":"Three reviews failed on lint."}}
        """#
    }

    /// The mockup's feed: yesterday folded, today's Now, the two groups, the owner's message and its action.
    static var mockupLog: OrchestratorRecord? {
        record([
            group(1, at: "2026-12-11T16:00:00Z", session: 55, title: "feature/search", items: [item(1)]),
            group(2, at: "2026-12-12T13:40:00Z", session: 57, title: "feature/billing", items: [
                item(10, question: "Keep the old API?", decision: "Yes"), item(11, question: "Retry count", decision: "3"),
                item(12, question: "Name the flag", decision: "billing_v2"), item(13, unsure: true, question: "Drop the v1 tables?")
            ]),
            group(3, at: "2026-12-12T13:50:00Z", session: 56, title: "feature/onboarding", items: [
                item(20, outcome: "parked", unsure: true, park: "main is yours")
            ])
        ])
    }

    static var mockupChat: OrchestratorRecord? {
        record([
            message(1, at: "2026-12-11T17:00:00Z", text: "how is search going?"),
            message(2, at: "2026-12-12T13:58:00Z", text: "restart search index"),
            action(3, at: "2026-12-12T13:58:30Z", result: #"{"line":"Restarted #60","session_id":60}"#)
        ], chat: true)
    }

    @MainActor static func inputs(
        log: OrchestratorRecord? = mockupLog,
        chat: OrchestratorRecord? = mockupChat,
        client: WatchmanChatClient? = nil,
        mac: MacReachability = .online,
        grant: WatchmanSegmentState.Grant = .allowed,
        policyOff: Bool = false,
        towerChatOff: String? = nil,
        host: TowerHost = .mac,
        now: Date = now
    ) -> WatchmanSegmentState.Inputs {
        WatchmanSegmentState.Inputs(
            workbenchID: workbenchID, log: log, chat: chat, grant: grant, policyOff: policyOff, towerChatOff: towerChatOff,
            mac: mac, host: host, hubName: "MacBook", now: now, calendar: utc, messages: client?.messages ?? [], taps: client?.taps ?? [])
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

    /// The enqueued rows as the replica holds them: pending, or failed with `reason` and the hub's `message`.
    func rows(failing ids: [String: (ActionReason?, String?)] = [:]) -> [PendingAction] {
        enqueued.map { entry in
            let failure = ids[entry.id]
            return PendingAction(
                id: entry.id,
                action: ActionRequestPayload(
                    id: entry.id, kind: entry.kind, entityID: nil, params: entry.params,
                    createdAt: WatchmanFeedFixture.now, deviceID: "phone"),
                entityRecordName: nil, createdAt: WatchmanFeedFixture.now, state: failure == nil ? .pending : .failed,
                errorMessage: failure?.1, reason: failure?.0, result: nil, echoStatus: nil, actionSeq: nil, epoch: nil,
                delivery: nil, undeliveredReason: nil)
        }
    }
}
