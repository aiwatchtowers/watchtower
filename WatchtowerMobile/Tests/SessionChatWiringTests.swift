import GRDB
import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The phone's session chat (board #486, FEED-05): the request on appear and
/// every 60 s, the screen's states, the subagent route and the composer rule.
@MainActor
final class SessionChatWiringTests: XCTestCase {
    private let now = Date()

    /// A requester whose ticks the test fires, recording what it sent.
    private final class Spy {
        var sent: [String] = []
        var tick: AsyncStream<Void>.Continuation?
        /// Yields once a tick stream ended: the requester's loop stopped listening.
        let ended = AsyncStream.makeStream(of: Void.self)
    }

    private func requester(_ spy: Spy) -> SessionChatRequester {
        SessionChatRequester(
            ticks: {
                AsyncStream { continuation in
                    spy.tick = continuation
                    let ended = spy.ended.continuation
                    // AsyncStream runs onTermination on cancel BEFORE it finishes the
                    // stream, so a test woken by `ended` could still see `.enqueued`.
                    // Finish first (safe here: the handler is already swapped out).
                    continuation.onTermination = { _ in
                        continuation.finish()
                        ended.yield()
                    }
                }
            },
            send: { route in spy.sent.append("\(route.sessionID)/\(route.agentID ?? "-")/\(route.toolUseID ?? "-")") }
        )
    }

    private func demoStore() async throws -> ReplicaStore {
        let store = try makePoolStore(.demo)
        let transport = InMemoryCloudTransport()
        try await DemoSeed.load(into: TestPhone.hub(over: transport, .demo), now: now)
        _ = try await ReplicaHydrator(transport: transport, store: store).hydrateOnce()
        return store
    }

    func testRequestsOnAppearAndEvery60s() async throws {
        let spy = Spy()
        let model = SessionChatViewModel(sessionID: 11, agentID: nil, store: try TestPhone.replica(), requester: requester(spy))
        model.appeared()
        try await poll({ spy.sent == ["11/-/-"] }, "no request on appear")
        spy.tick?.yield()
        try await poll({ spy.sent == ["11/-/-", "11/-/-"] }, "no repeat on the tick")
        model.disappeared()
    }

    func testRequestCarriesTheSubagentAndTheSessionRecord() async throws {
        let store = try makePoolStore()
        let outbox = ActionOutbox(transport: try TestPhone.transport(), store: store, deviceID: DemoSeed.device.deviceID)
        let requester = SessionChatRequester.sending(through: outbox, store: store)
        requester.start(sessionID: 11, agentID: "demo-1", toolUseID: "toolu_demo1")
        try await poll({ ((try? store.pendingActions()) ?? []).count == 1 }, "no action queued")
        requester.stop(sessionID: 11, agentID: "demo-1", toolUseID: "toolu_demo1")
        let action = try XCTUnwrap(store.pendingActions().first)
        XCTAssertEqual(action.action.kind, .sessionChatRequest)
        XCTAssertEqual(action.entityRecordName, "terminal_session-11")
        XCTAssertEqual(action.action.params["session_id"], .integer(11))
        XCTAssertEqual(action.action.params["subagent_id"], .string("demo-1"))
        XCTAssertEqual(action.action.params["tool_use_id"], .string("toolu_demo1"))
    }

    func testARequestStillQueuedIsNotQueuedAgain() async throws {
        let store = try makePoolStore()
        let outbox = ActionOutbox(transport: try TestPhone.transport(), store: store, deviceID: DemoSeed.device.deviceID)
        let ticks = PulledTicks()
        let requester = SessionChatRequester.sending(through: outbox, store: store) {
            AsyncStream { await ticks.pull() }
        }
        requester.start(sessionID: 11, agentID: nil)
        try await poll({ ((try? store.pendingActions()) ?? []).count == 1 }, "no action queued")
        await ticks.tick()
        await ticks.tick()
        // The loop asks for its third tick only once both repeats ran.
        await ticks.untilPulls(3)
        XCTAssertEqual(try store.pendingActions().count, 1, "the repeats found their request still waiting")
        requester.stop(sessionID: 11, agentID: nil)
    }

    func testARequestCarryingTheLastOpenStillCountsAsQueued() async throws {
        let store = try makePoolStore()
        let outbox = ActionOutbox(transport: try TestPhone.transport(), store: store, deviceID: DemoSeed.device.deviceID)
        let ticks = PulledTicks()
        let requester = SessionChatRequester.sending(through: outbox, store: store) { AsyncStream { await ticks.pull() } }
        let timing = SessionChatOpenTiming(tapToRecordMs: 640, firstFrameMs: 930, source: .replica)
        requester.timings.record(timing)
        requester.start(sessionID: 11, agentID: nil)
        try await poll({ ((try? store.pendingActions()) ?? []).count == 1 }, "no action queued")
        XCTAssertEqual(
            try SessionChatRequestParams(wireParams: XCTUnwrap(store.pendingActions().first).action.params).lastOpen, timing
        )
        // Another open finishes; the repeat finds the request (with its numbers) still waiting.
        let newer = SessionChatOpenTiming(abandonedMs: 80, source: .replica)
        requester.timings.record(newer)
        await ticks.tick()
        await ticks.tick()
        await ticks.untilPulls(3)
        XCTAssertEqual(try store.pendingActions().count, 1, "no second request for the same chat")
        XCTAssertEqual(requester.timings.last, newer, "a skipped duplicate keeps the numbers for the next send")
        requester.stop(sessionID: 11, agentID: nil)
    }

    /// #3119 F0: a request an earlier app process left in the outbox (its socket died with it) does not cover the
    /// relaunched app's first ask: the new process queues its own at once, then its repeats find that one waiting.
    /// The earlier row is told apart by identity, not time: one stamped later than now (the wall clock went back
    /// since) still does not cover the ask.
    func testARequestAnEarlierProcessLeftQueuedDoesNotCoverTheFirstAsk() async throws {
        for stamp in [Date().addingTimeInterval(-60), Date().addingTimeInterval(3_600)] {
            let store = try makePoolStore()
            let earlierOutbox = ActionOutbox(
                transport: try TestPhone.transport(), store: store, deviceID: DemoSeed.device.deviceID
            ) { stamp }
            let earlier = SessionChatRequester.sending(through: earlierOutbox, store: store) { AsyncStream { _ in } }
            earlier.start(sessionID: 11, agentID: nil)
            try await pollBounded({ ((try? store.pendingActions()) ?? []).count == 1 }, "no action queued")
            earlier.stop(sessionID: 11, agentID: nil)

            let outbox = ActionOutbox(transport: try TestPhone.transport(), store: store, deviceID: DemoSeed.device.deviceID)
            let ticks = PulledTicks()
            let relaunched = SessionChatRequester.sending(through: outbox, store: store) { AsyncStream { await ticks.pull() } }
            relaunched.start(sessionID: 11, agentID: nil)
            try await pollBounded({ ((try? store.pendingActions()) ?? []).count == 2 }, "the relaunched app did not ask at once (\(stamp))")
            await ticks.tick()
            await ticks.untilPulls(2)
            XCTAssertEqual(try store.pendingActions().count, 2, "its own request covers its repeat")
            relaunched.stop(sessionID: 11, agentID: nil)
        }
    }

    /// #3119: this process's own queued request covers its repeats whatever its row's wall-clock stamp says (a clock
    /// stepped either way since); only the monotonic clock ages it out, after `queuedRequestFreshness`.
    func testOwnQueuedRequestCoversRepeatsWhateverTheWallClockSays() async throws {
        for stamp in [Date().addingTimeInterval(-3_600), Date().addingTimeInterval(3_600)] {
            let store = try makePoolStore()
            let outbox = ActionOutbox(
                transport: try TestPhone.transport(), store: store, deviceID: DemoSeed.device.deviceID
            ) { stamp }
            let ticks = PulledTicks()
            var elapsed: TimeInterval = 1_000
            let requester = SessionChatRequester.sending(
                through: outbox, store: store, elapsed: { elapsed }, ticks: { AsyncStream { await ticks.pull() } })
            requester.start(sessionID: 11, agentID: nil)
            // The first send is over (its row noted at 1 000) once the loop asks for a tick.
            await ticks.untilPulls(1)
            XCTAssertEqual(try store.pendingActions().count, 1)
            elapsed += SessionChatRequester.queuedRequestFreshness - 1
            await ticks.tick()
            await ticks.untilPulls(2)
            XCTAssertEqual(try store.pendingActions().count, 1, "covered, stamp \(stamp)")
            elapsed += 2
            await ticks.tick()
            await ticks.untilPulls(3)
            XCTAssertEqual(try store.pendingActions().count, 2, "aged out on the monotonic clock, stamp \(stamp)")
            requester.stop(sessionID: 11, agentID: nil)
        }
    }

    /// #3119: the requests skipped for a chat between its open's tap and its record ride on that open's numbers as
    /// `requests_skipped`: not the ones before the tap, not another chat's.
    func testSkippedRepeatsAreCountedOnTheOpenTheyHappenedIn() async throws {
        let store = try makePoolStore()
        let outbox = ActionOutbox(transport: try TestPhone.transport(), store: store, deviceID: DemoSeed.device.deviceID)
        let ticks = PulledTicks()
        let requester = SessionChatRequester.sending(through: outbox, store: store) { AsyncStream { await ticks.pull() } }
        let eleven = SessionChatRoute(sessionID: 11, agentID: nil)
        requester.start(sessionID: 11, agentID: nil)
        try await pollBounded({ ((try? store.pendingActions()) ?? []).count == 1 }, "no action queued")
        await ticks.tick()
        await ticks.untilPulls(2)
        // One skip before the tap: an earlier open's.
        let tap = requester.timings.tapped(eleven)
        let otherChat = requester.timings.tapped(SessionChatRoute(sessionID: 12, agentID: nil))
        await ticks.tick()
        await ticks.tick()
        await ticks.untilPulls(4)
        requester.timings.record(SessionChatOpenTiming(abandonedMs: 80, source: .replica), tap: tap)
        XCTAssertEqual(requester.timings.last?.requestsSkipped, 2)
        requester.timings.record(SessionChatOpenTiming(abandonedMs: 85, source: .replica), tap: otherChat)
        XCTAssertNil(requester.timings.last?.requestsSkipped, "another chat's skips are not its")
        requester.timings.record(SessionChatOpenTiming(abandonedMs: 90, source: .replica), tap: requester.timings.tapped(eleven))
        XCTAssertNil(requester.timings.last?.requestsSkipped, "a new open starts from zero")
        requester.stop(sessionID: 11, agentID: nil)
    }

    /// #3119: numbers a failed enqueue gave back stay in memory and kept, so a process that dies now still leaves
    /// them to the next one; numbers the outbox took leave the kept copy in the row's own transaction.
    func testKeptNumbersGoOnceQueuedAndStayWhenTheEnqueueFails() async throws {
        let store = try makePoolStore()
        let timing = SessionChatOpenTiming(tapToRecordMs: 640, source: .replica)
        let ticks = PulledTicks()
        let refused = SessionChatRequester.sending(
            through: ActionOutbox(transport: try TestPhone.transport(), store: store, deviceID: nil), store: store,
            timings: SessionChatOpenTimings(store: store, process: "p1")
        ) { AsyncStream { await ticks.pull() } }
        refused.timings.record(timing)
        refused.start(sessionID: 11, agentID: nil)
        // The loop asks for its next tick only after the first send failed.
        await ticks.untilPulls(1)
        XCTAssertEqual(refused.timings.last, timing, "the failed send gave the numbers back")
        await refused.timings.flushed()
        XCTAssertNotNil(try store.lastChatOpen(), "a failed enqueue leaves the kept copy")
        refused.stop(sessionID: 11, agentID: nil)

        let outbox = ActionOutbox(transport: try TestPhone.transport(), store: store, deviceID: DemoSeed.device.deviceID)
        let next = SessionChatRequester.sending(
            through: outbox, store: store, timings: SessionChatOpenTimings(store: store, process: "p2")
        ) { AsyncStream { _ in } }
        next.start(sessionID: 11, agentID: nil)
        try await pollBounded({ ((try? store.pendingActions()) ?? []).count == 1 }, "no action queued")
        var carried = timing
        carried.carriedOver = true
        XCTAssertEqual(try SessionChatRequestParams(wireParams: XCTUnwrap(store.pendingActions().first).action.params).lastOpen, carried)
        // No window: the row and the kept copy's delete commit together, so a process dying right after the row
        // leaves nothing to send twice.
        XCTAssertNil(try store.lastChatOpen(), "the queued numbers stayed kept")
        XCTAssertNil(SessionChatOpenTimings(store: store, process: "p3").last, "a later process finds nothing to send")
        next.stop(sessionID: 11, agentID: nil)
    }

    /// #3119: driven through the app's requester. A send forgets the copy it carried in its row's own transaction;
    /// an open recorded while a send is under way (after the send waited for the queued writes, before its row's
    /// insert: here, inside the transport's save) is kept, in memory and in the replica, for the next send. Red when
    /// the requester drops `alongside` (the first copy stays) or forgets without `ifStill` (the newer copy goes).
    func testAnOpenRecordedDuringTheSendStaysKept() async throws {
        let store = try makePoolStore()
        let transport = SaveHook()
        let outbox = ActionOutbox(
            transport: try TestPhone.transport(over: transport), store: store, deviceID: DemoSeed.device.deviceID)
        let timings = SessionChatOpenTimings(store: store, process: "p1")
        let first = SessionChatOpenTiming(abandonedMs: 3, source: .replica)
        let sent = SessionChatOpenTiming(abandonedMs: 5, source: .replica)
        let newer = SessionChatOpenTiming(abandonedMs: 9, source: .replica)
        let elapsed = ElapsedBox(1_000)
        let ticks = PulledTicks()
        let requester = SessionChatRequester.sending(
            through: outbox, store: store, timings: timings, elapsed: { elapsed.value },
            ticks: { AsyncStream { await ticks.pull() } })
        timings.record(first)
        requester.start(sessionID: 11, agentID: nil)
        await ticks.untilPulls(1)
        XCTAssertEqual(try queuedOpens(store), [first])
        XCTAssertNil(try store.lastChatOpen(), "the sent copy goes with its row")

        timings.record(sent)
        transport.onNextSave {
            await timings.record(newer)
            await timings.flushed()
        }
        // Past the first row's cover, so the tick sends again.
        elapsed.set(1_000 + SessionChatRequester.queuedRequestFreshness + 1)
        await ticks.tick()
        await ticks.untilPulls(2)
        XCTAssertEqual(try queuedOpens(store).count, 2)
        XCTAssertTrue(try queuedOpens(store).contains(sent), "the second request carried the numbers it took")
        XCTAssertEqual(timings.last, newer)
        var carried = newer
        carried.carriedOver = true
        XCTAssertEqual(SessionChatOpenTimings(store: store, process: "p2").last, carried, "the newer copy is still kept")
        requester.stop(sessionID: 11, agentID: nil)
    }

    /// #3119: the row's age counts from before its enqueue, which stamps `created_at` before the seal and the save:
    /// an enqueue that takes over a minute (a slow save) does not stretch its cover past `queuedRequestFreshness`
    /// from the stamp.
    func testASlowEnqueueDoesNotStretchTheRowsCover() async throws {
        let store = try makePoolStore()
        let transport = SaveHook()
        let outbox = ActionOutbox(
            transport: try TestPhone.transport(over: transport), store: store, deviceID: DemoSeed.device.deviceID)
        let elapsed = ElapsedBox(1_000)
        transport.onNextSave { elapsed.set(1_061) }
        let ticks = PulledTicks()
        let requester = SessionChatRequester.sending(
            through: outbox, store: store, elapsed: { elapsed.value }, ticks: { AsyncStream { await ticks.pull() } })
        requester.start(sessionID: 11, agentID: nil)
        await ticks.untilPulls(1)
        XCTAssertEqual(try store.pendingActions().count, 1)
        XCTAssertEqual(elapsed.value, 1_061, "the save took a minute")

        elapsed.set(1_000 + SessionChatRequester.queuedRequestFreshness - 1)
        await ticks.tick()
        await ticks.untilPulls(2)
        XCTAssertEqual(try store.pendingActions().count, 1, "covered within the limit from before the enqueue")
        elapsed.set(1_000 + SessionChatRequester.queuedRequestFreshness + 1)
        await ticks.tick()
        await ticks.untilPulls(3)
        XCTAssertEqual(try store.pendingActions().count, 2, "aged out from before the enqueue, not from its end")
        requester.stop(sessionID: 11, agentID: nil)
    }

    private func queuedOpens(_ store: ReplicaStore) throws -> [SessionChatOpenTiming] {
        try store.pendingActions().compactMap { try SessionChatRequestParams(wireParams: $0.action.params).lastOpen }
    }

    /// #3119: the kept copy is written off the main actor, in record order: the last one wins.
    func testKeptCopiesAreWrittenInRecordOrder() async throws {
        let store = try makePoolStore()
        let timings = SessionChatOpenTimings(store: store, process: "p1")
        for abandoned in 1...20 {
            timings.record(SessionChatOpenTiming(abandonedMs: abandoned, source: .replica))
        }
        await timings.flushed()
        XCTAssertEqual(SessionChatOpenTimings(store: store, process: "p1").last?.abandonedMs, 20)
    }

    func testAFailedEnqueueGivesTheNumbersBack() async throws {
        let store = try makePoolStore()
        // No device id: the outbox refuses to enqueue.
        let outbox = ActionOutbox(transport: try TestPhone.transport(), store: store, deviceID: nil)
        let ticks = PulledTicks()
        let requester = SessionChatRequester.sending(through: outbox, store: store) { AsyncStream { await ticks.pull() } }
        let timing = SessionChatOpenTiming(tapToRecordMs: 640, source: .replica)
        requester.timings.record(timing)
        requester.start(sessionID: 11, agentID: nil)
        // The loop asks for its next tick only after the first request failed.
        await ticks.untilPulls(1)
        XCTAssertEqual(requester.timings.last, timing, "the numbers wait for the next send")
        XCTAssertTrue(try store.pendingActions().isEmpty)
        requester.stop(sessionID: 11, agentID: nil)
    }

    func testAStaleStopDoesNotKillTheSuccessor() async throws {
        for (first, second) in [(nil, "b"), ("b", nil)] as [(String?, String?)] {
            let spy = Spy()
            let requester = requester(spy)
            requester.start(sessionID: 11, agentID: first)
            requester.start(sessionID: 11, agentID: second)
            try await poll({ spy.sent.count == 2 }, "no requests")
            requester.stop(sessionID: 11, agentID: first)
            spy.tick?.yield()
            try await poll({ spy.sent.count == 3 }, "the stale stop killed the running loop")
            XCTAssertEqual(spy.sent.last, "11/\(second ?? "-")/-")
            requester.stop(sessionID: 11, agentID: second)
        }
    }

    func testReopeningAnExpiredChatAsksAgain() async throws {
        let spy = Spy()
        var releases: [CheckedContinuation<Void, Never>] = []
        let model = SessionChatViewModel(
            sessionID: 17, agentID: nil, store: try await demoStore(), requester: requester(spy),
            sleep: { _ in await withCheckedContinuation { releases.append($0) } } // swiftlint:disable:this trailing_closure
        )
        model.appeared()
        try await poll({ releases.count == 1 }, "the wait never began")
        releases[0].resume()
        try await poll({ model.waitingTooLong }, "never waited too long")
        model.disappeared()
        model.appeared()
        XCTAssertFalse(model.waitingTooLong, "back to Asking your tower…")
        try await poll({ releases.count == 2 }, "the wait did not restart")
        model.disappeared()
        releases[1].resume()
    }

    func testStopsOnDisappear() async throws {
        let spy = Spy()
        let model = SessionChatViewModel(sessionID: 11, agentID: nil, store: try TestPhone.replica(), requester: requester(spy))
        model.appeared()
        try await poll({ spy.sent.count == 1 }, "no request on appear")
        model.disappeared()
        for await _ in spy.ended.stream { break }
        guard case .terminated = spy.tick?.yield() else {
            return XCTFail("the requests still listen for ticks after disappear")
        }
        XCTAssertEqual(spy.sent.count, 1, "a tick after disappear sends nothing")
    }

    func testShowsAskingThenWaitingTooLong() async throws {
        let spy = Spy()
        var release: CheckedContinuation<Void, Never>?
        let model = SessionChatViewModel(
            sessionID: 17, agentID: nil, store: try await demoStore(), requester: requester(spy),
            sleep: { _ in await withCheckedContinuation { release = $0 } } // swiftlint:disable:this trailing_closure
        )
        model.appeared()
        try await poll({ release != nil }, "the wait never began")
        XCTAssertNil(model.chat, "no record for session 17")
        XCTAssertFalse(model.waitingTooLong, "Asking your tower… until the limit")
        XCTAssertEqual(SessionChatText.asking, "Asking your tower…")
        release?.resume()
        try await poll({ model.waitingTooLong }, "never waited too long")
        XCTAssertEqual(SessionChatText.tooLong, "Your tower has not sent this chat yet. Is it awake?")
        model.disappeared()
    }

    func testTheDemoChatArrivesAndClearsTheWait() async throws {
        let model = SessionChatViewModel(
            sessionID: 11, agentID: nil, store: try await demoStore(), requester: requester(Spy()),
            sleep: { _ in } // swiftlint:disable:this trailing_closure
        )
        model.appeared()
        try await poll({ model.chat != nil }, "the demo chat never arrived")
        XCTAssertFalse(model.waitingTooLong)
        XCTAssertEqual(model.chat?.entries.map(\.kind.rawValue), ["owner", "agent", "ask_answer", "subagent", "agent"])
        model.disappeared()
    }

    func testSubagentRowPushesSubagentRoute() throws {
        let chat = try demoChat()
        let subagent = try XCTUnwrap(chat.entries.first { $0.kind == .subagent }?.subagent)
        let route = try XCTUnwrap(SessionChatEntryRow.route(for: subagent, sessionID: chat.sessionID))
        XCTAssertEqual(route, SessionChatRoute(sessionID: 11, agentID: "demo-1", toolUseID: "toolu_demo1"))
        XCTAssertEqual(SessionChat.recordName(sessionID: route.sessionID, agentID: route.agentID), "session_chat-11-demo-1")
        for (agent, tool) in [("", "toolu_demo1"), ("demo-1", ""), ("", "")] {
            let incomplete = SessionChat.Entry.Subagent(agentID: agent, toolUseID: tool, type: "Explore", description: "d", status: "running")
            XCTAssertNil(SessionChatEntryRow.route(for: incomplete, sessionID: 11), "no route without both ids")
        }
    }

    func testTheChatGoingAwayStartsThePatienceTimerAgain() async throws {
        let store = try await demoStore()
        var releases: [CheckedContinuation<Void, Never>] = []
        let model = SessionChatViewModel(
            sessionID: 11, agentID: nil, store: store, requester: requester(Spy()),
            sleep: { _ in await withCheckedContinuation { releases.append($0) } } // swiftlint:disable:this trailing_closure
        )
        model.appeared()
        try await poll({ model.chat != nil }, "the demo chat never arrived")
        XCTAssertFalse(model.waitingTooLong)
        // No kept copy to fall back to (a re-link with new keys drops it).
        try await store.dropKept("session_chat-11")
        let wireName = try await store.reader.read {
            try String.fetchOne($0, sql: "SELECT record_name FROM slice_records WHERE plain_name = 'session_chat-11'")
        }
        // A wait begun before the chat arrived may be in the list already: the new timer is the one past it.
        let waitsBefore = releases.count
        let batch = CloudChangeBatch(changed: [], deletedRecordNames: [try XCTUnwrap(wireName)], newToken: CloudChangeToken(value: Int.max / 2))
        XCTAssertTrue(try store.apply(batch))
        try await poll({ model.chat == nil }, "the chat stayed")
        try await poll({ releases.count > waitsBefore }, "no patience timer after the chat went away")
        releases.forEach { $0.resume() }
        try await poll({ model.waitingTooLong }, "never waited too long")
        model.disappeared()
    }

    func testKeptCopyShowsAtOnceTheReplicaRowReplacesIt() async throws {
        let demo = try await DemoReplica.make(self, now: now)
        try await demo.deleteChat("session_chat-11")
        let record = try await demo.store.reader.read { try demo.store.payload(forRecordName: "session_chat-11", from: $0) }
        XCTAssertNil(record, "only the kept copy is left")
        let spy = Spy()
        var releases: [CheckedContinuation<Void, Never>] = []
        let model = SessionChatViewModel(
            sessionID: 11, agentID: nil, store: demo.store, requester: requester(spy),
            sleep: { _ in await withCheckedContinuation { releases.append($0) } } // swiftlint:disable:this trailing_closure
        )
        model.appeared()
        try await pollBounded({ model.chat != nil }, "the kept copy never showed")
        let keptAt = try XCTUnwrap(model.keptAt, "shown as the kept copy")
        XCTAssertLessThanOrEqual(keptAt, Date(), "as of the hub's write, capped at the phone's clock")
        XCTAssertEqual(model.chat?.entries.map(\.id), ["e1", "e2", "e3", "e4", "e5"])
        XCTAssertFalse(model.waitingTooLong)
        try await pollBounded({ spy.sent == ["11/-/-"] }, "the request goes out as without a kept copy")

        try await demo.resendChat(now: now)
        try await pollBounded({ model.keptAt == nil }, "the record never replaced the kept copy")
        XCTAssertEqual(model.chat?.entries.map(\.id), ["e1", "e2", "e3", "e4", "e5", "e6"], "the record wins")
        model.disappeared()
        releases.forEach { $0.resume() }
    }

    func testRecordDeletedUnderAnOpenScreenKeepsTheKeptCopy() async throws {
        let demo = try await DemoReplica.make(self, now: now)
        var releases: [CheckedContinuation<Void, Never>] = []
        // Only the record's waits count: a kept copy on screen also sleeps until it ages out.
        var recordWaits = 0
        let model = SessionChatViewModel(
            sessionID: 11, agentID: nil, store: demo.store, requester: requester(Spy()),
            sleep: { interval in // swiftlint:disable:this trailing_closure
                if interval == SessionChatViewModel.waitLimit { recordWaits += 1 }
                await withCheckedContinuation { releases.append($0) }
            }
        )
        model.appeared()
        try await pollBounded({ model.chat != nil }, "the demo chat never arrived")
        XCTAssertNil(model.keptAt, "the record itself")
        let waitsBefore = recordWaits
        try await demo.deleteChat("session_chat-11")
        try await pollBounded({ model.keptAt != nil }, "the screen did not fall back to the kept copy")
        XCTAssertEqual(model.chat?.entries.map(\.id), ["e1", "e2", "e3", "e4", "e5"], "not blanked")
        try await pollBounded({ recordWaits > waitsBefore }, "the wait for the record did not restart")
        XCTAssertFalse(model.waitingTooLong)
        model.disappeared()
        releases.forEach { $0.resume() }
    }

    func testTheWaitForTheRecordRunsUnderAKeptCopy() async throws {
        let demo = try await DemoReplica.make(self, now: now)
        try await demo.deleteChat("session_chat-11")
        var releases: [CheckedContinuation<Void, Never>] = []
        let model = SessionChatViewModel(
            sessionID: 11, agentID: nil, store: demo.store, requester: requester(Spy()),
            sleep: { _ in await withCheckedContinuation { releases.append($0) } } // swiftlint:disable:this trailing_closure
        )
        model.appeared()
        try await pollBounded({ model.keptAt != nil && !releases.isEmpty }, "no kept copy, or no wait for the record")
        releases.forEach { $0.resume() }
        releases = []
        try await pollBounded({ model.waitingTooLong }, "a kept copy hid that the tower is not answering")
        XCTAssertNotNil(model.keptAt, "the kept chat stays on screen beside the hint")
        XCTAssertEqual(model.chat?.entries.count, 5)

        try await demo.resendChat(now: now)
        try await pollBounded({ model.keptAt == nil }, "the record never arrived")
        XCTAssertFalse(model.waitingTooLong, "the record clears the hint")
        model.disappeared()
        releases.forEach { $0.resume() }
    }

    func testAKeptCopyThatNoLongerOpensIsDroppedAndTheScreenWaits() async throws {
        let demo = try await DemoReplica.make(self, now: now)
        try await demo.deleteChat("session_chat-11")
        // Keys rotated: the kept envelope no longer opens.
        let writer = try XCTUnwrap(demo.store.reader as? any DatabaseWriter)
        try await writer.write { db in
            try db.execute(sql: "UPDATE kept_chats SET envelope = X'00' || substr(envelope, 2) WHERE record_name = 'session_chat-11'")
        }
        var releases: [CheckedContinuation<Void, Never>] = []
        let model = SessionChatViewModel(
            sessionID: 11, agentID: nil, store: demo.store, requester: requester(Spy()),
            sleep: { _ in await withCheckedContinuation { releases.append($0) } } // swiftlint:disable:this trailing_closure
        )
        model.appeared()
        let store = demo.store
        let keptRows: () -> Int? = {
            try? store.reader.read { try Int.fetchOne($0, sql: "SELECT COUNT(*) FROM kept_chats WHERE record_name = 'session_chat-11'") }
        }
        try await pollBounded({ keptRows() == 0 }, "the unopenable kept row was not dropped")
        XCTAssertNil(model.chat, "nothing to show")
        XCTAssertNil(model.keptAt)
        // The wait still runs once the copy is gone: released, the screen says the tower is silent.
        try await pollBounded({ !releases.isEmpty }, "no wait for the record")
        releases.forEach { $0.resume() }
        releases = []
        try await pollBounded({ model.waitingTooLong }, "the screen did not wait for the record after the drop")
        XCTAssertNil(model.chat)
        model.disappeared()
        releases.forEach { $0.resume() }
    }

    func testAWriteOfAnotherKindDoesNotOpenTheKeptEnvelopeAgain() async throws {
        let opener = try SpyOpener()
        let demo = try await DemoReplica.make(self, now: now, opener: opener)
        try await demo.deleteChat("session_chat-11")
        let name = "session_chat-11"
        let wire = try XCTUnwrap(try demo.store.keptWireName(name))
        let cache = ReplicaDecodeCache()
        let store = demo.store
        let shown: () throws -> SessionChatViewModel.ShownChat = {
            try store.reader.read { try SessionChatViewModel.readShown(recordName: name, from: $0, store: store, cache: cache) }
        }
        // The index pass opened the record under the same wire name: count from here.
        let indexed = opener.opens(of: wire)
        let first = try shown()
        XCTAssertEqual(first.chat?.entries.count, 5, "the kept copy")
        XCTAssertEqual(opener.opens(of: wire), indexed + 1)
        // A record of another kind (not a chat) is written: the chat kind's stamp holds.
        let other = try XCTUnwrap(try DemoSeed.records(now: now).first { $0.kind != SliceKind.sessionChat.rawValue })
        let otherKind = try XCTUnwrap(SliceKind(rawValue: other.kind))
        let kindVersion: () throws -> Int64? = { try store.reader.read { try store.kindVersions([otherKind], from: $0)[otherKind] } }
        let before = try kindVersion()
        try await demo.hub.save([other])
        try await demo.sync()
        XCTAssertNotEqual(try kindVersion(), before, "the other kind's write reached the replica")
        XCTAssertEqual(try shown(), first, "still the kept copy")
        XCTAssertEqual(opener.opens(of: wire), indexed + 1, "the kept envelope was opened again")
    }

    func testAKeptCopyWhoseKeysWereDroppedGoesAtTheNextChatWrite() async throws {
        let opener = try SpyOpener()
        let demo = try await DemoReplica.make(self, now: now, opener: opener)
        try await demo.deleteChat("session_chat-11")
        let wire = try XCTUnwrap(try demo.store.keptWireName("session_chat-11"))
        var releases: [CheckedContinuation<Void, Never>] = []
        let model = SessionChatViewModel(
            sessionID: 11, agentID: nil, store: demo.store, requester: requester(Spy()),
            sleep: { _ in await withCheckedContinuation { releases.append($0) } } // swiftlint:disable:this trailing_closure
        )
        model.appeared()
        try await pollBounded({ model.keptAt != nil }, "the kept copy never showed")
        // A keybox merge drops the copy's epoch: no row changes, so nothing is read yet (as for a record).
        opener.dropKeys(of: wire)
        let opened = opener.opens(of: wire)
        // The next chat write re-reads it as the record would be re-read; it no longer opens and is dropped.
        try await demo.hub.save([DemoSeed.record(kind: .sessionChat, id: 10, json: DemoSeed.workingChatPayload(now: now), modifiedAt: now)])
        try await demo.sync()
        try await pollBounded({ model.chat == nil }, "the screen still shows a copy its keys no longer open")
        XCTAssertGreaterThan(opener.opens(of: wire), opened)
        let store = demo.store
        try await pollBounded({ (try? store.keptWireName("session_chat-11")) == .some(nil) }, "the copy was not dropped")
        model.disappeared()
        releases.forEach { $0.resume() }
    }

    // MARK: - Final review fix wave

    /// With no fuller kept copy, the partial tail shows, and its earlier line says the rest is loading.
    func testAPartialRecordWithoutAFullerCopySaysLoading() async throws {
        let demo = try await DemoReplica.make(self, now: now)
        try await demo.sendPartialChat(now: now)
        var releases: [CheckedContinuation<Void, Never>] = []
        let model = SessionChatViewModel(
            sessionID: 11, agentID: nil, store: demo.store, requester: requester(Spy()),
            sleep: { _ in await withCheckedContinuation { releases.append($0) } } // swiftlint:disable:this trailing_closure
        )
        model.appeared()
        try await pollBounded({ model.chat?.partial == true }, "the tail never showed")
        XCTAssertNil(model.keptAt)
        XCTAssertEqual(model.earlierText, "Loading earlier messages…")
        // The kept copy is now that tail: shown on its own, it says the same.
        try await demo.deleteChat("session_chat-11")
        try await pollBounded({ model.keptAt != nil }, "no kept copy after the record went")
        XCTAssertEqual(model.chat?.partial, true)
        XCTAssertEqual(model.earlierText, "Loading earlier messages…")
        model.disappeared()
        releases.forEach { $0.resume() }
    }

    func testEarlierLineOfAPartialChat() {
        XCTAssertEqual(SessionChatViewModel.earlierText(12, partial: true), "Loading earlier messages…")
        XCTAssertNil(SessionChatViewModel.earlierText(0, partial: true))
    }

    /// A record that is in the replica but does not open (a newer format) reads as absent: the kept copy shows
    /// instead of the screen retrying the read.
    func testAnUnreadableRecordFallsBackToTheKeptCopy() async throws {
        let demo = try await DemoReplica.make(self, now: now)
        let writer = try XCTUnwrap(demo.store.reader as? any DatabaseWriter)
        try await writer.write { db in
            try db.execute(sql: "UPDATE slice_records SET payload = X'00' || substr(payload, 2) WHERE plain_name = 'session_chat-11'")
        }
        var releases: [CheckedContinuation<Void, Never>] = []
        let model = SessionChatViewModel(
            sessionID: 11, agentID: nil, store: demo.store, requester: requester(Spy()),
            sleep: { _ in await withCheckedContinuation { releases.append($0) } } // swiftlint:disable:this trailing_closure
        )
        model.appeared()
        try await pollBounded({ model.keptAt != nil }, "the unreadable record hid the kept copy")
        XCTAssertEqual(model.chat?.entries.map(\.id), ["e1", "e2", "e3", "e4", "e5"])
        XCTAssertFalse(model.waitingForKeys)
        model.disappeared()
        releases.forEach { $0.resume() }
    }

    /// A kept copy on screen goes once it passes the age limit: one recheck at `keptAt + maxAge`.
    func testAKeptCopyOnScreenGoesWhenItAgesOut() async throws {
        let clock = MutableClock()
        let demo = try await DemoReplica.make(self, now: now) { clock.now }
        try await demo.deleteChat("session_chat-11")
        var releases: [CheckedContinuation<Void, Never>] = []
        var intervals: [TimeInterval] = []
        let model = SessionChatViewModel(
            sessionID: 11, agentID: nil, store: demo.store, requester: requester(Spy()),
            sleep: { interval in // swiftlint:disable:this trailing_closure
                intervals.append(interval)
                await withCheckedContinuation { releases.append($0) }
            }
        )
        model.appeared()
        try await pollBounded({ model.keptAt != nil }, "the kept copy never showed")
        try await pollBounded({ intervals.contains { $0 > SessionChatViewModel.waitLimit } }, "no recheck at the age limit")
        XCTAssertEqual(intervals.filter { $0 > SessionChatViewModel.waitLimit }.count, 1, "one recheck per copy")
        XCTAssertGreaterThan(try XCTUnwrap(intervals.max()), KeptChats.maxAge - 3_600, "scheduled at keptAt + maxAge")

        clock.advance(KeptChats.maxAge + 1)
        releases.forEach { $0.resume() }
        releases = []
        try await pollBounded({ model.chat == nil && model.keptAt == nil }, "an aged kept copy stayed on screen")
        model.disappeared()
        releases.forEach { $0.resume() }
    }

    /// A recheck that finds the copy still inside its limit (the clock moved back) leaves it and arms one more.
    func testARecheckThatKeepsTheCopyArmsAnother() async throws {
        let demo = try await DemoReplica.make(self, now: now)
        try await demo.deleteChat("session_chat-11")
        var releases: [CheckedContinuation<Void, Never>] = []
        var rechecks = 0
        let model = SessionChatViewModel(
            sessionID: 11, agentID: nil, store: demo.store, requester: requester(Spy()),
            sleep: { interval in // swiftlint:disable:this trailing_closure
                if interval > SessionChatViewModel.waitLimit { rechecks += 1 }
                await withCheckedContinuation { releases.append($0) }
            }
        )
        model.appeared()
        try await pollBounded({ model.keptAt != nil && rechecks == 1 }, "no recheck armed")
        releases.forEach { $0.resume() }
        releases = []
        try await pollBounded({ rechecks == 2 }, "the recheck did not arm another")
        XCTAssertNotNil(model.keptAt, "the copy stays")
        model.disappeared()
        releases.forEach { $0.resume() }
    }

    func testKeptCaptionReadsAsOf() {
        let now = Date()
        XCTAssertEqual(SessionChatText.keptAsOf(now.addingTimeInterval(-720), now: now), "as of 12 min ago")
    }

    func testSentLineKeepsItsBubbleUntilTheFeedShowsIt() async throws {
        let store = try await demoStore()
        var releases: [CheckedContinuation<Void, Never>] = []
        let model = SessionChatViewModel(
            sessionID: 11, agentID: nil, store: store, requester: requester(Spy()),
            sleep: { _ in await withCheckedContinuation { releases.append($0) } } // swiftlint:disable:this trailing_closure
        )
        model.appeared()
        try await poll({ model.chat != nil }, "the demo chat never arrived")
        let future = Date().addingTimeInterval(3_600) // after every demo entry
        let line = SessionChatViewModel.Outgoing(id: "a1", text: "Please also run the linter.", sentAt: future)
        model.noteOutgoing([line])
        XCTAssertTrue(model.sentLines.isEmpty, "still in the outbox: the pending bubble shows it")
        model.noteOutgoing([])
        XCTAssertEqual(model.sentLines.map(\.text), ["Please also run the linter."], "applied: the bubble stays")
        let entry = SessionChat.Entry(id: "x", kind: .owner, at: future.addingTimeInterval(5), text: "Please also run the linter.")
        let old = SessionChat.Entry(id: "y", kind: .owner, at: future.addingTimeInterval(-5), text: "Please also run the linter.")
        XCTAssertFalse(model.sentLines[0].isShown(in: SessionChat(sessionID: 11, live: true, entries: [old])), "an older identical line is not it")
        XCTAssertTrue(model.sentLines[0].isShown(in: SessionChat(sessionID: 11, live: true, entries: [entry])))
        try await poll({ releases.count == 2 }, "no 90 s timer next to the patience timer")
        releases.forEach { $0.resume() }
        try await poll({ model.sentLines.isEmpty }, "the bubble outlived 90 s")
        let failed = SessionChatViewModel.Outgoing(id: "a2", text: "x", sentAt: future, failed: true)
        model.noteOutgoing([failed])
        model.noteOutgoing([])
        XCTAssertTrue(model.sentLines.isEmpty, "a failed line that was dismissed leaves no bubble")
        model.disappeared()
    }

    func testEarlierMessagesLine() {
        XCTAssertNil(SessionChatViewModel.earlierText(0))
        XCTAssertEqual(SessionChatViewModel.earlierText(12), "12 earlier messages — open on the tower")
        XCTAssertEqual(SessionChatViewModel.earlierText(1), "1 earlier message — open on the tower")
    }

    // MARK: - Partial tail joined with the kept copy

    /// A cold open's partial tail shows at once under the kept copy's older entries, with no "as of" line, until the
    /// full chat; the open counts the tail's arrival, and the wait for the record ends with it.
    func testAPartialRecordJoinsTheFullerKeptCopyUntilTheFullChat() async throws {
        let demo = try await DemoReplica.make(self, now: now)
        try await demo.deleteChat("session_chat-11")
        var releases: [CheckedContinuation<Void, Never>] = []
        let chatRequester = requester(Spy())
        let model = SessionChatViewModel(
            sessionID: 11, agentID: nil, store: demo.store, requester: chatRequester,
            sleep: { _ in await withCheckedContinuation { releases.append($0) } } // swiftlint:disable:this trailing_closure
        )
        model.appeared()
        try await pollBounded({ model.keptAt != nil }, "the kept copy never showed")
        model.newestBubbleAppeared()

        try await demo.sendPartialChat(now: now, text: "All tests are green.")
        try await pollBounded({ chatRequester.timings.last != nil }, "the tail's arrival did not finish the open")
        XCTAssertEqual(chatRequester.timings.last?.source, .kept)
        XCTAssertNotNil(chatRequester.timings.last?.tapToRecordMs, "the tail counts as the record's arrival")
        XCTAssertNil(model.keptAt, "the end of the chat is fresh")
        XCTAssertEqual(model.chat?.entries.map(\.id), ["e1", "e2", "e3", "e4", "e5"], "the kept entries stand above the tail")
        XCTAssertEqual(model.chat?.entries.last?.text, "All tests are green.", "the tail's version of the shared entry")
        XCTAssertEqual(model.earlierText, SessionChatViewModel.loadingEarlierText, "the top is not final yet")
        releases.forEach { $0.resume() }
        releases = []
        try await Task.yield()
        XCTAssertFalse(model.waitingTooLong, "the tower answered with the tail")

        try await demo.resendChat(now: now)
        try await pollBounded({ model.chat?.partial == false }, "the full chat never replaced the joined view")
        XCTAssertNil(model.keptAt)
        XCTAssertEqual(model.chat?.entries.map(\.id), ["e1", "e2", "e3", "e4", "e5", "e6"])
        XCTAssertNil(model.earlierText)
        model.disappeared()
        releases.forEach { $0.resume() }
    }

    /// The kept copy joined with a partial record ages out while the tail's own kept row is still young: the
    /// borrowed copy's age decides, the recheck shows the partial record alone.
    func testAJoinedKeptCopyAgesOutToThePartialRecord() async throws {
        let clock = MutableClock()
        let demo = try await DemoReplica.make(self, now: now) { clock.now }
        try await demo.deleteChat("session_chat-11")
        var releases: [CheckedContinuation<Void, Never>] = []
        let chatRequester = requester(Spy())
        let model = SessionChatViewModel(
            sessionID: 11, agentID: nil, store: demo.store, requester: chatRequester,
            sleep: { _ in await withCheckedContinuation { releases.append($0) } } // swiftlint:disable:this trailing_closure
        )
        model.appeared()
        try await pollBounded({ model.keptAt != nil }, "the kept copy never showed")
        model.newestBubbleAppeared()
        // The tail comes a day before the shown copy's limit, so its own kept row is fresh when that copy ages out.
        clock.advance(KeptChats.maxAge - 86_400)
        try await demo.sendPartialChat(now: now, savedAt: clock.now)
        try await pollBounded({ chatRequester.timings.last != nil }, "the tail never arrived")
        XCTAssertNil(model.keptAt)
        XCTAssertEqual(model.chat?.entries.map(\.id), ["e1", "e2", "e3", "e4", "e5"], "joined above the tail")
        XCTAssertEqual(model.chat?.partial, true)

        clock.advance(86_400 + 1)
        let store = demo.store
        let stamp = try await store.reader.read { try store.keptChatStamp(recordName: "session_chat-11", from: $0) }
        XCTAssertNotNil(stamp, "the tail's kept row is still inside the limit")
        releases.forEach { $0.resume() }
        releases = []
        try await pollBounded({ model.chat?.entries.count == 1 }, "the aged entries stayed above the tail")
        XCTAssertNil(model.keptAt)
        XCTAssertEqual(model.chat?.partial, true, "the partial record shows")
        XCTAssertEqual(model.chat?.entries.map(\.id), ["e5"])
        model.disappeared()
        releases.forEach { $0.resume() }
    }

    /// The kept rows wiped (the hub frozen) while a copy is joined with a partial record: its entries leave the screen.
    func testAWipeRemovesTheJoinedKeptHistory() async throws {
        let demo = try await DemoReplica.make(self, now: now)
        try await demo.deleteChat("session_chat-11")
        var releases: [CheckedContinuation<Void, Never>] = []
        let chatRequester = requester(Spy())
        let model = SessionChatViewModel(
            sessionID: 11, agentID: nil, store: demo.store, requester: chatRequester,
            sleep: { _ in await withCheckedContinuation { releases.append($0) } } // swiftlint:disable:this trailing_closure
        )
        model.appeared()
        try await pollBounded({ model.keptAt != nil }, "the kept copy never showed")
        model.newestBubbleAppeared()
        try await demo.sendPartialChat(now: now)
        try await pollBounded({ chatRequester.timings.last != nil }, "the tail never arrived")
        XCTAssertNil(model.keptAt)
        XCTAssertEqual(model.chat?.entries.map(\.id), ["e1", "e2", "e3", "e4", "e5"], "joined above the tail")

        try demo.store.dropAllKeptChats()
        try await pollBounded({ model.chat?.entries.count == 1 }, "the wipe left the kept dialog on screen")
        XCTAssertNil(model.keptAt)
        XCTAssertEqual(model.chat?.entries.map(\.id), ["e5"])
        model.disappeared()
        releases.forEach { $0.resume() }
    }

    /// The agent wrote more than a tail since the kept copy: nothing joins them, the tail shows alone.
    func testAPartialRecordOverAGapShowsTheTailAlone() async throws {
        let demo = try await DemoReplica.make(self, now: now)
        try await demo.deleteChat("session_chat-11")
        var releases: [CheckedContinuation<Void, Never>] = []
        let model = SessionChatViewModel(
            sessionID: 11, agentID: nil, store: demo.store, requester: requester(Spy()),
            sleep: { _ in await withCheckedContinuation { releases.append($0) } } // swiftlint:disable:this trailing_closure
        )
        model.appeared()
        try await pollBounded({ model.keptAt != nil }, "the kept copy never showed")

        try await demo.sendPartialChatAfterAGap(now: now)
        try await pollBounded({ model.keptAt == nil }, "the tail never replaced the kept copy")
        XCTAssertEqual(model.chat?.entries.map(\.id), ["e8", "e9"])
        XCTAssertEqual(model.earlierText, SessionChatViewModel.loadingEarlierText)
        model.disappeared()
        releases.forEach { $0.resume() }
    }

    /// The full chat never comes: the joined entries stay through other writes, and the next tail joins them too.
    func testAJoinedViewStaysWithoutTheFullChat() async throws {
        let demo = try await DemoReplica.make(self, now: now)
        try await demo.deleteChat("session_chat-11")
        var releases: [CheckedContinuation<Void, Never>] = []
        var rechecks = 0
        let model = SessionChatViewModel(
            sessionID: 11, agentID: nil, store: demo.store, requester: requester(Spy()),
            sleep: { interval in // swiftlint:disable:this trailing_closure
                if interval > SessionChatViewModel.waitLimit { rechecks += 1 }
                await withCheckedContinuation { releases.append($0) }
            }
        )
        model.appeared()
        try await pollBounded({ model.keptAt != nil }, "the kept copy never showed")
        try await demo.sendPartialChat(now: now)
        try await pollBounded({ model.chat?.partial == true && model.keptAt == nil }, "the tail never showed")
        let joined = ["e1", "e2", "e3", "e4", "e5"]
        XCTAssertEqual(model.chat?.entries.map(\.id), joined)

        // Another chat, and a record of another kind.
        try await demo.hub.save([DemoSeed.record(kind: .sessionChat, id: 10, json: DemoSeed.workingChatPayload(now: now), modifiedAt: now)])
        try await demo.sync()
        let other = try XCTUnwrap(try DemoSeed.records(now: now).first { $0.kind != SliceKind.sessionChat.rawValue })
        try await demo.hub.save([other])
        try await demo.sync()
        // This chat's next tail reaches the screen after them.
        try await demo.sendPartialChat(now: now, text: "Still running.")
        try await pollBounded({ model.chat?.entries.last?.text == "Still running." }, "the next tail never showed")
        XCTAssertEqual(model.chat?.entries.map(\.id), joined)
        XCTAssertNil(model.keptAt)

        // Back from a pushed screen the borrowed entries still have their age timer.
        model.disappeared()
        let armed = rechecks
        model.appeared()
        try await pollBounded({ rechecks > armed }, "no recheck of the borrowed entries' age")
        XCTAssertEqual(model.chat?.entries.map(\.id), joined)
        model.disappeared()
        releases.forEach { $0.resume() }
    }

    /// The tail is on screen first: a kept row that comes later (its indexing was behind) is not joined with it. That
    /// row is newer than every tail here, so no tail takes its place and the whole copy is there to be read.
    func testAKeptCopyReadAfterTheTailDoesNotJoin() async throws {
        let demo = try await DemoReplica.make(self, now: now)
        let name = "session_chat-11"
        let writer = try XCTUnwrap(demo.store.reader as? any DatabaseWriter)
        let full = try await writer.read { db in
            try XCTUnwrap(try Row.fetchOne(db, sql: "SELECT * FROM kept_chats WHERE record_name = ?", arguments: [name]))
        }
        let seq: Int64 = try XCTUnwrap(full["seq"]) + 1_000_000
        try await demo.sendPartialChat(now: now)
        var releases: [CheckedContinuation<Void, Never>] = []
        let model = SessionChatViewModel(
            sessionID: 11, agentID: nil, store: demo.store, requester: requester(Spy()),
            sleep: { _ in await withCheckedContinuation { releases.append($0) } } // swiftlint:disable:this trailing_closure
        )
        model.appeared()
        try await pollBounded({ model.chat?.partial == true }, "the tail never showed")
        XCTAssertEqual(model.chat?.entries.map(\.id), ["e5"])

        try await writer.write { db in
            try db.execute(
                sql: "INSERT OR REPLACE INTO kept_chats (record_name, wire_name, envelope, epoch, seq, kept_at) VALUES (?, ?, ?, ?, ?, ?)",
                arguments: [name, full["wire_name"], full["envelope"], full["epoch"], seq, full["kept_at"]])
        }
        // The next tail reaches the screen after that read.
        try await demo.sendPartialChat(now: now, text: "Still running.")
        try await pollBounded({ model.chat?.entries.last?.text == "Still running." }, "the next tail never showed")
        let store = demo.store
        let stamp = try await store.reader.read { try store.keptChatStamp(recordName: name, from: $0) }
        XCTAssertEqual(stamp?.seq, seq, "the whole kept copy is still there to join")
        XCTAssertEqual(model.chat?.entries.map(\.id), ["e5"], "the record alone")
        XCTAssertNil(model.keptAt)
        model.disappeared()
        releases.forEach { $0.resume() }
    }

    /// The agent wrote more than a tail since the joined one: the borrowed entries go, the new tail shows alone.
    func testAGapAfterAJoinTakesTheBorrowedEntriesAway() async throws {
        let demo = try await DemoReplica.make(self, now: now)
        try await demo.deleteChat("session_chat-11")
        var releases: [CheckedContinuation<Void, Never>] = []
        let model = SessionChatViewModel(
            sessionID: 11, agentID: nil, store: demo.store, requester: requester(Spy()),
            sleep: { _ in await withCheckedContinuation { releases.append($0) } } // swiftlint:disable:this trailing_closure
        )
        model.appeared()
        try await pollBounded({ model.keptAt != nil }, "the kept copy never showed")
        try await demo.sendPartialChat(now: now)
        try await pollBounded({ model.chat?.partial == true && model.keptAt == nil }, "the tail never showed")
        XCTAssertEqual(model.chat?.entries.map(\.id), ["e1", "e2", "e3", "e4", "e5"], "joined above the tail")
        XCTAssertTrue(model.showsKeptEntries)

        try await demo.sendPartialChatAfterAGap(now: now)
        try await pollBounded({ model.chat?.entries.last?.id == "e9" }, "the next tail never showed")
        XCTAssertEqual(model.chat?.entries.map(\.id), ["e8", "e9"])
        XCTAssertFalse(model.showsKeptEntries, "nothing on screen is the kept copy's")
        XCTAssertNil(model.keptAt)
        model.disappeared()
        releases.forEach { $0.resume() }
    }

    /// The next tail starts later than the joined one: every entry stays, once, and the borrowed ones still go by the
    /// first kept copy's age, though the kept row is the tails' by then.
    func testATailFurtherOnJoinsTheJoinedView() async throws {
        let clock = MutableClock()
        let demo = try await DemoReplica.make(self, now: now) { clock.now }
        try await demo.deleteChat("session_chat-11")
        var releases: [CheckedContinuation<Void, Never>] = []
        var rechecks = 0
        let model = SessionChatViewModel(
            sessionID: 11, agentID: nil, store: demo.store, requester: requester(Spy()),
            sleep: { interval in // swiftlint:disable:this trailing_closure
                if interval > SessionChatViewModel.waitLimit { rechecks += 1 }
                await withCheckedContinuation { releases.append($0) }
            }
        )
        model.appeared()
        try await pollBounded({ model.keptAt != nil && rechecks == 1 }, "the kept copy never showed")
        clock.advance(86_400)
        try await demo.sendPartialChat(now: now, last: 2, savedAt: clock.now)
        try await pollBounded({ model.chat?.partial == true && model.keptAt == nil }, "the tail never showed")
        XCTAssertEqual(model.chat?.entries.map(\.id), ["e1", "e2", "e3", "e4", "e5"])

        clock.advance(86_400)
        try await demo.sendPartialChat(now: now, last: 2, isLonger: true, savedAt: clock.now)
        try await pollBounded({ model.chat?.entries.last?.id == "e6" }, "the next tail never showed")
        XCTAssertEqual(model.chat?.entries.map(\.id), ["e1", "e2", "e3", "e4", "e5", "e6"])
        XCTAssertNil(model.keptAt)

        clock.advance(KeptChats.maxAge - 2 * 86_400 + 1)
        releases.forEach { $0.resume() }
        releases = []
        try await pollBounded({ model.chat?.entries.count == 2 }, "the borrowed entries outlived their copy")
        XCTAssertEqual(model.chat?.entries.map(\.id), ["e5", "e6"])
        XCTAssertEqual(rechecks, 1, "one recheck, at the kept copy's own limit")
        model.disappeared()
        releases.forEach { $0.resume() }
    }

    /// A borrowed "running" is as of the kept copy: no "N working" until the full chat says so.
    func testABorrowedRunningMarkerIsNotCountedAsWorking() async throws {
        let demo = try await DemoReplica.make(self, now: now)
        try await demo.resendChat(now: now, agentStatus: "running")
        try await demo.deleteChat("session_chat-11")
        var releases: [CheckedContinuation<Void, Never>] = []
        let model = SessionChatViewModel(
            sessionID: 11, agentID: nil, store: demo.store, requester: requester(Spy()),
            sleep: { _ in await withCheckedContinuation { releases.append($0) } } // swiftlint:disable:this trailing_closure
        )
        func badge() -> WorkchatAgents.Badge? {
            WorkchatAgents(entries: model.chat?.entries ?? [], sessionID: 11, isKept: model.showsKeptEntries).badge
        }
        model.appeared()
        try await pollBounded({ model.keptAt != nil }, "the kept copy never showed")
        XCTAssertEqual(badge(), .listed)
        // The tail is of a later read than the kept copy, so it has that copy's `e6` too.
        try await demo.sendPartialChat(now: now, isLonger: true)
        try await pollBounded({ model.chat?.partial == true && model.keptAt == nil }, "the tail never showed")
        XCTAssertEqual(model.chat?.entries.map(\.id), ["e1", "e2", "e3", "e4", "e5", "e6"], "the marker is borrowed")
        XCTAssertEqual(badge(), .listed)
        try await demo.resendChat(now: now, agentStatus: "running")
        try await pollBounded({ model.chat?.partial == false }, "the full chat never came")
        XCTAssertEqual(badge(), .working(1))
        model.disappeared()
        releases.forEach { $0.resume() }
    }

    /// `ids` as agent entries whose text names the copy they come from.
    private func chat(_ ids: [String], from copy: String, partial: Bool = false) -> SessionChat {
        SessionChat(
            sessionID: 11, live: true, entriesMore: partial ? 9 : 0, partial: partial,
            entries: ids.map { SessionChat.Entry(id: $0, kind: .agent, text: "\($0) \(copy)") })
    }

    func testJoinedTakesTheKeptEntriesBeforeTheTail() throws {
        let tail = chat(["c", "d", "e"], from: "tail", partial: true)
        let joined = try XCTUnwrap(SessionChatViewModel.joined(kept: chat(["a", "b", "c", "d"], from: "kept"), tail: tail))
        XCTAssertEqual(joined.entries.map(\.text), ["a kept", "b kept", "c tail", "d tail", "e tail"])
        XCTAssertTrue(joined.partial)
        XCTAssertEqual(joined.entriesMore, 9, "the rest of the record is the tail's")
    }

    func testJoinedOverAGapOrWithAnEmptyTailIsNil() {
        let kept = chat(["a", "b"], from: "kept")
        XCTAssertNil(SessionChatViewModel.joined(kept: kept, tail: chat(["x", "b"], from: "tail", partial: true)), "a gap")
        XCTAssertNil(SessionChatViewModel.joined(kept: kept, tail: chat([], from: "tail", partial: true)), "an empty tail")
        XCTAssertNil(SessionChatViewModel.joined(kept: chat([], from: "kept"), tail: chat(["b"], from: "tail", partial: true)))
    }

    /// An id alone is no proof: an older Codex names an entry by its place in a file, and a session has several files.
    func testJoinedNeedsTheSameEntryNotOnlyItsID() {
        func chat(_ first: SessionChat.Entry, _ last: SessionChat.Entry, partial: Bool = false) -> SessionChat {
            SessionChat(sessionID: 11, live: true, partial: partial, entries: [first, last])
        }
        let older = SessionChat.Entry(id: "L10", kind: .owner, at: now, text: "older")
        let shared = SessionChat.Entry(id: "L20", kind: .agent, at: now, text: "short")
        let next = SessionChat.Entry(id: "L30", kind: .agent, at: now, text: "next")
        func ids(_ tailFirst: SessionChat.Entry) -> [String]? {
            SessionChatViewModel.joined(kept: chat(older, shared), tail: chat(tailFirst, next, partial: true))?.entries.map(\.id)
        }
        XCTAssertEqual(ids(SessionChat.Entry(id: "L20", kind: .agent, at: now, text: "short, and longer now")), ["L10", "L20", "L30"])
        XCTAssertNil(ids(SessionChat.Entry(id: "L20", kind: .owner, at: now, text: "short")), "another kind")
        XCTAssertNil(ids(SessionChat.Entry(id: "L20", kind: .agent, at: now.addingTimeInterval(60), text: "short")), "another time")
    }

    /// `b` shares its id with the tail's first entry and is another one: a join would drop it and leave a hole.
    func testJoinedWithARepeatedIDOfAnotherEntryBehindItShowsTheTailAlone() {
        func entry(_ id: String, _ offset: TimeInterval, _ text: String) -> SessionChat.Entry {
            SessionChat.Entry(id: id, kind: .agent, at: now.addingTimeInterval(offset), text: text)
        }
        let kept = SessionChat(
            sessionID: 11, live: true,
            entries: [entry("L10", 0, "a"), entry("L20", 1, "b"), entry("L10", 2, "c"), entry("L20", 3, "d")])
        let tail = SessionChat(sessionID: 11, live: true, partial: true, entries: [entry("L20", 3, "d, longer"), entry("L30", 4, "e")])
        XCTAssertNil(SessionChatViewModel.joined(kept: kept, tail: tail))
    }

    /// Neither `x` is in the tail: keeping one of the two would leave a hole where the other was.
    func testJoinedWithTwoEntriesUnderOneIDAboveTheTailShowsTheTailAlone() {
        func entry(_ id: String, _ offset: TimeInterval) -> SessionChat.Entry {
            SessionChat.Entry(id: id, kind: .agent, at: now.addingTimeInterval(offset), text: id)
        }
        let kept = SessionChat(sessionID: 11, live: true, entries: [entry("x", 0), entry("x", 1), entry("c", 2)])
        let tail = SessionChat(sessionID: 11, live: true, partial: true, entries: [entry("c", 2)])
        XCTAssertNil(SessionChatViewModel.joined(kept: kept, tail: tail))
    }

    /// The tail takes the place of the kept copy's end, so that end has to be the tail's start, entry for entry: a
    /// match of one entry higher up would drop what stands after it.
    func testJoinedWhereTheKeptEndDoesNotLineUpWithTheTailIsNil() {
        func entry(_ id: String, _ offset: TimeInterval) -> SessionChat.Entry {
            SessionChat.Entry(id: id, kind: .agent, at: now.addingTimeInterval(offset), text: id)
        }
        let twin = SessionChat(sessionID: 11, live: true, entries: [entry("a", 0), entry("b", 0), entry("a", 1)])
        let tail = SessionChat(sessionID: 11, live: true, partial: true, entries: [entry("b", 0)])
        XCTAssertNil(SessionChatViewModel.joined(kept: twin, tail: tail), "a@1 would go")
        XCTAssertNil(
            SessionChatViewModel.joined(kept: chat(["a", "b", "c"], from: "kept"), tail: chat(["b", "x"], from: "tail", partial: true)),
            "c would go")
    }

    /// An entry's time may differ between reads (`joined`): the join is refused and the tail shows alone.
    func testATailWhoseEntryHasAnotherTimeShowsAlone() async throws {
        let demo = try await DemoReplica.make(self, now: now)
        try await demo.deleteChat("session_chat-11")
        let model = SessionChatViewModel(
            sessionID: 11, agentID: nil, store: demo.store, requester: requester(Spy()),
            sleep: { _ in await untilCancelled() } // swiftlint:disable:this trailing_closure
        )
        defer { model.disappeared() }
        model.appeared()
        try await pollBounded({ model.keptAt != nil }, "the kept copy never showed")

        try await demo.sendPartialChat(now: now.addingTimeInterval(60))
        try await pollBounded({ model.keptAt == nil }, "the tail never replaced the kept copy")
        XCTAssertEqual(model.chat?.entries.map(\.id), ["e5"])
        XCTAssertFalse(model.showsKeptEntries)
    }

    /// The controller's recorded decision for #4098: a tail that borrows nothing is shown as the record alone, so the
    /// next tail has no kept copy on screen to join, as on a tail-first open with none. That is a head trim, not a hole,
    /// and the full chat follows within the answer chase. The note is in the spec's P1 section.
    func testATailAfterOneThatBorrowedNothingShowsAlone() async throws {
        let demo = try await DemoReplica.make(self, now: now)
        try await demo.deleteChat("session_chat-11")
        let model = SessionChatViewModel(
            sessionID: 11, agentID: nil, store: demo.store, requester: requester(Spy()),
            sleep: { _ in await untilCancelled() } // swiftlint:disable:this trailing_closure
        )
        defer { model.disappeared() }
        model.appeared()
        try await pollBounded({ model.keptAt != nil }, "the kept copy never showed")
        XCTAssertEqual(model.chat?.entries.map(\.id), ["e1", "e2", "e3", "e4", "e5"])

        try await demo.sendPartialChat(now: now, last: 5)
        try await pollBounded({ model.chat?.partial == true && model.keptAt == nil }, "the tail never showed")
        XCTAssertEqual(model.chat?.entries.map(\.id), ["e1", "e2", "e3", "e4", "e5"])
        XCTAssertFalse(model.showsKeptEntries, "nothing borrowed")

        try await demo.sendPartialChat(now: now, last: 5, isLonger: true)
        try await pollBounded({ model.chat?.entries.last?.id == "e6" }, "the next tail never showed")
        XCTAssertEqual(model.chat?.entries.map(\.id), ["e2", "e3", "e4", "e5", "e6"])
        XCTAssertFalse(model.showsKeptEntries)
    }

    /// Ids the kept copy repeats give no second row, and the tail's version wins. The join is at the `c` that ends the
    /// kept copy, so `b` stays; the `c` above it is an exact repeat of the tail's and is dropped.
    func testJoinedShowsNoIDTwice() throws {
        let tail = chat(["c", "d"], from: "tail", partial: true)
        let twice = try XCTUnwrap(SessionChatViewModel.joined(kept: chat(["a", "c", "b", "c"], from: "kept"), tail: tail))
        XCTAssertEqual(twice.entries.map(\.text), ["a kept", "b kept", "c tail", "d tail"])
        let moved = try XCTUnwrap(SessionChatViewModel.joined(kept: chat(["d", "a", "a", "c"], from: "kept"), tail: tail))
        XCTAssertEqual(moved.entries.map(\.text), ["a kept", "c tail", "d tail"])
    }

    // MARK: - The composer follows the typing grant

    private func inputModel(typing: Bool) throws -> SessionInputModel {
        var snapshot = try demoSnapshot(now: now)
        snapshot.heartbeat = HeartbeatPayload(
            updatedAt: now, appVersion: "1.0", hubID: "hub", macName: "Acme Mac", flavor: .default,
            lastPublishAt: now, lastRelayAt: now, relayBacklog: 0, accounts: [],
            enabledAt: now, ownerUser: "_user", sharing: .none
        )
        let session = try mirror(TerminalSessionState.self, DemoSeed.JSON.session(11, workbench: DemoSeed.acmeID, [:]))
        let grant = DeviceGrant(
            deviceID: DemoSeed.device.deviceID, hubID: "hub", name: "Demo iPhone", scope: .private, linked: true,
            typingAllowed: typing, startSessionsAllowed: true
        )
        return SessionInputModel(session: session, snapshot: snapshot, grant: grant, typingRequested: true, delivered: nil, now: now)
    }

    func testComposerHiddenWithoutTypingGrant() throws {
        XCTAssertFalse(try inputModel(typing: false).showsBar)
    }

    func testComposerShownWithTypingGrant() throws {
        XCTAssertTrue(try inputModel(typing: true).showsBar)
    }

    private func demoChat() throws -> SessionChat {
        try mirror(SessionChat.self, DemoSeed.sessionChatPayload(now: now))
    }
}

/// Ticks a test hands out one at a time, counting how often the consumer asked for the next one: the n-th ask means
/// the consumer finished with the n-1 ticks before it.
private actor PulledTicks {
    private var pulls = 0
    private var queued = 0
    private var tickWaiter: CheckedContinuation<Void?, Never>?
    private var pullWaiters: [(id: UUID, count: Int, waiter: CheckedContinuation<Void, Never>)] = []

    /// The consumer's ask for the next tick; nil (the stream ends) when its task is cancelled.
    func pull() async -> Void? {
        pulls += 1
        let reached = pullWaiters.filter { $0.count <= pulls }
        pullWaiters.removeAll { $0.count <= pulls }
        reached.forEach { $0.waiter.resume() }
        if queued > 0 {
            queued -= 1
            return ()
        }
        return await withTaskCancellationHandler {
            await withCheckedContinuation { tickWaiter = $0 }
        } onCancel: {
            Task { await self.endWait() }
        }
    }

    func tick() {
        if let waiter = tickWaiter {
            tickWaiter = nil
            waiter.resume(returning: ())
        } else {
            queued += 1
        }
    }

    /// Returns once the consumer asked for its `count`-th tick, or fails the test after `deadline` (a regression
    /// that never asks fails instead of hanging the run).
    func untilPulls(_ count: Int, file: StaticString = #filePath, line: UInt = #line) async {
        guard pulls < count else { return }
        let id = UUID()
        let expiry = Task { [weak self] in
            do { try await Task.sleep(for: Self.deadline) } catch { return }
            await self?.expire(id, count: count, file: file, line: line)
        }
        await withCheckedContinuation { pullWaiters.append((id, count, $0)) }
        expiry.cancel()
    }

    private static let deadline: Duration = .seconds(30)

    private func expire(_ id: UUID, count: Int, file: StaticString, line: UInt) {
        guard let index = pullWaiters.firstIndex(where: { $0.id == id }) else { return }
        let waiter = pullWaiters.remove(at: index).waiter
        XCTFail("the consumer never asked for tick \(count) (it asked for \(pulls))", file: file, line: line)
        waiter.resume()
    }

    private func endWait() {
        tickWaiter?.resume(returning: nil)
        tickWaiter = nil
    }
}

/// A transport whose next plain save runs a hook first: the window inside an enqueue after its row's stamp and
/// before its insert (the legacy path sends before it inserts). Saves nothing; reads are empty.
private final class SaveHook: CloudSyncTransport, @unchecked Sendable {
    private let lock = NSLock()
    private var hook: (@Sendable () async -> Void)?

    func onNextSave(_ hook: @escaping @Sendable () async -> Void) {
        lock.withLock { self.hook = hook }
    }

    func save(_ records: [CloudRecord]) async throws {
        let hook = lock.withLock { () -> (@Sendable () async -> Void)? in
            defer { self.hook = nil }
            return self.hook
        }
        await hook?()
    }

    func delete(recordNames: [String], in zone: CloudZoneID) async throws {}

    func changes(in zone: CloudZoneID, since token: CloudChangeToken?) async throws -> CloudChangeBatch {
        CloudChangeBatch(changed: [], deletedRecordNames: [], newToken: CloudChangeToken(value: 0))
    }
}

/// A monotonic clock a test sets, read from any thread.
private final class ElapsedBox: @unchecked Sendable {
    private let lock = NSLock()
    private var current: TimeInterval

    init(_ value: TimeInterval) {
        current = value
    }

    var value: TimeInterval {
        lock.withLock { current }
    }

    func set(_ value: TimeInterval) {
        lock.withLock { current = value }
    }
}
