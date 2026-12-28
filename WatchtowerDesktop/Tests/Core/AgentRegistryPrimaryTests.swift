import Observation
import os
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore

/// `default_agent` is the owner's configured default once `agents --json`
/// answers; `primary_agent` is the registry's first session agent, whatever
/// the owner picked. Every site that named Claude Code before the registry
/// reads the primary one, so an owner whose default is Codex sees each of
/// them exactly as before (#2850).
@MainActor
final class AgentRegistryPrimaryTests: XCTestCase {
    private var saved: AgentRegistry.Snapshot!

    override func setUp() {
        super.setUp()
        saved = AgentRegistry.shared.snapshot
        AgentRegistry.shared.replace(.bundled(defaultAgent: "codex"))
    }

    override func tearDown() {
        AgentRegistry.shared.replace(saved)
        super.tearDown()
    }

    private func session(_ kind: TerminalSession.Kind) -> TerminalSession {
        TerminalSession(
            id: 1, projectID: 1, kind: kind, title: "s", titleSource: .auto, targetID: nil,
            folderPath: "/tmp/acme", agentSessionID: "uuid", createdAt: "t", lastActiveAt: "t"
        )
    }

    func testThePrimaryIsTheRegistrysFirstNotTheConfiguredDefault() {
        XCTAssertEqual(AgentKind.defaultAgent, .codex, "the owner's configured default")
        XCTAssertEqual(AgentKind.primary, .claude)
        XCTAssertEqual(AgentKind.primary.rawValue, AgentFixtures.primaryAgent)
        XCTAssertEqual(AgentRegistry.shared.primaryProvider, "claude")
    }

    func testTheBundledDocumentCarriesThePrimary() throws {
        XCTAssertEqual(AgentRegistry.bundled.primaryAgent, AgentFixtures.primaryAgent)
        XCTAssertEqual(AgentRegistry.bundled.primaryProvider, "claude")
        // An answer without the keys takes the bundled ones.
        var json = try XCTUnwrap(JSONSerialization.jsonObject(with: AgentRegistry.bundledData) as? [String: Any])
        json.removeValue(forKey: "primary_agent")
        json.removeValue(forKey: "primary_provider")
        json["default_agent"] = "codex"
        let decoded = try AgentRegistry.decode(try JSONSerialization.data(withJSONObject: json))
        XCTAssertEqual(decoded.primaryAgent, AgentFixtures.primaryAgent)
        XCTAssertEqual(decoded.primaryProvider, "claude")
        XCTAssertEqual(decoded.defaultAgent, "codex")
    }

    func testASessionOfThePrimaryCarriesNoTagAndCodexStillDoes() {
        func tag(_ kind: TerminalSession.Kind) -> String? {
            SessionSwitcherPresentation.rows([session(kind)], liveIDs: [], statuses: [:], now: Date()).first?.agentTag
        }
        XCTAssertNil(tag(.claude))
        XCTAssertEqual(tag(.codex), "Codex")
        XCTAssertNil(tag(.shell))
    }

    func testAShellsDeleteMessageIsThePrimarysAsBefore() {
        XCTAssertEqual(AgentChoicePresentation.deleteSessionMessage(.shell),
                       "Its process stops and it leaves the list. Claude Code's own transcript is kept.")
    }

    func testTheStandaloneMenuStartsTheAgentThatRunsWithoutAWorkbench() {
        XCTAssertEqual(AgentChoicePresentation.standaloneAgent, .claude)
    }

    // MARK: - Publishing a replace

    func testReplaceBumpsTheVersionAndNotifiesObservers() {
        let registry = AgentRegistry()
        let before = registry.version
        let changed = OSAllocatedUnfairLock(initialState: false)
        withObservationTracking {
            _ = registry.sessionRows
        } onChange: {
            changed.withLock { $0 = true }
        }
        registry.replace(.bundled(defaultAgent: "codex"))
        XCTAssertEqual(registry.version, before + 1)
        XCTAssertTrue(changed.withLock { $0 }, "a picker reading the rows re-renders")
    }

    /// A replace with the snapshot the registry already holds changes
    /// nothing: no version bump, no observer told (every foreground reloads).
    func testReplacingWithAnEqualSnapshotChangesNothing() {
        let registry = AgentRegistry(.bundled(defaultAgent: "codex"))
        let before = registry.version
        let changed = OSAllocatedUnfairLock(initialState: false)
        withObservationTracking {
            _ = registry.version
        } onChange: {
            changed.withLock { $0 = true }
        }
        registry.replace(.bundled(defaultAgent: "codex"))
        XCTAssertEqual(registry.version, before)
        XCTAssertFalse(changed.withLock { $0 }, "no re-render for the same rows")
    }

    // MARK: - Lookup by id

    func testLookupsUseTheSnapshotsIndex() {
        var snapshot = AgentRegistry.Snapshot.bundled(adding: "sample-agent", displayName: "Sample")
        XCTAssertEqual(snapshot.row("sample-agent")?.displayName, "Sample")
        XCTAssertEqual(snapshot.sessionRow("codex")?.id, "codex")
        XCTAssertNil(snapshot.sessionRow("ollama"), "a row without a session")
        XCTAssertNotNil(snapshot.row("ollama"))
        XCTAssertNil(snapshot.row("gemini"))
        snapshot.rows.removeAll { $0.id == "codex" }
        XCTAssertNil(snapshot.row("codex"), "the index follows the rows")
        XCTAssertEqual(snapshot.sessionRows.map(\.id), ["claude", "opencode", "agy", "copilot", "sample-agent"])
    }
}
