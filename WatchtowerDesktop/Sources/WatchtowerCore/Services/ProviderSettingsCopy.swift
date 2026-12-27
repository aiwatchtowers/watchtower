@MainActor
package enum ProviderSettingsCopy {
    package static let light = "Light model"
    package static let strong = "Strong model"
    package static let defaultModel = "Provider default"
    package static let workers = "Workers"
    package static let server = "Local provider"
    package static let defaultServerURL = "http://localhost:11434"
    package static let localExplanation = "Any OpenAI-compatible server: Ollama, LM Studio, vLLM. Reserve is unavailable for local providers. "
        + "Its address is Local server, under On This Mac Only."
    package static let autoDetect = "Auto-detect"
    package static func path(_ id: String) -> String { path(named: ProviderConnection.name(id)) }
    /// The CLI path label of an agent known by its display name.
    package static func path(named name: String) -> String { name + " CLI path" }
    package static func provider(_ id: String, allowed: Bool) -> String {
        ProviderConnection.name(id) + (allowed ? "" : " (not allowed)")
    }
    /// The preferred-provider picker's ids: the catalog's (A7b), those the
    /// policy forbids left out but the current choice, which is always
    /// listed (before the first read it is the only one).
    package static func preferredChoices(
        catalogIDs: [String], preferred: String, allowed: (String) -> Bool
    ) -> [String] {
        let listed = catalogIDs.filter { allowed($0) || $0 == preferred }
        return listed.contains(preferred) ? listed : listed + [preferred]
    }
    package static func catalogError(_ error: String) -> String { "Model list unavailable: " + error }
    /// A saved reserve that no longer pairs with the preferred provider
    /// (`ConfigService.staleReserve`): the fallback is off until it is
    /// cleared or another reserve is picked.
    package static func staleReserve(_ id: String) -> String {
        "Reserve \(ProviderConnection.name(id)) no longer pairs with the preferred provider, so automatic switching is off."
    }
    package static let clearReserve = "Clear"
    /// An executable path the config holds but cannot be read
    /// (`ConfigService.agentPathError`): shown instead of Auto-detect.
    package static func unreadablePath(_ reason: String) -> String {
        "Can't read this path from config.yaml: \(reason). Fix the file; saving this field fails until then."
    }
}
