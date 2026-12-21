/// The Settings window's tabs. `AppState.settingsTab` holds the selection so
/// an in-app link can open Settings on a given tab.
package enum SettingsTab: Hashable, Sendable {
    case general, connections, features, meetings, system, mobile, profile
}

/// A section inside a Settings tab that an in-app link can scroll to.
package enum SettingsAnchor: Hashable, Sendable {
    /// Settings → Profile → Instructions.
    case instructions
    /// Settings → Mobile → Always-on host (the Inbox card link
    /// `watchtower-nav://settings/mobile#always-on-host`).
    case alwaysOnHost
}
