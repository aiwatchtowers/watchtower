import SwiftUI
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

// MARK: - The freshness line while catching up (#2771)

extension ScreenshotTourTests {
    /// A heartbeat `age` old by its merged stamp, its data `dataAge` old (default: the same, no newer mailbox stamp).
    static func freshnessBeat(now: Date, age: TimeInterval, dataAge: TimeInterval? = nil, stuck: TimeInterval? = nil) -> HeartbeatPayload {
        let data = now.addingTimeInterval(-(dataAge ?? age))
        return HeartbeatPayload(
            updatedAt: now.addingTimeInterval(-age), appVersion: "1", hubID: "h", macName: "Acme Mac", flavor: .default,
            lastPublishAt: data, lastRelayAt: nil, relayBacklog: 0, accounts: [], enabledAt: now,
            ownerUser: "", sharing: .none, stuckSince: stuck.map { now.addingTimeInterval(-$0) }, dataUpdatedAt: data)
    }

    /// #2771: the Mac fresh through its mailbox stamp, the data 40 min old, a load in progress (a page 30 s ago): the
    /// gray "loading from" line in place of the red one.
    func captureCatchingUp(host: ScreenshotHost) async throws -> [ScreenshotHost.IndexRow] {
        let now = Date()
        let model = try XCTUnwrap(ReplicaFreshness(
            heartbeat: Self.freshnessBeat(now: now, age: 20, dataAge: 2_400), linked: true, relayUnansweredSince: nil,
            loadProgressAt: now.addingTimeInterval(-30), now: now))
        XCTAssertEqual(model.state, .catchingUp)
        try await host.captureThree("06g-freshness-catching-up", ReplicaFreshnessText(model: model).padding(Spacing.large), narrowScroll: nil)
        return [ScreenshotHost.IndexRow(
            number: "06g", view: "ReplicaFreshnessText", source: "Features/Workbench/ReplicaFreshness.swift",
            reached: "leaf view, catching up, light/dark/narrow")]
    }
}
