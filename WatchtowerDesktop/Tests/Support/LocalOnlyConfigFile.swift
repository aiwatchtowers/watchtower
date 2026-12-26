import Foundation
import WatchtowerCore

/// A config.yaml of a test's own that `LocalOnlySettings.current()` reads, so a
/// surface is checked through the reader the app uses.
package enum LocalOnlyConfigFile {
    package static func on(_ sources: String) -> String {
        "ai:\n  local_only:\n    enabled: true\n    sources: [\(sources)]\n    model: local-model\n"
    }

    /// What a file caught while something writes it looks like; nil = missing.
    /// The cases are Go's (`notAnAnswer` in cmd/local_only_config_test.go).
    package static let notAnAnswer: [String: String?] = [
        "missing": nil,
        "empty": "",
        "no section": "ai:\n  provider: claude\n",
        "cut before the section": "ai:\n",
        "cut after the name": "ai:\n  local_only:\n",
        "cut inside the section": "ai:\n  local_only:\n    model: local-model\n",
        "cut before the value": "ai:\n  local_only:\n    enabled:\n",
        "cut before the sources": "ai:\n  local_only:\n    enabled: true\n    model: local-model\n",
        "cut after the word": "ai:\n  local_only:\n    enabled: true\n    model: local-model\n    sources:\n",
        "the list is a text": "ai:\n  local_only:\n    enabled: true\n    model: local-model\n    sources: \"\"\n",
        "the list is a mapping": "ai:\n  local_only:\n    enabled: true\n    model: local-model\n    sources: {}\n",
        "not YAML": "ai: [broken\n",
        "not YAML, names the key": "ai: [broken\nlocal_only: x\n",
        "a value of another shape": "ai:\n  local_only: off\n"
    ]

    package static func write(_ body: String?, to path: String) throws {
        if let body {
            try Data(body.utf8).write(to: URL(fileURLWithPath: path))
        } else {
            try FileManager.default.removeItem(atPath: path)
        }
    }

    /// Runs `body` with the reader on a fresh file.
    package static func with<T>(_ yaml: String, _ body: (_ path: String) throws -> T) throws -> T {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("local-only-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: dir) }
        let path = dir.appendingPathComponent("config.yaml").path
        try write(yaml, to: path)
        return try LocalOnlySettings.$testConfigPath.withValue(path) { try body(path) }
    }

    /// Runs `body` for every state of `notAnAnswer`, each after the app has read
    /// the switch as on with `sources` ticked.
    package static func afterTheSwitchWasOn(_ sources: String, _ body: (_ state: String) throws -> Void) throws {
        for (state, yaml) in notAnAnswer {
            try with(on(sources)) { path in
                _ = LocalOnlySettings.current()
                try write(yaml, to: path)
                try body(state)
            }
        }
    }
}
