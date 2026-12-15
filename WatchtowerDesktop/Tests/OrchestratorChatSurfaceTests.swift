import ChatUI
import ChatWire
import SwiftUI
import ViewInspector
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerInterface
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
        XCTAssertTrue(LLMPurposeNames.knownPurposes.contains("watchman.checkin"), "the goal chat's check-in (#3048)")
        XCTAssertEqual(LLMPurposeNames.display(purpose: "watchman.checkin").name, "Watchman — check-ins")
        XCTAssertEqual(LLMPurposeNames.display(purpose: "watchman.checkin").group, "Watchman")
    }

    /// The console takes files like the goal chat (#3014 A5) and sends a message of files only (B1).
    func testTakesFiles() {
        let spec = OrchestratorChatSurface.spec(workbenchID: 7, conversationID: 5)
        XCTAssertTrue(spec.attachments)
        XCTAssertFalse(spec.filesNeedText)
        let goal = WatchmanChatSurface.spec(target: 1, conversationID: 5, tools: false) {}
        XCTAssertFalse(goal.filesNeedText)
    }

    /// The console draws an owner message's files; a message of files only has no empty bubble.
    func testMessageDrawsItsFiles() throws {
        let files = [ChatFeed.Attachment(id: 1, name: "plan.png", mime: "image/png", size: 2048),
                     ChatFeed.Attachment(id: 2, name: "notes.md", mime: "text/markdown", size: 12)]
        let filesOnly = OrchestratorMessageView(
            message: OrchestratorMessageEntry(messageID: 9, role: "user", text: "", status: "complete", turnID: "t"),
            attachments: files)
        XCTAssertEqual(try filesOnly.inspect().findAll(AttachmentPartView.self).count, 2)
        XCTAssertTrue(try filesOnly.inspect().findAll(ViewType.Text.self).allSatisfy { try !$0.string().isEmpty },
                      "no empty bubble")
        let withText = OrchestratorMessageView(
            message: OrchestratorMessageEntry(messageID: 9, role: "user", text: "look", status: "complete", turnID: "t"),
            attachments: files)
        XCTAssertNoThrow(try withText.inspect().find(text: "look"))
        XCTAssertEqual(try withText.inspect().findAll(AttachmentPartView.self).count, 2)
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
