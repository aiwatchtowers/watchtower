import GRDB
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore

/// The Swift reader of `ai.local_only` judges a file as Go's `config.Load`
/// does: the cases are those of `internal/config/config_test.go`
/// (`TestLocalOnly_*`, `TestLoad_AmbiguousLocalOnlyIsRefused`,
/// `TestLoad_UnambiguousLocalOnlyLoads`).
final class LocalOnlySettingsTests: XCTestCase {
    private var dir: URL!

    override func setUpWithError() throws {
        dir = FileManager.default.temporaryDirectory.appendingPathComponent("local-only-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
    }

    override func tearDown() {
        try? FileManager.default.removeItem(at: dir)
        super.tearDown()
    }

    private func file(_ body: String) throws -> String {
        let url = dir.appendingPathComponent("config.yaml")
        try Data(body.utf8).write(to: url)
        return url.path
    }

    private func ticked(_ body: String) throws -> [LocalOnlySettings.Source] {
        LocalOnlySettings.current(configPath: try file(body)).ticked
    }

    private let on = "ai:\n  local_only:\n    enabled: true\n    sources: [slack]\n    model: local-model\n"

    func testNothingIsTickedByDefault() throws {
        XCTAssertEqual(LocalOnlySettings.current(configPath: dir.appendingPathComponent("absent.yaml").path), .off)
        for body in ["", "active_workspace: acme\n", "ai:\n", "ai:\n  provider: claude\n", "ai:\n  local_only:\n",
                     "AI:\n  provider: claude\nai:\n  workers: 2\n"] {
            XCTAssertEqual(LocalOnlySettings.current(configPath: try file(body)), .off, body)
        }
    }

    func testReadsTheTickedSources() throws {
        XCTAssertEqual(try ticked(on), [.slack])
        XCTAssertEqual(try ticked(on.replacingOccurrences(of: "[slack]", with: "[meetings, email, slack]")),
                       [.slack, .email, .meetings])
        XCTAssertEqual(try ticked(on.replacingOccurrences(of: "[slack]", with: "slack,email")), [.slack, .email])
        XCTAssertEqual(try ticked(on.replacingOccurrences(of: "[slack]", with: "[]")), [])
        XCTAssertEqual(try ticked("AI:\n  Local_Only:\n    Enabled: 1\n    Sources: [email]\n    Model: local-model\n"), [.email],
                       "one spelling, whatever its case")
    }

    func testTheSwitchOffKeepsTheTicksWithoutApplyingThem() throws {
        XCTAssertEqual(try ticked(on.replacingOccurrences(of: "true", with: "false")), [])
        XCTAssertEqual(try ticked("ai:\n  local_only:\n    sources: [slack]\n"), [])
    }

    /// What Go refuses to load ticks everything here.
    func testAFileThatCannotBeReadTicksEverySource() throws {
        let bodies = [
            "broken": "ai: [\nlocal_only",
            "not a mapping": "- ai\n- LOCAL_ONLY\n",
            "section is text": "ai:\n  local_only: true\n",
            "unknown source": on.replacingOccurrences(of: "slack", with: "jira"),
            "unknown source, off": "ai:\n  local_only:\n    sources: [jira]\n",
            "another spelling of a source": on.replacingOccurrences(of: "slack", with: "Slack"),
            "space in a list written as text": on.replacingOccurrences(of: "[slack]", with: "\"slack, email\""),
            "no model": "ai:\n  local_only:\n    enabled: true\n    sources: [slack]\n",
            "blank model": on.replacingOccurrences(of: "local-model", with: "\"  \""),
            "switch is a word": on.replacingOccurrences(of: "true", with: "maybe"),
            "YAML 1.1 switch, off": on.replacingOccurrences(of: "true", with: "no"),
            "battery is a word": on + "    on_battery: maybe\n",
            "same key twice": on + "    enabled: false\n",
            "key": on + "    Enabled: false\n",
            "section": on + "  Local_Only:\n    enabled: false\n",
            "ai section": on + "AI:\n  local_only:\n    enabled: false\n",
            "no exact case": "ai:\n  local_only:\n    Model: a\n    MODEL: b\n",
            "second ai, section in the first": on + "AI:\n  workers: 2\n",
            "second ai, section in the second": "AI:\n  provider: claude\n" + on,
            "dotted section": on + "ai.local_only:\n  enabled: false\n",
            "dotted root key": on + "AI.Local_Only.Enabled: false\n",
            "dotted ai key": on + "  Local_Only.enabled: false\n",
            "dotted root key alone": "ai.local_only.enabled: true\n",
            "dotted ai key alone": "ai:\n  local_only.enabled: true\n",
            "key beside a non-string key": on + "    1: x\n    Enabled: false\n",
            "section beside a non-string key": on + "  1: x\n  Local_Only:\n    enabled: false\n"
        ]
        for (name, body) in bodies {
            XCTAssertEqual(try ticked(body), LocalOnlySettings.Source.allCases, name)
        }
        XCTAssertEqual(LocalOnlySettings.current(configPath: dir.path).ticked, LocalOnlySettings.Source.allCases, "a folder")
        XCTAssertEqual(try ticked(on + "    1: x\n"), [.slack], "a stray key alone is ignored, as in Go")
    }

    /// A file broken elsewhere holds nothing up, as in Go.
    func testAFileBrokenElsewhereIsAsBefore() throws {
        for body in ["ai: [", "- ai\n", "ai: text\n"] {
            XCTAssertEqual(LocalOnlySettings.current(configPath: try file(body)), .off, body)
        }
    }

    private let offBrokenElsewhere =
        "ai:\n  workers: abc\n  local_only:\n    enabled: false\n    model: local-model\n    sources: [slack]\n"

    /// Turned off in Settings, which removes the marker: the app judges a later
    /// file as one that starts now would (Go: `TestLocalOnlySeenOn_*`).
    func testACleanOffForgetsThatItWasOn() throws {
        let on = LocalOnlyConfigFile.on("slack")
        try LocalOnlyConfigFile.with(on) { path in
            XCTAssertEqual(LocalOnlySettings.current().ticked, [.slack])
            try LocalOnlyConfigFile.write(on.replacingOccurrences(of: "true", with: "false"), to: path)
            try FileManager.default.removeItem(atPath: LocalOnlyMarker.path(for: path))
            XCTAssertEqual(LocalOnlySettings.current(), .off)
            try LocalOnlyConfigFile.write(offBrokenElsewhere, to: path)
            XCTAssertEqual(LocalOnlySettings.current(), .off)
        }
    }

    func testNoOtherFileForgetsThatItWasOn() throws {
        var files = LocalOnlyConfigFile.notAnAnswer
        files["off, broken elsewhere"] = .some(offBrokenElsewhere)
        for (state, body) in files {
            try LocalOnlyConfigFile.with(LocalOnlyConfigFile.on("slack")) { path in
                XCTAssertEqual(LocalOnlySettings.current().ticked, [.slack])
                try FileManager.default.removeItem(atPath: LocalOnlyMarker.path(for: path))
                try LocalOnlyConfigFile.write(body, to: path)
                XCTAssertEqual(LocalOnlySettings.current(), .everything, state)
                try LocalOnlyConfigFile.write("", to: path)
                XCTAssertEqual(LocalOnlySettings.current(), .everything, "\(state), then empty")
            }
        }
    }

    /// The app runs for days: once it has read the switch as on, only a file
    /// that says off opens the text again (Go: `readLocalOnly`).
    func testOnceOnOnlyAnExplicitOffTurnsItOff() throws {
        try LocalOnlyConfigFile.afterTheSwitchWasOn("slack") { state in
            XCTAssertEqual(LocalOnlySettings.current(), .everything, state)
        }
        let off = LocalOnlyConfigFile.on("slack").replacingOccurrences(of: "true", with: "false")
        try LocalOnlyConfigFile.with(LocalOnlyConfigFile.on("slack")) { path in
            XCTAssertEqual(LocalOnlySettings.current().ticked, [.slack])
            try LocalOnlyConfigFile.write(off, to: path)
            XCTAssertEqual(LocalOnlySettings.current(), .off)
            try LocalOnlyConfigFile.write(nil, to: path)
            XCTAssertEqual(LocalOnlySettings.current(), .everything, "it was on once in this process")
            try LocalOnlyConfigFile.write(LocalOnlyConfigFile.on(""), to: path)
            XCTAssertEqual(LocalOnlySettings.current(), .off, "on, and every box cleared by the file itself")
        }
    }

    /// "sources: []" is nothing ticked; no list at all is a damaged file.
    func testOnWithoutTheListIsDamaged() throws {
        try LocalOnlyConfigFile.with(LocalOnlyConfigFile.on("")) { path in
            XCTAssertEqual(LocalOnlySettings.current(), .off)
            try LocalOnlyConfigFile.write("ai:\n  local_only:\n    enabled: true\n    model: local-model\n", to: path)
            XCTAssertEqual(LocalOnlySettings.current(), .everything)
            try LocalOnlyConfigFile.write("", to: path)
            XCTAssertEqual(LocalOnlySettings.current(), .everything)
        }
    }

    /// Someone who never turned the switch on loses nothing over such a file.
    func testNeverOnGoesOnAsBefore() throws {
        for body in [nil, "", "ai:\n  local_only:\n", "ai: [broken\n"] as [String?] {
            try LocalOnlyConfigFile.with("ai:\n  provider: claude\n") { path in
                XCTAssertEqual(LocalOnlySettings.current(), .off)
                try LocalOnlyConfigFile.write(body, to: path)
                XCTAssertEqual(LocalOnlySettings.current(), .off, body ?? "missing")
            }
        }
    }

    /// What a test that names no setting gets, whatever this Mac's file says.
    func testUnderXCTestNothingIsTicked() {
        XCTAssertEqual(LocalOnlySettings.current(), .off)
    }

    func testRawOrigins() throws {
        func mention(_ source: String) -> LocalOnlySettings.Origin? {
            IdeaMention(row: Row(["id": 1, "idea_id": 1, "source": source] as [String: (any DatabaseValueConvertible)?])).rawOrigin
        }
        XCTAssertEqual(["slack", "gmail", "imap", "meeting", "chat", "new_source"].map(mention),
                       [.source(.slack), .source(.email), .source(.email), .source(.meetings), .anySource, .anySource])
        XCTAssertEqual(["jira", "linear", "owner"].map(mention), [nil, nil, nil])

        func item(_ trigger: String) -> LocalOnlySettings.Origin? {
            InboxItem(row: Row(["id": 1, "trigger_type": trigger] as [String: (any DatabaseValueConvertible)?])).rawOrigin
        }
        // Go's `inboxTriggerSource` is tested against the same table.
        struct Table: Decodable { let origins: [String: String] }
        let file = URL(fileURLWithPath: #filePath).deletingLastPathComponent()   // …/WatchtowerDesktop/Tests/Core
            .appendingPathComponent("../../../internal/tools/testdata/inbox_trigger_origins.json").standardizedFileURL
        let origins = try JSONDecoder().decode(Table.self, from: Data(contentsOf: file)).origins
        XCTAssertFalse(origins.isEmpty)
        let named: [String: LocalOnlySettings.Origin?] = [
            "slack": .source(.slack), "email": .source(.email), "none": nil, "any": .anySource
        ]
        for (trigger, origin) in origins {
            XCTAssertEqual(item(trigger), try XCTUnwrap(named[origin], origin), trigger)
        }
        XCTAssertEqual(item("new_trigger"), .anySource)
    }

    /// Go's `rawKeptNotice`, word for word.
    func testNotice() {
        XCTAssertEqual(LocalOnlySettings.notice([.slack]),
                       "Slack is kept on this Mac, so its raw content isn't available here. Summaries are.")
        XCTAssertEqual(LocalOnlySettings.notice([.slack, .email, .meetings]),
                       "Slack, Email and Meetings are kept on this Mac, so their raw content isn't available here. Summaries are.")
    }

    /// Go's `tools.KeptAfterRead`, word for word (`TestKeptAfterRead`).
    func testRefusalAfterReads() {
        let reads: [LocalOnlySettings.ScriptRead] = [
            .init(source: .meetings, by: "search_knowledge"), .init(source: .slack, by: "agent()"),
            .init(source: .email, by: "list_emails")
        ]
        XCTAssertEqual(LocalOnlySettings(ticked: [.email]).refusal(after: reads),
                       "Email is kept on this Mac, and this run may have read it with list_emails, so it can no longer use a "
                           + "cloud model. Use llm(), which runs on this Mac, or untick Email in Settings → AI → On This Mac Only.")
        XCTAssertEqual(LocalOnlySettings(ticked: [.slack, .meetings]).refusal(after: reads),
                       "Slack and Meetings are kept on this Mac, and this run may have read them with search_knowledge and "
                           + "agent(), so it can no longer use a cloud model. Use llm(), which runs on this Mac, or untick "
                           + "Slack and Meetings in Settings → AI → On This Mac Only.")
        XCTAssertNil(LocalOnlySettings(ticked: [.slack]).refusal(after: [.init(source: .email, by: "list_emails")]))
        XCTAssertNil(LocalOnlySettings.off.refusal(after: reads))
        XCTAssertNil(LocalOnlySettings.everything.refusal(after: []))
    }
}
