import Foundation
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore

/// The Go twin `internal/sessionstate` resolves the same rows to the same
/// states: both read `internal/sessionstate/testdata/status_cases.json`.
/// Lives in the Desktop test target (not Tests/Core) because `SessionControl`,
/// whose `isIdle`/`isWorking` the Go predicates mirror, is an app type.
@MainActor
final class SessionAgentStatusFixtureTests: XCTestCase {
    private struct Fixture: Decodable {
        let now: String
        let cases: [Case]
    }

    private struct Case: Decodable {
        let name: String
        let row: Row
        let expect: Expect
    }

    private struct Row: Decodable {
        let agentState: String?
        let agentStateAt: String?
        let finishedAt: String?
        let agentFailedAt: String?
        let agentBackground: Int?
        let agentBackgroundAt: String?
        let agentBackgroundShells: Int?
        let openAsks: Int
        let openQuestionAsks: Int
        let openReviewAsks: Int
        let specReviewRound: Int
        let runStartedAt: String
        /// The row's live sub-sessions (absent = 0).
        let liveChildren: Int?
        let kind: String?
        let agentWatchIssue: String?

        enum CodingKeys: String, CodingKey {
            case agentState = "agent_state", agentStateAt = "agent_state_at", finishedAt = "finished_at"
            case agentFailedAt = "agent_failed_at", agentBackground = "agent_background"
            case agentBackgroundAt = "agent_background_at", agentBackgroundShells = "agent_background_shells"
            case openAsks = "open_asks"
            case openQuestionAsks = "open_question_asks", openReviewAsks = "open_review_asks"
            case specReviewRound = "spec_review_round", runStartedAt = "run_started_at"
            case liveChildren = "live_children", kind, agentWatchIssue = "agent_watch_issue"
        }
    }

    private struct Expect: Decodable {
        let state: String
        let hooksReported: Bool
        let idle: Bool
        let working: Bool
        let needsApproval: Bool
        /// The background shell count shown; absent = 0.
        let backgroundShells: Int?
        /// Absent = false.
        let eventsLost: Bool? // swiftlint:disable:this discouraged_optional_boolean
        /// Absent = `needsApproval`.
        let mayShowDialog: Bool? // swiftlint:disable:this discouraged_optional_boolean

        enum CodingKeys: String, CodingKey {
            case state, idle, working
            case hooksReported = "hooks_reported", needsApproval = "needs_approval"
            case backgroundShells = "background_shells"
            case eventsLost = "events_lost", mayShowDialog = "may_show_dialog"
        }
    }

    /// PROJ-11 (amended, ask #1545): the Go cases with live sub-sessions —
    /// a child live → Sub-sessions working, the last one stopped → the
    /// stored state — resolve the same here; the fixture holds both.
    func testProj11_SubSessionsWorkingMatchesTheGoCases() throws {
        let cases = try Self.fixture().cases.filter { $0.row.liveChildren != nil }
        XCTAssertTrue(cases.contains { $0.expect.state == "sub_sessions_working" })
        XCTAssertTrue(cases.contains { $0.row.liveChildren == 0 && $0.expect.state == "stopped" })
        try testEveryGoFixtureCaseResolvesTheSame()
    }

    /// Tests/<this file> -> the repository root, three levels up.
    private static func fixture() throws -> Fixture {
        var root = URL(fileURLWithPath: #filePath)
        for _ in 0..<3 { root.deleteLastPathComponent() }
        let url = root.appendingPathComponent("internal/sessionstate/testdata/status_cases.json")
        return try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: url))
    }

    func testEveryGoFixtureCaseResolvesTheSame() throws {
        let fixture = try Self.fixture()
        let now = try XCTUnwrap(SessionAgentStatus.parseStamp(fixture.now))
        XCTAssertFalse(fixture.cases.isEmpty)

        for item in fixture.cases {
            let row = item.row
            let live = !row.runStartedAt.isEmpty
            let started = live ? SessionAgentStatus.parseStamp(row.runStartedAt) : nil
            // A parent's live sub-sessions are child rows the host runs, as
            // the state center reads them (Go fills Row.LiveChildren).
            let children = (0..<(row.liveChildren ?? 0)).map { offset in
                SessionAgentStateRow(id: 100 + Int64(offset), projectID: 1, title: "child", agentState: "working",
                                     agentStateAt: row.runStartedAt, workbenchName: "wb", parentSessionID: 1)
            }
            var stateRow = SessionAgentStateRow(
                id: 1, projectID: 1, title: "t", agentState: row.agentState, agentStateAt: row.agentStateAt,
                workbenchName: "wb", finishedAt: row.finishedAt, agentFailedAt: row.agentFailedAt,
                openAsks: row.openAsks, openQuestionAsks: row.openQuestionAsks, openReviewAsks: row.openReviewAsks,
                agentBackground: row.agentBackground, agentBackgroundAt: row.agentBackgroundAt,
                agentBackgroundShells: row.agentBackgroundShells, specReviewRound: row.specReviewRound
            )
            stateRow.kind = row.kind
            stateRow.agentWatchIssue = row.agentWatchIssue
            let childIDs = Set(children.map(\.id))
            let status = try XCTUnwrap(SessionAgentStatus.resolve(
                [stateRow] + children, liveIDs: (live ? Set<Int64>([1]) : []).union(childIDs),
                startedAt: started.map { [1: $0] } ?? [:], now: now
            )[1], item.name)
            XCTAssertEqual(Self.name(of: status), item.expect.state, item.name)
            XCTAssertEqual(status.hooksReported, item.expect.hooksReported, item.name)
            XCTAssertEqual(SessionControl.isIdle(status), item.expect.idle, item.name)
            XCTAssertEqual(SessionControl.isWorking(status), item.expect.working, item.name)
            XCTAssertEqual(status.state.kind == .needsApproval, item.expect.needsApproval, item.name)
            XCTAssertEqual(status.eventsLost, item.expect.eventsLost ?? false, item.name)
            XCTAssertEqual(status.mayShowDialog, item.expect.mayShowDialog ?? item.expect.needsApproval, item.name)
            XCTAssertEqual(status.state.backgroundShells, item.expect.backgroundShells ?? 0, item.name)
        }
    }

    /// Go's state names; `marked_idle` is a running session holding only the
    /// run's mark.
    private static func name(of status: SessionAgentStatus) -> String {
        switch status.state.kind {
        case .notStarted: return "not_started"
        case .running: return status.runMarked ? "marked_idle" : "running"
        case .working: return "working"
        case .needsApproval: return "needs_approval"
        case .failed: return "error"
        case .waitingOnAsk: return "waiting_for_you"
        case .stopped: return "stopped"
        case .finished: return "finished"
        case .background: return "agents_working"
        case .readyToCheck: return "ready_to_check"
        case .specReview: return "spec_review"
        case .subSessionsWorking: return "sub_sessions_working"
        }
    }
}
