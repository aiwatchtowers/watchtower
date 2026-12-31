import AppKit
import Foundation
import WatchtowerCore
import ChatUI

extension AppState {
    /// Feed sources with no tab or feature of their own to follow.
    static let homeFeedAlwaysAllowed: Set<FeedSource> = [.targets]

    /// Each Home link's tab, and the feature it also needs: the link shows
    /// only while both do. The brief and the plan open Inbox day cards.
    private static let homeLinkTabs: [(HomeLinkKind, SidebarDestination, ReadinessFeature?)] = [
        (.briefing, .inbox, .briefing),
        (.dayPlan, .inbox, .dayPlan),
        (.catchUp, .catchUp, nil),
        (.digests, .digests, nil)
    ]

    /// The first sync's line while it runs (Catch-Up's empty pane, Home); the
    /// history depth is read from the config only while that sync runs.
    var firstSyncLine: FirstSyncLine? {
        let daemon = daemonManager
        guard daemon.lastSyncTime == nil, daemon.syncProgress?.isSyncing() == true else { return nil }
        let text = OnboardingFinishPlan.firstSyncText(
            progress: daemon.syncProgress,
            lastSyncTime: daemon.lastSyncTime,
            historyDays: ConfigService().initialHistoryDays ?? Self.defaultInitialHistoryDays,
            connected: featureVisibility.connectedSources
        )
        return text.map { FirstSyncLine(title: $0.title, detail: $0.detail) }
    }

    /// The links Home's links zone may show: each only while its tab is
    /// visible (and, for the brief and the plan, their feature is on). They
    /// lead to content, so a tab that only explains its module has no link,
    /// and neither has a removed module, also while its tab holds decisions.
    var homeLinksAllowed: Set<HomeLinkKind> {
        let disabled = featureVisibility.disabledFeatureIDs
        let connected = featureVisibility.connectedSources
        return Set(Self.homeLinkTabs
            .filter { _, tab, feature in
                tab.isVisible(disabledFeatures: disabled, connected: connected, modules: .none)
                    && ModuleTable.row(tab: tab.rawValue).map { modules.isRemoved($0.id) } != true
                    && feature?.featureID.map(disabled.contains) != true
            }
            .map(\.0))
    }

    /// What Home's "Not set up" card lists; nil: no card.
    var homeModuleRows: HomeModuleRows? {
        HomeModuleRows.make(
            notSetUp: modules.notSetUp, nextStep: modules.tryModule,
            gettingReady: homeCenter.snapshot?.gettingReady ?? .hidden,
            asksForAI: HomeBackgroundAICard.make(backgroundAI)?.actionTitle != nil,
            hasWorkbench: hasWorkbench, showsWatchman: showsWatchmanOnHome,
            connected: featureVisibility.connectedSources, policy: managedPolicy.policy)
    }

    /// Until the list is read, a Workbench that is set up stands for one.
    private var hasWorkbench: Bool {
        guard let workbenches = workbenchesViewModel, workbenches.listWasRead else {
            return modules.presence(.workbench) == .setUp
        }
        return !workbenches.summaries.isEmpty
    }

    var showsWatchmanOnHome: Bool {
        guard let snapshot = homeCenter.snapshot else { return false }
        return HomeModuleRows.showsWatchman(
            presence: modules.presence(.watchman), isRemoved: modules.isRemoved(.watchman),
            off: snapshot.watchmanOff, failed: snapshot.watchmanFailed)
    }

    /// The sources Brief of the day may show: calendar rows only with a
    /// connected calendar; targets always.
    var homeFeedSourcesAllowed: Set<FeedSource> {
        var allowed = Self.homeFeedAlwaysAllowed
        if featureVisibility.connectedSources.calendar {
            allowed.insert(.calendar)
        }
        return allowed
    }

    /// A first run of onboarding opens Home, whatever the goals.
    func landOnHome() {
        if !showPendingSlackConnect() { selectedDestination = .home }
    }

    /// Opens the Automations tab, with automation `id`'s row selected when given.
    func navigateToAutomations(select id: Int64? = nil) {
        selectedDestination = .automations
        if let id { automationsViewModel?.select(id) }
    }

    /// The Slack Digests Turn on for Home's Getting ready cards (#575); read inside a
    /// view's body, so the card follows it.
    var digestsTurnOnState: DigestsTurnOnState {
        let id = ReadinessFeature.digests.featureID ?? ""
        return DigestsTurnOnState(
            busy: isTurningOnFromEmptyState, isTurningOn: turningOnFeatureID == id,
            error: emptyStateTurnOnError(for: id))
    }

    /// A Home click: a tab, or an item through the tab's own navigate helper.
    /// A tab hidden right now is left to `leaveHiddenTab`, so a stale link
    /// lands on Home.
    func openHomeLink(_ link: HomeLink) { // swiftlint:disable:this cyclomatic_complexity
        switch link {
        case .inbox: selectedDestination = .inbox
        case .permalink(let url): openPermalink(url)
        case .calendarEvent(let id): navigateToCalendarEvent(id)
        case .briefing(let id): navigateToBriefing(id)
        case .targets: selectedDestination = .targets
        case .target(let id): navigateToTarget(id)
        case .workbench(let route): navigateToWorkbench(route)
        case .workbenches: selectedDestination = .workbench
        case .catchUp: selectedDestination = .catchUp
        case let .automationRun(automationID, runID): openAutomationRun(automationID: automationID, runID: runID)
        case let .inboxOutput(id, automationID, runID): openInboxOutput(id, automationID: automationID, runID: runID)
        case .feature(let feature): openFeature(feature)
        case .connect(let source): performEmptyStateAction(.connect(source))
        case .turnOn(let featureID): performEmptyStateAction(.turnOn(featureID: featureID))
        case .usageWatchtower: openUsageWatchtower()
        case .watchmanJournal: Task { await openWatchmanJournal(session: nil) }
        case .watchmanTurnOn: Task { await turnOnWatchman() }
        case .calendar: selectedDestination = .calendar
        case .workbenchWaiting(let projectID): openWorkbenchWaiting(projectID: projectID)
        }
    }

    /// The Workbench tab on `projectID`, with its Waiting for You shown
    /// (`WorkbenchesViewModel.showWaitingForYou`); the plain tab before the
    /// Workbench view model exists.
    private func openWorkbenchWaiting(projectID: Int64) {
        selectedDestination = .workbench
        guard let vm = workbenchesViewModel else { return }
        vm.selectedWorkbenchID = projectID
        Task { await vm.showWaitingForYou(projectID: projectID) }
    }

    /// Home's Watchman tile Turn On: Project setup at Watchman of the most recently
    /// used workbench, or the Workbench tab's explanation with Watchman's line. An
    /// owner who left Home during the read stays where they went.
    /// The tile turns from Turn On to its night on Home's next 30 s tick:
    /// `watchman_workbenches` is written by the CLI, which no observation sees.
    func turnOnWatchman() async {
        let origin = selectedDestination
        let workbenchID = await workbenchesViewModel?.mostRecentWorkbenchID()
        guard selectedDestination == origin else { return }
        if let workbenchID {
            navigateToWorkbench(WorkbenchRoute(projectID: workbenchID, pane: .watchman))
        } else {
            workbenchesViewModel?.showFirstWorkbenchExplanation(forWatchman: true)
            selectedDestination = .workbench
        }
    }

    /// A Slack / mail / Jira permalink, in the browser; only an allowed scheme.
    private func openPermalink(_ url: URL) {
        if AllowedURLSchemes.permits(url) { NSWorkspace.shared.open(url) }
    }

    /// Usage → Watchtower: the tab with tokens and cost (Home's AI spend, the
    /// Progress tab's pointer). The Usage view's tab lives in its
    /// `@AppStorage` key, which a visible Usage view follows too.
    func openUsageWatchtower() {
        UserDefaults.standard.set(UsageView.Tab.watchtower.rawValue, forKey: UsageView.selectedTabKey)
        selectedDestination = .usage
    }

    /// A Getting ready card's Open: the Inbox entry of a feature whose cards
    /// live there, Connections → Jira (Boards) for Jira, Connections →
    /// Linear for Linear, else the feature's tab.
    private func openFeature(_ feature: ReadinessFeature) {
        if let route = InboxRoute.forFeature(feature, today: Self.inboxToday()) {
            openInbox(route)
        } else if feature == .jira {
            openJiraBoards()
        } else if feature == .linear {
            openConnections(.linear)
        } else if let destination = Self.homeDestination(for: feature) {
            selectedDestination = destination
        }
    }

    /// An automation note's Inbox card, selected so its buttons show; the
    /// run in the Automations tab while the Inbox has no view model yet.
    private func openInboxOutput(_ id: Int64, automationID: Int64, runID: Int64) {
        if openInbox(.card(.output(id))) == nil {
            openAutomationRun(automationID: automationID, runID: runID)
        }
    }

    /// Accept / Decline from Home's coach row, through `coach accept|decline
    /// <id> --json`. A success re-reads Home at once (the CLI writes from
    /// another process, which the GRDB observation never sees); a proposal
    /// that changed under the row reloads Home and says so through
    /// `HomeCenter.coachNote` (nil here: one line, not two); any other
    /// failure comes back as text for the row to show. `runner` replaces
    /// the CLI in tests.
    func decideCoachProposal(id: Int64, accept: Bool, runner: (any CLIRunnerProtocol)? = nil) async -> String? {
        guard let runner = runner ?? ProcessCLIRunner.makeDefault() else { return "The command line is not available." }
        do {
            _ = try await runner.run(args: ["coach", accept ? "accept" : "decline", String(id), "--json"])
        } catch {
            if case let CLIRunnerError.nonZeroExit(_, stderr) = error, let failure = CoachFailure.parse(stderr: stderr) {
                if failure.code == "stale" || failure.code == "state_changed" {
                    await homeCenter.rereadNow()
                    homeCenter.showCoachNote(Self.coachChangedLine)
                    return nil
                }
                return failure.error
            }
            return error.localizedDescription
        }
        await homeCenter.rereadNow()
        return nil
    }

    static let coachChangedLine = "That proposal changed — showing the next one"

    /// Opens workbench `workbench`'s Analytics pane (Home's coach row, the
    /// Settings pointer, Project setup): its Project setup screen is
    /// closed and the pane goes on screen.
    func openCoachInAnalytics(workbench id: Int64) {
        guard let vm = workbenchesViewModel, let project = vm.summaries.first(where: { $0.project.id == id })?.project else {
            selectedDestination = .workbench
            return
        }
        selectedDestination = .workbench
        vm.selectedWorkbenchID = id
        vm.closePageScreen(projectID: id)
        Task { await vm.showView(.analytics, project: project) }
    }

    /// Settings' **Open Analytics**: the last-opened workbench with Analytics
    /// on, else the lowest such id (as Home's global proposal); the plain
    /// Workbench tab when none is on.
    func openCoachInAnalyticsFromSettings() async {
        let last = workbenchesViewModel?.selectedWorkbenchID
        let on = (try? await workbenchesViewModel?.dbPool.read { try HomeQueries.analyticsOnWorkbenches($0) }) ?? []
        if let target = CoachHomeRow.targetWorkbench(proposalWorkbench: 0, analyticsOn: on, lastOpened: last) {
            openCoachInAnalytics(workbench: target)
        } else {
            selectedDestination = .workbench
        }
    }

    /// The tab a Getting ready card's Open lands on; nil for the four
    /// features whose cards live in the Inbox (`InboxRoute.forFeature`).
    static func homeDestination(for feature: ReadinessFeature) -> SidebarDestination? {
        switch feature {
        case .slackSync: .statistics
        case .digests, .streamDigests: .digests
        case .tracks, .briefing, .dayPlan, .ideas: nil
        case .peopleCards: .people
        case .memory: .memory
        case .inbox: .inbox
        // The index is the assistant's to search (`search_knowledge`).
        case .knowledgeIndex: .chat
        case .calendar: .calendar
        case .jira: .connections
        case .linear: .connections
        }
    }
}
