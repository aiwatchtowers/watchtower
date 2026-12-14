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
    /// into a number). Comments are not kept. Keys match case-insensitively,
    /// as Viper reads them; a key that appears more than once, content that is
    /// not a YAML mapping, or a non-mapping on the way to the key throws. A
    /// null `agents:` or `agents.<id>:` is an absent mapping.
    package static func settingPath(_ path: String, for agent: OnboardingAgentChoice.Agent, in content: String?) throws -> String {
        guard !agent.session.setup.pathKey.isEmpty else {
            throw AgentPathConfig.Unreadable(reason: "\(agent.displayName) has no executable path setting")
        }
        let root: Node.Mapping
        let composed = try content.flatMap { try Yams.compose(yaml: $0) }
        switch composed {
        case nil: root = Node.Mapping([])
        case let .mapping(map)?: root = map
        default: throw AgentPathConfig.Unreadable(reason: "not a YAML mapping")
        }
        let key = AgentPathConfig.key(for: agent.rawValue)
        let parts = key.split(separator: ".").map(String.init)
        let updated = try setting(path, at: parts[...], in: root, keyPath: "")
        return try Yams.serialize(node: .mapping(updated), allowUnicode: true)
    }

    private static func setting(
        _ path: String, at parts: ArraySlice<String>, in map: Node.Mapping, keyPath: String
    ) throws -> Node.Mapping {
        guard let part = parts.first else { return map }
        let name = keyPath.isEmpty ? part : "\(keyPath).\(part)"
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
