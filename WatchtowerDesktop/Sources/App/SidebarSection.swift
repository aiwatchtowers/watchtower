import WatchtowerCore

/// Collapsible, named groups of sidebar destinations. Source of truth for the
/// order and membership of grouped items. Root items (always visible) and tool
/// items live on `SidebarDestination` instead.
enum SidebarSection: String, CaseIterable, Identifiable {
    case today
    case analytics

    var id: String { rawValue }

    /// Render order of the sections.
    static let ordered: [Self] = [.today, .analytics]

    var title: String {
        switch self {
        case .today: "FOCUS"
        case .analytics: "INSIGHTS"
        }
    }

    /// The section's group icon in the folded icon rail (⌘B), where the
    /// section title gives way to one icon that expands its items inline.
    /// Distinct from every item icon so a group never reads as a tab.
    var railIcon: String {
        switch self {
        case .today: "sun.horizon"
        case .analytics: "chart.line.uptrend.xyaxis"
        }
    }

    var items: [SidebarDestination] {
        switch self {
        case .today: [.catchUp]
        case .analytics: [.digests, .people, .memory, .statistics]
        }
    }

    /// Whether the section starts collapsed on first launch. FOCUS holds the
    /// everyday Catch Up (the Inbox moved to the root, Inbox redesign D1)
    /// and starts expanded; INSIGHTS is used less often and starts
    /// collapsed — the owner expands what they need, and their own
    /// choice (persisted in UserDefaults, see `SidebarView.loadCollapsedSections`)
    /// always wins over this default once they've toggled a section.
    var collapsedByDefault: Bool { self != .today }

    /// Splits this section's items into the currently visible ones and the ones
    /// the user has hidden (matched by destination id), preserving declared order.
    func partition(hidden: Set<String>) -> (visible: [SidebarDestination], hidden: [SidebarDestination]) {
        var visible: [SidebarDestination] = []
        var hiddenItems: [SidebarDestination] = []
        for item in items {
            if hidden.contains(item.id) { hiddenItems.append(item) } else { visible.append(item) }
        }
        return (visible, hiddenItems)
    }

    /// The section a destination belongs to, or nil for a root/trailing/tool
    /// item that isn't in any collapsible section.
    static func containing(_ destination: SidebarDestination) -> Self? {
        ordered.first { $0.items.contains(destination) }
    }
}

/// A tab in the menu's Hidden list. One both hidden by hand and removed is
/// `isRemoved`: bringing it back leaves it hidden by hand.
struct HiddenItem: Equatable, Identifiable {
    let destination: SidebarDestination
    let isRemoved: Bool

    var id: String { destination.id }

    /// The module whose tab this is.
    var module: ModuleID? { ModuleTable.rows.first { $0.tab == destination.rawValue }?.id }
}

enum HiddenItems {
    /// Each tab once, in the menu's order. Only a section's tab can be hidden
    /// by hand, and one that its own rule hides (`isShown`) is not listed.
    static func merged(
        userHidden: Set<String>, removed: Set<SidebarDestination>, isShown: (SidebarDestination) -> Bool
    ) -> [HiddenItem] {
        let menu = SidebarDestination.rootItems + SidebarSection.ordered.flatMap(\.items)
            + SidebarDestination.mainTrailingItems + SidebarDestination.toolItems
        return menu.compactMap { tab in
            if removed.contains(tab) { return HiddenItem(destination: tab, isRemoved: true) }
            guard userHidden.contains(tab.id), SidebarSection.containing(tab) != nil, isShown(tab) else { return nil }
            return HiddenItem(destination: tab, isRemoved: false)
        }
    }
}
