import Foundation
import GRDB
import WatchtowerE2ETesting
import WatchtowerHostedRelay
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The first sync end to end on the phone (#3549): the live app root links a Mac over the fake relay, the hosted link
/// screen shows the load, and the Mac's client writes in the hub's order (the grant, the heartbeat, its copy with the
/// count, the records in batches, the copy with `ready`). The network, the safety poll and the 30 s move by hand.
@MainActor
final class FirstLoadE2ETests: XCTestCase {
    /// What the Mac expects to publish, and the two batches it comes in.
    private static let kinds: [SliceKind: Int] = [.workbench: 4, .inboxCard: 3, .calendarEvent: 1]
    /// The same in the hub's own form: its count also has its heartbeat and the phone's grant, in the zone before the rest.
    private static let hubKinds = kinds.merging([.heartbeat: 1, .deviceGrant: 1]) { count, _ in count }
    private static let firstBatch: [SliceKind: Int] = [.workbench: 4]
    private static let secondBatch: [SliceKind: Int] = [.inboxCard: 3, .calendarEvent: 1]

    /// One link of the phone: its code's nonce and the epoch the Mac seals at.
    private struct Link {
        let nonce: String
        let epoch: UInt32
    }

    @MainActor
    private struct Stage {
        let bed: RelayLinkBed
        let poll: TickSleeper
        let slow: ManualTestClock
        let path: FakeNetworkPath
        let gate: DataPageGate

        var root: AppRoot { bed.root }
        var tab: RootTabView.Tab { root.env.navigation.tab }

        func session() throws -> HubSession {
            try XCTUnwrap(root.env.session(TestE2E.hubID.uuidString))
        }

        func load() throws -> FirstLoadProgress {
            try XCTUnwrap(try session().firstLoad, "no first load pending")
        }

        /// The Mac writes these records of the data zone in one batch.
        func publish(_ batch: [SliceKind: Int], _ link: Link) async throws {
            let records = try batch.flatMap { try FirstLoadRecords.slices($0.key, 0..<$0.value, epoch: link.epoch) }
            try await bed.save(in: bed.dataZone, sealed: records)
        }

        /// The Mac writes its heartbeat copy with the count, and `ready` once the zone is full.
        func publishCopy(
            ready: Bool = false, kinds: [SliceKind: Int] = FirstLoadE2ETests.kinds, _ link: Link
        ) async throws {
            let hint = FirstLoadRecords.hint(link: link.nonce, epoch: link.epoch, ready: ready, kinds: kinds)
            let nonce = try XCTUnwrap(WireBytes.fromBase64URL(link.nonce))
            let copy = try await FirstLoadRecords.heartbeatCopy(hint, linkNonce: nonce, sealedAt: link.epoch)
            try await bed.save(in: bed.mailbox, sealed: [copy])
        }

        /// The pull, and what it started.
        func pull() async throws {
            let session = try session()
            _ = await session.refresh(.pull)
            await session.waitForFetches()
        }

        /// The epochs of the load's rows in the replica, one per row.
        func epochs() throws -> [UInt32] {
            try session().store.reader.read { db in
                try UInt32.fetchAll(
                    db, sql: "SELECT epoch FROM slice_records WHERE kind IN (?, ?, ?)",
                    arguments: [SliceKind.workbench.rawValue, SliceKind.inboxCard.rawValue, SliceKind.calendarEvent.rawValue])
            }
        }
    }

    override func setUp() async throws {
        try await super.setUp()
        HostedStack.setAccessibilityAutomation(true)
    }

    override func tearDown() async throws {
        HostedStack.setAccessibilityAutomation(false)
        try await super.tearDown()
    }

    private func makeStage() async throws -> Stage {
        let (poll, slow, path, gate) = (TickSleeper(), ManualTestClock(), FakeNetworkPath(), DataPageGate())
        var seams = RelayLinkBedSeams()
        seams.http = { gate.wrap(path.wrap($0)) }
        seams.sockets = { _ in NoSocketDialer() }
        seams.sleep = FirstLoadRecords.sleep(poll: poll, slow: slow)
        seams.makeNetworkPath = { path }
        let bed = try await makeRelayLinkBed(seams: seams)
        // After the bed's own blocks, so it runs before them: a held page would keep the session from shutting down.
        addTeardownBlock { gate.release() }
        bed.root.promptForNotifications = {}
        return Stage(bed: bed, poll: poll, slow: slow, path: path, gate: gate)
    }

    /// The phone scans a new code; the Mac answers with its keys, its grant and its heartbeat. The link's own fetch ended.
    private func link(_ stage: Stage, epoch: UInt32 = 1, previous: UInt32? = nil) async throws -> Link {
        let bed = stage.bed
        let code = bed.code(macName: "Acme Mac")
        let flow = Task { await stage.root.open(try code.url()) }
        try await pollBounded({ bed.linkClock.waiting > 0 }, "the link does not wait for the Mac")
        let slot = try XCTUnwrap(LinkStore(defaults: bed.defaults).pending?.relaySlot)
        let grant = try bed.grant(epoch: epoch, previous: previous)
        try await bed.save(in: "pair/\(slot)", grant, epoch: epoch)
        bed.linkClock.release()
        do {
            try await pollBounded(
                { stage.root.linking.phase == .linked(macName: "Acme Mac") },
                "not linked by the Mac's grant: \(stage.root.linking.phase)")
        } catch {
            // The flow may wait for the Mac again: it ends with the test.
            flow.cancel()
            bed.linkClock.release()
            throw error
        }
        try await flow.value
        // The link vouched for the Mac: now it may name the phone a reader and write its data.
        try await bed.nameThePhoneAReader()
        try await bed.save(in: bed.dataZone, grant, epoch: epoch)
        try await bed.save(in: bed.dataZone, sealed: [try FirstLoadRecords.heartbeat(epoch: epoch)])
        try await stage.session().waitForFetches()
        XCTAssertNil(try stage.load().total, "no count yet")
        stage.root.env.navigation.tab = .apps
        return Link(nonce: code.nonce, epoch: epoch)
    }

    /// The link screen as the app shows it.
    private func hostScreen(_ stage: Stage) -> HostedStack {
        HostedStack(OnboardingView(), env: stage.root.env, linking: stage.root.linking)
    }

    private func shows(_ host: HostedStack, _ text: String) -> Bool {
        (HostedStack.accessibilityLabels(in: host.window) + HostedStack.accessibilityValues(in: host.window))
            .contains { $0.contains(text) }
    }

    /// The load goes on: the screen stays and the Inbox has not opened.
    private func assertNotOver(_ stage: Stage, line: UInt = #line) {
        XCTAssertEqual(stage.root.linking.phase, .linked(macName: "Acme Mac"), line: line)
        XCTAssertEqual(stage.tab, .apps, line: line)
    }

    /// The screen closed itself onto the Inbox, with every record of `link` in the replica.
    private func assertOver(_ stage: Stage, _ host: HostedStack, _ link: Link, line: UInt = #line) async throws {
        let session = try stage.session()
        try await pollBounded({ session.firstLoad == nil }, "the load did not end", line: line)
        try await host.settle({ stage.root.linking.phase == .idle }, line: line)
        XCTAssertNil(try stage.session().store.firstLoadMark(), line: line)
        XCTAssertEqual(stage.tab, .inbox, line: line)
        XCTAssertEqual(try stage.epochs(), Array(repeating: link.epoch, count: 8), line: line)
    }

    /// Linked, with the count and the first half of the records read.
    private func makeHalfLoaded(_ stage: Stage) async throws -> Link {
        let link = try await link(stage)
        try await stage.publishCopy(link)
        try await stage.publish(Self.firstBatch, link)
        try await stage.pull()
        XCTAssertEqual(try stage.load().received, 4)
        XCTAssertEqual(try stage.load().percent, 50)
        return link
    }

    /// The count shows before any record, a page moves it while the pull runs, and what the Mac writes meanwhile
    /// comes with the same pull. The Inbox waits for `ready`.
    func testFirstPhoneFillDuringThePull() async throws {
        let stage = try await makeStage()
        let link = try await link(stage)
        let session = try stage.session()
        let host = hostScreen(stage)
        defer { host.close() }
        try await stage.publishCopy(kinds: Self.hubKinds, link)
        try await stage.pull()
        XCTAssertEqual(try stage.load().received, 2, "the heartbeat and the grant")
        XCTAssertEqual(try stage.load().total, 10)
        try await host.settle { shows(host, "2 of 10") && shows(host, "20%") }

        try await stage.publish(Self.firstBatch, link)
        stage.bed.fake.limits.changesPageBytes = 1
        stage.gate.holdSecondPage()
        let pull = Task { try await stage.pull() }
        try await pollBounded({ stage.gate.isHolding }, "the pull read no second page")
        try await pollBounded({ session.firstLoad?.received == 3 }, "page one is not in the replica")
        try await host.settle { shows(host, "3 of 10") && shows(host, "30%") }
        assertNotOver(stage)

        try await stage.publish(Self.secondBatch, link)
        stage.gate.release()
        try await pull.value
        XCTAssertEqual(try stage.load().received, 10)
        XCTAssertEqual(try stage.load().percent, 99, "not over before the Mac's ready")
        try await host.settle { shows(host, "99%") }
        assertNotOver(stage)

        try await stage.publishCopy(ready: true, kinds: Self.hubKinds, link)
        try await stage.pull()
        try await assertOver(stage, host, link)
    }

    /// The network goes between two pages of a pull: Stopped with the number it had, then the same number up to the end.
    func testNetworkLossMidFillGoesOn() async throws {
        let stage = try await makeStage()
        let link = try await makeHalfLoaded(stage)
        let session = try stage.session()
        let host = hostScreen(stage)
        defer { host.close() }
        try await stage.publish(Self.secondBatch, link)
        stage.bed.fake.limits.changesPageBytes = 1
        stage.gate.holdSecondPage()
        let pull = Task { try await stage.pull() }
        try await pollBounded({ stage.gate.isHolding }, "the pull read no second page")
        // Asked for is not stored: page one reaches the replica on a task of its own, which the pull does not join.
        try await pollBounded({ session.firstLoad?.received == 5 }, "page one is not in the replica")
        try await host.settle { shows(host, "5 of 8") && shows(host, "62%") }
        stage.path.set(offline: true)
        stage.gate.release()
        try await pull.value
        XCTAssertEqual(try stage.load().phase, .stopped(offline: true))
        XCTAssertEqual(try stage.load().percent, 62, "with the page that came")
        try await host.settle { shows(host, "No internet connection") && shows(host, "Loading stopped at 62%") }
        assertNotOver(stage)

        stage.path.set(offline: false)
        XCTAssertEqual(try stage.load().received, 5)
        XCTAssertEqual(try stage.load().percent, 62, "from the same number")
        XCTAssertTrue(WorkbenchHostedDemo.activate("Try again"))
        try await pollBounded({ session.firstLoad?.received == 8 }, "Try again did not bring the rest")
        await session.waitForFetches()
        try await host.settle { shows(host, "99%") }
        XCTAssertEqual(try stage.load().phase, .loading)
        XCTAssertEqual(try stage.load().received, 8)
        assertNotOver(stage)

        try await stage.publishCopy(ready: true, link)
        try await stage.pull()
        try await assertOver(stage, host, link)
    }

    /// The Mac removes the phone and its keys rotate; the phone links again while the zone still holds every row of the
    /// old epoch. They come back with the first pull and count for nothing: the load starts at 0.
    func testReLinkWithAFullOldReplica() async throws {
        let stage = try await makeStage()
        let first = try await makeHalfLoaded(stage)
        do {
            let host = hostScreen(stage)
            defer { host.close() }
            try await stage.publish(Self.secondBatch, first)
            try await stage.publishCopy(ready: true, first)
            try await stage.pull()
            try await assertOver(stage, host, first)
        }

        let bed = stage.bed
        try await bed.save(in: bed.dataZone, try bed.grant(revoked: true))
        _ = await (try stage.session()).refresh(.pull)
        try await pollBounded(
            { stage.root.linking.links.map(\.state) == [.unlinkedByMac] }, "the phone keeps the link the Mac removed")

        let second = try await link(stage, epoch: 2, previous: 1)
        let host = hostScreen(stage)
        defer { host.close() }
        try await stage.publishCopy(second)
        try await stage.pull()
        XCTAssertEqual(try stage.epochs(), Array(repeating: first.epoch, count: 8), "every old row is there")
        XCTAssertEqual(try stage.load().received, 0, "the old rows do not count")
        XCTAssertEqual(try stage.load().percent, 0)
        try await host.settle { shows(host, "0 of 8") && shows(host, "0%") }
        assertNotOver(stage)

        try await stage.publish(Self.firstBatch, second)
        try await stage.pull()
        XCTAssertEqual(try stage.load().percent, 50)
        try await stage.publish(Self.secondBatch, second)
        try await stage.pull()
        XCTAssertEqual(try stage.load().percent, 99)
        assertNotOver(stage)

        try await stage.publishCopy(ready: true, second)
        try await stage.pull()
        try await assertOver(stage, host, second)
    }

    /// The Mac falls asleep half way: Slow after 30 s, and the safety poll brings the rest once it goes on.
    func testMacSilentMidFill() async throws {
        let stage = try await makeStage()
        let link = try await makeHalfLoaded(stage)
        let session = try stage.session()
        let host = hostScreen(stage)
        defer { host.close() }
        try await pollBounded({ stage.slow.hasSleeper(within: .seconds(30)) }, "the slow count does not run")
        stage.slow.advance(by: .seconds(29))
        XCTAssertTrue(stage.slow.hasSleeper(within: .seconds(1)), "one second left")
        XCTAssertEqual(try stage.load().phase, .loading)
        stage.slow.advance(by: .seconds(1))
        try await pollBounded({ session.firstLoad?.phase == .slow }, "not slow after 30 s")
        try await host.settle { shows(host, "Taking longer than usual. Check that Acme Mac is awake.") }
        XCTAssertEqual(try stage.load().percent, 50)
        assertNotOver(stage)

        try await stage.publish(Self.secondBatch, link)
        try await stage.publishCopy(ready: true, link)
        try await pollBounded({ stage.poll.waitingCount > 0 }, "the safety poll does not wait")
        stage.poll.tick()
        try await assertOver(stage, host, link)
    }
}
