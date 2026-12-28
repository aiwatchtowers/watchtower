import AppKit
import ChatUI
import ChatWire
import Foundation
import GRDB
import WatchtowerCore

extension AppState {
    /// A Slack/Google/Jira/email account-list reload: re-resolves the owner
    /// (OWNER-02) and the connected sources the sidebar gates on.
    func accountsChanged() async {
        await refreshOwner()
        await refreshConnectedSources()
    }

    /// Opens the Connections tab:`service`'s detail, or the overview for nil.
    /// `page` selects that page (and closes a Jira drill-in); without one the
    /// service keeps the page it had. A caller outside the main window
    /// (Settings) brings that window forward itself.
    func openConnections(_ service: ConnectionService? = nil, page: ConnectionPage? = nil) {
        selectedConnection = service
        if let service, let page { selectConnectionPage(page, of: service) }
        selectedDestination = .connections
    }

    /// Connections → Jira on Boards: Choose Jira boards, Home's Jira card, a
    /// day plan's Jira item, an agent action's board link.
    func openJiraBoards() {
        openConnections(.jira, page: .boards)
    }

    /// An agent action card's "Open" (the action strip): the row the action
    /// created, or the screen it touched (a board link opens Jira's Boards).
    func openAgentActionDestination(_ destination: AgentActionDestination, openURL: (URL) -> Void = { NSWorkspace.shared.open($0) }) {
        switch destination {
        case .idea(let id): navigateToIdea(id)
        case .target(let id): navigateToTarget(id)
        case .track(let id): navigateToTrack(id)
        case .boards: openJiraBoards()
        case .url(let url): openURL(url)
        }
    }

    /// When the Jira detail re-runs `validateJiraDrillIn`: a site added or
    /// removed, or one whose status changes — a purge keeps the id, turns
    /// the status to "purged" and deletes its boards.
    var jiraDrillInCheckKey: [String] {
        jiraAccountsViewModel?.accounts.map { "\($0.id):\($0.status)" } ?? []
    }

    /// A board profile restored on Jira's detail (the tab shown again) or
    /// kept while the sites change: closed when its site is gone or its row
    /// is no longer in the database. A failed read keeps it (unknown is not
    /// gone); the profile reads its own row.
    func validateJiraDrillIn() async {
        guard case .board(let board) = jiraDrillIn else { return }
        var present = jiraAccountsViewModel?.accounts.contains { Int64($0.id) == board.accountID && !$0.isGone } ?? false
        if present, let pool = databaseManager?.dbPool {
            let query = JiraBoard.filter(Column("account_id") == board.accountID && Column("id") == board.id)
            present = (try? await pool.read { db in try query.fetchCount(db) > 0 }) ?? true
        }
        if !present, jiraDrillIn == .board(board) { jiraDrillIn = nil }
    }

    /// A purge, reconnect or connect route: the service's accounts page
    /// (Jira's Accounts, Slack's Workspaces), or its only page.
    func openConnectionAccounts(_ service: ConnectionService?) {
        openConnections(service, page: service.flatMap(ConnectionPage.accountsPage(for:)))
    }

    /// Whether Jira has a site, so its Boards, People and Sync pages exist.
    var hasJiraSite: Bool { jiraAccountsViewModel?.accounts.isEmpty == false }

    /// The service's pages; the picker shows with more than one.
    func availablePages(_ service: ConnectionService) -> [ConnectionPage] {
        ConnectionPage.pages(for: service, hasJiraSite: hasJiraSite)
    }

    /// The page the service's detail shows; nil for a one-page service.
    func connectionPage(_ service: ConnectionService) -> ConnectionPage? {
        ConnectionPage.resolved(connectionPages[service], in: availablePages(service))
    }

    /// Picks a page (the picker, a deep link); a Jira drill-in closes with it.
    func selectConnectionPage(_ page: ConnectionPage, of service: ConnectionService) {
        connectionPages[service] = page
        if service == .jira { jiraDrillIn = nil }
    }

    /// **Set up for my company** (company screens spec §2.1): the wizard's
    /// page in the Connections detail area; an entry (a Slack setup-record
    /// row, A19) opens it at that entry's step.
    func openCompanySetup(_ entry: CompanySetupWizardModel.Entry? = nil) {
        if let entry { companySetup.request(entry) }
        openConnections(.companySetup)
    }

    /// **Invite colleagues** on a company card (#2184): the company's Invite
    /// page in the Connections detail area, read again on every open.
    func openCompanyInvite(slug: String) {
        companyInvite.prepare(slug: slug)
        openConnections(.companyInvite)
        Task { await companyInvite.load(slug: slug) }
    }

    /// A Slack setup-record row (A19): **Add the link to the app** opens the
    /// wizard at Publish; false leaves the row to plan B's sheet (the other
    /// stages, or a sheet run still going, which the sheet shows).
    func routeSlackSetupRecord(_ record: SlackSetupRecord) -> Bool {
        guard !slackAppSetup.isRunning, let entry = CompanySetupWizardModel.Entry(record: record) else { return false }
        openCompanySetup(entry)
        return true
    }

    /// **Connect this Mac** after Publish; nil (the button hidden) while the
    /// company connect flow — the listener — is not up.
    var connectThisMacAction: (() -> Void)? {
        guard companyConnect != nil else { return nil }
        return { [weak self] in Task { await self?.connectThisMac() } }
    }

    /// Opens the same-bundle confirm (§3.1) for the published company: only
    /// what is not connected yet. Nothing before Publish went through.
    func connectThisMac() async {
        guard let flow = companyConnect, case let .done(published) = companySetup.publishState else { return }
        await flow.connectRest(slug: published.slug)
    }

    /// **Show file in Finder** for the set-aside draft, next to the company setups.
    func showCompanySetupFile(_ name: String) {
        guard let workspace = Constants.activeWorkspaceDir() else { return }
        let file = URL(fileURLWithPath: workspace).appendingPathComponent("company").appendingPathComponent(name)
        NSWorkspace.shared.activateFileViewerSelecting([file])
    }

    /// How often a sidebar click may re-read the accounts for the badge.
    static let connectionAccountsRefreshInterval: TimeInterval = 60

    /// Re-reads every service's accounts: a token expiry, a connect or a
    /// disconnect may have happened in another process (the daemon, the CLI).
    /// The Connections tab calls it on appear.
    func refreshConnectionAccounts(now: Date = Date()) {
        connectionAccountsReadAt = now
        for service in ConnectionService.services { refreshAccounts(of: service) }
        // The details group their accounts by the stored companies: a detail
        // opened straight (a Reconnect hand-off) must not see none (#1887 C3).
        reloadCompanies()
    }

    /// The badge's re-read on a sidebar click: at most once a minute.
    func refreshConnectionAccountsIfStale(now: Date = Date()) {
        if let last = connectionAccountsReadAt, now.timeIntervalSince(last) < Self.connectionAccountsRefreshInterval { return }
        refreshConnectionAccounts(now: now)
    }

    private func refreshAccounts(of service: ConnectionService) {
        switch service {
        case .slack: slackAccountsViewModel?.refresh()
        case .google: googleAccountsViewModel?.refresh()
        case .email: emailAccountsViewModel?.refresh()
        case .calendar: calendarAccountsViewModel?.refresh()
        case .jira: jiraAccountsViewModel?.refresh()
        case .linear: linearAccountsViewModel?.refresh()
        case .quickConnections: externalConnectionsViewModel?.refresh()
        case .companySetup, .companyInvite: break
        }
    }

    /// Re-consents one Slack account from a failed send's card ("sign in
    /// again to grant send"): the same route as Connections → Slack →
    /// Reconnect (`slack login --account <id>`, or the connect flow, plan B
    /// A7). A route that continues on Connections → Slack (the flow in the
    /// browser, or the connect section) is `.handedOff`, never "done": the
    /// grant exists only once that flow connects.
    func reconnectSlack(accountID: Int64) async -> SlackReconnectOutcome {
        guard let vm = slackAccountsViewModel else {
            return .failed("Slack accounts are not loaded yet — open Connections → Slack.")
        }
        if vm.accounts.isEmpty {
            await vm.refreshAsync()
            // A failed read is not "no longer connected": say what failed.
            if vm.accounts.isEmpty, let readError = vm.readError { return .failed(readError) }
        }
        guard let account = vm.accounts.first(where: { $0.id == accountID }) else {
            return .failed("Slack account #\(accountID) is no longer connected.")
        }
        return reconnectOutcome(await vm.relogin(account, forCard: true))
    }

    /// How a card's Reconnect ended, from its own attempt's outcome; a
    /// hand-off brings Connections → Slack forward, where the flow's sheet
    /// and the connect section live. A sign-in the owner cancelled
    /// (`cancelCardSlackSignIn`, or Cancel on its Connections row) is
    /// `.cancelled`: no note, the card offers Reconnect Slack again.
    func reconnectOutcome(_ outcome: SlackAccountsViewModel.SignInOutcome) -> SlackReconnectOutcome {
        switch outcome {
        case .signedIn: return .signedIn
        case .cancelled: return .cancelled
        case let .failed(reason): return .failed(reason.isEmpty ? "Slack did not start the sign-in." : reason)
        case .handedOff:
            openConnections(.slack, page: .workspaces)
            bringMainWindowForward()
            return .handedOff
        }
    }

    /// Every service, in the overview's order.
    var connectionSummaries: [ConnectionSummary] {
        ConnectionService.services.map(connectionSummary)
    }

    /// The Connections row's badge: services that need the owner.
    var connectionsAttentionCount: Int {
        ConnectionSummary.attentionCount(connectionSummaries)
    }

    func connectionSummary(_ service: ConnectionService) -> ConnectionSummary {
        ConnectionSummary(
            service: service,
            accounts: connectionAccounts(service),
            readError: connectionReadError(service),
            blocked: !PolicySourceMap.allowed(service.rawValue, policy: managedPolicy.policy),
            notice: service == .slack ? slackOverviewNotice : companyBannerCardLine(service)
        )
    }

    /// "Shared app retiring" while an account syncs through the retired
    /// shared app (screens spec §5); not a problem.
    private var slackOverviewNotice: String? {
        guard let vm = slackAccountsViewModel else { return nil }
        return SlackModePresentation.overviewStatusLine(
            accounts: vm.accounts, sharedAppAccountIDs: vm.sharedAppAccountIDs)
    }

    private func connectionReadError(_ service: ConnectionService) -> String? {
        switch service {
        case .slack: slackAccountsViewModel?.readError
        case .google: googleAccountsViewModel?.readError
        case .email: emailAccountsViewModel?.readError
        case .calendar: calendarAccountsViewModel?.readError
        case .jira: jiraAccountsViewModel?.readError
        case .linear: linearAccountsViewModel?.readError
        case .quickConnections: externalConnectionsViewModel?.readError
        case .companySetup, .companyInvite: nil
        }
    }

    /// nil while the service's view model is not loaded.
    private func connectionAccounts(_ service: ConnectionService) -> [ConnectionAccountState]? {
        switch service {
        case .slack: slackAccountsViewModel?.accounts.map(ConnectionAccountState.init)
        case .google: googleAccountsViewModel?.accounts.map(ConnectionAccountState.init)
        case .email: emailAccountsViewModel?.accounts.map(ConnectionAccountState.init)
        case .calendar: calendarAccountsViewModel?.accounts.map(ConnectionAccountState.init)
        case .jira: jiraAccountsViewModel?.accounts.map(ConnectionAccountState.init)
        case .linear: linearAccountsViewModel?.accounts.map(ConnectionAccountState.init)
        case .quickConnections: externalConnectionsViewModel?.connections.map(ConnectionAccountState.init)
        case .companySetup, .companyInvite: []
        }
    }
}
