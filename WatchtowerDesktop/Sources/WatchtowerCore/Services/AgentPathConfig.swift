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
    package static func path(id: String, pathKey: String, legacyKey: String, in yaml: [String: Any]) throws -> String? {
        for key in keys(id: id, pathKey: pathKey, legacyKey: legacyKey) {
            if let value = try lookup(key, in: yaml) { return value }
        }
        return nil
    }

    /// Agent `id`'s path keys, in the order they are read:
    /// `agents.<id>.path`, then the fallback keys.
    package static func keys(id: String, pathKey: String, legacyKey: String) -> [String] {
        [key(for: id)] + fallbackKeys(id: id, pathKey: pathKey, legacyKey: legacyKey)
    }

    /// Why `key`'s `!!binary` bytes are no path: Go keeps them, but they are
    /// not UTF-8 text (or start with a BOM), so no Swift string carries them
    /// and their "binary <base64>" placeholder is an id, never a path.
    package static func untextualBinary(_ key: String, written: Bool = false) -> Unreadable {
        Unreadable(reason: "\(key) holds !!binary bytes that are not UTF-8 text" + (written ? "; nothing was written" : ""))
    }

    /// Every registry agent's path keys (`keys`), new and legacy.
    package static func registryKeys() -> [String] {
        AgentRegistry.shared.rows.filter { !$0.setup.pathKey.isEmpty }
            .flatMap { keys(id: $0.id, pathKey: $0.setup.pathKey, legacyKey: $0.setup.legacyPathKey) }
    }

    /// Why `key`'s `!!binary` value is unreadable: Go refuses its base64.
    package static func invalidBinary(_ key: String) -> Unreadable {
        Unreadable(reason: "\(key) holds !!binary data that is not valid base64; nothing was written")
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

    /// Whether `yaml` holds a string under the dotted `key`; a `!!binary`
    /// value (Yams: `Data`) is the text Go reads from it (`GoYAMLText.text`);
    /// bytes that are no text throw (`untextualBinary`).
    static func lookup(_ key: String, in yaml: [String: Any]) throws -> String? {
        var node: [String: Any] = yaml
        let parts = components(key)
        for (i, part) in parts.enumerated() {
            guard let found = try fold(node, part) else { return nil }
            if i == parts.count - 1 {
                if let data = node[found] as? Data {
                    guard let text = GoYAMLText.text(data) else { throw untextualBinary(key) }
                    return text
                }
                return node[found] as? String
            }
            guard let next = node[found] as? [String: Any] else { return nil }
            node = next
        }
        return nil
    }

    /// `yaml` with each of agent `id`'s path keys (`agents.<id>.path` and
    /// the fallback keys) that holds a `!!binary` value (Yams: `Data`) set to
    /// the text Go reads from it (`GoYAMLText.text`): Yams's dump drops the
    /// tag, which would write the bytes as their base64 text. Bytes that are
    /// no text throw (`untextualBinary`): neither their placeholder nor their
    /// base64 is written over them. A key present twice in different cases
    /// is left as it is (the read reports it).
    package static func binaryAsText(id: String, pathKey: String, legacyKey: String, in yaml: [String: Any]) throws -> [String: Any] {
        var out = yaml
        for key in keys(id: id, pathKey: pathKey, legacyKey: legacyKey) {
            out = try binaryAsText(components(key)[...], in: out, key: key)
        }
        return out
    }

    private static func binaryAsText(_ parts: ArraySlice<String>, in node: [String: Any], key: String) throws -> [String: Any] {
        guard let part = parts.first, let found = try? fold(node, part) else { return node }
        var node = node
        if parts.count == 1 {
            if let data = node[found] as? Data {
                guard let text = GoYAMLText.text(data) else { throw untextualBinary(key, written: true) }
                node[found] = text
            }
            return node
        }
        guard let child = node[found] as? [String: Any] else { return node }
        node[found] = try binaryAsText(parts.dropFirst(), in: child, key: key)
        return node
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
        let fallbackSet = try fallbackKeys(id: id, pathKey: pathKey, legacyKey: legacyKey)
            .contains { try lookup($0, in: yaml) != nil }
        let value: String? = path.isEmpty && !fallbackSet ? nil : path
        return try setting(value, at: components(key(for: id))[...], in: yaml, keyPath: "")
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
