import XCTest
@testable import WatchtowerCore
import WatchtowerTestSupport

@MainActor
final class OnboardingGoalsModelTests: XCTestCase {
    private var suiteName: String!
    private var defaults: UserDefaults!
    private var spy = Spy()

    /// What the model's injected closures saw and should answer.
    @MainActor
    private final class Spy {
        var calls: [String] = []
        var cliResult = OnboardingGoalsModelTests.claudeReady
        var configured: String? = "claude"
        var saveError: Error?
        var workspaceError: Error?
        var languageError: Error?
        var featuresFailure: String?
        var appliedSelection: OnboardingFeatureSelection?
        var historyUnset = false
        var featuresChanged = false
        /// Runs inside `applyFeatures`: what Settings does meanwhile.
        var onFeatures: ((Spy) -> Void)?
    }

    private static let claudeReady = OnboardingAgentCheckResult(
        statuses: [.claude: .ready, .codex: .notInstalled, .opencode: .notInstalled, .agy: .notInstalled, .copilot: .notInstalled]
    )
    private static let bothReady = OnboardingAgentCheckResult(
        statuses: [.claude: .ready, .codex: .ready, .opencode: .notInstalled, .agy: .notInstalled, .copilot: .notInstalled]
    )
    private static let noneInstalled = OnboardingAgentCheckResult(
        statuses: [.claude: .notInstalled, .codex: .notInstalled, .opencode: .notInstalled, .agy: .notInstalled, .copilot: .notInstalled]
    )

    private struct Failure: LocalizedError {
        let errorDescription: String?
    }

    override func setUp() {
        super.setUp()
        suiteName = "OnboardingGoalsModelTests-\(UUID().uuidString)"
        defaults = UserDefaults(suiteName: suiteName)
        spy = Spy()
    }

    override func tearDown() {
        defaults.removePersistentDomain(forName: suiteName)
        super.tearDown()
    }

    private func makeModel(
        systemLanguage: String = "Russian",
        checkTiles: (() async -> OnboardingAgentCheckResult)? = nil,
        checkAgents: (() async -> OnboardingAgentCheckResult)? = nil
    ) -> OnboardingGoalsModel {
        let spy = self.spy
        return OnboardingGoalsModel(
            defaults: defaults,
            systemLanguage: systemLanguage,
            checkAgents: checkAgents ?? { spy.cliResult },
            checkTiles: checkTiles,
            configuredProvider: { spy.configured },
            actions: OnboardingGoalsActions(
                initWorkspace: {
                    spy.calls.append("workspace init")
                    if let error = spy.workspaceError { throw error }
                },
                setLanguage: {
                    spy.calls.append("language \($0)")
                    if let error = spy.languageError { throw error }
                },
                applyFeatures: {
                    spy.calls.append("features")
                    spy.appliedSelection = $0
                    spy.onFeatures?(spy)
                    return (spy.featuresFailure, spy.featuresChanged)
                },
                historyDepthUnset: { spy.historyUnset },
                setHistoryDepth: { spy.calls.append("history \($0)") },
                saveAgent: {
                    spy.calls.append("agent \($0)")
                    if let error = spy.saveError { throw error }
                    spy.configured = $0 // Continue reads the config again
                }
            )
        )
    }

    private func readyModel() async -> OnboardingGoalsModel {
        let model = makeModel()
        await model.prepareGoalsStep(configuredLanguage: nil)
        return model
    }

    // MARK: - Defaults

    /// Quiet start D6: nothing is chosen for the owner.
    func testFirstRunStartsEmpty() {
        let model = makeModel()
        XCTAssertEqual(model.selection.goals, [])
        XCTAssertEqual(model.savedGoals, [])
        XCTAssertEqual(model.selection.enabledFeatureIDs, OnboardingFeaturePlan.alwaysOnFeatureIDs)
        XCTAssertFalse(model.selection.isCustomized)
        XCTAssertEqual(model.language, "Russian")
    }

    func testConfiguredLanguageWinsOnceOverTheMacDefault() async {
        let model = makeModel()
        await model.prepareGoalsStep(configuredLanguage: "Polish")
        XCTAssertEqual(model.language, "Polish")
        model.language = "German"
        await model.prepareGoalsStep(configuredLanguage: "Polish")
        XCTAssertEqual(model.language, "German", "a re-appearing step must not undo the owner's pick")
    }

    func testBlankConfiguredLanguageKeepsTheMacDefault() async {
        let model = makeModel()
        await model.prepareGoalsStep(configuredLanguage: "  ")
        XCTAssertEqual(model.language, "Russian")
    }

    // MARK: - Continue gate per agent check

    func testContinueIsBlockedWhileChecking() {
        let model = makeModel()
        XCTAssertFalse(model.canContinue)
    }

    func testContinueUnlocksWhenAnAgentIsReady() async {
        let model = await readyModel()
        XCTAssertEqual(model.agentChoice.selected, .claude)
        XCTAssertTrue(model.canContinue)
    }

    func testContinueStaysBlockedWhenNothingIsInstalled() async {
        spy.cliResult = Self.noneInstalled
        let model = await readyModel()
        XCTAssertFalse(model.canContinue)
        let route = await model.submit(hasSlackAccount: false)
        XCTAssertNil(route)
        XCTAssertEqual(spy.calls, [], "a blocked Continue writes nothing")
    }

    func testCheckAgainUnlocksAfterTheOwnerFixedTheCLI() async {
        spy.cliResult = Self.noneInstalled
        let model = await readyModel()
        spy.cliResult = Self.claudeReady
        await model.runAgentCheck()
        XCTAssertTrue(model.canContinue)
    }

    func testCheckAppliesResultAndDefault() async {
        spy.configured = nil
        spy.cliResult = Self.bothReady
        let model = await readyModel()
        XCTAssertEqual(model.agentChoice.selected, .claude)
        XCTAssertTrue(model.canContinue)
    }

    func testCheckNeverWrites() async {
        spy.configured = nil
        spy.cliResult = Self.bothReady
        var reported: [String] = []
        let model = makeModel()
        model.onProviderSwitched = { reported.append($0) }
        await model.prepareGoalsStep(configuredLanguage: nil)
        XCTAssertEqual(spy.calls, [])
        XCTAssertFalse(model.wroteChanges)
        XCTAssertEqual(reported, [])
    }

    func testContinueSavesTheChangedPickFirst() async {
        spy.cliResult = Self.bothReady
        let model = makeModel()
        var reported: [String] = []
        model.onProviderSwitched = { reported.append($0) }
        await model.prepareGoalsStep(configuredLanguage: nil)
        model.pickAgent(.codex)
        let route = await model.submit(hasSlackAccount: false)
        XCTAssertNotNil(route)
        XCTAssertEqual(Array(spy.calls.prefix(2)), ["agent codex", "workspace init"])
        XCTAssertEqual(reported, ["codex"])
        XCTAssertTrue(model.wroteChanges)
    }

    func testContinueSkipsAnUnchangedAgent() async {
        spy.cliResult = Self.bothReady
        let model = makeModel()
        await model.prepareGoalsStep(configuredLanguage: nil)
        model.pickAgent(.claude)
        _ = await model.submit(hasSlackAccount: true)
        XCTAssertFalse(spy.calls.contains { $0.hasPrefix("agent") })
    }

    func testProviderWriteFailureKeepsTheStep() async {
        spy.cliResult = Self.bothReady
        spy.saveError = Failure(errorDescription: "permission denied")
        let model = makeModel()
        var reported: [String] = []
        model.onProviderSwitched = { reported.append($0) }
        await model.prepareGoalsStep(configuredLanguage: nil)
        model.pickAgent(.codex)
        let route = await model.submit(hasSlackAccount: false)
        XCTAssertNil(route)
        XCTAssertEqual(model.continueError, OnboardingAgentChoice.saveFailure + " permission denied")
        XCTAssertEqual(reported, [])
        XCTAssertFalse(spy.calls.contains("workspace init"))
    }

    private static let openCodeReady = OnboardingAgentCheckResult(
        statuses: [.claude: .notInstalled, .codex: .notInstalled, .opencode: .ready, .agy: .notInstalled, .copilot: .notInstalled]
    )

    /// Three tiles on screen and OpenCode picked: nothing is written before
    /// Continue, so closing the app there leaves the config as it was.
    func testNothingIsWrittenForOpenCodeBeforeContinue() async {
        spy.configured = nil
        spy.cliResult = OnboardingAgentCheckResult(
            statuses: [.claude: .ready, .codex: .ready, .opencode: .ready, .agy: .notInstalled, .copilot: .notInstalled]
        )
        let model = await readyModel()
        model.pickAgent(.opencode)
        XCTAssertEqual(model.agentChoice.selected, .opencode)
        XCTAssertEqual(spy.calls, [])
        XCTAssertFalse(model.wroteChanges)
    }

    /// The two writes' order is `saveAgent`'s (the app target's tests); here
    /// its failure keeps the step, `ai.provider` still unset.
    func testOpenCodeSaveFailureKeepsTheProviderUnset() async {
        spy.configured = nil
        spy.cliResult = Self.openCodeReady
        spy.saveError = Failure(errorDescription: "permission denied")
        let model = await readyModel()
        XCTAssertEqual(model.agentChoice.selected, .opencode)
        let route = await model.submit(hasSlackAccount: false)
        XCTAssertNil(route)
        XCTAssertEqual(spy.calls, ["agent opencode"])
        XCTAssertNil(spy.configured)
        XCTAssertEqual(model.continueError, OnboardingAgentChoice.saveFailure + " permission denied")
    }

    private static func agyOnly(_ status: OnboardingAgentChoice.Status) -> OnboardingAgentCheckResult {
        OnboardingAgentCheckResult(
            statuses: [.claude: .notInstalled, .codex: .notInstalled, .opencode: .notInstalled, .agy: status, .copilot: .notInstalled]
        )
    }

    /// The write failing with Antigravity picked: today's line, and Continue
    /// is enabled again.
    func testContinueSaveFailureWithAgy() async {
        spy.configured = nil
        spy.cliResult = Self.agyOnly(.ready)
        spy.saveError = Failure(errorDescription: "permission denied")
        let model = await readyModel()
        XCTAssertEqual(model.agentChoice.selected, .agy)
        let route = await model.submit(hasSlackAccount: false)
        XCTAssertNil(route)
        XCTAssertEqual(spy.calls, ["agent agy"])
        XCTAssertNil(spy.configured)
        XCTAssertEqual(model.continueError, OnboardingAgentChoice.saveFailure + " permission denied")
        XCTAssertTrue(model.canContinue)
    }

    /// The app quits while `agy login` runs: nothing about the sign-in is
    /// kept, so the next launch's model checks the agent again.
    func testAgySignInInterruptedRechecks() async {
        spy.configured = nil
        spy.cliResult = Self.agyOnly(.signedOut)
        let quit = await readyModel()
        quit.signInStarted()
        XCTAssertEqual(quit.agentChoice.signIn, .running)

        // Signed in by the time the app opens again.
        spy.cliResult = Self.agyOnly(.ready)
        let reopened = await readyModel()
        XCTAssertEqual(reopened.agentChoice.status(.agy), .ready)
        XCTAssertEqual(reopened.agentChoice.signIn, .idle)
        XCTAssertTrue(reopened.canContinue)
    }

    func testSignInExitZeroRechecks() async {
        spy.cliResult = Self.noneInstalled
        let model = await readyModel()
        spy.cliResult = Self.claudeReady
        model.signInStarted()
        await model.signInEnded(exitCode: 0)
        XCTAssertTrue(model.canContinue)
    }

    /// A check that finds the agent signed in ends a running sign-in, so
    /// coming back to the window can check again.
    func testCheckSettlesARunningSignIn() async {
        spy.cliResult = OnboardingAgentCheckResult(
            statuses: [.claude: .signedOut, .codex: .notInstalled, .opencode: .notInstalled, .agy: .notInstalled, .copilot: .notInstalled]
        )
        let model = await readyModel()
        model.signInStarted()
        await model.runAgentCheck()
        XCTAssertEqual(model.agentChoice.signIn, .running, "still signed out: it keeps running")
        spy.cliResult = Self.claudeReady
        await model.runAgentCheck()
        XCTAssertEqual(model.agentChoice.signIn, .idle)
    }

    func testWindowBecameActiveChecksOnlyWhenNotReady() async {
        let calls = Counter()
        let model = makeModel { [spy] in
            calls.value += 1
            return spy.cliResult
        }
        spy.cliResult = Self.noneInstalled
        await model.prepareGoalsStep(configuredLanguage: nil)
        XCTAssertEqual(calls.value, 1)
        await model.windowBecameActive()
        XCTAssertEqual(calls.value, 2)
        spy.cliResult = Self.claudeReady
        await model.windowBecameActive()
        XCTAssertEqual(calls.value, 3)
        await model.windowBecameActive()
        XCTAssertEqual(calls.value, 3, "a ready choice is not rechecked")
    }

    func testPassedCheckIsNotRerunOnReappear() async {
        let model = await readyModel()
        spy.cliResult = Self.noneInstalled
        await model.prepareGoalsStep(configuredLanguage: nil)
        XCTAssertTrue(model.canContinue)
    }

    // MARK: - Continue writes

    func testContinueWithoutSlackInitsWorkspaceThenLanguageThenFeatures() async {
        let model = await readyModel()
        model.selection.goals = Set(OnboardingGoal.allCases)
        model.language = "Polish"
        let route = await model.submit(hasSlackAccount: false)
        XCTAssertEqual(spy.calls, ["workspace init", "language Polish", "features"])
        XCTAssertEqual(spy.appliedSelection?.enabledFeatureIDs,
                       OnboardingFeaturePlan.enabledFeatureIDs(for: [.workCommunication, .tasksAndJira, .meetings, .development]))
        XCTAssertEqual(route, OnboardingRoute(goals: [.workCommunication, .tasksAndJira, .meetings, .development]))
        XCTAssertNil(model.continueError)
    }

    func testContinueWithSlackSkipsWorkspaceInit() async {
        let model = await readyModel()
        _ = await model.submit(hasSlackAccount: true)
        XCTAssertEqual(spy.calls, ["language Russian", "features"])
    }

    func testWorkspaceInitRunsExactlyOnceAcrossContinues() async {
        let model = await readyModel()
        _ = await model.submit(hasSlackAccount: false)
        _ = await model.submit(hasSlackAccount: false)
        XCTAssertEqual(spy.calls.filter { $0 == "workspace init" }.count, 1)
        XCTAssertEqual(spy.calls.filter { $0 == "features" }.count, 2)
    }

    func testFailedWorkspaceInitStopsAndIsRetried() async {
        spy.workspaceError = Failure(errorDescription: "disk full")
        let model = await readyModel()
        let route = await model.submit(hasSlackAccount: false)
        XCTAssertNil(route)
        XCTAssertEqual(spy.calls, ["workspace init"])
        XCTAssertEqual(model.continueError, "Could not create the workspace: disk full")

        spy.workspaceError = nil
        let retried = await model.submit(hasSlackAccount: false)
        XCTAssertNotNil(retried)
        XCTAssertEqual(spy.calls, ["workspace init", "workspace init", "language Russian", "features"])
        XCTAssertNil(model.continueError)
    }

    func testFailedLanguageWriteStopsBeforeFeatures() async {
        spy.languageError = Failure(errorDescription: "config locked")
        let model = await readyModel()
        let route = await model.submit(hasSlackAccount: true)
        XCTAssertNil(route)
        XCTAssertEqual(spy.calls, ["language Russian"])
        XCTAssertEqual(model.continueError, "Could not save the assistant language: config locked")
    }

    /// `applySelection` returning false must not advance: the error shows
    /// and the goals are not saved as the route. The live choice stays.
    func testFailedSubmitStaysOnTheStep() async {
        spy.featuresFailure = "features enable tracks: exit 1"
        let model = await readyModel()
        model.toggleGoal(.meetings)
        let route = await model.submit(hasSlackAccount: true)
        XCTAssertNil(route)
        XCTAssertEqual(model.continueError, "features enable tracks: exit 1")
        XCTAssertFalse(model.isContinuing)
        XCTAssertEqual(model.savedGoals, [])
        XCTAssertNil(defaults.stringArray(forKey: OnboardingGoalsModel.goalsKey))
        XCTAssertEqual(model.selection.goals, [.meetings])
    }

    func testCustomizedSelectionIsWhatGetsApplied() async {
        let model = await readyModel()
        model.toggleGoal(.workCommunication)
        model.selection.setFeature("ideas", enabled: false)
        _ = await model.submit(hasSlackAccount: true)
        XCTAssertEqual(spy.appliedSelection?.isEnabled("ideas"), false)
        XCTAssertEqual(spy.appliedSelection?.isEnabled("tracks"), true)
    }

    /// Nothing chosen: Continue works, and only what is always on is on.
    func testContinueWithNothingChosenTurnsAllOffExceptAlwaysOn() async {
        let model = await readyModel()
        let route = await model.submit(hasSlackAccount: false)
        XCTAssertNotNil(route)
        XCTAssertEqual(spy.appliedSelection?.enabledFeatureIDs, ["knowledge-search", "secretary-inbox"])
    }

    /// No goal is not Development: the owner still sees what they can connect.
    func testConnectIsStillShownWithNoGoals() async {
        let model = await readyModel()
        let route = await model.submit(hasSlackAccount: false)
        XCTAssertEqual(route?.step(after: .purpose), .connect)
    }

    // MARK: - Saved goals (route of a relaunch, the indicator)

    func testSuccessfulContinuePersistsTheGoalsForTheNextLaunch() async {
        let model = await readyModel()
        model.selection.goals = [.development]
        _ = await model.submit(hasSlackAccount: false)

        let relaunched = makeModel()
        XCTAssertEqual(relaunched.savedGoals, [.development])
        XCTAssertEqual(relaunched.selection.goals, [.development])
        XCTAssertTrue(relaunched.route.skips(.connect))
    }

    func testIndicatorRouteDoesNotFollowLiveCheckboxes() {
        let model = makeModel()
        let before = model.route
        model.selection.goals = [.development]
        XCTAssertEqual(model.route, before)
    }

    func testUnknownPersistedGoalIsIgnored() {
        defaults.set(["meetings", "teleportation"], forKey: OnboardingGoalsModel.goalsKey)
        XCTAssertEqual(makeModel().savedGoals, [.meetings])
    }

    // MARK: - The kept choice (quiet start C41)

    private var keptChoice: Any? { defaults.object(forKey: OnboardingGoalsModel.draftKey) }

    /// Ticks made before the first Continue are there on the next launch;
    /// so are the ones changed after Back, over the saved goals.
    func testQuitOnTheGoalsStepKeepsTheChoice() async {
        let first = await readyModel()
        first.toggleGoal(.meetings)
        let second = makeModel()
        XCTAssertEqual(second.selection.goals, [.meetings])
        await second.prepareGoalsStep(configuredLanguage: nil)
        _ = await second.submit(hasSlackAccount: true)

        second.toggleGoal(.development) // after Back
        let third = makeModel()
        XCTAssertEqual(third.selection.goals, [.meetings, .development])
        XCTAssertEqual(third.savedGoals, [.meetings])
    }

    /// Goals saved by a version that kept no draft win over the empty start.
    func testSavedGoalsWinOverTheEmptyStart() {
        defaults.set(["meetings"], forKey: OnboardingGoalsModel.goalsKey)
        XCTAssertEqual(makeModel().selection.goals, [.meetings])
    }

    func testQuitKeepsTheCustomizeSwitches() async {
        let model = await readyModel()
        model.toggleGoal(.workCommunication)
        model.selection.setFeature("ideas", enabled: false)

        let relaunched = await readyModel()
        XCTAssertTrue(relaunched.selection.isCustomized)
        _ = await relaunched.submit(hasSlackAccount: true)
        XCTAssertEqual(spy.appliedSelection?.isEnabled("ideas"), false)
        XCTAssertEqual(spy.appliedSelection?.isEnabled("tracks"), true)
        XCTAssertEqual(spy.appliedSelection?.isEnabled("knowledge-search"), true)
    }

    /// Reset on the step is a change too: the switches do not come back.
    func testResetDropsTheKeptSwitches() {
        let model = makeModel()
        model.toggleGoal(.workCommunication)
        model.selection.setFeature("ideas", enabled: false)
        model.selection.resetToGoals()
        XCTAssertFalse(makeModel().selection.isCustomized)
        XCTAssertTrue(makeModel().selection.isEnabled("ideas"))
    }

    /// Continue saves no switches, so it must not drop the kept ones.
    func testQuitAfterContinueThenBackKeepsTheSwitches() async {
        let model = await readyModel()
        model.toggleGoal(.workCommunication)
        model.selection.setFeature("ideas", enabled: false)
        _ = await model.submit(hasSlackAccount: true)

        let relaunched = await readyModel()
        _ = await relaunched.submit(hasSlackAccount: true)
        XCTAssertEqual(spy.appliedSelection?.isEnabled("ideas"), false)
    }

    func testUnreadableKeptChoiceFallsBackToSavedGoals() {
        for broken: Any in ["text", ["goals": 7], ["enabled": ["ideas"]], ["goals": ["meetings"], "enabled": "ideas"]] {
            defaults.removeObject(forKey: OnboardingGoalsModel.goalsKey)
            defaults.set(broken, forKey: OnboardingGoalsModel.draftKey)
            XCTAssertEqual(makeModel().selection, OnboardingFeatureSelection(), "\(broken)")
            defaults.set(["development"], forKey: OnboardingGoalsModel.goalsKey)
            XCTAssertEqual(makeModel().selection, OnboardingFeatureSelection(goals: [.development]), "\(broken)")
        }
    }

    /// The dots and a relaunch follow the last Continue, never the ticks.
    func testKeptTicksDoNotMoveTheRoute() async {
        let model = await readyModel()
        model.toggleGoal(.meetings)
        _ = await model.submit(hasSlackAccount: true)
        model.selection.goals = [.development]

        let relaunched = makeModel()
        XCTAssertEqual(relaunched.selection.goals, [.development])
        XCTAssertFalse(relaunched.route.skips(.connect))
    }

    func testRerunShowsWhatIsOnNow() {
        let model = makeModel()
        model.toggleGoal(.workCommunication)
        model.seedForRerun(
            enabledFeatureIDs: OnboardingFeaturePlan.enabledFeatureIDs(for: [.tasksAndJira]), language: "Polish")
        XCTAssertEqual(model.selection.goals, [.tasksAndJira])
        XCTAssertFalse(model.selection.isCustomized)
    }

    func testRerunDropsKeptTicks() {
        let model = makeModel()
        model.toggleGoal(.meetings)
        XCTAssertNotNil(keptChoice)
        model.seedForRerun(
            enabledFeatureIDs: OnboardingFeaturePlan.enabledFeatureIDs(for: [.tasksAndJira]), language: "Polish")
        XCTAssertNil(keptChoice)
        XCTAssertEqual(makeModel().selection.goals, [])
    }

    // MARK: - A finished install (quiet start C40)

    /// No record of saved goals reads as all four, as before, and nothing is
    /// written: a stand-in is not the owner's choice.
    func testFinishedInstallWithoutSavedGoalsReadsAsBefore() {
        let model = makeModel()
        model.adoptFinishedInstall()
        XCTAssertEqual(model.savedGoals, Set(OnboardingGoal.allCases))
        XCTAssertEqual(model.selection, OnboardingFeatureSelection(goals: Set(OnboardingGoal.allCases)))
        XCTAssertNil(defaults.object(forKey: OnboardingGoalsModel.goalsKey))
        XCTAssertNil(keptChoice)
    }

    func testSavedEmptyChoiceStaysEmptyAfterRelaunch() async {
        let model = await readyModel()
        _ = await model.submit(hasSlackAccount: true)

        let relaunched = makeModel()
        relaunched.adoptFinishedInstall()
        XCTAssertEqual(relaunched.savedGoals, [])
        XCTAssertEqual(relaunched.selection.goals, [])
    }

    /// Ticks left behind by the setup are no part of a finished install.
    func testFinishedInstallDoesNotUseTheKeptChoice() async {
        let model = await readyModel()
        model.toggleGoal(.meetings)
        _ = await model.submit(hasSlackAccount: true)
        model.toggleGoal(.development)

        let relaunched = makeModel()
        relaunched.adoptFinishedInstall()
        XCTAssertEqual(relaunched.selection.goals, [.meetings])
    }

    /// Adopting only reads: no feature, language or workspace is touched.
    func testExistingInstallKeepsItsSwitches() {
        makeModel().adoptFinishedInstall()
        XCTAssertEqual(spy.calls, [])
    }

    // MARK: - One check at a time, rerun

    /// A CLI check the test releases by hand.
    @MainActor
    private final class GatedCheck {
        var calls = 0
        private var waiting: [CheckedContinuation<OnboardingAgentCheckResult, Never>] = []

        func runCheck() async -> OnboardingAgentCheckResult {
            calls += 1
            return await withCheckedContinuation { waiting.append($0) }
        }

        func release(_ index: Int, with result: OnboardingAgentCheckResult) {
            guard waiting.indices.contains(index) else { return XCTFail("check \(index) never started") }
            waiting[index].resume(returning: result)
        }

        var pending: Int { waiting.count }
    }

    private func yieldALot() async {
        for _ in 0..<10 { await Task.yield() }
    }

    /// The step re-appearing (Goals ↔ Customize) or Check again while a
    /// check runs joins it: one `ai test`.
    func testNoSecondCheckWhileOneIsInFlight() async {
        let gate = GatedCheck()
        let model = makeModel { await gate.runCheck() }
        let first = Task { await model.prepareGoalsStep(configuredLanguage: nil) }
        await yieldALot()
        let second = Task { await model.prepareGoalsStep(configuredLanguage: nil) }
        let third = Task { await model.runAgentCheck() }
        await yieldALot()
        XCTAssertEqual(gate.calls, 1)

        gate.release(0, with: Self.claudeReady)
        await first.value
        await second.value
        await third.value
        XCTAssertTrue(model.canContinue)
    }

    /// A check that started before the sign-in ended cannot see the new
    /// login: exit 0 waits for it and then runs one more.
    func testSignInExitZeroRechecksAfterInFlightCheck() async {
        let gate = GatedCheck()
        let model = makeModel { await gate.runCheck() }
        let early = Task { await model.runAgentCheck() }
        await yieldALot()
        model.signInStarted()
        let ended = Task { await model.signInEnded(exitCode: 0) }
        await yieldALot()
        XCTAssertEqual(gate.calls, 1)

        gate.release(0, with: Self.noneInstalled)
        await early.value
        await yieldALot()
        XCTAssertEqual(gate.calls, 2)
        gate.release(1, with: Self.claudeReady)
        await ended.value
        XCTAssertTrue(model.canContinue)
    }

    /// I1: right after a sign-in exits 0, until the recheck lands, the
    /// section shows checking — no stale "not signed in", no enabled Sign
    /// in again, no Continue hint.
    func testRecheckAfterSignInShowsChecking() async throws {
        let gate = GatedCheck()
        let model = makeModel { await gate.runCheck() }
        let first = Task { await model.prepareGoalsStep(configuredLanguage: nil) }
        await yieldALot()
        gate.release(0, with: OnboardingAgentCheckResult(
            statuses: [.claude: .signedOut, .codex: .notInstalled, .opencode: .notInstalled, .agy: .notInstalled, .copilot: .notInstalled]
        ))
        await first.value
        XCTAssertFalse(model.isCheckingAgents)

        model.signInStarted()
        let ended = Task { await model.signInEnded(exitCode: 0) }
        await yieldALot()
        XCTAssertEqual(gate.calls, 2)
        XCTAssertTrue(model.isCheckingAgents)
        XCTAssertEqual(model.agentChoice.tile(.claude).status, "Checking…")
        let panel = try XCTUnwrap(model.agentChoice.setup)
        XCTAssertTrue(panel.busy)
        XCTAssertEqual(panel.signInNote, "Checking Claude Code again…")
        XCTAssertNil(model.agentChoice.continueHint)
        XCTAssertFalse(model.canContinue)

        gate.release(1, with: Self.claudeReady)
        await ended.value
        XCTAssertFalse(model.isCheckingAgents)
        XCTAssertEqual(model.agentChoice.tile(.claude).status, "Ready · signed in")
        XCTAssertTrue(model.canContinue)
    }

    /// M5: leaving the step mid sign-in is not the owner's Stop.
    func testSignInLeftIsIdleNotStopped() async {
        spy.cliResult = OnboardingAgentCheckResult(
            statuses: [.claude: .signedOut, .codex: .notInstalled, .opencode: .notInstalled, .agy: .notInstalled, .copilot: .notInstalled]
        )
        let model = await readyModel()
        model.signInStarted()
        model.signInLeft()
        XCTAssertEqual(model.agentChoice.signIn, .idle)
        XCTAssertEqual(model.agentChoice.setup?.signInNote, OnboardingAgentChoice.pressToSignIn)
    }

    /// A failed check is not rerun by the step re-appearing; Check again
    /// runs it.
    func testReappearingDoesNotRerunAFailedCheck() async {
        spy.cliResult = Self.noneInstalled
        let calls = Counter()
        let model = makeModel { [spy] in
            calls.value += 1
            return spy.cliResult
        }
        await model.prepareGoalsStep(configuredLanguage: nil)
        await model.prepareGoalsStep(configuredLanguage: nil)
        XCTAssertEqual(calls.value, 1)
        await model.runAgentCheck()
        XCTAssertEqual(calls.value, 2)
    }

    @MainActor
    private final class Counter {
        var value = 0
    }

    /// A check started before "Run setup again" finishes after the new one:
    /// its result is dropped.
    func testStaleCheckResultIsDropped() async {
        let gate = GatedCheck()
        let model = makeModel { await gate.runCheck() }
        let stale = Task { await model.prepareGoalsStep(configuredLanguage: nil) }
        await yieldALot()

        model.prepareForRerun()
        let fresh = Task { await model.prepareGoalsStep(configuredLanguage: nil) }
        await yieldALot()
        XCTAssertEqual(gate.pending, 2)

        gate.release(1, with: Self.noneInstalled)
        await fresh.value
        gate.release(0, with: Self.claudeReady)
        await stale.value
        XCTAssertFalse(model.canContinue)
        XCTAssertEqual(model.agentChoice.status(.claude), .notInstalled)
    }

    func testPrepareForRerunResetsTheTransientState() async {
        spy.featuresFailure = "boom"
        let model = await readyModel()
        await model.prepareGoalsStep(configuredLanguage: "Polish")
        _ = await model.submit(hasSlackAccount: true)
        model.isCustomizingFeatures = true
        model.toggleGoal(.meetings)

        model.prepareForRerun()

        XCTAssertEqual(model.agentChoice, OnboardingAgentChoice())
        XCTAssertNil(model.continueError)
        XCTAssertFalse(model.isCustomizingFeatures)
        XCTAssertEqual(model.selection.goals, [.meetings], "the chosen goal stays chosen (no reset to a first run)")
        await model.prepareGoalsStep(configuredLanguage: "German")
        XCTAssertEqual(model.language, "German", "the configured language is adopted again")
        XCTAssertTrue(model.canContinue, "the agent is checked again")
    }

    // MARK: - History depth

    /// A config with no history depth gets the old onboarding's default,
    /// written after the workspace exists; one that has it is left alone.
    func testUnsetHistoryDepthGetsTheOldDefault() async {
        spy.historyUnset = true
        let model = await readyModel()
        _ = await model.submit(hasSlackAccount: false)
        XCTAssertEqual(spy.calls, ["workspace init", "history 3", "language Russian", "features"])
    }

    func testSetHistoryDepthIsLeftAlone() async {
        let model = await readyModel()
        _ = await model.submit(hasSlackAccount: false)
        XCTAssertFalse(spy.calls.contains { $0.hasPrefix("history") })
    }

    // MARK: - Run setup again

    /// A re-run with no change writes no language (and the features apply
    /// as a no-op — `FeatureManagerServiceTests`).
    func testRerunWithoutChangesWritesNoLanguage() async {
        let model = makeModel()
        let enabled = OnboardingFeaturePlan.enabledFeatureIDs(for: [.workCommunication])
        model.seedForRerun(enabledFeatureIDs: enabled, language: "Polish")
        await model.prepareGoalsStep(configuredLanguage: "German")
        XCTAssertEqual(model.language, "Polish", "the seeded config language is kept")

        _ = await model.submit(hasSlackAccount: true)

        XCTAssertEqual(spy.calls, ["features"])
        XCTAssertEqual(spy.appliedSelection?.enabledFeatureIDs, enabled)
    }

    /// An install onboarded before Memory joined Work communication (#375)
    /// has the default goals' features on and Memory off. Its re-run reads
    /// as customized and Continue keeps Memory off; Reset turns it on.
    func testRerunFromBeforeMemoryJoinedKeepsItOffUntilReset() async {
        let goals: Set<OnboardingGoal> = [.workCommunication, .tasksAndJira, .development]
        defaults.set(goals.map(\.rawValue).sorted(), forKey: OnboardingGoalsModel.goalsKey)
        let model = makeModel()
        let enabled = OnboardingFeaturePlan.enabledFeatureIDs(for: goals).subtracting(["memory"])
        model.seedForRerun(enabledFeatureIDs: enabled, language: "Polish")
        await model.prepareGoalsStep(configuredLanguage: "Polish")
        XCTAssertEqual(model.selection.goals, goals)
        XCTAssertTrue(model.selection.isCustomized)

        _ = await model.submit(hasSlackAccount: true)
        XCTAssertEqual(spy.appliedSelection?.enabledFeatureIDs, enabled)

        model.selection.resetToGoals()
        XCTAssertTrue(model.selection.isEnabled("memory"))
        XCTAssertFalse(model.selection.isCustomized)
    }

    func testRerunWithANewLanguageWritesIt() async {
        let model = makeModel()
        model.seedForRerun(enabledFeatureIDs: [], language: "Polish")
        await model.prepareGoalsStep(configuredLanguage: nil)
        model.language = "German"
        _ = await model.submit(hasSlackAccount: true)
        XCTAssertEqual(spy.calls, ["language German", "features"])
    }

    /// The reverse mapping: goals whose features are on; the saved goals win
    /// among equal combinations; a hand-toggled set is "customized".
    func testCurrentSelectionMapsBackToGoals() {
        let wcTasks = OnboardingFeaturePlan.enabledFeatureIDs(for: [.workCommunication, .tasksAndJira])
        let seeded = OnboardingFeatureSelection.current(
            enabledIDs: wcTasks, savedGoals: [.workCommunication, .tasksAndJira, .development]
        )
        XCTAssertEqual(seeded.goals, [.workCommunication, .tasksAndJira, .development])
        XCTAssertFalse(seeded.isCustomized)

        let fromNothing = OnboardingFeatureSelection.current(enabledIDs: wcTasks, savedGoals: [])
        XCTAssertEqual(fromNothing.goals, [.workCommunication, .tasksAndJira], "no extra goal without a reason")
        XCTAssertFalse(fromNothing.isCustomized)

        let devOnly = OnboardingFeatureSelection.current(
            enabledIDs: OnboardingFeaturePlan.alwaysOnFeatureIDs, savedGoals: [.development]
        )
        XCTAssertEqual(devOnly.goals, [.development])
    }

    func testHandToggledSetIsCustomized() {
        var enabled = OnboardingFeaturePlan.enabledFeatureIDs(for: [.workCommunication])
        enabled.remove("ideas")
        enabled.remove("memory")
        enabled.insert("not-managed")
        let seeded = OnboardingFeatureSelection.current(enabledIDs: enabled, savedGoals: [.development])
        XCTAssertTrue(seeded.isCustomized)
        XCTAssertTrue(seeded.goals.contains(.workCommunication), "the goals the set overlaps most, not the saved ones")
        XCTAssertEqual(seeded.enabledFeatureIDs, enabled.subtracting(["not-managed"]))
    }

    /// Among goals that overlap a hand-toggled set equally, the one that
    /// would turn on the fewest features beyond it wins over the saved
    /// goals: Briefing and Stream digests on alone read as Meetings + Tasks
    /// & Jira, not Work communication + Tasks & Jira.
    func testFewestExtrasBeatTheSavedGoals() {
        let enabled = OnboardingFeaturePlan.alwaysOnFeatureIDs.union(["briefing", "stream-digests"])
        let seeded = OnboardingFeatureSelection.current(
            enabledIDs: enabled, savedGoals: [.workCommunication, .tasksAndJira]
        )
        XCTAssertTrue(seeded.isCustomized)
        XCTAssertEqual(seeded.goals, [.meetings, .tasksAndJira])
        XCTAssertEqual(seeded.enabledFeatureIDs, enabled)
    }

    // MARK: - What a Continue wrote

    func testWroteChangesFollowsRealWrites() async {
        let model = makeModel()
        model.seedForRerun(enabledFeatureIDs: [], language: "Polish")
        await model.prepareGoalsStep(configuredLanguage: nil)
        _ = await model.submit(hasSlackAccount: true)
        XCTAssertFalse(model.wroteChanges, "no language change, no feature change")

        spy.featuresChanged = true
        _ = await model.submit(hasSlackAccount: true)
        XCTAssertTrue(model.wroteChanges)

        model.seedForRerun(enabledFeatureIDs: [], language: "Polish")
        XCTAssertFalse(model.wroteChanges, "a new run starts clean")
        spy.featuresChanged = false
        await model.prepareGoalsStep(configuredLanguage: nil)
        model.language = "German"
        _ = await model.submit(hasSlackAccount: true)
        XCTAssertTrue(model.wroteChanges, "a language write counts")
    }

    /// `workspace init` fills in Go's history default, so the depth is read
    /// before it: a config that had none still gets the old onboarding's 3.
    func testHistoryDepthIsReadBeforeWorkspaceInit() async {
        spy.historyUnset = true
        let spy = self.spy
        let model = OnboardingGoalsModel(
            defaults: defaults,
            systemLanguage: "Russian",
            checkAgents: { Self.claudeReady },
            configuredProvider: { "claude" },
            actions: OnboardingGoalsActions(
                initWorkspace: {
                    spy.calls.append("workspace init")
                    spy.historyUnset = false
                },
                setLanguage: { spy.calls.append("language \($0)") },
                applyFeatures: { _ in (nil, false) },
                historyDepthUnset: { spy.historyUnset },
                setHistoryDepth: { spy.calls.append("history \($0)") }
            )
        )
        await model.prepareGoalsStep(configuredLanguage: nil)
        _ = await model.submit(hasSlackAccount: false)
        XCTAssertEqual(spy.calls, ["workspace init", "history 3", "language Russian"])
    }

    // MARK: - The provider is a known agent that cannot start yet

    /// Registers `sample-agent`, launch-pending unless told otherwise; the
    /// registry is put back after the test.
    private func registerSample(launchPending: String = "not built yet") {
        let saved = AgentRegistry.shared.snapshot
        addTeardownBlock { AgentRegistry.shared.replace(saved) }
        AgentRegistry.shared.replace(.bundled(adding: "sample-agent", displayName: "Sample", launchPending: launchPending))
    }

    /// A model over the real check with the launch-pending `sample-agent`
    /// configured; `answers` maps a tested provider ("" = the configured
    /// one) to its `ai test` result, an agent without one is not installed.
    private func pendingAgentModel(
        _ answers: @escaping @MainActor () -> [String: OnboardingAgentTestResult]
    ) -> OnboardingGoalsModel {
        registerSample()
        spy.configured = "sample-agent"
        return makeModel {
            let now = await answers()
            return await OnboardingAgentCheck.run(OnboardingAgentProbes(
                configuredProvider: "sample-agent",
                allowed: { _ in true },
                locate: { now[$0.rawValue] == nil ? .notFound : .found("/opt/bin/\($0.rawValue)") },
                resolve: { $0 },
                help: { _, _ in nil },
                test: { provider, _ in now[provider ?? ""] ?? OnboardingAgentTestResult(ok: false) },
                home: "/Users/acme"
            ))
        }
    }

    private var savedAgents: [String] { spy.calls.filter { $0.hasPrefix("agent ") } }

    func testPendingAgentProviderWorkingContinuesWithNoOtherAgent() async {
        let model = pendingAgentModel { ["": .init(ok: true)] }
        await model.prepareGoalsStep(configuredLanguage: nil)
        XCTAssertTrue(model.canContinue)
        XCTAssertFalse(model.agentChoice.showsTiles)
        let route = await model.submit(hasSlackAccount: true)
        XCTAssertNotNil(route)
        XCTAssertEqual(savedAgents, [])
    }

    func testPendingAgentProviderIsKeptWhenAnotherAgentIsReady() async {
        let model = pendingAgentModel { ["": .init(ok: true), "claude": .init(ok: true)] }
        await model.prepareGoalsStep(configuredLanguage: nil)
        let route = await model.submit(hasSlackAccount: true)
        XCTAssertNotNil(route)
        XCTAssertEqual(savedAgents, [], "the owner picked nothing")
    }

    /// A failed or interrupted check preselects nothing: only the owner's
    /// pick replaces the provider.
    func testPendingAgentProviderFailingIsReplacedOnlyByAPick() async {
        for code in ["transport", "timeout", "cli", nil] {
            spy.calls = []
            let model = pendingAgentModel { ["": .init(ok: false, errorCode: code), "claude": .init(ok: true)] }
            await model.prepareGoalsStep(configuredLanguage: nil)
            XCTAssertTrue(model.agentChoice.showsTiles)
            XCTAssertNil(model.agentChoice.selected)
            XCTAssertFalse(model.canContinue)
            let blocked = await model.submit(hasSlackAccount: true)
            XCTAssertNil(blocked)
            XCTAssertEqual(spy.calls, [])

            model.pickAgent(.claude)
            let route = await model.submit(hasSlackAccount: true)
            XCTAssertNotNil(route)
            XCTAssertEqual(savedAgents, ["agent claude"])
        }
    }

    func testPendingAgentProviderRecoversOnTheNextCheck() async {
        var works = false
        let model = pendingAgentModel { ["": .init(ok: works), "claude": .init(ok: true)] }
        await model.prepareGoalsStep(configuredLanguage: nil)
        XCTAssertFalse(model.canContinue)
        works = true
        await model.windowBecameActive()
        XCTAssertTrue(model.canContinue)
        _ = await model.submit(hasSlackAccount: true)
        XCTAssertEqual(savedAgents, [])
    }

    // MARK: - ai.provider changes in Settings under the step

    /// `configured` maps a configured provider to its test; Claude is ready.
    private func settingsModel(_ works: @escaping @MainActor (String) -> Bool) -> OnboardingGoalsModel {
        registerSample()
        let spy = self.spy
        return makeModel(checkTiles: { Self.claudeReady }, checkAgents: { Self.answer(spy.configured, works) })
    }

    private static func answer(_ provider: String?, _ works: (String) -> Bool) -> OnboardingAgentCheckResult {
        guard provider == "sample-agent" else { return claudeReady }
        if works("sample-agent") { return OnboardingAgentCheckResult(otherProvider: "Sample") }
        var failed = claudeReady
        failed.otherProvider = "Sample"
        failed.otherProviderFailure = "Couldn’t reach it."
        return failed
    }

    func testProviderSetAfterThePreselectionIsTestedBeforeContinuing() async {
        spy.configured = nil
        let model = settingsModel { _ in true }
        await model.prepareGoalsStep(configuredLanguage: nil)
        XCTAssertEqual(model.agentChoice.selected, .claude)
        spy.configured = "sample-agent"
        let stopped = await model.submit(hasSlackAccount: true)
        XCTAssertNil(stopped)
        XCTAssertEqual(spy.calls, [])
        XCTAssertEqual(model.agentChoice.otherProvider, "Sample")
        XCTAssertTrue(model.canContinue)
        let route = await model.submit(hasSlackAccount: true)
        XCTAssertNotNil(route)
        XCTAssertEqual(savedAgents, [])
    }

    func testProviderSetAfterATapBeatsTheTapAndALaterTapWins() async {
        let model = settingsModel { _ in false }
        await model.prepareGoalsStep(configuredLanguage: nil)
        model.pickAgent(.claude)
        spy.configured = "sample-agent"
        let stopped = await model.submit(hasSlackAccount: true)
        XCTAssertNil(stopped)
        // The recheck failed: nothing replaced, nothing preselected.
        XCTAssertEqual(spy.calls, [])
        XCTAssertNil(model.agentChoice.selected)
        XCTAssertFalse(model.agentChoice.picked)
        XCTAssertFalse(model.canContinue)
        XCTAssertTrue(model.agentChoice.showsCheckAgain)

        model.pickAgent(.claude)
        let route = await model.submit(hasSlackAccount: true)
        XCTAssertNotNil(route)
        XCTAssertEqual(savedAgents, ["agent claude"])
    }

    /// GitHub Copilot is picked, never preselected, and saved as any agent;
    /// a failed save keeps the step on screen and Continue tries again.
    func testCopilotPickIsSavedAndAFailedSaveIsRetried() async {
        spy.cliResult = OnboardingAgentCheckResult(statuses: [.claude: .ready, .codex: .ready, .opencode: .ready, .agy: .ready, .copilot: .ready])
        let model = await readyModel()
        XCTAssertEqual(model.agentChoice.selected, .claude)
        model.pickAgent(.copilot)
        spy.saveError = Failure(errorDescription: "boom")
        let stopped = await model.submit(hasSlackAccount: true)
        XCTAssertNil(stopped)
        XCTAssertNotNil(model.continueError)
        XCTAssertEqual(model.agentChoice.selected, .copilot)
        spy.saveError = nil
        let route = await model.submit(hasSlackAccount: true)
        XCTAssertNotNil(route)
        XCTAssertEqual(savedAgents, ["agent copilot", "agent copilot"])
    }

    /// A tap made after the change needs no recheck.
    func testTapAfterTheChangeWinsWithoutARecheck() async {
        let model = settingsModel { _ in true }
        await model.prepareGoalsStep(configuredLanguage: nil)
        spy.configured = "sample-agent"
        model.pickAgent(.claude)
        await model.windowBecameActive()
        let route = await model.submit(hasSlackAccount: true)
        XCTAssertNotNil(route)
        XCTAssertEqual(savedAgents, ["agent claude"])
    }

    /// The step's own write is no change in Settings: Continue pressed again
    /// after a later failure goes on.
    func testOwnWriteIsNotAChange() async {
        spy.configured = "sample-agent"
        let model = settingsModel { _ in false }
        await model.prepareGoalsStep(configuredLanguage: nil)
        model.pickAgent(.claude)
        spy.languageError = Failure(errorDescription: "boom")
        _ = await model.submit(hasSlackAccount: true)
        XCTAssertNotNil(model.continueError)
        spy.configured = "claude"
        spy.languageError = nil
        let route = await model.submit(hasSlackAccount: true)
        XCTAssertNotNil(route)
        XCTAssertEqual(savedAgents, ["agent claude"])
    }

    func testWindowBecameActiveNoticesTheChange() async {
        let model = settingsModel { _ in true }
        await model.prepareGoalsStep(configuredLanguage: nil)
        XCTAssertTrue(model.canContinue)
        spy.configured = "sample-agent"
        await model.windowBecameActive()
        XCTAssertEqual(model.agentChoice.otherProvider, "Sample")
        XCTAssertTrue(model.canContinue)
    }

    // MARK: Between the shipped ids

    private static let allReady = OnboardingAgentCheckResult(
        statuses: [.claude: .ready, .codex: .ready, .opencode: .ready, .agy: .ready, .copilot: .ready]
    )

    /// Every agent is ready; Ollama and an unknown id pass or fail by `works`.
    private func shippedModel(_ works: Bool = true, checks: Counter? = nil) -> OnboardingGoalsModel {
        let spy = self.spy
        return makeModel(checkTiles: { Self.allReady }, checkAgents: {
            checks?.value += 1
            var result = Self.allReady
            guard let id = spy.configured, OnboardingAgentChoice.Agent(rawValue: id) == nil else { return result }
            result.otherProvider = id
            result.otherProviderFailure = works ? nil : "Couldn’t reach it."
            return result
        })
    }

    /// The later choice wins: Continue writes nothing over it, checks the new
    /// agent and shows it; pressed again it goes on.
    func testClaudeToCopilotBeforeContinueIsKept() async {
        for tapped in [false, true] {
            spy = Spy()
            let checks = Counter()
            let model = shippedModel(checks: checks)
            await model.prepareGoalsStep(configuredLanguage: nil)
            if tapped { model.pickAgent(.codex) }
            spy.configured = "copilot"
            let stopped = await model.submit(hasSlackAccount: true)
            XCTAssertNil(stopped)
            XCTAssertEqual(spy.calls, [])
            XCTAssertEqual(checks.value, 2)
            XCTAssertEqual(model.agentChoice.selected, .copilot, "tapped before: \(tapped)")
            let route = await model.submit(hasSlackAccount: true)
            XCTAssertNotNil(route)
            XCTAssertEqual(savedAgents, [])
            XCTAssertEqual(spy.configured, "copilot")
        }
    }

    /// The new agent is not ready: Continue does not finish on it.
    func testClaudeToASignedOutCopilotBlocksContinue() async {
        var answer = Self.claudeReady
        let model = makeModel { answer }
        await model.prepareGoalsStep(configuredLanguage: nil)
        spy.configured = "copilot"
        answer.statuses[.copilot] = .signedOut
        await model.windowBecameActive()
        XCTAssertEqual(model.agentChoice.selected, .copilot)
        XCTAssertFalse(model.canContinue)
        model.pickAgent(.claude)
        let route = await model.submit(hasSlackAccount: true)
        XCTAssertNotNil(route)
        XCTAssertEqual(savedAgents, ["agent claude"])
    }

    func testClaudeToCodexDuringContinueIsTestedBeforeTheGoalsAreSaved() async {
        let checks = Counter()
        let model = shippedModel(checks: checks)
        await model.prepareGoalsStep(configuredLanguage: nil)
        spy.onFeatures = { $0.configured = "codex" }
        let stopped = await model.submit(hasSlackAccount: true)
        XCTAssertNil(stopped)
        XCTAssertNil(defaults.object(forKey: OnboardingGoalsModel.goalsKey))
        XCTAssertEqual(checks.value, 2)
        XCTAssertEqual(model.agentChoice.selected, .codex)
        spy.onFeatures = nil
        let route = await model.submit(hasSlackAccount: true)
        XCTAssertNotNil(route)
        XCTAssertEqual(savedAgents, [])
    }

    /// Ollama never traps the owner: a passing one goes on, a failing one
    /// gives the tiles back.
    func testCodexToOllamaKeepsAWayOut() async {
        for works in [true, false] {
            spy = Spy()
            spy.configured = "codex"
            let model = shippedModel(works)
            await model.prepareGoalsStep(configuredLanguage: nil)
            XCTAssertEqual(model.agentChoice.selected, .codex)
            spy.configured = "ollama"
            let stopped = await model.submit(hasSlackAccount: true)
            XCTAssertNil(stopped)
            XCTAssertEqual(spy.calls, [])
            XCTAssertEqual(model.agentChoice.showsTiles, !works)
            XCTAssertTrue(model.canContinue)
            if !works { model.pickAgent(.codex) }
            let route = await model.submit(hasSlackAccount: true)
            XCTAssertNotNil(route)
            XCTAssertEqual(savedAgents, works ? [] : ["agent codex"])
        }
    }

    /// An id no CLI knows, written into the file by hand: Go's `config.Load`
    /// refuses the whole file, so `ai test` and every tile's `ai which` fail.
    /// The step blocks and writes nothing, a tap included, until the file is
    /// fixed (a way out from the step itself is #3586); then it goes on.
    func testCodexToAnUnknownIDBlocksUntilTheConfigIsFixed() async {
        spy.configured = "codex"
        let spy = self.spy
        let model = makeModel {
            let refused = spy.configured == "acme-llm"
            return await OnboardingAgentCheck.run(OnboardingAgentProbes(
                configuredProvider: spy.configured,
                allowed: { _ in true },
                locate: { _ in refused ? .failed("unknown AI provider \"acme-llm\"") : .found("/opt/example/agent") },
                resolve: { $0 },
                help: { _, _ in "" },
                test: { _, _ in .init(ok: !refused, error: refused ? "Could not read provider configuration" : nil) },
                home: "/home/example"
            ))
        }
        await model.prepareGoalsStep(configuredLanguage: nil)
        XCTAssertEqual(model.agentChoice.selected, .codex)
        spy.configured = "acme-llm"
        for tap in [false, true] {
            if tap { model.pickAgent(.codex) }
            let stopped = await model.submit(hasSlackAccount: true)
            XCTAssertNil(stopped)
            XCTAssertFalse(model.canContinue)
            XCTAssertTrue(model.agentChoice.showsTiles)
            XCTAssertNotNil(model.agentChoice.otherProviderFailure)
            XCTAssertEqual(spy.calls, [])
        }
        spy.configured = "codex"
        await model.windowBecameActive()
        XCTAssertEqual(model.agentChoice.selected, .codex)
        let route = await model.submit(hasSlackAccount: true)
        XCTAssertNotNil(route)
        XCTAssertEqual(savedAgents, [])
    }

    func testTapAfterAChangeBetweenShippedIDsWins() async {
        for provider in ["copilot", "ollama", nil] {
            spy = Spy()
            let checks = Counter()
            let model = shippedModel(checks: checks)
            await model.prepareGoalsStep(configuredLanguage: nil)
            spy.configured = provider
            model.pickAgent(.codex)
            let route = await model.submit(hasSlackAccount: true)
            XCTAssertNotNil(route)
            XCTAssertEqual(savedAgents, ["agent codex"])
            XCTAssertEqual(checks.value, 1, "no recheck")
        }
    }

    /// The same id in other spacing, and an unset provider, are no change.
    func testTheSameProviderIsNoChange() async {
        for (first, now) in [("claude", " claude "), (nil, ""), (nil, nil)] as [(String?, String?)] {
            spy = Spy()
            spy.configured = first
            let checks = Counter()
            let model = shippedModel(checks: checks)
            await model.prepareGoalsStep(configuredLanguage: nil)
            spy.configured = now
            await model.windowBecameActive()
            let route = await model.submit(hasSlackAccount: true)
            XCTAssertNotNil(route)
            XCTAssertEqual(checks.value, 1)
        }
    }

    /// A step whose provider became `sample-agent` and whose Continue
    /// started the recheck, held by the gate.
    private func overtakenModel(_ gate: GatedCheck) async -> (OnboardingGoalsModel, Task<OnboardingRoute?, Never>) {
        registerSample()
        let model = makeModel(checkTiles: { Self.claudeReady }, checkAgents: { await gate.runCheck() })
        let first = Task { await model.prepareGoalsStep(configuredLanguage: nil) }
        await yieldALot()
        gate.release(0, with: Self.claudeReady)
        await first.value
        spy.configured = "sample-agent"
        let pressed = Task { await model.submit(hasSlackAccount: true) }
        await yieldALot()
        XCTAssertEqual(gate.calls, 2)
        return (model, pressed)
    }

    func testContinuePressedTwiceRunsOneRecheck() async {
        let gate = GatedCheck()
        let (model, pressed) = await overtakenModel(gate)
        XCTAssertFalse(model.canContinue)
        XCTAssertFalse(model.isContinuing, "the tiles stay usable")
        let second = await model.submit(hasSlackAccount: true)
        XCTAssertNil(second)
        XCTAssertEqual(gate.calls, 2)
        gate.release(1, with: Self.answer("sample-agent") { _ in true })
        let route = await pressed.value
        XCTAssertNil(route)
        XCTAssertEqual(spy.calls, [])
        XCTAssertTrue(model.canContinue)
    }

    /// The provider changes again while the recheck runs: its answer is
    /// about the old one, so the new one is checked too.
    func testProviderChangedDuringTheRecheckIsCheckedToo() async {
        let gate = GatedCheck()
        let (model, pressed) = await overtakenModel(gate)
        spy.configured = "claude"
        gate.release(1, with: Self.answer("sample-agent") { _ in true })
        await yieldALot()
        XCTAssertEqual(gate.calls, 3)
        XCTAssertFalse(model.canContinue)
        gate.release(2, with: Self.claudeReady)
        _ = await pressed.value
        XCTAssertNil(model.agentChoice.otherProvider)
        XCTAssertEqual(model.agentChoice.selected, .claude)
        XCTAssertTrue(model.canContinue)
        XCTAssertEqual(spy.calls, [])
    }

    /// "Run setup again" cuts the recheck off: its late answer is dropped.
    func testInterruptedRecheckReplacesNothing() async {
        let gate = GatedCheck()
        let (model, pressed) = await overtakenModel(gate)
        model.prepareForRerun()
        gate.release(1, with: Self.claudeReady)
        let route = await pressed.value
        XCTAssertNil(route)
        XCTAssertEqual(spy.calls, [])
        XCTAssertNil(model.agentChoice.selected)
        XCTAssertFalse(model.canContinue)
    }

    /// A tap while the recheck runs is later than the change: it wins even
    /// when the provider then passes.
    func testTapDuringTheRecheckWins() async {
        let gate = GatedCheck()
        let (model, pressed) = await overtakenModel(gate)
        model.pickAgent(.claude)
        gate.release(1, with: Self.answer("sample-agent") { _ in true })
        _ = await pressed.value
        XCTAssertTrue(model.agentChoice.showsTiles)
        XCTAssertEqual(model.agentChoice.selected, .claude)
        let route = await model.submit(hasSlackAccount: true)
        XCTAssertNotNil(route)
        XCTAssertEqual(savedAgents, ["agent claude"])
    }

    /// A tapped agent that is not ready does not block the step once the
    /// configured agent works; nothing is written.
    func testTapOnAnAgentThatIsNotReadyYieldsToTheWorkingProvider() async {
        let gate = GatedCheck()
        let (model, pressed) = await overtakenModel(gate)
        model.pickAgent(.codex)
        gate.release(1, with: Self.answer("sample-agent") { _ in true })
        _ = await pressed.value
        XCTAssertEqual(model.agentChoice.otherProvider, "Sample")
        XCTAssertTrue(model.canContinue)
        let route = await model.submit(hasSlackAccount: true)
        XCTAssertNotNil(route)
        XCTAssertEqual(savedAgents, [])
    }

    /// Settings moves on from the pending agent while its recheck runs: a tap
    /// made after that change wins over the provider that replaced it too.
    func testTapWinsOverTheProviderThatReplacedThePendingAgent() async {
        let gate = GatedCheck()
        let (model, pressed) = await overtakenModel(gate)
        spy.configured = "ollama"
        gate.release(1, with: Self.answer("sample-agent") { _ in true })
        await yieldALot()
        XCTAssertEqual(gate.calls, 3)
        model.pickAgent(.claude)
        gate.release(2, with: OnboardingAgentCheckResult(otherProvider: "Ollama / Local"))
        _ = await pressed.value
        XCTAssertTrue(model.agentChoice.showsTiles)
        XCTAssertEqual(model.agentChoice.selected, .claude)
        let route = await model.submit(hasSlackAccount: true)
        XCTAssertNotNil(route)
        XCTAssertEqual(savedAgents, ["agent claude"])
    }

    /// The same tap on an agent that is not ready yields to the provider.
    func testTapNotReadyYieldsToTheProviderThatReplacedThePendingAgent() async {
        let gate = GatedCheck()
        let (model, pressed) = await overtakenModel(gate)
        spy.configured = "ollama"
        gate.release(1, with: Self.answer("sample-agent") { _ in true })
        await yieldALot()
        model.pickAgent(.codex)
        gate.release(2, with: OnboardingAgentCheckResult(otherProvider: "Ollama / Local"))
        _ = await pressed.value
        XCTAssertEqual(model.agentChoice.otherProvider, "Ollama / Local")
        XCTAssertTrue(model.canContinue)
    }

    /// No pending agent involved: a tap during Ollama's check changes
    /// nothing about its result (#3586), and the tiles are not checked again.
    func testTapDuringOllamasOwnCheckBehavesAsBefore() async {
        let gate = GatedCheck()
        let tiles = Counter()
        spy.configured = "ollama"
        let model = makeModel(
            checkTiles: {
                tiles.value += 1
                return Self.claudeReady
            },
            checkAgents: { await gate.runCheck() }
        )
        let check = Task { await model.prepareGoalsStep(configuredLanguage: nil) }
        await yieldALot()
        model.pickAgent(.claude)
        gate.release(0, with: OnboardingAgentCheckResult(otherProvider: "Ollama / Local"))
        await check.value
        XCTAssertEqual(tiles.value, 0)
        XCTAssertEqual(model.agentChoice.otherProvider, "Ollama / Local")
    }

    /// Settings changes the provider while Continue's own steps run: the
    /// goals are not saved and no route is returned before it is tested.
    func testProviderChangedWhileContinueRunsIsTestedBeforeTheGoalsAreSaved() async {
        for works in [true, false] {
            spy = Spy()
            defaults.removePersistentDomain(forName: suiteName)
            let model = settingsModel { _ in works }
            await model.prepareGoalsStep(configuredLanguage: nil)
            model.toggleGoal(.meetings)
            let before = model.savedGoals
            spy.onFeatures = { $0.configured = "sample-agent" }
            let stopped = await model.submit(hasSlackAccount: true)
            XCTAssertNil(stopped)
            XCTAssertEqual(model.savedGoals, before)
            XCTAssertNil(defaults.object(forKey: OnboardingGoalsModel.goalsKey))
            XCTAssertFalse(model.isContinuing)
            XCTAssertEqual(model.agentChoice.otherProvider, "Sample")
            XCTAssertEqual(model.canContinue, works)

            spy.onFeatures = nil
            let route = await model.submit(hasSlackAccount: true)
            XCTAssertEqual(route != nil, works)
            XCTAssertEqual(savedAgents, [])
        }
    }

    // MARK: - A sign-in belongs to its agent

    /// The overtaken pick goes, and its sign-in with it: the next selected
    /// agent shows neither its terminal nor its exit message.
    func testOvertakenProviderDropsTheSignInWithThePick() async {
        for exitCode: Int32? in [nil, 1] {
            spy = Spy()
            registerSample()
            var answer = OnboardingAgentCheckResult(
                statuses: [.claude: .signedOut, .codex: .signedOut, .opencode: .notInstalled, .agy: .notInstalled, .copilot: .notInstalled]
            )
            let model = makeModel { answer }
            await model.prepareGoalsStep(configuredLanguage: nil)
            var closed = 0
            model.onSignInClosed = { closed += 1 }
            model.pickAgent(.claude)
            model.signInStarted()
            if let exitCode { await model.signInEnded(exitCode: exitCode) }

            spy.configured = "sample-agent"
            answer.otherProvider = "Sample"
            answer.otherProviderFailure = "Couldn’t reach it."
            await model.runAgentCheck()
            XCTAssertNil(model.agentChoice.selected)
            XCTAssertEqual(model.agentChoice.signIn, .idle)
            XCTAssertEqual(closed, exitCode == nil ? 1 : 0, "a running terminal is stopped, once")

            model.pickAgent(.codex)
            XCTAssertEqual(model.agentChoice.signIn, .idle)
            XCTAssertEqual(model.agentChoice.signInToOpen, .codex)
        }
    }

    /// Settings moves to the agent the owner is signing in to: the terminal
    /// (or its exit message) stays through the check. Any other provider
    /// still closes it, and the pick is dropped either way.
    func testTheAgentBeingSignedInToKeepsItsSignInWhenItBecomesTheProvider() async {
        for exitCode: Int32? in [nil, 1] {
            spy = Spy()
            var answer = OnboardingAgentCheckResult(
                statuses: [.claude: .ready, .codex: .signedOut, .opencode: .notInstalled, .agy: .notInstalled, .copilot: .signedOut]
            )
            let gate = GatedCheck()
            var gated = false
            let model = makeModel { gated ? await gate.runCheck() : answer }
            await model.prepareGoalsStep(configuredLanguage: nil)
            var closed = 0
            model.onSignInClosed = { closed += 1 }
            model.pickAgent(.copilot)
            model.signInStarted()
            if let exitCode { await model.signInEnded(exitCode: exitCode) }
            let shown = model.agentChoice.signIn

            spy.configured = " copilot "
            gated = true
            let pressed = Task { await model.runAgentCheck() }
            await yieldALot()
            XCTAssertEqual(model.agentChoice.selected, .copilot, "while the check runs")
            XCTAssertEqual(model.agentChoice.signIn, shown, "while the check runs")
            gate.release(0, with: answer)
            await pressed.value
            XCTAssertEqual(model.agentChoice.selected, .copilot)
            XCTAssertEqual(model.agentChoice.signIn, shown)
            XCTAssertFalse(model.agentChoice.picked, "the provider holds it now, not the older tap")
            XCTAssertEqual(closed, 0)

            gated = false
            answer.statuses[.claude] = .signedOut
            spy.configured = "codex"
            await model.runAgentCheck()
            XCTAssertEqual(model.agentChoice.selected, .codex)
            XCTAssertEqual(model.agentChoice.signIn, .idle)
            XCTAssertEqual(closed, exitCode == nil ? 1 : 0)
        }
    }

    /// A check that moves the preselection does the same.
    func testRecheckThatMovesThePreselectionResetsTheSignIn() async {
        spy.configured = nil
        var answer = OnboardingAgentCheckResult(
            statuses: [.claude: .signedOut, .codex: .notInstalled, .opencode: .notInstalled, .agy: .notInstalled, .copilot: .notInstalled]
        )
        let model = makeModel { answer }
        await model.prepareGoalsStep(configuredLanguage: nil)
        model.signInStarted()
        await model.signInEnded(exitCode: 1)
        XCTAssertEqual(model.agentChoice.signIn, .ended(1))
        answer.statuses[.codex] = .ready
        await model.runAgentCheck()
        XCTAssertEqual(model.agentChoice.selected, .codex)
        XCTAssertEqual(model.agentChoice.signIn, .idle)
    }

    // MARK: - Check again after the pending agent failed

    func testFailedPendingAgentShowsCheckAgainAndAsksForAPick() async {
        let model = pendingAgentModel { ["": .init(ok: false), "claude": .init(ok: true)] }
        await model.prepareGoalsStep(configuredLanguage: nil)
        XCTAssertNil(model.agentChoice.setup)
        XCTAssertTrue(model.agentChoice.showsCheckAgain)
        XCTAssertEqual(model.agentChoice.continueHint, "Pick an AI agent to continue")
        // A ready pick has no setup panel either; the failure is still shown.
        model.pickAgent(.claude)
        XCTAssertTrue(model.agentChoice.showsCheckAgain)
        // An agent that is not ready brings the panel's own button.
        model.pickAgent(.codex)
        XCTAssertNotNil(model.agentChoice.setup)
        XCTAssertFalse(model.agentChoice.showsCheckAgain)
    }

    func testFailedPendingAgentWithNoReadyTileKeepsTheHint() async {
        let model = pendingAgentModel { ["": .init(ok: false)] }
        await model.prepareGoalsStep(configuredLanguage: nil)
        XCTAssertTrue(model.agentChoice.showsCheckAgain)
        XCTAssertEqual(model.agentChoice.continueHint, "Continue unlocks once an AI agent is ready")
    }

    func testOllamaFailureShowsNoExtraCheckAgain() async {
        spy.configured = "ollama"
        spy.cliResult.otherProvider = "Ollama / Local"
        spy.cliResult.otherProviderFailure = "Couldn’t reach it."
        let model = await readyModel()
        XCTAssertEqual(model.agentChoice.selected, .claude)
        XCTAssertFalse(model.agentChoice.showsCheckAgain)
    }
}
