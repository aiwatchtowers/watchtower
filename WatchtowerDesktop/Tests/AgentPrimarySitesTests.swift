import XCTest
import GRDB
@testable import WatchtowerDesktop
@testable import WatchtowerCore
import WatchtowerTestSupport

/// Each Desktop place that named Claude Code before the registry reads the
/// primary agent, not the owner's configured default (`default_agent`): with
/// a registry whose default is Codex, every one shows and does what it did
/// before (#2850). XCTest, so the swapped registry is restored before the
/// next test reads it.
@MainActor
final class AgentPrimarySitesTests: XCTestCase {
    private var saved: AgentRegistry.Snapshot!

    override func setUp() {
        super.setUp()
        saved = AgentRegistry.shared.snapshot
        AgentRegistry.shared.replace(.bundled(defaultAgent: "codex"))
        XCTAssertEqual(AgentKind.defaultAgent, .codex)
    }

    override func tearDown() {
        AgentRegistry.shared.replace(saved)
        super.tearDown()
    }

    private func session(_ kind: TerminalSession.Kind, title: String = "Fix") -> TerminalSession {
        TerminalSession(
            id: 1, projectID: 1, kind: kind, title: title, titleSource: .auto, targetID: nil,
            folderPath: "/tmp/acme", agentSessionID: "uuid", createdAt: "t", lastActiveAt: "t"
        )
    }

    func testTheHandOffSheetNamesCodexSessionsOnly() {
        func label(_ kind: TerminalSession.Kind) -> String {
            HandToSessionSheet.label(CodeHandoffSessionChoice(session: session(kind), state: .notStarted))
        }
        XCTAssertTrue(label(.claude).hasPrefix("Fix — "), label(.claude))
        XCTAssertTrue(label(.codex).hasPrefix("Fix (Codex) — "), label(.codex))
        XCTAssertTrue(label(.shell).hasPrefix("Fix — "), label(.shell))
    }

    func testTheAskNotesNameClaudeForNoAgentAndAnUnknownIdAsUnknown() {
        XCTAssertEqual(OwnerAsksViewModel.agentNoteName(nil), "Claude")
        XCTAssertEqual(OwnerAsksViewModel.agentNoteName(.claude), "Claude")
        XCTAssertEqual(OwnerAsksViewModel.agentNoteName(.codex), "Codex")
        XCTAssertEqual(OwnerAsksViewModel.agentNoteName(AgentKind(registryID: "gemini")), "unknown agent gemini")
        XCTAssertEqual(OwnerAsksViewModel.answerSentNote, "Answer sent to Claude")
        XCTAssertEqual(OwnerAsksViewModel.sentNote, "Pasted into Claude — press Return to send")
    }

    func testTheHandOffPausesAreClaudeCodes() {
        XCTAssertEqual(TerminalCenter.primaryAgentInput, AgentInputProfile.for(.claude))
        XCTAssertEqual(TerminalCenter.submitDelay, AgentInputProfile.for(.claude).pasteSettle)
    }

    func testAHandOffWithoutAWorkbenchModelStartsClaudeCode() {
        XCTAssertEqual(CodeHandoffCenter().defaultTarget(workbenchID: 1), .newSession(.claude))
    }

    func testANewWorkbenchModelStartsFromClaudeCodeUntilItReadsTheConfig() throws {
        let (pool, path) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: path) }
        let vm = WorkbenchesViewModel(dbPool: pool, cli: nil)
        XCTAssertEqual(vm.defaultAgent, .claude)
        XCTAssertEqual(vm.readDefaultAgent(), .claude)
    }

    func testTheWorkbenchPathFieldIsCodexsAsBefore() {
        XCTAssertTrue(AgentChoicePresentation.showsWorkbenchPathField(.codex))
        XCTAssertFalse(AgentChoicePresentation.showsWorkbenchPathField(.claude))
        XCTAssertFalse(AgentChoicePresentation.showsWorkbenchPathField(AgentKind(registryID: "gemini")))
    }

    func testAConfigWithoutADefaultAgentReadsClaudeCodeAndWritesNothing() throws {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("wt-primary-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: dir) }
        let path = dir.appendingPathComponent("config.yaml").path
        try "sync:\n  workers: 1\n".write(toFile: path, atomically: true, encoding: .utf8)
        XCTAssertEqual(ConfigService.readWorkbenchDefaultAgent(configPath: path), .claude)
        let config = ConfigService(configPath: path)
        XCTAssertEqual(config.workbenchDefaultAgent, .claude)
        try config.save()
        XCTAssertFalse(try String(contentsOfFile: path, encoding: .utf8).contains("workbench"))
        XCTAssertEqual(ConfigService.readWorkbenchDefaultAgent(configPath: dir.appendingPathComponent("none").path), .claude)
    }
}
