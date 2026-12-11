import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore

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
}
