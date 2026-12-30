import SwiftUI
import GRDB
import WatchtowerCore

struct SidebarView: View {
    @Binding var selection: SidebarDestination
    /// The folded icon rail (⌘B) instead of the full menu: the same items,
    /// counts and visibility rules, drawn as icons with dot badges, and each
    /// section folded into one group icon (see `railBody`).
    let compact: Bool
    /// Where the folds and the tabs hidden by hand are kept.
    private let defaults: UserDefaults
    @Environment(AppState.self) private var appState

    /// Per-section collapsed flag — the one state both the menu and the icon
    /// rail draw, so folding a section in either shows it folded in the other.
    /// Held in @State so toggling re-renders the view; seeded from UserDefaults
    /// (persisted across launches) on first appearance.
    @State private var collapsedSections: [String: Bool]

    /// The fold of the menu's Hidden list, kept as the sections' folds are.
    @State private var isHiddenListCollapsed: Bool

    /// Destination ids the owner has hidden by hand.
    /// Held in @State so hide/show re-renders; persisted to UserDefaults.
    @State private var hiddenItems: Set<String>

    /// The last selection a mounted sidebar saw, for this process only: nil
    /// until the first appearance, so a cold launch never counts as
    /// navigation (see `selectionChangedWhileOffScreen`).
    private static var lastSeenSelection: SidebarDestination?

    /// Shows the full next-meeting card (with Join) from the rail's compact chip.
    @State private var showsMeetingPopover = false

    /// DB-derived connection check for the "connect" badge on the Calendar
    /// item — reuses `GoogleConnectFlow.shared.calendar` (wired to a dbPool
    /// by `AppState.initGoogleAccounts`) rather than a locally-constructed
    /// `GoogleAuthService()`, which would have no DB access. Re-checked on
    /// every selection change so the badge clears right after the user
    /// connects from any screen.
    private let googleAuth = GoogleConnectFlow.shared.calendar

    init(selection: Binding<SidebarDestination>, compact: Bool = false, defaults: UserDefaults = .standard) {
        _selection = selection
        self.compact = compact
        self.defaults = defaults
        _collapsedSections = State(initialValue: Self.loadCollapsedSections(from: defaults))
        _isHiddenListCollapsed = State(initialValue: defaults.object(forKey: Self.hiddenListKey) as? Bool ?? true)
        _hiddenItems = State(initialValue: Set(defaults.stringArray(forKey: Self.hiddenItemsKey) ?? []))
    }

    static let hiddenListKey = "sidebar.hidden.collapsed"

    static func storageKey(_ section: SidebarSection) -> String {
        "sidebar.section.\(section.id).collapsed"
    }

    /// Every ordered section's collapsed flag: the stored one, else the
    /// section's default. The rail's former accordion key
    /// (`sidebar.rail.expandedSection`) is no longer read.
    static func loadCollapsedSections(from defaults: UserDefaults = .standard) -> [String: Bool] {
        var result: [String: Bool] = [:]
        for section in SidebarSection.ordered {
            result[section.id] = defaults.object(forKey: storageKey(section)) as? Bool
                ?? section.collapsedByDefault
        }
        return result
    }

    private static let hiddenItemsKey = "sidebar.hiddenItems"

    private func setHidden(_ item: SidebarDestination, _ hidden: Bool) {
        let updated = hidden ? hiddenItems.union([item.id]) : hiddenItems.subtracting([item.id])
        hiddenItems = updated
        defaults.set(Array(updated), forKey: Self.hiddenItemsKey)
    }

    /// The menu's Hidden list. A removed module whose tab still shows
    /// (`AppState.moduleTabs`) is not in it.
    private var hiddenList: [HiddenItem] {
        let removed = appState.moduleTabs.modes.filter { $0.value == .hidden }.keys
        return HiddenItems.merged(userHidden: hiddenItems, removed: Set(removed), isShown: isShown)
    }

    /// Feature ids currently disabled — read fresh on every render so a live
    /// Feature Manager change (or the initial load) hides/reveals tabs
    /// without a separate observation wire-up.
    private var disabledFeatures: Set<String> { appState.featureVisibility.disabledFeatureIDs }
    /// Connected sources, the second visibility axis — same read-fresh rule.
    private var connectedSources: ConnectedSources { appState.featureVisibility.connectedSources }

    /// Both visibility axes for `item` (`SidebarDestination.isVisible`).
    private func isShown(_ item: SidebarDestination) -> Bool {
        item.isVisible(disabledFeatures: disabledFeatures, connected: connectedSources, modules: appState.moduleTabs)
    }

    private var counts: SidebarCountsViewModel? { appState.sidebarCountsViewModel }
    private var unreadDigestCount: Int { counts?.unreadDigestCount ?? 0 }
    /// The Digests badge: Slack + stream + decision unread, matching the
    /// Digests tab header (see `SidebarCountsViewModel.digestsBadgeCount`).
    private var digestsBadgeCount: Int { counts?.digestsBadgeCount ?? 0 }
    private var recommendationCount: Int { counts?.recommendationCount ?? 0 }
    private var activeTaskCount: Int { counts?.activeTaskCount ?? 0 }
    private var overdueTaskCount: Int { counts?.overdueTaskCount ?? 0 }
    private var inboxStripCount: Int { counts?.inboxStripCount ?? 0 }
    private var memoryDisputedCount: Int { counts?.memoryDisputedCount ?? 0 }
    private var catchUpTotalCount: Int { counts?.catchUpTotalCount ?? 0 }

    var body: some View {
        Group {
            if compact { railBody } else { menuBody }
        }
        .padding(.vertical, 8)
        .padding(.horizontal, compact ? 6 : 8)
        .frame(maxHeight: .infinity)
        .background(Color(nsColor: .windowBackgroundColor))
        .onAppear {
            googleAuth.checkStatus()
            if Self.selectionChangedWhileOffScreen(selection, lastSeen: Self.lastSeenSelection) {
                expandSectionContainingSelection()
            }
            Self.lastSeenSelection = selection
        }
        .onDisappear { Self.lastSeenSelection = selection }
        .onChange(of: selection) { _, new in
            googleAuth.checkStatus()
            // The Connections badge reads the accounts: a token may have
            // expired in the daemon since the last read. At most once a
            // minute; the Connections tab re-reads on its own appear.
            if new != .connections { appState.refreshConnectionAccountsIfStale() }
            expandSectionContainingSelection()
            Self.lastSeenSelection = new
        }
    }

    private var menuBody: some View {
        VStack(alignment: .leading, spacing: 2) {
            FitsContentLayout {
                ScrollView {
                    VStack(alignment: .leading, spacing: Spacing.tight) {
                        ForEach(SidebarDestination.rootItems.filter(isShown)) { item in
                            sidebarButton(item)
                        }

                        ForEach(SidebarSection.ordered.filter { !visibleItems(in: $0).isEmpty }) { section in
                            sectionView(section)
                        }

                        hiddenListView
                    }
                }
                .scrollBounceBehavior(.basedOnSize)
            }
            // Before the Spacer below: it scrolls only when there is no room left.
            .layoutPriority(1)

            ForEach(SidebarDestination.mainTrailingItems.filter(isShown)) { item in
                sidebarButton(item)
            }

            Spacer()

            SidebarConnectRow()

            // Tools section
            VStack(alignment: .leading, spacing: 2) {
                Text("TOOLS")
                    .sidebarSectionLabel()
                    .padding(.horizontal, 12)
                    .padding(.bottom, 2)

                ForEach(SidebarDestination.toolItems.filter(isShown)) { item in
                    sidebarButton(item)
                }
            }

            // Next calendar event
            if let calVM = appState.calendarViewModel, let nextEvt = calVM.nextEvent {
                SidebarNextMeetingCard(event: nextEvt, center: appState.meetingRecorderCenter)
            }

            // Update available indicator
            if appState.updateService.isUpdateAvailable {
                Button {
                    // The Software Update window: notes, download progress, install.
                    _ = appState.updateService.presentUpdateWindow?()
                } label: {
                    HStack(spacing: 6) {
                        Image(systemName: "arrow.down.circle.fill")
                            .foregroundStyle(.blue)
                        Text("Update Available")
                            .font(.caption)
                            .foregroundStyle(.primary)
                    }
                    .padding(.horizontal, 10)
                    .padding(.vertical, 6)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .background(.blue.opacity(0.1), in: RoundedRectangle(cornerRadius: 6))
                }
                .buttonStyle(.plain)
            }
        }
    }

    /// Expands `selection`'s section, or the Hidden list that holds it, if it's
    /// currently collapsed. Called only when the selection changes — navigating to a tab tucked inside a folded
    /// section, also while the sidebar was off screen (a notification routed
    /// with the window closed) — never on a cold launch, a reopen on the same
    /// tab or a ⌘B fold, so the owner's own folds stand; a folded section
    /// holding the selection is tinted instead (the menu's header label, the
    /// rail's group icon). Not persisted: a relaunch shows the owner's folds.
    private func expandSectionContainingSelection() {
        if hiddenList.contains(where: { $0.destination == selection }) {
            isHiddenListCollapsed = false
        } else if let expanded = Self.expandingSection(for: selection, in: collapsedSections) {
            collapsedSections = expanded
        }
    }

    // MARK: - Main Sidebar Button

    private func sidebarButton(_ item: SidebarDestination) -> some View {
        sidebarButton(item) { select(item) }
    }

    private func sidebarButton(_ item: SidebarDestination, action: @escaping () -> Void) -> some View {
        let isSelected = selection == item
        return Button(action: action) {
            HStack(spacing: 8) {
                Image(systemName: item.icon)
                    .frame(width: 20)
                    .foregroundStyle(isSelected ? .white : .secondary)
                // One line always: on a narrow sidebar a long title next to a
                // wide badge shrinks a little instead of breaking mid-word.
                Text(item.title)
                    .foregroundStyle(isSelected ? .white : .primary)
                    .lineLimit(1)
                    .minimumScaleFactor(0.8)
                    .layoutPriority(1)
                Spacer(minLength: 4)
                badgeCount(for: item)
                    .fixedSize()
            }
            .padding(.horizontal, 10)
            .padding(.vertical, 6)
            .background(
                isSelected
                    ? Color.accentColor
                    : Color.clear,
                in: RoundedRectangle(cornerRadius: 6)
            )
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        // A short window scrolls the menu; it never shrinks a title.
        .fixedSize(horizontal: false, vertical: true)
    }

    /// Connections always opens on its overview (`openConnections()`).
    private func select(_ item: SidebarDestination) {
        if item == .connections {
            appState.openConnections()
        } else {
            selection = item
        }
    }

    @ViewBuilder
    private func badgeCount(for item: SidebarDestination) -> some View {
        let count = self.count(for: item)
        if count > 0 {
            capsuleBadge(count, color: Self.badgeColor(for: item, overdue: overdueTaskCount > 0))
        }
    }

    @ViewBuilder
    private func capsuleBadge(_ count: Int, color: Color) -> some View {
        Text("\(count)")
            .font(.caption2)
            .fontWeight(.semibold)
            .foregroundStyle(.white)
            .padding(.horizontal, 5)
            .padding(.vertical, 1)
            .background(color, in: Capsule())
    }

    /// The numeric badge value for a single destination (0 = no badge).
    /// Shared by the per-item badge and the collapsed-section aggregate badge.
    private func count(for item: SidebarDestination) -> Int {
        switch item {
        case .catchUp: catchUpTotalCount
        case .inbox: inboxStripCount
        case .targets: overdueTaskCount > 0 ? overdueTaskCount : activeTaskCount
        case .workbench: appState.workbenchesViewModel?.badgeCount ?? 0
        // Polled by its own view model: the daemon writes these rows from
        // another process, which the counts VM's observation never sees.
        case .automations: appState.automationsViewModel?.badgeCount ?? 0
        case .digests: digestsBadgeCount
        case .memory: memoryDisputedCount
        case .statistics: recommendationCount
        // Services that need the owner (an expired token, a sync error).
        case .connections: appState.connectionsAttentionCount
        default: 0
        }
    }

    /// A section's items after BOTH filters: the user's own hide choices and
    /// feature-gated visibility. Static and pure — the badge math below is
    /// otherwise only reachable through an `@Environment`-backed view
    /// instance, which a test cannot construct (see SidebarSectionTests).
    static func visibleItems(
        in section: SidebarSection,
        hidden: Set<String>,
        disabledFeatures: Set<String>,
        connected: ConnectedSources,
        modules: ModuleTabs
    ) -> [SidebarDestination] {
        section.partition(hidden: hidden).visible
            .filter { $0.isVisible(disabledFeatures: disabledFeatures, connected: connected, modules: modules) }
    }

    /// Sum of badge counts for a section's VISIBLE items (drives the collapsed-header
    /// badge). Hidden items are excluded — hiding an item also silences its noise —
    /// and so are feature-disabled ones, for the same reason: a collapsed section
    /// must not promise a count the expanded list won't actually show.
    static func sectionBadgeCount(
        in section: SidebarSection,
        hidden: Set<String>,
        disabledFeatures: Set<String>,
        connected: ConnectedSources,
        modules: ModuleTabs,
        count: (SidebarDestination) -> Int
    ) -> Int {
        visibleItems(in: section, hidden: hidden, disabledFeatures: disabledFeatures, connected: connected, modules: modules)
            .reduce(0) { $0 + count($1) }
    }

    private func visibleItems(in section: SidebarSection) -> [SidebarDestination] {
        Self.visibleItems(
            in: section, hidden: hiddenItems, disabledFeatures: disabledFeatures, connected: connectedSources,
            modules: appState.moduleTabs
        )
    }

    private func sectionBadgeCount(_ section: SidebarSection) -> Int {
        Self.sectionBadgeCount(
            in: section,
            hidden: hiddenItems,
            disabledFeatures: disabledFeatures,
            connected: connectedSources,
            modules: appState.moduleTabs,
            count: count(for:)
        )
    }

    /// Color of the collapsed-header badge: red if any visible child is a red source
    /// (digests/statistics/catch-up), otherwise blue. The Inbox is not
    /// one: its badge counts the action strip, and the high-priority inbox_items
    /// that used to turn it red are no longer shown on that tab.
    private func sectionBadgeColor(_ section: SidebarSection) -> Color {
        let visible = visibleItems(in: section)
        if visible.contains(.digests), digestsBadgeCount > 0 { return .red }
        if visible.contains(.statistics), recommendationCount > 0 { return .red }
        if visible.contains(.catchUp), catchUpTotalCount > 0 { return .red }
        return .blue
    }

    /// A collapsed-sections map with `destination`'s section expanded, or nil
    /// when there's nothing to do (the destination has no section, or its
    /// section is already expanded) — so navigating to a tab tucked inside a
    /// collapsed section shows the selection instead of hiding it behind a
    /// closed header. Pure, for the same testability reason as
    /// `sectionBadgeCount` above.
    static func expandingSection(
        for destination: SidebarDestination,
        in collapsed: [String: Bool]
    ) -> [String: Bool]? {
        guard let section = SidebarSection.containing(destination), collapsed[section.id] == true else {
            return nil
        }
        var updated = collapsed
        updated[section.id] = false
        return updated
    }

    /// The collapsed-sections map after clicking `section`'s header (menu) or
    /// group icon (rail): only that section flips, the others keep their state.
    static func togglingSection(_ section: SidebarSection, in collapsed: [String: Bool]) -> [String: Bool] {
        var updated = collapsed
        updated[section.id] = !(collapsed[section.id] ?? section.collapsedByDefault)
        return updated
    }

    /// The owner's toggle of `section` in either mode, its new flag written
    /// to `defaults` so it survives a relaunch. Only the owner's toggles are
    /// written — navigation's expand (`expandingSection`) never is.
    static func toggledSection(
        _ section: SidebarSection, in collapsed: [String: Bool], persistingTo defaults: UserDefaults = .standard
    ) -> [String: Bool] {
        let updated = togglingSection(section, in: collapsed)
        defaults.set(updated[section.id], forKey: storageKey(section))
        return updated
    }

    /// Whether the sidebar appears on a selection that changed while it was
    /// off screen — a notification, link or shortcut routed while the window
    /// was closed — which counts as navigation. `lastSeen` is nil on a cold
    /// launch: the persisted folds stand.
    static func selectionChangedWhileOffScreen(
        _ selection: SidebarDestination, lastSeen: SidebarDestination?
    ) -> Bool {
        guard let lastSeen else { return false }
        return lastSeen != selection
    }

    private func isCollapsed(_ section: SidebarSection) -> Bool {
        collapsedSections[section.id] ?? section.collapsedByDefault
    }

    private func toggleSection(_ section: SidebarSection) {
        collapsedSections = Self.toggledSection(section, in: collapsedSections, persistingTo: defaults)
    }

    @ViewBuilder
    private func sectionView(_ section: SidebarSection) -> some View {
        let collapsed = isCollapsed(section)
        let items = visibleItems(in: section)
        VStack(alignment: .leading, spacing: 2) {
            foldHeader(section.title, collapsed: collapsed, holdsSelection: items.contains(selection)) {
                toggleSection(section)
            } badge: {
                let badge = sectionBadgeCount(section)
                if collapsed, badge > 0 {
                    capsuleBadge(badge, color: sectionBadgeColor(section))
                }
            }

            if !collapsed {
                ForEach(items) { item in
                    sidebarButton(item)
                        .contextMenu { hideButton(item) }
                }
            }
        }
    }

    /// The clickable label of a section or of the Hidden list.
    private func foldHeader(
        _ title: String,
        collapsed: Bool,
        holdsSelection: Bool,
        toggle: @escaping () -> Void,
        @ViewBuilder badge: () -> some View
    ) -> some View {
        Button {
            withAnimation(.easeInOut(duration: 0.15), toggle)
        } label: {
            HStack(spacing: Spacing.small) {
                Image(systemName: collapsed ? "chevron.right" : "chevron.down")
                    .font(.system(size: IconSize.chevron, weight: .semibold))
                    .foregroundStyle(.tertiary)
                    .frame(width: 12)
                // A folded list holding the selection keeps an accent tint,
                // so the current tab is never invisible.
                Text(title)
                    .sidebarSectionLabel(highlighted: collapsed && holdsSelection)
                Spacer()
                badge()
            }
            .padding(.horizontal, Spacing.regular)
            .padding(.vertical, Spacing.tight)
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
    }

    // MARK: - The Hidden list

    /// Every tab the owner removed or hid by hand; absent when there is none.
    @ViewBuilder private var hiddenListView: some View {
        let list = hiddenList
        if !list.isEmpty {
            VStack(alignment: .leading, spacing: Spacing.tight) {
                foldHeader(
                    "HIDDEN · \(list.count)", collapsed: isHiddenListCollapsed,
                    holdsSelection: list.contains { $0.destination == selection }
                ) {
                    let collapsed = !isHiddenListCollapsed
                    isHiddenListCollapsed = collapsed
                    defaults.set(collapsed, forKey: Self.hiddenListKey)
                } badge: {
                    EmptyView()
                }
                if !isHiddenListCollapsed {
                    ForEach(list) { hiddenRow($0) }
                }
            }
        }
    }

    @ViewBuilder
    private func hiddenRow(_ item: HiddenItem) -> some View {
        sidebarButton(item.destination) { open(item) }
            .opacity(0.5)
            .contextMenu { returnButton(item) }
        if item.isRemoved, let module = item.module, let reason = appState.modules.errors[module] {
            Text(reason)
                .font(.caption)
                .foregroundStyle(Tone.error)
                .fixedSize(horizontal: false, vertical: true)
                .padding(.horizontal, Spacing.cozy)
        }
    }

    /// The right-click menu of a section's tab.
    func hideButton(_ item: SidebarDestination) -> some View {
        Button("Hide") {
            withAnimation(.easeInOut(duration: 0.15)) { setHidden(item, true) }
        }
    }

    /// The right-click menu of a tab in Hidden.
    @ViewBuilder
    func returnButton(_ item: HiddenItem) -> some View {
        if item.isRemoved {
            Button("Bring Back") { Task { await bringBack(item) } }
        } else {
            Button("Show") {
                withAnimation(.easeInOut(duration: 0.15)) { setHidden(item.destination, false) }
            }
        }
    }

    /// A removed module has no tab to open until it is brought back (spec C124).
    private func open(_ item: HiddenItem) {
        guard item.isRemoved else { return select(item.destination) }
        Task {
            if await bringBack(item) { select(item.destination) }
        }
    }

    /// False when it stays removed; the reason is in `ModuleStateStore.errors`.
    @discardableResult
    private func bringBack(_ item: HiddenItem) async -> Bool {
        guard let module = item.module else { return false }
        return await appState.modules.bringBack(module) == nil
    }

    // MARK: - Badge colours (shared by the menu and the rail)

    /// The colour of an item's count badge: the capsule in the menu, the dot
    /// in the rail. Targets turn red once anything is overdue.
    static func badgeColor(for item: SidebarDestination, overdue: Bool) -> Color {
        switch item {
        case .memory, .automations: .orange
        case .inbox, .workbench: .blue
        case .targets: overdue ? .red : .blue
        default: .red
        }
    }

    /// The rail's dot for an item, or nil for none — the menu's badge rule
    /// without the number: `badgeColor` whenever the count is positive.
    static func railDotColor(for item: SidebarDestination, count: Int, overdue: Bool) -> Color? {
        count > 0 ? badgeColor(for: item, overdue: overdue) : nil
    }

    /// A rail icon's tooltip: the title, plus " · <count>" when there is one.
    static func railHelp(title: String, count: Int) -> String {
        count > 0 ? "\(title) · \(count)" : title
    }

    // MARK: - Icon rail

    private var railBody: some View {
        VStack(spacing: 2) {
            ForEach(SidebarDestination.rootItems.filter(isShown)) { item in
                railButton(item)
            }

            ForEach(SidebarSection.ordered) { section in
                railSectionView(section)
            }

            railSeparator

            ForEach(SidebarDestination.mainTrailingItems.filter(isShown)) { item in
                railButton(item)
            }

            Spacer()

            railSeparator

            ForEach(SidebarDestination.toolItems.filter(isShown)) { item in
                railButton(item)
            }

            railFooter
        }
        .frame(maxWidth: .infinity)
    }

    private var railSeparator: some View {
        Divider()
            .frame(width: 24)
            .padding(.vertical, 4)
    }

    private func railIcon(_ systemName: String, isSelected: Bool, tint: Color = .secondary, dot: Color?) -> some View {
        Image(systemName: systemName)
            .font(.system(size: 14))
            .foregroundStyle(isSelected ? .white : tint)
            .frame(width: 34, height: 28)
            .background(
                isSelected ? Color.accentColor : Color.clear,
                in: RoundedRectangle(cornerRadius: 6)
            )
            .overlay(alignment: .topTrailing) {
                if let dot {
                    Circle()
                        .fill(dot)
                        .frame(width: 6, height: 6)
                        .offset(x: -3, y: 3)
                }
            }
            .contentShape(Rectangle())
    }

    private func railButton(_ item: SidebarDestination) -> some View {
        let count = count(for: item)
        let dot = Self.railDotColor(for: item, count: count, overdue: overdueTaskCount > 0)
        return Button {
            select(item)
        } label: {
            railIcon(item.icon, isSelected: selection == item, dot: dot)
        }
        .buttonStyle(.plain)
        .help(Self.railHelp(title: item.title, count: count))
    }

    @ViewBuilder
    private func railSectionView(_ section: SidebarSection) -> some View {
        let items = visibleItems(in: section)
        if !items.isEmpty {
            let expanded = !isCollapsed(section)
            let badge = sectionBadgeCount(section)
            railSeparator
            VStack(spacing: 2) {
                Button {
                    withAnimation(.easeInOut(duration: 0.15)) {
                        toggleSection(section)
                    }
                } label: {
                    // A closed group holding the selection keeps an accent
                    // tint, so the current tab is never invisible.
                    railIcon(
                        section.railIcon,
                        isSelected: false,
                        tint: !expanded && items.contains(selection) ? .accentColor : .secondary,
                        dot: !expanded && badge > 0 ? sectionBadgeColor(section) : nil
                    )
                }
                .buttonStyle(.plain)
                .help(Self.railHelp(title: section.title.capitalized, count: expanded ? 0 : badge))

                if expanded {
                    ForEach(items) { item in
                        railButton(item)
                    }
                }
            }
            .background(
                expanded ? Color.primary.opacity(0.05) : Color.clear,
                in: RoundedRectangle(cornerRadius: 8)
            )
        }
    }

    private static let railTimeFormatter: DateFormatter = {
        let formatter = DateFormatter()
        formatter.dateFormat = "HH:mm"
        return formatter
    }()

    @ViewBuilder
    private var railFooter: some View {
        if let calVM = appState.calendarViewModel, let nextEvt = calVM.nextEvent {
            Button {
                showsMeetingPopover = true
            } label: {
                VStack(spacing: 1) {
                    Image(systemName: "calendar")
                        .font(.system(size: 13))
                        .foregroundStyle(.secondary)
                    Text(Self.railTimeFormatter.string(from: nextEvt.startDate))
                        .font(.system(size: 9, weight: .medium))
                        .foregroundStyle(.secondary)
                }
                .frame(width: 40, height: 32)
                .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .help(nextEvt.title)
            .popover(isPresented: $showsMeetingPopover, arrowEdge: .trailing) {
                SidebarNextMeetingCard(event: nextEvt, center: appState.meetingRecorderCenter)
                    .frame(width: 240)
                    .padding(.vertical, 8)
                    .popoverSurface()
            }
        }

        if appState.updateService.isUpdateAvailable {
            Button {
                _ = appState.updateService.presentUpdateWindow?()
            } label: {
                railIcon("arrow.down.circle.fill", isSelected: false, tint: .blue, dot: nil)
            }
            .buttonStyle(.plain)
            .help("Update Available")
        }
    }
}

/// As tall as the content of its one scroll view, or as the room there is:
/// then it scrolls.
private struct FitsContentLayout: Layout {
    func sizeThatFits(proposal: ProposedViewSize, subviews: Subviews, cache _: inout ()) -> CGSize {
        let content = subviews.first?.sizeThatFits(ProposedViewSize(width: proposal.width, height: nil)) ?? .zero
        return CGSize(width: content.width, height: min(content.height, proposal.height ?? content.height))
    }

    func placeSubviews(in bounds: CGRect, proposal _: ProposedViewSize, subviews: Subviews, cache _: inout ()) {
        subviews.first?.place(at: bounds.origin, proposal: ProposedViewSize(bounds.size))
    }
}

extension Text {
    /// The sidebar's section labels (FOCUS, INSIGHTS, TOOLS), also used by
    /// the Workbench panel's SESSIONS label so the two never drift.
    /// `highlighted` draws it in the accent colour instead.
    func sidebarSectionLabel(highlighted: Bool = false) -> some View {
        font(.system(size: 10, weight: .semibold))
            .foregroundStyle(highlighted ? AnyShapeStyle(Color.accentColor) : AnyShapeStyle(.tertiary))
    }
}
