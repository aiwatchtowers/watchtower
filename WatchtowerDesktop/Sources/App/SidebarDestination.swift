import SwiftUI
import WatchtowerCore

/// `briefings`, `dayPlan`, `ideas` and `tracks` were destinations until the
/// one Inbox (C1); `search` and `boards` until the Connections tab (#899:
/// Search is gone, the boards are in Connections → Jira); `workload`,
/// `blockers`, `projectMap` and `releases` until the EXECUTION section was
/// dropped. A stored raw value of theirs decodes to nil (a
/// `sidebar.hiddenItems` entry is ignored), and a `watchtower-nav://` link
/// naming one of the first four opens the matching legacy entry of the
/// Inbox's root (`InboxRoute.aliasHosts`); the others are not links.
enum SidebarDestination: String, CaseIterable, Identifiable {
    case home
    case chat
    case catchUp
    case inbox
    case calendar
    case targets
    // The raw value is persisted (`sidebar.hiddenItems`, the tab id), so the
    // Workbench rename keeps its bytes (spec 2026-10-02 A9).
    case workbench = "projects"
    case automations
    case digests
    case people
    case memory
    case statistics
    case connections
    case usage
    case mcpServer
    case notifications

    var id: String { rawValue }

    var title: String {
        switch self {
        case .home: "Home"
        case .chat: "Chats"
        case .catchUp: "Catch Up"
        case .inbox: "Inbox"
        case .calendar: "Meetings"
        case .targets: "Targets"
        case .workbench: "Workbench"
        case .automations: "Automations"
        case .digests: "Digests"
        case .people: "People"
        case .memory: "Memory"
        case .statistics: "Statistics"
        case .connections: "Connections"
        case .usage: "Usage"
        case .mcpServer: "MCP Server"
        case .notifications: "Notifications"
        }
    }

    var icon: String {
        switch self {
        case .home: "house"
        case .chat: "bubble.left.and.bubble.right"
        case .catchUp: "tray.and.arrow.down"
        case .inbox: "tray"
        case .calendar: "calendar"
        case .targets: "scope"
        case .workbench: "folder.badge.gearshape"
        case .automations: "gearshape.2"
        case .digests: "doc.text.magnifyingglass"
        case .people: "person.2"
        case .memory: "archivebox"
        case .statistics: "chart.bar.xaxis"
        case .connections: "powerplug"
        case .usage: "chart.bar"
        case .mcpServer: "terminal"
        case .notifications: "bell"
        }
    }

    /// Always-visible items rendered above the collapsible sections, Home
    /// first and the Inbox right under it (Inbox redesign D1, ask #1882; it
    /// was in FOCUS before). Automations follows Workbench (hidden with its
    /// feature off). Meetings (`calendar`) sits right under them (board #206;
    /// it was in FOCUS before too). A root item has no hide menu, so a
    /// `sidebar.hiddenItems` entry left from hiding the Inbox or Meetings in
    /// FOCUS is ignored and the tab shows again. Tracks left the root with
    /// the one Inbox (C1): its cards are the Inbox root's Track my threads
    /// entry (inbox builder B).
    static var rootItems: [Self] {
        [.home, .inbox, .targets, .workbench, .automations, .calendar]
    }

    /// Always-visible items rendered below the collapsible sections, as the last
    /// entries of the main menu (above the TOOLS separator). AI Chat anchors here.
    static var mainTrailingItems: [Self] {
        [.chat]
    }

    /// Tool items (shown below the separator). Notifications is last, after
    /// MCP Server (notifications plan, deviation 1), and has no feature gate.
    static var toolItems: [Self] {
        [.connections, .usage, .mcpServer, .notifications]
    }
}

/// What the modules say about their tabs (`AppState.moduleTabs`): a tab that
/// is not listed follows its feature and source rules.
struct ModuleTabs: Equatable {
    enum Mode { case shown, hidden }
    var modes: [SidebarDestination: Mode] = [:]
    static let none = Self()

    /// The tabs of removed modules, but for those something still needs.
    var hidden: Set<SidebarDestination> { Set(modes.filter { $0.value == .hidden }.keys) }
}

extension SidebarDestination {
    /// Feature ids that keep this tab visible; visible iff ANY is enabled.
    /// nil = no feature gate (core tabs, and tabs with no single owning
    /// feature — e.g. `.inbox`, which stays reachable even with the
    /// secretary-inbox feature off so its banner and existing situations
    /// remain visible). Catch-Up shows a recap built from Attention
    /// detection or from the digests, so any of the three keeps it.
    var requiredFeatures: [String]? {
        switch self {
        case .catchUp: ["secretary-inbox", "slack-digests", "stream-digests"]
        case .digests: ["slack-digests", "stream-digests", "ideas"]
        case .memory: ["memory"]
        case .people: ["people-cards"]
        default: nil
        }
    }

    /// Sources this tab needs to have anything to show; visible iff ANY is
    /// connected. nil = no source gate.
    var requiredSources: [SidebarSource]? {
        switch self {
        // Catch-Up also surfaces tracker mentions and meeting items. The
        // Inbox has no source gate: it also holds the briefings, day plans,
        // tracks and ideas (C1), whose own tabs never had one. With Slack
        // Live only, Catch-Up and Statistics stay and show
        // `Readiness.needsFullSlack` (screens spec §2.2, ask #1315).
        case .catchUp: [.messages, .slackLive, .jira, .linear, .calendar]
        case .statistics: [.messages, .slackLive]
        default: nil
        }
    }

    /// Whether this tab should render: what its module says, else its feature
    /// rule (`requiredFeatures` against the disabled ids) AND its source rule
    /// (`requiredSources` against what is connected).
    func isVisible(disabledFeatures: Set<String>, connected: ConnectedSources, modules: ModuleTabs) -> Bool {
        if let mode = modules.modes[self] { return mode == .shown }
        return SidebarVisibility.isVisible(
            requiredFeatures: requiredFeatures,
            requiredSources: requiredSources,
            disabledFeatures: disabledFeatures,
            connected: connected
        )
    }

    /// Without the modules, for `AppState.visibleHelpScreenIDs`; quiet start
    /// Task 12e passes them there and removes this.
    func isVisible(disabledFeatures: Set<String>, connected: ConnectedSources) -> Bool {
        isVisible(disabledFeatures: disabledFeatures, connected: connected, modules: .none)
    }

    /// The destination navigation should fall back to when `current` is no
    /// longer visible (its feature was just turned off, its source is gone,
    /// its module was removed, or a persisted selection from a previous launch points at a now-hidden
    /// tab), or nil when `current` is still visible and no fallback is
    /// needed: always Home, which has no feature or source gate, so it shows
    /// on every install. Pure — no AppState dependency — so the selection
    /// owner can call it both on a live change and once at appear.
    static func fallbackDestination(
        current: SidebarDestination,
        disabled: Set<String>,
        connected: ConnectedSources,
        modules: ModuleTabs
    ) -> SidebarDestination? {
        current.isVisible(disabledFeatures: disabled, connected: connected, modules: modules) ? nil : .home
    }
}
