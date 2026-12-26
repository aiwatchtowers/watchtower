import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore

/// Spec 2026-10-12 §8 (board #399): how lines are typed into each agent,
/// read off the decoded registry and pinned to Go's generated fixture.
final class AgentInputProfileTests: XCTestCase {
    /// Every session row's profile equals the fixture's composer facts.
    func testDecodedRegistryEqualsTheGeneratedFixture() throws {
        XCTAssertEqual(AgentKind.allCases.map(\.rawValue), AgentFixtures.sessionKinds)
        for kind in AgentKind.allCases {
            let row = try XCTUnwrap(AgentFixtures.row(kind.rawValue), kind.rawValue)
            let profile = AgentInputProfile.for(kind)
            XCTAssertEqual(profile.submit, row.submit, kind.rawValue)
            XCTAssertEqual(profile.newline, row.newline, kind.rawValue)
            XCTAssertEqual(profile.pasteSettle, .milliseconds(row.pasteSettleMS), kind.rawValue)
            XCTAssertEqual(profile.submitSettle, .milliseconds(row.submitSettleMS), kind.rawValue)
            XCTAssertEqual(profile.exactDraft, row.exactDraft, kind.rawValue)
        }
    }

    /// Spec I1: Claude Code's delivery is byte-identical — a CR submit, no
    /// agent-specific newline, the 150 ms hand-off and 500 ms answer pauses
    /// of boards #379/#380.
    func testClaudeProfileBytesUnchanged() {
        let claude = AgentInputProfile.for(.claude)
        XCTAssertEqual(claude.submit, [0x0D])
        XCTAssertNil(claude.newline)
        XCTAssertEqual(claude.pasteSettle, .milliseconds(150))
        XCTAssertEqual(claude.submitSettle, .milliseconds(500))
        XCTAssertTrue(claude.exactDraft)
    }

    /// Task 0 capture: CR submits a bracketed paste, Ctrl+J (LF) inserts a
    /// line break; the pauses are Claude Code's (spec §8).
    func testCodexProfileIsCRSubmitWithCtrlJNewline() {
        let codex = AgentInputProfile.for(.codex)
        XCTAssertEqual(codex.submit, [0x0D])
        XCTAssertEqual(codex.newline, [0x0A])
        XCTAssertEqual(codex.pasteSettle, AgentInputProfile.for(.claude).pasteSettle)
        XCTAssertEqual(codex.submitSettle, AgentInputProfile.for(.claude).submitSettle)
        XCTAssertFalse(codex.exactDraft)
    }

    /// An id no session row has is typed into as `.unidentified`.
    func testUnknownAgentIsUnidentified() {
        XCTAssertEqual(AgentInputProfile.for(AgentKind(registryID: "gemini")), .unidentified)
    }

    /// Every agent has a profile with a key that submits, a newline that is
    /// not that key (it would never read as a submit), and an answer pause
    /// no shorter than the hand-off's.
    func testEveryAgentHasAUsableProfile() {
        for kind in AgentKind.allCases {
            let profile = AgentInputProfile.for(kind)
            XCTAssertFalse(profile.submit.isEmpty, "\(kind)")
            XCTAssertNotEqual(profile.newline, profile.submit, "\(kind)")
            XCTAssertNotEqual(profile.newline, [], "\(kind): an empty newline would match every input")
            XCTAssertGreaterThan(profile.pasteSettle, .zero, "\(kind)")
            XCTAssertGreaterThanOrEqual(profile.submitSettle, profile.pasteSettle, "\(kind)")
        }
    }
}
