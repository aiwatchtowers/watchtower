import Foundation
import Yams

/// The onboarding agent check's `config.yaml` edit: pins the agent's
/// `agents.<id>.path` (`AgentSetup.pathKey`) to a binary the owner picked by
/// hand. The legacy `claude_path` / `codex_path` keys are left as they are
/// (P3): the new key wins over them (`AgentPathConfig`).
package enum OnboardingAgentPathConfig {
    /// `content` (nil: no config file yet) with the agent's path set. Only the
    /// `agents.<id>.path` node is patched in the composed YAML tree: every
    /// other key keeps its place and every scalar its written form (`on`
    /// stays a bare `on`, a quoted string stays quoted, `0123` is not turned
    /// into a number, `!!str 0123` stays a string: `keepingTagTypes`; a
    /// `!!binary` one as the text Go reads from it). A node outside the
    /// writers' allowlist (`GoYAMLText`) throws, naming its key.
    /// Comments are not kept. Keys match case-insensitively,
    /// as Viper reads them; a key that appears more than once, content that is
    /// not a YAML mapping, a legacy path key Settings refuses to write over
    /// (`AgentPathConfig.fallbackSet`), a non-mapping on the way to the key, or a mapping
    /// on the way that is anchored (an alias of it included) or holds a
    /// merge key (`<<`, `GoYAMLText.isMergeKey`) throws. A null `agents:` or `agents.<id>:` is an
    /// absent mapping.
    package static func settingPath(_ path: String, for agent: OnboardingAgentChoice.Agent, in content: String?) throws -> String {
        guard !agent.session.setup.pathKey.isEmpty else {
            throw AgentPathConfig.Unreadable(reason: "\(agent.displayName) has no executable path setting")
        }
        let root: Node.Mapping
        // A node's anchor is a weak reference the parser alone holds: the
        // parser stays alive through `setting`, which refuses an anchored map.
        let parser = try content.map { try Parser(yaml: $0) }
        let composed = try parser?.singleRoot()
        switch composed {
        case nil: root = Node.Mapping([])
        case let .mapping(map)?: root = map
        default: throw AgentPathConfig.Unreadable(reason: "not a YAML mapping")
        }
        // A node outside the writers' allowlist is refused before anything
        // is read from the file (`GoYAMLText`), as is a fallback key Settings
        // refuses to write over (ambiguous, or `!!binary` Go does not read
        // as text).
        if let content, let yaml = try GoYAMLText.load(yaml: content, forWrite: true) as? [String: Any] {
            let legacyKey = AgentRegistry.shared.row(agent.rawValue)?.setup.legacyPathKey ?? ""
            _ = try AgentPathConfig.fallbackSet(
                id: agent.rawValue, pathKey: agent.session.setup.pathKey, legacyKey: legacyKey, in: yaml
            )
        }
        let key = AgentPathConfig.key(for: agent.rawValue)
        let parts = key.split(separator: ".").map(String.init)
        let updated = try withExtendedLifetime(parser) {
            try setting(path, at: parts[...], in: root, keyPath: "")
        }
        // The key just set is a plain string by now: its new value wins over
        // whatever `!!binary` it held.
        let textual = try GoYAMLText.writable(.mapping(updated))
        return try Yams.serialize(node: keepingTagTypes(textual), allowUnicode: true)
    }

    /// The serializer drops a scalar's explicit tag, and by now the only one
    /// left is `!!str` (`GoYAMLText.writable` refused every other): a plain
    /// `!!str` scalar whose text alone reads as another type (`!!str 0123`)
    /// is single-quoted so it reads back as the string. Every other node
    /// stays as composed.
    private static func keepingTagTypes(_ node: Node) -> Node {
        switch node {
        case var .scalar(scalar):
            let tag = scalar.tag.rawValue
            if scalar.style == .plain || scalar.style == .any, tag == Tag.Name.str.rawValue,
               Node(scalar.string).tag.rawValue != tag {
                scalar.style = .singleQuoted
            }
            return .scalar(scalar)
        case var .mapping(map):
            for index in map.indices {
                map[index] = (key: keepingTagTypes(map[index].key), value: keepingTagTypes(map[index].value))
            }
            return .mapping(map)
        case var .sequence(seq):
            for index in seq.indices {
                seq[index] = keepingTagTypes(seq[index])
            }
            return .sequence(seq)
        default:
            return node
        }
    }

    private static func setting(
        _ path: String, at parts: ArraySlice<String>, in map: Node.Mapping, keyPath: String
    ) throws -> Node.Mapping {
        guard let part = parts.first else { return map }
        let name = keyPath.isEmpty ? part : "\(keyPath).\(part)"
        // A merge key, alias or anchor here could supply or share the map:
        // a literal one written in its place would shadow or fork it (Go's
        // `config.ErrAgentPathsShared`). A merge key is a plain `<<`
        // (`GoYAMLText.isMergeKey`; an ambiguous `! <<` or `!!str <<` was
        // refused already, a quoted "<<" is a string). Merges are never
        // resolved.
        if map.anchor != nil || map.keys.contains(where: GoYAMLText.isMergeKey) {
            throw AgentPathConfig.Unreadable(reason: "\(keyPath.isEmpty ? "config.yaml" : keyPath) comes through "
                + "a YAML merge key, alias or anchor; nothing was written")
        }
        let keys = map.keys.filter { $0.string?.caseInsensitiveCompare(part) == .orderedSame }
        guard keys.count <= 1 else {
            throw AgentPathConfig.Unreadable(reason: "\(name) appears more than once")
        }
        let keyNode = keys.first ?? Node(part)
        var map = map
        if parts.count == 1 {
            map[keyNode] = .scalar(path.represented())
            return map
        }
        let child: Node.Mapping
        switch map[keyNode] {
        case nil: child = Node.Mapping([])
        case let .mapping(existing)?: child = existing
        case let other? where other.null != nil: child = Node.Mapping([]) // `agents:` with no value
        default: throw AgentPathConfig.Unreadable(reason: "\(name) is not a mapping")
        }
        map[keyNode] = .mapping(try setting(path, at: parts.dropFirst(), in: child, keyPath: name))
        return map
    }

    /// Writes `path` into the config at `configPath` (created, with its
    /// directory, when missing). The file is re-read and written inside the
    /// config write lock (`ConfigFileLock`), so a key another writer set
    /// after onboarding loaded the file survives; `ConfigFileWriter` writes it
    /// owner-only (0600) and atomically. Throws on a path with a line break
    /// or an empty one, or when the config cannot be read, parsed or written.
    package static func save(
        _ path: String,
        for agent: OnboardingAgentChoice.Agent,
        configPath: String,
        access: ConfigFileAccess = .live
    ) throws {
        guard !path.isEmpty, !path.contains(where: \.isNewline) else {
            throw CocoaError(.fileWriteInvalidFileName, userInfo: [NSFilePathErrorKey: path])
        }
        try access.withLock(configPath) { token in
            let existing = try access.read(configPath).map { data in
                guard let text = String(data: data, encoding: .utf8) else {
                    throw CocoaError(.fileReadInapplicableStringEncoding, userInfo: [NSFilePathErrorKey: configPath])
                }
                return text
            }
            try access.writeConfigFile(try settingPath(path, for: agent, in: existing), configPath, token)
        }
    }
}
