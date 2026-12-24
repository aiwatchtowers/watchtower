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
        let codex = AgentChoicePresentation.workbenchPathField(.codex)
        XCTAssertEqual(codex?.id, "codex")
        XCTAssertEqual(codex?.label, "Codex CLI path")
        XCTAssertNil(AgentChoicePresentation.workbenchPathField(.claude), "the primary agent's path is elsewhere")
        XCTAssertNil(AgentChoicePresentation.workbenchPathField(AgentKind(registryID: "gemini")))
    }

    /// The field follows the row: any other session agent with a path
    /// setting gets its own, under its own key, whatever the key is.
    func testAThirdAgentWithAPathSettingGetsItsOwnField() throws {
        var snapshot = AgentRegistry.Snapshot.bundled(adding: "sample-agent", displayName: "Sample")
        var row = try XCTUnwrap(snapshot.row("sample-agent"))
        row.setup.pathKey = "agents.sample-agent.path"
        snapshot.rows[snapshot.rows.count - 1] = row
        AgentRegistry.shared.replace(snapshot)
        let field = AgentChoicePresentation.workbenchPathField(AgentKind(registryID: "sample-agent"))
        XCTAssertEqual(field?.id, "sample-agent")
        XCTAssertEqual(field?.label, "Sample CLI path", "the row's name, never the raw id")

        row.setup.pathKey = ""
        snapshot.rows[snapshot.rows.count - 1] = row
        AgentRegistry.shared.replace(snapshot)
        XCTAssertNil(AgentChoicePresentation.workbenchPathField(AgentKind(registryID: "sample-agent")), "no path setting, no field")
    }

    /// An unknown configured default stays in the picker as its own row, so
    /// the owner sees why a start is refused; a known one adds nothing.
    func testThePickerShowsAnUnknownDefaultAsItsOwnRow() {
        let unknown = AgentKind(registryID: "sample-agent")
        let choices = AgentChoicePresentation.defaultAgentChoices(current: unknown)
        XCTAssertEqual(choices, AgentKind.launchable + [unknown])
        XCTAssertEqual(choices.last?.displayName, "unknown agent sample-agent")
        XCTAssertEqual(AgentChoicePresentation.defaultAgentChoices(current: .codex), AgentKind.launchable)
    }

    /// The refusal of a start whose default agent is unknown names the id
    /// and where to change it.
    func testAnUnknownDefaultsRefusalNamesItAndSettings() {
        let refusal = AgentChoicePresentation.unknownDefaultAgentRefusal(AgentKind(registryID: "sample-agent"))
        XCTAssertTrue(refusal.contains("\"sample-agent\""), refusal)
        XCTAssertEqual(refusal, "The default agent \"sample-agent\" is unknown to this version of Watchtower. "
            + "Pick another in Settings → System → Workbench.")
    }

    /// Settings edits any session agent's path by its id, through the one
    /// reader/writer pair the field uses: a third agent's row with a path
    /// setting is read and written under `agents.<id>.path` like Codex's.
    func testConfigEditsAThirdAgentsPathByItsID() throws {
        var snapshot = AgentRegistry.Snapshot.bundled(adding: "sample-agent", displayName: "Sample")
        var row = try XCTUnwrap(snapshot.row("sample-agent"))
        row.setup.pathKey = "agents.sample-agent.path"
        snapshot.rows[snapshot.rows.count - 1] = row
        AgentRegistry.shared.replace(snapshot)
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("wt-path-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: dir) }
        let path = dir.appendingPathComponent("config.yaml").path
        try "agents:\n  sample-agent:\n    path: /opt/sample\n".write(toFile: path, atomically: true, encoding: .utf8)
        let config = ConfigService(configPath: path)
        let field = try XCTUnwrap(AgentChoicePresentation.workbenchPathField(AgentKind(registryID: "sample-agent")))
        XCTAssertEqual(config.agentPath(field.id), "/opt/sample")
        config.setAgentPath(field.id, "/usr/local/sample")
        try config.save()
        XCTAssertEqual(ConfigService(configPath: path).agentPath("sample-agent"), "/usr/local/sample")
        config.setAgentPath(field.id, nil)
        try config.save()
        XCTAssertFalse(try String(contentsOfFile: path, encoding: .utf8).contains("sample"))
    }

    /// An unset or empty `ai.provider` is the registry's primary provider,
    /// as Go reads it, never a literal Claude; any other id is kept as
    /// written, an unknown one too (never another harness — HARNESS-02).
    func testSettingsReadAnUnsetProviderAsTheRegistrysPrimary() throws {
        var snapshot = AgentRegistry.Snapshot.bundled(defaultAgent: "codex")
        snapshot.primaryProvider = "codex"
        AgentRegistry.shared.replace(snapshot)
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("wt-provider-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: dir) }
        let path = dir.appendingPathComponent("config.yaml").path
        for (yaml, want) in [("{}\n", "codex"), ("ai:\n  provider: \"\"\n", "codex"),
                             ("ai:\n  provider: sample-agent\n", "sample-agent")] {
            try yaml.write(toFile: path, atomically: true, encoding: .utf8)
            XCTAssertEqual(ConfigService(configPath: path).effectiveAIProvider, want, yaml)
        }
    }

    /// Settings → Workbench shows the default agent's path beside a local AI
    /// server, judged by the provider Settings shows (`effectiveAIProvider`):
    /// an unset `ai.provider` is the registry's primary provider, local here.
    func testTheWorkbenchPathFieldReadsTheEffectiveProvider() throws {
        var snapshot = AgentRegistry.Snapshot.bundled(defaultAgent: "codex")
        snapshot.primaryProvider = "ollama"
        AgentRegistry.shared.replace(snapshot)
        let catalog = AIModelCatalog(providers: ProviderCatalogFixture.providers())
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("wt-field-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: dir) }
        let path = dir.appendingPathComponent("config.yaml").path
        for (yaml, shown) in [("workbench: {default_agent: codex}\n", true),
                              ("ai: {provider: \"\"}\nworkbench: {default_agent: codex}\n", true),
                              ("ai: {provider: claude}\nworkbench: {default_agent: codex}\n", false),
                              ("ai: {provider: ollama}\nworkbench: {default_agent: claude}\n", false)] {
            try yaml.write(toFile: path, atomically: true, encoding: .utf8)
            let field = ConfigService(configPath: path).workbenchPathField(catalog: catalog)
            XCTAssertEqual(field?.id, shown ? "codex" : nil, yaml)
        }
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
