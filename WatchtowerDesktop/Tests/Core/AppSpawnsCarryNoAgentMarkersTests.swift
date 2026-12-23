import Foundation
import XCTest
@testable import WatchtowerCore

/// Every child the app starts runs for the owner, so none inherits an AI
/// agent's environment marker (`Constants.agentEnvMarkers`, Go
/// `agentEnvMarkers`, AGENT-07). The app launched from an agent's shell
/// carries such a marker in its own environment; before #3057 the chat's
/// `ai query` handed it on, and the CLI refused the owner's turn as an
/// agent's (the project console it was seen on went with #3058). The CLI's
/// own refusals are unchanged: an agent's shell running an owner verb still
/// carries its marker and is still refused (AGENT-07, e.g.
/// `TestAgent07_SettleDraftRefusedUnderAgent`).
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

    /// How many `Process()` each file may start without setting an
    /// environment in the same function, and why. Exact counts: a new launch
    /// in one of these files fails the scan too.
    static let inheritingSpawnsAllowed: [String: Int] = [
        "WatchtowerCore/Utilities/MemoryVaultGit.swift": 3, // git, xcode-select
        "WatchtowerCore/Services/GitHubRemote.swift": 1, // git
        "Views/Settings/LogsSettings.swift": 2, // tail, wc
        "Services/UpdateService.swift": 2, // ditto, the relaunch waiter's sh/open
        // Factories whose callers set the environment:
        "ViewModels/GoogleAccountsViewModel.swift": 3, // startSignIn sets the login environment
        "WatchtowerCore/Services/ProcessCompactionCLI.swift": 1, // check()/compact() set the resolved one
        "WatchtowerCore/Services/ProcessEncryptionCLI.swift": 1 // check()/startEncrypt()/restorePlaintext() set the resolved one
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
            let inheriting = try Self.inheritingLaunches(text)
            if inheriting != Self.inheritingSpawnsAllowed[rel, default: 0] {
                XCTFail("\(rel): \(inheriting) Process() with no environment set in the same function — it inherits "
                    + "the app's, agent markers included; set Constants.appEnvironment() or a resolved environment")
            }
        }
        XCTAssertGreaterThan(scanned, 500, "the scan found too few files: wrong path?")
        for rel in Self.rawReadersAllowed.union(Self.inheritingSpawnsAllowed.keys) {
            XCTAssertTrue(FileManager.default.fileExists(atPath: Self.sources.appendingPathComponent(rel).path),
                          "\(rel) is allowed but gone: drop it from the list")
        }
    }

    private static func ranges(_ pattern: String, _ text: String) throws -> [Range<String.Index>] {
        try NSRegularExpression(pattern: pattern)
            .matches(in: text, range: NSRange(text.startIndex..., in: text))
            .compactMap { Range($0.range, in: text) }
    }

    /// True when the text uses the raw environment other than to look up one key.
    static func readsWholeRawEnvironment(_ text: String) throws -> Bool {
        try !ranges(#"ProcessInfo\.processInfo\.environment(?!\[)"#, text).isEmpty
    }

    /// How many `Process()` (a `makeProcess()` factory call is not one) have no
    /// `.environment = ` between them and the next `func`: the rest of their
    /// own function, where the launch is configured.
    static func inheritingLaunches(_ text: String) throws -> Int {
        let funcs = try ranges(#"(?<![A-Za-z0-9_])func\s"#, text).map(\.lowerBound)
        return try ranges(#"(?<![A-Za-z0-9_])Process\(\)"#, text).filter { launch in
            let end = funcs.first { $0 > launch.upperBound } ?? text.endIndex
            return !text[launch.upperBound..<end].contains(".environment = ")
        }.count
    }

    func testTheScannerTellsAKeyLookupFromTheWholeDictionary() throws {
        XCTAssertFalse(try Self.readsWholeRawEnvironment(#"let x = ProcessInfo.processInfo.environment["HOME"]"#))
        XCTAssertTrue(try Self.readsWholeRawEnvironment("process.environment = ProcessInfo.processInfo.environment"))
        XCTAssertTrue(try Self.readsWholeRawEnvironment(
            #"_ = ProcessInfo.processInfo.environment["A"]; f(ProcessInfo.processInfo.environment)"#))
        XCTAssertEqual(try Self.inheritingLaunches("let process = Process()"), 1)
        XCTAssertEqual(try Self.inheritingLaunches("processes[id] ?? makeProcess()"), 0)
        XCTAssertEqual(try Self.inheritingLaunches("func a() { let p = Process(); p.environment = env }"), 0)
        // The pre-review DaemonManager: a factory with no environment, another function that sets one.
        let factoryAndDaemon = """
            func makeProcess() -> Process { let process = Process(); return process }
            func detach() { let process = makeProcess(); process.environment = env }
            """
        XCTAssertEqual(try Self.inheritingLaunches(factoryAndDaemon), 1)
    }
}
