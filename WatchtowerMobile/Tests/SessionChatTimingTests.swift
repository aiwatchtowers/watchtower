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

    /// A clock the test sets; `step` is added after every read, so a decode
    /// (two reads) takes `step` seconds.
    private final class FakeClock: Sendable {
        private let state = OSAllocatedUnfairLock(initialState: (now: 100.0, step: 0.0))
        func read() -> TimeInterval {
            state.withLock { value in
                defer { value.now += value.step }
                return value.now
            }
        }
        func set(_ now: TimeInterval, step: TimeInterval = 0) { state.withLock { $0 = (now, step) } }
    }

    private func demoStore() async throws -> ReplicaStore {
        let store = try makePoolStore(.demo)
        let transport = InMemoryCloudTransport()
        try await DemoSeed.load(into: TestPhone.hub(over: transport, .demo), now: now)
        _ = try await ReplicaHydrator(transport: transport, store: store).hydrateOnce()
        return store
    }

    private func model(
        _ store: ReplicaStore, session: Int64 = 11, clock: FakeClock, timings: SessionChatOpenTimings
    ) -> SessionChatViewModel {
        let ticks: () -> AsyncStream<Void> = { AsyncStream { _ in } }
        let requester = SessionChatRequester(ticks: ticks, timings: timings, send: { _ in }) // swiftlint:disable:this trailing_closure
        return SessionChatViewModel(
            sessionID: session, agentID: nil, store: store,
            requester: requester,
            sleep: { _ in },
            clock: { clock.read() }
        )
    }

    func testEveryFieldIsSetFromTheClock() async throws {
        let clock = FakeClock()
        let timings = SessionChatOpenTimings()
        let model = model(try await demoStore(), clock: clock, timings: timings)
        clock.set(100)
        model.appeared() // start = 100
        // The record arrives 5 ms after the tap and decodes in 7 ms (two reads, 7 ms apart).
        clock.set(100.005, step: 0.007)
        try await poll({ model.chat != nil }, "the demo chat never arrived")
        XCTAssertNil(timings.last, "not finished before the first frame")
        clock.set(100.9)
        model.newestBubbleAppeared()
        let timing = try XCTUnwrap(timings.last)
        XCTAssertEqual(timing.decodeMs, 7)
        // The stepping clock also advances on the other reads, so the arrival is at least the decode's end.
        XCTAssertGreaterThanOrEqual(try XCTUnwrap(timing.tapToRecordMs), 12)
        XCTAssertEqual(timing.firstFrameMs, 900)
        XCTAssertNil(timing.abandonedMs)
        XCTAssertEqual(timing.source, .replica)
        // A later disappear, or a second bubble, adds nothing.
        model.newestBubbleAppeared()
        clock.set(105)
        model.disappeared()
        XCTAssertEqual(timings.last, timing)
    }

    func testClosingBeforeTheRecordIsAbandoned() async throws {
        let clock = FakeClock()
        let timings = SessionChatOpenTimings()
        // Session 17 has no record in the demo.
        let model = model(try await demoStore(), session: 17, clock: clock, timings: timings)
        clock.set(100)
        model.appeared()
        clock.set(102.1)
        model.disappeared()
        XCTAssertEqual(timings.last, SessionChatOpenTiming(abandonedMs: 2100, source: .replica))
    }

    func testClosingAfterTheRecordButBeforeTheFirstFrameKeepsTheRecordNumbers() async throws {
        let clock = FakeClock()
        let timings = SessionChatOpenTimings()
        let model = model(try await demoStore(), clock: clock, timings: timings)
        clock.set(100)
        model.appeared()
        try await poll({ model.chat != nil }, "the demo chat never arrived")
        clock.set(101)
        model.disappeared()
        let timing = try XCTUnwrap(timings.last)
        XCTAssertNotNil(timing.tapToRecordMs)
        XCTAssertNil(timing.firstFrameMs)
        XCTAssertEqual(timing.abandonedMs, 1000)
    }

    func testAReturnFromAPushedChatIsNotANewOpen() async throws {
        let clock = FakeClock()
        let timings = SessionChatOpenTimings()
        let model = model(try await demoStore(), clock: clock, timings: timings)
        clock.set(100)
        model.appeared()
        try await poll({ model.chat != nil }, "the demo chat never arrived")
        model.newestBubbleAppeared()
        let first = try XCTUnwrap(timings.last)
        _ = timings.take()
        model.disappeared()
        model.appeared()
        model.newestBubbleAppeared()
        model.disappeared()
        XCTAssertNil(timings.last, "one measurement per screen")
        XCTAssertNotNil(first.firstFrameMs)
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

    func testAFailedSendGivesTheNumbersBack() async throws {
        let timings = SessionChatOpenTimings()
        let timing = SessionChatOpenTiming(abandonedMs: 5, source: .replica)
        timings.record(timing)
        let taken = try XCTUnwrap(timings.take())
        timings.putBack(taken)
        XCTAssertEqual(timings.last, timing)
        let newer = SessionChatOpenTiming(abandonedMs: 9, source: .replica)
        _ = timings.take()
        timings.record(newer)
        timings.putBack(taken)
        XCTAssertEqual(timings.last, newer, "a newer open is not overwritten")
    }
}
