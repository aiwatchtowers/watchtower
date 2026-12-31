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
            SessionChatViewModel(sessionID: 10, agentID: nil, store: session.store, requester: session.chatRequests)
        }

        /// The delivery state of each chat request the phone holds.
        @MainActor
        func requests() -> [Delivery?] {
            let entity = SliceKind.terminalSession.recordName(id: "10")
            return ((try? session.store.pendingActions(forEntity: entity)) ?? []).map(\.delivery)
        }
    }

    private func relay(
        sessionClock: MutableClock? = nil, relayHTTP: ((any RelayHTTP) -> any RelayHTTP)? = nil
    ) async throws -> Relay {
        let bed = try await Bed.make(
            self, on: .relay, sessionClock: sessionClock, relayHTTP: relayHTTP) { _ in NoSocketDialer() }
        let session = try bed.session()
        let sleeper = TickSleeper()
        session.chatRequests.chaseSleep = { try? await sleeper.sleep(.seconds($0)) }
        addTeardownBlock { @MainActor in sleeper.cancelAll() }
        await session.waitForBoot()
        try await session.outbox.enableOrderedActions()
        return Relay(bed: bed, session: session, sleeper: sleeper)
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

    /// A requester over an outbox that sends as it queues, with a series whose pulls are counted.
    @MainActor
    private final class Phone {
        let store: ReplicaStore
        let cloud = InMemoryCloudTransport()
        let sleeper = TickSleeper()
        let requester: SessionChatRequester
        let chase: ChatAnswerChase
        /// What the requester reads as its monotonic clock.
        var elapsed: TimeInterval = 0
        private(set) var pulls = 0
        private var tick: AsyncStream<Void>.Continuation?

        init(store: ReplicaStore) throws {
            self.store = store
            let outbox = ActionOutbox(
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

        var requests: Int {
            ((try? store.pendingActions()) ?? []).count
        }

        func screen() -> SessionChatViewModel {
            SessionChatViewModel(sessionID: 10, agentID: nil, store: store, requester: requester)
        }
    }

    private func phone() throws -> Phone {
        let phone = try Phone(store: try makePoolStore())
        addTeardownBlock { @MainActor in
            phone.chase.stop()
            phone.sleeper.cancelAll()
        }
        return phone
    }

    /// The Mac's record of session 10's chat reaches the replica.
    private func publishChat(_ phone: Phone) async throws {
        try await TestPhone.hub(over: phone.cloud).save([DemoSeed.record(
            kind: .sessionChat, id: 10, json: DemoSeed.workingChatPayload(now: now), modifiedAt: now)])
        _ = try await ReplicaHydrator(transport: phone.cloud, store: phone.store).hydrateOnce()
    }

    func testARecordThroughTheModelStopsTheSeries() async throws {
        let phone = try phone()
        let screen = phone.screen()
        screen.appeared()
        defer { screen.disappeared() }
        try await pollBounded({ phone.chase.isRunning && phone.sleeper.waitingCount == 1 }, "no series")

        try await publishChat(phone)
        try await pollBounded({ screen.chat != nil }, "the record never showed")

        XCTAssertFalse(phone.chase.isRunning)
        XCTAssertEqual(phone.pulls, 0)
    }

    func testClosingTheScreenStopsTheSeries() async throws {
        let phone = try phone()
        let screen = phone.screen()
        screen.appeared()
        try await pollBounded({ phone.chase.isRunning }, "no series")

        screen.disappeared()

        XCTAssertFalse(phone.chase.isRunning)
        XCTAssertEqual(phone.pulls, 0)
    }

    func testTheSixtySecondRepeatStartsNoSeries() async throws {
        let phone = try phone()
        let screen = phone.screen()
        screen.appeared()
        defer { screen.disappeared() }
        try await pollBounded({ phone.chase.isRunning }, "no series")
        try await publishChat(phone)
        try await pollBounded({ screen.chat != nil }, "the record never showed")

        phone.repeatRequest()
        try await pollBounded({ phone.requests == 2 }, "no repeat was sent")

        XCTAssertFalse(phone.chase.isRunning)
        XCTAssertEqual(phone.pulls, 0)
    }

    func testAReturnWithTheRecordOnScreenStartsNoSeries() async throws {
        let phone = try phone()
        let screen = phone.screen()
        screen.appeared()
        defer { screen.disappeared() }
        try await publishChat(phone)
        try await pollBounded({ screen.chat != nil }, "the record never showed")
        screen.disappeared()

        phone.elapsed += SessionChatRequester.queuedRequestFreshness + 1
        screen.appeared()
        try await pollBounded({ phone.requests == 2 }, "the return sent no request")

        XCTAssertFalse(phone.chase.isRunning)
    }

    func testAReopenedScreenStartsANewSeries() async throws {
        let phone = try phone()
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
