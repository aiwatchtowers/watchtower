import Foundation
import Yams

/// The owner's assistant-connector switches in config.yaml, under the
/// row's `configKey` (Go: `config.ClaudeAIConfig`): everything is on by
/// default (ask #236); the owner narrows it in Settings.
package struct AssistantConnectorSwitches: Equatable, Sendable {
    /// `<configKey>.connectors`: false loads no connector at all.
    package var connectors = true
    /// `<configKey>.disabled_connectors`: display names switched off one by one.
    package var disabled: [String] = []
    /// The row's `serverPrefix`, which `serverToken` puts in front of a name.
    package var serverPrefix: String

    package init(connectors: Bool = true, disabled: [String] = [], serverPrefix: String) {
        self.connectors = connectors
        self.disabled = disabled
        self.serverPrefix = serverPrefix
    }

    /// Whether `name` is switched off. Go matches by server token
    /// (`chat.DisabledConnectorTokens`), so a name with the server prefix or
    /// "Connector_A" in the config switch off "Connector A" — matched the same here.
    package func isDisabled(_ name: String) -> Bool {
        let token = token(name)
        return disabled.contains { self.token($0) == token }
    }

    /// The list with `name` switched on or off: on drops every spelling of it,
    /// off adds it unless a spelling is already there. Sorted.
    package func disabling(_ name: String, _ off: Bool) -> [String] {
        let token = token(name)
        var names = disabled.filter { self.token($0) != token || off }
        if off, !isDisabled(name) { names.append(name) }
        return names.sorted()
    }

    private func token(_ name: String) -> String { Self.serverToken(name, prefix: serverPrefix) }

    /// Go's `connectorpolicy.ServerToken(connectorServerName(name))`: the
    /// server `prefix`, each rune outside [A-Za-z0-9_-] as "_", runs of
    /// "_" folded, edge "_" trimmed (pinned by `TestServerToken_Mapping`).
    package static func serverToken(_ name: String, prefix: String) -> String {
        let trimmed = name.trimmingCharacters(in: .whitespacesAndNewlines)
        let server = trimmed.hasPrefix(prefix) ? trimmed : prefix + trimmed
        var token = String(server.unicodeScalars.map { scalar -> Character in
            switch scalar {
            case "a"..."z", "A"..."Z", "0"..."9", "_", "-": return Character(scalar)
            default: return "_"
            }
        })
        while token.contains("__") { token = token.replacingOccurrences(of: "__", with: "_") }
        return token.trimmingCharacters(in: CharacterSet(charactersIn: "_"))
    }

    /// The switches under `copy.configKey` in the config file at `path`;
    /// the defaults when the file or the keys are missing. Values are read
    /// as Go's weak decoding reads them; one it can't load throws, naming the
    /// key. Go's loader reads `disabled_connectors` as a list or as one
    /// comma-separated string — both are read here too.
    package static func read(configPath path: String, copy: AssistantConnectorsCopy) throws -> Self {
        let defaults = Self(serverPrefix: copy.serverPrefix)
        let key = copy.configKey
        guard let data = FileManager.default.contents(atPath: path) else {
            if FileManager.default.fileExists(atPath: path) { throw failure("config.yaml can't be read") }
            return defaults
        }
        guard let text = String(data: data, encoding: .utf8) else { throw failure("config.yaml is not UTF-8 text") }
        let loaded: Any?
        do {
            loaded = try Yams.load(yaml: text)
        } catch {
            throw failure("config.yaml is not valid YAML: \(error)")
        }
        // An empty document is an empty config, as Go reads it.
        guard let loaded, !(loaded is NSNull) else { return defaults }
        guard let yaml = loaded as? [String: Any] else { throw failure("config.yaml is not a YAML mapping") }
        var section: [String: Any]? = yaml
        var path: [String] = []
        for part in key.split(separator: ".").map(String.init) {
            path.append(part)
            section = try section.flatMap { try mapping($0[part], key: path.joined(separator: ".")) }
        }
        guard let section else { return defaults }
        var switches = defaults
        if let raw = section["connectors"], !(raw is NSNull) {
            switches.connectors = try weakBool(raw, key: key)
        }
        switch section["disabled_connectors"] {
        case nil, is NSNull:
            break
        case let csv as String:
            switches.disabled = normalized(csv.components(separatedBy: ","))
        case let list as [Any]:
            switches.disabled = normalized(try list.map { item in
                guard let name = scalarText(item) else {
                    throw failure("\(key).disabled_connectors in config.yaml holds a non-name entry")
                }
                return name
            })
        case let scalar?:
            // Go's weak decoding reads a lone scalar as a one-name list.
            guard let name = scalarText(scalar) else {
                throw failure("\(key).disabled_connectors in config.yaml is not a list of names")
            }
            switches.disabled = normalized([name])
        }
        return switches
    }

    /// viper decodes weakly (`WeaklyTypedInput`): a number is true unless
    /// 0, "" is false, another string is read by Go's `strconv.ParseBool`;
    /// anything else fails Go's load.
    private static func weakBool(_ value: Any, key: String) throws -> Bool {
        switch value {
        case let bool as Bool: return bool
        case let int as Int: return int != 0
        case let double as Double: return double != 0
        case let text as String where ["1", "t", "T", "TRUE", "true", "True"].contains(text): return true
        case let text as String where ["", "0", "f", "F", "FALSE", "false", "False"].contains(text): return false
        default: throw failure("\(key).connectors in config.yaml is not true or false")
        }
    }

    private static func scalarText(_ value: Any) -> String? {
        switch value {
        case is String, is Int, is Double, is Bool: return String(describing: value)
        default: return nil
        }
    }

    /// nil when absent; a present non-mapping throws.
    private static func mapping(_ value: Any?, key: String) throws -> [String: Any]? {
        guard let value, !(value is NSNull) else { return nil }
        guard let map = value as? [String: Any] else { throw failure("\(key) in config.yaml is not a mapping") }
        return map
    }

    private static func failure(_ message: String) -> AssistantConnectorsReadError {
        AssistantConnectorsReadError(message: message)
    }

    /// Trimmed, non-empty, first spelling kept — as `config set` stores them.
    private static func normalized(_ names: [String]) -> [String] {
        var out: [String] = []
        for name in names.map({ $0.trimmingCharacters(in: .whitespacesAndNewlines) }) where !name.isEmpty && !out.contains(name) {
            out.append(name)
        }
        return out
    }
}
