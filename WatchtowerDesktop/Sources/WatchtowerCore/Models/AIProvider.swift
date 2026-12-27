import Foundation

/// The chat's AI provider: an `ai.provider` / `preferred_provider` value,
/// one of the agent registry's LLM rows (`AgentRegistry.llmRows`). Mirrors
/// Go's provider ids; Swift names no provider, every value comes from the
/// registry (plan Task 10).
package struct AIProvider: RawRepresentable, Hashable, Identifiable, Sendable {
    package let rawValue: String

    /// The provider of an LLM row of the registry; nil for any other value.
    package init?(rawValue: String) {
        guard AgentRegistry.shared.llmRows.contains(where: { $0.id == rawValue }) else { return nil }
        self.rawValue = rawValue
    }

    /// The provider of a registry id, unchecked: an id no LLM row has is an
    /// unknown provider (no LLM row has it), kept as itself (spec P1).
    package init(registryID: String) {
        rawValue = registryID
    }

    package var id: String { rawValue }

    /// What a turn pinned to an id no LLM row has says when it is refused
    /// (the wording of `AgentKind.unknownLabel`).
    package static func unknownLabel(_ id: String) -> String { "unknown provider \(id)" }

    /// Every LLM row's provider, in the registry's order.
    package static var allCases: [Self] {
        AgentRegistry.shared.llmRows.map { Self(registryID: $0.id) }
    }

    /// The registry's primary provider (`primary_provider`, else the first
    /// LLM row): the provider a chat runs when nothing names one, whatever
    /// the owner configured.
    package static var primary: Self {
        Self(registryID: AgentRegistry.shared.primaryProvider)
    }

    /// The chat provider for a config.yaml `ai.provider` value: unset or
    /// empty is the registry's primary provider (config-independent, so a
    /// cleared `ai.provider` never keeps a stale configured value); any other
    /// value is kept as is, an unknown one included (shown as unknown, never
    /// silently another provider — spec P1).
    package static func fromConfig(_ value: String?) -> Self {
        guard let value, !value.isEmpty else { return primary }
        return Self(registryID: value)
    }

    /// The provider's name from the Go catalog (A7b).
    @MainActor package var displayName: String { AIModelCatalog.shared.displayName(rawValue) }

    /// The providers the chat's menu offers: the catalog's, in its order
    /// (`AIProviderTests` pins the registry's providers to the catalog's
    /// ids); only `current` before the first read, so no Swift list stands
    /// in for it.
    @MainActor package static func offered(by catalog: AIModelCatalog, current: Self) -> [Self] {
        let listed = catalog.providerIDs.compactMap(Self.init(rawValue:))
        return listed.isEmpty ? [current] : listed
    }
}
