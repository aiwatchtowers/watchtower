import XCTest
import WatchtowerCore
@testable import WatchtowerDesktop

/// The unknown-row shot (#2850 Task 10, spec P1): a session whose kind no
/// registry row has shows "unknown agent <id>" in the agent tag slot and
/// the not-supported caption, beside a known agent's row.
@MainActor
final class UnknownAgentShotTests: XCTestCase {
    func testTheUnknownRowCarriesTheUnknownAgentTag() {
        let rows = UnknownAgentShotFixtures.rows()
        XCTAssertEqual(rows.map(\.agentTag), ["unknown agent gemini", AgentKind.codex.displayName])
        XCTAssertEqual(rows.first?.caption, SessionSwitcherPresentation.unsupportedCaption)
    }

    func testTheShotIsInTheCatalog() {
        XCTAssertTrue(DesignShotCatalog.all.contains { $0.name == "session-row-unknown-agent" })
    }
}
