import SwiftUI
import ViewInspector
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// The console chat's surface (#2731 §6.1): Go composes the turn, the Mac
/// names itself, and the chat writes through the action feed.
@MainActor
final class OrchestratorChatSurfaceTests: XCTestCase {
    func testSpecComposesWithTurnOrigin() {
        let spec = OrchestratorChatSurface.spec(workbenchID: 7, conversationID: 5)
        XCTAssertEqual(spec.compose, "orchestrator")
        XCTAssertEqual(spec.composeArgs, ["--turn-origin", "mac"])
        XCTAssertEqual(spec.toolAccess, .actions(surface: "orchestrator"))
        XCTAssertFalse(spec.historyInPrompt, "Go builds the replay")
        XCTAssertEqual(spec.key, EmbeddedChatKey(contextType: "orchestrator", contextID: "7", conversationID: 5))
        XCTAssertEqual(spec.runOptions().purpose, "orchestrator.chat")
        XCTAssertTrue(LLMPurposeNames.knownPurposes.contains("orchestrator.chat"))
        XCTAssertTrue(LLMPurposeNames.knownPurposes.contains("orchestrator.now"))
    }

    /// The console's composer marks its engine shown: the center's idle sweep
    /// must not release the chat while the tab is on screen.
    func testComposerKeepsItsEngineShown() throws {
        var now = Date(timeIntervalSince1970: 1_000)
        let center = EmbeddedChatCenter(idleTTL: 60, clock: { now }, makeEngine: { spec, gate in
            EmbeddedChatEngine(spec: spec, store: MemoryEmbeddedChatStore(), aiService: ScriptedAIService(), gate: gate)
        })
        let spec = OrchestratorChatSurface.spec(workbenchID: 7, conversationID: 5)
        let engine = center.engine(for: spec)
        let (pool, path) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: path) }
        let feed = OrchestratorFeedViewModel(
            workbenchID: 7, journal: WatchmanJournalViewModel { .init(nights: [], deciding: []) },
            actions: AgentActionFeed(dbPool: pool, cliRunner: FakeCLIRunner()), deps: .none)
        let composer = ProjectConsoleComposer(feed: feed, engine: engine, center: center)
        try composer.inspect().find(EmbeddedChatComposer.self).callOnAppear()
        now += 3_600
        center.sweep()
        XCTAssertNotNil(center.loaded(spec.key), "a shown chat stays loaded")
    }

    /// A coach decision that landed reports nothing; only a failure is a reason.
    func testCoachDecisionThatLandedIsNoError() async throws {
        let (pool, path) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: path) }
        let appState = AppState()
        let runner = FakeCLIRunner()
        let deps = appState.orchestratorDeps(pool: pool, workbenchID: 1, coachRunner: runner)
        let reason = await deps.coach(60, true)
        XCTAssertNil(reason)
        XCTAssertTrue(runner.invocations.contains(["coach", "accept", "60", "--json"]), "\(runner.invocations)")
    }
}
