import Foundation
import Observation

/// What Continue on the Goals step does to the outside world, injected so
/// the ordering and the exactly-once workspace init are testable.
package struct OnboardingGoalsActions {
    /// `watchtower workspace init --json`.
    package var initWorkspace: () async throws -> Void
    /// `watchtower config set digest.language <name>`.
    package var setLanguage: (String) async throws -> Void
    /// Applies the feature selection; returns the failure to show (nil when
    /// every change landed) and whether any feature actually changed.
    package var applyFeatures: (OnboardingFeatureSelection) async -> (failure: String?, changed: Bool)
    /// Whether the config has no `sync.initial_history_days` yet — read
    /// before `workspace init`, which fills in Go's default.
    package var historyDepthUnset: @MainActor () -> Bool
    /// `watchtower config set sync.initial_history_days <days>`.
    package var setHistoryDepth: (Int) async throws -> Void
    /// Writes the chosen agent: `workbench.default_agent` when it differs,
    /// then `ai.provider` (last, so a failed write leaves it unset).
    package var saveAgent: (String) async throws -> Void

    package init(
        initWorkspace: @escaping () async throws -> Void,
        setLanguage: @escaping (String) async throws -> Void,
        applyFeatures: @escaping (OnboardingFeatureSelection) async -> (failure: String?, changed: Bool),
        historyDepthUnset: @escaping @MainActor () -> Bool = { false },
        setHistoryDepth: @escaping (Int) async throws -> Void = { _ in },
        saveAgent: @escaping (String) async throws -> Void = { _ in }
    ) {
        self.initWorkspace = initWorkspace
        self.setLanguage = setLanguage
        self.applyFeatures = applyFeatures
        self.historyDepthUnset = historyDepthUnset
        self.setHistoryDepth = setHistoryDepth
        self.saveAgent = saveAgent
    }
}

/// Onboarding's Goals step: the goals and feature selection, the assistant
/// language, the AI agent choice and Continue. Lives in `AppState` so the
/// selection survives the Customize screen and a running check or Continue
/// survives the step re-rendering.
@MainActor
@Observable
package final class OnboardingGoalsModel {
    /// The goals of the last successful Continue, which the route of a
    /// relaunch (`OnboardingStateMachineV2.settle`) and the step indicator
    /// read — never the live checkboxes, so the dots do not move while the
    /// owner is still picking.
    package static let goalsKey = "onboarding_v2_goals"
    /// The live choice (`OnboardingFeatureSelection.kept`), written on every
    /// change so a quit loses neither the ticks nor the Customize switches.
    /// Never read for the route or the step dots.
    package static let draftKey = "onboarding_v2_goals_draft"
    /// What a finished install with no record of saved goals reads as
    /// (`adoptFinishedInstall`): the goals chosen in advance before a first
    /// run started empty.
    private static let unrecordedGoals: Set<OnboardingGoal> = [.workCommunication, .tasksAndJira, .meetings, .development]
    /// The Slack history the first sync fetches when nothing set it: the
    /// old onboarding's default pick, kept so a fresh install syncs as much
    /// as it used to.
    package static let defaultHistoryDays = 3

    /// Empty on a first run (quiet start D6): the owner chooses, nothing is
    /// chosen for them.
    package var selection: OnboardingFeatureSelection {
        didSet {
            if keepsChoice { defaults.set(selection.kept, forKey: Self.draftKey) }
        }
    }
    /// An English language name, the `digest.language` value Continue writes.
    package var language: String
    /// The Customize features screen is showing in place of the goals.
    package var isCustomizingFeatures = false
    package private(set) var agentChoice = OnboardingAgentChoice()
    /// A per-agent check is in flight (the choice shows it).
    package var isCheckingAgents: Bool { agentChoice.checkInFlight }
    package private(set) var isContinuing = false
    package private(set) var continueError: String?
    package private(set) var savedGoals: Set<OnboardingGoal>
    /// A Continue of this run changed the config (language, history depth)
    /// or a feature: the daemon needs a restart to pick it up.
    package private(set) var wroteChanges = false

    @ObservationIgnored private let defaults: UserDefaults
    /// Off while the app, not the owner, sets `selection`.
    @ObservationIgnored private var keepsChoice = true
    @ObservationIgnored private let checkAgents: () async -> OnboardingAgentCheckResult
    /// The tiles' agents alone, for a pick a passing pending agent must not hide.
    @ObservationIgnored private let checkTiles: (() async -> OnboardingAgentCheckResult)?
    @ObservationIgnored private let configuredProvider: () -> String?
    /// `ai.provider` when the last check started, and at the owner's last
    /// tap: Continue compares them with the config (`providerOvertaken`).
    /// "" is an unset provider, nil no check or tap yet.
    @ObservationIgnored private var checkedProvider: String?
    @ObservationIgnored private var pickedProvider: String?
    @ObservationIgnored private let actions: OnboardingGoalsActions
    @ObservationIgnored private var cliCheckGeneration = 0
    /// The check in flight; a second request joins it instead of running
    /// another `ai test`.
    @ObservationIgnored private var cliCheckTask: Task<Void, Never>?
    /// A check ran (or runs) since the last setup start: the step
    /// re-appearing (Goals ↔ Customize) does not run another.
    @ObservationIgnored private var cliCheckStarted = false
    /// Called on the main actor when Continue switched the AI provider, so
    /// the owner of state that snapshotted the old one can follow.
    @ObservationIgnored package var onProviderSwitched: ((String) -> Void)?
    /// Called on the main actor when a check ended a running sign-in: the
    /// owner of its terminal stops the process.
    @ObservationIgnored package var onSignInClosed: (() -> Void)?
    @ObservationIgnored private var languagePrepared = false
    /// The language the config already holds on a re-run; Continue writes
    /// the language only when it differs.
    @ObservationIgnored private var configuredLanguage: String?
    /// Set once `workspace init` succeeded: a second Continue (back from
    /// Connect) does not run it again.
    @ObservationIgnored private var workspaceReady = false

    package init(
        defaults: UserDefaults = .standard,
        systemLanguage: String = AssistantLanguageCatalog.systemDefault().englishName,
        checkAgents: @escaping () async -> OnboardingAgentCheckResult,
        checkTiles: (() async -> OnboardingAgentCheckResult)? = nil,
        configuredProvider: @escaping () -> String?,
        actions: OnboardingGoalsActions
    ) {
        self.defaults = defaults
        self.checkAgents = checkAgents
        self.checkTiles = checkTiles
        self.configuredProvider = configuredProvider
        self.actions = actions
        let saved = Self.recordedGoals(in: defaults) ?? []
        savedGoals = saved
        selection = OnboardingFeatureSelection(kept: defaults.object(forKey: Self.draftKey))
            ?? OnboardingFeatureSelection(goals: saved)
        language = systemLanguage
    }

    /// The goals the last Continue saved; nil when none ever did.
    private static func recordedGoals(in defaults: UserDefaults) -> Set<OnboardingGoal>? {
        defaults.stringArray(forKey: goalsKey).map { Set($0.compactMap(OnboardingGoal.init(rawValue:))) }
    }

    /// Launch found onboarding finished. Without a record of saved goals the
    /// install reads as all four, as it did before a first run started empty:
    /// the saved goals decide the meeting model's download and the order of
    /// the Learn cards. In memory only, so the stand-in is never taken for the
    /// owner's choice; a saved empty choice is one and stays. What the setup
    /// kept is not used.
    package func adoptFinishedInstall() {
        savedGoals = Self.recordedGoals(in: defaults) ?? Self.unrecordedGoals
        replaceSelection(OnboardingFeatureSelection(goals: savedGoals))
    }

    private func replaceSelection(_ new: OnboardingFeatureSelection) {
        keepsChoice = false
        selection = new
        keepsChoice = true
    }

    /// The route the indicator and a relaunch follow.
    package var route: OnboardingRoute {
        OnboardingRoute(goals: savedGoals)
    }

    package var canContinue: Bool {
        agentChoice.canContinue && !isContinuing && !isCheckingAgents
    }

    /// Called when the step appears: adopts an already configured language
    /// once (a setup re-run keeps the owner's choice instead of the macOS
    /// default), and runs the CLI check once per setup run — Check again is
    /// the owner's way to repeat it.
    package func prepareGoalsStep(configuredLanguage: String?) async {
        if !languagePrepared {
            languagePrepared = true
            if let configured = configuredLanguage?.trimmingCharacters(in: .whitespaces), !configured.isEmpty {
                language = configured
            }
        }
        guard !cliCheckStarted else {
            await cliCheckTask?.value
            return
        }
        await runAgentCheck()
    }

    /// Check again. Joins a check already in flight. A check that finishes
    /// after `prepareForRerun` reset the step is dropped, so a slow old run
    /// cannot overwrite a later result. Never writes the config.
    package func runAgentCheck() async {
        if let cliCheckTask {
            await cliCheckTask.value
            return
        }
        cliCheckStarted = true
        cliCheckGeneration += 1
        let generation = cliCheckGeneration
        agentChoice.checkStarted()
        let task = Task { [checkAgents, checkTiles] in
            var result: OnboardingAgentCheckResult
            // This run met a change of the provider.
            var overtook = false
            repeat {
                guard generation == cliCheckGeneration else { return }
                if closingSignIn({ adoptConfiguredProvider() }) { overtook = true }
                result = await checkAgents()
                guard generation == cliCheckGeneration else { return }
                if let checkTiles, agentChoice.picked, result.otherProvider != nil, result.otherProviderFailure == nil,
                   overtook || OnboardingAgentChoice.isPendingAgent(checkedProvider) {
                    // The owner's tap wins over the pending agent, and over
                    // the provider Settings set before it, unless it is not
                    // ready: that would block the step while the configured
                    // provider works.
                    let tiles = await checkTiles()
                    guard generation == cliCheckGeneration else { return }
                    if let selected = agentChoice.selected, tiles.statuses[selected] == .ready { result = tiles }
                }
                // Changed while the check ran: the answer is about the old one.
            } while OnboardingAgentChoice.overtaken(checkedProvider, by: configuredProvider())
            agentChoice.statuses = result.statuses
            agentChoice.installs = result.installs
            agentChoice.otherProvider = result.otherProvider
            agentChoice.otherProviderFailure = result.otherProviderFailure
            agentChoice.otherIsPendingAgent = result.otherProvider != nil
                && OnboardingAgentChoice.isPendingAgent(checkedProvider)
            agentChoice.applyLoginProbe(outdated: result.outdated)
            closingSignIn {
                agentChoice.applyDefault(configured: configuredProvider())
                agentChoice.settleSignIn()
            }
            agentChoice.checkFinished()
            cliCheckTask = nil
        }
        cliCheckTask = task
        await task.value
    }

    package func pickAgent(_ agent: OnboardingAgentChoice.Agent) {
        guard agentChoice.status(agent) != .forbidden else { return }
        agentChoice.pick(agent)
        pickedProvider = configuredProvider() ?? ""
    }

    /// Settings changed `ai.provider` after the check, or after the owner's
    /// tap when there is one: the later choice wins.
    private var providerOvertaken: Bool {
        OnboardingAgentChoice.overtaken(agentChoice.picked ? pickedProvider : checkedProvider, by: configuredProvider())
    }

    /// A check starts on the provider configured now; what the step held
    /// about an overtaken one goes. True when there was one.
    private func adoptConfiguredProvider() -> Bool {
        let now = configuredProvider() ?? ""
        let keepingPick = !OnboardingAgentChoice.overtaken(pickedProvider, by: now)
        let overtaken = (agentChoice.picked && !keepingPick) || OnboardingAgentChoice.overtaken(checkedProvider, by: now)
        if overtaken { agentChoice.dropOvertaken(keepingPick: keepingPick, configured: now) }
        checkedProvider = now
        return overtaken
    }

    /// Runs `change` and reports a running sign-in it ended.
    @discardableResult
    private func closingSignIn<T>(_ change: () -> T) -> T {
        let wasRunning = agentChoice.signIn == .running
        let value = change()
        if wasRunning, agentChoice.signIn != .running { onSignInClosed?() }
        return value
    }

    /// Watchtower became the active app: the owner may have installed or
    /// signed in somewhere else, or changed the provider in Settings. Checks
    /// only while Continue is blocked or its provider was overtaken, and no
    /// sign-in terminal runs.
    package func windowBecameActive() async {
        guard agentChoice.signIn != .running else { return }
        // Continue's own write is not a change in Settings.
        guard !agentChoice.canContinue || (!isContinuing && providerOvertaken) else { return }
        await runAgentCheck()
    }

    package func signInStarted() { agentChoice.signInStarted() }

    /// Exit 0 checks again. A check already in flight started before the
    /// login and may miss it: it is awaited, then a fresh one runs.
    package func signInEnded(exitCode: Int32?) async {
        agentChoice.signInEnded(exitCode: exitCode)
        guard exitCode == 0 else { return }
        if let cliCheckTask { await cliCheckTask.value }
        await runAgentCheck()
    }

    package func signInStopped() { agentChoice.signInStopped() }

    /// The step went away with the terminal running (its process ended).
    package func signInLeft() { agentChoice.signInLeft() }

    /// "Run setup again": the step starts over as if just shown — the CLI is
    /// checked again, the configured language adopted again, no error or
    /// Customize screen left from the last run. The goals and selection stay.
    package func prepareForRerun() {
        cliCheckGeneration += 1
        cliCheckTask = nil
        cliCheckStarted = false
        agentChoice = OnboardingAgentChoice()
        checkedProvider = nil
        pickedProvider = nil
        continueError = nil
        languagePrepared = false
        configuredLanguage = nil
        isCustomizingFeatures = false
        wroteChanges = false
    }

    /// "Run setup again" starts from what is in effect now: the feature set
    /// (`OnboardingFeatureSelection.current`) and the configured language
    /// (`language`, English when the config names none — Go's default),
    /// never the macOS default. What an earlier setup kept is dropped.
    package func seedForRerun(enabledFeatureIDs: Set<String>, language: String) {
        prepareForRerun()
        replaceSelection(.current(enabledIDs: enabledFeatureIDs, savedGoals: savedGoals))
        defaults.removeObject(forKey: Self.draftKey)
        self.language = language
        configuredLanguage = language
        languagePrepared = true
    }

    package func toggleGoal(_ goal: OnboardingGoal) {
        if selection.goals.contains(goal) {
            selection.goals.remove(goal)
        } else {
            selection.goals.insert(goal)
        }
    }

    /// Continue: the workspace first when there is no Slack account (the
    /// features CLI and the Connect step's account sheets need one), then
    /// the language, then the features. Stops at the first failure with
    /// `continueError` set and returns nil; on success persists the goals and
    /// returns the route to advance by. Zero goals is allowed: only the
    /// always-on features stay on. The kept choice (`draftKey`) stays, because
    /// the saved goals hold no switches and the owner may come Back. When Settings changed the provider under the
    /// step (`providerOvertaken`) it checks the new one and returns nil, and
    /// the owner presses Continue again: before the first write nothing is
    /// written, after the last one the goals are not saved.
    package func submit(hasSlackAccount: Bool) async -> OnboardingRoute? {
        guard canContinue else { return nil }
        if providerOvertaken {
            continueError = nil
            await runAgentCheck()
            return nil
        }
        isContinuing = true
        continueError = nil
        defer { isContinuing = false }

        let historyUnset = actions.historyDepthUnset()
        if let provider = agentChoice.providerToSave(configured: configuredProvider()) {
            do {
                try await actions.saveAgent(provider)
            } catch {
                continueError = OnboardingAgentChoice.saveFailure + " " + error.localizedDescription
                return nil
            }
            wroteChanges = true
            checkedProvider = provider
            pickedProvider = provider
            onProviderSwitched?(provider)
        }
        if !hasSlackAccount && !workspaceReady {
            do {
                try await actions.initWorkspace()
                workspaceReady = true
            } catch {
                continueError = "Could not create the workspace: \(error.localizedDescription)"
                return nil
            }
        }
        if historyUnset {
            do {
                try await actions.setHistoryDepth(Self.defaultHistoryDays)
                wroteChanges = true
            } catch {
                continueError = "Could not save the history depth: \(error.localizedDescription)"
                return nil
            }
        }
        do {
            if language != configuredLanguage {
                try await actions.setLanguage(language)
                configuredLanguage = language
                wroteChanges = true
            }
        } catch {
            continueError = "Could not save the assistant language: \(error.localizedDescription)"
            return nil
        }
        let applied = await actions.applyFeatures(selection)
        if applied.changed { wroteChanges = true }
        if let failure = applied.failure {
            continueError = failure
            return nil
        }
        // Settings may have changed the provider while the steps above ran.
        if providerOvertaken {
            isContinuing = false
            await runAgentCheck()
            return nil
        }
        savedGoals = selection.goals
        defaults.set(selection.goals.map(\.rawValue).sorted(), forKey: Self.goalsKey)
        return route
    }
}
