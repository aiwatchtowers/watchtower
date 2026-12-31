import WatchtowerHostedRelay
import WatchtowerE2ETesting
import WatchtowerRelayProto
import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The pull series behind the phone's chat screen (session open speed spec, P2): the session gives it to the chat
/// requester on the relay only, and the requester and the screen's model tell it of a request sent, a record and a
/// close.
@MainActor
final class ChatAnswerChaseWiringTests: XCTestCase {
    private let now = Date()

    // MARK: - The session

    /// A relay session on the fake relay with ordered actions on, its series waiting on `sleeper`.
    private struct Relay {
        let bed: Bed
        let session: HubSession
        let sleeper: TickSleeper

        @MainActor
        func screen() -> SessionChatViewModel {
            SessionChatViewModel(sessionID: 10, agentID: nil, store: session.store, requester: session.chatRequests) { _, _ in }
        }

        /// The delivery state of each chat request the phone holds.
        @MainActor
        func requests() -> [Delivery?] {
            let entity = SliceKind.terminalSession.recordName(id: "10")
            return ((try? session.store.pendingActions(forEntity: entity)) ?? []).map(\.delivery)
        }

        /// The data zone's reads the relay answered.
        var dataReads: Int {
            bed.fake.log.filter { op in
                guard case .changes(let changes) = op else { return false }
                return changes.zone.hasPrefix("data/")
            }.count
        }
    }

    /// `liveSocket`: over the fake relay's own sockets; else none can be dialed.
    private func relay(
        sessionClock: MutableClock? = nil, liveSocket: Bool = false, relayHTTP: ((any RelayHTTP) -> any RelayHTTP)? = nil
    ) async throws -> Relay {
        let bed = try await Bed.make(
            self, on: .relay, sessionClock: sessionClock, relayHTTP: relayHTTP) { liveSocket ? $0 : NoSocketDialer() }
        let session = try bed.session()
        let sleeper = TickSleeper()
        session.chatRequests.chaseSleep = { try? await sleeper.sleep(.seconds($0)) }
        addTeardownBlock { @MainActor in sleeper.cancelAll() }
        await session.waitForBoot()
        try await session.outbox.enableOrderedActions()
        return Relay(bed: bed, session: session, sleeper: sleeper)
    }

    /// Runs what the main actor has queued. Only before an assertion that something did not happen.
    private func settle() async {
        for _ in 0 ..< 200 { await Task.yield() }
    }

    /// Releases the series' sleeps, one attempt each, `count` times.
    private func tick(_ sleeper: TickSleeper, _ count: Int, line: UInt = #line) async throws {
        for _ in 0 ..< count {
            try await pollBounded({ sleeper.waitingCount == 1 }, "the series sleeps", line: line)
            sleeper.tick()
        }
    }

    func testARequestStartsTheSeriesOnlyOnceItLeftTheOutbox() async throws {
        let relay = try await relay()
        let chase = try XCTUnwrap(relay.session.chatRequests.chase)
        relay.bed.fake.crash()
        let screen = relay.screen()
        screen.appeared()
        defer { screen.disappeared() }
        try await pollBounded({ relay.requests() == [.queued] }, "the request was not queued")
        _ = try? await relay.session.outbox.flush()
        relay.session.chatRequests.outboxFlushed()
        XCTAssertFalse(chase.isRunning, "a request still in the outbox starts no series")

        relay.bed.fake.restart()
        _ = try await relay.session.outbox.flush()

        try await pollBounded({ chase.isRunning }, "the request left and no series started")
        XCTAssertEqual(relay.requests(), [.sent])
    }

    func testTheGateStaysOpenDuringTheSeries() async throws {
        let gate = DataPageGate()
        let clock = MutableClock()
        let relay = try await relay(sessionClock: clock, relayHTTP: gate.wrap)
        addTeardownBlock { gate.release() }
        _ = await relay.session.refresh(.pull)
        var limits = relay.bed.fake.limits
        limits.changesPageBytes = 1
        relay.bed.fake.limits = limits
        try await relay.bed.publishBriefings(["first", "second"], on: .relay)
        let screen = relay.screen()
        screen.appeared()
        defer { screen.disappeared() }
        try await pollBounded({ relay.sleeper.waitingCount == 1 }, "the series sleeps")

        gate.holdSecondPage()
        relay.sleeper.tick()
        try await pollBounded({ gate.isHolding }, "the series pull did not read the data zone")
        clock.advance(60)
        await relay.session.applyBuffered()

        XCTAssertEqual(relay.session.lastSyncAt, clock.now, "the buffered apply ran beside the series pull")
        gate.release()
    }

    /// With the data zone subscribed the attempts before 1.8 s read nothing: the first read is the fourth attempt's.
    func testALiveSocketSkipsTheSeriesFirstReads() async throws {
        let gate = DataPageGate()
        let relay = try await relay(liveSocket: true, relayHTTP: gate.wrap)
        addTeardownBlock { gate.release() }
        _ = await relay.session.refresh(.pull)
        let transport = try XCTUnwrap(relay.session.liveTransport as? HostedRelayTransport)
        try await pollBounded({ transport.dataSocketLive }, "the data zone is not subscribed")
        let screen = relay.screen()
        screen.appeared()
        defer { screen.disappeared() }
        try await pollBounded({ relay.sleeper.waitingCount == 1 }, "the series sleeps")
        gate.holdNextPage()

        try await tick(relay.sleeper, 3)
        try await pollBounded({ relay.sleeper.waitingCount == 1 }, "the series sleeps")
        await settle()
        XCTAssertFalse(gate.isHolding, "a read before 1.8 s with a live socket")

        relay.sleeper.tick()
        try await pollBounded({ gate.isHolding }, "the read at 1.8 s goes whatever the socket's state")
    }

    /// Leaving the foreground ends the series and leaves the transport's pull running: another caller joined it.
    func testStoppingTheSeriesLeavesThePullToItsOtherCallers() async throws {
        let gate = DataPageGate()
        let relay = try await relay(relayHTTP: gate.wrap)
        addTeardownBlock { gate.release() }
        _ = await relay.session.refresh(.pull)
        let transport = try XCTUnwrap(relay.session.liveTransport as? HostedRelayTransport)
        let screen = relay.screen()
        screen.appeared()
        defer { screen.disappeared() }
        try await pollBounded({ relay.sleeper.waitingCount == 1 }, "the series sleeps")
        gate.holdNextPage()
        relay.sleeper.tick()
        try await pollBounded({ gate.isHolding }, "the series pull did not read the data zone")
        let joined = Task { try await transport.pull(only: [.data]) }
        try await tick(relay.sleeper, 1)
        await settle()

        relay.session.chatRequests.leftForeground()
        relay.sleeper.tick()
        await settle()
        let reads = relay.dataReads
        gate.release()

        try await joined.value
        await settle()
        XCTAssertFalse(try XCTUnwrap(relay.session.chatRequests.chase).isRunning)
        XCTAssertEqual(relay.dataReads - reads, 2, "the held read, and the one more the joined caller asked for")
    }

    func testLeavingTheForegroundStopsTheSeries() async throws {
        let relay = try await relay()
        let chase = try XCTUnwrap(relay.session.chatRequests.chase)
        let screen = relay.screen()
        screen.appeared()
        defer { screen.disappeared() }
        try await pollBounded({ chase.isRunning }, "no series")

        relay.session.setActive(false)

        XCTAssertFalse(chase.isRunning)
    }

    func testARequestThatLeavesAfterTheForegroundStartsNoSeries() async throws {
        let relay = try await relay()
        let chase = try XCTUnwrap(relay.session.chatRequests.chase)
        relay.bed.fake.crash()
        let screen = relay.screen()
        screen.appeared()
        defer { screen.disappeared() }
        try await pollBounded({ relay.requests() == [.queued] }, "the request was not queued")

        relay.session.setActive(false)
        relay.bed.fake.restart()
        _ = try await relay.session.outbox.flush()
        relay.session.chatRequests.outboxFlushed()

        XCTAssertEqual(relay.requests(), [.sent])
        XCTAssertFalse(chase.isRunning)
    }

    func testStoppingTheSessionStopsAndDropsTheSeries() async throws {
        let relay = try await relay()
        let chase = try XCTUnwrap(relay.session.chatRequests.chase)
        let screen = relay.screen()
        screen.appeared()
        defer { screen.disappeared() }
        try await pollBounded({ chase.isRunning }, "no series")

        await relay.session.shutDown()

        XCTAssertFalse(chase.isRunning)
        XCTAssertNil(relay.session.chatRequests.chase)
    }

    /// A stopped session leaves no read of its series behind.
    func testStoppingTheSessionCancelsTheSeriesPull() async throws {
        let gate = DataPageGate()
        let relay = try await relay(relayHTTP: gate.wrap)
        addTeardownBlock { gate.release() }
        _ = await relay.session.refresh(.pull)
        let screen = relay.screen()
        screen.appeared()
        defer { screen.disappeared() }
        try await pollBounded({ relay.sleeper.waitingCount == 1 }, "the series sleeps")
        gate.holdNextPage()
        relay.sleeper.tick()
        try await pollBounded({ gate.isHolding }, "the series pull did not read the data zone")
        let pull = try XCTUnwrap(relay.session.chatRequests.chasePull)

        relay.session.stop()

        XCTAssertTrue(pull.isCancelled)
        gate.release()
        try await pollBounded({ relay.session.chatRequests.chasePull == nil }, "the ended pull is still held")
    }

    func testTheSeriesKeepsNoSessionAlive() async throws {
        let bed = try await Bed.make(self, on: .relay, relayHTTP: nil) { _ in NoSocketDialer() }
        let store = try TransportStore(path: ":memory:")
        let route = HubRoute.hostedRelay(macDeviceID: bed.mac.deviceID)
        let transport = try TransportFactory.live(relay: bed.rootRelay).make(route, store, TestE2E.hubID.uuidString, nil)
        var session: HubSession? = try HubSession(
            transport: transport,
            replicaPath: try makeReplicaPath(),
            backend: .live,
            transportStore: store,
            hubID: TestE2E.hubID.uuidString,
            keys: PhoneKeys(store: try TestE2E.phoneStore(), hubID: TestE2E.hubID.uuidString),
            defaults: try makeDefaults(),
            recordingsDirectory: try makeRecordingsDirectory(),
            route: route,
            startsActive: false,
            uploadRetriesAllowed: false,
            sleep: { _ in try await sleepUntilCancelled() } // swiftlint:disable:this trailing_closure
        )
        await session?.waitForBoot()
        let chase = try XCTUnwrap(session?.chatRequests.chase)
        weak var released = session

        await session?.shutDown()
        session = nil

        try await pollBounded({ released == nil }, "something still holds the session")
        XCTAssertFalse(chase.isRunning)
    }

    func testCloudKitHasNoSeries() async throws {
        let bed = try await Bed.make(self, on: .cloudKit, relayOff: true)
        let session = try bed.session()
        await session.waitForBoot()

        XCTAssertNil(session.chatRequests.chase)
    }

    func testOnlyTheRelaysRefusalsEndASeries() {
        let ends: [any Error] = [
            HostedRelayError.server(code: .rateLimited, retryAfter: nil),
            HostedRelayError.server(code: .trafficLimitExceeded, retryAfter: nil),
            HostedRelayError.attestation(.retryLater(after: .seconds(30)))
        ]
        let goesOn: [any Error] = [CancellationError(), HostedRelayError.unreachable, URLError(.timedOut)]

        for error in ends { XCTAssertTrue(HubSession.endsChatChase(error), "\(error)") }
        for error in goesOn { XCTAssertFalse(HubSession.endsChatChase(error), "\(error)") }
    }

    // MARK: - The requester and the screen's model

    /// A requester over an outbox that sends as it queues and reports its flushes, with a series whose pulls are
    /// counted.
    @MainActor
    private final class Phone {
        let store: ReplicaStore
        let cloud = InMemoryCloudTransport()
        let sleeper = TickSleeper()
        let outbox: ActionOutbox
        let requester: SessionChatRequester
        let chase: ChatAnswerChase
        /// What the requester reads as its monotonic clock.
        var elapsed: TimeInterval = 0
        private(set) var pulls = 0
        private var tick: AsyncStream<Void>.Continuation?

        init(store: ReplicaStore) throws {
            self.store = store
            outbox = ActionOutbox(
                transport: try TestPhone.transport(over: cloud), store: store, deviceID: DemoSeed.device.deviceID)
            let box = Box()
            requester = SessionChatRequester.sending(
                through: outbox, store: store, elapsed: { box.phone?.elapsed ?? 0 },
                ticks: { AsyncStream { box.phone?.tick = $0 } })
            let sleeper = sleeper
            chase = ChatAnswerChase(
                pull: { box.phone?.pulls += 1 },
                socketLive: { false },
                isRefusal: { _ in false },
                sleep: { try? await sleeper.sleep(.seconds($0)) })
            requester.chase = chase
            box.phone = self
        }

        private final class Box {
            weak var phone: Phone?
        }

        /// The requester's next 60 s repeat, a queued request too old to cover it.
        func repeatRequest() {
            elapsed += SessionChatRequester.queuedRequestFreshness + 1
            tick?.yield()
        }

        var requests: Int { rows.count }

        /// The requests that left the outbox, by their delivery state.
        var sent: Int { rows.filter { $0.delivery == .sent }.count }

        private var rows: [PendingAction] { (try? store.pendingActions()) ?? [] }

        func screen() -> SessionChatViewModel {
            SessionChatViewModel(sessionID: 10, agentID: nil, store: store, requester: requester) { _, _ in }
        }
    }

    /// `ordered`: the outbox gives its rows a delivery state.
    private func phone(ordered: Bool = true) async throws -> Phone {
        let phone = try Phone(store: try makePoolStore())
        await phone.outbox.setFlushReportObserver { [weak requester = phone.requester] _ in
            Task { @MainActor in requester?.outboxFlushed() }
        }
        if ordered { try await phone.outbox.enableOrderedActions() }
        addTeardownBlock { @MainActor in
            phone.chase.stop()
            phone.sleeper.cancelAll()
        }
        return phone
    }

    /// The Mac's record of session 10's chat reaches the replica. `live` false: a later one, the session having ended.
    /// `partial`: only the chat's tail, which a cold open gets first.
    private func publishChat(_ phone: Phone, live: Bool = true, partial: Bool = false) async throws {
        var json = DemoSeed.workingChatPayload(now: now)
        json["live"] = live
        if partial { json["partial"] = true }
        try await TestPhone.hub(over: phone.cloud).save([DemoSeed.record(
            kind: .sessionChat, id: 10, json: json, modifiedAt: now)])
        try await hydrate(phone)
    }

    /// The chat's record goes from the replica; its kept copy stays.
    private func deleteChat(_ phone: Phone) async throws {
        try await TestPhone.hub(over: phone.cloud).delete(
            recordNames: [SessionChat.recordName(sessionID: 10, agentID: nil)], in: .data)
        try await hydrate(phone)
    }

    private func hydrate(_ phone: Phone) async throws {
        _ = try await ReplicaHydrator(transport: phone.cloud, store: phone.store).hydrateOnce()
    }

    /// No series runs, and none of its attempts comes once its wait is over.
    private func assertSeriesEnded(_ phone: Phone, line: UInt = #line) async {
        XCTAssertFalse(phone.chase.isRunning, line: line)
        for _ in 0 ..< 2 {
            phone.sleeper.tick()
            await settle()
        }
        XCTAssertEqual(phone.pulls, 0, line: line)
    }

    /// The kept copy the screen starts with is no record: the first one ends the series.
    func testARecordThroughTheModelStopsTheSeries() async throws {
        let phone = try await phone()
        try await publishChat(phone)
        try await deleteChat(phone)
        let screen = phone.screen()
        screen.appeared()
        defer { screen.disappeared() }
        try await pollBounded({ screen.keptAt != nil }, "the kept copy never showed")
        try await pollBounded({ phone.sleeper.waitingCount == 1 }, "no series")

        try await publishChat(phone)
        try await pollBounded({ screen.keptAt == nil }, "the record never showed")

        await assertSeriesEnded(phone)
    }

    /// The full chat still has to come after a tail, and its socket event can be lost as well.
    func testATailLeavesTheSeriesToTheFullChat() async throws {
        let phone = try await phone()
        let screen = phone.screen()
        screen.appeared()
        defer { screen.disappeared() }
        try await pollBounded({ phone.sleeper.waitingCount == 1 }, "no series")

        try await publishChat(phone, partial: true)
        try await pollBounded({ screen.chat?.partial == true }, "the tail never showed")
        XCTAssertTrue(phone.chase.isRunning)

        try await publishChat(phone)
        try await pollBounded({ screen.chat?.partial == false }, "the full chat never showed")
        await assertSeriesEnded(phone)
    }

    /// A record the replica held before the screen did not arrive under it: the series runs until a newer one does.
    func testAStoredRecordStartsTheSeriesAndANewerOneStopsIt() async throws {
        let phone = try await phone()
        try await publishChat(phone)
        let screen = phone.screen()
        screen.appeared()
        defer { screen.disappeared() }
        try await pollBounded({ screen.chat?.live == true }, "the stored record never showed")
        try await pollBounded({ phone.sleeper.waitingCount == 1 }, "the stored record kept the series from starting")

        try await publishChat(phone, live: false)
        try await pollBounded({ screen.chat?.live == false }, "the newer record never showed")

        await assertSeriesEnded(phone)
    }

    /// An observation that starts again reads the stored record again: that is no arrival.
    func testTheStoredRecordReadAgainDoesNotStopTheSeries() async throws {
        let phone = try await phone()
        try await publishChat(phone)
        let screen = phone.screen()
        screen.appeared()
        defer { screen.disappeared() }
        try await pollBounded({ screen.chat != nil }, "the stored record never showed")
        try await pollBounded({ phone.sleeper.waitingCount == 1 }, "no series")

        // A value after a noted failure marks it recovered: that is how the test sees the second read.
        let name = "session chat"
        ObservationHealth.shared.recordFailure(name, error: CancellationError())
        addTeardownBlock { @MainActor in ReplicaObservationGate.shared.setSuspended(false) }
        ReplicaObservationGate.shared.setSuspended(true)
        ReplicaObservationGate.shared.setSuspended(false)
        try await pollBounded({ ObservationHealth.shared.failures[name]?.recovered == true }, "no second read")

        XCTAssertTrue(phone.chase.isRunning)
    }

    func testClosingTheScreenStopsTheSeries() async throws {
        let phone = try await phone()
        let screen = phone.screen()
        screen.appeared()
        try await pollBounded({ phone.sleeper.waitingCount == 1 }, "no series")

        screen.disappeared()

        await assertSeriesEnded(phone)
    }

    func testTheSixtySecondRepeatStartsNoSeries() async throws {
        let phone = try await phone()
        try await publishChat(phone)
        let screen = phone.screen()
        screen.appeared()
        defer { screen.disappeared() }
        try await pollBounded({ screen.chat != nil }, "the stored record never showed")
        try await pollBounded({ phone.sleeper.waitingCount == 1 }, "no series")
        try await publishChat(phone, live: false)
        try await pollBounded({ screen.chat?.live == false }, "the newer record never showed")

        phone.repeatRequest()
        try await pollBounded({ phone.sent == 2 }, "no repeat was sent")
        await settle()

        await assertSeriesEnded(phone)
    }

    /// A row without a delivery state does not say that it left, so it starts no series and leaves the open's one to
    /// a request that does.
    func testAnUnorderedRequestLeavesTheSeriesToAnOrderedOne() async throws {
        let phone = try await phone(ordered: false)
        let screen = phone.screen()
        screen.appeared()
        defer { screen.disappeared() }
        try await pollBounded({ phone.requests == 1 }, "no request")
        _ = try await phone.outbox.flush()
        phone.requester.outboxFlushed()
        await settle()
        XCTAssertFalse(phone.chase.isRunning, "nothing says that the request left")

        try await phone.outbox.enableOrderedActions()
        phone.repeatRequest()

        try await pollBounded({ phone.chase.isRunning }, "the ordered request started no series")
        XCTAssertEqual(phone.requests, 2)
    }

    func testAReturnWithTheRecordOnScreenStartsNoSeries() async throws {
        let phone = try await phone()
        let screen = phone.screen()
        screen.appeared()
        defer { screen.disappeared() }
        try await publishChat(phone)
        try await pollBounded({ screen.chat != nil }, "the record never showed")
        screen.disappeared()

        phone.elapsed += SessionChatRequester.queuedRequestFreshness + 1
        screen.appeared()
        try await pollBounded({ phone.sent == 2 }, "the return sent no request")
        await settle()

        XCTAssertFalse(phone.chase.isRunning)
    }

    func testAReopenedScreenStartsANewSeries() async throws {
        let phone = try await phone()
        let first = phone.screen()
        first.appeared()
        try await pollBounded({ phone.chase.isRunning }, "no series")
        first.disappeared()

        phone.elapsed += SessionChatRequester.queuedRequestFreshness + 1
        let again = phone.screen()
        again.appeared()
        defer { again.disappeared() }

        try await pollBounded({ phone.chase.isRunning }, "the reopened screen started no series")
    }
}
