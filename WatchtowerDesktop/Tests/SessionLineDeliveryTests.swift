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

    /// A workbench with one running shell session and an open ask from it.
    private func seed() async throws -> (project: Int64, session: TerminalSession, ask: Int64) {
        let acme = folder.path
        let seeded = try await pool.write { d in
            let p = try TestDatabase.insertWorkbench(d, folder: acme)
            let s = try TerminalSessionQueries.create(d, .init(projectID: p, kind: .shell, title: "zsh", folderPath: acme))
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

        let sent = await vm.lineDelivery.deliverSpecReviewLine("round\nline", askID: 7, sessionID: s.id)
        XCTAssertEqual(sent, .submitted)
        XCTAssertFalse(typedText.contains { $0.contains("\n") }, "no line break typed: \(typedText)")

        vm.lineDelivery.needsApproval = { _ in true }
        let held = await vm.lineDelivery.deliverSpecReviewLine("again", askID: 7, sessionID: s.id)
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

        let early = await vm.lineDelivery.deliverSpecReviewLine("line", askID: 7, sessionID: notLive)
        XCTAssertEqual(early, .held)
        XCTAssertTrue(vm.lineDelivery.heldKeys(sessionID: notLive).isEmpty)

        center.markHostRunsSettled()
        let settled = await vm.lineDelivery.deliverSpecReviewLine("line", askID: 7, sessionID: notLive)
        XCTAssertEqual(settled, .noSession)
    }

    /// A thread's question to the author (spec 2026-11-08 §3) follows the
    /// same rule through the real delivery: held for a session not live
    /// before the reattach, `.noSession` (which closes it `gone`) after.
    func testSpecReviewQuestionHeldForAGoneSessionUntilHostRunsSettle() async throws {
        let (_, s, _) = try await seed()
        let vm = makeVM()
        let notLive = s.id + 100

        let early = await vm.lineDelivery.deliverSpecReviewQuestion("line", questionID: 5, sessionID: notLive)
        XCTAssertEqual(early, .held)
        XCTAssertTrue(vm.lineDelivery.heldKeys(sessionID: notLive).isEmpty, "the thread center owns the retry")

        center.markHostRunsSettled()
        let settled = await vm.lineDelivery.deliverSpecReviewQuestion("line", questionID: 5, sessionID: notLive)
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
            defaults: defaults, notificationCenter: NotificationCenter(), read: reader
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
                                                       claudeSessionID: UUID().uuidString.lowercased()))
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
