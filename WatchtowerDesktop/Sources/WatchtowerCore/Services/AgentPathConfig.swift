import Foundation

/// A session agent's executable path in `config.yaml`, as Go's
/// `config.AgentPath` reads it: the row's `setup.pathKey`
/// (`agents.<id>.path`) wins, even as an explicit empty string; the row's
/// `setup.legacyPathKey` (`claude_path`, …) is read only when the new key is
/// absent. The legacy key is never written or removed (P3) — the daemon copies
/// it into the new key once per start (`config.MigrateAgentPaths`).
///
/// Keys match without regard to case, as viper reads them; a key present
/// twice in different cases is ambiguous and throws, so Go and the Desktop
/// never pick different ones.
package enum AgentPathConfig {
    package struct Unreadable: LocalizedError, Equatable {
        package let reason: String
        package var errorDescription: String? { reason }
    }

    /// The path `yaml` holds under `key` (dotted), else under `legacyKey`
    /// (top level); nil when neither is set. A non-mapping on the way to
    /// `key` reads as absent, as viper reads it.
    package static func path(key: String, legacyKey: String, in yaml: [String: Any]) throws -> String? {
        if let value = try lookup(key, in: yaml) { return value }
        guard !legacyKey.isEmpty, let found = try fold(yaml, legacyKey) else { return nil }
        return yaml[found] as? String
    }

    /// Whether `yaml` holds a string under the dotted `key`.
    static func lookup(_ key: String, in yaml: [String: Any]) throws -> String? {
        var node: [String: Any] = yaml
        let parts = components(key)
        for (i, part) in parts.enumerated() {
            guard let found = try fold(node, part) else { return nil }
            if i == parts.count - 1 { return node[found] as? String }
            guard let next = node[found] as? [String: Any] else { return nil }
            node = next
        }
        return nil
    }

    /// `yaml` with `path` under the dotted `key`. An empty `path` clears the
    /// setting: the key is removed (and the maps it leaves empty), unless
    /// `legacyKey` is set in `yaml` — then it is written as an explicit empty
    /// string, which wins over the legacy key, so the legacy value does not
    /// come back. Throws when a map on the way is not a mapping.
    package static func setting(
        _ path: String, key: String, legacyKey: String, in yaml: [String: Any]
    ) throws -> [String: Any] {
        let legacySet = try !legacyKey.isEmpty && fold(yaml, legacyKey).flatMap { yaml[$0] as? String } != nil
        let value: String? = path.isEmpty && !legacySet ? nil : path
        return try setting(value, at: components(key)[...], in: yaml, keyPath: "")
    }

    private static func setting(
        _ value: String?, at parts: ArraySlice<String>, in node: [String: Any], keyPath: String
    ) throws -> [String: Any] {
        guard let part = parts.first else { return node }
        var node = node
        let found = try fold(node, part)
        let name = keyPath.isEmpty ? part : "\(keyPath).\(part)"
        if parts.count == 1 {
            if let found { node.removeValue(forKey: found) }
            if let value { node[found ?? part] = value }
            return node
        }
        let child: [String: Any]
        let current = found.map { node[$0] }
        switch current {
        case nil, .some(nil): child = [:]
        case let .some(.some(existing)):
            guard let map = existing as? [String: Any] else {
                throw Unreadable(reason: "\(name) is not a mapping")
            }
            child = map
        }
        let updated = try setting(value, at: parts.dropFirst(), in: child, keyPath: name)
        if let found { node.removeValue(forKey: found) }
        if !updated.isEmpty || value != nil { node[found ?? part] = updated }
        return node
    }

    private static func components(_ key: String) -> [String] {
        key.split(separator: ".").map(String.init)
    }

    /// The key of `m` matching `key` without regard to case; throws when
    /// more than one does (twin of `ConfigService.foldKey`).
    private static func fold(_ m: [String: Any], _ key: String) throws -> String? {
        let matches = m.keys.filter { $0.caseInsensitiveCompare(key) == .orderedSame }
        guard matches.count <= 1 else {
            throw Unreadable(reason: "\(key) appears more than once (keys differing only in case)")
        }
        return matches.first
    }
}
