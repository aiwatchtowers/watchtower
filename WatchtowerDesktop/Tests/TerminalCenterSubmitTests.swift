import XCTest
import AppKit
import GRDB
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// Spec 2026-10-12 §8 (board #399): answers, comments and hand-offs typed
/// into a Codex session by its `AgentInputProfile`; PROJ-12's gates hold for
/// it unchanged. The Codex rows run on stubbed launch args (no real `codex`).
/// Since Go hub phase 3 (Task 7) the session host types the lines (its
/// `Deliver`, stood in for by `FakeHostDelivery`); Codex's bytes are pinned
/// by the Go twins named below.
@MainActor
final class TerminalCenterSubmitTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!
    private var defaults: UserDefaults!
    private var folder: URL!
    private var processes: [FakeTerminalSession] = []
    private var center: TerminalCenter!
    /// The host's pauses, as each line asked for them.
    private var slept: [Duration] = []

    nonisolated private static let questions = #"{"questions":[{"id":"a","question":"Flag?","options":[{"label":"Yes"},{"label":"No"}]}]}"#

    override func setUpWithError() throws {
        (pool, path) = try TestDatabase.createPool()
        defaults = try XCTUnwrap(UserDefaults(suiteName: "TerminalCenterSubmitTests-\(UUID().uuidString)"))
        folder = FileManager.default.temporaryDirectory.appendingPathComponent("wt submit \(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        processes = []
        slept = []
        center = TerminalCenter(
            makeProcess: { [weak self] in
                let process = FakeTerminalSession(pid: 0)
                process.host.pause = { [weak self] settle in
                    self?.slept.append(settle ?? AgentInputProfile.codex.pasteSettle)
                }
                self?.processes.append(process)
                return process
            },
            // A v1-only host's pause is the app's own (`typeLocally`).
            signaller: ProcessGroupSignaller(
                signal: { _, _ in }, isAlive: { _ in false },
                sleep: { [weak self] step in self?.slept.append(step) }
            )
        )
        center.shell = { "/bin/zsh" }
    }

    override func tearDown() {
        try? FileManager.default.removeItem(at: folder)
        TestDatabase.cleanup(path: path)
        super.tearDown()
    }

    // MARK: - Helpers

    /// A workbench with one running Codex session, and an open question ask
    /// filed from it.
    private func runningCodexSession() async throws -> (project: Int64, session: TerminalSession, ask: Int64) {
        let acme = folder.path
        let seeded = try await pool.write { d in
            let p = try TestDatabase.insertWorkbench(d, folder: acme)
            let s = try TerminalSessionQueries.create(d, .init(projectID: p, kind: .codex, title: "codex", folderPath: acme))
            let ask = try TestDatabase.insertOwnerAsk(d, projectID: p, sessionID: s.id, payload: Self.questions)
            return (p, s, ask)
        }
        center.start(seeded.1, fresh: true, launchArgs: AgentLaunchArgs(binary: "/Users/example/bin/codex", pathPrepend: "", args: []))
        return seeded
    }

    /// Its sessions' hooks count as having reported this run and every
    /// state read as fresh, so an answer may be submitted.
    private func makeVM() -> WorkbenchesViewModel {
        let vm = WorkbenchesViewModel(dbPool: pool, cli: WorkbenchCLI(runner: FakeCLIRunner()), defaults: defaults, terminalCenter: center)
        vm.asks.hasHookState = { _ in true }
        vm.asks.refreshStates = { true }
        vm.asks.holdSleep = { _ in try? await Task.sleep(for: .seconds(3600)) }
        return vm
    }

    private func pickedAsk(_ vm: WorkbenchesViewModel, project: Int64, id: Int64) async throws -> OwnerAsk {
        await vm.asks.load(projectID: project)
        vm.asks.drafts.update(id) { $0.picks["a"] = .init(labels: ["Yes"]) }
        return try XCTUnwrap(vm.asks.openAsks[project]?.first { $0.id == id })
    }

    private var typed: [[UInt8]] { processes.flatMap(\.inputs) }

    // MARK: - The session's profile

    /// The profile follows the row's agent; a shell, or a session this
    /// center never started, types as Claude Code always did.
    func testTheProfileFollowsTheRowsAgent() async throws {
        let acme = folder.path
        let (codex, shell) = try await pool.write { d in
            let p = try TestDatabase.insertWorkbench(d, folder: acme)
            return (try TerminalSessionQueries.create(d, .init(projectID: p, kind: .codex, title: "c", folderPath: acme)),
                    try TerminalSessionQueries.create(d, .init(projectID: p, kind: .shell, title: "z", folderPath: acme)))
        }
        center.start(codex, fresh: true)
        center.start(shell, fresh: true)

        XCTAssertEqual(center.agent(of: codex.id), .codex)
        XCTAssertEqual(center.inputProfile(codex.id), .codex)
        XCTAssertNil(center.agent(of: shell.id))
        XCTAssertEqual(center.inputProfile(shell.id), .unidentified)
        XCTAssertEqual(center.inputProfile(9999), .unidentified, "an unknown session")
        let typing = AgentInputProfile.unidentified
        XCTAssertEqual([typing.submit, typing.newline ?? []], [AgentInputProfile.claude.submit, []], "typed as Claude Code's")
        XCTAssertEqual([typing.pasteSettle, typing.submitSettle],
                       [AgentInputProfile.claude.pasteSettle, AgentInputProfile.claude.submitSettle])
        XCTAssertFalse(typing.exactDraft, "a draft it cannot vouch for is never erased")
        XCTAssertEqual(TerminalCenter.submitDelay, AgentInputProfile.claude.pasteSettle)
        XCTAssertEqual(TerminalCenter.answerSubmitDelay, AgentInputProfile.claude.submitSettle)
    }

    // MARK: - Delivery

    // Codex's bytes — one bracketed paste, the profile's pause, then its CR
    // as a write of its own; a multi-line hand-off as one prompt; Ctrl+J as
    // a draft — are a v2 session host's, pinned by their Go twins
    // (`internal/sessionhost/deliver_test.go::TestProj12_CodexSubmitIsBracketedPasteThenCR`,
    // `TestProj12_CodexMultilineAnswerOnePrompt`,
    // `internal/sessionhost/prompt_test.go::TestCodexDraftTrackingUsesCodexNewline`).
    // The app's half: what a Codex line asks the host for. (A v1-only host: the app's own typing, below.)

    /// A hand-off into Codex asks for the profile's own pause (none named)
    /// and keeps its line breaks; an answer asks for its `submitSettle` and
    /// drops them. The host types; the app writes nothing.
    func testCodexLinesAskForTheProfilesPause() async throws {
        let (_, s, _) = try await runningCodexSession()

        let handOff = await center.deliver("Fix the flaky test", sessionID: s.id) { true }
        let answer = await center.deliver("line one\nline two", sessionID: s.id, keepingLineBreaks: false,
                                          delay: center.inputProfile(s.id).submitSettle) { true }

        XCTAssertEqual(handOff, .submitted)
        XCTAssertEqual(answer, .submitted)
        XCTAssertEqual(processes[0].host.lines.map(\.settle), [nil, AgentInputProfile.codex.submitSettle])
        XCTAssertEqual(processes[0].host.lines.map(\.keepLineBreaks), [true, false])
        XCTAssertEqual(processes[0].appInputs, 0, "the host types, never the app")
    }

    // MARK: - A v1-only session host: the app types Codex's lines

    // A host an update left running speaks v1: the app types the lines
    // itself, by the session's profile, as before v2 (`typeLocally`).

    /// A v1-only host's Codex session, `processes[0]`.
    private func runningV1CodexSession() async throws -> (project: Int64, session: TerminalSession, ask: Int64) {
        let seeded = try await runningCodexSession()
        processes[0].hostDelivers = false
        return seeded
    }

    private func paste(_ text: String) -> [UInt8] {
        [0x1B, 0x5B, 0x32, 0x30, 0x30, 0x7E] + Array(text.utf8) + [0x1B, 0x5B, 0x32, 0x30, 0x31, 0x7E]
    }

    /// A hand-off into Codex: one bracketed paste, the profile's pause, then
    /// its CR as a write of its own.
    func testCodexSubmitIsBracketedPasteThenCR() async throws {
        let (_, s, _) = try await runningV1CodexSession()

        let delivery = await center.deliver("Fix the flaky test", sessionID: s.id) { true }

        XCTAssertEqual(delivery, .submitted)
        XCTAssertEqual(typed, [paste("Fix the flaky test"), AgentInputProfile.codex.submit])
        XCTAssertEqual(slept, [AgentInputProfile.codex.pasteSettle])
    }

    /// GitHub Copilot CLI drops a Return that comes with the paste: its
    /// registry row puts 150 ms between them.
    func testAnotherAgentsPasteWaitsItsOwnSettleTime() async throws {
        let acme = folder.path
        let row = try await pool.write { d in
            try TerminalSessionQueries.create(d, .init(
                projectID: TestDatabase.insertWorkbench(d, folder: acme), kind: .init(rawValue: "copilot"), title: "c",
                folderPath: acme, agentSessionID: "00000000-0000-4000-8000-000000000031"
            ))
        }
        center.start(row, fresh: true, launchArgs: AgentLaunchArgs(binary: "/Users/example/bin/copilot", pathPrepend: "", args: []))
        processes[0].hostDelivers = false

        let delivery = await center.deliver("Fix the flaky test", sessionID: row.id) { true }

        XCTAssertEqual(delivery, .submitted)
        XCTAssertEqual(typed, [paste("Fix the flaky test"), [0x0D]])
        XCTAssertEqual(slept, [.milliseconds(150)])
    }

    /// A multi-line hand-off keeps its line breaks inside the one paste and
    /// goes as one prompt (one CR); an answer's line breaks are dropped.
    func testCodexMultilineAnswerOnePrompt() async throws {
        let (_, s, _) = try await runningV1CodexSession()

        let handOff = await center.deliver("first\nsecond\r\nthird", sessionID: s.id) { true }
        let answer = await center.deliver("line one\nline two", sessionID: s.id, keepingLineBreaks: false,
                                          delay: center.inputProfile(s.id).submitSettle) { true }

        XCTAssertEqual(handOff, .submitted)
        XCTAssertEqual(answer, .submitted)
        XCTAssertEqual(typed, [paste("first\nsecond\nthird"), [0x0D], paste("line oneline two"), [0x0D]])
        XCTAssertEqual(slept, [AgentInputProfile.codex.pasteSettle, AgentInputProfile.codex.submitSettle])
    }

    /// The owner's Ctrl+J line break in Codex's composer is a draft, so the
    /// next line is only pasted; their plain Return submits it and the next
    /// line gets its CR again.
    func testCodexDraftTrackingUsesCodexNewline() async throws {
        let (_, s, _) = try await runningV1CodexSession()
        processes[0].onOwnerInput?(Array("half".utf8) + [0x0A])

        let overDraft = await center.deliver("x", sessionID: s.id) { true }
        XCTAssertEqual(overDraft, .pasted)
        XCTAssertTrue(slept.isEmpty, "no Return to wait for")

        processes[0].onOwnerInput?([0x0D])
        let clean = await center.deliver("y", sessionID: s.id) { true }
        XCTAssertEqual(clean, .submitted)
        XCTAssertEqual(typed, [paste("x"), paste("y"), [0x0D]])
    }

    // MARK: - PROJ-12 on Codex

    /// PROJ-12: while Codex waits on an approval nothing is typed; the line
    /// goes, pasted and submitted, once it is answered. The notes name Codex.
    func testProj12_CodexAnswerHeldWhileApproval() async throws {
        let (p, s, askID) = try await runningCodexSession()
        let vm = makeVM()
        var approval = true
        vm.asks.needsApproval = { id in id == s.id && approval }
        center.inputAnswersDialog = { id in id == s.id && approval }
        let ask = try await pickedAsk(vm, project: p, id: askID)

        let delivery = await vm.asks.answer(ask)

        XCTAssertEqual(delivery, .held)
        XCTAssertTrue(typed.isEmpty, "nothing reaches the approval prompt")
        XCTAssertTrue(processes[0].host.lines.isEmpty, "nothing was asked of the host")
        let held = try XCTUnwrap(vm.asks.answerNotices[askID])
        XCTAssertEqual(vm.asks.noticeText(held, ask: ask),
                       "Answer saved — it goes to Codex once the permission prompt is resolved")

        approval = false
        await vm.asks.deliverHeldAnswers()

        XCTAssertEqual(typed.count, 2, "one paste, then its CR")
        XCTAssertEqual(typed.last, AgentInputProfile.codex.submit)
        XCTAssertEqual(slept, [AgentInputProfile.codex.submitSettle], "an answer's pause")
    }

    // MARK: - An open tool call holds the Return

    /// PROJ-12: an open tool call may wait at a permission prompt its agent
    /// does not report, so an answer is pasted and its Return left to the
    /// host, which presses it once the call ends: the pane then shows the
    /// line as sent. A subagent's call holds as the main conversation's does.
    func testAnswerHeldWhileToolOpen() async throws {
        try await assertAnswerHeld(whileACallIsOpenIn: "main")
    }

    func testAnswerHeldWhileASubagentsToolOpen() async throws {
        try await assertAnswerHeld(whileACallIsOpenIn: "subagent")
    }

    private func assertAnswerHeld(whileACallIsOpenIn conversation: String) async throws {
        let run = Date(timeIntervalSince1970: 1_790_000_000)
        let during = SessionAgentStatus.formatStamp(run.addingTimeInterval(5))
        let (p, s, askID) = try await runningCodexSession()
        let vm = makeVM()
        var stored: String? = #"{"\#(conversation)":{"4":"\#(during)"}}"#
        center.toolCallOpen = { id in id == s.id && SessionAgentStatus.toolCallOpen(stored, startedAt: run) }
        let host = processes[0].host
        let ask = try await pickedAsk(vm, project: p, id: askID)

        let delivery = await vm.asks.answer(ask)

        XCTAssertEqual(delivery, .returnHeld)
        XCTAssertEqual(vm.asks.noticeText(.delivered(.returnHeld), ask: ask), OwnerAsksViewModel.answerReturnHeldNote)
        XCTAssertNotNil(center.heldReturns[s.id], "the bar asks for no Return")
        XCTAssertEqual(host.lines.map(\.submitIf), [true], "the Return is asked for: the host holds it")
        XCTAssertEqual(host.replies.map(\.toolOpen), [true])
        XCTAssertEqual(host.replies.map(\.canSubmit), [false])
        XCTAssertEqual(typed.count, 1, "only the paste: a Return may answer the call's prompt")
        XCTAssertEqual(center.answerHints[s.id], .typed)
        XCTAssertTrue(center.promptHoldsText(s.id))

        stored = nil
        host.releaseHeldReturn()

        XCTAssertEqual(typed.last, AgentInputProfile.codex.submit)
        XCTAssertNil(center.answerHints[s.id], "nothing is left to press")
        XCTAssertNil(center.heldReturns[s.id])
        XCTAssertEqual(vm.asks.answerNotices[askID], .delivered(.submitted), "the notice follows")
        XCTAssertFalse(center.pasteHints.contains(s.id))
        XCTAssertFalse(center.promptHoldsText(s.id), "the prompt is empty again")
    }

    /// PROJ-12: while the host holds the Return no bar asks for it, as the
    /// owner's Return could answer the call's prompt. The host gives it up
    /// (the owner typed): the bar and the ask's notice ask for it now.
    func testProj12_HeldReturnAsksForNothingUntilGivenUp() async throws {
        let (p, s, askID) = try await runningCodexSession()
        let vm = makeVM()
        center.toolCallOpen = { _ in true }
        let ask = try await pickedAsk(vm, project: p, id: askID)
        _ = await vm.asks.answer(ask)

        center.ownerInput(s.id, Array("x".utf8))
        XCTAssertEqual(center.answerHints[s.id], .typed, "the bar waits for the host's word")
        XCTAssertNotNil(center.heldReturns[s.id])
        processes[0].host.giveUpHeldReturn(besideText: true)

        XCTAssertNil(center.heldReturns[s.id])
        XCTAssertEqual(center.answerHints[s.id], .typed)
        XCTAssertTrue(center.sharedPrompts.contains(s.id))
        XCTAssertEqual(vm.asks.answerNotices[askID], .delivered(.typed))
        XCTAssertTrue(center.promptHoldsText(s.id))
        center.ownerInput(s.id, Array("y".utf8))
        XCTAssertNil(center.answerHints[s.id], "the owner has the prompt")
    }

    /// The owner closed the bar that said the line goes by itself; a Return
    /// given up needs him after all.
    func testAGivenUpReturnShowsAgainAfterDismiss() async throws {
        let (_, s, _) = try await runningCodexSession()
        center.toolCallOpen = { _ in true }
        _ = await center.deliver("Go on", sessionID: s.id) { true }
        center.dismissClipboardHint(sessionID: s.id)
        XCTAssertFalse(center.pasteHints.contains(s.id))

        processes[0].host.giveUpHeldReturn()

        XCTAssertTrue(center.pasteHints.contains(s.id))
        XCTAssertNil(center.heldReturns[s.id])
    }

    /// Given up before the reply came (another connection): a line left typed.
    func testAReturnGivenUpBeforeItsReplyIsPasted() async throws {
        let (_, s, _) = try await runningCodexSession()
        center.toolCallOpen = { _ in true }
        let host = processes[0].host
        host.beforeTypedReply = { host.giveUpHeldReturn() }

        let delivery = await center.deliver("Go on", sessionID: s.id) { true }

        XCTAssertEqual(delivery, .pasted)
        XCTAssertNil(center.heldReturns[s.id])
        XCTAssertTrue(center.pasteHints.contains(s.id))
        XCTAssertTrue(center.promptHoldsText(s.id))
    }

    /// The reply first, its `left_typed` event after: held once, and its end
    /// still ends it.
    func testAHeldReturnWhoseReplyCameFirst() async throws {
        let (_, s, _) = try await runningCodexSession()
        center.toolCallOpen = { _ in true }
        let host = processes[0].host
        host.defersLeftTyped = true
        guard case .returnHeld = await center.deliver("Go on", sessionID: s.id, submitIf: { true }) else {
            return XCTFail("the Return is held")
        }
        host.sendDeferredEvents()
        XCTAssertNotNil(center.heldReturns[s.id])

        host.releaseHeldReturn()

        XCTAssertNil(center.heldReturns[s.id])
        XCTAssertFalse(center.pasteHints.contains(s.id))
    }

    /// PROJ-12: given up while the call is still open (or not known to have
    /// ended), a Return could answer its prompt: every text says to look at
    /// the terminal first, and asks for the plain Return once nothing is open.
    func testProj12_AReturnGivenUpWithACallOpenSaysToLookFirst() async throws {
        let (p, s, askID) = try await runningCodexSession()
        let vm = makeVM()
        var open = true
        center.toolCallOpen = { _ in open }
        let ask = try await pickedAsk(vm, project: p, id: askID)
        _ = await vm.asks.answer(ask)
        processes[0].host.giveUpHeldReturn()

        let notice = try XCTUnwrap(vm.asks.answerNotices[askID])
        let look = "Answer typed, not sent. \(WorkchatOutgoing.lookFirstToolOpen)"
        let hint = SessionLineHint(center: center, session: s, asks: vm.asks)
        XCTAssertEqual(vm.asks.noticeText(notice, ask: ask), look)
        XCTAssertNoThrow(try hint.inspect().find(text: look))
        open = false
        XCTAssertEqual(vm.asks.noticeText(notice, ask: ask), OwnerAsksViewModel.answerTypedNote)
        XCTAssertNoThrow(try hint.inspect().find(text: OwnerAsksViewModel.answerTypedNote))
    }

    /// The same for a line of no ask: a goal's line the hub left typed, whose
    /// Return is never held, or the app's own.
    func testAPastedLinesBarWithACallOpenSaysToLookFirst() async throws {
        let (_, s, _) = try await runningCodexSession()
        var open = true
        center.toolCallOpen = { _ in open }
        center.deliveryEvent(s.id, SessionHostDeliveryEvent(row: s.id, run: "", kind: .leftTyped, id: "hub-1", endsInBackslash: false))
        let hint = SessionLineHint(center: center, session: s, asks: nil)
        XCTAssertNoThrow(try hint.inspect().find(text: "Pasted into Codex, not sent. \(WorkchatOutgoing.lookFirstToolOpen)"))
        open = false
        XCTAssertNoThrow(try hint.inspect().find(text: OwnerAsksViewModel.sentNote(into: .codex)))
    }

    /// PROJ-12 (#3033): the owner's own key that made the host give the Return up was a Return. The open call may
    /// have waited at a permission prompt that took it, so the line is neither sent nor unsent: nobody knows.
    func testProj12_AReturnGivenUpAfterTheOwnersReturnIsUnsure() async throws {
        let (p, s, askID) = try await runningCodexSession()
        let vm = makeVM()
        center.toolCallOpen = { _ in true }
        let ask = try await pickedAsk(vm, project: p, id: askID)
        _ = await vm.asks.answer(ask)
        center.ownerInput(s.id, Array("x".utf8))
        center.ownerInput(s.id, [0x0D])
        center.ownerInput(s.id, Array("y".utf8))
        processes[0].host.giveUpHeldReturn()
        XCTAssertNil(center.answerHints[s.id])
        XCTAssertFalse(center.pasteHints.contains(s.id))
        XCTAssertEqual(vm.asks.answerNotices[askID], .delivered(.unknown))
        XCTAssertTrue(center.promptHoldsText(s.id), "the line may still sit there: no other line goes beside it")

        // The next hold starts anew: given up without the owner's Return, it asks for it.
        _ = await center.deliver("Go on", sessionID: s.id) { true }
        processes[0].host.giveUpHeldReturn()
        XCTAssertTrue(center.pasteHints.contains(s.id))
        processes[0].host.newRun() // the prompt is empty again
        _ = await center.deliver("Go on", sessionID: s.id) { true }
        XCTAssertNotNil(center.heldReturns[s.id])
        center.ownerInput(s.id, [0x0D])
        processes[0].host.giveUpHeldReturn()
        XCTAssertFalse(center.pasteHints.contains(s.id), "the bar that said it goes by itself goes too")
    }

    /// The owner's Return, then the give-up, both before the reply came.
    func testAReturnGivenUpAfterTheOwnersReturnBeforeItsReply() async throws {
        let (_, s, _) = try await runningCodexSession()
        center.toolCallOpen = { _ in true }
        let host = processes[0].host
        host.beforeTypedReply = { [center] in
            center?.ownerInput(s.id, [0x0D])
            host.giveUpHeldReturn()
        }
        let delivery = await center.deliver("Go on", sessionID: s.id) { true }
        XCTAssertEqual(delivery, .unknown)
        XCTAssertFalse(center.pasteHints.contains(s.id))
    }

    /// The owner's Return, then the run's end (its host lost or not), before the reply came: that Return may have
    /// sent the line, so it is never "not sent", nor "sent".
    func testARunEndedAfterTheOwnersReturnBeforeItsReply() async throws {
        try await assertOwnersReturnLeavesTheRunsEndUnsure(givenUp: false)
    }

    func testARunEndedAfterTheOwnersReturnWasTakenBeforeItsReply() async throws {
        try await assertOwnersReturnLeavesTheRunsEndUnsure(givenUp: true)
    }

    private func assertOwnersReturnLeavesTheRunsEndUnsure(givenUp: Bool) async throws {
        let (_, s, _) = try await runningCodexSession()
        center.toolCallOpen = { _ in true }
        let process = processes[0]
        process.host.beforeTypedReply = { [center] in
            center?.ownerInput(s.id, [0x0D])
            if givenUp { process.host.giveUpHeldReturn() }
            process.onExit?(0)
        }
        let delivery = await center.deliver("Go on", sessionID: s.id) { true }
        XCTAssertEqual(delivery, .unknown)
        XCTAssertNil(center.heldReturns[s.id])
    }

    /// A Return typed while the pane has no link to the host never reached it: the run's end stays unknown.
    func testAReturnTypedWithTheHostAwayIsNotTheOwnersSend() async throws {
        let (_, s, _) = try await runningCodexSession()
        center.toolCallOpen = { _ in true }
        var ends: [TerminalCenter.HeldReturnEnd] = []
        center.onHeldReturnEnded = { ends.append($1) }
        _ = await center.deliver("Go on", sessionID: s.id) { true }
        center.hostLinks[s.id] = .reconnecting
        center.hostLinkMoved(s.id, connected: false)
        center.ownerInput(s.id, [0x0D])
        processes[0].onExit?(0)
        XCTAssertEqual(ends, [.unknown])
    }

    /// The link came back and the host gave the Return up: the call was open when the link dropped, so the Return
    /// the owner typed meanwhile leaves the line unsure too, never "press Return".
    func testAReturnTypedWithTheHostAwayThenGivenUpIsUnsure() async throws {
        let (_, s, _) = try await runningCodexSession()
        center.toolCallOpen = { _ in true }
        var ends: [TerminalCenter.HeldReturnEnd] = []
        center.onHeldReturnEnded = { ends.append($1) }
        _ = await center.deliver("Go on", sessionID: s.id) { true }
        center.hostLinks[s.id] = .reconnecting
        center.hostLinkMoved(s.id, connected: false)
        center.ownerInput(s.id, [0x0D])
        center.hostLinks[s.id] = nil
        center.hostLinkMoved(s.id, connected: true)
        processes[0].host.giveUpHeldReturn()
        XCTAssertEqual(ends, [.unknown])
        XCTAssertFalse(center.pasteHints.contains(s.id))
    }

    /// The same once the line's reply came: the run's end after the owner's Return is unsure, though the pane saw it.
    func testARunEndedAfterTheOwnersReturnInTheHold() async throws {
        let (_, s, _) = try await runningCodexSession()
        center.toolCallOpen = { _ in true }
        var ends: [TerminalCenter.HeldReturnEnd] = []
        center.onHeldReturnEnded = { ends.append($1) }
        _ = await center.deliver("Go on", sessionID: s.id) { true }
        center.ownerInput(s.id, [0x0D])
        processes[0].onExit?(0)
        XCTAssertEqual(ends, [.unknown])
    }

    /// PROJ-12: the pane had lost the host during the hold, so the Return may
    /// have gone unseen before the run ended: never "not sent".
    func testProj12_AHoldWhoseHostWasLostEndsUnknown() async throws {
        let (p, s, askID) = try await runningCodexSession()
        let vm = makeVM()
        center.toolCallOpen = { _ in true }
        let ask = try await pickedAsk(vm, project: p, id: askID)
        _ = await vm.asks.answer(ask)

        center.hostLinkMoved(s.id, connected: false)
        center.hostLinkMoved(s.id, connected: true) // as a finished run reads just before its exit
        processes[0].onExit?(0)

        XCTAssertNil(center.heldReturns[s.id])
        XCTAssertEqual(vm.asks.answerNotices[askID], .delivered(.unknown))
        XCTAssertEqual(vm.asks.answerNotices[askID]?.text, OwnerAsksViewModel.answerUnknownNote)
    }

    /// The same when the run ended before the reply came.
    func testAHoldWhoseRunEndedBeforeItsReply() async throws {
        try await assertHoldEndedBeforeItsReply(hostLost: false, .noSession)
    }

    func testAHoldWhoseHostWasLostBeforeItsReply() async throws {
        try await assertHoldEndedBeforeItsReply(hostLost: true, .unknown)
    }

    private func assertHoldEndedBeforeItsReply(
        hostLost: Bool, _ expected: TerminalCenter.HandoffDelivery, line: UInt = #line
    ) async throws {
        let (_, s, _) = try await runningCodexSession()
        center.toolCallOpen = { _ in true }
        let process = processes[0]
        process.host.beforeTypedReply = { [center] in
            if hostLost { center?.hostLinkMoved(s.id, connected: false) }
            process.onExit?(0)
        }
        let delivery = await center.deliver("Go on", sessionID: s.id) { true }
        XCTAssertEqual(delivery, expected, line: line)
        XCTAssertNil(center.heldReturns[s.id], "nothing holds a Return in a dead run", line: line)
    }

    /// The run ends with the Return held: no event comes, nothing goes by
    /// itself, and nothing is left to press: the next brief has the answer.
    func testAHeldReturnEndsWithItsRun() async throws {
        let (p, s, askID) = try await runningCodexSession()
        let vm = makeVM()
        center.toolCallOpen = { _ in true }
        let ask = try await pickedAsk(vm, project: p, id: askID)
        _ = await vm.asks.answer(ask)

        processes[0].onExit?(0)

        XCTAssertNil(center.heldReturns[s.id])
        XCTAssertNil(center.answerHints[s.id])
        XCTAssertEqual(vm.asks.answerNotices[askID], .delivered(.noSession))
    }

    /// A host before `return_held` holds the Return without a word: its line
    /// reads as any line left typed, as before.
    func testAnOlderHostsHeldReturnAsksForReturn() async throws {
        let (_, s, _) = try await runningCodexSession()
        center.toolCallOpen = { _ in true }
        processes[0].host.tellsHeldReturn = false

        let delivery = await center.deliver("Go on", sessionID: s.id) { true }

        XCTAssertEqual(delivery, .pasted)
        XCTAssertNil(center.heldReturns[s.id])
        XCTAssertTrue(center.pasteHints.contains(s.id))
    }

    /// The caller's own condition gone (another turn began) with a call open:
    /// the line stays typed, as today, and no Return is held for it.
    func testAnOpenToolHoldsNoReturnTheCallerNoLongerWants() async throws {
        let (_, s, _) = try await runningCodexSession()
        center.toolCallOpen = { _ in true }
        var may = true
        processes[0].host.pause = { _ in may = false }

        let delivery = await center.deliver("Go on", sessionID: s.id) { may }

        XCTAssertEqual(delivery, .pasted)
        XCTAssertEqual(processes[0].host.replies.map(\.toolOpen), [false])
        XCTAssertNil(processes[0].host.heldReturn)
    }

    /// The owner's key reached the Mac before the held Return's event: the
    /// key may sit in the prompt after it, so the draft stays.
    func testAKeyTypedAsTheHeldReturnGoesStaysADraft() async throws {
        let (_, s, _) = try await runningCodexSession()
        center.toolCallOpen = { _ in true }
        _ = await center.deliver("Go on", sessionID: s.id) { true }
        XCTAssertTrue(center.pasteHints.contains(s.id))

        center.ownerInput(s.id, Array("x".utf8))
        processes[0].host.releaseHeldReturn()

        XCTAssertFalse(center.pasteHints.contains(s.id), "the line itself went")
        XCTAssertTrue(center.promptHoldsText(s.id))
    }

    /// The host may press the held Return before its reply reaches the app
    /// (events travel on another connection): the line counts as sent.
    func testAHeldLineSentBeforeItsReplyIsSubmitted() async throws {
        let (_, s, _) = try await runningCodexSession()
        center.toolCallOpen = { _ in true }
        let host = processes[0].host
        host.beforeTypedReply = { host.releaseHeldReturn() }

        let delivery = await center.deliver("Go on", sessionID: s.id) { true }

        XCTAssertEqual(delivery, .submitted)
        XCTAssertFalse(center.promptHoldsText(s.id))
        XCTAssertFalse(center.pasteHints.contains(s.id))
    }

    /// A v1-only host cannot hold a Return: the app leaves the line typed for
    /// the owner. Nor does the owner's Return in the pause count as the
    /// line's: it may have answered the call's prompt.
    func testAV1HostLeavesTheLineTypedWhileAToolIsOpen() async throws {
        let (_, s, _) = try await runningV1CodexSession()
        center.toolCallOpen = { _ in true }

        let delivery = await center.deliver("Go on", sessionID: s.id) { true }

        XCTAssertEqual(delivery, .pasted)
        XCTAssertEqual(typed, [paste("Go on")])
        XCTAssertTrue(center.pasteHints.contains(s.id))
    }

    /// PROJ-12: until Codex's hooks report this run nothing vouches that no
    /// approval prompt is up, so the line is only pasted: the host is asked
    /// for no Return.
    func testProj12_CodexAnswerNotSubmittedBeforeHooksReported() async throws {
        let (p, s, askID) = try await runningCodexSession()
        let vm = makeVM()
        vm.asks.hasHookState = { _ in false }
        let ask = try await pickedAsk(vm, project: p, id: askID)

        let delivery = await vm.asks.answer(ask)

        XCTAssertEqual(delivery, .typed)
        XCTAssertEqual(processes[0].host.lines.map(\.submitIf), [false])
        XCTAssertEqual(typed.count, 1)
        XCTAssertFalse(typed[0].contains(0x0D))
        XCTAssertEqual(center.answerHints[s.id], .typed)
    }

    /// An agy session relaunched on its conversation, an hour after its last
    /// run reported `waiting`, with two open asks; `hasHookState` is the
    /// states' own answer (`SessionAgentStatus.hooksReported`).
    private func resumedAgySession(fresh: Bool) async throws -> (vm: WorkbenchesViewModel, project: Int64, row: Int64, asks: [Int64]) {
        let acme = folder.path
        let old = "00000000-0000-4000-8000-000000000033"
        let started = try XCTUnwrap(SessionAgentStatus.parseStamp("2026-12-14T10:00:00.000Z"))
        let (project, session, asks) = try await pool.write { d in
            let p = try TestDatabase.insertWorkbench(d, folder: acme)
            let s = try TerminalSessionQueries.create(d, .init(projectID: p, kind: .agy, title: "agy", folderPath: acme))
            if !fresh {
                try d.execute(sql: """
                    UPDATE terminal_sessions SET agent_session_id = ?, agent_state = 'waiting', agent_state_at = '2026-12-14T09:00:00.000Z'
                    WHERE id = ?
                    """, arguments: [old, s.id])
            }
            let asks = try (0..<2).map { _ in try TestDatabase.insertOwnerAsk(d, projectID: p, sessionID: s.id, payload: Self.questions) }
            return (p, try XCTUnwrap(try TerminalSessionQueries.fetch(d, id: s.id)), asks)
        }
        let mode = center.start(
            session, fresh: fresh,
            launchArgs: AgentLaunchArgs(binary: "/opt/example/agy", pathPrepend: "", args: [], sessionFlag: "-r", promptFlag: "-i"),
            resume: !fresh
        )
        XCTAssertEqual(mode, fresh ? .newAgent(.agy, sessionID: nil, prompt: nil) : .resumeAgent(.agy, sessionID: old))
        let vm = makeVM()
        vm.asks.hasHookState = { [pool] id in
            let rows = (try? pool?.read { try TerminalSessionQueries.fetchAgentStates($0, liveIDs: [id], now: started) }) ?? []
            return SessionAgentStatus.resolve(rows, liveIDs: [id], startedAt: [id: started], now: started)[id]?.hooksReported == true
        }
        return (vm, project, session.id, asks)
    }

    /// Nothing of this run has reported: the answer is pasted and its Return
    /// withheld; the run's first hook lets the next one go.
    private func assertNoReturnBeforeTheRunsFirstHook(fresh: Bool) async throws {
        let (vm, project, row, asks) = try await resumedAgySession(fresh: fresh)
        let early = try await pickedAsk(vm, project: project, id: asks[0])
        let first = await vm.asks.answer(early)

        XCTAssertEqual(first, .typed)
        XCTAssertEqual(processes[0].host.lines.map(\.submitIf), [false])
        XCTAssertFalse(typed.joined().contains(0x0D), "no Return may answer a dialog no hook reports")

        try await pool.write {
            try $0.execute(sql: "UPDATE terminal_sessions SET agent_state = 'working', agent_state_at = '2026-12-14T10:00:05.000Z' WHERE id = ?",
                           arguments: [row])
        }
        XCTAssertTrue(vm.asks.hasHookState(row), "the owner's first prompt ran the first hook")
    }

    /// P11: a resumed agy reports nothing until its first prompt; what the
    /// earlier run left on the row vouches for nothing.
    func testNoReturnAfterResumeWithoutPrompt() async throws {
        try await assertNoReturnBeforeTheRunsFirstHook(fresh: false)
    }

    /// P10: a new agy may be at its sign-in or folder-trust question.
    func testNoReturnBeforeFirstHook() async throws {
        try await assertNoReturnBeforeTheRunsFirstHook(fresh: true)
    }

    /// The events were lost between an answer's paste and its Return: the
    /// drawer and the pane's bar say to look at the terminal first, and the
    /// owner's Return ends the bar although every key there may answer a
    /// dialog. At an approval prompt a Return is the prompt's: the bar stays.
    func testATypedAnswersBarWithLostEventsSaysToLookAndEndsOnTheReturn() async throws {
        let (p, s, askID) = try await runningCodexSession()
        let vm = makeVM()
        var lost = false
        var approval = false
        vm.asks.eventsLost = { _ in lost }
        center.eventsLost = { _ in lost }
        center.inputAnswersDialog = { _ in lost || approval }
        processes[0].host.pause = { _ in lost = true }
        let ask = try await pickedAsk(vm, project: p, id: askID)

        let delivery = await vm.asks.answer(ask)

        XCTAssertEqual(delivery, .typed)
        let notice = try XCTUnwrap(vm.asks.answerNotices[askID])
        let look = "Answer typed, not sent. \(WorkchatOutgoing.lookFirst)"
        XCTAssertEqual(vm.asks.noticeText(notice, ask: ask), look)
        let hint = SessionLineHint(center: center, session: s, asks: vm.asks)
        XCTAssertNoThrow(try hint.inspect().find(text: look))
        XCTAssertEqual(OwnerAsksViewModel.pastedNote(into: .codex, besideText: false, eventsLost: true),
                       "Pasted into Codex, not sent. \(WorkchatOutgoing.lookFirst)")

        (lost, approval) = (false, true)
        processes[0].onOwnerInput?([0x0D])
        XCTAssertEqual(center.answerHints[s.id], .typed, "the Return answered the approval prompt")

        (lost, approval) = (true, false)
        processes[0].onOwnerInput?([0x1B, 0x5B, 0x42])
        XCTAssertEqual(center.answerHints[s.id], .typed, "an arrow key submits nothing")
        processes[0].onOwnerInput?([0x0D])
        XCTAssertNil(center.answerHints[s.id])
    }

    // MARK: - Owner-draft tracking

    /// The keys the capture saw, read under each profile: Codex's newline
    /// and the line breaks every agent shares are drafts; only a plain CR
    /// submits. `\` then Return stays a draft in Codex too (fail safe). The
    /// app's own pre-checks (PROJ-16's hold reason, the chat-question
    /// escalation) read the owner's drafts this way; the host keeps its own.
    func testIsSubmitPerProfile() {
        let drafts: [(String, [UInt8])] = [
            ("Ctrl+J", Array("a".utf8) + [0x0A]),
            ("Option+Return", Array("a".utf8) + [0x1B, 0x0D]),
            ("kitty Shift+Return", Array("a".utf8) + Array("\u{1B}[13;2u".utf8)),
            ("backslash Return", Array("a\\".utf8) + [0x0D]),
            ("text", Array("a".utf8)),
            ("Ctrl+C", [0x03]),
            ("empty", [])
        ]
        for profile in [AgentInputProfile.claude, .codex] {
            for (name, bytes) in drafts {
                XCTAssertFalse(TerminalCenter.isSubmit(bytes, backslashBefore: false, profile: profile), name)
            }
            XCTAssertTrue(TerminalCenter.isSubmit(Array("a".utf8) + [0x0D], backslashBefore: false, profile: profile))
            XCTAssertTrue(TerminalCenter.isSubmit([0x0D], backslashBefore: false, profile: profile))
            XCTAssertFalse(TerminalCenter.isSubmit([0x0D], backslashBefore: true, profile: profile), "after a `\\` typed earlier")
        }
    }

    /// The owner's Ctrl+J in Codex's composer is a draft for the app's
    /// pre-checks; their plain Return empties it.
    func testCodexOwnerDraftUsesCodexNewline() async throws {
        let (_, s, _) = try await runningCodexSession()
        processes[0].onOwnerInput?(Array("half".utf8) + [0x0A])
        XCTAssertTrue(center.promptHoldsText(s.id))

        processes[0].onOwnerInput?([0x0D])
        XCTAssertFalse(center.promptHoldsText(s.id))
    }

    /// #1748 (asks #1256, #1261): in Codex too Shift+Tab puts no text into
    /// the composer, so it leaves the draft state as it was; Esc and Ctrl+C
    /// stay drafts (a cancel may move a queued message back into it).
    func testProj12_CodexShiftTabKeepsTheDraftState() async throws {
        let (_, s, _) = try await runningCodexSession()
        let shiftTab: [UInt8] = [0x1B, 0x5B, 0x5A]
        processes[0].onOwnerInput?(shiftTab)
        XCTAssertFalse(center.promptHoldsText(s.id), "Shift+Tab alone left a draft")
        processes[0].onOwnerInput?(Array("half".utf8) + [0x0A])
        processes[0].onOwnerInput?(shiftTab)
        XCTAssertTrue(center.promptHoldsText(s.id), "Shift+Tab cleared the owner's draft")
        processes[0].onOwnerInput?([0x0D])
        for key: [UInt8] in [[0x1B], [0x03]] {
            XCTAssertFalse(center.promptHoldsText(s.id))
            processes[0].onOwnerInput?(key)
            XCTAssertTrue(center.promptHoldsText(s.id), "\(key) left no draft")
            processes[0].onOwnerInput?([0x0D])
        }
    }

    // MARK: - Strings

    /// The notes name the agent the line went to: Codex by its name; Claude
    /// Code's wording is unchanged.
    func testAnswerSentStringNamesCodex() async throws {
        let (p, _, askID) = try await runningCodexSession()
        let vm = makeVM()
        let ask = try await pickedAsk(vm, project: p, id: askID)

        let delivery = await vm.asks.answer(ask)

        XCTAssertEqual(delivery, .submitted)
        let notice = try XCTUnwrap(vm.asks.answerNotices[askID])
        XCTAssertEqual(vm.asks.noticeText(notice, ask: ask), "Answer sent to Codex")
        XCTAssertEqual(notice.text, "Answer sent to Claude", "the Claude Code wording")
        XCTAssertEqual(notice.text(agent: nil), "Answer sent to Claude", "an agent not known")
        XCTAssertEqual(OwnerAsksViewModel.sentNote(into: .codex), "Pasted into Codex — press Return to send")
        XCTAssertEqual(OwnerAsksViewModel.sentNote, "Pasted into Claude — press Return to send")
        XCTAssertEqual(OwnerAsksViewModel.sentBesideTextNote(into: .codex),
                       "Pasted into Codex next to text not sent yet — press Return to send them together")
        XCTAssertEqual(OwnerAsksViewModel.answerHeldNote,
                       "Answer saved — it goes to Claude once the permission prompt is resolved")
    }
}
