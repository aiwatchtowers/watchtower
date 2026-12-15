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

    /// A `!!binary` value (Yams: `Data`) reads as the text Go reads from it
    /// (`GoYAMLText.binary`), on the new key and on a legacy one, and is a
    /// set key the legacy one does not override (#2850).
    @Test("A binary path reads as Go's text and wins over the legacy key")
    func binaryPath() throws {
        let yaml: [String: Any] = ["codex_path": "/opt/legacy", "agents": ["codex": ["path": Data("/opt/bin-codex".utf8)]]]
        #expect(try AgentPathConfig.path(id: "codex", pathKey: "agents.codex.path", legacyKey: "codex_path", in: yaml) == "/opt/bin-codex")
        let legacy: [String: Any] = ["codex_path": Data("/opt/legacy".utf8)]
        #expect(try AgentPathConfig.path(id: "codex", pathKey: "agents.codex.path", legacyKey: "codex_path", in: legacy) == "/opt/legacy")
        let cleared = try AgentPathConfig.setting("", id: "codex", pathKey: "agents.codex.path", legacyKey: "codex_path", in: legacy)
        #expect(try AgentPathConfig.path(id: "codex", pathKey: "agents.codex.path", legacyKey: "codex_path", in: cleared)?.isEmpty == true,
                "a binary legacy key is set: clearing writes an explicit empty path")
    }

    /// `!!binary` bytes that are no text (not UTF-8, or a leading BOM) are
    /// a path Go keeps but no Swift string carries: unreadable, never the
    /// "binary <base64>" placeholder read as a path (#2850).
    @Test("A binary path that is no text is unreadable", arguments: [[0xFF], [0xEF, 0xBB, 0xBF, 0x2F, 0x78]] as [[UInt8]])
    func untextualBinaryPath(_ raw: [UInt8]) {
        let bytes = Data(raw)
        for yaml: [String: Any] in [["agents": ["codex": ["path": bytes]]], ["codex_path": bytes]] {
            #expect(throws: AgentPathConfig.Unreadable.self) {
                try AgentPathConfig.path(id: "codex", pathKey: "agents.codex.path", legacyKey: "codex_path", in: yaml)
            }
        }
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
