import XCTest
@testable import WatchtowerCore
import WatchtowerTestSupport
import Yams

/// The agent check's `agents.<id>.path` config edit ("Choose the executable…").
final class OnboardingAgentPathConfigTests: XCTestCase {

    // MARK: - agents.<id>.path

    /// The new key is written and wins; the legacy `claude_path` stays (P3).
    /// Only that node changes: the other keys keep their order and form.
    func testSettingWritesTheNewKeyAndKeepsTheLegacyOneAndOtherKeys() throws {
        let existing = "digest:\n  language: English\nclaude_path: '/old'\nsync:\n  poll_interval: 15m"
        XCTAssertEqual(
            try OnboardingAgentPathConfig.settingPath("/new", for: .claude, in: existing),
            "digest:\n  language: English\nclaude_path: '/old'\nsync:\n  poll_interval: 15m\nagents:\n  claude:\n    path: /new\n"
        )
    }

    /// No native round-trip (#2850): a scalar that YAML would read as a bool,
    /// a quoted string and a number-looking string keep their form, so
    /// `active_workspace: on` never becomes `true`.
    func testSettingKeepsScalarForms() throws {
        let existing = "active_workspace: on\nname: \"quoted\"\ncode: '0123'\nport: 0123\n"
        XCTAssertEqual(
            try OnboardingAgentPathConfig.settingPath("/new", for: .claude, in: existing),
            existing + "agents:\n  claude:\n    path: /new\n"
        )
    }

    /// An untouched scalar with an explicit tag reads back as the same type:
    /// `!!str 0123` stays a string, `!!int "12"` stays a number.
    func testSettingKeepsExplicitlyTaggedScalarTypes() throws {
        let existing = "codex_path: !!str 0123\nflag: !!str on\nport: !!int \"12\"\n"
        let out = try OnboardingAgentPathConfig.settingPath("/new", for: .claude, in: existing)
        let read = try XCTUnwrap(try Yams.load(yaml: out) as? [String: Any])
        XCTAssertEqual(read["codex_path"] as? String, "0123", out)
        XCTAssertEqual(read["flag"] as? String, "on", out)
        XCTAssertEqual(read["port"] as? Int, 12, out)
    }

    /// `workbench.default_agent` holding `!!binary` is written as the text
    /// Go reads from it, never as its bare base64: UTF-8 text stays that
    /// text; bytes that are not UTF-8, or start with a BOM, become
    /// "binary <base64>" (an unknown id in Go and Swift alike). Any other
    /// key's `!!binary` is never decoded: it is written as Yams writes it,
    /// its base64 text (#2850).
    func testSettingWritesABinaryScalarAsTheTextGoReads() throws {
        for (encoded, want) in [("Y29kZXg=", "codex"), ("77u/Y29kZXg=", "binary 77u/Y29kZXg="), ("/w==", "binary /w==")] {
            let existing = "workbench:\n  default_agent: !!binary \(encoded)\nnum: !!binary MTI=\n"
            let out = try OnboardingAgentPathConfig.settingPath("/new", for: .claude, in: existing)
            let read = try XCTUnwrap(try Yams.load(yaml: out) as? [String: Any])
            XCTAssertEqual((read["workbench"] as? [String: Any])?["default_agent"] as? String, want, out)
            XCTAssertEqual(read["num"] as? String, "MTI=", out)
        }
    }

    /// A `!!binary` value off the agent keys is never decoded: Yams decodes
    /// base64 Go refuses, so a malformed `ai.background_runs` must not turn
    /// into `allowed` through a path save. On an agent key, base64 Go
    /// refuses is unreadable: nothing is written (#2850).
    func testSettingNeverDecodesMalformedBinaryBase64() throws {
        let out = try OnboardingAgentPathConfig.settingPath("/new", for: .claude, in: "ai:\n  background_runs: !!binary YWxsb3dl!ZA==\n")
        let read = try XCTUnwrap(try Yams.load(yaml: out) as? [String: Any], out)
        XCTAssertNotEqual((read["ai"] as? [String: Any])?["background_runs"] as? String, "allowed", out)
        for content in [
            "codex_path: !!binary L29wdC94!\n",
            "workbench:\n  default_agent: !!binary Y29k!ZXg=\n"
        ] {
            XCTAssertThrowsError(try OnboardingAgentPathConfig.settingPath("/c", for: .claude, in: content), content) { error in
                XCTAssertTrue(error.localizedDescription.contains("not valid base64"), "\(error)")
            }
        }
        let wrapped = try OnboardingAgentPathConfig.settingPath("/c", for: .claude, in: "codex_path: !!binary |\n  L29w\n  dC94\n")
        let yaml = try XCTUnwrap(try Yams.load(yaml: wrapped) as? [String: Any], wrapped)
        XCTAssertEqual(yaml["codex_path"] as? String, "/opt/x", wrapped)
    }

    /// An agent path key (any agent's new or legacy key) holding `!!binary`
    /// bytes that are no text (not UTF-8, or a leading BOM) refuses the
    /// write: its "binary <base64>" placeholder is never written as a path.
    /// The key being set replaces such a value (#2850).
    func testSettingRefusesToRewriteABinaryPathThatIsNoText() throws {
        for (content, agent) in [
            ("codex_path: !!binary /w==\n", OnboardingAgentChoice.Agent.codex),
            ("agents:\n  codex:\n    path: !!binary 77u/L29wdC94\n", .claude),
            ("claude_path: !!binary /w==\n", .codex)
        ] {
            XCTAssertThrowsError(try OnboardingAgentPathConfig.settingPath("/c", for: agent, in: content), content) { error in
                XCTAssertTrue(error.localizedDescription.contains("not UTF-8 text"), "\(error)")
            }
        }
        let out = try OnboardingAgentPathConfig.settingPath("/c", for: .claude, in: "agents:\n  claude:\n    path: !!binary /w==\n")
        let yaml = try XCTUnwrap(try Yams.load(yaml: out) as? [String: Any], out)
        XCTAssertEqual(try AgentPathConfig.path(id: "claude", pathKey: "", legacyKey: "", in: yaml), "/c", out)
    }

    /// A `!!float` on an integer's text reads back as a float (`12.0`), in
    /// either style.
    func testSettingKeepsAFloatTaggedInteger() throws {
        let existing = "ratio: !!float 12\nquoted: !!float \"3\"\nplain: !!float 2.5\n"
        let out = try OnboardingAgentPathConfig.settingPath("/new", for: .claude, in: existing)
        let read = try XCTUnwrap(try Yams.load(yaml: out) as? [String: Any])
        XCTAssertEqual(read["ratio"] as? Double, 12.0, out)
        XCTAssertNil(read["ratio"] as? Int, out)
        XCTAssertTrue(out.contains("ratio: 12.0"), out)
        XCTAssertEqual(read["quoted"] as? Double, 3.0, out)
        XCTAssertEqual(read["plain"] as? Double, 2.5, out)
    }

    /// A `!!float` on an integer spelling reads by Go yaml.v3's int rules
    /// (underscores dropped, base prefixes, a leading `0` octal, signs);
    /// what Go would not read as an int keeps its float text.
    func testSettingReadsAFloatTaggedIntegerByGoRules() throws {
        let cases: [(String, Double)] = [
            ("012", 10), ("0o14", 12), ("1_000", 1000), ("0x10", 16), ("12", 12),
            ("-012", -10), ("+0x10", 16), ("-0b101", -5), ("2.5", 2.5), ("1e3", 1000)
        ]
        for (text, want) in cases {
            let out = try OnboardingAgentPathConfig.settingPath("/new", for: .claude, in: "ratio: !!float \(text)\n")
            let read = try XCTUnwrap(try Yams.load(yaml: out) as? [String: Any], out)
            XCTAssertEqual(read["ratio"] as? Double, want, "\(text): \(out)")
            XCTAssertNil(read["ratio"] as? Int, "\(text): \(out)")
        }
    }

    /// A value guard, not an anchor one: an anchored `!!binary` or `!!float`
    /// scalar that is rewritten, and each alias of it, read back the same
    /// value (Yams writes an alias as a copy of its value).
    func testSettingKeepsTheValueAnAliasOfARewrittenScalarReads() throws {
        let existing = "codex_path: &p !!binary Y29kZXg=\nother: *p\nratio: &r !!float 12\nratio2: *r\n"
        let out = try OnboardingAgentPathConfig.settingPath("/new", for: .claude, in: existing)
        let read = try XCTUnwrap(try Yams.load(yaml: out) as? [String: Any], out)
        XCTAssertEqual(read["codex_path"] as? String, "codex", out)
        XCTAssertEqual(read["other"] as? String, "codex", out)
        XCTAssertEqual(read["ratio"] as? Double, 12, out)
        XCTAssertEqual(read["ratio2"] as? Double, 12, out)
    }

    /// A path YAML would read as another type is written quoted.
    func testSettingQuotesAPathThatReadsAsAnotherType() throws {
        XCTAssertEqual(try OnboardingAgentPathConfig.settingPath("on", for: .claude, in: nil), "agents:\n  claude:\n    path: 'on'\n")
    }

    /// `agents:` or `agents.claude:` with no value is an absent mapping.
    func testSettingIntoANullAgentsMapping() throws {
        XCTAssertEqual(try OnboardingAgentPathConfig.settingPath("/c", for: .claude, in: "agents:\n"), "agents:\n  claude:\n    path: /c\n")
        XCTAssertEqual(
            try OnboardingAgentPathConfig.settingPath("/c", for: .claude, in: "agents:\n  claude:\n"),
            "agents:\n  claude:\n    path: /c\n"
        )
    }

    func testSettingReplacesAnExistingNewKey() throws {
        let existing = "agents:\n  Claude:\n    path: /old\n    extra: kept\n"
        XCTAssertEqual(
            try OnboardingAgentPathConfig.settingPath("/new", for: .claude, in: existing),
            "agents:\n  Claude:\n    path: /new\n    extra: kept\n",
            "a key in another case is the same key, as viper reads it"
        )
    }

    func testSettingIntoNoOrAnEmptyFileWritesTheKeyAlone() throws {
        XCTAssertEqual(try OnboardingAgentPathConfig.settingPath("/c", for: .claude, in: nil), "agents:\n  claude:\n    path: /c\n")
        XCTAssertEqual(try OnboardingAgentPathConfig.settingPath("/c", for: .claude, in: ""), "agents:\n  claude:\n    path: /c\n")
    }

    /// A quote or a YAML-looking path stays one string.
    func testSettingQuotesWhatYAMLWouldRead() throws {
        let text = try OnboardingAgentPathConfig.settingPath("/it's: {x}", for: .claude, in: nil)
        let yaml = try XCTUnwrap(try Yams.load(yaml: text) as? [String: Any])
        XCTAssertEqual(try AgentPathConfig.path(id: "claude", pathKey: "agents.claude.path", legacyKey: "", in: yaml), "/it's: {x}")
    }

    func testSettingRefusesANonMappingAgentsKey() {
        XCTAssertThrowsError(try OnboardingAgentPathConfig.settingPath("/c", for: .claude, in: "agents: [a]\n"))
        XCTAssertThrowsError(try OnboardingAgentPathConfig.settingPath("/c", for: .claude, in: "- a\n"))
    }

    /// A merge key, alias or anchor on the way to the key (the root mapping,
    /// `agents`, `agents.<id>`) is refused with a clear error, never written
    /// as a literal map that shadows the inherited one (Go's
    /// `ErrAgentPathsShared`, #2850).
    func testSettingRefusesAMergeKeyAliasOrAnchorOnThePath() {
        for content in [
            "base: &base\n  agents:\n    claude:\n      path: /opt/inherited\n<<: *base\n",
            "base: &base\n  claude:\n    path: /opt/inherited\nagents:\n  <<: *base\n",
            "base: &base\n  claude:\n    path: /opt/inherited\nagents: *base\n",
            "agents: &base\n  claude:\n    path: /opt/inherited\nother: *base\n",
            "agents:\n  codex: &c\n    path: /opt/x\nother: *c\n"
        ] {
            XCTAssertThrowsError(try OnboardingAgentPathConfig.settingPath("/c", for: .codex, in: content), content) { error in
                XCTAssertTrue(error.localizedDescription.contains("merge key, alias or anchor"), "\(error)")
            }
        }
        XCTAssertNoThrow(try OnboardingAgentPathConfig.settingPath("/c", for: .codex, in: "base: &b {x: 1}\nother: *b\nagents: {}\n"),
                         "an anchor off the path is no reason to refuse")
    }

    /// A merge key is the resolved `!!merge` tag (a plain `<<`), not the
    /// spelling: a quoted "<<" key is a plain string and is no reason to
    /// refuse, as Go's migration reads it (#2850).
    func testSettingKeepsAQuotedMergeSpellingKey() throws {
        for content in ["\"<<\": {x: 1}\n", "agents:\n  '<<': {x: 1}\n", "agents:\n  codex:\n    \"<<\": 1\n"] {
            let out = try OnboardingAgentPathConfig.settingPath("/c", for: .codex, in: content)
            let yaml = try XCTUnwrap(try Yams.load(yaml: out) as? [String: Any], out)
            XCTAssertEqual(try AgentPathConfig.path(id: "codex", pathKey: "", legacyKey: "", in: yaml), "/c", out)
        }
    }

    private func tempDir() throws -> URL {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("onboarding-\(UUID().uuidString)")
        addTeardownBlock { try? FileManager.default.removeItem(at: dir) }
        return dir
    }

    func testSaveCreatesAMissingConfigOwnerOnly() throws {
        let configPath = try tempDir().appendingPathComponent("nested/config.yaml").path

        try OnboardingAgentPathConfig.save("/opt/claude", for: .claude, configPath: configPath)

        XCTAssertEqual(try String(contentsOfFile: configPath, encoding: .utf8), "agents:\n  claude:\n    path: /opt/claude\n")
        let mode = try FileManager.default.attributesOfItem(atPath: configPath)[.posixPermissions] as? Int
        XCTAssertEqual(mode, 0o600)
    }

    func testSaveRewritesAnExistingConfig() throws {
        let dir = try tempDir()
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        let configPath = dir.appendingPathComponent("config.yaml").path
        try "active_workspace: acme\nclaude_path: '/old'\n".write(toFile: configPath, atomically: true, encoding: .utf8)

        try FileManager.default.setAttributes([.posixPermissions: 0o644], ofItemAtPath: configPath)

        try OnboardingAgentPathConfig.save("/new", for: .claude, configPath: configPath)

        XCTAssertEqual(
            try String(contentsOfFile: configPath, encoding: .utf8),
            "active_workspace: acme\nclaude_path: '/old'\nagents:\n  claude:\n    path: /new\n"
        )
        let mode = try FileManager.default.attributesOfItem(atPath: configPath)[.posixPermissions] as? Int
        XCTAssertEqual(mode, 0o600, "a rewrite locks a loose config down")
        XCTAssertEqual(
            try FileManager.default.contentsOfDirectory(atPath: dir.path).sorted(),
            ["config.yaml", "config.yaml.lock"],
            "no staged file left (the write lock's file stays, as Go's does)"
        )
    }

    /// A line break in the path would end the quoted scalar's line: refused,
    /// the config untouched.
    func testSaveRefusesAPathWithALineBreak() throws {
        let dir = try tempDir()
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        let configPath = dir.appendingPathComponent("config.yaml").path
        try "active_workspace: acme\n".write(toFile: configPath, atomically: true, encoding: .utf8)

        XCTAssertThrowsError(try OnboardingAgentPathConfig.save("/x\nslack_token: stolen", for: .claude, configPath: configPath))
        XCTAssertEqual(try String(contentsOfFile: configPath, encoding: .utf8), "active_workspace: acme\n")
    }

    /// The old writer fell back to overwriting a config it could not read as
    /// UTF-8 with the single line, wiping the owner's settings.
    func testSaveLeavesAnUnreadableConfigAlone() throws {
        let dir = try tempDir()
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        let configPath = dir.appendingPathComponent("config.yaml").path
        let garbage = Data([0x61, 0x3A, 0x20, 0xFF, 0xFE, 0x0A])
        try garbage.write(to: URL(fileURLWithPath: configPath))

        XCTAssertThrowsError(try OnboardingAgentPathConfig.save("/c", for: .claude, configPath: configPath))
        XCTAssertEqual(try Data(contentsOf: URL(fileURLWithPath: configPath)), garbage)
    }

    /// A failed write surfaces instead of passing silently — and an unreadable
    /// config is never overwritten with the single line.
    func testSaveThrowsWhenTheConfigCannotBeWritten() throws {
        let dir = try tempDir()
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        // A directory where the file should be: neither readable as text nor writable.
        let configPath = dir.appendingPathComponent("config.yaml").path
        try FileManager.default.createDirectory(atPath: configPath, withIntermediateDirectories: true)

        XCTAssertThrowsError(try OnboardingAgentPathConfig.save("/c", for: .claude, configPath: configPath))
        var isDirectory: ObjCBool = false
        XCTAssertTrue(FileManager.default.fileExists(atPath: configPath, isDirectory: &isDirectory) && isDirectory.boolValue)
    }

    func testSavesCodexPath() throws {
        let configPath = try tempDir().appendingPathComponent("nested/config.yaml").path

        try OnboardingAgentPathConfig.save("/opt/codex", for: .codex, configPath: configPath)

        XCTAssertEqual(try String(contentsOfFile: configPath, encoding: .utf8), "agents:\n  codex:\n    path: /opt/codex\n")
    }

    // MARK: - Under the config write lock

    func testSaveReadsAndWritesUnderLock() throws {
        let dir = try tempDir()
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        let configPath = dir.appendingPathComponent("config.yaml").path
        try "active_workspace: acme\n".write(toFile: configPath, atomically: true, encoding: .utf8)
        let recorder = RecordingConfigFileAccess()

        try OnboardingAgentPathConfig.save("/opt/claude", for: .claude, configPath: configPath, access: recorder.access)

        XCTAssertEqual(recorder.events, ["lock", "read(locked)", "write(locked)", "unlock"])
        XCTAssertEqual(
            try String(contentsOfFile: configPath, encoding: .utf8),
            "active_workspace: acme\nagents:\n  claude:\n    path: /opt/claude\n"
        )
    }

    /// Review #1484: `ai.background_runs: allowed`, written by
    /// `watchtower ai background allow` after onboarding loaded the config and
    /// before it saved the agent path, survives that save.
    func testSaveKeepsBackgroundRunsKey() throws {
        let dir = try tempDir()
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        let configPath = dir.appendingPathComponent("config.yaml").path
        try "active_workspace: acme\n".write(toFile: configPath, atomically: true, encoding: .utf8)
        let live = ConfigFileAccess.live
        // The other writer lands its key just before onboarding's save takes the lock.
        let racing = ConfigFileAccess(
            withLock: { path, body in
                try live.withLock(path) { token in
                    try live.writeConfigFile("active_workspace: acme\nai:\n  background_runs: allowed\n", path, token)
                }
                try live.withLock(path, body)
            },
            read: live.read,
            writeConfigFile: live.writeConfigFile
        )

        try OnboardingAgentPathConfig.save("/opt/claude", for: .claude, configPath: configPath, access: racing)

        XCTAssertEqual(
            try String(contentsOfFile: configPath, encoding: .utf8),
            "active_workspace: acme\nai:\n  background_runs: allowed\nagents:\n  claude:\n    path: /opt/claude\n"
        )
    }

    func testKeepsOtherKeysIncludingTheOtherAgentsPath() throws {
        let existing = "agents:\n  claude:\n    path: /c\ncodex_path: '/old'\nsync:\n  poll_interval: 15m"
        XCTAssertEqual(
            try OnboardingAgentPathConfig.settingPath("/new", for: .codex, in: existing),
            "agents:\n  claude:\n    path: /c\n  codex:\n    path: /new\ncodex_path: '/old'\nsync:\n  poll_interval: 15m\n"
        )
    }

    func testSaveRefusesAnEmptyPath() throws {
        let configPath = try tempDir().appendingPathComponent("config.yaml").path
        XCTAssertThrowsError(try OnboardingAgentPathConfig.save("", for: .claude, configPath: configPath))
        XCTAssertFalse(FileManager.default.fileExists(atPath: configPath))
    }
}
