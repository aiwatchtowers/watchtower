import SwiftUI
import WatchtowerKit
@testable import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// "This Mac" on the Usage screen (mac load spec §5): when the phone asks, what the section says when nothing comes, and
/// that a request which does not go out leaves nothing behind.
@MainActor
final class MacLoadWatchTests: XCTestCase {
    private let clock = ManualTestClock()
    private var asked: [MacLoadPeriod] = []
    /// Whether the transport takes a request.
    private var takes = true
    private let screen = UUID()

    override func setUp() {
        super.setUp()
        HostedStack.setAccessibilityAutomation(true)
    }

    override func tearDown() {
        HostedStack.setAccessibilityAutomation(false)
        super.tearDown()
    }

    private func watch(patience: Duration = .seconds(30)) -> MacLoadWatch {
        MacLoadWatch(patience: patience, foreground: true, clock: clock) { [weak self] in
            self?.asked.append($0)
            return self?.takes ?? false
        }
    }

    /// Waits until the watch's timers sleep: the request's while it looks, and the silence's until it is reported. A
    /// timer goes to sleep off the main actor, so time that moves before that would shift its deadline.
    private func parked(_ watch: MacLoadWatch, line: UInt = #line) async throws {
        try await pollBounded({
            self.clock.sleeperCount == (watch.isLooking ? (watch.notAnswering ? 1 : 2) : 0)
        }, "the watch's timers sleep", line: line)
        // A request that should not have gone out would be recorded by now.
        for _ in 0..<50 { await Task.yield() }
    }

    private func advance(_ watch: MacLoadWatch, _ seconds: Int, line: UInt = #line) async throws {
        try await parked(watch, line: line)
        clock.advance(by: .seconds(seconds))
        try await parked(watch, line: line)
    }

    /// Waits for the requests that must have gone out by now.
    private func asks(_ expected: [MacLoadPeriod], _ message: String = "asked", line: UInt = #line) async throws {
        try await pollBounded({ self.asked.count >= expected.count }, message, line: line)
        XCTAssertEqual(asked, expected, message, line: line)
    }

    private func numbers(at seconds: TimeInterval) -> MacLoadSnapshot {
        DemoSeed.macLoadSnapshot(now: Date(timeIntervalSince1970: 1_798_365_600 + seconds))
    }

    // MARK: - Requests

    func testAsksAtOnceAndEveryMinuteWhileOnScreen() async throws {
        let watch = watch()
        try await parked(watch)
        XCTAssertEqual(asked, [], "nobody looks")
        watch.appear(screen)
        try await asks([.day])
        for minute in 1...3 {
            try await advance(watch, 59)
            XCTAssertEqual(asked.count, minute)
            try await advance(watch, 1)
            try await asks(Array(repeating: .day, count: minute + 1))
        }
        watch.disappear(screen)
        try await advance(watch, 300)
        XCTAssertEqual(asked.count, 4, "left")
    }

    func testAsksNothingInTheBackgroundAndAtOnceOnTheReturn() async throws {
        let watch = watch()
        watch.appear(screen)
        try await asks([.day])
        watch.setForeground(false)
        try await advance(watch, 300)
        XCTAssertEqual(asked.count, 1)
        watch.setForeground(true)
        try await asks([.day, .day])

        watch.setForeground(false)
        watch.disappear(screen)
        watch.appear(screen)
        try await parked(watch)
        XCTAssertEqual(asked.count, 2, "on screen, but the app is not in front")
    }

    func testAnotherPeriodIsAskedAtOnce() async throws {
        let watch = watch()
        watch.period = .week
        try await parked(watch)
        XCTAssertEqual(asked, [])
        watch.appear(screen)
        try await advance(watch, 20)
        watch.period = .year
        try await asks([.week, .year])
        try await advance(watch, 59)
        XCTAssertEqual(asked.count, 2)
        try await advance(watch, 1)
        try await asks([.week, .year, .year])
    }

    /// SwiftUI may show the next screen before it takes the last one away.
    func testOneOfTwoScreensLeavingKeepsAsking() async throws {
        let watch = watch()
        watch.appear(screen)
        watch.appear(UUID())
        try await asks([.day])
        watch.disappear(screen)
        try await advance(watch, 60)
        try await asks([.day, .day])
    }

    /// A send that hangs is not joined by more of the same.
    func testAHungRequestIsNotRepeated() async throws {
        var held: [CheckedContinuation<Void, Never>] = []
        var ended = 0
        let watch = MacLoadWatch(patience: .seconds(30), foreground: true, clock: clock) { [weak self] period in
            self?.asked.append(period)
            await withCheckedContinuation { held.append($0) }
            ended += 1
            return true
        }
        watch.appear(screen)
        try await asks([.day])
        try await advance(watch, 60)
        XCTAssertEqual(asked, [.day])
        held.forEach { $0.resume() }
        held = []
        try await pollBounded({ ended == 1 }, "the first request ended")
        try await advance(watch, 60)
        try await asks([.day, .day])
        held.forEach { $0.resume() }
    }

    /// The network is not up yet as the app comes to the front: asked again 5 s later, not a minute, so the sentence does
    /// not blame a healthy Mac.
    func testARequestThatWasNotTakenIsAskedAgainSoon() async throws {
        takes = false
        let watch = watch()
        watch.appear(screen)
        try await asks([.day])
        try await advance(watch, 4)
        XCTAssertEqual(asked.count, 1)
        takes = true
        try await advance(watch, 1)
        try await asks([.day, .day])
        watch.receive(numbers(at: 0)) // the Mac answers
        try await advance(watch, 25)
        XCTAssertFalse(watch.notAnswering, "30 s from the first request")
        try await advance(watch, 34)
        XCTAssertEqual(asked.count, 2)
        try await advance(watch, 1)
        try await asks([.day, .day, .day], "a minute after the one that was taken")
    }

    /// Nobody looks any more: nothing is asked until somebody does.
    func testARequestThatWasNotTakenIsNotAskedAgainForNobody() async throws {
        takes = false
        let watch = watch()
        watch.appear(screen)
        try await asks([.day])
        watch.disappear(screen)
        try await advance(watch, 300)
        XCTAssertEqual(asked.count, 1)
    }

    /// The day's request fails after the week was picked and asked for: the week is not asked again for it.
    func testALateRefusalForAnotherPeriodChangesNothing() async throws {
        var held: CheckedContinuation<Void, Never>?
        var refused = false
        let watch = MacLoadWatch(patience: .seconds(30), foreground: true, clock: clock) { [weak self] period in
            self?.asked.append(period)
            guard period == .day else { return true }
            await withCheckedContinuation { held = $0 }
            refused = true
            return false
        }
        watch.appear(screen)
        try await asks([.day])
        watch.period = .week
        try await asks([.day, .week])
        held?.resume()
        try await pollBounded({ refused }, "the day's refusal")
        try await advance(watch, 59)
        XCTAssertEqual(asked, [.day, .week])
        try await advance(watch, 1)
        try await asks([.day, .week, .week])
    }

    /// Scrolled to the spend and back: the same look goes on, with its minute and its silence.
    func testAShortAbsenceIsTheSameLook() async throws {
        let watch = watch()
        watch.appear(screen)
        try await advance(watch, 20)
        watch.disappear(screen)
        try await advance(watch, 4)
        watch.appear(screen)
        try await parked(watch)
        XCTAssertEqual(asked.count, 1, "asked 24 s ago")
        try await advance(watch, 5)
        XCTAssertFalse(watch.notAnswering)
        try await advance(watch, 1)
        XCTAssertTrue(watch.notAnswering, "30 s from the first request")

        watch.disappear(screen)
        try await advance(watch, 4)
        watch.appear(screen)
        XCTAssertTrue(watch.notAnswering, "still silent, at once")
        try await advance(watch, 25)
        XCTAssertEqual(asked.count, 1)
        try await advance(watch, 1)
        try await asks([.day, .day], "60 s after the first")
    }

    /// The minute came while the section was away: nothing then, one request on the return.
    func testARequestDueInAShortAbsenceGoesOutOnTheReturn() async throws {
        let watch = watch()
        watch.appear(screen)
        try await advance(watch, 58)
        watch.disappear(screen)
        try await advance(watch, 4)
        XCTAssertEqual(asked.count, 1)
        watch.appear(screen)
        try await asks([.day, .day])
    }

    func testALongerAbsenceIsANewLook() async throws {
        let watch = watch()
        watch.appear(screen)
        try await advance(watch, 30)
        watch.disappear(screen)
        try await advance(watch, 10)
        watch.appear(screen)
        try await asks([.day, .day])
        XCTAssertFalse(watch.notAnswering)
    }

    // MARK: - Not answering

    func testNotAnsweringOnlyAfterTheRoutesPatience() async throws {
        XCTAssertEqual(MacLoadWatch.patience(route: .hostedRelay(macDeviceID: "mac")), .seconds(30))
        XCTAssertEqual(MacLoadWatch.patience(route: .cloudKit(.private)), .seconds(90))
        for seconds in [30, 90] {
            let watch = watch(patience: .seconds(seconds))
            watch.receive(numbers(at: 0)) // what the phone kept
            watch.appear(screen)
            try await advance(watch, seconds - 1)
            XCTAssertFalse(watch.notAnswering)
            try await advance(watch, 1)
            XCTAssertTrue(watch.notAnswering)
            watch.disappear(screen)
        }
    }

    func testAnAnswerClearsItAndTheSilenceCountsAgainFromIt() async throws {
        let watch = watch()
        watch.receive(numbers(at: 0))
        watch.appear(screen)
        try await advance(watch, 20)
        watch.receive(numbers(at: 860))
        try await advance(watch, 29)
        XCTAssertFalse(watch.notAnswering, "29 s after the answer")
        try await advance(watch, 1)
        XCTAssertTrue(watch.notAnswering)
        // A number rebuilt after a restart of the daemon may carry an earlier time: still an answer.
        watch.receive(numbers(at: 840))
        XCTAssertFalse(watch.notAnswering)
    }

    func testThePeriodDoesNotStartTheSilenceAnew() async throws {
        let watch = watch()
        watch.appear(screen)
        try await advance(watch, 20)
        watch.period = .hour
        try await advance(watch, 10)
        XCTAssertTrue(watch.notAnswering, "30 s from the first request of this look")
    }

    func testEachLookStartsPatientAgain() async throws {
        let watch = watch()
        watch.appear(screen)
        try await advance(watch, 30)
        XCTAssertTrue(watch.notAnswering)
        watch.disappear(screen)
        XCTAssertFalse(watch.notAnswering)
        try await advance(watch, 300)
        XCTAssertFalse(watch.notAnswering, "nobody asks")
        watch.appear(screen)
        try await advance(watch, 29)
        XCTAssertFalse(watch.notAnswering)
    }

    func testRecordsThatGoAreNoAnswer() async throws {
        let watch = watch()
        watch.receive(numbers(at: 0))
        watch.appear(screen)
        try await advance(watch, 30)
        watch.receive(MacLoadSnapshot())
        XCTAssertTrue(watch.notAnswering)
    }

    // MARK: - The session and the screen

    @MainActor
    private struct Demo {
        let root: AppRoot
        let transports: [String: InMemoryCloudTransport]
        let defaults: UserDefaults
        var env: AppEnvironment { root.env }
    }

    /// Both demo Macs over their own transports, the first on screen, hydrated. Only the first measures its load.
    private func demo() async throws -> Demo {
        let defaults = try makeDefaults()
        let env = AppEnvironment(backend: .inMemoryDemo, defaults: defaults)
        var transports: [String: InMemoryCloudTransport] = [:]
        for hub in DemoSeed.hubs {
            let transport = InMemoryCloudTransport()
            transports[hub.hubID] = transport
            let session = try HubSession(
                transport: transport, replicaPath: try makeReplicaPath(), backend: .inMemoryDemo, hubID: hub.hubID,
                defaults: defaults, recordingsDirectory: try makeRecordingsDirectory()
            )
            addTeardownBlock { @MainActor in session.stop() }
            env.add(session)
        }
        env.activate(DemoSeed.primary.hubID)
        let root = try AppRoot.demo(env, defaults: defaults)
        for hub in DemoSeed.hubs {
            let session = try XCTUnwrap(env.session(hub.hubID))
            try await pollBounded({
                session.isBootstrapped && session.workbenchReplica.snapshot.heartbeat != nil
            }, "\(hub.macName) hydrated")
        }
        let watch = env.activeSession.macLoad
        try await pollBounded({ watch.snapshot.now != nil }, "the first Mac's load")
        return Demo(root: root, transports: transports, defaults: defaults)
    }

    private func publish(_ records: [CloudRecord], to hub: DemoSeed.Hub, _ demo: Demo) async throws {
        let transport = try XCTUnwrap(demo.transports[hub.hubID])
        let seq = DemoSeed.hubSeq(defaults: demo.defaults, now: Date(), hubID: hub.hubID)
        try await DemoSeed.hubTransport(inner: transport, seq: seq).save(records)
        _ = await demo.env.session(hub.hubID)?.refresh(.pull)
    }

    /// The load requests in a Mac's mailbox, opened as the phone opens its own records.
    private func requests(_ hub: DemoSeed.Hub, _ demo: Demo) async throws -> [ActionRequestPayload] {
        let transport = try XCTUnwrap(demo.transports[hub.hubID])
        let session = try XCTUnwrap(demo.env.session(hub.hubID))
        let mailbox = try await session.sealing(transport).changes(in: .relay, since: nil).changed
        return try mailbox
            .filter { $0.kind == RelayRecordKind.action.rawValue }
            .map { try RelayCoder.makeDecoder().decode(ActionRequestPayload.self, from: $0.payload) }
            .filter { $0.kind == .macLoadRequest }
    }

    func testTheSessionSendsTheRequestAndQueuesNothing() async throws {
        let demo = try await demo()
        let session = demo.env.activeSession
        let before = try session.store.pendingActions().count
        let taken = await MacLoadWatch.request(.week, through: session.outbox)
        XCTAssertTrue(taken)
        let sent = try await requests(DemoSeed.primary, demo)
        XCTAssertEqual(sent.map(\.params), [["period": .string("week")]])
        XCTAssertEqual(try session.store.pendingActions().count, before)
    }

    /// No connection: the request is gone, not queued and not under Not delivered.
    func testARequestThatDoesNotGoOutIsGone() async throws {
        let demo = try await demo()
        let session = demo.env.activeSession
        try await session.outbox.enableOrderedActions()
        let before = try session.store.pendingActions()
        await demo.transports[DemoSeed.primary.hubID]?.refuseNext(.unreachable, count: 1)
        let taken = await MacLoadWatch.request(.day, through: session.outbox)
        XCTAssertFalse(taken)
        _ = try await session.outbox.flush()
        let sent = try await requests(DemoSeed.primary, demo)
        XCTAssertEqual(sent.count, 0)
        XCTAssertEqual(try session.store.pendingActions().map(\.id), before.map(\.id))
        XCTAssertTrue(OutboxItem.rows(try session.store.pendingActions(), .undelivered).isEmpty)
        XCTAssertTrue(OutboxItem.rows(try session.store.pendingActions(), .queued).isEmpty)
    }

    private func host(_ demo: Demo, clock: UsageScreenClock = UsageScreenClock()) -> HostedStack {
        let host = HostedStack(NavigationStack { UsageScreen(clock: clock) }, env: demo.env, linking: demo.root.linking)
        // A List builds its rows as they come near the screen: tall enough for all of them.
        host.window.frame.size.height = 3_000
        return host
    }

    private func labels(_ host: HostedStack) -> [String] { HostedStack.accessibilityLabels(in: host.window) }

    func testTheSectionShowsTheKeptNumbersWithTheirAgeAndAsks() async throws {
        let demo = try await demo()
        let watch = demo.env.activeSession.macLoad
        let taken = try XCTUnwrap(watch.snapshot.takenAt(.day))
        let host = host(demo, clock: UsageScreenClock { taken.addingTimeInterval(14 * 60) })
        defer { host.close() }
        try await host.settle { self.labels(host).contains("Updated 14 min ago") }
        let shown = labels(host)
        for text in ["CPU, 34%", "Memory, 41/64 GB", "Disk, 212 GB"] {
            XCTAssertTrue(shown.contains(text), "\(text) in \(shown)")
        }
        XCTAssertTrue(watch.isLooking)

        demo.env.setActive(false)
        XCTAssertFalse(watch.isLooking, "the app is not in front")
        demo.env.setActive(true)
        XCTAssertTrue(watch.isLooking)
        host.close()
        try await pollBounded({ !watch.isLooking }, "the screen went")
    }

    /// Charts without live numbers: they are shown, with dashes above and their own age below.
    func testChartsWithoutLiveNumbersAreShown() async throws {
        let demo = try await demo()
        demo.env.activate(DemoSeed.secondary.hubID)
        let taken = Date()
        let charts = try DemoSeed.macLoadRecords(now: taken).filter { $0.recordName != "mac_load-now" }
        XCTAssertEqual(charts.count, 4)
        try await publish(charts + [heartbeat(inbox: "on")], to: DemoSeed.secondary, demo)
        let session = demo.env.activeSession
        try await pollBounded({ session.offersMacLoad && session.macLoad.snapshot.charts.count == 4 }, "the charts")
        let host = host(demo, clock: UsageScreenClock { taken.addingTimeInterval(14 * 60) })
        defer { host.close() }
        try await host.settle { self.labels(host).contains("Updated 14 min ago") }
        let shown = labels(host)
        XCTAssertTrue(shown.contains("CPU, –"), "\(shown)")
        XCTAssertTrue(shown.contains { $0.hasPrefix("Memory, highest used") }, "\(shown)")
        XCTAssertFalse(shown.contains(MacLoadPresentation.waiting))
    }

    func testNoCapabilityNoSectionAndNoRequests() async throws {
        let demo = try await demo()
        demo.env.activate(DemoSeed.secondary.hubID)
        try await publish(DemoSeed.macLoadRecords(now: Date()), to: DemoSeed.secondary, demo)
        let host = host(demo)
        defer { host.close() }
        try await host.settle { self.labels(host).contains("Not on this Mac yet") }
        XCTAssertFalse(labels(host).contains(MacLoadPresentation.title))
        XCTAssertFalse(demo.env.activeSession.macLoad.isLooking)
        let sent = try await requests(DemoSeed.secondary, demo)
        XCTAssertTrue(sent.isEmpty)
    }

    /// The second Mac has no plan limits yet, and then a policy that hides them: the section is there under today's text.
    func testTheSectionIsThereWithoutPlanLimitsAndUnderThePolicy() async throws {
        let demo = try await demo()
        demo.env.activate(DemoSeed.secondary.hubID)
        for (inbox, text) in [("on", "Not on this Mac yet"), (InboxCapability.policyOff, "Off by your organization's policy")] {
            try await publish([heartbeat(inbox: inbox)], to: DemoSeed.secondary, demo)
            try await pollBounded({
                demo.env.workbenchReplica.snapshot.heartbeat?.capabilities?.inbox == inbox
            }, "the heartbeat")
            let host = host(demo)
            defer { host.close() }
            try await host.settle { self.labels(host).contains(text) && self.labels(host).contains(MacLoadPresentation.waiting) }
            XCTAssertTrue(labels(host).contains("CPU, –"), "\(labels(host))")
        }
    }

    /// The switch goes off on the Mac while the section is looked at.
    func testTheSectionGoesWithTheCapability() async throws {
        let demo = try await demo()
        demo.env.activate(DemoSeed.secondary.hubID)
        let session = demo.env.activeSession
        try await publish([heartbeat(inbox: "on")], to: DemoSeed.secondary, demo)
        try await pollBounded({ session.offersMacLoad }, "the switch is on")
        let host = host(demo)
        defer { host.close() }
        try await host.settle { session.macLoad.isLooking }
        XCTAssertTrue(labels(host).contains(MacLoadPresentation.title))

        try await publish([heartbeat(inbox: "on", macLoad: nil)], to: DemoSeed.secondary, demo)
        try await pollBounded({ !session.offersMacLoad }, "the switch is off")
        try await host.settle { !session.macLoad.isLooking && !self.labels(host).contains(MacLoadPresentation.title) }
    }

    /// Another Mac on screen: never the first one's numbers, and it is asked at once.
    func testAnotherMacShowsItsOwnNumbersAndIsAskedAtOnce() async throws {
        let demo = try await demo()
        try await publish([heartbeat(inbox: "on")], to: DemoSeed.secondary, demo)
        let second = try XCTUnwrap(demo.env.session(DemoSeed.secondary.hubID))
        try await pollBounded({ second.offersMacLoad }, "the second Mac measures its load")
        let host = host(demo)
        defer { host.close() }
        try await host.settle { self.labels(host).contains("CPU, 34%") }
        let first = demo.env.activeSession.macLoad

        demo.env.activate(DemoSeed.secondary.hubID)
        try await host.settle { self.labels(host).contains(MacLoadPresentation.waiting) && !first.isLooking }
        XCTAssertFalse(labels(host).contains("CPU, 34%"))
        XCTAssertTrue(second.macLoad.isLooking)
        var sent: [ActionRequestPayload] = []
        for _ in 0..<pollMaxSleeps where sent.isEmpty {
            await pollSleepStep()
            sent = try await requests(DemoSeed.secondary, demo)
        }
        XCTAssertEqual(sent.map(\.params), [["period": .string("day")]])
    }

    private func heartbeat(inbox: String, macLoad: String? = "on") throws -> CloudRecord {
        let (hub, now) = (DemoSeed.secondary, Date())
        let beat = HeartbeatPayload(
            updatedAt: now, appVersion: "demo", hubID: hub.hubID, macName: hub.macName, flavor: hub.flavor,
            lastPublishAt: now, lastRelayAt: now, relayBacklog: 0, accounts: [], enabledAt: now.addingTimeInterval(-86_400),
            ownerUser: "", sharing: .none, hubKind: hub.kind,
            capabilities: HeartbeatCapabilities(inbox: inbox, inboxReason: "policy", macLoad: macLoad)
        )
        return try CloudRecordFactory.record(for: beat, modifiedAt: now)
    }
}
