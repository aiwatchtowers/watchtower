import XCTest
import WatchtowerCore

/// The Desktop reads the assistant connector list from `watchtower chat
/// connectors --json` (#737, harness modules Task 10): Go's golden
/// `cmd/testdata/chat_connectors.golden.json` (the connector-file fixture as the
/// CLI prints it) decodes here.
@MainActor
final class AssistantConnectorsListTests: XCTestCase {
    private var dir: URL!

    override func setUpWithError() throws {
        dir = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
    }

    override func tearDownWithError() throws {
        try? FileManager.default.removeItem(at: dir)
    }

    private static var goldenURL: URL {
        URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // Core
            .deletingLastPathComponent() // Tests
            .deletingLastPathComponent() // WatchtowerDesktop
            .deletingLastPathComponent() // repo root
            .appendingPathComponent("cmd/testdata/chat_connectors.golden.json")
    }

    private static var copy: AssistantConnectorsCopy {
        get throws { try XCTUnwrap(AssistantConnectorsCopy.current()) }
    }

    func testListDecodesGoGolden() throws {
        let list = try XCTUnwrap(AssistantConnectorsList.decode(Data(contentsOf: Self.goldenURL)))
        XCTAssertEqual(list.updatedAt, ISO8601DateFormatter().date(from: "2026-10-17T09:30:00Z"))
        XCTAssertTrue(list.available)
        XCTAssertEqual(list.unavailableReason, "")
        XCTAssertEqual(list.servers.map(\.name), ["Claude Docs", "Connector A", "Connector B", "Connector C", "Connector D"])
        XCTAssertEqual(list.servers.map(\.status), [.connected, .needsAuth, .disabled, .pending, .failed])
        XCTAssertEqual(list.servers[0].tools, [
            .init(name: "read", readOnly: true),
            .init(name: "update"),
            .init(name: "delete", destructive: true)
        ])
        XCTAssertEqual(list.servers[1].tools, [])
        XCTAssertEqual(list.servers[2].tools, [
            .init(name: "search", readOnly: true),
            .init(name: "send")
        ], "an explicit false reads as no hint")
    }

    func testNotListedIsEmpty() async throws {
        let none = Data((#"{"agent":"a","listed":false,"updated_at":"0001-01-01T00:00:00Z","available":false,"#
            + #""unavailable_reason":"","servers":[]}"#).utf8)
        XCTAssertNil(try AssistantConnectorsList.decode(none))
        let model = try AssistantConnectorsModelTests.makeModel(list: .success(none),
                                                                configPath: dir.appendingPathComponent("config.yaml").path)
        await model.reload()
        XCTAssertNil(model.file)
        XCTAssertEqual(model.servers, [])
        XCTAssertNil(model.readError, "no list yet is not an error")
        XCTAssertEqual(model.switches, try AssistantConnectorSwitches(serverPrefix: Self.copy.serverPrefix),
                       "everything is on by default (ask #236)")
    }

    /// An older CLI on PATH prints no `listed`: a non-zero updated_at is a
    /// written list, Go's zero time is none yet.
    func testListedAbsentReadsTheStamp() throws {
        let older = Data((#"{"agent":"a","updated_at":"0001-01-01T00:00:00Z","available":false,"#
            + #""unavailable_reason":"","servers":[]}"#).utf8)
        XCTAssertNil(try AssistantConnectorsList.decode(older))
        let written = Data((#"{"agent":"a","updated_at":"2026-10-17T09:30:00Z","available":true,"#
            + #""servers":[{"name":"Acme","status":"connected"}]}"#).utf8)
        XCTAssertEqual(try AssistantConnectorsList.decode(written)?.servers.map(\.name), ["Acme"])
    }

    /// Without `listed` the stamp is required: `{}` is not "no list" but an
    /// answer in the wrong shape, so the last good list stays and the error
    /// shows.
    func testListedAndStampAbsentIsAnError() async throws {
        XCTAssertThrowsError(try AssistantConnectorsList.decode(Data("{}".utf8)))
        let runner = AssistantConnectorsModelTests.ConfigSetRunner(
            configPath: dir.appendingPathComponent("config.yaml").path,
            list: .success(Data(AssistantConnectorsModelTests.listedA.utf8)))
        let model = try AssistantConnectorsModelTests.makeModel(
            configPath: dir.appendingPathComponent("config.yaml").path, runner: runner)
        await model.reload()
        XCTAssertEqual(model.servers.map(\.name), ["Connector A"])
        runner.list = .success(Data("{}".utf8))
        await model.reload()
        XCTAssertEqual(model.servers.map(\.name), ["Connector A"], "the last good list stays")
        XCTAssertTrue(try XCTUnwrap(model.readError).hasPrefix(Self.copy.listError + ": "))
    }

    /// An answer that can't be decoded is a third state, never "no list".
    func testUndecodableListThrowsAndTheModelReportsIt() async throws {
        let bad = Data("{\"servers\": [".utf8)
        XCTAssertThrowsError(try AssistantConnectorsList.decode(bad))
        let model = try AssistantConnectorsModelTests.makeModel(list: .success(bad),
                                                                configPath: dir.appendingPathComponent("config.yaml").path)
        await model.reload()
        XCTAssertTrue(try XCTUnwrap(model.readError).hasPrefix(Self.copy.listError + ": "))
        XCTAssertNil(model.file)
    }

    /// Unknown keys are ignored, an unknown status reads as failed (as Go
    /// writes it), a null list is empty and an unavailable reason comes through.
    func testUnknownStatusNullListsAndUnavailable() throws {
        let list = try XCTUnwrap(AssistantConnectorsList.decode(Data("""
        {"listed":true,"updated_at":"2026-10-17T09:30:00Z","available":false,"unavailable_reason":"signed in with an API key",
         "future":1,"servers":[{"name":"X","status":"weird","tools":null,"extra":true}]}
        """.utf8)))
        XCTAssertFalse(list.available)
        XCTAssertEqual(list.unavailableReason, "signed in with an API key")
        XCTAssertEqual(list.servers, [.init(name: "X", status: .failed, tools: [])])

        XCTAssertEqual(try AssistantConnectorsList.decode(Data(
            #"{"listed":true,"updated_at":"2026-10-17T09:30:00Z","available":true,"servers":null}"#.utf8))?.servers, [])
    }

    func testSwitchesReadListCSVAndDefaults() throws {
        let copy = try Self.copy
        let path = dir.appendingPathComponent("config.yaml").path
        func read() throws -> AssistantConnectorSwitches { try AssistantConnectorSwitches.read(configPath: path, copy: copy) }
        let p = copy.serverPrefix
        try "ai:\n  provider: claude\n".write(toFile: path, atomically: true, encoding: .utf8)
        XCTAssertEqual(try read(), AssistantConnectorSwitches(serverPrefix: p))

        try "ai:\n  claude_ai:\n    connectors: false\n    disabled_connectors:\n      - Connector B\n      - Connector A\n"
            .write(toFile: path, atomically: true, encoding: .utf8)
        XCTAssertEqual(try read(),
                       AssistantConnectorSwitches(connectors: false, disabled: ["Connector B", "Connector A"], serverPrefix: p))

        try "ai:\n  claude_ai:\n    disabled_connectors: \" Connector A, ,Connector B,Connector A\"\n"
            .write(toFile: path, atomically: true, encoding: .utf8)
        XCTAssertEqual(try read(),
                       AssistantConnectorSwitches(connectors: true, disabled: ["Connector A", "Connector B"], serverPrefix: p))

        try "ai:\n  claude_ai:\n    connectors: maybe\n".write(toFile: path, atomically: true, encoding: .utf8)
        XCTAssertThrowsError(try read())
    }

    /// Absent keys are the defaults, values are read as viper's weak
    /// decoding reads them, and one Go can't load is an error naming the
    /// key, never "everything on".
    func testSwitchesOfTheWrongTypeAreAnError() throws {
        let copy = try Self.copy
        let path = dir.appendingPathComponent("config.yaml").path
        func read() throws -> AssistantConnectorSwitches { try AssistantConnectorSwitches.read(configPath: path, copy: copy) }
        let p = copy.serverPrefix
        for yaml in ["ai: claude\n", "ai:\n  claude_ai: false\n", "ai:\n  claude_ai:\n    connectors: \"yes\"\n",
                     "ai:\n  claude_ai:\n    disabled_connectors: {a: 1}\n",
                     "ai:\n  claude_ai:\n    disabled_connectors:\n      - {a: 1}\n", "- a\n", "ai: [\n"] {
            try yaml.write(toFile: path, atomically: true, encoding: .utf8)
            XCTAssertThrowsError(try read(), yaml) { error in
                XCTAssertFalse((error as? AssistantConnectorsReadError)?.message.isEmpty ?? true, yaml)
            }
        }
        for yaml in ["", "# nothing\n", "ai:\n", "ai:\n  claude_ai:\n"] {
            try yaml.write(toFile: path, atomically: true, encoding: .utf8)
            XCTAssertEqual(try read(), AssistantConnectorSwitches(serverPrefix: p), yaml)
        }
        // What viper's weak decoding loads, Swift reads the same way.
        let weak: [String: AssistantConnectorSwitches] = [
            "ai:\n  claude_ai:\n    connectors: \"false\"\n": .init(connectors: false, serverPrefix: p),
            "ai:\n  claude_ai:\n    connectors: 0\n": .init(connectors: false, serverPrefix: p),
            "ai:\n  claude_ai:\n    connectors: \"\"\n": .init(connectors: false, serverPrefix: p),
            "ai:\n  claude_ai:\n    connectors: \"T\"\n": .init(connectors: true, serverPrefix: p),
            "ai:\n  claude_ai:\n    disabled_connectors: 42\n": .init(disabled: ["42"], serverPrefix: p)
        ]
        for (yaml, want) in weak {
            try yaml.write(toFile: path, atomically: true, encoding: .utf8)
            XCTAssertEqual(try read(), want, yaml)
        }
    }

    /// Go's `TestServerToken_Mapping` cases (with the prefix Go adds) and
    /// `DisabledConnectorTokens`: every spelling Go switches off reads off here.
    func testServerTokenMatchesGo() throws {
        let p = try Self.copy.serverPrefix
        let cases = [
            "Claude Docs": "claude_ai_Claude_Docs",
            "claude.ai Google Calendar": "claude_ai_Google_Calendar",
            "Atlassian-Rovo": "claude_ai_Atlassian-Rovo",
            "Café/Notes v2.1": "claude_ai_Caf_Notes_v2_1",
            "Notes 📝": "claude_ai_Notes",
            " Connector A ": "claude_ai_Connector_A",
            "Example Tool (2)": "claude_ai_Example_Tool_2"
        ]
        for (name, token) in cases {
            XCTAssertEqual(AssistantConnectorSwitches.serverToken(name, prefix: p), token, name)
        }
        let switches = AssistantConnectorSwitches(disabled: ["claude.ai Gmail", "Connector_A"], serverPrefix: p)
        XCTAssertTrue(switches.isDisabled("Gmail"))
        XCTAssertTrue(switches.isDisabled("Connector A"))
        XCTAssertFalse(switches.isDisabled("Connector B"))
        XCTAssertEqual(switches.disabling("Gmail", false), ["Connector_A"], "on drops every spelling")
        XCTAssertEqual(switches.disabling("Connector A", true), ["Connector_A", "claude.ai Gmail"],
                       "already off: no second spelling")
        XCTAssertEqual(switches.disabling("Zeta", true), ["Connector_A", "Zeta", "claude.ai Gmail"])
    }

    func testStatusAndToolsText() {
        XCTAssertEqual(AssistantConnectorsModel.statusText(.connected, switchedOn: true), "Connected")
        XCTAssertEqual(AssistantConnectorsModel.statusText(.connected, switchedOn: false), "Off")
        XCTAssertEqual(AssistantConnectorsModel.statusText(.disabled, switchedOn: true), "On from the next chat turn")
        XCTAssertEqual(AssistantConnectorsModel.statusText(.needsAuth, switchedOn: true), "Not connected")
        XCTAssertEqual(AssistantConnectorsModel.toolsText([
            .init(name: "search", readOnly: true),
            .init(name: "send"),
            .init(name: "delete", destructive: true)
        ]), "search (read-only) · send · delete (destructive)")
        XCTAssertEqual(AssistantConnectorsModel.toolsText([]), "")
    }

    /// The section's text comes from the registry row of the harness with
    /// assistant connectors, byte for byte what the section said before.
    func testCopyIsTodaysText() throws {
        let copy = try Self.copy
        XCTAssertEqual(copy.title, "claude.ai tools")
        XCTAssertEqual(copy.footer, "The main chat on the Claude provider can use your claude.ai account's connectors. A write "
            + "through one waits for your approval, except a private Claude Docs doc the chat made itself. "
            + "Switches apply to new chat turns — a turn already running keeps the tools it started with.")
        XCTAssertEqual(copy.empty, "No connectors listed yet. They appear once a main chat on the Claude provider has started.")
        XCTAssertEqual(copy.off, "claude.ai tools are off in the chat.")
        XCTAssertEqual(copy.connectLabel, "Connect on claude.ai")
        XCTAssertEqual(copy.connectURL, URL(string: "https://claude.ai/customize/connectors"))
        XCTAssertEqual(copy.listError, "Couldn't read the claude.ai connector list")
        XCTAssertEqual(copy.switchesError, "Couldn't read the claude.ai switches")
        XCTAssertEqual(copy.configKey, "ai.claude_ai")
        XCTAssertEqual(copy.serverPrefix, "claude.ai ")
    }

    /// Every key of the row's copy is required, and a config key that is
    /// empty or has an empty part is refused: the row then has no connectors
    /// copy (no section), never a read or a write at the YAML root.
    func testCopyDecodesStrictly() throws {
        let full: [String: Any] = [
            "title": "t", "footer": "f", "empty": "e", "off": "o", "connect_label": "c",
            "connect_url": "https://example.com", "list_error": "l", "switches_error": "s",
            "config_key": "ai.x", "server_prefix": "x "
        ]
        func decode(_ body: [String: Any]) -> AssistantConnectorsCopy? {
            try? JSONDecoder().decode(AssistantConnectorsCopy.self, from: JSONSerialization.data(withJSONObject: body))
        }
        XCTAssertEqual(decode(full)?.configKey, "ai.x")
        for key in full.keys {
            var body = full
            body[key] = nil
            XCTAssertNil(decode(body), "without \(key)")
        }
        for bad in ["", "ai..x", ".ai", "ai."] {
            var body = full
            body["config_key"] = bad
            XCTAssertNil(decode(body), "config_key \(bad)")
        }
        func row(_ connectors: [String: Any]) throws -> AgentRow {
            let json: [String: Any] = ["id": "x", "caps": ["assistant_connectors": true], "connectors": connectors]
            return try JSONDecoder().decode(AgentRow.self, from: JSONSerialization.data(withJSONObject: json))
        }
        XCTAssertNotNil(try row(full).connectors)
        XCTAssertNil(try row(["title": "t"]).connectors, "a partial copy is no copy")
    }

    /// No harness with assistant connectors: no copy, so no section.
    func testNoConnectorsHarnessHasNoCopy() throws {
        let rows = AgentRegistry.shared.rows.filter { !$0.caps.assistantConnectors }
        XCTAssertNil(AssistantConnectorsCopy.current(AgentRegistry(.init(rows: rows, defaultAgent: ""))))
    }
}
