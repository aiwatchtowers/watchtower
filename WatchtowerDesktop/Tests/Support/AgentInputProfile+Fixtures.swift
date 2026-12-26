import WatchtowerCore

/// The bundled registry's composer profiles, by the names the tests used
/// before the registry.
extension AgentInputProfile {
    package static var claude: Self { .for(.claude) }
    package static var codex: Self { .for(.codex) }
}
