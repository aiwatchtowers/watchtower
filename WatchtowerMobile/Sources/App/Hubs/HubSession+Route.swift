import WatchtowerSync

extension HubSession {
    /// The transport a route talks over.
    nonisolated static func transportKind(of route: HubRoute) -> TransportKind {
        route.cloudKitScope != nil ? .cloudKit : .relay
    }
}
