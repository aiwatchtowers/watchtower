import Foundation

/// The assistant-connectors section's text and keys, from the registry row
/// of the harness whose caps carry `assistant_connectors` (Go
/// `harness.ConnectorsCopy`, the row's `connectors`): Swift names no harness.
package struct AssistantConnectorsCopy: Decodable, Equatable, Sendable {
    package var title: String
    package var footer: String
    /// No connector listed yet.
    package var empty: String
    /// The list says the tools are off and gives no reason.
    package var off: String
    /// The link beside a connector that is not connected.
    package var connectLabel: String
    package var connectURL: URL?
    /// Lead the line when the list or the switches can't be read.
    package var listError: String
    package var switchesError: String
    /// The config section of the switches (`<configKey>.connectors`,
    /// `<configKey>.disabled_connectors`).
    package var configKey: String
    /// The prefix a connector's server name carries before its display name.
    package var serverPrefix: String

    /// Every key is required (a row with a partial copy has none: no
    /// section). A config key that is empty or has an empty part is refused,
    /// so the switches are never read or written at the YAML root.
    package init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: AnyKey.self)
        func text(_ key: String) throws -> String { try c.decode(String.self, forKey: AnyKey(key)) }
        title = try text("title")
        footer = try text("footer")
        empty = try text("empty")
        off = try text("off")
        connectLabel = try text("connect_label")
        connectURL = URL(string: try text("connect_url"))
        listError = try text("list_error")
        switchesError = try text("switches_error")
        configKey = try text("config_key")
        serverPrefix = try text("server_prefix")
        guard !configKey.split(separator: ".", omittingEmptySubsequences: false).contains(where: \.isEmpty) else {
            throw DecodingError.dataCorruptedError(forKey: AnyKey("config_key"), in: c,
                                                   debugDescription: "not a config key: \(configKey)")
        }
    }

    /// The copy of the first row with assistant connectors that carries it;
    /// nil when no harness has them (no section).
    package static func current(_ registry: AgentRegistry = .shared) -> Self? {
        registry.rows.first { $0.caps.assistantConnectors && $0.connectors != nil }?.connectors
    }
}
