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

    /// Only the agent keys' `!!binary` values are rewritten as text: a
    /// malformed one elsewhere (a character base64 does not have, which Go
    /// refuses and Yams skips) is never decoded, so an unrelated save cannot
    /// turn a `background_runs` Go refuses into `allowed` (#2850).
    @Test("An unrelated save never decodes a malformed binary background_runs")
    func malformedBinaryBackgroundRunsIsNotDecoded() throws {
        let path = makeTempConfig("ai:\n  background_runs: !!binary YWxsb3dl!ZA==\nsync: {workers: 2}\n")
        let svc = ConfigService(configPath: path)
        svc.syncWorkers = 4
        try svc.save()
        let text = try String(contentsOfFile: path, encoding: .utf8)
        #expect(!text.contains("allowed"), "\(text)")
        #expect((try onDisk(path)["ai"] as? [String: Any])?["background_runs"] as? String != "allowed", "\(text)")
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
        #expect(throws: AgentPathConfig.Unreadable.self) { try svc.save() }
        #expect(try String(contentsOfFile: path, encoding: .utf8) == original, "nothing was written")

        svc.setAgentPath("codex", "/opt/codex")
        try svc.save()
        #expect(agentPath(try onDisk(path), "codex") == "/opt/codex", "a new path replaces it")
    }

    @Test("A legacy binary path that is no text refuses a save")
    func untextualLegacyBinaryPath() throws {
        let original = "codex_path: !!binary /w==\nsync: {workers: 2}\n"
        let path = makeTempConfig(original)
        let svc = ConfigService(configPath: path)
        #expect(svc.agentPathError("codex") != nil)
        svc.syncWorkers = 4
        #expect(throws: AgentPathConfig.Unreadable.self) { try svc.save() }
        #expect(try String(contentsOfFile: path, encoding: .utf8) == original)
    }

    /// A path another writer (`watchtower config set`, the daemon's
    /// migration) changed after the load is what the form shows after an
    /// unrelated save: adopted from the file that save wrote (#2850).
    @Test("An unrelated save adopts a path changed on disk since the load")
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
