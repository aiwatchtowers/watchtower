import XCTest
import AppKit
import GRDB
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// A process that records what was typed into it — by the stand-in session
/// host (`FakeHostDelivery`), the only way a line reaches it.
@MainActor
private final class LineProbeSession: TerminalSessionProcess {
    let view = NSView()
    let pid: pid_t = 0
    var onExit: ((Int32?) -> Void)?
    /// The center's owner-input callback (`FakeHostDelivery.ownerInputRelay`).
    private var centerOwnerInput: (([UInt8]) -> Void)?
    var onOwnerInput: (([UInt8]) -> Void)? {
        get { host.ownerInputRelay(to: centerOwnerInput) }
        set { centerOwnerInput = newValue }
    }
    var onDeliveryEvent: ((SessionHostDeliveryEvent) -> Void)?
    var bracketedPasteMode = true
    private(set) var inputs: [[UInt8]] = []
    let host = FakeHostDelivery()
    /// False: a v1-only host, the app types the line itself.
    var hostDelivers = true
    /// The host announced `native_line`.
    var nativeLine: Bool { host.nativeLine }

    init() {
        host.write = { [weak self] in self?.inputs.append($0) }
        host.bracketedPaste = { [weak self] in self?.bracketedPasteMode ?? false }
        host.event = { [weak self] in self?.onDeliveryEvent?($0) }
    }

    func start(_ launch: TerminalLaunch) { host.newRun() }
    func detach() {}
    func sendInput(_ bytes: [UInt8]) { inputs.append(bytes) }

    func deliver(_ line: SessionDeliverLine, check: @escaping @MainActor () async -> DeliverCheckReply) async -> DeliverOutcome {
        await host.deliver(line, check: check)
    }
}

/// The session's own channel in the stand-in host: each native send waits
/// for the test's `confirm` (the channel's confirmation), no wall clock.
@MainActor
private final class NativeChannel {
    private(set) var started: [String] = []
    private var waiting: [CheckedContinuation<DeliverOutcome, Never>] = []
    var inFlight: Int { waiting.count }

    func send(_ line: SessionDeliverLine) async -> DeliverOutcome {
        started.append(line.text)
        return await withCheckedContinuation { waiting.append($0) }
    }

    func confirm(_ outcome: DeliverOutcome = .submitted) {
        guard !waiting.isEmpty else { return }
        waiting.removeFirst().resume(returning: outcome)
    }
}

/// The state reads' outcome, switched by a test.
private final class ReadGate: @unchecked Sendable {
    private let lock = NSLock()
    private var failing = true

    var fails: Bool {
        get { lock.withLock { failing } }
        set { lock.withLock { failing = newValue } }
    }

    func throwIfFailing() throws {
        if fails { throw CancellationError() }
    }
}

/// One hook-plugin session's stored row, changed by a test.
private final class StateRow: @unchecked Sendable {
    private let lock = NSLock()
    private var row: SessionAgentStateRow

    init(id: Int64) {
        row = SessionAgentStateRow(id: id, projectID: nil, title: "s", agentState: nil,
                                   agentStateAt: "2999-01-01T00:00:00.000Z", workbenchName: nil)
        row.kind = "opencode"
    }

    func set(_ state: String, watchIssue: String?) {
        lock.withLock {
            row.agentState = state
            row.agentWatchIssue = watchIssue
        }
    }

    func read() -> [SessionAgentStateRow] { lock.withLock { [row] } }
}

/// `SessionLineDelivery` (mobile POC spec §6.6): the one path a line takes
/// into a session's prompt — an ask's answer or another line — under
/// PROJ-12's rules, with one queue per session.
@MainActor
final class SessionLineDeliveryTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!
    private var defaults: UserDefaults!
    private var folder: URL!
    private var processes: [LineProbeSession] = []
    private var center: TerminalCenter!
    /// Runs in the pause between a line's paste and its Return.
    private var onPause: (() async -> Void)?

    nonisolated private static let questions = #"{"questions":[{"id":"a","question":"Flag?","options":[{"label":"Yes"},{"label":"No"}]}]}"#
    private static let otherLine = "Please wrap up: update the board, then call finish_session with a short summary."

    override func setUpWithError() throws {
        (pool, path) = try TestDatabase.createPool()
        defaults = try XCTUnwrap(UserDefaults(suiteName: "SessionLineDeliveryTests-\(UUID().uuidString)"))
        folder = FileManager.default.temporaryDirectory.appendingPathComponent("wt lines \(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        processes = []
        onPause = nil
        center = TerminalCenter(
            makeProcess: { [weak self] in
                let process = LineProbeSession()
                process.host.pause = { [weak self] _ in await self?.onPause?() }
                self?.processes.append(process)
                return process
            },
            signaller: ProcessGroupSignaller(signal: { _, _ in }, isAlive: { _ in false }, sleep: { _ in })
        )
        center.shell = { "/bin/zsh" }
        center.copyToClipboard = { _ in }
    }

    override func tearDown() {
        try? FileManager.default.removeItem(at: folder)
        TestDatabase.cleanup(path: path)
        super.tearDown()
    }

    private var typed: [[UInt8]] { processes.flatMap(\.inputs) }
    private var typedText: [String] { typed.map { String(bytes: $0, encoding: .utf8) ?? "" } }

    /// Hooks reported this run and every read fresh, so a line may be
    /// submitted; the held hint's wait never ends by itself.
    private func makeVM(agentStates: SessionAgentStateCenter? = nil) -> WorkbenchesViewModel {
        let vm = WorkbenchesViewModel(dbPool: pool, cli: WorkbenchCLI(runner: FakeCLIRunner()), defaults: defaults,
                                      terminalCenter: center, agentStates: agentStates)
        vm.asks.holdSleep = { _ in
            let (stream, continuation) = AsyncStream<Never>.makeStream()
            for await _ in stream {} // ends only when its task is cancelled
            continuation.finish()
        }
        if agentStates == nil {
            vm.lineDelivery.hasHookState = { _ in true }
            vm.lineDelivery.refreshStates = { true }
        }
        return vm
    }

    /// A workbench with one running session (a shell) and an open ask from it.
    private func seed(kind: TerminalSession.Kind = .shell) async throws -> (project: Int64, session: TerminalSession, ask: Int64) {
        let acme = folder.path
        let seeded = try await pool.write { d in
            let p = try TestDatabase.insertWorkbench(d, folder: acme)
            let s = try TerminalSessionQueries.create(d, .init(
                projectID: p, kind: kind, title: "zsh", folderPath: acme,
                agentSessionID: kind == .shell ? nil : UUID().uuidString.lowercased()
            ))
            let ask = try TestDatabase.insertOwnerAsk(d, projectID: p, sessionID: s.id, payload: Self.questions)
            return (p, s, ask)
        }
        center.start(seeded.1, fresh: true)
        return seeded
    }

    private func answerableAsk(_ vm: WorkbenchesViewModel, project: Int64, id: Int64) async throws -> OwnerAsk {
        await vm.asks.load(projectID: project)
        vm.asks.drafts.update(id) { $0.picks["a"] = .init(labels: ["Yes"]) }
        return try XCTUnwrap(vm.asks.openAsks[project]?.first { $0.id == id })
    }

    // MARK: - Lost events (PROJ-12)

    /// Every line there is, by its key.
    private static let everyKey: [SessionLineDelivery.LineKey] = [
        .ask(1), .review(2), .specReview(3), .specReviewQuestion(4), .input("action-1"), .workchat(UUID()), .watchmanCorrection(5)
    ]

    /// Watchtower lost the agent's events: a permission prompt may be up with
    /// nobody to tell, so no line of any kind is pasted; each stays held and
    /// goes once the events are there again.
    func testLostEventsHoldEveryLine() async throws {
        let (_, s, _) = try await seed()
        for key in Self.everyKey {
            let vm = makeVM()
            var lost = true
            vm.lineDelivery.eventsLost = { $0 == s.id && lost }
            var events: [SessionLineDelivery.HeldEvent] = []
            let before = typed.count

            let delivery = await vm.lineDelivery.deliverLine("line", key: key, sessionID: s.id) { events.append($0) }
            await vm.lineDelivery.deliverHeld()

            XCTAssertEqual(delivery, .held, "\(key)")
            XCTAssertEqual(vm.lineDelivery.holdCause(key), .eventsLost, "\(key)")
            XCTAssertEqual(events, [.eventsLost], "\(key)")
            XCTAssertEqual(vm.lineDelivery.heldKeys(sessionID: s.id), [key])
            XCTAssertEqual(typed.count, before, "nothing pasted: \(key)")

            lost = false
            await vm.lineDelivery.deliverHeld()
            XCTAssertEqual(events, [.eventsLost, .tried(.submitted)], "\(key)")
        }
    }

    /// The loss becomes known between the paste and the Return: no Return.
    func testLostEventsAfterThePasteGetNoReturn() async throws {
        let (_, s, _) = try await seed()
        for (index, key) in Self.everyKey.enumerated() {
            let vm = makeVM()
            var lost = false
            vm.lineDelivery.eventsLost = { _ in lost }
            onPause = { lost = true }

            let delivery = await vm.lineDelivery.deliverLine("line", key: key, sessionID: s.id) { _ in }

            XCTAssertEqual(delivery, .typed, "\(key)")
            XCTAssertEqual(typed.count, index + 1, "one paste: \(key)")
            XCTAssertFalse(typed.contains([0x0D]), "no Return: \(key)")
            // The next key starts over an empty prompt.
            processes.last?.onExit?(0)
            center.start(s, fresh: false)
        }
    }

    /// The app's wiring, by the mark alone: a permission prompt held the
    /// line, then the stream was lost and a late hook stored idle. The line
    /// is still held and the owner's keys still count as the dialog's. The
    /// next run's brief has the line, and that run takes the next one.
    func testAnApprovalThenLostStillHoldsUntilANewRun() async throws {
        let (_, s, _) = try await seed(kind: .claude)
        let rows = StateRow(id: s.id)
        rows.set("approval", watchIssue: nil)
        let agentStates = SessionAgentStateCenter(
            dbPool: pool, terminalCenter: center, interval: .seconds(3600), notifier: RecordingSessionNotifier(),
            notificationCenter: NotificationCenter()
        ) { _ in rows.read() }
        let vm = makeVM(agentStates: agentStates)
        var events: [SessionLineDelivery.HeldEvent] = []

        let delivery = await vm.lineDelivery.deliverLine(Self.otherLine, key: .input("a"), sessionID: s.id) { events.append($0) }
        await vm.lineDelivery.settled()
        XCTAssertEqual(delivery, .held)
        XCTAssertEqual(vm.lineDelivery.holdCause(.input("a")), .needsApproval)

        for state in ["working", "waiting"] {
            rows.set(state, watchIssue: "unreadable")
            await agentStates.poll()
            await vm.lineDelivery.settled()
            XCTAssertEqual(events.last, .eventsLost, state)
            XCTAssertTrue(center.inputAnswersDialog(s.id), "the prompt hint stays on: \(state)")
        }
        XCTAssertTrue(typed.isEmpty)
        XCTAssertEqual(vm.lineDelivery.heldKeys(sessionID: s.id), [.input("a")])

        processes[0].onExit?(0)
        center.start(s, fresh: false)
        rows.set("waiting", watchIssue: nil)
        await agentStates.poll()
        await vm.lineDelivery.settled()
        XCTAssertEqual(events.last, .tried(.noSession), "the new run's brief has it")
        XCTAssertTrue(typed.isEmpty)
        XCTAssertFalse(center.inputAnswersDialog(s.id))
        let next = await vm.lineDelivery.deliverLine("next", key: .input("b"), sessionID: s.id) { _ in }
        XCTAssertEqual(next, .submitted)
    }

    // MARK: - Native lines (P9, P17, P25)

    private func waitUntil(_ condition: () -> Bool) async {
        while !condition() { await Task.yield() }
    }

    /// A running session whose host announced `native_line`; its native
    /// sends wait on the returned channel.
    private func nativeSession() async throws -> (TerminalSession, WorkbenchesViewModel, NativeChannel) {
        let (_, s, _) = try await seed()
        let channel = NativeChannel()
        for process in processes {
            process.host.nativeLine = true
            process.host.nativeSend = { await channel.send($0) }
        }
        let vm = makeVM()
        vm.lineDelivery.conversation = { _ in Self.conversationID }
        return (s, vm, channel)
    }

    /// A redacted placeholder for the conversation the session's row holds.
    private static let conversationID = "conv-1"

    private static let answerLine = "Ask #7 answered — read it with get_ask 7."
    private static let reviewLine = "Review round #3 sent (1 comment) — read it with get_review 3 using the watchtower-workbench skill."

    func testGoesNativeForEveryLineKey() {
        let keys: [(SessionLineDelivery.LineKey, Bool)] = [
            (.ask(1), true), (.review(2), true), (.specReview(3), true), (.specReviewQuestion(4), true),
            (.input("action-1"), false), (.input("watchman-correction:5"), false),
            (.workchat(UUID()), false), (.watchmanCorrection(6), false)
        ]
        for (key, native) in keys {
            XCTAssertEqual(key.goesNative, native, "\(key)")
        }
    }

    /// The channel did not confirm the line: it may have arrived, so it is
    /// neither typed nor queued again, and no later read sends it.
    func testUnknownIsNotTypedAndNotRetried() async throws {
        let (s, vm, _) = try await nativeSession()
        processes[0].host.nativeSend = { _ in .unknown }
        var events: [SessionLineDelivery.HeldEvent] = []

        let delivery = await vm.lineDelivery.deliverLine(Self.answerLine, key: .ask(7), sessionID: s.id) {
            events.append($0)
        }

        XCTAssertEqual(delivery, .unknown)
        XCTAssertEqual(processes[0].host.lines.map(\.allowNative), [true])
        XCTAssertTrue(typed.isEmpty)
        XCTAssertTrue(vm.lineDelivery.heldKeys(sessionID: s.id).isEmpty)
        vm.lineDelivery.statesRead()
        await vm.lineDelivery.settled()
        XCTAssertEqual(processes[0].host.lines.count, 1, "never sent again")
        XCTAssertTrue(events.isEmpty)
    }

    /// A native line the host held (`native_busy`) goes on the next read.
    func testHeldNativeReasonIsRetried() async throws {
        let (s, vm, _) = try await nativeSession()
        var answers: [DeliverOutcome] = [.held("native_busy"), .submitted]
        processes[0].host.nativeSend = { _ in answers.removeFirst() }
        var events: [SessionLineDelivery.HeldEvent] = []

        let delivery = await vm.lineDelivery.deliverLine(Self.reviewLine, key: .review(3), sessionID: s.id) {
            events.append($0)
        }

        XCTAssertEqual(delivery, .held)
        XCTAssertEqual(vm.lineDelivery.heldKeys(sessionID: s.id), [.review(3)])
        vm.lineDelivery.statesRead()
        await vm.lineDelivery.settled()
        XCTAssertEqual(events, [.tried(.submitted)])
        XCTAssertEqual(processes[0].host.lines.map(\.allowNative), [true, true])
        XCTAssertTrue(typed.isEmpty)
    }

    /// REVIEW-04 under P17: a review round's line goes through the channel
    /// beside the owner's half-typed text — nothing typed over the draft.
    func testReviewLineGoesNativeBesideADraft() async throws {
        let (s, vm, _) = try await nativeSession()
        processes[0].host.nativeSend = { _ in .submitted }
        processes[0].onOwnerInput?(Array("fix the".utf8))
        XCTAssertTrue(center.promptHoldsText(s.id))

        let delivery = await vm.lineDelivery.deliverLine(Self.reviewLine, key: .review(3), sessionID: s.id) { _ in }

        XCTAssertEqual(delivery, .submitted)
        XCTAssertEqual(processes[0].host.lines.map(\.allowNative), [true])
        XCTAssertEqual(processes[0].host.lines.first?.text, Self.reviewLine)
        XCTAssertTrue(typed.isEmpty, "nothing typed over the draft: \(typedText)")
        XCTAssertTrue(center.promptHoldsText(s.id), "the owner's draft is still there")
    }

    /// A native line cut off (`unknown`) never asks the owner for a Return.
    func testBrokenNativeLineNeverAsksForReturn() async throws {
        let (s, vm, _) = try await nativeSession()
        processes[0].host.nativeSend = { _ in .unknown }

        let delivery = await vm.lineDelivery.deliverLine(Self.answerLine, key: .ask(7), sessionID: s.id) { _ in }

        XCTAssertEqual(delivery, .unknown)
        XCTAssertNotEqual(delivery, .typed)
        XCTAssertTrue(typed.isEmpty)
        XCTAssertFalse(center.pasteHints.contains(s.id), "no paste hint")
        XCTAssertFalse(vm.lineDelivery.wasCutOff(.ask(7)))
    }

    /// P9: a native line waiting for its confirmation holds no paste.
    func testPasteDoesNotWaitForANativeSend() async throws {
        let (s, vm, channel) = try await nativeSession()
        let answer = Task { await vm.lineDelivery.deliverLine(Self.answerLine, key: .ask(7), sessionID: s.id) { _ in } }
        await waitUntil { channel.inFlight == 1 }
        XCTAssertFalse(center.promptHoldsText(s.id), "a native line in flight holds no prompt")

        // 1. A Workchat line goes at once, never queued.
        let chat = await vm.lineDelivery.deliverLine("first", key: .workchat(UUID()), sessionID: s.id) { _ in }
        XCTAssertEqual(chat, .submitted)
        XCTAssertEqual(typed.count, 2)
        XCTAssertTrue(typedText.first?.contains("first") == true)

        // 2. One held before goes at the next state read.
        vm.lineDelivery.refreshStates = { false }
        var heldEvents: [SessionLineDelivery.HeldEvent] = []
        let held = await vm.lineDelivery.deliverLine("second", key: .workchat(UUID()), sessionID: s.id) {
            heldEvents.append($0)
        }
        XCTAssertEqual(held, .held)
        vm.lineDelivery.refreshStates = { true }
        vm.lineDelivery.statesRead()
        await vm.lineDelivery.settled()
        XCTAssertEqual(heldEvents, [.tried(.submitted)])
        XCTAssertEqual(channel.inFlight, 1, "the answer still waits")

        // 3. Two native lines still go one after the other.
        var reviewEvents: [SessionLineDelivery.HeldEvent] = []
        let review = await vm.lineDelivery.deliverLine(Self.reviewLine, key: .review(3), sessionID: s.id) {
            reviewEvents.append($0)
        }
        XCTAssertEqual(review, .queued)
        XCTAssertEqual(channel.started, [Self.answerLine])
        channel.confirm()
        let answered = await answer.value
        XCTAssertEqual(answered, .submitted)
        await waitUntil { channel.started.count == 2 }
        XCTAssertEqual(channel.started, [Self.answerLine, Self.reviewLine])
        channel.confirm()
        await vm.lineDelivery.settled()
        XCTAssertEqual(reviewEvents, [.tried(.submitted)])
        XCTAssertEqual(typed.count, 4, "the native lines typed nothing")

        // 4. Without `native_line` every line shares one queue, as today.
        processes[0].host.nativeLine = false
        var queued: SessionLineDelivery.Delivery?
        onPause = { [weak vm] in
            guard let vm, queued == nil else { return }
            queued = await vm.lineDelivery.deliverLine("third", key: .workchat(UUID()), sessionID: s.id) { _ in }
        }
        let pasted = await vm.lineDelivery.deliverLine(Self.answerLine, key: .ask(8), sessionID: s.id) { _ in }
        XCTAssertEqual(pasted, .submitted)
        XCTAssertEqual(queued, .queued)
        await vm.lineDelivery.settled()
        XCTAssertEqual(processes[0].host.lines.suffix(2).map(\.allowNative), [false, false])
        XCTAssertTrue(typedText.last { $0 != "\r" }?.contains("third") == true)
    }

    /// P25: an answer the host held (`native_busy`) and whose retry the
    /// session's channel did not confirm: the text under the ask changes
    /// from the held text to "may not have reached", and nothing asks for
    /// a Return.
    func testHeldAnswerThenUnknownTellsTheOwner() async throws {
        let (p, s, askID) = try await seed()
        var answers: [DeliverOutcome] = [.held("native_busy"), .unknown]
        processes[0].host.nativeLine = true
        processes[0].host.nativeSend = { _ in answers.removeFirst() }
        let vm = makeVM()
        vm.lineDelivery.conversation = { _ in Self.conversationID }
        let ask = try await answerableAsk(vm, project: p, id: askID)

        let delivery = await vm.asks.answer(ask)

        XCTAssertEqual(delivery, .held)
        XCTAssertEqual(vm.asks.answerNotices[askID]?.text, OwnerAsksViewModel.answerHeldNote)
        await vm.asks.deliverHeldAnswers()
        XCTAssertEqual(vm.asks.answerNotices[askID], .delivered(.unknown))
        XCTAssertEqual(vm.asks.answerNotices[askID]?.text, "May not have reached the session. The answer is saved.")
        XCTAssertTrue(typed.isEmpty, "nothing typed")
        XCTAssertNotEqual(center.answerHints[s.id], .typed, "no Return asked for")
        XCTAssertFalse(center.pasteHints.contains(s.id))
        XCTAssertEqual(processes[0].host.lines.map(\.allowNative), [true, true])
        await vm.asks.deliverHeldAnswers()
        XCTAssertEqual(processes[0].host.lines.count, 2, "never sent again")
        // Codex 5: the retried answer's warning stays in sight after the drawer is gone.
        XCTAssertEqual(vm.asks.quickNotices(projectID: p).map(\.ask.id), [askID])
    }

    /// Codex 5 (#3436 fix round 1): an answer sent from the drawer whose line
    /// the channel did not confirm closes the drawer, so its warning shows
    /// where the Quick notices do (banner and stack) until dismissed.
    func testAnUnconfirmedDrawerAnswerKeepsAVisibleWarning() async throws {
        let (p, _, askID) = try await seed()
        processes[0].host.nativeLine = true
        processes[0].host.nativeSend = { _ in .unknown }
        let vm = makeVM()
        vm.lineDelivery.conversation = { _ in Self.conversationID }
        let ask = try await answerableAsk(vm, project: p, id: askID)

        let delivery = await vm.asks.answer(ask)

        XCTAssertEqual(delivery, .unknown)
        let notices = vm.asks.quickNotices(projectID: p)
        XCTAssertEqual(notices.map(\.ask.id), [askID])
        XCTAssertEqual(notices.first.map { vm.asks.noticeText($0.notice, ask: $0.ask) },
                       OwnerAsksViewModel.answerUnknownNote)
        vm.asks.dismissNotice(askID: askID)
        XCTAssertTrue(vm.asks.quickNotices(projectID: p).isEmpty)
    }

    /// I1 / codex 8 (#3436 fix round 1): a native line writes nothing into
    /// the prompt, so the "press Return" bar of a line pasted before it stays.
    func testANativeLineKeepsAnotherLinesReturnBar() async throws {
        let (s, vm, _) = try await nativeSession()
        processes[0].host.nativeSend = { _ in .submitted }
        vm.lineDelivery.refreshStates = { true }
        vm.lineDelivery.hasHookState = { _ in false } // no hooks: the paste waits for the owner's Return
        let chat = await vm.lineDelivery.deliverLine("first", key: .workchat(UUID()), sessionID: s.id) { _ in }
        XCTAssertEqual(chat, .typed)
        XCTAssertTrue(center.pasteHints.contains(s.id))

        let answer = await vm.lineDelivery.deliverLine(Self.answerLine, key: .ask(7), sessionID: s.id) { _ in }

        XCTAssertEqual(answer, .submitted)
        XCTAssertTrue(center.pasteHints.contains(s.id), "the pasted line still asks for its Return")
    }

    /// Codex 1 (#3436 fix round 1): a native-kind line to a session whose
    /// row holds no conversation is pasted by the host, so it goes as a
    /// paste: without `allow_native`, and queued behind a paste in its pause
    /// rather than pasted beside it.
    func testANativeLineWithoutAConversationIsAPaste() async throws {
        let (s, vm, channel) = try await nativeSession()
        vm.lineDelivery.conversation = { _ in nil }
        var queued: SessionLineDelivery.Delivery?
        onPause = { [weak vm] in
            guard let vm, queued == nil else { return }
            queued = await vm.lineDelivery.deliverLine(Self.answerLine, key: .ask(7), sessionID: s.id) { _ in }
        }

        let chat = await vm.lineDelivery.deliverLine("first", key: .workchat(UUID()), sessionID: s.id) { _ in }

        XCTAssertEqual(chat, .submitted)
        XCTAssertEqual(queued, .queued)
        await vm.lineDelivery.settled()
        XCTAssertTrue(channel.started.isEmpty)
        XCTAssertEqual(processes[0].host.lines.map(\.allowNative), [false, false])
        XCTAssertTrue(typedText.last { $0 != "\r" }?.contains("get_ask 7") == true, "\(typedText)")
    }

    /// Codex 1: a native line with a conversation waits for a paste in its
    /// pause too — the host may still paste it (no usable channel).
    func testANativeLineWaitsForAPasteGoingNow() async throws {
        let (s, vm, channel) = try await nativeSession()
        var queued: SessionLineDelivery.Delivery?
        onPause = { [weak vm] in
            guard let vm, queued == nil else { return }
            queued = await vm.lineDelivery.deliverLine(Self.answerLine, key: .ask(7), sessionID: s.id) { _ in }
        }

        let chat = await vm.lineDelivery.deliverLine("first", key: .workchat(UUID()), sessionID: s.id) { _ in }

        XCTAssertEqual(chat, .submitted)
        XCTAssertEqual(queued, .queued)
        XCTAssertTrue(channel.started.isEmpty, "nothing sent during the paste's pause")
        await waitUntil { channel.inFlight == 1 }
        channel.confirm()
        await vm.lineDelivery.settled()
        XCTAssertEqual(channel.started, [Self.answerLine])
    }

    /// Codex r1 #1 (PROJ-12): the session starts a new run while the
    /// line's conversation is read, and the new run gets a paste. The line
    /// was meant for the old run: it goes nowhere, never queued under the
    /// new run's stamp. The paste queues behind the read (#3436: the line
    /// takes its place before the read) and goes once the line is dropped.
    func testANewRunDuringTheConversationReadDropsTheLine() async throws {
        let (s, vm, channel) = try await nativeSession()
        var release: CheckedContinuation<Void, Never>?
        var inPause = false
        onPause = {
            guard !inPause else { return } // only the first paste waits
            inPause = true
            await withCheckedContinuation { release = $0 }
        }
        var chat: Task<SessionLineDelivery.Delivery, Never>?
        vm.lineDelivery.conversation = { [weak self, weak vm] _ in
            guard let self, let vm, chat == nil else { return Self.conversationID }
            self.processes[0].onExit?(0)
            self.center.start(s, fresh: false)
            chat = Task { await vm.lineDelivery.deliverLine("first", key: .workchat(UUID()), sessionID: s.id) { _ in } }
            let chatFirst = await chat?.value
            XCTAssertEqual(chatFirst, .queued, "the paste waits for the line reading its conversation")
            return Self.conversationID
        }
        var events: [SessionLineDelivery.HeldEvent] = []

        let answer = await vm.lineDelivery.deliverLine(Self.answerLine, key: .ask(7), sessionID: s.id) { events.append($0) }

        XCTAssertEqual(answer, .noSession)
        XCTAssertFalse(vm.lineDelivery.heldKeys(sessionID: s.id).contains(.ask(7)), "not queued under the new run")
        await waitUntil { inPause } // the queued paste goes now
        release?.resume()
        for _ in 0..<100 { await Task.yield() }
        XCTAssertTrue(channel.started.isEmpty, "the old run's answer never reaches the new conversation")
        while channel.inFlight > 0 { channel.confirm() } // ends a wrong send, so a failing run does not hang
        await vm.lineDelivery.settled()
        XCTAssertTrue(events.isEmpty)
    }

    /// #3436 final review: a native-kind line takes its place before its
    /// conversation is read, so a native line and a paste that come during
    /// the read queue behind it, and the two native lines go in order.
    func testLinesDuringTheConversationReadQueueBehindIt() async throws {
        let (s, vm, channel) = try await nativeSession()
        var release: CheckedContinuation<Void, Never>?
        var reading = false
        vm.lineDelivery.conversation = { _ in
            guard !reading else { return Self.conversationID }
            reading = true
            await withCheckedContinuation { release = $0 }
            return Self.conversationID
        }
        let first = Task { await vm.lineDelivery.deliverLine(Self.answerLine, key: .ask(7), sessionID: s.id) { _ in } }
        await waitUntil { release != nil }
        var reviewEvents: [SessionLineDelivery.HeldEvent] = []
        var chatEvents: [SessionLineDelivery.HeldEvent] = []

        // In a task: a review line that went first would wait for its own confirmation.
        var review: SessionLineDelivery.Delivery?
        let reviewTry = Task {
            review = await vm.lineDelivery.deliverLine(Self.reviewLine, key: .review(3), sessionID: s.id) {
                reviewEvents.append($0)
            }
        }
        await waitUntil { review != nil || channel.inFlight > 0 }
        guard review != nil else {
            XCTFail("the review line went before the answer whose conversation was being read: \(channel.started)")
            while channel.inFlight > 0 { channel.confirm() }
            release?.resume()
            await reviewTry.value
            await waitUntil { channel.inFlight > 0 }
            while channel.inFlight > 0 { channel.confirm() }
            _ = await first.value
            await vm.lineDelivery.settled()
            return
        }
        let chat = await vm.lineDelivery.deliverLine("first", key: .workchat(UUID()), sessionID: s.id) {
            chatEvents.append($0)
        }

        XCTAssertEqual(review, .queued, "the later native line waits for the one reading its conversation")
        XCTAssertEqual(chat, .queued, "a paste waits too: the line being read may still go as a paste")
        XCTAssertTrue(typed.isEmpty)
        XCTAssertTrue(channel.started.isEmpty)
        release?.resume()
        await waitUntil { channel.inFlight == 1 }
        XCTAssertEqual(channel.started, [Self.answerLine])
        await vm.lineDelivery.settled()
        XCTAssertEqual(chatEvents, [.tried(.submitted)], "the paste goes beside the native send (P9)")
        XCTAssertTrue(reviewEvents.isEmpty, "the review line still waits for the answer's confirmation")
        channel.confirm()
        let answered = await first.value
        XCTAssertEqual(answered, .submitted)
        await waitUntil { channel.started.count == 2 }
        XCTAssertEqual(channel.started, [Self.answerLine, Self.reviewLine])
        channel.confirm()
        await vm.lineDelivery.settled()
        XCTAssertEqual(reviewEvents, [.tried(.submitted)])
    }

    /// Codex r1 #4: a native-kind line with no conversation (a paste) waits
    /// for a native send in flight — that send may be a fallback the host
    /// is pasting — instead of pasting beside it.
    func testANativeKindPasteWaitsForANativeSend() async throws {
        let (s, vm, channel) = try await nativeSession()
        let first = Task { await vm.lineDelivery.deliverLine(Self.answerLine, key: .ask(7), sessionID: s.id) { _ in } }
        await waitUntil { channel.inFlight == 1 }
        vm.lineDelivery.conversation = { _ in nil }
        var events: [SessionLineDelivery.HeldEvent] = []

        let second = await vm.lineDelivery.deliverLine(Self.reviewLine, key: .review(3), sessionID: s.id) { events.append($0) }

        XCTAssertEqual(second, .queued)
        XCTAssertTrue(typed.isEmpty, "nothing pasted beside the line in flight")
        channel.confirm()
        _ = await first.value
        await vm.lineDelivery.settled()
        XCTAssertEqual(events, [.tried(.submitted)])
        XCTAssertEqual(processes[0].host.lines.map(\.allowNative), [true, false])
    }

    /// Codex r1 #5: a native-capable review line the host pasted after all
    /// (no usable channel) and left typed replaces an earlier answer's
    /// "on the clipboard" bar with its own "press Return".
    func testANativeLinePastedAfterAllShowsItsReturnBar() async throws {
        let (s, vm, _) = try await nativeSession()
        processes[0].host.nativeFallsBack = true
        vm.lineDelivery.hasHookState = { _ in false } // no hooks: the line stays typed
        center.showAnswerHint(.copied, sessionID: s.id)

        let review = await vm.lineDelivery.deliverLine(Self.reviewLine, key: .review(3), sessionID: s.id) { _ in }

        XCTAssertEqual(review, .typed)
        XCTAssertEqual(processes[0].host.lines.map(\.allowNative), [true])
        XCTAssertNil(center.answerHints[s.id], "the old answer's clipboard bar is gone")
        XCTAssertTrue(center.pasteHints.contains(s.id), "the typed line asks for its Return")
    }

    /// Codex r2 #2 (PROJ-12): the session restarts between a native line's
    /// send and its reply: the new run shows no paste hint for it.
    func testARestartBetweenTheSendAndTheReplyShowsNoHint() async throws {
        let (s, vm, _) = try await nativeSession()
        processes[0].host.nativeFallsBack = true
        vm.lineDelivery.hasHookState = { _ in false }
        processes[0].host.event = { _ in } // the old run's event never reaches the new one
        processes[0].host.onRequest = { [weak self] in
            guard let self else { return }
            self.processes[0].host.onRequest = nil
            self.processes[0].onExit?(0)
            self.center.start(s, fresh: false)
        }

        _ = await vm.lineDelivery.deliverLine(Self.reviewLine, key: .review(3), sessionID: s.id) { _ in }

        XCTAssertFalse(center.pasteHints.contains(s.id), "the old run's line asks nothing of the new run")
    }

    /// Codex r2 #3: the paste hint of a native line left typed shows once,
    /// whichever of the reply and the `left_typed` event comes first; the
    /// owner's dismissal in between stays.
    func testADismissedHintDoesNotComeBackAfterTheEvent() async throws { try await dismissedHint(eventFirst: true) }
    func testADismissedHintDoesNotComeBackAfterTheReply() async throws { try await dismissedHint(eventFirst: false) }

    private func dismissedHint(eventFirst: Bool) async throws {
        do {
            let (s, vm, _) = try await nativeSession()
            let host = processes[0].host
            host.nativeFallsBack = true
            vm.lineDelivery.hasHookState = { _ in false }
            center.dismissClipboardHint(sessionID: s.id)
            if eventFirst {
                let relay = host.event
                host.event = { [weak self] event in
                    relay(event)
                    if event.kind == .leftTyped { self?.center.dismissClipboardHint(sessionID: s.id) }
                }
            } else {
                host.defersLeftTyped = true
            }

            let result = await vm.lineDelivery.deliverLine(Self.reviewLine, key: .review(3), sessionID: s.id) { _ in }
            XCTAssertEqual(result, .typed)
            if !eventFirst {
                XCTAssertTrue(center.pasteHints.contains(s.id), "the reply showed it")
                center.dismissClipboardHint(sessionID: s.id)
                host.sendDeferredEvents()
            }
            XCTAssertFalse(center.pasteHints.contains(s.id), "eventFirst=\(eventFirst): the dismissal stays")
        }
    }

    /// Codex r3: the reply comes before both host events. The `pasted` event
    /// clears the hint the reply showed; that is no dismissal, so the line's
    /// `left_typed` shows it again.
    func testAReplyBeforeBothEventsLeavesTheHintUp() async throws {
        let (s, vm, _) = try await nativeSession()
        let shown = await pasteHintAfter([.reply, .pasted, .leftTyped], session: s, vm: vm)
        XCTAssertTrue(shown.final, "the line sits unsubmitted: its hint is up")
    }

    /// Codex r3: every order of the reply and the line's two events ends
    /// right. The host sends a line's `pasted` before its `left_typed`, so a
    /// `pasted` after the `left_typed` is a later line's paste: the hint goes
    /// with it, and a reply after the event does not bring it back.
    func testThePasteHintEndsRightInEveryOrder() async throws {
        let (s, vm, _) = try await nativeSession()
        for order in Self.hintOrders {
            let shown = await pasteHintAfter(order, session: s, vm: vm)
            let expected = order.firstIndex(of: .pasted)! < order.firstIndex(of: .leftTyped)! // swiftlint:disable:this force_unwrapping
            XCTAssertEqual(shown.final, expected, "\(order)")
        }
    }

    /// Codex r2 #3, r3: whenever the owner dismisses the line's hint, in any
    /// order of the reply and the two events, it does not come back.
    func testADismissedHintStaysDismissedInEveryOrder() async throws {
        let (s, vm, _) = try await nativeSession()
        var dismissals = 0
        for order in Self.hintOrders {
            for step in order.indices {
                let shown = await pasteHintAfter(order, dismissingAfter: step, session: s, vm: vm)
                guard shown.dismissed else { continue }
                dismissals += 1
                XCTAssertFalse(shown.final, "\(order), dismissed after step \(step)")
            }
        }
        XCTAssertEqual(dismissals, 11, "every point where the hint was up")
    }

    /// Codex r4 #1 (PROJ-12): an answer pasted after all, its reply before
    /// its `left_typed`: the answer's typed bar takes over the line's "press
    /// Return". Once the owner dismisses that bar, or presses Return, the
    /// line's late `left_typed` asks for no Return of its own.
    func testATypedAnswerBarSpeaksForItsLineAfterDismissOrReturn() async throws {
        let (s, vm, _) = try await nativeSession()
        let host = processes[0].host
        host.nativeFallsBack = true
        host.defersLeftTyped = true
        vm.lineDelivery.hasHookState = { _ in false }
        let center: TerminalCenter = center
        let ends: [(String, () -> Void)] = [
            ("dismissed", { center.dismissClipboardHint(sessionID: s.id) }),
            ("submitted", { center.ownerInput(s.id, [0x0D]) })
        ]
        for (name, end) in ends {
            let result = await vm.lineDelivery.deliverLine(Self.answerLine, key: .ask(7), sessionID: s.id) { _ in }
            XCTAssertEqual(result, .typed, name)
            center.showAnswerHint(.typed, sessionID: s.id) // the asks drawer's bar for a typed answer
            end()
            XCTAssertNil(center.answerHints[s.id], name)
            host.sendDeferredEvents()
            XCTAssertFalse(center.pasteHints.contains(s.id), "\(name): no Return asked for again")
        }
    }

    /// Codex r4 #2 (PROJ-12): a review line pasted after all whose
    /// `left_typed` comes while an answer's clipboard bar is up shows no hint
    /// then. The owner's Dismiss of that bar pastes nothing, so the line's
    /// reply still asks for its Return.
    func testDismissingAnotherBarIsNoPasteOverALineLeftTyped() async throws {
        let (s, vm, _) = try await nativeSession()
        let host = processes[0].host
        host.nativeFallsBack = true
        host.defersLeftTyped = true
        vm.lineDelivery.hasHookState = { _ in false }
        center.showAnswerHint(.copied, sessionID: s.id)
        host.beforeTypedReply = { [weak self] in
            host.sendDeferredEvent(.leftTyped)
            XCTAssertFalse(self?.center.pasteHints.contains(s.id) ?? true, "the clipboard bar is up")
            self?.center.dismissClipboardHint(sessionID: s.id)
        }

        let review = await vm.lineDelivery.deliverLine(Self.reviewLine, key: .review(3), sessionID: s.id) { _ in }

        XCTAssertEqual(review, .typed)
        XCTAssertTrue(center.pasteHints.contains(s.id), "the line sits unsubmitted: its reply asks for Return")
    }

    private enum HintStep { case reply, pasted, leftTyped }

    private static let hintOrders: [[HintStep]] = [
        [.reply, .pasted, .leftTyped], [.reply, .leftTyped, .pasted], [.pasted, .reply, .leftTyped],
        [.pasted, .leftTyped, .reply], [.leftTyped, .reply, .pasted], [.leftTyped, .pasted, .reply]
    ]

    /// A native line pasted after all and left typed, in a fresh run of `s`:
    /// its reply and its `pasted` and `left_typed` events reach the app in
    /// `order`; the owner dismisses the bar after step `dismissingAfter` if
    /// it is up then. Whether the paste hint is up at the end.
    private func pasteHintAfter(
        _ order: [HintStep], dismissingAfter: Int? = nil, session s: TerminalSession, vm: WorkbenchesViewModel
    ) async -> (final: Bool, dismissed: Bool) {
        if let last = processes.last, center.states[s.id] == .running {
            last.onExit?(0)
            center.start(s, fresh: false)
        }
        let host = processes[processes.count - 1].host
        host.nativeLine = true
        host.nativeFallsBack = true
        host.defersPasted = true
        host.defersLeftTyped = true
        vm.lineDelivery.hasHookState = { _ in false }
        var dismissed = false
        let center: TerminalCenter = center
        func arrive(_ step: Int) {
            switch order[step] {
            case .reply: break // the reply is the end of `deliverLine`
            case .pasted: host.sendDeferredEvent(.pasted)
            case .leftTyped: host.sendDeferredEvent(.leftTyped)
            }
            if step == dismissingAfter, center.pasteHints.contains(s.id) {
                center.dismissClipboardHint(sessionID: s.id)
                dismissed = true
            }
        }
        let replyStep = order.firstIndex(of: .reply) ?? 0
        host.beforeTypedReply = { (0..<replyStep).forEach(arrive) }
        let result = await vm.lineDelivery.deliverLine(Self.reviewLine, key: .review(3), sessionID: s.id) { _ in }
        XCTAssertEqual(result, .typed, "\(order)")
        (replyStep..<order.count).forEach(arrive)
        host.beforeTypedReply = nil
        return (center.pasteHints.contains(s.id), dismissed)
    }

    /// Codex 2 (#3436 fix round 1): a held paste waiting beside a native
    /// line queued behind a native send in flight is not retried on every
    /// sweep: one state read tries it once, and the end of the native send
    /// is what lets the queued native line go.
    func testAQueuedNativeLineDoesNotChurnTheSweeps() async throws {
        let (s, vm, channel) = try await nativeSession()
        var reads = 0
        vm.lineDelivery.refreshStates = { reads += 1; return true }
        let first = Task { await vm.lineDelivery.deliverLine(Self.answerLine, key: .ask(7), sessionID: s.id) { _ in } }
        await waitUntil { channel.inFlight == 1 }
        let review = await vm.lineDelivery.deliverLine(Self.reviewLine, key: .review(3), sessionID: s.id) { _ in }
        XCTAssertEqual(review, .queued)
        vm.lineDelivery.refreshStates = { reads += 1; return false }
        let held = await vm.lineDelivery.deliverLine("second", key: .workchat(UUID()), sessionID: s.id) { _ in }
        XCTAssertEqual(held, .held)

        vm.lineDelivery.statesRead()
        for _ in 0..<100 { await Task.yield() }
        let afterOneSweep = reads
        for _ in 0..<100 { await Task.yield() }
        guard reads == afterOneSweep else {
            XCTFail("the sweeps wake each other while the native send waits: \(afterOneSweep) → \(reads) reads")
            vm.lineDelivery.refreshStates = { true } // ends the churn: the held paste goes
            channel.confirm()
            _ = await first.value
            await waitUntil { channel.inFlight == 1 }
            channel.confirm()
            await vm.lineDelivery.settled()
            return
        }
        await vm.lineDelivery.settled()
        XCTAssertEqual(channel.inFlight, 1)

        vm.lineDelivery.refreshStates = { true }
        channel.confirm()
        _ = await first.value
        await waitUntil { channel.inFlight == 1 }
        channel.confirm()
        await vm.lineDelivery.settled()
        XCTAssertEqual(channel.started, [Self.answerLine, Self.reviewLine])
    }

    /// Only the Workchat keeps line breaks (ask #421): an input line with a
    /// newline is still typed without its line break.
    func testOtherLineKeysStillOneLine() async throws {
        let (_, s, _) = try await seed()
        let vm = makeVM()

        let sent = await vm.lineDelivery.deliverLine("first\nsecond", key: .input("action-nl"), sessionID: s.id) { _ in }

        XCTAssertEqual(sent, .submitted)
        XCTAssertTrue(typedText.contains { $0.contains("first") && $0.contains("second") }, "\(typedText)")
        XCTAssertFalse(typedText.contains { $0.contains("\n") }, "no line break typed: \(typedText)")
    }

    /// The Watchman courier's line (#2732 H2): without bracketed paste it is not sent — never put on the clipboard,
    /// no clipboard bar — and the caller hears `.copied`; any other line still goes to the clipboard as before.
    func testALineThatMayNotUseTheClipboardLeavesItAlone() async throws {
        let (_, s, _) = try await seed()
        let vm = makeVM()
        var copies: [String] = []
        center.copyToClipboard = { copies.append($0) }
        processes.forEach { $0.bracketedPasteMode = false }

        let courier = await vm.lineDelivery.deliverLine("Global.", key: .watchmanCorrection(5), sessionID: s.id,
                                                        copyingWithoutPaste: false) { _ in }
        XCTAssertEqual(courier, .copied)
        XCTAssertEqual(copies, [])
        XCTAssertFalse(center.clipboardHints.contains(s.id))
        XCTAssertTrue(typed.isEmpty)

        let other = await vm.lineDelivery.deliverLine("Global.", key: .input("other"), sessionID: s.id) { _ in }
        XCTAssertEqual(other, .copied)
        XCTAssertEqual(copies.count, 1)
        XCTAssertTrue(center.clipboardHints.contains(s.id))
    }

    /// J4 (#2732 fix round 3): `holdIfPromptText` holds on a v1-only host too (the app types the line there): over
    /// the owner's draft nothing is written and the caller hears `.held`; on an empty prompt it is typed.
    func testAV1HostHoldsALineOverTheOwnersDraft() async throws {
        let (_, s, _) = try await seed()
        processes.forEach { $0.hostDelivers = false }
        processes[0].onOwnerInput?(Array("fix the".utf8))
        XCTAssertTrue(center.promptHoldsText(s.id))

        let held = await center.deliver("Global.", sessionID: s.id, holdIfPromptText: true,
                                        copyingWithoutPaste: false) { true }
        XCTAssertEqual(held, .held)
        XCTAssertTrue(typed.isEmpty, "nothing typed over the draft: \(typedText)")

        let beside = await center.deliver("Global.", sessionID: s.id, holdIfPromptText: false) { true }
        XCTAssertEqual(beside, .pasted, "a line not asked to hold is typed beside the draft, as before")
    }

    /// The courier's no-paste path at the center (#2732 H2) on both hosts: without bracketed paste a line that may
    /// not use the clipboard is not written, the clipboard and its bar are left alone, and the caller hears
    /// `.copied` — with a v2 host (the host answers `noPasteMode`) and a v1-only one (the app's own check).
    func testNoPasteWithoutTheClipboardOnBothHosts() async throws {
        let (_, s, _) = try await seed()
        var copies: [String] = []
        center.copyToClipboard = { copies.append($0) }
        processes.forEach { $0.bracketedPasteMode = false }
        for v1 in [false, true] {
            processes.forEach { $0.hostDelivers = !v1 }
            let sent = await center.deliver("Global.", sessionID: s.id, holdIfPromptText: true,
                                            copyingWithoutPaste: false) { true }
            XCTAssertEqual(sent, .copied, v1 ? "v1" : "v2")
        }
        XCTAssertEqual(copies, [])
        XCTAssertFalse(center.clipboardHints.contains(s.id))
        XCTAssertTrue(typed.isEmpty)
    }

    /// A spec review round's line (#1121) is one line without format
    /// characters; a held one is not kept, the loop center tries it again.
    func testSpecReviewLineIsOneLineAndNotKeptWhenHeld() async throws {
        let (_, s, _) = try await seed()
        let vm = makeVM()
        XCTAssertFalse(SessionLineDelivery.LineKey.specReview(7).keepsLineBreaks)
        XCTAssertFalse(SessionLineDelivery.LineKey.specReview(7).keepsFormatCharacters)

        let sent = await vm.lineDelivery.deliverSpecReviewLine("round\nline", askID: 7, sessionID: s.id) { _ in }
        XCTAssertEqual(sent, .submitted)
        XCTAssertFalse(typedText.contains { $0.contains("\n") }, "no line break typed: \(typedText)")

        vm.lineDelivery.needsApproval = { _ in true }
        let held = await vm.lineDelivery.deliverSpecReviewLine("again", askID: 7, sessionID: s.id) { _ in }
        XCTAssertEqual(held, .held)
        XCTAssertTrue(vm.lineDelivery.heldKeys(sessionID: s.id).isEmpty)
    }

    /// A session not live before the launch's reattach of hosted runs is
    /// done may still come back: the spec review line is held (retried on
    /// the loop center's next poll), never `.noSession` (which reveals).
    func testSpecReviewLineHeldForAGoneSessionUntilHostRunsSettle() async throws {
        let (_, s, _) = try await seed()
        let vm = makeVM()
        let notLive = s.id + 100

        let early = await vm.lineDelivery.deliverSpecReviewLine("line", askID: 7, sessionID: notLive) { _ in }
        XCTAssertEqual(early, .held)
        XCTAssertTrue(vm.lineDelivery.heldKeys(sessionID: notLive).isEmpty)

        center.markHostRunsSettled()
        let settled = await vm.lineDelivery.deliverSpecReviewLine("line", askID: 7, sessionID: notLive) { _ in }
        XCTAssertEqual(settled, .noSession)
    }

    /// A thread's question to the author (spec 2026-11-08 §3) follows the
    /// same rule through the real delivery: held for a session not live
    /// before the reattach, `.noSession` (which closes it `gone`) after.
    func testSpecReviewQuestionHeldForAGoneSessionUntilHostRunsSettle() async throws {
        let (_, s, _) = try await seed()
        let vm = makeVM()
        let notLive = s.id + 100

        let early = await vm.lineDelivery.deliverSpecReviewQuestion("line", questionID: 5, sessionID: notLive) { _ in }
        XCTAssertEqual(early, .held)
        XCTAssertTrue(vm.lineDelivery.heldKeys(sessionID: notLive).isEmpty, "the thread center owns the retry")

        center.markHostRunsSettled()
        let settled = await vm.lineDelivery.deliverSpecReviewQuestion("line", questionID: 5, sessionID: notLive) { _ in }
        XCTAssertEqual(settled, .noSession)
    }

    /// One queue per session: an ask's answer written while another line is
    /// in its pause waits, then goes on its own — each line pasted and
    /// submitted in turn, never two in one prompt.
    func testAnAskAnswerDuringAnotherLinesPauseGoesAfterIt() async throws {
        let (p, s, askID) = try await seed()
        let vm = makeVM()
        let ask = try await answerableAsk(vm, project: p, id: askID)
        var answered: OwnerAsksViewModel.Delivery?
        onPause = { [weak self, weak vm] in
            guard let self, let vm, answered == nil else { return }
            answered = await vm.asks.answer(ask)
            XCTAssertEqual(typed.count, 1, "nothing of the answer yet")
        }

        let sent = await vm.lineDelivery.deliverLine(Self.otherLine, key: .input("action-1"), sessionID: s.id) { _ in }

        XCTAssertEqual(sent, .submitted)
        XCTAssertEqual(answered, .queued)
        await vm.lineDelivery.settled()
        XCTAssertEqual(typed.count, 4)
        guard typed.count == 4 else { return }
        XCTAssertTrue(typedText[0].contains(Self.otherLine))
        XCTAssertFalse(typedText[0].contains("Ask #"), "the lines never share a paste")
        XCTAssertEqual(typed[1], [0x0D])
        XCTAssertTrue(typedText[2].contains("Ask #\(askID) "))
        XCTAssertFalse(typedText[2].contains(Self.otherLine))
        XCTAssertEqual(typed[3], [0x0D])
        XCTAssertEqual(vm.asks.answerNotices[askID], .delivered(.submitted))
    }

    /// The other way round: a line sent during an answer's pause is queued
    /// behind it and goes next, its own event saying where it went.
    func testAnotherLineDuringAnAnswersPauseGoesAfterIt() async throws {
        let (p, s, askID) = try await seed()
        let vm = makeVM()
        let ask = try await answerableAsk(vm, project: p, id: askID)
        var queued: SessionLineDelivery.Delivery?
        var events: [SessionLineDelivery.HeldEvent] = []
        onPause = { [weak vm] in
            guard let vm, queued == nil else { return }
            queued = await vm.lineDelivery.deliverLine(Self.otherLine, key: .input("action-2"), sessionID: s.id) {
                events.append($0)
            }
        }

        let delivery = await vm.asks.answer(ask)

        XCTAssertEqual(delivery, .submitted)
        XCTAssertEqual(queued, .queued)
        await vm.lineDelivery.settled()
        XCTAssertEqual(events, [.tried(.submitted)])
        XCTAssertEqual(typed.count, 4)
        guard typed.count == 4 else { return }
        XCTAssertTrue(typedText[0].contains("Ask #\(askID) "))
        XCTAssertEqual(typed[1], [0x0D])
        XCTAssertTrue(typedText[2].contains(Self.otherLine))
        XCTAssertEqual(typed[3], [0x0D])
    }

    /// A line held because the read before the paste failed goes on the
    /// next read of the states that succeeds (the app's wiring:
    /// `SessionAgentStateCenter.onRead`) — never on a timer.
    func testAHeldLineGoesOnTheNextSuccessfulReadNeverOnATimer() async throws {
        let (_, s, _) = try await seed()
        let gate = ReadGate()
        let reader: SessionAgentStateCenter.Reader = { _ in
            try gate.throwIfFailing()
            return []
        }
        let agentStates = SessionAgentStateCenter(
            dbPool: pool, terminalCenter: center, interval: .seconds(3600), notifier: RecordingSessionNotifier(),
            notificationCenter: NotificationCenter(), read: reader
        )
        let vm = makeVM(agentStates: agentStates)
        var events: [SessionLineDelivery.HeldEvent] = []

        let delivery = await vm.lineDelivery.deliverLine(Self.otherLine, key: .input("action-3"), sessionID: s.id) {
            events.append($0)
        }

        XCTAssertEqual(delivery, .held)
        XCTAssertEqual(vm.lineDelivery.heldKeys(sessionID: s.id), [.input("action-3")])
        // No later try was booked: once every booked retry has ended,
        // nothing but a read sends it.
        await vm.lineDelivery.settled()
        XCTAssertTrue(typed.isEmpty, "no booked retry sends it")
        XCTAssertTrue(events.isEmpty)
        let failed = await agentStates.poll()
        XCTAssertFalse(failed)
        XCTAssertTrue(typed.isEmpty, "a failed read sends nothing")

        gate.fails = false
        let read = await agentStates.poll()

        XCTAssertTrue(read)
        // No hook state this run: pasted, the owner presses Return.
        await vm.lineDelivery.settled()
        XCTAssertEqual(events, [.tried(.typed)])
        XCTAssertEqual(typed.count, 1)
        XCTAssertTrue(typedText.first?.contains(Self.otherLine) == true)
        XCTAssertFalse(typed.contains([0x0D]))
        XCTAssertTrue(vm.lineDelivery.heldKeys(sessionID: s.id).isEmpty)
    }

    /// #3700, the app's wiring: while a call may be drawing its own dialog the
    /// state says working, yet a line is held and a Return counts as one that
    /// may answer the dialog; the owner's keys still count as a draft.
    func testProj12_ATerminalDialogHoldsLinesWhileTheStateSaysWorking() async throws {
        let (project, _, _) = try await seed()
        let acme = folder.path
        let s = try await pool.write { d in // the state poll reads agent sessions only, no shell
            try TerminalSessionQueries.create(d, .init(projectID: project, kind: .claude, title: "c",
                                                       folderPath: acme,
                                                       agentSessionID: UUID().uuidString.lowercased()))
        }
        center.start(s, fresh: true)
        let stamp = SessionAgentStatus.formatStamp(Date().addingTimeInterval(1))
        let agentStates = SessionAgentStateCenter(
            dbPool: pool, terminalCenter: center, interval: .seconds(3600), notifier: RecordingSessionNotifier(),
            notificationCenter: NotificationCenter()
        ) { _ in
            [SessionAgentStateRow(id: s.id, projectID: project, title: "s", agentState: "working", agentStateAt: stamp,
                                  workbenchName: "acme", kind: "claude", terminalDialog: true)]
        }
        let vm = makeVM(agentStates: agentStates)
        let read = await agentStates.poll()
        XCTAssertTrue(read)

        let delivery = await vm.lineDelivery.deliverLine(Self.otherLine, key: .input("action-4"), sessionID: s.id) { _ in }

        XCTAssertEqual(delivery, .held)
        XCTAssertTrue(typed.isEmpty)
        XCTAssertEqual(agentStates.statuses[s.id]?.state.kind, .working)
        XCTAssertTrue(center.dialogMayBeUp(s.id))
        XCTAssertFalse(center.inputAnswersDialog(s.id))
    }

    /// Spec 2026-11-24-workchat-polish §6.2: a line held because the prompt
    /// holds the owner's text (the phone's line, over its gate's
    /// `promptHasText`) is checked again on every change of the draft — not
    /// on the next state read — and goes, submitted, once the owner erased
    /// the draft with Backspace; while any of it is left nothing is typed.
    func testHeldAnswerGoesWhenDraftErased() async throws {
        let (project, _, _) = try await seed()
        // Exact erase is Claude Code's only (a shell's draft stays inexact).
        let acme = folder.path
        let s = try await pool.write { d in
            try TerminalSessionQueries.create(d, .init(projectID: project, kind: .claude, title: "c",
                                                       folderPath: acme,
                                                       agentSessionID: UUID().uuidString.lowercased()))
        }
        center.start(s, fresh: true)
        let vm = makeVM()
        let process = try XCTUnwrap(processes.last)
        process.host.tracksDrafts = true
        let owner = try XCTUnwrap(process.onOwnerInput)
        owner(Array("a".utf8))
        owner(Array("b".utf8))
        let gate: SessionLineDelivery.Gate = { [center] id in center?.promptHoldsText(id) == true ? .hold : .go }
        var events: [SessionLineDelivery.HeldEvent] = []

        let delivery = await vm.lineDelivery.deliverLine(Self.otherLine, key: .input("action-9"), sessionID: s.id,
                                                         gate: gate) { events.append($0) }

        XCTAssertEqual(delivery, .held)
        owner([0x7F])
        await vm.lineDelivery.settled()
        XCTAssertTrue(typed.isEmpty, "one character is still in the prompt")
        XCTAssertTrue(events.isEmpty)

        owner([0x7F])
        await vm.lineDelivery.settled()

        XCTAssertEqual(events, [.tried(.submitted)])
        XCTAssertTrue(typedText.first?.contains(Self.otherLine) == true)
        XCTAssertEqual(typed.last, [0x0D])
        XCTAssertTrue(vm.lineDelivery.heldKeys(sessionID: s.id).isEmpty)
    }

    /// A line held for a session that started a new run meanwhile goes
    /// nowhere: that run's brief has the context, not the old prompt.
    func testALineHeldForASessionThatStartedANewRunGoesNowhere() async throws {
        let (_, s, _) = try await seed()
        let vm = makeVM()
        var approval = true
        vm.lineDelivery.needsApproval = { _ in approval }
        var events: [SessionLineDelivery.HeldEvent] = []
        let delivery = await vm.lineDelivery.deliverLine(Self.otherLine, key: .input("action-4"), sessionID: s.id) {
            events.append($0)
        }
        XCTAssertEqual(delivery, .held)

        processes[0].onExit?(0)
        // The same process object: only the run number tells it apart.
        center.start(s, fresh: false)
        XCTAssertEqual(center.states[s.id], .running)
        approval = false
        await vm.lineDelivery.deliverHeld()

        XCTAssertEqual(events, [.tried(.noSession)])
        XCTAssertTrue(typed.isEmpty)
        XCTAssertTrue(vm.lineDelivery.heldKeys(sessionID: s.id).isEmpty)
    }

    /// Held answers to one session go by ask id, as before the extraction:
    /// a newer ask answered first still goes after the older one.
    func testHeldAnswersGoInAskOrderWhateverTheAnswerOrder() async throws {
        let (p, s, olderID) = try await seed()
        let created = ISO8601DateFormatter().string(from: Date().addingTimeInterval(60))
        let newerID = try await pool.write { d in
            try TestDatabase.insertOwnerAsk(d, projectID: p, sessionID: s.id, payload: Self.questions, createdAt: created)
        }
        XCTAssertLessThan(olderID, newerID)
        let vm = makeVM()
        var approval = true
        vm.lineDelivery.needsApproval = { _ in approval }
        let newer = try await answerableAsk(vm, project: p, id: newerID)
        let older = try await answerableAsk(vm, project: p, id: olderID)
        let first = await vm.asks.answer(newer)
        let second = await vm.asks.answer(older)
        XCTAssertEqual(first, .held)
        XCTAssertEqual(second, .held)

        approval = false
        await vm.lineDelivery.deliverHeld()

        XCTAssertEqual(typed.count, 4)
        guard typed.count == 4 else { return }
        XCTAssertTrue(typedText[0].contains("Ask #\(olderID) "), "the older ask first")
        XCTAssertEqual(typed[1], [0x0D])
        XCTAssertTrue(typedText[2].contains("Ask #\(newerID) "))
        XCTAssertEqual(typed[3], [0x0D])
    }
}
