import SwiftUI
import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The start sheet itself with Watchman chosen (#3675), over the demo tower: what is on it, and what it asks for.
@MainActor
final class WatchmanStartSheetTests: XCTestCase {
    private typealias Seed = DemoSeed.WatchmanStart

    @MainActor private struct Demo {
        let root: AppRoot
        let transport: InMemoryCloudTransport
        let defaults: UserDefaults

        var env: AppEnvironment { root.env }

        func drafts() -> Int {
            ((try? env.store.pendingActions()) ?? []).filter { $0.action.kind == .watchmanStartDraft }.count
        }
    }

    private func demo(permissions: Bool = true, chosen: Bool = true) async throws -> Demo {
        let defaults = try makeDefaults()
        defaults.set(true, forKey: "hub.\(DemoSeed.primary.hubID).device.typingRequested")
        let transport = InMemoryCloudTransport()
        let env = AppEnvironment(backend: .inMemoryDemo, defaults: defaults)
        let session = try HubSession(
            transport: transport, replicaPath: try makeReplicaPath(), backend: .inMemoryDemo, hubID: DemoSeed.primary.hubID,
            defaults: defaults, recordingsDirectory: try makeRecordingsDirectory())
        addTeardownBlock { @MainActor in session.stop() }
        env.add(session)
        env.activate(DemoSeed.primary.hubID)
        let demo = Demo(root: try AppRoot.demo(env, defaults: defaults), transport: transport, defaults: defaults)
        try await poll({ env.activeSession.isBootstrapped && env.workbenchReplica.snapshot.heartbeat != nil }, "the demo hydrated")
        try await publish(demo, permissions: permissions, chosen: chosen)
        return demo
    }

    private func publish(_ demo: Demo, permissions: Bool, chosen: Bool = true) async throws {
        let now = Date()
        let sealing = DemoSeed.hubTransport(inner: demo.transport, seq: DemoSeed.hubSeq(defaults: demo.defaults, now: now))
        try await sealing.save(try Seed.records(now: now, permissions: permissions, chosen: chosen))
        _ = await demo.env.refresh(.pull)
        try await poll({
            let snapshot = demo.env.workbenchReplica.snapshot
            return snapshot.heartbeat?.accounts.isEmpty == true
                && snapshot.grant(for: DemoSeed.device.deviceID)?.permissionsAllowed == permissions
        }, "the tower's state landed")
    }

    private func host(_ demo: Demo, target id: Int64, open: @escaping (Int64) -> Void = { _ in }) throws -> HostedStack {
        let target = try XCTUnwrap(demo.env.workbenchReplica.snapshot.targets.first { $0.id == id })
        HostedStack.setAccessibilityAutomation(true)
        addTeardownBlock { @MainActor in HostedStack.setAccessibilityAutomation(false) }
        return HostedStack(
            StartSessionSheet(workbenchID: DemoSeed.acmeID, target: target, fixed: true, runner: .watchman, onOpenSession: open),
            env: demo.env, linking: demo.root.linking)
    }

    /// Spec §3.2: a target with a session keeps Open it beside Start with Watchman.
    func testOpenItStaysWithWatchmanChosen() async throws {
        let demo = try await demo()
        var opened: Int64?
        let host = try host(demo, target: 430) { opened = $0 }
        defer { host.close() }
        try await host.settle {
            let labels = WorkbenchHostedDemo.labels()
            return labels.contains("Open it") && labels.contains(WatchmanPhoneText.startWithWatchman)
        }
        XCTAssertTrue(WorkbenchHostedDemo.activate("Open it"))
        try await host.settle { opened != nil }
    }

    /// Blocked: the sheet opened for Watchman asks the tower for nothing. The grant comes: the draft is asked for then.
    func testABlockedSheetAsksForItsDraftOnceTheBlockLifts() async throws {
        let demo = try await demo(permissions: false)
        let block = try XCTUnwrap(WatchmanStartBlock.of(
            targetID: Seed.targetID, snapshot: demo.env.workbenchReplica.snapshot,
            grant: demo.env.workbenchReplica.snapshot.grant(for: DemoSeed.device.deviceID), startsTurnedOn: true))
        let host = try host(demo, target: Seed.targetID)
        defer { host.close() }
        try await host.settle { WorkbenchHostedDemo.labels().contains(block.text) }
        XCTAssertEqual(demo.drafts(), 0)
        try await publish(demo, permissions: true)
        try await host.settle { WorkbenchHostedDemo.labels().contains(WatchmanPhoneText.startWithWatchman) }
        try await poll({ demo.drafts() == 1 }, "the draft asked for")
    }

    /// Mockup I: under Who approves, what the choice means.
    func testTheReviewRowsSayWhereTheOwnersWait() async throws {
        let demo = try await demo(chosen: false)
        let host = try host(demo, target: Seed.targetID)
        defer { host.close() }
        try await host.settle {
            WorkbenchHostedDemo.labels().contains("Yours wait in your asks. Watchman answers the rest.")
        }
    }
}
