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
    /// into a number; an explicitly tagged scalar reads back as its type or,
    /// for `!!binary`, as the text Go reads from it: `keepingTagTypes`).
    /// Comments are not kept. Keys match case-insensitively,
    /// as Viper reads them; a key that appears more than once, content that is
    /// not a YAML mapping, a non-mapping on the way to the key, or a mapping
    /// on the way that is anchored (an alias of it included) or holds a
    /// merge key (`<<`) throws. A null `agents:` or `agents.<id>:` is an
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
        let key = AgentPathConfig.key(for: agent.rawValue)
        let parts = key.split(separator: ".").map(String.init)
        let updated = try withExtendedLifetime(parser) {
            try setting(path, at: parts[...], in: root, keyPath: "")
        }
        try refuseUntextualBinaryPaths(in: updated)
        return try Yams.serialize(node: keepingTagTypes(.mapping(updated)), allowUnicode: true)
    }

    /// Throws when an agent path key (every registry agent's, new or
    /// legacy) left in `root` holds `!!binary` bytes that are no text:
    /// `keepingTagTypes` would write their "binary <base64>" placeholder as
    /// that path (`AgentPathConfig.untextualBinary`).
    private static func refuseUntextualBinaryPaths(in root: Node.Mapping) throws {
        for row in AgentRegistry.shared.rows where !row.setup.pathKey.isEmpty {
            for key in AgentPathConfig.keys(id: row.id, pathKey: row.setup.pathKey, legacyKey: row.setup.legacyPathKey) {
                var node: Node? = .mapping(root)
                for part in key.split(separator: ".").map(String.init) {
                    guard case let .mapping(map)? = node else { node = nil; break }
                    node = map.first { $0.key.string?.caseInsensitiveCompare(part) == .orderedSame }?.value
                }
                if case let .scalar(scalar)? = node, scalar.tag.rawValue == Tag.Name.binary.rawValue,
                   let data = Data(base64Encoded: scalar.string, options: .ignoreUnknownCharacters),
                   GoYAMLText.text(data) == nil {
                    throw AgentPathConfig.untextualBinary(key, written: true)
                }
            }
        }
    }

    /// The serializer drops a scalar's explicit tag (`!!str 0123`), so a
    /// scalar whose tag disagrees with its written form is rewritten to read
    /// back without it. Kept this way: `!!str` (single-quoted when its plain
    /// text reads as another type), a tag its plain text resolves to (plain,
    /// `!!int "12"` → `12`), `!!float` on an integer spelling (written as the
    /// float Go reads by its int rules, `goInt`: `!!float 012` → `10.0`,
    /// `!!float 0x10` → `16.0`) and `!!binary` (written as a string of the
    /// text Go reads from it, `GoYAMLText.binary`). Any other tag that
    /// disagrees with its text is dropped. Every other node stays as
    /// composed. Yams writes an alias as a copy of its anchored value, so a
    /// rewritten anchored scalar's aliases read back the same value.
    private static func keepingTagTypes(_ node: Node) -> Node {
        switch node {
        case var .scalar(scalar):
            let tag = scalar.tag.rawValue
            let str = Tag.Name.str.rawValue
            if tag == Tag.Name.binary.rawValue,
               let data = Data(base64Encoded: scalar.string, options: .ignoreUnknownCharacters) {
                return .scalar(Node.Scalar(GoYAMLText.binary(data), Tag(.str), .doubleQuoted))
            }
            let plainReads = Node(scalar.string).tag.rawValue
            if tag == Tag.Name.float.rawValue, plainReads != tag,
               let number = goInt(scalar.string).map(Double.init) ?? Double(scalar.string),
               Node("\(number)").tag.rawValue == tag {
                scalar.string = "\(number)"
                scalar.style = .plain
                return .scalar(scalar)
            }
            let plain = scalar.style == .plain || scalar.style == .any
            if plain, tag != plainReads, tag == str {
                scalar.style = .singleQuoted
            } else if !plain, tag != str, plainReads == tag {
                scalar.style = .plain
            }
            return .scalar(scalar)
        case var .mapping(map):
            for index in map.indices {
                map[index] = (key: keepingTagTypes(map[index].key), value: keepingTagTypes(map[index].value))
            }
            return .mapping(map)
        case var .sequence(seq):
            for index in seq.indices { seq[index] = keepingTagTypes(seq[index]) }
            return .sequence(seq)
        default:
            return node
        }
    }

    /// An integer spelling as Go yaml.v3 reads it (`resolve`): underscores
    /// dropped, then `strconv.ParseInt` with base 0 — a sign, `0x` / `0o` /
    /// `0b` (either case), a leading `0` octal. Nil when Go would not read
    /// `text` as an int64.
    private static func goInt(_ text: String) -> Int64? {
        var digits = Substring(text.replacingOccurrences(of: "_", with: ""))
        var negative = false
        if let sign = digits.first, sign == "-" || sign == "+" {
            negative = sign == "-"
            digits = digits.dropFirst()
        }
        var radix = 10
        switch digits.prefix(2).lowercased() {
        case "0x": radix = 16
        case "0o": radix = 8
        case "0b": radix = 2
        default: break
        }
        if radix != 10 {
            digits = digits.dropFirst(2)
        } else if digits.count > 1, digits.first == "0" {
            radix = 8
            digits = digits.dropFirst()
        }
        guard let first = digits.first, first != "+", first != "-",
              let magnitude = UInt64(digits, radix: radix) else { return nil }
        if negative {
            return magnitude <= UInt64(Int64.max) + 1 ? Int64(truncatingIfNeeded: 0 &- magnitude) : nil
        }
        return magnitude <= UInt64(Int64.max) ? Int64(magnitude) : nil
    }

    private static func setting(
        _ path: String, at parts: ArraySlice<String>, in map: Node.Mapping, keyPath: String
    ) throws -> Node.Mapping {
        guard let part = parts.first else { return map }
        let name = keyPath.isEmpty ? part : "\(keyPath).\(part)"
        // A merge key, alias or anchor here could supply or share the map:
        // a literal one written in its place would shadow or fork it (Go's
        // `config.ErrAgentPathsShared`). A merge key is one whose tag
        // resolves to `!!merge` (a plain `<<`; a quoted "<<" is a string).
        // Merges are never resolved.
        if map.anchor != nil || map.keys.contains(where: { $0.tag.rawValue == Tag.Name.merge.rawValue }) {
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
