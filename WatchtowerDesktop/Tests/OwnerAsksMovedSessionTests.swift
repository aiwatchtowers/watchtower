import GRDB
import WatchtowerCore
@testable import WatchtowerDesktop
import WatchtowerTestSupport
import XCTest

/// The notice of an answer whose ask a stall restart moved to another
/// session after its card was read: it speaks of the session the line went
/// to.
@MainActor
final class OwnerAsksMovedSessionTests: XCTestCase {
    nonisolated private static let questions =
        #"{"questions":[{"id":"a","question":"Ship?","options":[{"label":"Yes"},{"label":"No"}]}]}"#

    /// Keeps the Watchman center, which the view model holds weakly.
    private struct Moved {
        let vm: WorkbenchesViewModel
        let watchman: WatchmanCenter
        let ask: OwnerAsk
        let project: Int64
        let replacement: Int64
    }

    /// An answer picked for an ask whose card names the old Claude session
    /// and whose row names the Codex one Watchman has through #7; `umbrella`
    /// shows the Watchman view for it.
    private func moved(umbrella: Int64? = nil) async throws -> Moved {
        let (pool, path) = try TestDatabase.createPool()
        addTeardownBlock { TestDatabase.cleanup(path: path) }
        let suite = "OwnerAsksMovedSessionTests-\(UUID().uuidString)"
        let defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        addTeardownBlock { UserDefaults().removePersistentDomain(forName: suite) }
        let folder = FileManager.default.temporaryDirectory.appendingPathComponent("wt moved \(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        addTeardownBlock { try? FileManager.default.removeItem(at: folder) }
        let acme = folder.path
        let (project, old, replacement, askID) = try await pool.write { d -> (Int64, TerminalSession, TerminalSession, Int64) in
            let project = try TestDatabase.insertWorkbench(d, folder: acme)
            let old = try TerminalSessionQueries.create(d, .init(
                projectID: project, kind: .claude, title: "old", folderPath: acme,
                agentSessionID: UUID().uuidString.lowercased()))
            let replacement = try TerminalSessionQueries.create(d, .init(
                projectID: project, kind: .codex, title: "new", folderPath: acme))
            let ask = try TestDatabase.insertOwnerAsk(d, projectID: project, sessionID: old.id, payload: Self.questions)
            return (project, old, replacement, ask)
        }
        let center = TerminalCenter(
            makeProcess: {
                let process = FakeTerminalSession()
                process.bracketedPasteMode = false
                return process
            },
            signaller: ProcessGroupSignaller(signal: { _, _ in }, isAlive: { _ in false }, sleep: { _ in })
        )
        center.shell = { "/bin/zsh" }
        center.copyToClipboard = { _ in }
        center.start(old, fresh: true)
        center.start(replacement, fresh: true, launchArgs: AgentLaunchArgs(binary: "/Users/example/bin/codex", pathPrepend: "", args: []))
        XCTAssertEqual(center.states[replacement.id], .running)
        let vm = WorkbenchesViewModel(dbPool: pool, cli: WorkbenchCLI(runner: FakeCLIRunner()), defaults: defaults,
                                      terminalCenter: center)
        vm.asks.hasHookState = { _ in true }
        vm.asks.refreshStates = { true }
        vm.asks.holdSleep = { _ in try? await parkUntilTaskCancelled() }
        let state = WatchmanArmedState(arming: .viaTarget(since: nil), targets: [7], goal: .init(met: 0, total: 1),
                                       goalTarget: 7, umbrella: umbrella)
        let watchman = WatchmanCenter(runner: FakeCLIRunner(), armings: [replacement.id: state])
        vm.watchman = watchman
        await vm.loadSessions(projectID: project)
        await vm.asks.load(projectID: project)
        let ask = try XCTUnwrap(vm.asks.openAsks[project]?.first { $0.id == askID })
        XCTAssertEqual(ask.sessionID, old.id, "the card names the old session")
        try await pool.write { d in
            try d.execute(sql: "UPDATE owner_asks SET session_id = ? WHERE id = ?", arguments: [replacement.id, askID])
        }
        vm.asks.drafts.update(askID) { $0.picks["a"] = .init(labels: ["Yes"]) }
        return Moved(vm: vm, watchman: watchman, ask: ask, project: project, replacement: replacement.id)
    }

    func testNoticeSpeaksOfTheSessionTheAnswerWentTo() async throws {
        let m = try await moved()
        let (vm, ask, askID) = (m.vm, m.ask, m.ask.id)

        let delivery = await vm.asks.answer(ask)

        XCTAssertEqual(delivery, .copied)
        let notice = try XCTUnwrap(vm.asks.answerNotices[askID])
        XCTAssertEqual(vm.asks.noticeText(notice, ask: ask),
                       "Take #7 back on its panel first. \(OwnerAsksViewModel.answerCopiedNote)")
        XCTAssertEqual(vm.asks.noticeText(.delivered(.submitted), ask: ask), OwnerAsksViewModel.answerSentNote(to: .codex))
        vm.asks.dismissNotice(askID: askID)
        XCTAssertNil(vm.asks.answeredSessions[askID])
        withExtendedLifetime(m) {}
    }

    /// Watchman has the session, but another one shows the goal's view: this
    /// one's terminal is on screen to paste into, so the notice names no Take
    /// back. `testNoticeSpeaksOfTheSessionTheAnswerWentTo` has the one with
    /// the view.
    func testNoticeOfACoveredSubSessionNamesNoTakeBack() async throws {
        let m = try await moved(umbrella: 99)
        let delivery = await m.vm.asks.answer(m.ask)
        XCTAssertEqual(delivery, .copied)
        XCTAssertEqual(m.vm.layout(projectID: m.project).visiblePanes, [.session(m.replacement)])
        let notice = try XCTUnwrap(m.vm.asks.answerNotices[m.ask.id])
        XCTAssertEqual(m.vm.asks.noticeText(notice, ask: m.ask), OwnerAsksViewModel.answerCopiedNote)
        withExtendedLifetime(m) {}
    }

    /// The owner dismissed the held answer's notice, which forgot its
    /// session: the notice of the later try still speaks of that session.
    func testAHeldAnswerTriedAfterItsNoticeWasDismissedKeepsItsSession() async throws {
        let m = try await moved()
        let (vm, ask, askID) = (m.vm, m.ask, m.ask.id)
        var approval = true
        vm.asks.needsApproval = { id in id == m.replacement && approval }
        let delivery = await vm.asks.answer(ask)
        XCTAssertEqual(delivery, .held)
        vm.asks.dismissNotice(askID: askID)
        XCTAssertNil(vm.asks.answeredSessions[askID])

        approval = false
        await vm.asks.deliverHeldAnswers()

        XCTAssertEqual(vm.asks.answerNotices[askID], .delivered(.copied))
        XCTAssertEqual(vm.asks.answeredSessions[askID], m.replacement)
        XCTAssertEqual(vm.asks.noticeText(.delivered(.copied), ask: ask),
                       "Take #7 back on its panel first. \(OwnerAsksViewModel.answerCopiedNote)")
        withExtendedLifetime(m) {}
    }
}
