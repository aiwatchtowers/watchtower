import GRDB
@testable import WatchtowerCore
@testable import WatchtowerDesktop
import WatchtowerTestSupport
import XCTest

/// An agent the registry has but cannot start yet (`launch_pending`): no
/// choice list offers it, Settings never writes it, and a configured one is
/// refused with its reason, never run as Claude Code. XCTest, so the swapped
/// registry is restored before the next test reads it.
@MainActor
final class AgentLaunchPendingTests: XCTestCase {
    private var saved: AgentRegistry.Snapshot!
    private var dir: URL!
    private let pending = AgentKind(registryID: "sample-agent")
    private let refusal = "Sample sessions are not available yet in this version: not built yet"

    override func setUpWithError() throws {
        try super.setUpWithError()
        saved = AgentRegistry.shared.snapshot
        AgentRegistry.shared.replace(.bundled(adding: "sample-agent", displayName: "Sample", launchPending: "not built yet"))
        dir = FileManager.default.temporaryDirectory.appendingPathComponent("wt-pending-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
    }

    override func tearDown() {
        AgentRegistry.shared.replace(saved)
        try? FileManager.default.removeItem(at: dir)
        super.tearDown()
    }

    private func config(_ yaml: String) throws -> String {
        let path = dir.appendingPathComponent("config.yaml").path
        try yaml.write(toFile: path, atomically: true, encoding: .utf8)
        return path
    }

    /// The gate opens by itself: the same row without a reason is offered.
    func testNoChoiceListOffersAPendingAgentUntilItsReasonIsGone() {
        func lists() -> [[AgentKind]] {
            [
                AgentKind.launchable,
                AgentChoicePresentation.newSessionAgentChoices { _ in true }.map(\.agent),
                AgentChoicePresentation.workOnOthers(defaultAgent: .claude) { _ in true }.map(\.agent),
                AgentChoicePresentation.defaultAgentChoices(current: .claude)
            ]
        }
        XCTAssertTrue(pending.isKnown)
        XCTAssertTrue(AgentKind.allCases.contains(pending), "a stored session of it still reads")
        for list in lists() { XCTAssertFalse(list.contains(pending), "\(list)") }

        AgentRegistry.shared.replace(.bundled(adding: "sample-agent", displayName: "Sample"))
        for list in lists() { XCTAssertTrue(list.contains(pending), "\(list)") }
        XCTAssertNil(pending.launchRefusal)
    }

    /// A configured pending default keeps its own named row in the picker,
    /// with the reason under it.
    func testThePickerShowsAConfiguredPendingDefault() {
        let choices = AgentChoicePresentation.defaultAgentChoices(current: pending)
        XCTAssertEqual(choices, AgentKind.launchable + [pending])
        XCTAssertEqual(choices.last?.displayName, "Sample")
        XCTAssertEqual(pending.launchRefusal, refusal)
        XCTAssertNil(AgentKind.claude.launchRefusal)
        XCTAssertNil(AgentKind(registryID: "no-such-agent").launchRefusal, "an unknown id has its own refusal")
    }

    /// An unrelated save keeps a pending default another writer left; the
    /// owner can move off it.
    func testAnUnrelatedSaveKeepsAConfiguredPendingDefault() throws {
        let path = try config("workbench:\n  default_agent: sample-agent\n")
        let svc = ConfigService(configPath: path)
        XCTAssertEqual(svc.workbenchDefaultAgent, pending)
        svc.syncWorkers = 2
        try svc.save()
        XCTAssertEqual(ConfigService.readWorkbenchDefaultAgent(configPath: path), pending)

        svc.workbenchDefaultAgent = .codex
        try svc.save()
        XCTAssertEqual(ConfigService.readWorkbenchDefaultAgent(configPath: path), .codex)
    }

    /// As `config set workbench.default_agent` does: the save fails with the
    /// reason and the file stays as it was.
    func testSaveRefusesToWriteAPendingDefault() throws {
        let text = "workbench:\n  default_agent: codex\n"
        let path = try config(text)
        let svc = ConfigService(configPath: path)
        svc.workbenchDefaultAgent = pending
        XCTAssertThrowsError(try svc.save()) { XCTAssertEqual($0.localizedDescription, self.refusal) }
        XCTAssertEqual(try String(contentsOfFile: path, encoding: .utf8), text)
    }

    /// Every start checks `newSessionRefusal`, the hand-off sheet included.
    func testAStartOfAPendingAgentIsRefusedWithItsReason() throws {
        let (pool, path) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: path) }
        let vm = WorkbenchesViewModel(dbPool: pool, cli: nil)
        XCTAssertEqual(vm.newSessionRefusal(agent: pending), refusal)
        XCTAssertNil(vm.newSessionRefusal(agent: .codex))
    }
}
