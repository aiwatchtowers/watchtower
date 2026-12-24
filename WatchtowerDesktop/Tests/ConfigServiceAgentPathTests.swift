import Foundation
import Testing
import Yams
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// Settings' executable paths live under `agents.<id>.path` (harness spec,
/// Config): the new key wins, the legacy `claude_path`/`codex_path` is read
/// only when it is absent and is never written or removed (P3).
@MainActor
@Suite("ConfigService agent paths")
struct ConfigServiceAgentPathTests {
    init() { ProviderCatalogFixture.seedShared() }

    private func makeTempConfig(_ yaml: String) -> String {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("watchtower-agent-path-tests-\(UUID().uuidString)")
        try? FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        TestTempDirectories.register(dir.path)
        let path = dir.appendingPathComponent("config.yaml").path
        try? yaml.write(toFile: path, atomically: true, encoding: .utf8)
        return path
    }

    private func onDisk(_ path: String) throws -> [String: Any] {
        try #require(try Yams.load(yaml: String(contentsOfFile: path, encoding: .utf8)) as? [String: Any])
    }

    private func agentPath(_ yaml: [String: Any], _ id: String) -> String? {
        ((yaml["agents"] as? [String: Any])?[id] as? [String: Any])?["path"] as? String
    }

    @Test("Saving a picked path writes agents.<id>.path and keeps the legacy key")
    func savesTheNewKey() throws {
        let path = makeTempConfig("claude_path: /opt/old\n")
        let svc = ConfigService(configPath: path)
        #expect(svc.agentPath("claude") == "/opt/old", "the legacy key is the fallback")

        svc.setAgentPath("claude", "/opt/new")
        try svc.save()

        let yaml = try onDisk(path)
        #expect(agentPath(yaml, "claude") == "/opt/new")
        #expect(yaml["claude_path"] as? String == "/opt/old", "the legacy key is never removed (P3)")
        #expect(ConfigService(configPath: path).agentPath("claude") == "/opt/new", "the new key wins")
    }

    /// An unreadable path (the key twice in different cases) is no
    /// Auto-detect: the field carries the error, an unrelated save keeps the
    /// file's keys and the error, and a save of that path fails with it.
    @Test("An unreadable path shows its error, never Auto-detect")
    func unreadablePathIsAnError() throws {
        let path = makeTempConfig("agents:\n  claude:\n    path: /a\n  Claude:\n    path: /b\n")
        let svc = ConfigService(configPath: path)
        #expect(svc.agentPath("claude") == nil)
        let error = try #require(svc.agentPathError("claude"))
        #expect(error.contains("more than once"))
        #expect(svc.agentPathError("codex") == nil)

        svc.syncWorkers = 4
        try svc.save()
        let agents = try onDisk(path)["agents"] as? [String: Any]
        #expect(Set(agents?.keys.map { $0 } ?? []) == ["claude", "Claude"], "an unrelated save leaves both keys")
        #expect(svc.agentPathError("claude") == error, "the error stays after the save")

        svc.setAgentPath("claude", "/c")
        #expect(throws: (any Error).self) { try svc.save() }
        #expect(svc.agentPathError("claude") == error)
    }

    @Test("The new key wins over the legacy one; the legacy one is read when the new one is absent")
    func readsTheFallback() {
        let path = makeTempConfig("""
        claude_path: /opt/legacy-claude
        codex_path: /opt/legacy-codex
        agents:
          Codex:
            path: /opt/new-codex
        """)
        let svc = ConfigService(configPath: path)
        #expect(svc.agentPath("claude") == "/opt/legacy-claude")
        #expect(svc.agentPath("codex") == "/opt/new-codex", "matched without regard to case, as viper reads it")
    }

    @Test("An explicit empty new key wins: the legacy path is not used")
    func explicitEmptyWins() {
        let path = makeTempConfig("claude_path: /opt/legacy\nagents: {claude: {path: ''}}\n")
        #expect(ConfigService(configPath: path).agentPath("claude")?.isEmpty == true)
    }

    @Test("Clearing a path with a legacy key writes an explicit empty new key")
    func clearingOverALegacyKey() throws {
        let path = makeTempConfig("codex_path: /opt/legacy\n")
        let svc = ConfigService(configPath: path)
        svc.setAgentPath("codex", "")
        try svc.save()

        let yaml = try onDisk(path)
        #expect(agentPath(yaml, "codex")?.isEmpty == true, "auto-detect: the legacy path does not come back")
        #expect(yaml["codex_path"] as? String == "/opt/legacy")
        #expect(ConfigService(configPath: path).agentPath("codex")?.isEmpty == true)
    }

    @Test("Clearing a path without a legacy key removes the new key and the maps it leaves empty")
    func clearingWithoutALegacyKey() throws {
        let path = makeTempConfig("agents: {codex: {path: /opt/x}}\nsync: {workers: 2}\n")
        let svc = ConfigService(configPath: path)
        svc.setAgentPath("codex", "")
        try svc.save()

        let yaml = try onDisk(path)
        #expect(yaml["agents"] == nil)
        #expect((yaml["sync"] as? [String: Any])?["workers"] as? Int == 2)
    }

    @Test("An unedited path is not written: the legacy key stays the only one")
    func uneditedIsNotWritten() throws {
        let path = makeTempConfig("claude_path: /opt/legacy\nsync: {workers: 2}\n")
        let svc = ConfigService(configPath: path)
        svc.syncWorkers = 3
        try svc.save()

        let yaml = try onDisk(path)
        #expect(yaml["agents"] == nil)
        #expect(yaml["claude_path"] as? String == "/opt/legacy")
    }

    @Test("Editing a path is an unsaved edit")
    func editIsTracked() throws {
        let svc = ConfigService(configPath: makeTempConfig("claude_path: /opt/a\n"))
        #expect(!svc.hasUnsavedEdits)
        svc.setAgentPath("codex", "/opt/mine")
        #expect(svc.hasUnsavedEdits)
        try svc.save()
        #expect(!svc.hasUnsavedEdits)
    }

    @Test("A concurrent writer's keys, the other agent's path among them, survive a save")
    func concurrentWriterKeepsOtherKeys() throws {
        let path = makeTempConfig("sync: {workers: 2}\n")
        let svc = ConfigService(configPath: path)
        // The daemon's migration and `watchtower ai background allow` write
        // behind the loaded instance, under the same config lock.
        try ConfigFileLock.withLock(configPath: path) { token in
            try ConfigFileWriter.writeConfigFile(
                "sync: {workers: 2}\nai: {background_runs: allowed}\nagents: {codex: {path: /opt/codex}}\ncodex_path: /opt/codex\n",
                configPath: path, token: token
            )
        }
        svc.setAgentPath("claude", "/opt/claude")
        try svc.save()

        let yaml = try onDisk(path)
        #expect(agentPath(yaml, "claude") == "/opt/claude")
        #expect(agentPath(yaml, "codex") == "/opt/codex")
        #expect(yaml["codex_path"] as? String == "/opt/codex")
        #expect((yaml["ai"] as? [String: Any])?["background_runs"] as? String == "allowed")
    }

    /// A `!!binary` path reads as the text Go reads from it and wins over the
    /// legacy key; a save that did not edit it writes that text, never the
    /// base64 text Yams's tag-less dump would leave (#2850).
    @Test("A binary agent path reads as Go's text; an unrelated save keeps it resolving the same")
    func binaryPathKeptByAnUnrelatedSave() throws {
        let path = makeTempConfig("codex_path: /opt/legacy\nagents:\n  codex:\n    path: !!binary L29wdC9iaW4tY29kZXg=\n")
        let svc = ConfigService(configPath: path)
        #expect(svc.agentPath("codex") == "/opt/bin-codex")
        #expect(svc.agentPathError("codex") == nil)
        #expect(!svc.hasUnsavedEdits)

        svc.syncWorkers = 4
        try svc.save()
        let text = try String(contentsOfFile: path, encoding: .utf8)
        #expect(!text.contains("!!binary"), "\(text)")
        let yaml = try onDisk(path)
        #expect(agentPath(yaml, "codex") == "/opt/bin-codex", "\(text)")
        #expect(yaml["codex_path"] as? String == "/opt/legacy", "the legacy key stays (P3)")
        #expect(ConfigService(configPath: path).agentPath("codex") == "/opt/bin-codex")
    }

    /// Every `!!binary` value is written as the text Go reads from it,
    /// under any key: a valid `ai.background_runs` that Go reads as
    /// `paused` stays `paused` through an unrelated save, never its base64
    /// text, which would read as not answered and let background calls
    /// resume (#2850).
    @Test("An unrelated save writes a valid binary background_runs as the text Go reads")
    func validBinaryBackgroundRunsKeepsItsText() throws {
        let path = makeTempConfig("ai:\n  background_runs: !!binary cGF1c2Vk\nsync: {workers: 2}\n")
        let svc = ConfigService(configPath: path)
        #expect(svc.backgroundRuns == "paused", "read as Go reads it")
        svc.syncWorkers = 4
        try svc.save()
        let text = try String(contentsOfFile: path, encoding: .utf8)
        #expect(text.contains("  background_runs: paused\n") && !text.contains("cGF1c2Vk"), "\(text)")
        #expect((try onDisk(path)["ai"] as? [String: Any])?["background_runs"] as? String == "paused", "\(text)")
        #expect(ConfigService(configPath: path).backgroundRuns == "paused")
    }

    /// A malformed `!!binary` (a character base64 does not have: Go refuses
    /// it, Yams decodes past it) is never decoded nor written: the save
    /// refuses, naming the key, and the file keeps its exact bytes, so no
    /// encoding of `allowed` lands on disk (#2850).
    @Test("A save refuses a malformed binary background_runs and leaves the file alone")
    func malformedBinaryBackgroundRunsRefusesTheSave() throws {
        let original = "ai:\n  background_runs: !!binary YWxsb3dl!ZA==\nsync: {workers: 2}\n"
        let path = makeTempConfig(original)
        let svc = ConfigService(configPath: path)
        #expect(svc.backgroundRuns != "allowed")
        svc.syncWorkers = 4
        #expect { try svc.save() } throws: { error in
            (error as? GoYAMLText.Unwritable)?.key == "ai.background_runs"
        }
        #expect(try String(contentsOfFile: path, encoding: .utf8) == original, "nothing was written")
    }

    /// An explicitly `!!binary` value Go refuses (excess padding Foundation
    /// takes, or text Yams's construct keeps as a string) is unreadable,
    /// never an answer, and a save refuses it with the file left alone
    /// (#2850).
    @Test("A binary background_runs Go refuses is unreadable; a save refuses", arguments: ["a", "YQ==="])
    func undecodableBinaryBackgroundRuns(_ base64: String) throws {
        let original = "ai:\n  background_runs: !!binary \(base64)\nsync: {workers: 2}\n"
        let path = makeTempConfig(original)
        let svc = ConfigService(configPath: path)
        #expect(svc.backgroundRuns == nil)
        #expect(svc.backgroundRunsUnreadable)
        svc.syncWorkers = 4
        #expect { try svc.save() } throws: { error in
            (error as? GoYAMLText.Unwritable)?.key == "ai.background_runs"
        }
        #expect(try String(contentsOfFile: path, encoding: .utf8) == original)
    }

    /// A node outside the writers' allowlist (`GoYAMLText`) refuses an
    /// unrelated save, naming its key, with the file left byte for byte
    /// (#2850).
    @Test("A save refuses a node outside the allowlist; the file is unchanged", arguments: [
        ("ai:\n  provider: ! on\n", "ai.provider"),
        ("ai:\n  provider: ! 1:30\n", "ai.provider"),
        ("ai:\n  provider: ! null\n", "ai.provider"),
        ("ai:\n  background_runs: !!int allowed\n", "ai.background_runs"),
        ("base: &c {background_runs: paused}\nai:\n  !!str <<: *c\n", "ai.<<"),
        ("base: &c {background_runs: paused}\nai:\n  ! <<: *c\n", "ai.<<"),
        ("ai: {1: x, background_runs: allowed}\n", "ai.1"),
        ("~: x\n", "~"),
        ("? [a, b]\n: x\n", "config.yaml"),
        ("base: &c {background_runs: paused}\nai:\n  <<: [*c, x]\n", "ai.<<"),
        ("base: &x\n  - background_runs: allowed\nai:\n  <<: *x\n", "ai.<<"),
        ("a: !!set {x, y}\n", "a"),
        ("a: !!omap [{x: 1}]\n", "a"),
        ("a: !!pairs [{x: 1}]\n", "a"),
        ("!!binary YWk=:\n  background_runs: paused\n", "YWk="),
        ("ai:\n  background_runs: !!binary /w==\n", "ai.background_runs")
    ])
    func saveRefusesOutsideTheAllowlist(_ head: String, _ key: String) throws {
        let original = head + "sync: {workers: 2}\n"
        let path = makeTempConfig(original)
        let svc = ConfigService(configPath: path)
        svc.syncWorkers = 4
        #expect { try svc.save() } throws: { error in
            (error as? GoYAMLText.Unwritable)?.key == key
        }
        #expect(try String(contentsOfFile: path, encoding: .utf8) == original)
    }

    /// The background answer as Go's `aiconsent.parseAnswer` reads it
    /// (checked against yaml.v3): a file Go refuses is unreadable (paused);
    /// an `ai` mapping with a key Go reads as no string is no
    /// `map[string]any`, so no answer; `!!binary` bytes that are no text an
    /// unknown answer (#2850).
    @Test("The background answer reads as Go reads it", arguments: [
        ("ai:\n  background_runs: !!int allowed\n", nil, true),
        ("base: &c {background_runs: paused}\nai:\n  !!str <<: *c\n", nil, true),
        ("base: &c {background_runs: paused}\nai:\n  ! <<: *c\n", nil, true),
        ("base: &c {background_runs: paused}\nai:\n  <<: [*c, x]\n", nil, true),
        ("? [a, b]\n: x\nai: {background_runs: allowed}\n", nil, true),
        ("workbench:\n  default_agent: !!binary Y29k!ZXg=\nai: {background_runs: allowed}\n", nil, true),
        ("ai: {1: x, background_runs: allowed}\n", nil, false),
        ("ai: {~: x, background_runs: allowed}\n", nil, false),
        ("~: x\nai: {background_runs: allowed}\n", "allowed", false),
        ("ai:\n  background_runs: ! on\n", "on", false),
        ("ai:\n  background_runs: !!binary /w==\n", "binary /w==", false),
        ("base: &c {background_runs: paused}\nai:\n  <<: *c\n", "paused", false),
        // A merge of an alias of a list: yaml.v3 refuses the file.
        ("base: &x\n  - background_runs: allowed\nai:\n  <<: *x\n", nil, true),
        ("x: &x\n  - {k: 1}\nb:\n  <<: *x\nai:\n  background_runs: allowed\n", nil, true),
        ("x: &x [{k: 1}]\nb:\n  <<: [*x]\nai: {background_runs: allowed}\n", nil, true),
        ("ai:\n  <<: [{background_runs: paused}]\n", "paused", false),
        // Only the value Go decodes counts: the own `ai` shadows a merged one.
        ("<<: {ai: {1: x}}\nai:\n  background_runs: allowed\n", "allowed", false),
        ("<<: {ai: {1: x}}\nai: {background_runs: paused}\n", "paused", false),
        ("<<: [{ai: {background_runs: paused}}, {ai: {1: x}}]\n", "paused", false),
        ("<<: [{ai: {1: x}}, {ai: {background_runs: paused}}]\n", nil, false),
        // Explicit core tags as yaml.v3 resolves them.
        ("x: !!timestamp 2001-12-14\nai: {background_runs: allowed}\n", "allowed", false),
        ("x: !!timestamp 2001-02-30\nai: {background_runs: allowed}\n", nil, true),
        ("x: !!int 9223372036854775808\nai: {background_runs: allowed}\n", "allowed", false),
        ("x: !!int _1\nai: {background_runs: allowed}\n", nil, true),
        ("x: !!float 1e999\nai: {background_runs: allowed}\n", nil, true)
    ] as [(String, String?, Bool)])
    func backgroundAnswerReadsAsGoReadsIt(_ text: String, _ answer: String?, _ unreadable: Bool) {
        let svc = ConfigService(configPath: makeTempConfig(text))
        #expect(svc.backgroundRuns == answer)
        #expect(svc.backgroundRunsUnreadable == unreadable)
    }

    /// What the writers' allowlist keeps, written exactly so by each writer
    /// (Settings' unrelated save, the onboarding path patch); `go` is
    /// yaml.v3's reading of the input (`yamlchk`, keys sorted), which the
    /// written file still reads as once each writer's own keys (`agents`;
    /// Settings' `calendar`, `sync`, `transcripts` defaults) are set aside.
    /// Plain YAML 1.1 scalars (`on`, `1:30`) are a known pre-existing gap of
    /// the Settings writer (#3115), not in this table (#2850).
    @Test("A write keeps what fits the allowlist, exactly, in both writers", arguments: [
        (
            "c: ~\n",
            "c: null\ncalendar:\n  sync_days_ahead: 7\nsync:\n  sync_threads: true\ntranscripts:\n  audio_retention_days: 30\n",
            "c: ~\nagents:\n  claude:\n    path: /c\n",
            "{\"c\":null}"
        ),
        (
            "\"1\": x\n'~': y\n",
            "'1': x\ncalendar:\n  sync_days_ahead: 7\nsync:\n  sync_threads: true\ntranscripts:\n  audio_retention_days: 30\n'~': y\n",
            "\"1\": x\n'~': y\nagents:\n  claude:\n    path: /c\n",
            "{\"1\":\"x\",\"~\":\"y\"}"
        ),
        (
            "!!str a: x\n",
            "a: x\ncalendar:\n  sync_days_ahead: 7\nsync:\n  sync_threads: true\ntranscripts:\n  audio_retention_days: 30\n",
            "a: x\nagents:\n  claude:\n    path: /c\n",
            "{\"a\":\"x\"}"
        ),
        (
            "a: !!str 12\nb: \"x\"\n",
            "a: '12'\nb: x\ncalendar:\n  sync_days_ahead: 7\nsync:\n  sync_threads: true\ntranscripts:\n  audio_retention_days: 30\n",
            "a: '12'\nb: \"x\"\nagents:\n  claude:\n    path: /c\n",
            "{\"a\":\"12\",\"b\":\"x\"}"
        ),
        (
            "a: !!binary Y29kZXg=\n",
            "a: codex\ncalendar:\n  sync_days_ahead: 7\nsync:\n  sync_threads: true\ntranscripts:\n  audio_retention_days: 30\n",
            "a: \"codex\"\nagents:\n  claude:\n    path: /c\n",
            "{\"a\":\"codex\"}"
        ),
        (
            "base: &c {x: 1}\nai:\n  <<: *c\n",
            "ai:\n  x: 1\nbase:\n  x: 1\ncalendar:\n  sync_days_ahead: 7\nsync:\n  sync_threads: true\ntranscripts:\n  audio_retention_days: 30\n",
            "base: &c\n  x: 1\nai:\n  <<: &c\n    x: 1\nagents:\n  claude:\n    path: /c\n",
            "{\"ai\":{\"x\":1},\"base\":{\"x\":1}}"
        ),
        (
            "b1: &c {x: 1}\nb2: &d {y: 2}\nai:\n  <<: [*c, *d]\n",
            "ai:\n  x: 1\n  y: 2\nb1:\n  x: 1\nb2:\n  y: 2\n"
                + "calendar:\n  sync_days_ahead: 7\nsync:\n  sync_threads: true\ntranscripts:\n  audio_retention_days: 30\n",
            "b1: &c\n  x: 1\nb2: &d\n  y: 2\nai:\n  <<:\n  - &c\n    x: 1\n  - &d\n    y: 2\nagents:\n  claude:\n    path: /c\n",
            "{\"ai\":{\"x\":1,\"y\":2},\"b1\":{\"x\":1},\"b2\":{\"y\":2}}"
        ),
        (
            "ai:\n  <<: [{x: 1}]\n  x: 2\n",
            "ai:\n  x: 2\ncalendar:\n  sync_days_ahead: 7\nsync:\n  sync_threads: true\ntranscripts:\n  audio_retention_days: 30\n",
            "ai:\n  <<:\n  - x: 1\n  x: 2\nagents:\n  claude:\n    path: /c\n",
            "{\"ai\":{\"x\":2}}"
        ),
        (
            "\"<<\": x\n",
            "'<<': x\ncalendar:\n  sync_days_ahead: 7\nsync:\n  sync_threads: true\ntranscripts:\n  audio_retention_days: 30\n",
            "\"<<\": x\nagents:\n  claude:\n    path: /c\n",
            "{\"<<\":\"x\"}"
        ),
        (
            "a: [1, {b: c}]\n",
            "a:\n- 1\n- b: c\ncalendar:\n  sync_days_ahead: 7\nsync:\n  sync_threads: true\ntranscripts:\n  audio_retention_days: 30\n",
            "a:\n- 1\n- b: c\nagents:\n  claude:\n    path: /c\n",
            "{\"a\":[1,{\"b\":\"c\"}]}"
        )
    ] as [(String, String, String, String)])
    func writeKeepsTheAllowlist(_ input: String, _ settings: String, _ onboarding: String, _ go: String) throws {
        let path = makeTempConfig(input)
        try ConfigService(configPath: path).save()
        let saved = try String(contentsOfFile: path, encoding: .utf8)
        #expect(saved == settings, "Settings wrote:\n\(saved)")
        let patched = try OnboardingAgentPathConfig.settingPath("/c", for: .claude, in: input)
        #expect(patched == onboarding, "onboarding wrote:\n\(patched)")
        for written in [saved, patched] {
            var yaml = try #require(try GoYAMLText.read(yaml: written).value as? [String: Any])
            for own in ["agents", "calendar", "sync", "transcripts"] { yaml.removeValue(forKey: own) }
            #expect(canonical(yaml) == go, "\(written)")
        }
    }

    /// A config value in `yamlchk`'s canonical form: sorted keys, quoted
    /// strings.
    private func canonical(_ value: Any) -> String {
        switch value {
        case let map as [String: Any]:
            "{" + map.sorted { $0.key < $1.key }.map { "\"\($0.key)\":\(canonical($0.value))" }.joined(separator: ",") + "}"
        case let seq as [Any]: "[" + seq.map(canonical).joined(separator: ",") + "]"
        case let text as String: "\"\(text)\""
        case is NSNull: "null"
        default: "\(value)"
        }
    }

    /// A read outside the consent fails only where yaml.v3 fails: a
    /// `!!timestamp` Go decodes keeps the default agent readable (#2850).
    @Test("A !!timestamp Go reads keeps the default agent readable")
    func timestampKeepsTheDefaultAgentReadable() {
        let path = makeTempConfig("workbench:\n  default_agent: codex\nx: !!timestamp 2001-12-14\n")
        #expect(ConfigService.readWorkbenchDefaultAgent(configPath: path) == .codex)
    }

    /// A plain `<<` is flattened into the values Go reads (#2850).
    @Test("A plain << is written as Go reads it")
    func plainMergeKeyIsWrittenAsGoReadsIt() throws {
        let path = makeTempConfig("base: &c {background_runs: paused, note: a}\nai:\n  <<: *c\n  note: b\nsync: {workers: 2}\n")
        let svc = ConfigService(configPath: path)
        #expect(svc.backgroundRuns == "paused")
        svc.syncWorkers = 4
        try svc.save()
        let ai = try #require(try onDisk(path)["ai"] as? [String: Any])
        #expect(ai["background_runs"] as? String == "paused")
        #expect(ai["note"] as? String == "b", "the mapping's own key wins, as in Go")
    }

    /// An alias copy of an anchored `!!binary` is judged by its own key: a
    /// default agent's "binary <base64>" placeholder never lands in a path
    /// key; the path copy is unreadable and a save refuses (#2850).
    @Test("An alias of a binary default agent on a path key is unreadable; a save refuses")
    func aliasOfBinaryDefaultAgentOnAPathKey() throws {
        let original = "workbench:\n  default_agent: &a !!binary /w==\nagents:\n  codex:\n    path: *a\n"
        let path = makeTempConfig(original)
        let svc = ConfigService(configPath: path)
        #expect(!svc.workbenchDefaultAgent.isKnown)
        #expect(svc.agentPath("codex") == nil)
        #expect(svc.agentPathError("codex") != nil)
        svc.syncWorkers = 4
        #expect { try svc.save() } throws: { error in
            (error as? GoYAMLText.Unwritable)?.key == "agents.codex.path"
        }
        #expect(try String(contentsOfFile: path, encoding: .utf8) == original)
    }

    /// A `!!binary` path whose bytes are no text (not UTF-8, or a leading
    /// BOM) is unreadable, never a path; a save refuses to write over it
    /// (neither the placeholder nor its base64 text) unless the owner set a
    /// new path in its place (#2850).
    @Test("A binary path that is no text is an error; a save refuses to write over it", arguments: ["/w==", "77u/L29wdC94"])
    func untextualBinaryPath(_ base64: String) throws {
        let original = "agents:\n  codex:\n    path: !!binary \(base64)\nsync: {workers: 2}\n"
        let path = makeTempConfig(original)
        let svc = ConfigService(configPath: path)
        #expect(svc.agentPath("codex") == nil)
        #expect(svc.agentPathError("codex") != nil)

        svc.syncWorkers = 4
        #expect(throws: GoYAMLText.Unwritable.self) { try svc.save() }
        #expect(try String(contentsOfFile: path, encoding: .utf8) == original, "nothing was written")

        svc.setAgentPath("codex", "/opt/codex")
        try svc.save()
        #expect(agentPath(try onDisk(path), "codex") == "/opt/codex", "a new path replaces it")
    }

    /// A legacy key that is no text refuses a save even behind a set
    /// `agents.<id>.path`, which wins the read: the form shows why (#2850).
    @Test("A legacy binary path that is no text refuses a save, shadowed or not",
          arguments: ["", "agents: {codex: {path: /opt/x}}\n"])
    func untextualLegacyBinaryPath(_ newKey: String) throws {
        let original = "codex_path: !!binary /w==\n\(newKey)sync: {workers: 2}\n"
        let path = makeTempConfig(original)
        let svc = ConfigService(configPath: path)
        #expect(svc.agentPathError("codex")?.contains("codex_path") == true)
        #expect(svc.agentPath("codex") == (newKey.isEmpty ? nil : "/opt/x"), "the winning path stays known beside the error")
        svc.syncWorkers = 4
        #expect(throws: GoYAMLText.Unwritable.self) { try svc.save() }
        #expect(try String(contentsOfFile: path, encoding: .utf8) == original)
    }

    /// A path key present twice in different cases is ambiguous (Go could
    /// read either): the form shows why, and a save that edits that path
    /// refuses with nothing written, whether the file held both keys at the
    /// load or another writer put them there since. An unrelated save keeps
    /// both keys (`unreadablePathIsAnError`) (#2850).
    @Test("An edit of an ambiguous path key refuses the save and leaves the file alone")
    func ambiguousPathKeyRefusesTheSave() throws {
        let original = "agents: {claude: {path: /a, Path: /b}}\nsync: {workers: 2}\n"
        let path = makeTempConfig(original)
        let svc = ConfigService(configPath: path)
        #expect(svc.agentPathError("claude")?.contains("more than once") == true)
        svc.setAgentPath("claude", "/c")
        #expect(throws: AgentPathConfig.Unreadable.self) { try svc.save() }
        #expect(try String(contentsOfFile: path, encoding: .utf8) == original)

        let clean = makeTempConfig("agents: {claude: {path: /a}}\nsync: {workers: 2}\n")
        let later = ConfigService(configPath: clean)
        try ConfigFileLock.withLock(configPath: clean) { token in
            try ConfigFileWriter.writeConfigFile(original, configPath: clean, token: token)
        }
        later.setAgentPath("claude", "/c")
        #expect(throws: AgentPathConfig.Unreadable.self) { try later.save() }
        #expect(try String(contentsOfFile: clean, encoding: .utf8) == original)
    }

    /// A path another writer (`watchtower config set`, the daemon's
    /// migration) changed after the load is what the form shows after an
    /// unrelated save: adopted from the file that save wrote, with the
    /// file's path errors (#2850).
    @Test("An unrelated save adopts a path changed on disk since the load, and the file's path errors")
    func unrelatedSaveAdoptsAnExternalPath() throws {
        let path = makeTempConfig("agents: {codex: {path: /opt/a}}\nsync: {workers: 2}\n")
        let svc = ConfigService(configPath: path)
        #expect(svc.agentPath("codex") == "/opt/a")
        try ConfigFileLock.withLock(configPath: path) { token in
            try ConfigFileWriter.writeConfigFile(
                "agents: {codex: {path: /opt/b}, claude: {path: /a, Path: /b}}\nsync: {workers: 2}\n",
                configPath: path, token: token
            )
        }
        svc.syncWorkers = 3
        try svc.save()

        #expect(svc.agentPath("codex") == "/opt/b", "the form shows the file's path")
        #expect(svc.agentPathError("claude") != nil, "and the file's errors")
        #expect(!svc.hasUnsavedEdits, "an adopted path is no edit")
        #expect(agentPath(try onDisk(path), "codex") == "/opt/b")
    }

    @Test("A non-mapping agents key refuses the save and leaves the file alone")
    func nonMappingAgentsRefuses() throws {
        let original = "agents: [claude]\n"
        let path = makeTempConfig(original)
        let svc = ConfigService(configPath: path)
        svc.setAgentPath("claude", "/opt/claude")
        #expect(throws: (any Error).self) { try svc.save() }
        #expect(try String(contentsOfFile: path, encoding: .utf8) == original)
    }
}
