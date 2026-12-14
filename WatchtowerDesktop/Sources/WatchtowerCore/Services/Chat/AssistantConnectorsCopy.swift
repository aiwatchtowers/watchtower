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

    package init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: AnyKey.self)
        title = c.value("title", "")
        footer = c.value("footer", "")
        empty = c.value("empty", "")
        off = c.value("off", "")
        connectLabel = c.value("connect_label", "")
        connectURL = URL(string: c.value("connect_url", ""))
        listError = c.value("list_error", "")
        switchesError = c.value("switches_error", "")
        configKey = c.value("config_key", "")
        serverPrefix = c.value("server_prefix", "")
    }

    /// The copy of the first row with assistant connectors that carries it;
    /// nil when no harness has them (no section).
    package static func current(_ registry: AgentRegistry = .shared) -> Self? {
        registry.rows.first { $0.caps.assistantConnectors && $0.connectors != nil }?.connectors
    }
}
