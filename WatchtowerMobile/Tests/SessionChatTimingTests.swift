import ChatUI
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
        /// Sleeps begun so far: a monotonic count a test can wait on.
        var registrations: Int { next }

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
            sessionID: session, agentID: nil, store: store, requester: requester, recordConfirm: { _, _ in },
            sleep: { await sleeps.sleep($0) },
            clock: { clock.read() },
            decodeClock: { decode.read() },
            confirmClock: { 0 } // the script holds the open's own reads only
        )
    }

    func testEveryFieldIsSetFromTheClock() async throws {
        let timings = SessionChatOpenTimings()
        let sleeps = HeldSleeps()
        // Reads: appeared, record arrived, newest bubble drawn, a later disappear (never recorded).
        let model = model(try await demoStore(), script: [100, 100.012, 100.9, 105], sleeps: sleeps, timings: timings)
        model.appeared()
        try await pollBounded({ model.chat != nil }, "the demo chat never arrived")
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

    /// Its newest bubble never comes on screen, not even in the layout before the jump: a line on its way, taller than
    /// what the lazy stack draws at once, stands below it.
    func testAChatOpenedAtAPlaceEndsItsMeasurementThere() async throws {
        let demo = try await DemoReplica.make(self, now: now)
        let entries: [[String: Any]] = (1...100).map { id in
            ["id": "e\(id)", "kind": "agent", "at": 1_000, "text": "Entry \(id). " + String(repeating: "A sentence. ", count: 20)]
        }
        let json: [String: Any] = ["session_id": 10, "live": true, "entries_more": 0, "entries": entries]
        try await demo.hub.save([DemoSeed.record(kind: .sessionChat, id: 10, json: json, modifiedAt: now)])
        try await demo.sync()
        let root = try await WorkbenchHostedDemo.root(self)
        let env = root.env
        let line = String(repeating: "Check the export of settings again. ", count: 110)
        let isSent = try await env.sessionInputs.send(sessionID: 10, text: line)
        XCTAssertTrue(isSent)
        // Queued is not drawn yet: without the line, the newest bubble itself would end the measurement.
        let session = SessionStarter.sessionRecordName(10)
        try await pollBounded({
            env.workbenchReplica.snapshot.pending.contains { $0.action.kind == .sessionInput && $0.entityRecordName == session }
        }, "the line never came to what the feed draws")
        let places = ChatReadingPlaceStore(defaults: try makeDefaults(), scope: "hub")
        places.keep(ChatReadingPlaceRecord(item: "e30", hidden: 0, newest: "e99", atEnd: false, savedAt: now), for: "session:10")
        let timings = SessionChatOpenTimings()
        let ticks: () -> AsyncStream<Void> = { AsyncStream { _ in } }
        let requester = SessionChatRequester(ticks: ticks, timings: timings, send: { _ in }) // swiftlint:disable:this trailing_closure
        let host = HostedStack(
            WorkchatView(
                replica: env.workbenchReplica, sessionID: 10, store: demo.store, requester: requester,
                recordConfirm: { _, _ in }, readingPlaces: places
            )
                .environment(\.scenePhase, .active),
            env: env, linking: root.linking)
        defer { host.close() }
        let end = Date().addingTimeInterval(10)
        while timings.last == nil, Date() < end {
            _ = host.pump { timings.last != nil }
            await Task.yield()
        }
        XCTAssertNotNil(try XCTUnwrap(timings.last, "the measurement never ended").firstFrameMs)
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
        try await pollBounded({ model.chat != nil }, "the demo chat never arrived")
        model.disappeared()
        let timing = try XCTUnwrap(timings.last)
        XCTAssertEqual(timing.tapToRecordMs, 20)
        XCTAssertNil(timing.firstFrameMs)
        XCTAssertEqual(timing.abandonedMs, 1000)
        sleeps.releaseAll()
    }

    /// The feed shows its end while its place is on the way: the open ends once, at the place or, without it, when the
    /// end was drawn.
    func testAnOpenOnItsWayToAPlaceEndsOnce() async throws {
        enum End: CaseIterable { case reached, stopped, left }
        for end in End.allCases {
            let timings = SessionChatOpenTimings()
            let sleeps = HeldSleeps()
            // Reads: appeared, record arrived, end drawn, then whatever comes.
            let model = model(try await demoStore(), script: [100, 100.02, 100.1, 100.5], sleeps: sleeps, timings: timings)
            model.appeared()
            model.restoring(true)
            try await pollBounded({ model.chat != nil }, "the demo chat never arrived")
            model.newestBubbleAppeared()
            model.newestBubbleAppeared()
            XCTAssertNil(timings.last, "\(end)")
            switch end {
            case .reached: model.placeReached()
            case .stopped: model.restoring(false)
            case .left: model.disappeared()
            }
            let timing = try XCTUnwrap(timings.last, "\(end)")
            XCTAssertEqual(timing.firstFrameMs, end == .reached ? 500 : 100, "\(end)")
            XCTAssertNil(timing.abandonedMs, "\(end)")
            XCTAssertNotNil(timings.take())
            model.restoring(false)
            model.placeReached()
            model.disappeared()
            XCTAssertNil(timings.last, "\(end): once")
            sleeps.releaseAll()
        }
    }

    /// The end was not drawn yet when the place was given up: its bubble ends the open as usual.
    func testAnOpenWhosePlaceIsGivenUpEarlyEndsAtItsNewestBubble() async throws {
        let timings = SessionChatOpenTimings()
        let sleeps = HeldSleeps()
        let model = model(try await demoStore(), script: [100, 100.02, 100.3], sleeps: sleeps, timings: timings)
        model.appeared()
        model.restoring(true)
        try await pollBounded({ model.chat != nil }, "the demo chat never arrived")
        model.restoring(false)
        XCTAssertNil(timings.last)
        model.newestBubbleAppeared()
        XCTAssertEqual(timings.last?.firstFrameMs, 300)
        sleeps.releaseAll()
    }

    func testAReturnFromAPushedChatIsNotANewOpen() async throws {
        let timings = SessionChatOpenTimings()
        let sleeps = HeldSleeps()
        let model = model(try await demoStore(), script: [100, 100.01, 100.5], sleeps: sleeps, timings: timings)
        model.appeared()
        try await pollBounded({ model.chat != nil }, "the demo chat never arrived")
        model.newestBubbleAppeared()
        XCTAssertNotNil(timings.take()?.timing.firstFrameMs)
        model.disappeared()
        model.appeared()
        model.newestBubbleAppeared()
        model.disappeared()
        XCTAssertNil(timings.last, "one measurement per screen")
        sleeps.releaseAll()
    }

    func testARecordWithEntriesIgnoresAnOwnRowShownBeforeIt() async throws {
        let timings = SessionChatOpenTimings()
        let sleeps = HeldSleeps()
        let model = model(try await demoStore(), script: [100, 100.03, 100.4, 105], sleeps: sleeps, timings: timings)
        model.appeared()
        // The view's real order: no record yet, so no entries; the own row is on screen.
        model.feedChanged(entriesEmpty: true, newestLocalRow: .pending("p1"))
        model.localRowAppeared(.pending("p1"))
        try await pollBounded({ model.chat != nil }, "the demo chat never arrived")
        XCTAssertNil(timings.last, "the record has entries: the own row is not the first frame")
        model.newestBubbleAppeared()
        XCTAssertEqual(timings.last?.firstFrameMs, 400)
        sleeps.releaseAll()
    }

    func testWithoutEntriesTheNewestOwnRowMustBeOnScreen() async throws {
        let timings = SessionChatOpenTimings()
        let sleeps = HeldSleeps()
        let model = model(try await demoStore(), session: 17, script: [100, 100.03, 100.04, 105], sleeps: sleeps, timings: timings)
        // The chat of a session whose record has no dialog yet.
        let empty = SessionChat(sessionID: 11, live: true, entries: [])
        model.appeared()
        model.feedChanged(entriesEmpty: true, newestLocalRow: .pending("p2"))
        model.localRowAppeared(.pending("p1")) // an older row is not the newest bubble
        model.recordArrived(empty)
        XCTAssertNil(timings.last)
        model.localRowAppeared(.pending("p2"))
        XCTAssertEqual(timings.last?.firstFrameMs, 40, "the newest row on screen with the record is the first frame")
        sleeps.releaseAll()
    }

    func testANewestOwnRowScrolledOffIsNoFirstFrame() async throws {
        let timings = SessionChatOpenTimings()
        let sleeps = HeldSleeps()
        let model = model(try await demoStore(), session: 17, script: [100, 100.03, 105], sleeps: sleeps, timings: timings)
        let empty = SessionChat(sessionID: 11, live: true, entries: [])
        model.appeared()
        model.feedChanged(entriesEmpty: true, newestLocalRow: .pending("p2"))
        model.localRowAppeared(.pending("p2"))
        model.localRowDisappeared(.pending("p2")) // pushed off screen before the record
        model.recordArrived(empty)
        XCTAssertNil(timings.last, "the record arrived while the newest row was off screen")
        model.disappeared()
        XCTAssertEqual(timings.last?.abandonedMs, 5000)
        sleeps.releaseAll()
    }

    func testALineMovingFromQueuedToSentKeepsItsVisibility() async throws {
        let timings = SessionChatOpenTimings()
        let sleeps = HeldSleeps()
        let model = model(try await demoStore(), session: 17, script: [100, 100.03, 100.05, 105], sleeps: sleeps, timings: timings)
        let empty = SessionChat(sessionID: 11, live: true, entries: [])
        model.appeared()
        model.feedChanged(entriesEmpty: true, newestLocalRow: .pending("x"))
        model.localRowAppeared(.pending("x"))
        // The line is applied: the sent bubble appears before the queued one goes.
        model.feedChanged(entriesEmpty: true, newestLocalRow: .sent("x"))
        model.localRowAppeared(.sent("x"))
        model.localRowDisappeared(.pending("x"))
        model.recordArrived(empty)
        XCTAssertEqual(timings.last?.firstFrameMs, 50, "the sent row is still on screen")
        sleeps.releaseAll()
    }

    func testTheWaitLimitIsLoggedOnlyForAnOpenStillAwaitingItsRecord() async throws {
        let store = try await demoStore()
        // No record: the limit is logged once.
        let waiting = HeldSleeps()
        let silent = model(store, session: 17, script: [100, 160, 161], sleeps: waiting, timings: SessionChatOpenTimings())
        silent.appeared()
        try await pollBounded({ waiting.registrations == 1 }, "the wait never began")
        waiting.releaseAll()
        try await pollBounded({ silent.waitingTooLong }, "never waited too long")
        XCTAssertEqual(silent.waitingTooLongLogs, 1)
        silent.disappeared()

        // A record that was drawn and then went away restarts the wait; that open is done.
        let sleeps = HeldSleeps()
        let drawn = model(store, script: [100, 100.01, 100.5, 101], sleeps: sleeps, timings: SessionChatOpenTimings())
        drawn.appeared()
        try await pollBounded({ drawn.chat != nil }, "the demo chat never arrived")
        drawn.newestBubbleAppeared()
        try await store.dropKept("session_chat-11")
        let wireName = try await store.reader.read {
            try String.fetchOne($0, sql: "SELECT record_name FROM slice_records WHERE plain_name = 'session_chat-11'")
        }
        let waitsBefore = sleeps.registrations
        let batch = CloudChangeBatch(changed: [], deletedRecordNames: [try XCTUnwrap(wireName)], newToken: CloudChangeToken(value: Int.max / 2))
        XCTAssertTrue(try store.apply(batch))
        try await pollBounded({ drawn.chat == nil && sleeps.registrations > waitsBefore }, "no patience timer after the chat went away")
        sleeps.releaseAll()
        try await pollBounded({ drawn.waitingTooLong }, "never waited too long")
        XCTAssertEqual(drawn.waitingTooLongLogs, 0, "the screen's wait restarts; its open already logged a first frame")
        drawn.disappeared()
    }

    func testAKeptFirstFrameIsTheOpensFirstFrameAndTheRecordCompletesIt() async throws {
        let demo = try await DemoReplica.make(self, now: now)
        try await demo.deleteChat("session_chat-11")
        let timings = SessionChatOpenTimings()
        let sleeps = HeldSleeps()
        // Reads: appeared, kept bubble drawn, record arrived, a later disappear (never recorded).
        let model = model(demo.store, script: [100, 100.05, 100.8, 105], sleeps: sleeps, timings: timings)
        model.appeared()
        try await pollBounded({ model.keptAt != nil }, "the kept copy never showed")
        model.newestBubbleAppeared()
        XCTAssertNil(timings.last, "the open waits for the record")
        try await demo.resendChat(now: now)
        try await pollBounded({ timings.last != nil }, "the record never completed the open")
        let timing = try XCTUnwrap(timings.last)
        XCTAssertEqual(timing.source, .kept)
        XCTAssertEqual(timing.firstFrameMs, 50, "the kept copy's frame")
        XCTAssertEqual(timing.tapToRecordMs, 800, "still the record's arrival")
        XCTAssertEqual(timing.decodeMs, 7, "the record's decode, not the kept copy's")
        XCTAssertNil(timing.abandonedMs)
        // The swapped-in bubbles and a later disappear add nothing: one open per screen.
        model.newestBubbleAppeared()
        model.disappeared()
        XCTAssertEqual(timings.last, timing)
        sleeps.releaseAll()
    }

    func testClosingOnAKeptCopyBeforeTheRecordKeepsItsFrame() async throws {
        let demo = try await DemoReplica.make(self, now: now)
        try await demo.deleteChat("session_chat-11")
        let timings = SessionChatOpenTimings()
        let sleeps = HeldSleeps()
        let model = model(demo.store, script: [100, 100.04, 103], sleeps: sleeps, timings: timings)
        model.appeared()
        try await pollBounded({ model.keptAt != nil }, "the kept copy never showed")
        model.newestBubbleAppeared()
        model.disappeared()
        XCTAssertEqual(timings.last, SessionChatOpenTiming(firstFrameMs: 40, abandonedMs: 3000, source: .kept))
        sleeps.releaseAll()
    }

    /// #3463: the kept copy's end was drawn while the feed was on its way to a place; the record came, and the place was
    /// given up after. The frame on screen was the kept copy's, so that is the source.
    func testAnEndDrawnFromTheKeptCopyKeepsItsSourceAfterTheRecord() async throws {
        let demo = try await DemoReplica.make(self, now: now)
        try await demo.deleteChat("session_chat-11")
        let timings = SessionChatOpenTimings()
        let sleeps = HeldSleeps()
        // Reads: appeared, kept end drawn, record arrived, then whatever comes.
        let model = model(demo.store, script: [100, 100.05, 100.8, 101], sleeps: sleeps, timings: timings)
        model.appeared()
        model.restoring(true)
        try await pollBounded({ model.keptAt != nil }, "the kept copy never showed")
        model.newestBubbleAppeared()
        try await demo.resendChat(now: now)
        try await pollBounded({ model.chat != nil && model.keptAt == nil }, "the record never arrived")
        XCTAssertNil(timings.last, "still on its way to the place")
        model.restoring(false)
        let timing = try XCTUnwrap(timings.last)
        XCTAssertEqual(timing.source, .kept)
        XCTAssertEqual(timing.firstFrameMs, 50)
        XCTAssertEqual(timing.tapToRecordMs, 800)
        sleeps.releaseAll()
    }

    /// The tail joined the kept copy before the place was reached: what the chat opens at is still the kept copy's.
    func testAPlaceReachedInAJoinedViewIsAKeptOpen() async throws {
        let demo = try await DemoReplica.make(self, now: now)
        try await demo.deleteChat("session_chat-11")
        let timings = SessionChatOpenTimings()
        let sleeps = HeldSleeps()
        // Reads: appeared, tail arrived, place reached.
        let model = model(demo.store, script: [100, 100.3, 100.6], sleeps: sleeps, timings: timings)
        model.appeared()
        try await pollBounded({ model.keptAt != nil }, "the kept copy never showed")
        model.restoring(true)
        try await demo.sendPartialChat(now: now)
        try await pollBounded({ model.chat?.partial == true && model.keptAt == nil }, "the tail never arrived")
        XCTAssertEqual(model.chat?.entries.first?.id, "e1", "joined above the tail")
        XCTAssertNil(timings.last, "still on its way to the place")
        model.placeReached()
        let timing = try XCTUnwrap(timings.last)
        XCTAssertEqual(timing.source, .kept)
        XCTAssertEqual(timing.tapToRecordMs, 300)
        XCTAssertEqual(timing.firstFrameMs, 600)
        sleeps.releaseAll()
    }

    /// The joined view's end was drawn while the feed was on its way to a place, which was then given up: the older
    /// entries on screen are the kept copy's, so that is the source.
    func testAnEndDrawnInAJoinedViewKeepsTheKeptSource() async throws {
        let demo = try await DemoReplica.make(self, now: now)
        try await demo.deleteChat("session_chat-11")
        let timings = SessionChatOpenTimings()
        let sleeps = HeldSleeps()
        // Reads: appeared, tail arrived, joined end drawn.
        let model = model(demo.store, script: [100, 100.3, 100.6], sleeps: sleeps, timings: timings)
        model.appeared()
        try await pollBounded({ model.keptAt != nil }, "the kept copy never showed")
        model.restoring(true)
        try await demo.sendPartialChat(now: now)
        try await pollBounded({ model.chat?.partial == true && model.keptAt == nil }, "the tail never arrived")
        XCTAssertEqual(model.chat?.entries.first?.id, "e1", "joined above the tail")
        model.newestBubbleAppeared()
        XCTAssertNil(timings.last, "still on its way to the place")
        model.restoring(false)
        let timing = try XCTUnwrap(timings.last)
        XCTAssertEqual(timing.source, .kept)
        XCTAssertEqual(timing.firstFrameMs, 600)
        sleeps.releaseAll()
    }

    /// A tail that starts where the kept copy does borrows nothing: the view and the open are the record's, and no
    /// recheck of the kept copy stays armed.
    func testAJoinThatBorrowsNothingIsNotAKeptView() async throws {
        let demo = try await DemoReplica.make(self, now: now)
        try await demo.deleteChat("session_chat-11")
        let timings = SessionChatOpenTimings()
        let sleeps = HeldSleeps()
        // Reads: appeared, tail arrived, place reached.
        let model = model(demo.store, script: [100, 100.3, 100.6], sleeps: sleeps, timings: timings)
        model.appeared()
        try await pollBounded({ model.keptAt != nil }, "the kept copy never showed")
        try await pollBounded({ sleeps.registrations == 2 }, "the wait and the recheck never began")
        model.restoring(true)
        try await demo.sendPartialChat(now: now, text: "Archive them.", last: 5)
        try await pollBounded({ model.chat?.partial == true && model.keptAt == nil }, "the tail never arrived")
        XCTAssertEqual(model.chat?.entries.map(\.id), ["e1", "e2", "e3", "e4", "e5"])
        XCTAssertEqual(model.chat?.entries.first?.text, "Archive them.", "the tail's")
        XCTAssertFalse(model.showsKeptEntries)
        try await pollBounded({ sleeps.held.isEmpty }, "a recheck of the kept copy stayed armed")
        model.placeReached()
        XCTAssertEqual(timings.last?.source, .replica)
        sleeps.releaseAll()
    }

    func testARecordBeforeTheKeptFrameIsAReplicaOpen() async throws {
        let demo = try await DemoReplica.make(self, now: now)
        try await demo.deleteChat("session_chat-11")
        let timings = SessionChatOpenTimings()
        let sleeps = HeldSleeps()
        let model = model(demo.store, script: [100, 100.3, 100.6], sleeps: sleeps, timings: timings)
        model.appeared()
        try await pollBounded({ model.keptAt != nil }, "the kept copy never showed")
        // The record lands before the kept copy's bubble was drawn.
        try await demo.resendChat(now: now)
        try await pollBounded({ model.chat != nil && model.keptAt == nil }, "the record never arrived")
        model.newestBubbleAppeared()
        let timing = try XCTUnwrap(timings.last)
        XCTAssertEqual(timing.source, .replica)
        XCTAssertEqual(timing.tapToRecordMs, 300)
        XCTAssertEqual(timing.firstFrameMs, 600)
        sleeps.releaseAll()
    }

    func testARecordGoneBeforeItsBubbleLeavesTheKeptFrame() async throws {
        let demo = try await DemoReplica.make(self, now: now)
        let timings = SessionChatOpenTimings()
        let sleeps = HeldSleeps()
        // Reads: appeared, record arrived, kept bubble drawn.
        let model = model(demo.store, script: [100, 100.02, 100.5], sleeps: sleeps, timings: timings)
        model.appeared()
        try await pollBounded({ model.chat != nil }, "the demo chat never arrived")
        // The record goes away before its bubble was drawn: the kept copy is what is on screen.
        try await demo.deleteChat("session_chat-11")
        try await pollBounded({ model.keptAt != nil }, "no fall back to the kept copy")
        model.newestBubbleAppeared()
        let timing = try XCTUnwrap(timings.last)
        XCTAssertEqual(timing.source, .kept, "the source is what was drawn")
        XCTAssertEqual(timing.tapToRecordMs, 20, "still the record's arrival")
        XCTAssertEqual(timing.decodeMs, 7)
        XCTAssertEqual(timing.firstFrameMs, 500)
        sleeps.releaseAll()
    }

    func testTheWaitLineIsLoggedForAnOpenOnAKeptCopy() async throws {
        let demo = try await DemoReplica.make(self, now: now)
        try await demo.deleteChat("session_chat-11")
        let timings = SessionChatOpenTimings()
        let sleeps = HeldSleeps()
        let model = model(demo.store, script: [100, 100.05, 160], sleeps: sleeps, timings: timings)
        model.appeared()
        try await pollBounded({ model.keptAt != nil }, "the kept copy never showed")
        model.newestBubbleAppeared()
        try await pollBounded({ sleeps.registrations >= 1 }, "no wait for the record")
        sleeps.releaseAll()
        try await pollBounded({ model.waitingTooLong }, "never waited too long")
        XCTAssertEqual(model.waitingTooLongLogs, 1, "the tower not answering is logged under a kept copy too")
        XCTAssertNil(timings.last, "the open still waits for the record")
        model.disappeared()
    }

    func testTheNextRequestCarriesTheNumbersOnce() async throws {
        let store = try makePoolStore()
        let outbox = ActionOutbox(transport: try TestPhone.transport(), store: store, deviceID: DemoSeed.device.deviceID)
        let requester = SessionChatRequester.sending(through: outbox, store: store)
        let timing = SessionChatOpenTiming(tapToRecordMs: 640, decodeMs: 14, firstFrameMs: 930, source: .replica)
        requester.timings.record(timing)
        requester.start(sessionID: 11, agentID: nil)
        let key = "last_open"
        try await pollBounded({ (try? store.pendingActions(forEntity: SliceKind.terminalSession.recordName(id: "11")).count) == 1 }, "no request")
        let first = try XCTUnwrap(store.pendingActions(forEntity: SliceKind.terminalSession.recordName(id: "11")).first)
        XCTAssertEqual(
            try SessionChatRequestParams(wireParams: first.action.params).lastOpen, timing,
            "the first request carries the numbers (\(key))"
        )
        XCTAssertNil(requester.timings.last, "cleared once taken")
        requester.start(sessionID: 12, agentID: nil)
        let twelve = SliceKind.terminalSession.recordName(id: "12")
        try await pollBounded({ (try? store.pendingActions(forEntity: twelve).count) == 1 }, "no second request")
        let second = try XCTUnwrap(store.pendingActions(forEntity: twelve).first)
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

    // MARK: - #3119: the numbers outlive the process and carry its wake

    /// A process that dies before its next request leaves the numbers to the next one, marked carried over; the
    /// same process reading them back (a new session object) does not mark them.
    func testUnsentNumbersSurviveTheProcessMarkedCarriedOver() async throws {
        let store = try makePoolStore()
        let timing = SessionChatOpenTiming(tapToRecordMs: 32074, firstFrameMs: 32100, source: .kept)
        let measuring = SessionChatOpenTimings(store: store, process: "p1")
        measuring.record(timing)
        await measuring.flushed()

        XCTAssertEqual(SessionChatOpenTimings(store: store, process: "p1").last, timing)
        var carried = timing
        carried.carriedOver = true
        XCTAssertEqual(SessionChatOpenTimings(store: store, process: "p2").last, carried)
        XCTAssertNil(SessionChatOpenTimings(process: "p2").last, "no store: memory only")
    }

    /// A kept copy that cannot be read is dropped, not fatal: the next open writes a new one.
    func testAnUnreadableKeptCopyIsDropped() async throws {
        let store = try makePoolStore()
        try store.setLastChatOpen("{not json")
        let next = SessionChatOpenTimings(store: store, process: "p2")
        XCTAssertNil(next.last)
        await next.flushed()
        XCTAssertNil(try store.lastChatOpen())
    }

    /// An open tapped within a minute of the return carries that return's wake: how long after it the tap came, how
    /// its read stood and the socket's verdict; plus the process's age and the time since its launch at the tap.
    func testAnOpenSoonAfterTheReturnCarriesTheWake() {
        var uptime: TimeInterval = 100
        let timings = SessionChatOpenTimings(process: "p1", processAge: { 10 + uptime }, launchAge: { uptime - 99 }, uptime: { uptime })
        let route = SessionChatRoute(sessionID: 11, agentID: nil)
        let activation = timings.noteActivated()
        uptime = 100.9
        timings.noteWakeRead(activation)
        timings.noteWakeSocket(.retired, for: activation)
        uptime = 101.5
        let tap = timings.tapped(route)
        uptime = 103.5
        timings.record(SessionChatOpenTiming(tapToRecordMs: 2000, source: .replica), tap: tap)
        XCTAssertEqual(timings.last, SessionChatOpenTiming(
            tapToRecordMs: 2000, source: .replica, processAgeMs: 111_500, launchAgeMs: 2500, sinceActiveMs: 1500,
            wakeMs: 900, wakeRead: .done, wakeSocket: .retired
        ))

        // A tap more than a minute after the return: the wake is not this open's.
        uptime = 200
        timings.record(SessionChatOpenTiming(abandonedMs: 40, source: .replica), tap: timings.tapped(route))
        XCTAssertEqual(timings.last, SessionChatOpenTiming(abandonedMs: 40, source: .replica, processAgeMs: 210_000, launchAgeMs: 101_000))

        // A new return carries none of the last one's read and verdict.
        let next = timings.noteActivated()
        timings.record(SessionChatOpenTiming(abandonedMs: 50, source: .replica), tap: timings.tapped(route))
        XCTAssertEqual(timings.last, SessionChatOpenTiming(
            abandonedMs: 50, source: .replica, processAgeMs: 210_000, launchAgeMs: 101_000, sinceActiveMs: 0, wakeRead: .running
        ))
        XCTAssertNil(next.wakeSocket)
    }

    /// #3119 review: an open keeps the return in effect at its tap. The app leaving and coming back while it is
    /// measured does not move it to the new return, and the new return's wake never lands on the old one.
    func testAnOpenKeepsTheReturnOfItsTap() {
        var uptime: TimeInterval = 100
        let timings = SessionChatOpenTimings(process: "p1") { uptime }
        let first = timings.noteActivated()
        uptime = 102
        let tap = timings.tapped(SessionChatRoute(sessionID: 11, agentID: nil))
        timings.noteLeft()
        XCTAssertEqual(first.wakeRead, .left, "the read did not end before the app left")
        uptime = 110
        let second = timings.noteActivated()
        timings.noteWakeRead(second)
        timings.noteWakeSocket(.pong, for: second)
        // The first return's wake answers late: it is that return's, and a read past `.left` changes nothing.
        timings.noteWakeRead(first)
        timings.noteWakeSocket(.retired, for: first)
        uptime = 111
        timings.record(SessionChatOpenTiming(abandonedMs: 9000, source: .replica), tap: tap)
        XCTAssertEqual(timings.last, SessionChatOpenTiming(
            abandonedMs: 9000, source: .replica, sinceActiveMs: 2000, wakeRead: .left, wakeSocket: .retired
        ))
        XCTAssertEqual(second.wakeMs, 0)
        XCTAssertEqual(second.wakeSocket, .pong)
    }

    /// #3119 review: a return that ran no read (recent sync) or whose read failed says so; nil verdicts change
    /// nothing; a negative span (clock read out of order) is never sent.
    func testAReturnWithoutAReadSaysWhy() {
        var uptime: TimeInterval = 100
        let timings = SessionChatOpenTimings(process: "p1") { uptime }
        let skipped = timings.noteActivated()
        timings.noteWakeSkipped(skipped)
        timings.noteWakeSocket(nil, for: skipped)
        timings.noteWakeRead(skipped)
        XCTAssertEqual(skipped.wakeRead, .skippedRecent)
        XCTAssertNil(skipped.wakeMs, "no read ran: no read time")
        XCTAssertNil(skipped.wakeSocket)

        let failed = timings.noteActivated()
        timings.noteWakeFailed(failed)
        XCTAssertEqual(failed.wakeRead, .failed)

        let backwards = timings.noteActivated()
        uptime = 99
        timings.noteWakeRead(backwards)
        XCTAssertEqual(backwards.wakeMs, 0)
    }
}
