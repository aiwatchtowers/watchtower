import Foundation
import Testing
@testable import WatchtowerCore

/// `AgentPathConfig` (#2850): the path is written under the canonical
/// `agents.<id>.path`, whatever key the registry row names; a null mapping on
/// the way reads and writes as an absent one.
@Suite("Agent path config")
struct AgentPathConfigTests {
    /// An older CLI's registry may name the legacy key as `path_key`: the
    /// write still goes to agents.<id>.path, and that key is read only as a
    /// fallback.
    @Test("The write key is agents.<id>.path even when the row names a legacy key")
    func canonicalWriteKey() throws {
        let yaml: [String: Any] = ["claude_path": "/old"]
        #expect(try AgentPathConfig.path(id: "claude", pathKey: "claude_path", legacyKey: "", in: yaml) == "/old")
        let updated = try AgentPathConfig.setting("/new", id: "claude", pathKey: "claude_path", legacyKey: "", in: yaml)
        #expect((updated["agents"] as? [String: Any])?["claude"] as? [String: String] == ["path": "/new"])
        #expect(updated["claude_path"] as? String == "/old", "the legacy key is left as it was (P3)")
        #expect(try AgentPathConfig.path(id: "claude", pathKey: "claude_path", legacyKey: "", in: updated) == "/new")
    }

    /// Clearing writes an explicit "" while a fallback key holds a value, so
    /// the old path does not come back; with none set the key is removed.
    @Test("Clearing keeps the fallback from coming back")
    func clearing() throws {
        let withLegacy = try AgentPathConfig.setting(
            "", id: "codex", pathKey: "agents.codex.path", legacyKey: "codex_path",
            in: ["codex_path": "/old", "agents": ["codex": ["path": "/x"]]]
        )
        let cleared = try AgentPathConfig.path(id: "codex", pathKey: "agents.codex.path", legacyKey: "codex_path", in: withLegacy)
        #expect(cleared?.isEmpty == true)
        let bare = try AgentPathConfig.setting(
            "", id: "codex", pathKey: "agents.codex.path", legacyKey: "codex_path", in: ["agents": ["codex": ["path": "/x"]]]
        )
        #expect(bare["agents"] == nil)
    }

    /// `agents:` with no value and `agents: {claude: null}` load as NSNull:
    /// an absent mapping, never "not a mapping".
    @Test("A null agents or agents.<id> is an absent mapping")
    func nullMappings() throws {
        for yaml: [String: Any] in [["agents": NSNull()], ["agents": ["claude": NSNull()]]] {
            #expect(try AgentPathConfig.path(id: "claude", pathKey: "agents.claude.path", legacyKey: "", in: yaml) == nil)
            let updated = try AgentPathConfig.setting("/c", id: "claude", pathKey: "agents.claude.path", legacyKey: "", in: yaml)
            #expect(try AgentPathConfig.path(id: "claude", pathKey: "agents.claude.path", legacyKey: "", in: updated) == "/c")
        }
    }

    /// The config is read through `GoYAMLText.load`, so a `!!binary` path Go
    /// reads as text is a string already, and wins over the legacy key; a
    /// value still `Data` (invalid base64, or bytes that are not UTF-8 text)
    /// is no path, on the new key or on a legacy one, shadowed or not: never
    /// Yams's lenient decode nor the "binary <base64>" placeholder (#2850).
    @Test("A binary path reads as Go's text; one still Data is unreadable on any of the row's keys")
    func binaryPath() throws {
        let text = "codex_path: /opt/legacy\nagents: {codex: {path: !!binary L29wdC9iaW4tY29kZXg=}}\n"
        let yaml = try #require(try GoYAMLText.load(yaml: text) as? [String: Any])
        #expect(try AgentPathConfig.path(id: "codex", pathKey: "agents.codex.path", legacyKey: "codex_path", in: yaml) == "/opt/bin-codex")
        let bytes = Data("/opt/x".utf8)
        for yaml: [String: Any] in [["agents": ["codex": ["path": bytes]]], ["codex_path": bytes]] {
            #expect(throws: AgentPathConfig.Unreadable.self) {
                try AgentPathConfig.path(id: "codex", pathKey: "agents.codex.path", legacyKey: "codex_path", in: yaml)
            }
            #expect(AgentPathConfig.unreadable(id: "codex", pathKey: "agents.codex.path", legacyKey: "codex_path", in: yaml) != nil)
        }
        let shadowed: [String: Any] = ["codex_path": bytes, "agents": ["codex": ["path": "/opt/new"]]]
        #expect(try AgentPathConfig.path(id: "codex", pathKey: "agents.codex.path", legacyKey: "codex_path", in: shadowed) == "/opt/new",
                "the winning path stays known")
        #expect(AgentPathConfig.unreadable(id: "codex", pathKey: "agents.codex.path", legacyKey: "codex_path", in: shadowed)?
            .reason.contains("codex_path") == true, "and the shadowed key is reported")
    }

    /// A shadowed legacy key present twice in different cases is reported
    /// too, beside the winning path, not hiding it (#2850).
    @Test("An ambiguous shadowed legacy key is reported beside the winning path")
    func ambiguousShadowedLegacyKey() throws {
        let yaml: [String: Any] = ["codex_path": "/a", "Codex_Path": "/b", "agents": ["codex": ["path": "/opt/new"]]]
        #expect(try AgentPathConfig.path(id: "codex", pathKey: "agents.codex.path", legacyKey: "codex_path", in: yaml) == "/opt/new")
        #expect(AgentPathConfig.unreadable(id: "codex", pathKey: "agents.codex.path", legacyKey: "codex_path", in: yaml)?
            .reason.contains("more than once") == true)
    }

    @Test("Any other non-mapping on the way still throws")
    func otherNonMappingsThrow() {
        for yaml: [String: Any] in [["agents": "x"], ["agents": ["claude": 3]], ["agents": [1, 2]]] {
            #expect(throws: AgentPathConfig.Unreadable.self) {
                try AgentPathConfig.setting("/c", id: "claude", pathKey: "agents.claude.path", legacyKey: "", in: yaml)
            }
        }
    }
}
