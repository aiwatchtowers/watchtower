import Foundation
import XCTest
@testable import WatchtowerCore

/// Every child the app starts runs for the owner, so none inherits an AI
/// agent's environment marker (`Constants.agentEnvMarkers`, Go
/// `agentEnvMarkers`, AGENT-07). The app launched from an agent's shell
/// carries such a marker in its own environment; before #3057 the chat's
/// `ai query` handed it on, and the CLI refused the owner's project console
/// turn ("refusing to start a project console turn under an AI agent
/// (CLAUDECODE is set)"). The CLI's own refusal is unchanged: an agent's
/// shell running `watchtower ai query --compose orchestrator` still carries
/// its marker and is still refused (`TestOrchestratorQuery_RefusedUnderAgent`).
final class AppSpawnsCarryNoAgentMarkersTests: XCTestCase {
    private static let sources = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent() // Core
        .deletingLastPathComponent() // Tests
        .deletingLastPathComponent() // WatchtowerDesktop
        .appendingPathComponent("Sources")

    /// Sets every marker in this process for the body, as an agent's shell
    /// that launched the app would have.
    private func underAgentMarkers(_ body: () throws -> Void) rethrows {
        let saved = Constants.agentEnvMarkers.map { ($0, ProcessInfo.processInfo.environment[$0]) }
        for name in Constants.agentEnvMarkers { setenv(name, "1", 1) }
        defer {
            for (name, value) in saved {
                if let value { setenv(name, value, 1) } else { unsetenv(name) }
            }
        }
        try body()
    }

    private func assertNoMarker(_ env: [String: String], _ what: String, line: UInt = #line) {
        for name in Constants.agentEnvMarkers {
            XCTAssertNil(env[name], "\(what) hands \(name) to its child", line: line)
        }
    }

    func testOwnerChatAndTestChildrenCarryNoMarker() {
        underAgentMarkers {
            assertNoMarker(WatchtowerAIService.ownerEnvironment, "ownerEnvironment")
            assertNoMarker(WatchtowerAIService.environment(merging: ["X": "1"]), "environment(merging:)")
            XCTAssertEqual(WatchtowerAIService.environment(merging: ["X": "1"])["X"], "1")
        }
    }

    func testAppEnvironmentAndItsFallbackCarryNoMarker() {
        underAgentMarkers {
            assertNoMarker(Constants.appEnvironment(), "appEnvironment()")
            assertNoMarker(Constants.resolvedEnvironmentIfReady(), "resolvedEnvironmentIfReady()")
            XCTAssertNotNil(Constants.appEnvironment()["PATH"], "the rest of the environment stays")
        }
    }

    /// The app's raw environment is read only through `Constants`
    /// (`appEnvironment()`, the login-shell probe); elsewhere only a single
    /// key may be looked up. These files read one non-marker key through an
    /// injectable default and never hand the dictionary to a child.
    static let rawReadersAllowed: Set = [
        "WatchtowerCore/Utilities/Constants.swift",
        "WatchtowerCore/Services/HubControlClient.swift", // WATCHTOWER_HUB_DIR
        "WatchtowerCore/Services/TaskOutputFile.swift" // CLAUDE_CODE_TMPDIR
    ]

    /// Files that start a `Process` without setting its environment: each
    /// runs a system tool, never `watchtower` or a model CLI.
    static let inheritingSpawnsAllowed: Set = [
        "WatchtowerCore/Utilities/Constants.swift", // the login-shell probe
        "WatchtowerCore/Utilities/MemoryVaultGit.swift", // git, xcode-select
        "WatchtowerCore/Services/GitHubRemote.swift", // git
        "Views/Settings/LogsSettings.swift", // tail, wc
        "Services/UpdateService.swift" // ditto, the relaunch waiter's sh/open
    ]

    func testNoSpawnInheritsTheRawEnvironment() throws {
        let enumerator = try XCTUnwrap(FileManager.default.enumerator(at: Self.sources, includingPropertiesForKeys: nil))
        var scanned = 0
        for case let url as URL in enumerator where url.pathExtension == "swift" {
            scanned += 1
            let rel = String(url.path.dropFirst(Self.sources.path.count + 1))
            let text = try String(contentsOf: url, encoding: .utf8)
            if try Self.readsWholeRawEnvironment(text), !Self.rawReadersAllowed.contains(rel) {
                XCTFail("\(rel): uses ProcessInfo.processInfo.environment whole — take Constants.appEnvironment() "
                    + "(or a resolved environment) so no agent marker reaches a child")
            }
            if try Self.startsAProcess(text), !text.contains(".environment = "),
               !Self.inheritingSpawnsAllowed.contains(rel) {
                XCTFail("\(rel): starts a Process without setting its environment — it would inherit the app's, "
                    + "agent markers included; set Constants.appEnvironment() or a resolved environment")
            }
        }
        XCTAssertGreaterThan(scanned, 500, "the scan found too few files: wrong path?")
        for rel in Self.rawReadersAllowed.union(Self.inheritingSpawnsAllowed) {
            XCTAssertTrue(FileManager.default.fileExists(atPath: Self.sources.appendingPathComponent(rel).path),
                          "\(rel) is allowed but gone: drop it from the list")
        }
    }

    private static func matches(_ pattern: String, _ text: String) throws -> Bool {
        try NSRegularExpression(pattern: pattern).firstMatch(in: text, range: NSRange(text.startIndex..., in: text)) != nil
    }

    /// True when the text uses the raw environment other than to look up one key.
    static func readsWholeRawEnvironment(_ text: String) throws -> Bool {
        try matches(#"ProcessInfo\.processInfo\.environment(?!\[)"#, text)
    }

    /// True when the text builds a `Process` (not a `makeProcess()` factory call).
    static func startsAProcess(_ text: String) throws -> Bool {
        try matches(#"(?<![A-Za-z0-9_])Process\(\)"#, text)
    }

    func testTheScannerTellsAKeyLookupFromTheWholeDictionary() throws {
        XCTAssertFalse(try Self.readsWholeRawEnvironment(#"let x = ProcessInfo.processInfo.environment["HOME"]"#))
        XCTAssertTrue(try Self.readsWholeRawEnvironment("process.environment = ProcessInfo.processInfo.environment"))
        XCTAssertTrue(try Self.readsWholeRawEnvironment(
            #"_ = ProcessInfo.processInfo.environment["A"]; f(ProcessInfo.processInfo.environment)"#))
        XCTAssertTrue(try Self.startsAProcess("let process = Process()"))
        XCTAssertFalse(try Self.startsAProcess("processes[id] ?? makeProcess()"))
    }
}
