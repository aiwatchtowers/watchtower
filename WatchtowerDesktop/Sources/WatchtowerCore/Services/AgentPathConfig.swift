import Foundation

/// A session agent's executable path in `config.yaml`, as Go's
/// `config.AgentPath` reads it: `agents.<id>.path` wins, even as an explicit
/// empty string; the row's `setup.legacyPathKey` (`claude_path`, …) is read
/// only when the new key is absent. The legacy key is never written or removed (P3) — the daemon copies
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

    /// The key every writer writes for agent `id`: `agents.<id>.path`, as
    /// Go's `config.AgentPathKey` spells it. A registry row's `path_key` is
    /// not trusted for the write: an older CLI may name a legacy key there.
    package static func key(for id: String) -> String { "agents.\(id).path" }

    /// The path agent `id` has in `yaml`: `agents.<id>.path` (an explicit ""
    /// included), else the row's `pathKey` when it names another key (an
    /// older CLI's registry), else `legacyKey`; nil when none is set. A
    /// non-mapping on the way to a key reads as absent, as viper reads it.
    /// Throws when a key read before the winner is unreadable (ambiguous,
    /// or `!!binary` Go does not read as text): no path is known then. A
    /// shadowed key behind the winner does not hide the winning path; it is
    /// reported by `unreadable` (#2850).
    package static func path(id: String, pathKey: String, legacyKey: String, in yaml: [String: Any]) throws -> String? {
        for key in keys(id: id, pathKey: pathKey, legacyKey: legacyKey) {
            if let found = try lookup(key, in: yaml) { return found }
        }
        return nil
    }

    /// The first of agent `id`'s keys, a shadowed fallback key included,
    /// that no write can keep (ambiguous, or `!!binary` Go does not read as
    /// text): Settings shows it beside the path, and a save that would
    /// write over it refuses (#2850).
    package static func unreadable(id: String, pathKey: String, legacyKey: String, in yaml: [String: Any]) -> Unreadable? {
        for key in keys(id: id, pathKey: pathKey, legacyKey: legacyKey) {
            do { _ = try lookup(key, in: yaml) } catch let error as Unreadable { return error } catch {
                return Unreadable(reason: error.localizedDescription)
            }
        }
        return nil
    }

    /// Agent `id`'s path keys, in the order they are read:
    /// `agents.<id>.path`, then the fallback keys.
    package static func keys(id: String, pathKey: String, legacyKey: String) -> [String] {
        [key(for: id)] + fallbackKeys(id: id, pathKey: pathKey, legacyKey: legacyKey)
    }

    /// The keys read only when `agents.<id>.path` is absent, in order.
    private static func fallbackKeys(id: String, pathKey: String, legacyKey: String) -> [String] {
        var keys: [String] = []
        for key in [pathKey, legacyKey] where !key.isEmpty
            && !(keys + [Self.key(for: id)]).contains(where: { $0.caseInsensitiveCompare(key) == .orderedSame }) {
            keys.append(key)
        }
        return keys
    }

    /// Whether `yaml` holds a string under the dotted `key`. `yaml` is read
    /// through `GoYAMLText.load`, so a `!!binary` value Go reads as text is
    /// that text already; one still `Data` is no path Go and Swift read
    /// alike (invalid base64, or bytes that are not UTF-8 text) and throws.
    static func lookup(_ key: String, in yaml: [String: Any]) throws -> String? {
        var node: [String: Any] = yaml
        let parts = components(key)
        for (i, part) in parts.enumerated() {
            guard let found = try fold(node, part) else { return nil }
            if i == parts.count - 1 {
                if node[found] is Data {
                    throw Unreadable(reason: "\(key) holds !!binary data Go does not read as text "
                        + "(not valid base64, or bytes that are not UTF-8 text)")
                }
                return node[found] as? String
            }
            guard let next = node[found] as? [String: Any] else { return nil }
            node = next
        }
        return nil
    }

    /// `yaml` with `path` under `agents.<id>.path`; the fallback keys are
    /// never written or removed. An empty `path` clears the setting: the key
    /// is removed (and the maps it leaves empty), unless a fallback key is set
    /// in `yaml` — then it is written as an explicit empty string, which wins,
    /// so the old value does not come back. A null map on the way is an
    /// absent one; any other non-mapping throws.
    package static func setting(
        _ path: String, id: String, pathKey: String, legacyKey: String, in yaml: [String: Any]
    ) throws -> [String: Any] {
        let set = try fallbackSet(id: id, pathKey: pathKey, legacyKey: legacyKey, in: yaml)
        let value: String? = path.isEmpty && !set ? nil : path
        return try setting(value, at: components(key(for: id))[...], in: yaml, keyPath: "")
    }

    /// Whether a key read only when `agents.<id>.path` is absent is set in
    /// `yaml`. Every one of them is read, so one no write can keep
    /// (ambiguous, or `!!binary` Go does not read as text) throws: both
    /// writers refuse to write the new key over it (#2850).
    package static func fallbackSet(id: String, pathKey: String, legacyKey: String, in yaml: [String: Any]) throws -> Bool {
        try fallbackKeys(id: id, pathKey: pathKey, legacyKey: legacyKey).map { try lookup($0, in: yaml) != nil }.contains(true)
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
        case .some(.some(is NSNull)): child = [:] // `agents:` with no value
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
