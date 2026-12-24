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
    }

    private static let claudeReady = OnboardingAgentCheckResult(statuses: [.claude: .ready, .codex: .notInstalled])
    private static let bothReady = OnboardingAgentCheckResult(statuses: [.claude: .ready, .codex: .ready])
    private static let noneInstalled = OnboardingAgentCheckResult(statuses: [.claude: .notInstalled, .codex: .notInstalled])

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
        checkAgents: (() async -> OnboardingAgentCheckResult)? = nil
    ) -> OnboardingGoalsModel {
        let spy = self.spy
        return OnboardingGoalsModel(
            defaults: defaults,
            systemLanguage: systemLanguage,
            checkAgents: checkAgents ?? { spy.cliResult },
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
                    return (spy.featuresFailure, spy.featuresChanged)
                },
                historyDepthUnset: { spy.historyUnset },
                setHistoryDepth: { spy.calls.append("history \($0)") },
                saveAgent: {
                    spy.calls.append("agent \($0)")
                    if let error = spy.saveError { throw error }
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

    func testDefaultGoalsAreAllFour() {
        let model = makeModel()
        XCTAssertEqual(model.selection.goals, [.workCommunication, .tasksAndJira, .meetings, .development])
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
        spy.cliResult = OnboardingAgentCheckResult(statuses: [.claude: .signedOut, .codex: .notInstalled])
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
    /// and the goals are not saved as the route.
    func testFailedFeatureApplyDoesNotAdvance() async {
        spy.featuresFailure = "features enable tracks: exit 1"
        let model = await readyModel()
        model.toggleGoal(.meetings)
        let route = await model.submit(hasSlackAccount: true)
        XCTAssertNil(route)
        XCTAssertEqual(model.continueError, "features enable tracks: exit 1")
        XCTAssertFalse(model.isContinuing)
        XCTAssertEqual(model.savedGoals, OnboardingGoalsModel.defaultGoals)
        XCTAssertNil(defaults.stringArray(forKey: OnboardingGoalsModel.goalsKey))
    }

    func testCustomizedSelectionIsWhatGetsApplied() async {
        let model = await readyModel()
        model.selection.setFeature("ideas", enabled: false)
        _ = await model.submit(hasSlackAccount: true)
        XCTAssertEqual(spy.appliedSelection?.isEnabled("ideas"), false)
        XCTAssertEqual(spy.appliedSelection?.isEnabled("tracks"), true)
    }

    /// Zero goals is allowed and behaves like Development only: Connect is
    /// skipped.
    func testZeroGoalsContinuesAsDevelopmentOnly() async {
        let model = await readyModel()
        model.selection.goals = []
        let route = await model.submit(hasSlackAccount: false)
        XCTAssertEqual(route?.step(after: .purpose), .complete)
        XCTAssertEqual(spy.appliedSelection?.enabledFeatureIDs, OnboardingFeaturePlan.alwaysOnFeatureIDs)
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
        gate.release(0, with: OnboardingAgentCheckResult(statuses: [.claude: .signedOut, .codex: .notInstalled]))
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
        spy.cliResult = OnboardingAgentCheckResult(statuses: [.claude: .signedOut, .codex: .notInstalled])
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
        XCTAssertFalse(model.selection.goals.contains(.meetings), "the deselected goal stays deselected (no reset to defaults)")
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
            checkAgents: { OnboardingAgentCheckResult(statuses: [.claude: .ready, .codex: .notInstalled]) },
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

    /// The provider changed in Settings after the check preselected an agent.
    func testPendingAgentProviderSetAfterTheCheckIsKept() async {
        spy.configured = nil
        registerSample()
        let model = await readyModel()
        XCTAssertEqual(model.agentChoice.selected, .claude)
        spy.configured = "sample-agent"
        _ = await model.submit(hasSlackAccount: true)
        XCTAssertEqual(savedAgents, [])
        model.pickAgent(.claude)
        _ = await model.submit(hasSlackAccount: true)
        XCTAssertEqual(savedAgents, ["agent claude"])
    }
}
