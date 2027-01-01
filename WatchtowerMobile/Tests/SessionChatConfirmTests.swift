import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// Session speed metrics (#4099, spec 2026-12-31 §5.1): the chat's confirm samples, tap → visible result, on the
/// model's injected clock. Session 11 has a kept copy in the demo, session 17 has no chat at all.
@MainActor
final class SessionChatConfirmTests: XCTestCase {
    private struct Sample: Equatable {
        let kind: ActionKind
        let ms: Int
    }

    /// What the model wrote.
    private final class Recorder {
        var samples: [Sample] = []
        /// The timings of the sent lines alone.
        var inputs: [Int] { samples.filter { $0.kind == .sessionInput }.map(\.ms) }
    }

    private let now = Date()
    /// The model's clock; it moves only when a test moves it.
    private let clock = MutableClock()
    private let recorder = Recorder()

    private func model(
        _ demo: DemoReplica,
        session: Int64 = 17,
        sentLimit: @escaping () async -> Void = { try? await sleepUntilCancelled() }
    ) -> SessionChatViewModel {
        let ticks: () -> AsyncStream<Void> = { AsyncStream { _ in } }
        let requester = SessionChatRequester(ticks: ticks, send: { _ in }) // swiftlint:disable:this trailing_closure
        let clock = clock
        let recorder = recorder
        return SessionChatViewModel(
            sessionID: session, agentID: nil, store: demo.store, requester: requester,
            recordConfirm: { recorder.samples.append(Sample(kind: $0, ms: $1)) },
            sleep: { seconds in
                if seconds == SessionChatViewModel.sentLimit {
                    await sentLimit()
                } else {
                    try? await sleepUntilCancelled()
                }
            },
            clock: { clock.now.timeIntervalSinceReferenceDate }
        )
    }

    private func line(_ id: String, _ text: String) -> SessionChatViewModel.Outgoing {
        SessionChatViewModel.Outgoing(id: id, text: text, sentAt: now.addingTimeInterval(-10))
    }

    /// The tower writes session 17's chat with these owner lines, and it reaches the replica.
    private func feed(_ demo: DemoReplica, _ lines: [String]) async throws {
        let entries: [[String: Any]] = lines.enumerated().map { index, text in
            ["id": "l\(index)", "kind": "owner", "at": DemoSeed.JSON.stamp(now), "text": text]
        }
        let json: [String: Any] = ["session_id": 17, "live": true, "entries_more": 0, "entries": entries]
        try await demo.hub.save([DemoSeed.record(kind: .sessionChat, id: 17, json: json, modifiedAt: now)])
        try await demo.sync()
    }

    private func waitForFeed(_ model: SessionChatViewModel, _ lines: [String]) async throws {
        try await pollBounded({ model.chat?.entries.map(\.text) == lines }, "the feed never arrived")
    }

    /// An open screen that has read the outbox, as the workchat does when it is built.
    private func openScreen(_ demo: DemoReplica) -> SessionChatViewModel {
        let model = model(demo)
        model.noteOutgoing([])
        model.appeared()
        return model
    }

    // MARK: - The open

    func testOpenWithKeptCopyRecordsAtTheCopy() async throws {
        let demo = try await DemoReplica.make(self, now: now)
        try await demo.deleteChat("session_chat-11")
        let model = model(demo, session: 11)
        model.appeared()
        clock.advance(0.2)
        try await pollBounded({ model.keptAt != nil }, "the kept copy never showed")
        XCTAssertEqual(recorder.samples, [Sample(kind: .sessionChatRequest, ms: 200)])

        clock.advance(2.8)
        try await demo.resendChat(now: now)
        try await pollBounded({ model.chat != nil && model.keptAt == nil }, "the record never arrived")
        XCTAssertEqual(recorder.samples, [Sample(kind: .sessionChatRequest, ms: 200)], "one sample per open")
        model.disappeared()
    }

    func testOpenWithoutCopyRecordsAtTheFirstRecord() async throws {
        let demo = try await DemoReplica.make(self, now: now)
        let model = model(demo)
        model.appeared()
        clock.advance(1.5)
        try await feed(demo, ["Hello."])
        try await waitForFeed(model, ["Hello."])
        XCTAssertEqual(recorder.samples, [Sample(kind: .sessionChatRequest, ms: 1500)])
        model.disappeared()
    }

    /// On a cold start the chat can come before the replica's first read: it is seen only when the session is there.
    func testOpenWhoseChatCameBeforeTheSessionRecordsAtTheSession() async throws {
        let demo = try await DemoReplica.make(self, now: now)
        let model = model(demo)
        model.noteSession(isMissing: nil)
        model.appeared()
        clock.advance(1)
        try await feed(demo, ["Hello."])
        try await waitForFeed(model, ["Hello."])
        XCTAssertEqual(recorder.samples, [], "the screen has no session yet")
        clock.advance(2)
        model.noteSession(isMissing: false)
        XCTAssertEqual(recorder.samples, [Sample(kind: .sessionChatRequest, ms: 3000)])
        model.disappeared()
    }

    /// Nor does content that arrives after the close, or a return to it.
    func testOpenClosedBeforeContentRecordsNothing() async throws {
        let demo = try await DemoReplica.make(self, now: now)
        let model = model(demo)
        model.appeared()
        clock.advance(1)
        model.disappeared()
        XCTAssertEqual(recorder.samples, [])

        clock.advance(1)
        try await feed(demo, ["Hello."])
        try await waitForFeed(model, ["Hello."])
        model.appeared()
        try await feed(demo, ["Hello.", "Again."])
        try await waitForFeed(model, ["Hello.", "Again."])
        XCTAssertEqual(recorder.samples, [])
        model.disappeared()
    }

    func testReturnFromSubagentIsNotASecondOpen() async throws {
        let demo = try await DemoReplica.make(self, now: now)
        let model = model(demo)
        model.appeared()
        clock.advance(0.5)
        try await feed(demo, ["Hello."])
        try await waitForFeed(model, ["Hello."])
        model.disappeared()
        clock.advance(5)
        model.appeared()
        try await feed(demo, ["Hello.", "Again."])
        try await waitForFeed(model, ["Hello.", "Again."])
        XCTAssertEqual(recorder.samples, [Sample(kind: .sessionChatRequest, ms: 500)])
        model.disappeared()
    }

    /// The workchat shows "Session not found" whatever the chat holds: that is no confirm of the open.
    func testMissingSessionRecordsNoOpen() async throws {
        let demo = try await DemoReplica.make(self, now: now)
        let model = model(demo)
        model.appeared()
        model.noteSession(isMissing: true)
        clock.advance(1)
        try await feed(demo, ["Hello."])
        try await waitForFeed(model, ["Hello."])
        XCTAssertEqual(recorder.samples, [])
        model.disappeared()
    }

    // MARK: - A sent line

    func testSentLineRecordsWhenShown() async throws {
        let demo = try await DemoReplica.make(self, now: now)
        let model = openScreen(demo)
        clock.advance(10)
        model.noteOutgoing([line("a", "Run the linter.")])
        clock.advance(1)
        // The outbox reports the row again on every change of its state: the send keeps its first time.
        model.noteOutgoing([line("a", "Run the linter.")])
        model.noteOutgoing([])
        XCTAssertEqual(recorder.inputs, [], "not in the feed yet")
        clock.advance(1.4)
        try await feed(demo, ["Run the linter."])
        try await waitForFeed(model, ["Run the linter."])
        XCTAssertEqual(recorder.inputs, [2400])

        clock.advance(1)
        try await feed(demo, ["Run the linter.", "Again."])
        try await waitForFeed(model, ["Run the linter.", "Again."])
        XCTAssertEqual(recorder.inputs, [2400], "one sample per line")
        model.disappeared()
    }

    func testTwoLinesInOneRecordGiveTwoSamples() async throws {
        let demo = try await DemoReplica.make(self, now: now)
        let model = openScreen(demo)
        clock.advance(10)
        model.noteOutgoing([line("a", "First.")])
        clock.advance(1)
        model.noteOutgoing([line("a", "First."), line("b", "Second.")])
        model.noteOutgoing([])
        clock.advance(2)
        try await feed(demo, ["First.", "Second."])
        try await waitForFeed(model, ["First.", "Second."])
        XCTAssertEqual(recorder.inputs.sorted(), [2000, 3000])
        model.disappeared()
    }

    /// The feed can show the line before its echo takes the row out of the outbox.
    func testLineShownBeforeItLeavesTheOutboxRecordsOnce() async throws {
        let demo = try await DemoReplica.make(self, now: now)
        let model = openScreen(demo)
        clock.advance(10)
        model.noteOutgoing([line("a", "Run the linter.")])
        clock.advance(0.7)
        try await feed(demo, ["Run the linter."])
        try await waitForFeed(model, ["Run the linter."])
        XCTAssertEqual(recorder.inputs, [700])
        clock.advance(3)
        model.noteOutgoing([line("a", "Run the linter.")])
        model.noteOutgoing([])
        try await feed(demo, ["Run the linter.", "Again."])
        try await waitForFeed(model, ["Run the linter.", "Again."])
        XCTAssertEqual(recorder.inputs, [700])
        model.disappeared()
    }

    /// The outbox can reach the screen after the feed that already has the line: it was never seen on its way.
    func testRowAlreadyShownGetsNoSample() async throws {
        let demo = try await DemoReplica.make(self, now: now)
        let model = openScreen(demo)
        clock.advance(10)
        try await feed(demo, ["Run the linter."])
        try await waitForFeed(model, ["Run the linter."])
        model.noteOutgoing([line("a", "Run the linter.")])
        clock.advance(3)
        try await feed(demo, ["Run the linter.", "Again."])
        try await waitForFeed(model, ["Run the linter.", "Again."])
        XCTAssertEqual(recorder.inputs, [])
        model.disappeared()
    }

    /// The replica loses the session for a moment: the row leaves the outbox and comes back, still one send.
    func testRecordGoneAndBackGivesOneSample() async throws {
        let demo = try await DemoReplica.make(self, now: now)
        let model = openScreen(demo)
        clock.advance(10)
        model.noteOutgoing([line("a", "Run the linter.")])
        clock.advance(1)
        model.noteOutgoing([], isRead: false)
        model.noteOutgoing([line("a", "Run the linter.")])
        clock.advance(1)
        try await feed(demo, ["Run the linter."])
        try await waitForFeed(model, ["Run the linter."])
        XCTAssertEqual(recorder.inputs, [2000])
        model.disappeared()
    }

    /// The clock stops while the device sleeps: nothing is timed across a stay in the background.
    func testBackgroundDropsPendingTimes() async throws {
        let demo = try await DemoReplica.make(self, now: now)
        let model = openScreen(demo)
        clock.advance(10)
        // One line still in the outbox when the app leaves, one past it; the open shows nothing yet.
        model.noteOutgoing([line("a", "First."), line("b", "Second.")])
        model.noteOutgoing([line("b", "Second.")])
        clock.advance(1)
        model.enteredBackground()
        clock.advance(1)
        try await feed(demo, ["First.", "Second."])
        try await waitForFeed(model, ["First.", "Second."])
        XCTAssertEqual(recorder.samples, [], "neither the lines nor the open")
        model.disappeared()
    }

    func testLinePastSentLimitRecordsNothing() async throws {
        let demo = try await DemoReplica.make(self, now: now)
        let limit = AsyncStream.makeStream(of: Void.self)
        let model = model(demo) { for await _ in limit.stream {} }
        model.noteOutgoing([])
        model.appeared()
        model.noteOutgoing([line("a", "Run the linter.")])
        model.noteOutgoing([])
        XCTAssertEqual(model.sentLines.map(\.id), ["a"])
        clock.advance(90)
        limit.continuation.finish()
        try await pollBounded({ model.sentLines.isEmpty }, "the limit never dropped the line")
        clock.advance(5)
        try await feed(demo, ["Run the linter."])
        try await waitForFeed(model, ["Run the linter."])
        XCTAssertEqual(recorder.inputs, [])
        model.disappeared()
    }

    /// A line that comes back failed, past its sent bubble, is no longer timed.
    func testLineBackAsFailedRecordsNothing() async throws {
        let demo = try await DemoReplica.make(self, now: now)
        let model = openScreen(demo)
        clock.advance(10)
        model.noteOutgoing([line("a", "Run the linter.")])
        model.noteOutgoing([], isRead: false)
        let failed = SessionChatViewModel.Outgoing(id: "a", text: "Run the linter.", sentAt: now.addingTimeInterval(-10), failed: true)
        model.noteOutgoing([failed])
        clock.advance(1)
        try await feed(demo, ["Run the linter."])
        try await waitForFeed(model, ["Run the linter."])
        XCTAssertEqual(recorder.inputs, [])
        model.disappeared()
    }

    /// The row is back in the outbox while its sent bubble waits: the 90 s end its timing all the same.
    func testRowBackPastSentLimitRecordsNothing() async throws {
        let demo = try await DemoReplica.make(self, now: now)
        let limit = AsyncStream.makeStream(of: Void.self)
        let model = model(demo) { for await _ in limit.stream {} }
        model.noteOutgoing([])
        model.appeared()
        model.noteOutgoing([line("a", "Run the linter.")])
        model.noteOutgoing([], isRead: false)
        model.noteOutgoing([line("a", "Run the linter.")])
        clock.advance(90)
        limit.continuation.finish()
        try await pollBounded({ model.sentLines.isEmpty }, "the limit never dropped the line")
        clock.advance(5)
        try await feed(demo, ["Run the linter."])
        try await waitForFeed(model, ["Run the linter."])
        XCTAssertEqual(recorder.inputs, [])
        model.disappeared()
    }

    /// The app was killed: the new screen never sent the line, whether its row is gone or still in the outbox.
    func testNewModelRecordsNothingForAnOldLine() async throws {
        for rows in [[], [line("a", "Run the linter.")]] {
            let demo = try await DemoReplica.make(self, now: now)
            let model = model(demo)
            // The screen is built before the replica is read: the outbox is not known to be empty yet.
            model.noteOutgoing([], isRead: false)
            model.appeared()
            model.noteOutgoing(rows)
            clock.advance(2)
            model.noteOutgoing([])
            try await feed(demo, ["Run the linter."])
            try await waitForFeed(model, ["Run the linter."])
            XCTAssertEqual(recorder.inputs, [], "\(rows.count) rows")
            model.disappeared()
        }
    }

    func testClockSteppedBackRecordsNothing() async throws {
        let demo = try await DemoReplica.make(self, now: now)
        let model = openScreen(demo)
        model.noteOutgoing([line("a", "Run the linter.")])
        model.noteOutgoing([])
        clock.advance(-5)
        try await feed(demo, ["Run the linter."])
        try await waitForFeed(model, ["Run the linter."])
        XCTAssertTrue(model.sentLines.isEmpty, "shown")
        XCTAssertEqual(recorder.samples, [], "neither the line nor the open")
        model.disappeared()
    }

    func testScreenClosedBeforeLineShownRecordsNothing() async throws {
        let demo = try await DemoReplica.make(self, now: now)
        let model = openScreen(demo)
        clock.advance(10)
        // One line still in the outbox at the close, one past it.
        model.noteOutgoing([line("a", "First."), line("b", "Second.")])
        model.noteOutgoing([line("b", "Second.")])
        clock.advance(1)
        model.disappeared()
        clock.advance(1)
        try await feed(demo, ["First.", "Second."])
        try await waitForFeed(model, ["First.", "Second."])
        XCTAssertEqual(recorder.inputs, [])
    }

    func testSenderWithoutChatModelRecordsNothing() async throws {
        let demo = try await DemoReplica.make(self, now: now)
        // The session's chat was open once and is gone: nothing keeps its closure.
        var closed: SessionChatViewModel? = openScreen(demo)
        closed?.disappeared()
        weak var gone = closed
        closed = nil
        try await pollBounded({ gone == nil }, "the closed chat is still alive")

        let outbox = ActionOutbox(transport: try TestPhone.transport(), store: demo.store, deviceID: DemoSeed.device.deviceID)
        let isSent = try await SessionInputSender.sending(through: outbox, store: demo.store).send(sessionID: 17, text: "Run the linter.")
        XCTAssertTrue(isSent)
        try await feed(demo, ["Run the linter."])
        XCTAssertEqual(recorder.samples, [])
        XCTAssertEqual(try demo.store.confirmSamples(since: .distantPast), [])
    }

    /// The workchat shows "Session not found" instead of the feed: a line is not seen then, nor timed later.
    func testMissingSessionDropsSentLines() async throws {
        let demo = try await DemoReplica.make(self, now: now)
        let model = openScreen(demo)
        clock.advance(10)
        // One line still in the outbox when the session goes, one past it.
        model.noteOutgoing([line("a", "First."), line("b", "Second.")])
        model.noteOutgoing([line("b", "Second.")])
        clock.advance(1)
        model.noteSession(isMissing: true)
        try await feed(demo, ["First."])
        try await waitForFeed(model, ["First."])
        XCTAssertEqual(recorder.inputs, [])
        model.noteSession(isMissing: false)
        clock.advance(1)
        try await feed(demo, ["First.", "Second."])
        try await waitForFeed(model, ["First.", "Second."])
        XCTAssertEqual(recorder.inputs, [])
        model.disappeared()
    }

    // MARK: - The screen

    /// The workchat hands its outbox to the model: a line sent on it is timed, one queued before it opened is not.
    func testWorkchatTimesOnlyTheLineSentOnIt() async throws {
        let demo = try await DemoReplica.make(self, now: now)
        let root = try await WorkbenchHostedDemo.root(self)
        let env = root.env
        func send(_ text: String) async throws {
            let isSent = try await env.sessionInputs.send(sessionID: 10, text: text)
            XCTAssertTrue(isSent)
            try await pollBounded({
                env.workbenchReplica.snapshot.pending.contains { $0.action.params["text"] == .string(text) }
            }, "the line never came to the outbox")
        }
        try await send("Before.")
        let ticks: () -> AsyncStream<Void> = { AsyncStream { _ in } }
        let requester = SessionChatRequester(ticks: ticks, send: { _ in }) // swiftlint:disable:this trailing_closure
        let recorder = recorder
        let host = HostedStack(
            WorkchatView(replica: env.workbenchReplica, sessionID: 10, store: demo.store, requester: requester) {
                recorder.samples.append(Sample(kind: $0, ms: $1))
            }
            .environment(\.scenePhase, .active),
            env: env, linking: root.linking)
        defer { host.close() }
        _ = host.pump { false }
        try await pollBounded({ recorder.samples.map(\.kind) == [.sessionChatRequest] }, "the open was not timed")

        try await send("After.")
        _ = host.pump { false }
        // After both sends. Not from `now`: XCTest makes every test case before the first one runs, so in a long run
        // `now` can be minutes older than the sends, and a line dated before its send is not that send's.
        let later = Date().addingTimeInterval(60)
        let entries: [[String: Any]] = ["Before.", "After."].map {
            ["id": $0, "kind": "owner", "at": DemoSeed.JSON.stamp(later), "text": $0]
        }
        let json: [String: Any] = ["session_id": 10, "live": true, "entries_more": 0, "entries": entries]
        try await demo.hub.save([DemoSeed.record(kind: .sessionChat, id: 10, json: json, modifiedAt: later)])
        try await demo.sync()
        try await pollBounded({ !recorder.inputs.isEmpty }, "the sent line was not timed")
        XCTAssertEqual(recorder.inputs.count, 1, "the line queued before the screen is not timed")
    }
}
