import Foundation
import WatchtowerKit
import WatchtowerSync

extension DemoSeed {
    /// The states of a Watchman start (#3675, mockup `phone-watchman` E–R), for the screenshot tour only: the app's demo
    /// tower does not start Watchman sessions, so the base seed stays without the capability.
    enum WatchmanStart {
        /// The demo task the starts are for, and the demo session the tower "started" for it.
        static let targetID: Int64 = 432
        static let sessionID: Int64 = 10

        static let params = WatchmanStartParams(
            workbenchID: acmeID, brief: "Start with the menu wording", goal: "Closed targets leave the board in one tap",
            criteria: ["Archive Now works on every lane", "Undo brings them back", "The guide page is updated", "Tests pass"],
            revision: 0, autoMerge: nil, reviews: nil)

        /// How far the tower got.
        enum Stage {
            case sent
            case handing
            /// The hand-over was refused; `code`: what the tower says about it.
            case refused(code: String?)
            /// The tower restarted, with or without the session's id.
            case restarted(session: Bool)
        }

        /// What the tower publishes for the form: its heartbeat, the phone's grant, the workbench's settings.
        /// `chosen`: the project says who merges and who approves.
        static func records(
            now: Date, seenAt: Date? = nil, capable: Bool = true, permissions: Bool = true, chosen: Bool = true
        ) throws -> [CloudRecord] {
            let seen = seenAt ?? now
            let heartbeat = HeartbeatPayload(
                updatedAt: seen, appVersion: "demo", hubID: primary.hubID, macName: primary.macName, flavor: primary.flavor,
                lastPublishAt: seen, lastRelayAt: seen, relayBacklog: 0, accounts: [], enabledAt: now.addingTimeInterval(-86_400),
                ownerUser: ownerUser, sharing: .none, hubKind: primary.kind,
                capabilities: HeartbeatCapabilities(chat: "on", inbox: "on", watchmanStart: capable ? "on" : nil))
            let linkedAt = now.addingTimeInterval(-3_600)
            let grant = DeviceGrant(
                deviceID: device.deviceID, hubID: primary.hubID, name: device.name, scope: device.scope, linked: true,
                linkedAt: linkedAt, typingAllowed: true, startSessionsAllowed: true, permissionsAllowed: permissions,
                decidedAt: linkedAt)
            return [
                try CloudRecordFactory.record(for: heartbeat, modifiedAt: now),
                try keyboxRecord(for: grant, modifiedAt: now),
                try record(kind: .orchestratorSetup, id: acmeID, json: setup(chosen: chosen), modifiedAt: now),
                // The started session as the tower publishes it: it runs without Watchman.
                try record(
                    kind: .watchmanSession, id: sessionID,
                    json: ["session_id": sessionID, "target_id": targetID, "armed": false, "umbrella_session_id": 0], modifiedAt: now)
            ]
        }

        private static func setup(chosen: Bool) -> [String: Any] {
            func setting(_ value: String) -> [String: Any] { ["value": value, "source": chosen ? "project" : "default"] }
            return [
                "workbench_id": acmeID, "goal": "",
                "watchman": [
                    "settings": [
                        "auto_merge": setting("umbrella"), "review_design": setting("me"), "review_spec": setting("me"),
                        "review_plan": setting("watchman")
                    ],
                    "armed": false, "pre_fill": "umbrella", "pre_fill_hint": "",
                    "review_pre_fill": ["design": "me", "spec": "me", "plan": "watchman", "hint": ""],
                    "limits": [[String: Any]](), "learning_line": ""
                ] as [String: Any]
            ]
        }

        /// The tower's answer to a goal draft.
        static func draft(reached: Bool) -> [String: JSONValue] {
            [
                "goal": .string(reached ? "" : params.goal),
                "criteria": .array(reached ? [] : params.criteria.map(JSONValue.string)),
                "revision": .integer(reached ? 1 : 0), "stored": .bool(reached), "reached": .bool(reached), "clipped": .bool(false)
            ]
        }

        /// A start of `entity` (nil: a new session with a typed task) brought to `stage` through the session's own outbox.
        static func load(_ stage: Stage, target: Int64? = targetID, outbox: ActionOutbox, store: ReplicaStore) async throws {
            try await outbox.enableOrderedActions()
            let id = try await outbox.enqueue(
                kind: .watchmanStart, entityRecordName: target.map { SliceKind.workbenchTarget.recordName(id: "\($0)") },
                params: try params.wireParams())
            _ = try await outbox.flush()
            guard let row = try store.pendingActions().first(where: { $0.id == id }) else { return }
            let named: [String: JSONValue] = ["session_id": .integer(sessionID)]
            func answer(_ status: ActionStatus, _ result: [String: JSONValue]?, reason: ActionReason? = nil, message: String? = nil) async throws {
                var echo = row.action
                echo.actionSeq = row.actionSeq
                (echo.status, echo.result, echo.reason, echo.errorMessage) = (status, result, reason, message)
                try await outbox.applyEcho(echo)
            }
            switch stage {
            case .sent:
                break
            case .handing:
                try await answer(.held, named)
            case let .refused(code):
                try await answer(.held, named)
                var result = named
                if let code { result["code"] = .string(code) }
                try await answer(.failed, result, reason: .conflict, message: "Someone changed who merges on this project")
            case let .restarted(session):
                try await answer(.failed, session ? named : nil, reason: .outcomeUnknown, message: "The tower restarted")
            }
        }
    }
}
