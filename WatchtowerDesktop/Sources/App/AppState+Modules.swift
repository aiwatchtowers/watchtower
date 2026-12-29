import Foundation
import GRDB
import WatchtowerCore

/// The module store's wiring: its four reads, the switches and where Try leads.
extension AppState {
    func makeModuleStateStore() -> ModuleStateStore {
        ModuleStateStore(manager: featureManager, environment: ModuleStateStore.Environment(
            featuresRead: { [featureVisibility] in featureVisibility.isLoaded },
            sourcesRead: { [featureVisibility] in featureVisibility.sourcesRead },
            inputs: { [weak self] in self?.moduleInputs },
            policy: { [managedPolicy] in managedPolicy.policy },
            turnOn: { [weak self] in await self?.turnOnModule($0) },
            restart: { [weak self] in try await self?.restartAfterRemove() },
            open: { [weak self] in self?.openModuleStep($0, of: $1) },
            onRemoved: { [weak self] row in
                if let tab = row.tab, self?.selectedDestination.rawValue == tab { self?.selectedDestination = .home }
            }
        ))
    }

    func startModules(pool: DatabasePool) {
        modules.start(pool: pool)
        readinessCenter.onModuleOutputs = { [weak self] in
            await self?.modules.outputsChanged($0)
            await self?.rereadModuleSources()
        }
    }

    /// The switches and the sources as they are now, not as the center saw
    /// them: it follows a change a moment later, and until then the store
    /// would judge by the values from before the first read.
    private var moduleInputs: ReadinessInputs? {
        guard var inputs = readinessCenter.inputs else { return nil }
        inputs.disabledFeatureIDs = featureVisibility.disabledFeatureIDs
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

    /// Try's Turn on. A switch that is on but staged off in Settings reads as
    /// off, and nothing would happen: the reason says so.
    private func turnOnModule(_ ids: [String]) async -> String? {
        if let error = await setBuiltinEnabled(ids, on: true) { return error }
        guard ids.contains(where: featureManager.disabledFeatureIDs.contains) else { return nil }
        return ids.contains { featureManager.pending[$0] == false } ? Self.featureStagedInSettings : Self.featureChangesBusy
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
