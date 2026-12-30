import Foundation
import GRDB
import WatchtowerCore

/// The module store's wiring: its four reads, the switches, where Try leads
/// and the modules' tabs.
extension AppState {
    func makeModuleStateStore() -> ModuleStateStore {
        ModuleStateStore(manager: featureManager, environment: ModuleStateStore.Environment(
            featuresRead: { [featureVisibility] in featureVisibility.isLoaded },
            sourcesRead: { [featureVisibility] in featureVisibility.sourcesRead },
            inputs: { [weak self] in self?.moduleInputs },
            policy: { [managedPolicy] in managedPolicy.policy },
            turnOn: { [weak self] in await self?.setBuiltinEnabled($0, on: true) },
            restart: { [weak self] in try await self?.restartAfterRemove() },
            open: { [weak self] in self?.openModuleStep($0, of: $1) },
            removalBlocker: { [weak self] in self?.removalBlocker(of: $0) },
            onRemoved: { [weak self] row in
                if let tab = row.tab, self?.selectedDestination.rawValue == tab { self?.selectedDestination = .home }
            }
        ))
    }

    /// The one answer to "is this module's tab in the menu", for the menu, the
    /// icons, the links and the way back to Home. A module that was never used
    /// keeps its tab, which explains it; a removed one has none.
    var moduleTabs: ModuleTabs {
        var tabs = ModuleTabs()
        for row in ModuleTable.rows {
            guard let tab = row.tab.flatMap(SidebarDestination.init(rawValue:)) else { continue }
            tabs.modes[tab] = tabMode(row.id)
        }
        return tabs
    }

    private func tabMode(_ id: ModuleID) -> ModuleTabs.Mode? {
        if modules.isRemoved(id) { return isNeededWhileRemoved(id) ? .shown : .hidden }
        return switch modules.presence(id) {
        case .notSetUp, .closedByOrganization, .gettingReady: .shown
        case .unknown, .setUp, .removed: nil
        }
    }

    /// Workbench while Watchman's Try explains the first one, and from the
    /// moment there is a workbench: the module is marked set up a little
    /// later; also while its tab lists a terminal, which Undo may bring back
    /// after Remove. Digests is the only list of decisions (spec C126, C128).
    private func isNeededWhileRemoved(_ id: ModuleID) -> Bool {
        switch id {
        case .workbench:
            workbenchesViewModel.map { $0.explainsForWatchman || !$0.summaries.isEmpty || !$0.standaloneSessions.isEmpty } ?? false
        case .digests: modules.holdsDecisions
        default: false
        }
    }

    /// Why Remove may not go on (spec C127). Asks the database: the tab's own
    /// list may not have been read yet. After a refusal the store asks again
    /// whenever a session is deleted here.
    private func removalBlocker(of row: ModuleRow) -> String? {
        guard row.id == .workbench, let workbenches = workbenchesViewModel else { return nil }
        do {
            let terminals = try workbenches.dbPool.read { try TerminalSessionQueries.fetchStandalone($0) }
            guard !workbenches.withoutPendingDeletes(terminals).isEmpty else { return nil }
            workbenches.onPendingDeletesChanged = { [weak self] _ in self?.modules.recheckRefusals() }
            return Self.terminalsKeepWorkbench
        } catch {
            return "Could not check for open terminals, so Workbench was not removed: \(ModuleStateStore.reason(error))"
        }
    }

    private static let terminalsKeepWorkbench =
        "Delete the terminals in this tab first. They have no other place."

    func startModules(pool: DatabasePool) {
        modules.start(pool: pool)
        readinessCenter.onModuleOutputs = { [weak self] in
            await self?.modules.outputsChanged($0)
            await self?.rereadModuleSources()
        }
    }

    /// The switches and the sources as they are now, not as the center saw
    /// them: it follows a change a moment later, and until then the store
    /// would judge by the values from before the first read. The switches are
    /// the saved ones: a change staged in Settings and not saved is not in
    /// force, so it neither sets a module up nor turns it off.
    private var moduleInputs: ReadinessInputs? {
        guard var inputs = readinessCenter.inputs else { return nil }
        inputs.disabledFeatureIDs = featureManager.savedDisabledFeatureIDs
        inputs.connected = featureVisibility.connectedSources
        return inputs
    }

    /// With each readiness read, so on every tick: a features list or sources
    /// whose first read failed are read again, or nothing would ever be said
    /// about a module (spec C32).
    private func rereadModuleSources() async {
        if !featureVisibility.sourcesRead { await refreshConnectedSources() }
        if !featureVisibility.isLoaded, featureManager.loadError != nil, !featureManager.isApplying {
            await featureManager.load()
        }
    }

    /// Remove's restart. The module leaves the screen at once, so a failure
    /// goes to the app-wide banner, set as it happens (`setBuiltinEnabled`
    /// says why not later).
    private func restartAfterRemove() async throws {
        do {
            try await restartOnChain(daemonControl)
        } catch {
            daemonStartFailure = Self.daemonRestartFailureText(error)
            throw error
        }
    }

    /// Where Try leads when the step is not a switch. No step opens a macOS
    /// panel: Workbench and Watchman open their own explanation.
    func openModuleStep(_ step: ModuleStep, of row: ModuleRow) {
        switch step {
        case .turnOn: break // the store's own
        case .connect(let sources):
            openConnectionAccounts(Self.connection(for: sources, policy: managedPolicy.policy))
        case .connectFullSlack: openConnectionAccounts(.slack)
        case .chooseJiraBoards: openJiraBoards()
        case .allowBackgroundAI: presentBackgroundAIConsent()
        case .explain:
            if row.id == .watchman {
                Task { await turnOnWatchman() }
            } else {
                workbenchesViewModel?.showFirstWorkbenchExplanation()
                selectedDestination = .workbench
            }
        }
    }

    /// The page of the one service that would do; nil, the overview, when
    /// there is a choice.
    static func connection(for sources: Set<ModuleSource>, policy: ManagedPolicy) -> ConnectionService? {
        let services = Set(sources.flatMap { source -> [ConnectionService] in
            switch source {
            case .slack: [.slack]
            case .mail: [.google, .email]
            case .calendar: [.google, .calendar]
            case .jira: [.jira]
            case .linear: [.linear]
            }
        }).filter { PolicySourceMap.allowed($0.rawValue, policy: policy) }
        if sources == [.calendar], services.contains(.calendar) { return .calendar }
        return services.count == 1 ? services.first : nil
    }
}
