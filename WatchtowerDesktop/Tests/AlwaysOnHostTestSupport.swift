import Foundation
@testable import WatchtowerDesktop

/// `aoh … --json --stream` children the Always-on host tests drive by hand:
/// each start records its arguments and hands back a session the test feeds.
@MainActor
final class FakeAOHStreamer: AOHStreaming {
    private(set) var sessions: [FakePairStreamer.Session] = []
    private(set) var started: [[String]] = []
    var startError: (any Error)?
    /// While set, a start waits for `releaseStarts()` (the child is not up yet).
    var holdsStarts = false
    private var held: [CheckedContinuation<Void, Never>] = []

    func releaseStarts() {
        holdsStarts = false
        let waiting = held
        held = []
        waiting.forEach { $0.resume() }
    }

    func start(_ args: [String]) async throws -> HubPairSession {
        started.append(args)
        if holdsStarts { await withCheckedContinuation { held.append($0) } }
        if let startError { throw startError }
        let next = FakePairStreamer.Session()
        sessions.append(next)
        return next.session
    }

    var last: FakePairStreamer.Session { sessions[sessions.count - 1] }
}

/// `aoh status --json` and `aoh accounts --json` bodies.
enum AOHFixture {
    static let now = Date(timeIntervalSince1970: 1_800_000_000)

    static func time(_ offset: TimeInterval) -> String {
        ISO8601DateFormatter().string(from: now.addingTimeInterval(offset))
    }

    static func block(
        holder: String = "primary",
        handback: Bool = false,
        reasons: [String] = [],
        version: String = "1.42.0",
        peerVersion: String = "1.42.0",
        stalled: [String] = [],
        lastSeen: TimeInterval = -30,
        llmRoute: String = "key",
        backgroundAI: String = "allowed",
        unlinking: Bool = false
    ) -> String {
        let reasonList = reasons.map { "\"\($0)\"" }.joined(separator: ",")
        let stalledList = stalled.map { "\"\($0)\"" }.joined(separator: ",")
        return """
        {"workspace_link_id":"wl-1","role":"primary",\
        "lease":{"state":"held","holder":"\(holder)","epoch":3,"handback_requested":\(handback)},\
        "reasons":[\(reasonList)],"relay_unavailable_since":"\(time(-600))",\
        "version":"\(version)","peer_version":"\(peerVersion)","stalled_accounts":[\(stalledList)],\
        "peer_name":"Pi at home","peer_kind":"pi","linked_at":"\(time(-86400 * 3))",\
        "peer_last_seen":"\(time(lastSeen))","llm_route":"\(llmRoute)","background_ai":"\(backgroundAI)",\
        "unlinking":\(unlinking),"as_of":"\(time(-20))"}
        """
    }

    static func status(linked: Bool = true, block: String? = nil, unlinking: String? = nil, removed: String = "[]") -> String {
        let blockText = linked ? (block ?? Self.block()) : "null"
        let unlinkingText = unlinking.map { #","unlinking":{"step":"\#($0)","requested_at":"\#(time(-60))","gone_for_good":false}"# } ?? ""
        return #"{"linked":\#(linked),"role":"\#(linked ? "primary" : "")","status":\#(blockText)\#(unlinkingText),"removed":\#(removed)}"#
    }

    static let removedOne = #"[{"workspace_link_id":"wl-1","role":"primary","name":"Pi at home","#
        + #""removed_at":"2027-01-15T08:00:00Z","zone_delete_at":"2027-02-14T08:00:00Z","gone_for_good":false}]"#

    static func accounts(asOf: TimeInterval = -20, google: String = "none", connection: String = "none") -> String {
        """
        {"found":true,\
        "accounts":[{"source":"slack","id":1,"display":"acme","host_state":"signed_in"},\
        {"source":"google","id":2,"display":"owner@example.com","host_state":"\(google)"},\
        {"source":"jira","id":3,"display":"acme","host_state":"none"}],\
        "connections":[{"id":7,"name":"Notion","host_state":"\(connection)"}],\
        "host_only_accounts":[],"host_only_connections":[{"name":"Linear","url":"https://mcp.example.com","state":"signed_in"}],\
        "as_of":"\(time(asOf))","relay_now":"\(time(0))"}
        """
    }

    static let hubOn = #"{"state":"running","transport":"relay"}"#
}

/// Counts calls across tasks (`ScriptedHubCLI.onRun` runs off the main actor).
actor AOHCallCounter {
    private var count = 0

    func next() -> Int {
        count += 1
        return count
    }
}
