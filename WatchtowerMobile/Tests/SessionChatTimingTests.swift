import GRDB
import os
import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The phone's chat open timings (spec 2026-12-08 Part 1): each number from an
/// injected clock, an abandoned open, and the numbers riding the next request once.
@MainActor
final class SessionChatTimingTests: XCTestCase {
    private let now = Date()

    /// A clock that answers its script in order and keeps the last value:
    /// each read of the view model is one entry, so no read races the record.
    private final class ScriptedClock: Sendable {
        private let state: OSAllocatedUnfairLock<[TimeInterval]>
        init(_ script: [TimeInterval]) { state = OSAllocatedUnfairLock(initialState: script) }
        func read() -> TimeInterval {
            state.withLock { $0.count > 1 ? $0.removeFirst() : ($0.first ?? 0) }
        }
    }

    /// The decode probe's own clock: every read is `step` later, so a decode (two reads) takes `step`.
    private final class SteppingClock: Sendable {
        private let state = OSAllocatedUnfairLock(initialState: 50.0)
        let step: TimeInterval
        init(step: TimeInterval) { self.step = step }
        func read() -> TimeInterval {
            state.withLock { value in
                defer { value += step }
                return value
            }
        }
    }

    /// A patience timer the test holds: it never fires until released; once
    /// released, later sleeps return at once, and a cancelled sleep ends.
    @MainActor
    private final class HeldSleeps {
        private(set) var held: [(id: Int, continuation: CheckedContinuation<Void, Never>)] = []
        private var released = false
        private var next = 0

        func sleep(_ seconds: TimeInterval) async {
            guard !released else { return }
            next += 1
            let id = next
            await withTaskCancellationHandler {
                await withCheckedContinuation { held.append((id, $0)) }
            } onCancel: {
                Task { @MainActor in self.end(id) }
            }
        }

        private func end(_ id: Int) {
            guard let index = held.firstIndex(where: { $0.id == id }) else { return }
            held.remove(at: index).continuation.resume()
        }

        func releaseAll() {
            released = true
            let all = held
            held = []
            all.forEach { $0.continuation.resume() }
        }
    }

    private func demoStore() async throws -> ReplicaStore {
        let store = try makePoolStore(.demo)
        let transport = InMemoryCloudTransport()
        try await DemoSeed.load(into: TestPhone.hub(over: transport, .demo), now: now)
        _ = try await ReplicaHydrator(transport: transport, store: store).hydrateOnce()
        return store
    }

    private func model(
        _ store: ReplicaStore,
        session: Int64 = 11,
        script: [TimeInterval],
        sleeps: HeldSleeps,
        decode: SteppingClock = SteppingClock(step: 0.007),
        timings: SessionChatOpenTimings
    ) -> SessionChatViewModel {
        let ticks: () -> AsyncStream<Void> = { AsyncStream { _ in } }
        let requester = SessionChatRequester(ticks: ticks, timings: timings, send: { _ in }) // swiftlint:disable:this trailing_closure
        let clock = ScriptedClock(script)
        return SessionChatViewModel(
            sessionID: session, agentID: nil, store: store, requester: requester,
            sleep: { await sleeps.sleep($0) },
            clock: { clock.read() },
            decodeClock: { decode.read() }
        )
    }

    func testEveryFieldIsSetFromTheClock() async throws {
        let timings = SessionChatOpenTimings()
        let sleeps = HeldSleeps()
        // Reads: appeared, record arrived, newest bubble drawn, a later disappear (never recorded).
        let model = model(try await demoStore(), script: [100, 100.012, 100.9, 105], sleeps: sleeps, timings: timings)
        model.appeared()
        try await poll({ model.chat != nil }, "the demo chat never arrived")
        XCTAssertNil(timings.last, "not finished before the first frame")
        model.newestBubbleAppeared()
        let timing = try XCTUnwrap(timings.last)
        XCTAssertEqual(timing.decodeMs, 7)
        XCTAssertEqual(timing.tapToRecordMs, 12)
        XCTAssertEqual(timing.firstFrameMs, 900)
        XCTAssertNil(timing.abandonedMs)
        XCTAssertEqual(timing.source, .replica)
        // A later disappear, or a second bubble, adds nothing.
        model.newestBubbleAppeared()
        model.disappeared()
        XCTAssertEqual(timings.last, timing)
        sleeps.releaseAll()
    }

    func testClosingBeforeTheRecordIsAbandoned() async throws {
        let timings = SessionChatOpenTimings()
        let sleeps = HeldSleeps()
        // Session 17 has no record in the demo.
        let model = model(try await demoStore(), session: 17, script: [100, 102.1], sleeps: sleeps, timings: timings)
        model.appeared()
        model.disappeared()
        XCTAssertEqual(timings.last, SessionChatOpenTiming(abandonedMs: 2100, source: .replica))
        sleeps.releaseAll()
    }

    func testClosingAfterTheRecordButBeforeTheFirstFrameKeepsTheRecordNumbers() async throws {
        let timings = SessionChatOpenTimings()
        let sleeps = HeldSleeps()
        let model = model(try await demoStore(), script: [100, 100.02, 101], sleeps: sleeps, timings: timings)
        model.appeared()
        try await poll({ model.chat != nil }, "the demo chat never arrived")
        model.disappeared()
        let timing = try XCTUnwrap(timings.last)
        XCTAssertEqual(timing.tapToRecordMs, 20)
        XCTAssertNil(timing.firstFrameMs)
        XCTAssertEqual(timing.abandonedMs, 1000)
        sleeps.releaseAll()
    }

    func testAReturnFromAPushedChatIsNotANewOpen() async throws {
        let timings = SessionChatOpenTimings()
        let sleeps = HeldSleeps()
        let model = model(try await demoStore(), script: [100, 100.01, 100.5], sleeps: sleeps, timings: timings)
        model.appeared()
        try await poll({ model.chat != nil }, "the demo chat never arrived")
        model.newestBubbleAppeared()
        XCTAssertNotNil(timings.take()?.timing.firstFrameMs)
        model.disappeared()
        model.appeared()
        model.newestBubbleAppeared()
        model.disappeared()
        XCTAssertNil(timings.last, "one measurement per screen")
        sleeps.releaseAll()
    }

    func testWithEntriesOnlyTheNewestEntryMeasuresTheFirstFrame() async throws {
        let timings = SessionChatOpenTimings()
        let sleeps = HeldSleeps()
        let model = model(try await demoStore(), script: [100, 100.03, 100.4, 105], sleeps: sleeps, timings: timings)
        model.appeared()
        model.feedChanged(entriesEmpty: false, newestLocalID: "p1")
        model.localRowAppeared("p1")
        try await poll({ model.chat != nil }, "the demo chat never arrived")
        model.localRowAppeared("p1")
        XCTAssertNil(timings.last, "a queued line does not stand for the entries")
        model.newestBubbleAppeared()
        XCTAssertEqual(timings.last?.firstFrameMs, 400)
        sleeps.releaseAll()
    }

    func testWithoutEntriesTheNewestOwnRowMustBeOnScreen() async throws {
        let timings = SessionChatOpenTimings()
        let sleeps = HeldSleeps()
        let model = model(try await demoStore(), script: [100, 100.03, 100.04, 105], sleeps: sleeps, timings: timings)
        model.appeared()
        model.feedChanged(entriesEmpty: true, newestLocalID: "p2")
        model.localRowAppeared("p1") // an older row is not the newest bubble
        try await poll({ model.chat != nil }, "the demo chat never arrived")
        XCTAssertNil(timings.last)
        model.localRowAppeared("p2")
        XCTAssertEqual(timings.last?.firstFrameMs, 40, "the newest row on screen with the record is the first frame")
        sleeps.releaseAll()
    }

    func testANewestOwnRowScrolledOffIsNoFirstFrame() async throws {
        let timings = SessionChatOpenTimings()
        let sleeps = HeldSleeps()
        let model = model(try await demoStore(), script: [100, 100.03, 100.5, 105], sleeps: sleeps, timings: timings)
        model.appeared()
        model.feedChanged(entriesEmpty: true, newestLocalID: "p2")
        model.localRowAppeared("p2")
        model.localRowDisappeared("p2") // pushed off screen before the record
        try await poll({ model.chat != nil }, "the demo chat never arrived")
        XCTAssertNil(timings.last, "the record arrived while the newest row was off screen")
        model.disappeared()
        XCTAssertEqual(timings.last?.abandonedMs, 500)
        sleeps.releaseAll()
    }

    func testTheWaitLimitIsLoggedOnlyForAnOpenStillAwaitingItsRecord() async throws {
        let store = try await demoStore()
        // No record: the limit is logged once.
        let waiting = HeldSleeps()
        let silent = model(store, session: 17, script: [100, 160, 161], sleeps: waiting, timings: SessionChatOpenTimings())
        silent.appeared()
        try await poll({ waiting.held.count == 1 }, "the wait never began")
        waiting.releaseAll()
        try await poll({ silent.waitingTooLong }, "never waited too long")
        XCTAssertEqual(silent.waitingTooLongLogs, 1)
        silent.disappeared()

        // A record that was drawn and then went away restarts the wait; that open is done.
        let sleeps = HeldSleeps()
        let drawn = model(store, script: [100, 100.01, 100.5, 101], sleeps: sleeps, timings: SessionChatOpenTimings())
        drawn.appeared()
        try await poll({ drawn.chat != nil }, "the demo chat never arrived")
        drawn.newestBubbleAppeared()
        let wireName = try await store.reader.read {
            try String.fetchOne($0, sql: "SELECT record_name FROM slice_records WHERE plain_name = 'session_chat-11'")
        }
        let waitsBefore = sleeps.held.count
        let batch = CloudChangeBatch(changed: [], deletedRecordNames: [try XCTUnwrap(wireName)], newToken: CloudChangeToken(value: Int.max / 2))
        XCTAssertTrue(try store.apply(batch))
        try await poll({ drawn.chat == nil && sleeps.held.count > waitsBefore }, "no patience timer after the chat went away")
        sleeps.releaseAll()
        try await poll({ drawn.waitingTooLong }, "never waited too long")
        XCTAssertEqual(drawn.waitingTooLongLogs, 0, "the screen's wait restarts; its open already logged a first frame")
        drawn.disappeared()
    }

    func testTheNextRequestCarriesTheNumbersOnce() async throws {
        let store = try makePoolStore()
        let outbox = ActionOutbox(transport: try TestPhone.transport(), store: store, deviceID: DemoSeed.device.deviceID)
        let requester = SessionChatRequester.sending(through: outbox, store: store)
        let timing = SessionChatOpenTiming(tapToRecordMs: 640, decodeMs: 14, firstFrameMs: 930, source: .replica)
        requester.timings.record(timing)
        requester.start(sessionID: 11, agentID: nil)
        let key = "last_open"
        try await poll({ (try? store.pendingActions(forEntity: SliceKind.terminalSession.recordName(id: "11")).count) == 1 }, "no request")
        let first = try XCTUnwrap(store.pendingActions(forEntity: SliceKind.terminalSession.recordName(id: "11")).first)
        XCTAssertEqual(
            try SessionChatRequestParams(wireParams: first.action.params).lastOpen, timing,
            "the first request carries the numbers (\(key))"
        )
        XCTAssertNil(requester.timings.last, "cleared once taken")
        requester.start(sessionID: 12, agentID: nil)
        try await poll({ (try? store.pendingActions(forEntity: SliceKind.terminalSession.recordName(id: "12")).count) == 1 }, "no second request")
        let second = try XCTUnwrap(store.pendingActions(forEntity: SliceKind.terminalSession.recordName(id: "12")).first)
        XCTAssertNil(try SessionChatRequestParams(wireParams: second.action.params).lastOpen, "carried once")
        requester.stop(sessionID: 12, agentID: nil)
    }

    func testAFailedSendGivesTheNumbersBackUnlessANewerOpenWasRecorded() throws {
        let timings = SessionChatOpenTimings()
        let older = SessionChatOpenTiming(abandonedMs: 5, source: .replica)
        timings.record(older)
        let taken = try XCTUnwrap(timings.take())
        timings.putBack(taken)
        XCTAssertEqual(timings.last, older)

        // A newer open finished and another send took it: the older failure must not resurrect it.
        let first = try XCTUnwrap(timings.take())
        timings.record(SessionChatOpenTiming(abandonedMs: 9, source: .replica))
        _ = timings.take()
        timings.putBack(first)
        XCTAssertNil(timings.last, "stale numbers are dropped")

        // A newer open waiting unsent is not overwritten either.
        timings.record(older)
        let stale = try XCTUnwrap(timings.take())
        let newer = SessionChatOpenTiming(abandonedMs: 7, source: .replica)
        timings.record(newer)
        timings.putBack(stale)
        XCTAssertEqual(timings.last, newer)
    }
}
