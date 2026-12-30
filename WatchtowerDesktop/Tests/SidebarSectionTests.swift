import GRDB
import SwiftUI
import ViewInspector
import WatchtowerCore
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerDesktop

final class SidebarSectionTests: XCTestCase {

    /// Every destination appears exactly once across root + sections + tools,
    /// and every sidebar slot maps to a real destination. Guards against a
    /// destination silently disappearing from the sidebar.
    func testEveryDestinationIsPlacedExactlyOnce() {
        var seen: [SidebarDestination] = []
        seen.append(contentsOf: SidebarDestination.rootItems)
        for section in SidebarSection.ordered {
            seen.append(contentsOf: section.items)
        }
        seen.append(contentsOf: SidebarDestination.mainTrailingItems)
        seen.append(contentsOf: SidebarDestination.toolItems)

        // No duplicates.
        XCTAssertEqual(Set(seen).count, seen.count, "a destination is placed in more than one slot")
        // Complete coverage.
        XCTAssertEqual(Set(seen), Set(SidebarDestination.allCases), "some destination is missing from the sidebar or unknown")
    }

    func testSectionMembership() {
        XCTAssertEqual(SidebarSection.today.items, [.catchUp])
        XCTAssertEqual(SidebarSection.analytics.items, [.digests, .people, .memory, .statistics])
    }

    /// Inbox redesign D1 (ask #1882): the Inbox sits at the root right under
    /// Home; Catch Up alone stays in FOCUS.
    func testRootItemsInboxUnderHome() {
        XCTAssertEqual(SidebarDestination.rootItems, [.home, .inbox, .targets, .workbench, .automations, .calendar])
        XCTAssertEqual(SidebarSection.today.items, [.catchUp])
    }

    /// A `sidebar.hiddenItems` entry left from hiding the Inbox in FOCUS is
    /// ignored, as Calendar's is: a root item has no hide menu, no section
    /// lists it as hidden, and it shows whatever is connected.
    func testStaleHiddenInboxIgnored() {
        let hidden: Set<String> = ["inbox"]
        XCTAssertEqual(SidebarDestination.inbox.id, "inbox")
        XCTAssertNil(SidebarSection.containing(.inbox))
        for section in SidebarSection.ordered {
            XCTAssertEqual(
                SidebarView.visibleItems(in: section, hidden: hidden, disabledFeatures: [], connected: .all, modules: .none),
                SidebarView.visibleItems(in: section, hidden: [], disabledFeatures: [], connected: .all, modules: .none),
                "the stale entry hides nothing in \(section.title)"
            )
        }
        XCTAssertEqual(HiddenItems.merged(userHidden: hidden, removed: []) { _ in true }, [])
        XCTAssertTrue(SidebarDestination.rootItems.contains(.inbox))
        XCTAssertTrue(SidebarDestination.inbox.isVisible(disabledFeatures: [], connected: .none, modules: .none))
    }

    /// Briefings, Day Plan, Tracks and Ideas are Inbox filters since C1: no
    /// destination carries their names any more.
    func testTheFourInboxScreensAreNotDestinations() {
        for raw in ["briefings", "dayPlan", "tracks", "ideas"] {
            XCTAssertNil(SidebarDestination(rawValue: raw), raw)
        }
        XCTAssertFalse(SidebarDestination.allCases.map(\.title).contains { ["Briefings", "Day Plan", "Tracks", "Ideas"].contains($0) })
    }

    /// The EXECUTION section and its four tabs are gone: their raw values
    /// decode to nil, so a stored selection or hidden entry names nothing.
    func testTheExecutionTabsAreNotDestinations() {
        for raw in ["workload", "blockers", "projectMap", "releases"] {
            XCTAssertNil(SidebarDestination(rawValue: raw), raw)
        }
        XCTAssertNil(SidebarSection(rawValue: "delivery"))
        XCTAssertEqual(SidebarSection.ordered, [.today, .analytics])
    }

    /// The Workbench tab keeps the persisted raw value of the old Projects
    /// tab (spec 2026-10-02 A9): `sidebar.hiddenItems` and every stored tab id
    /// written before the rename still resolve to it.
    func testWorkbenchKeepsTheProjectsRawValue() {
        XCTAssertEqual(SidebarDestination.workbench.rawValue, "projects")
        XCTAssertEqual(SidebarDestination.workbench.id, "projects")
        XCTAssertEqual(SidebarDestination(rawValue: "projects"), .workbench)
        XCTAssertEqual(SidebarDestination.workbench.title, "Workbench")
    }

    func testChatIsTrailingMainItemNotTool() {
        XCTAssertEqual(SidebarDestination.mainTrailingItems, [.chat])
        XCTAssertFalse(SidebarDestination.toolItems.contains(.chat))
    }

    func testATabHiddenByHandMovesFromItsSectionToHidden() {
        func visible(hidden: Set<String>) -> [SidebarDestination] {
            SidebarView.visibleItems(in: .analytics, hidden: hidden, disabledFeatures: [], connected: .all, modules: .none)
        }
        XCTAssertEqual(visible(hidden: ["people"]), [.digests, .memory, .statistics], "the order stays")
        XCTAssertEqual(
            HiddenItems.merged(userHidden: ["people"], removed: []) { _ in true },
            [HiddenItem(destination: .people, isRemoved: false)])
        XCTAssertEqual(visible(hidden: []), SidebarSection.analytics.items)
        XCTAssertEqual(HiddenItems.merged(userHidden: [], removed: []) { _ in true }, [])
    }

    func testCollapsedByDefault() {
        XCTAssertFalse(SidebarSection.today.collapsedByDefault, "FOCUS is an everyday section and should start expanded")
        XCTAssertTrue(SidebarSection.analytics.collapsedByDefault, "INSIGHTS should start collapsed")
    }

    func testContainingReturnsTheOwningSection() {
        XCTAssertEqual(SidebarSection.containing(.digests), .analytics)
        XCTAssertEqual(SidebarSection.containing(.statistics), .analytics)
        XCTAssertEqual(SidebarSection.containing(.catchUp), .today)
    }

    func testContainingIsNilForRootAndToolItems() {
        XCTAssertNil(SidebarSection.containing(.targets))
        XCTAssertNil(SidebarSection.containing(.inbox))
        XCTAssertNil(SidebarSection.containing(.calendar))
        XCTAssertNil(SidebarSection.containing(.chat))
        XCTAssertNil(SidebarSection.containing(.usage))
    }

    // MARK: - Auto-expand on navigation

    func testExpandingSectionExpandsACollapsedSection() {
        let updated = SidebarView.expandingSection(for: .digests, in: [SidebarSection.analytics.id: true])
        XCTAssertEqual(updated?[SidebarSection.analytics.id], false)
    }

    /// Navigating opens the target's section and leaves every other fold as
    /// the owner set it — nothing closes.
    func testExpandingSectionKeepsOtherSectionsFolds() {
        let updated = SidebarView.expandingSection(
            for: .digests, in: ["today": false, "analytics": true]
        )
        XCTAssertEqual(updated, ["today": false, "analytics": false])
    }

    /// A cold launch has no last-seen selection: the persisted folds stand.
    func testColdLaunchIsNotNavigation() {
        XCTAssertFalse(SidebarView.selectionChangedWhileOffScreen(.digests, lastSeen: nil))
    }

    /// A tab switched while the window was closed (a notification route)
    /// counts as navigation when the sidebar reappears.
    func testReopenAfterTheSelectionChangedElsewhereIsNavigation() {
        XCTAssertTrue(SidebarView.selectionChangedWhileOffScreen(.digests, lastSeen: .inbox))
    }

    func testReopenOnTheSameTabIsNotNavigation() {
        XCTAssertFalse(SidebarView.selectionChangedWhileOffScreen(.digests, lastSeen: .digests))
    }

    func testExpandingSectionNilWhenAlreadyExpanded() {
        XCTAssertNil(SidebarView.expandingSection(for: .digests, in: [SidebarSection.analytics.id: false]))
    }

    func testExpandingSectionNilWhenDestinationHasNoSection() {
        XCTAssertNil(SidebarView.expandingSection(for: .targets, in: [SidebarSection.analytics.id: true]))
    }

    func testExpandingSectionNilWhenMapHasNoEntryForTheSection() {
        // In practice `loadCollapsedSections()` always fills every ordered
        // section's entry, so this shape shouldn't occur from real UserDefaults
        // state — this pins the pure function's own defensive contract for an
        // incomplete map (e.g. a future caller building one by hand): a
        // missing entry must not be treated as "collapsed" and trigger a
        // spurious expand, only an explicit `true` does.
        XCTAssertNil(SidebarView.expandingSection(for: .digests, in: [:]))
    }

    // MARK: - Section fold state (shared by the menu and the rail)

    /// A toggle flips only the clicked section: several sections can be
    /// open at once (the rail is no longer an accordion).
    func testToggleFlipsOnlyTheClickedSection() {
        let open: [String: Bool] = ["today": false, "analytics": true]
        let updated = SidebarView.togglingSection(.analytics, in: open)
        XCTAssertEqual(updated, ["today": false, "analytics": false])
        XCTAssertEqual(SidebarView.togglingSection(.today, in: updated)["today"], true)
        XCTAssertEqual(SidebarView.togglingSection(.today, in: updated)["analytics"], false)
    }

    /// A section with no entry flips away from its default.
    func testToggleOfAMissingEntryFlipsTheDefault() {
        XCTAssertEqual(SidebarView.togglingSection(.today, in: [:]), ["today": true])
        XCTAssertEqual(SidebarView.togglingSection(.analytics, in: [:]), ["analytics": false])
    }

    private func scratchDefaults() throws -> UserDefaults {
        let name = "SidebarSectionTests.\(UUID().uuidString)"
        let defaults = try XCTUnwrap(UserDefaults(suiteName: name))
        addTeardownBlock { defaults.removePersistentDomain(forName: name) }
        return defaults
    }

    func testLoadFallsBackToSectionDefaults() throws {
        let loaded = SidebarView.loadCollapsedSections(from: try scratchDefaults())
        XCTAssertEqual(loaded, ["today": false, "analytics": true])
    }

    /// A fold persists under `sidebar.section.<id>.collapsed` and a relaunch
    /// reads it back — the one state the menu and the rail both draw.
    func testToggleSurvivesARelaunch() throws {
        let defaults = try scratchDefaults()
        let before = SidebarView.loadCollapsedSections(from: defaults)
        let after = SidebarView.toggledSection(.today, in: before, persistingTo: defaults)
        XCTAssertEqual(defaults.object(forKey: "sidebar.section.today.collapsed") as? Bool, true)
        XCTAssertNil(defaults.object(forKey: "sidebar.section.analytics.collapsed"), "an unchanged section is not written")
        XCTAssertEqual(SidebarView.loadCollapsedSections(from: defaults), after)
    }

    /// Board #365: navigation's expand of a folded section is for this run
    /// only — a later toggle of another section writes that section alone,
    /// so a relaunch shows the owner's fold again.
    func testNavigationsExpandIsNotPersisted() throws {
        let defaults = try scratchDefaults()
        let loaded = SidebarView.loadCollapsedSections(from: defaults)
        let navigated = try XCTUnwrap(SidebarView.expandingSection(for: .digests, in: loaded))
        XCTAssertEqual(navigated[SidebarSection.analytics.id], false)

        let toggled = SidebarView.toggledSection(.today, in: navigated, persistingTo: defaults)

        XCTAssertEqual(toggled[SidebarSection.analytics.id], false, "still open in this run")
        XCTAssertNil(defaults.object(forKey: SidebarView.storageKey(.analytics)))
        XCTAssertEqual(SidebarView.loadCollapsedSections(from: defaults)[SidebarSection.analytics.id], true,
                       "a relaunch shows it folded")
    }

    /// The retired rail accordion key is ignored: a stale value opens nothing.
    func testRetiredRailKeyIsIgnored() throws {
        let defaults = try scratchDefaults()
        defaults.set("analytics", forKey: "sidebar.rail.expandedSection")
        defaults.set(true, forKey: "sidebar.section.today.collapsed")
        XCTAssertEqual(
            SidebarView.loadCollapsedSections(from: defaults),
            ["today": true, "analytics": true]
        )
    }

    // MARK: - Feature-gated visibility

    func testDisabledFeatureHidesItsTabs() {
        XCTAssertFalse(SidebarDestination.memory.isVisible(disabledFeatures: ["memory"], connected: .all, modules: .none))
        XCTAssertTrue(SidebarDestination.digests.isVisible(disabledFeatures: ["ideas"], connected: .all, modules: .none))
    }

    /// .digests requires ANY of slack-digests/stream-digests/ideas: hidden
    /// only when all three are disabled, visible if any one is enabled.
    func testDigestsAnyOfRule() {
        XCTAssertFalse(
            SidebarDestination.digests.isVisible(disabledFeatures: ["slack-digests", "stream-digests", "ideas"], connected: .all, modules: .none))
        XCTAssertTrue(SidebarDestination.digests.isVisible(disabledFeatures: ["slack-digests", "stream-digests"], connected: .all, modules: .none))
        XCTAssertTrue(SidebarDestination.digests.isVisible(disabledFeatures: ["slack-digests", "ideas"], connected: .all, modules: .none))
        XCTAssertTrue(SidebarDestination.digests.isVisible(disabledFeatures: ["stream-digests", "ideas"], connected: .all, modules: .none))
    }

    /// Core tabs have neither gate: everything off, nothing connected.
    func testCoreTabsAlwaysVisible() {
        let everythingDisabled: Set<String> = [
            "slack-digests", "stream-digests", "ideas", "memory",
            "briefing", "day-plan", "tracks", "people-cards", "secretary-inbox"
        ]
        XCTAssertTrue(SidebarDestination.targets.isVisible(disabledFeatures: everythingDisabled, connected: .none, modules: .none))
        XCTAssertTrue(SidebarDestination.chat.isVisible(disabledFeatures: everythingDisabled, connected: .none, modules: .none))
    }

    /// The Inbox has neither gate (C1: it also holds the briefings, plans,
    /// tracks and ideas), and neither has Meetings: with no calendar it
    /// offers to connect one and lists the recordings.
    func testInboxAndMeetingsHaveNoGate() {
        let everythingDisabled: Set<String> = ["secretary-inbox", "briefing", "day-plan"]
        XCTAssertTrue(
            SidebarDestination.inbox.isVisible(disabledFeatures: everythingDisabled, connected: ConnectedSources(slack: true), modules: .none))
        XCTAssertTrue(SidebarDestination.inbox.isVisible(disabledFeatures: everythingDisabled, connected: .none, modules: .none))
        XCTAssertTrue(SidebarDestination.calendar.isVisible(disabledFeatures: everythingDisabled, connected: .none, modules: .none))
        XCTAssertEqual(SidebarDestination.calendar.title, "Meetings")
        XCTAssertEqual(SidebarDestination.calendar.rawValue, "calendar", "saved selections and tour links use it")
    }

    // MARK: - Source-gated visibility

    /// Every feature onboarding switches off for "only Development"
    /// (`OnboardingFeaturePlan`): all managed ids but Knowledge search.
    private static let devOnlyDisabled = OnboardingFeaturePlan.managedFeatureIDs
        .subtracting(OnboardingFeaturePlan.enabledFeatureIDs(for: [.development]))

    func testDevOnlyInstallSeesExactlyTheUngatedTabs() {
        let visible = SidebarDestination.allCases.filter {
            $0.isVisible(disabledFeatures: Self.devOnlyDisabled, connected: .none, modules: .none)
        }
        // Automations' feature is unmanaged by onboarding, so a dev-only
        // install keeps whatever state it has (here: on).
        XCTAssertEqual(Set(visible), [
            .home, .inbox, .workbench, .automations, .calendar, .chat, .targets, .connections, .usage, .mcpServer,
            .notifications
        ])
    }

    func testDevOnlyFallbackIsHome() {
        XCTAssertEqual(
            SidebarDestination.fallbackDestination(current: .catchUp, disabled: Self.devOnlyDisabled, connected: .none, modules: .none),
            .home
        )
        XCTAssertNil(SidebarDestination.fallbackDestination(current: .targets, disabled: Self.devOnlyDisabled, connected: .none, modules: .none))
        XCTAssertNil(SidebarDestination.fallbackDestination(current: .inbox, disabled: Self.devOnlyDisabled, connected: .none, modules: .none))
    }

    func testFallbackIsHomeEvenWhenInboxShows() {
        XCTAssertEqual(
            SidebarDestination.fallbackDestination(current: .statistics, disabled: [], connected: ConnectedSources(jira: true), modules: .none),
            .home
        )
    }

    /// Catch-Up (owner decision 2026-10-03, #284): Attention detection OR a
    /// digest feature on, AND any source (messages, Jira or a calendar).
    func testCatchUpFeatureAndSourceMatrix() {
        let digestsOff: Set<String> = ["slack-digests", "stream-digests"]
        let cases: [(disabled: Set<String>, connected: ConnectedSources, expected: Bool, why: String)] = [
            ([], ConnectedSources(jira: true), true, "Jira only"),
            ([], ConnectedSources(calendar: true), true, "calendar only"),
            ([], ConnectedSources(mail: true), true, "mail only"),
            ([], .none, false, "no source"),
            (["secretary-inbox", "stream-digests"], ConnectedSources(slack: true), true,
             "Attention detection off, Slack Digests on"),
            (["secretary-inbox", "slack-digests"], ConnectedSources(jira: true), true,
             "Attention detection off, Stream Digests on"),
            (digestsOff, ConnectedSources(slack: true), true, "Attention detection alone"),
            (digestsOff.union(["secretary-inbox"]), ConnectedSources(slack: true), false, "every feature off"),
            (digestsOff.union(["secretary-inbox"]), .all, false, "every feature off, every source on")
        ]
        for c in cases {
            XCTAssertEqual(
                SidebarDestination.catchUp.isVisible(disabledFeatures: c.disabled, connected: c.connected, modules: .none),
                c.expected, c.why
            )
        }
    }

    /// Inbox needs no source and no feature (C1; before, any source, #284).
    func testInboxShowsWithoutAnySource() {
        let everythingDisabled: Set<String> = ["secretary-inbox", "slack-digests", "stream-digests"]
        for connected in [ConnectedSources(jira: true), ConnectedSources(calendar: true), ConnectedSources(slack: true), .none] {
            XCTAssertTrue(
                SidebarDestination.inbox.isVisible(disabledFeatures: everythingDisabled, connected: connected, modules: .none), "\(connected)")
        }
    }

    /// A Jira-only install that lands on a hidden tab falls back to Home.
    func testJiraOnlyFallbackIsHome() {
        XCTAssertEqual(
            SidebarDestination.fallbackDestination(current: .statistics, disabled: [], connected: ConnectedSources(jira: true), modules: .none),
            .home
        )
    }

    /// Every source-gated tab needs one of its sources.
    func testSourceMatrix() {
        let cases: [(SidebarDestination, ConnectedSources, Bool)] = [
            (.calendar, ConnectedSources(calendar: true), true),
            (.calendar, ConnectedSources(slack: true, mail: true, jira: true), true),
            (.calendar, .none, true),
            (.statistics, ConnectedSources(mail: true), true),
            (.statistics, ConnectedSources(calendar: true, jira: true), false),
            (.catchUp, ConnectedSources(mail: true), true),
            (.catchUp, ConnectedSources(calendar: true), true),
            (.catchUp, .none, false)
        ]
        for (tab, connected, expected) in cases {
            XCTAssertEqual(tab.isVisible(disabledFeatures: [], connected: connected, modules: .none), expected, "\(tab) with \(connected)")
        }
        // Both axes: a source alone does not resurrect a disabled feature's tab.
        XCTAssertFalse(SidebarDestination.people.isVisible(disabledFeatures: ["people-cards"], connected: .all, modules: .none))
    }

    // MARK: - Collapsed-section badge aggregation

    /// Fixed per-item counts for the INSIGHTS section (FOCUS holds Catch Up
    /// alone since the Inbox moved to the root, D1), so the sums below are
    /// arithmetic rather than a live SidebarCountsViewModel read. Each item
    /// has its own bit, so a sum names the items in it.
    private static let insightsCounts: [SidebarDestination: Int] = [
        .digests: 1, .people: 2, .memory: 4, .statistics: 8
    ]

    private func insightsBadge(
        hidden: Set<String> = [], disabled: Set<String> = [], connected: ConnectedSources = .all
    ) -> Int {
        SidebarView.sectionBadgeCount(
            in: .analytics,
            hidden: hidden,
            disabledFeatures: disabled,
            connected: connected,
            modules: .none
        ) { Self.insightsCounts[$0] ?? 0 }
    }

    func testSectionBadgeSumsEveryVisibleItem() {
        XCTAssertEqual(insightsBadge(), 15)
    }

    /// A feature-disabled item's count must not reach the collapsed badge:
    /// expanding the section won't show that item, so the badge would
    /// promise a count the user cannot find anywhere.
    func testSectionBadgeExcludesFeatureDisabledItems() {
        XCTAssertEqual(insightsBadge(disabled: ["memory"]), 11, "Memory's 4 drops out; the rest survives")
    }

    /// Same rule on the source axis: with no source at all, Statistics' 8
    /// drops out; the source-free items stay.
    func testSectionBadgeExcludesSourceGatedItems() {
        XCTAssertEqual(insightsBadge(connected: .none), 7)
    }

    func testSectionBadgeExcludesUserHiddenItems() {
        XCTAssertEqual(insightsBadge(hidden: [SidebarDestination.people.id]), 13)
    }

    /// A `sidebar.hiddenItems` entry left from hiding a removed tab, or the
    /// Inbox once it was in FOCUS, is ignored.
    func testHiddenEntryOfARemovedTabIsIgnored() {
        XCTAssertEqual(insightsBadge(hidden: ["ideas", "briefings", "dayPlan", "tracks", "inbox"]), 15)
        XCTAssertEqual(HiddenItems.merged(userHidden: ["ideas", "dayPlan", "inbox"], removed: []) { _ in true }, [])
    }

    // MARK: - Navigation fallback

    func testFallbackDestinationSwitchesAwayWhenCurrentBecomesHidden() {
        XCTAssertEqual(SidebarDestination.fallbackDestination(current: .memory, disabled: ["memory"], connected: .all, modules: .none), .home)
    }

    func testFallbackDestinationNilWhenCurrentStillVisible() {
        XCTAssertNil(SidebarDestination.fallbackDestination(current: .targets, disabled: ["ideas"], connected: .all, modules: .none))
    }

    // MARK: - Icon rail

    func testRailGroupIconsAreDistinctFromItemIcons() {
        let groupIcons = SidebarSection.ordered.map(\.railIcon)
        XCTAssertEqual(Set(groupIcons).count, groupIcons.count)
        let itemIcons = Set(SidebarDestination.allCases.map(\.icon))
        XCTAssertTrue(itemIcons.isDisjoint(with: groupIcons), "a group icon must not read as a tab")
    }

    /// The menu capsule's colour rule, shared by the rail dot.
    func testBadgeColorRule() {
        XCTAssertEqual(SidebarView.badgeColor(for: .memory, overdue: false), .orange)
        XCTAssertEqual(SidebarView.badgeColor(for: .automations, overdue: false), .orange)
        XCTAssertEqual(SidebarView.badgeColor(for: .inbox, overdue: false), .blue)
        XCTAssertEqual(SidebarView.badgeColor(for: .workbench, overdue: true), .blue)
        XCTAssertEqual(SidebarView.badgeColor(for: .targets, overdue: false), .blue)
        XCTAssertEqual(SidebarView.badgeColor(for: .targets, overdue: true), .red)
        XCTAssertEqual(SidebarView.badgeColor(for: .digests, overdue: false), .red)
        XCTAssertEqual(SidebarView.badgeColor(for: .catchUp, overdue: false), .red)
    }

    private func railDot(
        _ item: SidebarDestination,
        count: Int = 0,
        overdue: Bool = false
    ) -> Color? {
        SidebarView.railDotColor(for: item, count: count, overdue: overdue)
    }

    func testRailDotFollowsCountAndColour() {
        XCTAssertNil(railDot(.digests))
        XCTAssertEqual(railDot(.digests, count: 3), .red)
        XCTAssertEqual(railDot(.memory, count: 1), .orange)
        XCTAssertEqual(railDot(.targets, count: 2, overdue: true), .red)
        XCTAssertEqual(railDot(.targets, count: 2), .blue)
    }

    func testMeetingsNeverHasADot() {
        XCTAssertNil(railDot(.calendar))
    }

    func testRailHelpAppendsAPositiveCount() {
        XCTAssertEqual(SidebarView.railHelp(title: "Digests", count: 4), "Digests · 4")
        XCTAssertEqual(SidebarView.railHelp(title: "Digests", count: 0), "Digests")
    }

    // MARK: - The Hidden list

    /// The menu of an app whose database holds these removal marks and whose
    /// preferences hold these tabs hidden by hand. Nothing else about the
    /// modules is read, so the other tabs follow today's rule.
    @MainActor
    private struct Menu {
        let app: AppState
        let pool: DatabasePool
        let defaults: UserDefaults

        func view(folded: Bool = false) throws -> InspectableView<ViewType.ClassifiedView> {
            @Bindable var state = app
            return try SidebarView(selection: $state.selectedDestination, compact: folded, defaults: defaults)
                .environment(app).inspect()
        }

        /// The tabs and section labels down to Chats, in the menu's order.
        func texts() throws -> [String] {
            // The first of the two layouts: the other is the same tabs in a scroll view.
            try view().find(ViewType.ViewThatFits.self).vStack(0).findAll(ViewType.Text.self).map { try $0.string() }
        }

        func press(_ title: String) throws { try view().find(button: title).tap() }

        // ViewInspector does not read a context menu, so its content is pressed.
        func pressHide(_ tab: SidebarDestination) throws {
            try view().find(SidebarView.self).actualView().hideButton(tab).inspect().find(button: "Hide").tap()
        }

        func pressReturn(_ action: String, _ item: HiddenItem) throws {
            try view().find(SidebarView.self).actualView().returnButton(item).inspect().find(button: action).tap()
        }
    }

    @MainActor
    private func menu(
        removed: Set<ModuleID> = [],
        hidden: Set<String> = [],
        isListOpen: Bool = false,
        connected: ConnectedSources = .all,
        before: (Database) throws -> Void = { _ in }
    ) throws -> Menu {
        let app = AppState.isolated()
        let (manager, path) = try TestDatabase.createDatabaseManager()
        try manager.dbPool.write { db in
            for id in removed { _ = try ModuleStateQueries.remove(db, id, at: 50) }
            try before(db)
        }
        app.databaseManager = manager
        app.featureVisibility.connectedSources = connected
        app.modules.start(pool: manager.dbPool)
        addTeardownBlock { @MainActor in
            app.modules.stop()
            TestDatabase.cleanup(path: path)
        }
        let defaults = try scratchDefaults()
        defaults.set(Array(hidden), forKey: "sidebar.hiddenItems")
        defaults.set(false, forKey: SidebarView.storageKey(.analytics))
        if isListOpen { defaults.set(false, forKey: SidebarView.hiddenListKey) }
        return Menu(app: app, pool: manager.dbPool, defaults: defaults)
    }

    /// Screen 6: Workbench and People removed, Statistics hidden by hand.
    @MainActor
    func testHiddenListHasEachItemOnce() throws {
        let all = HiddenItems.merged(
            userHidden: ["statistics", "people", "memory", "inbox"], removed: [.people, .workbench]
        ) { $0 != .memory && $0 != .people }
        XCTAssertEqual(all, [
            HiddenItem(destination: .workbench, isRemoved: true), HiddenItem(destination: .people, isRemoved: true),
            HiddenItem(destination: .statistics, isRemoved: false)
        ], "the menu's order; Memory's own rule hides it, and the Inbox has no Hide")

        let menu = try menu(removed: [.workbench, .people], hidden: ["statistics", "people"], isListOpen: true)
        XCTAssertEqual(try menu.texts(), [
            "Home", "Inbox", "Targets", "Automations", "Meetings", "FOCUS", "Catch Up", "INSIGHTS", "Digests", "Memory",
            "HIDDEN · 3", "Workbench", "People", "Statistics"
        ])
    }

    @MainActor
    func testNothingHiddenHasNoList() throws {
        XCTAssertFalse(try menu(isListOpen: true).texts().contains { $0.hasPrefix("HIDDEN") })
        // Statistics has no source, so its own rule hides it.
        let noSource = try menu(hidden: ["statistics"], isListOpen: true, connected: .none)
        XCTAssertFalse(try noSource.texts().contains { $0.hasPrefix("HIDDEN") })
    }

    /// Spec C128: its tab is in the menu, so it is not in Hidden.
    @MainActor
    func testRemovedDigestsWithDecisionsIsNotInHidden() throws {
        let held = try menu(removed: [.digests], isListOpen: true) {
            _ = try TestDatabase.insertIdea($0, kind: "decision", status: "active")
        }
        XCTAssertEqual(try held.texts().filter { $0 == "Digests" }.count, 1)
        XCTAssertFalse(try held.texts().contains { $0.hasPrefix("HIDDEN") })

        let empty = try menu(removed: [.digests], isListOpen: true)
        XCTAssertEqual(Array(try empty.texts().suffix(2)), ["HIDDEN · 1", "Digests"])
    }

    @MainActor
    func testClickOnARemovedModuleBringsItBackAndOpensIt() async throws {
        let menu = try menu(removed: [.people], isListOpen: true)
        try menu.press("People")
        await untilObserved { menu.app.selectedDestination == .people }
        XCTAssertFalse(menu.app.modules.isRemoved(.people))
        XCTAssertEqual(Array(try menu.texts().suffix(4)), ["Digests", "People", "Memory", "Statistics"])
    }

    @MainActor
    func testBringBackInTheMenuOfAnItemOpensNothing() async throws {
        let menu = try menu(removed: [.people], isListOpen: true)
        try menu.pressReturn("Bring Back", HiddenItem(destination: .people, isRemoved: true))
        await untilObserved { !menu.app.modules.isRemoved(.people) }
        XCTAssertEqual(menu.app.selectedDestination, .home)
    }

    @MainActor
    func testBringBackFromHiddenListKeepsTheUserHiding() async throws {
        let menu = try menu(removed: [.people], hidden: ["people"], isListOpen: true)
        XCTAssertEqual(Array(try menu.texts().suffix(2)), ["HIDDEN · 1", "People"])
        try menu.press("People")
        await untilObserved { menu.app.selectedDestination == .people }
        XCTAssertFalse(menu.app.modules.isRemoved(.people))
        XCTAssertEqual(menu.defaults.stringArray(forKey: "sidebar.hiddenItems"), ["people"])
        XCTAssertEqual(Array(try menu.texts().suffix(2)), ["HIDDEN · 1", "People"], "still hidden by hand, and open")

        try menu.pressReturn("Show", HiddenItem(destination: .people, isRemoved: false))
        XCTAssertEqual(menu.defaults.stringArray(forKey: "sidebar.hiddenItems"), [])
        XCTAssertFalse(try menu.texts().contains("HIDDEN · 1"))
    }

    /// An item hidden by hand opens on a click and stays hidden; Hide puts one there.
    @MainActor
    func testHideAndAClickOnAnItemHiddenByHand() throws {
        let menu = try menu(isListOpen: true)
        try menu.pressHide(.statistics)
        XCTAssertEqual(menu.defaults.stringArray(forKey: "sidebar.hiddenItems"), ["statistics"])
        XCTAssertEqual(Array(try menu.texts().suffix(2)), ["HIDDEN · 1", "Statistics"])
        try menu.press("Statistics")
        XCTAssertEqual(menu.app.selectedDestination, .statistics)
        XCTAssertEqual(Array(try menu.texts().suffix(2)), ["HIDDEN · 1", "Statistics"])
    }

    @MainActor
    func testFailedBringBackSaysWhy() async throws {
        let menu = try menu(removed: [.people], isListOpen: true) { db in
            try db.execute(sql: """
                CREATE TRIGGER no_more BEFORE UPDATE ON module_state BEGIN SELECT RAISE(ABORT, 'disk is full'); END
                """)
        }
        try menu.press("People")
        await untilObserved { menu.app.modules.errors[.people] != nil }
        XCTAssertEqual(menu.app.selectedDestination, .home, "a click opens nothing")
        XCTAssertTrue(menu.app.modules.isRemoved(.people))
        let shown = try menu.texts().suffix(3)
        XCTAssertEqual(Array(shown.prefix(2)), ["HIDDEN · 1", "People"])
        XCTAssertTrue(try XCTUnwrap(shown.last).contains("disk is full"))

        try await menu.pool.write { try $0.execute(sql: "DROP TRIGGER no_more") }
        try menu.press("People")
        await untilObserved { menu.app.selectedDestination == .people }
        XCTAssertNil(menu.app.modules.errors[.people])
    }

    @MainActor
    func testHiddenIsClosedAtFirstAndKeepsItsState() throws {
        let menu = try menu(hidden: ["statistics"])
        XCTAssertEqual(try menu.texts().last, "HIDDEN · 1")
        try menu.press("HIDDEN · 1")
        XCTAssertEqual(menu.defaults.object(forKey: "sidebar.hidden.collapsed") as? Bool, false)
        XCTAssertEqual(try menu.texts().last, "Statistics", "a relaunch reads it back")
        try menu.press("HIDDEN · 1")
        XCTAssertEqual(try menu.texts().last, "HIDDEN · 1")
    }

    @MainActor
    func testIconsFollowTheMenuWithoutHidden() throws {
        let menu = try menu(removed: [.workbench, .people], hidden: ["statistics"], isListOpen: true)
        let icons = try menu.view(folded: true).findAll(ViewType.Image.self).map { try $0.actualImage().name() }
        let shown: [SidebarDestination] = [
            .home, .inbox, .targets, .automations, .calendar, .catchUp, .digests, .memory, .chat
        ]
        for tab in shown { XCTAssertTrue(icons.contains(tab.icon), tab.title) }
        for tab in [SidebarDestination.workbench, .people, .statistics] {
            XCTAssertFalse(icons.contains(tab.icon), tab.title)
        }
        let labels = try menu.view(folded: true).findAll(ViewType.Text.self).map { try $0.string() }
        XCTAssertFalse(labels.contains { $0.hasPrefix("HIDDEN") }, "\(labels)")
    }

    /// In a window lower than the open menu the tabs scroll, and what stands
    /// under them is not pushed out.
    @MainActor
    func testMenuScrollsInALowWindow() throws {
        let menu = try menu(removed: [.workbench, .people], hidden: ["statistics"], isListOpen: true, connected: .none)
        @Bindable var state = menu.app
        let column = VStack(spacing: 0) {
            SidebarTopRow(showMenu: .constant(true))
            SidebarView(selection: $state.selectedDestination, defaults: menu.defaults)
        }
        func hosted(height: CGFloat) -> NSHostingController<some View> {
            let host = NSHostingController(rootView: column.frame(width: 180).environment(menu.app))
            host.view.frame = NSRect(x: 0, y: 0, width: 180, height: height)
            host.view.layoutSubtreeIfNeeded()
            return host
        }
        func scrolls(_ view: NSView) -> Bool { view is NSScrollView || view.subviews.contains(where: scrolls) }

        let low = hosted(height: 500)
        XCTAssertLessThanOrEqual(low.sizeThatFits(in: CGSize(width: 180, height: 500)).height, 500)
        XCTAssertTrue(scrolls(low.view))
        XCTAssertFalse(scrolls(hosted(height: 800).view), "with room it is the plain menu")
    }

    @MainActor
    func testSectionWithNoVisibleTabHasNoHeader() throws {
        let menu = try menu(removed: [.catchUp], hidden: ["digests", "people", "memory", "statistics"])
        XCTAssertEqual(
            try menu.texts(),
            ["Home", "Inbox", "Targets", "Workbench", "Automations", "Meetings", "HIDDEN · 5"])
    }

    /// The menu's room in the smallest window: 600 pt less the row above and
    /// the status bar below. The part above Chats scrolls, so Chats, the tools
    /// and the next meeting stay on screen, also with a reason under a module.
    @MainActor
    func testMenuFitsTheSmallestWindow() async throws {
        let menu = try menu(removed: [.workbench, .people], hidden: ["statistics"], isListOpen: true) { db in
            try db.execute(sql: """
                CREATE TRIGGER no_more BEFORE UPDATE ON module_state
                BEGIN SELECT RAISE(ABORT, 'The database is busy with a long write of another process'); END
                """)
        }
        for id in [ModuleID.workbench, .people] { _ = await menu.app.modules.bringBack(id) }
        @Bindable var state = menu.app
        let sidebar = SidebarView(selection: $state.selectedDestination, defaults: menu.defaults)
            .environment(menu.app).frame(width: 180)
        let room: CGFloat = 600 - 27 - 25
        let controller = NSHostingController(rootView: sidebar)
        XCTAssertGreaterThan(NSHostingView(rootView: sidebar).fittingSize.height, room, "more than fits")
        XCTAssertEqual(controller.sizeThatFits(in: CGSize(width: 180, height: room)).height, room)
    }
}
