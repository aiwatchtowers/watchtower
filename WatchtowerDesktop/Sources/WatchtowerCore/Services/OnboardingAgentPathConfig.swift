import Foundation
import Yams

/// The onboarding agent check's `config.yaml` edit: pins the agent's
/// `agents.<id>.path` (`AgentSetup.pathKey`) to a binary the owner picked by
/// hand. The legacy `claude_path` / `codex_path` keys are left as they are
/// (P3): the new key wins over them (`AgentPathConfig`).
package enum OnboardingAgentPathConfig {
    /// `content` (nil: no config file yet) with the agent's path set; every
    /// other key is kept. The file is parsed and dumped as a whole, as
    /// Settings' save does (comments are not kept; keys come out sorted). Throws on
    /// content that is not a YAML mapping, or a non-mapping on the way to
    /// the key.
    package static func settingPath(_ path: String, for agent: OnboardingAgentChoice.Agent, in content: String?) throws -> String {
        let yaml: [String: Any]
        let parsed = try content.flatMap { try Yams.load(yaml: $0) }
        switch parsed {
        case nil: yaml = [:]
        case let map as [String: Any]: yaml = map
        default: throw AgentPathConfig.Unreadable(reason: "not a YAML mapping")
        }
        let key = agent.session.setup.pathKey
        guard !key.isEmpty else { throw AgentPathConfig.Unreadable(reason: "\(agent.displayName) has no executable path setting") }
        let updated = try AgentPathConfig.setting(path, key: key, legacyKey: "", in: yaml)
        return try Yams.dump(object: updated, allowUnicode: true, sortKeys: true)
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
