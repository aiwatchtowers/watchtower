@testable import WatchtowerCore
import XCTest

/// The session strip's status chip and folder chip (spec 2026-12-09
/// workbench-header-compact §2–§3).
final class SessionStatusChipPresentationTests: XCTestCase {
    private typealias State = SessionSwitcherPresentation.State

    func testShortCaptionPerState() {
        let cases: [(State, String)] = [
            (.live(.working), "Working"),
            (.live(.background, backgroundAgents: 2), "2 agents"),
            (.live(.background, backgroundAgents: 1), "1 agent"),
            (State(kind: .waitingOnAsk, live: false, openAsks: 1, oldestAskID: 12), "Ask #12"),
            (State(kind: .waitingOnAsk, live: false, openAsks: 1), "Waiting for you"),
            (.live(.stopped), "Idle"),
            (.live(.subSessionsWorking), "Sub-sessions"),
            (.live(.needsApproval), "Approval"),
            (State(kind: .notStarted, live: false), "Not running"),
            (.live(.background, backgroundShells: 1), "1 task"),
            (.live(.background, backgroundShells: 3), "3 tasks"),
            (.live(.background), "Agents")
        ]
        for (state, short) in cases {
            XCTAssertEqual(SessionStatePresentation.shortCaption(for: state), short, "\(state.kind)")
        }
    }

    /// Every kind has a short caption no longer than the chip's room.
    func testEveryShortCaptionIsShort() {
        for kind in State.Kind.allCases {
            let state = State(kind: kind, live: true, openAsks: 3, oldestAskID: 12345)
            XCTAssertLessThanOrEqual(SessionStatePresentation.shortCaption(for: state).count, 16, "\(kind)")
        }
    }

    /// The tooltip is the full caption, and a not-watched session's reason.
    func testChipHelpIsTheFullCaption() throws {
        XCTAssertEqual(SessionStatePresentation.chipHelp(for: .live(.background, backgroundAgents: 3)),
                       "3 agents working")
        let missing = State(kind: .working, live: true, watchIssue: "missing")
        let help = SessionStatePresentation.chipHelp(for: missing)
        XCTAssertTrue(help.hasPrefix(SessionStatePresentation.caption(for: missing) + "\n"), help)
        XCTAssertTrue(help.hasSuffix(try XCTUnwrap(SessionStatePresentation.watchIssueHelp(for: missing))), help)
    }

    func testBackgroundLineCountsAgentsThenShells() {
        typealias Pop = SessionStatusPopoverPresentation
        XCTAssertNil(Pop.background(.live(.working)))
        XCTAssertEqual(Pop.background(.live(.background, backgroundAgents: 2)), "2 agents")
        XCTAssertEqual(Pop.background(.live(.background, backgroundAgents: 1, backgroundShells: 2)),
                       "1 agent · 2 background tasks")
        XCTAssertEqual(Pop.background(.live(.background, backgroundShells: 1)), "1 background task")
    }

    /// Nothing inside the state: the chip does not open.
    func testAnEmptyPopoverDoesNotOpen() {
        typealias Pop = SessionStatusPopoverPresentation
        XCTAssertTrue(Pop.content(state: .live(.stopped), asks: [], children: []).isEmpty)
        XCTAssertFalse(Pop.content(state: .live(.stopped), asks: [Pop.Ask(id: 4, title: "Spec")], children: []).isEmpty)
        let child = Pop.Child(id: 9, title: "child", state: .live(.working))
        XCTAssertFalse(Pop.content(state: .live(.subSessionsWorking), asks: [], children: [child]).isEmpty)
        XCTAssertFalse(Pop.content(state: .live(.background, backgroundAgents: 1), asks: [], children: []).isEmpty)
    }

    /// A failed session opens on its error and when it stopped; a not-watched
    /// one on the reason; neither leaks into another state.
    func testErrorAndWatchIssueOpenThePopover() {
        typealias Pop = SessionStatusPopoverPresentation
        let at = Date(timeIntervalSince1970: 1_000)
        let failed = Pop.content(state: .live(.failed, error: "rate_limit"), asks: [], children: [], failedAt: at)
        XCTAssertEqual(failed.error, "The agent stopped on: rate limit.")
        XCTAssertEqual(failed.failedAt, at)
        XCTAssertFalse(failed.isEmpty)
        XCTAssertEqual(Pop.content(state: .live(.failed), asks: [], children: []).error, "The agent stopped on an error.")

        let idle = Pop.content(state: .live(.stopped, error: "rate_limit"), asks: [], children: [], failedAt: at)
        XCTAssertNil(idle.error)
        XCTAssertNil(idle.failedAt)

        let missing = State(kind: .working, live: true, watchIssue: "missing")
        let unwatched = Pop.content(state: missing, asks: [], children: [])
        XCTAssertEqual(unwatched.watchIssue, SessionStatePresentation.watchIssueHelp(for: missing))
        XCTAssertFalse(unwatched.isEmpty)
    }

    /// Running agents by task, the longest-running first; finished ones and
    /// blank fields left out.
    func testAgentsComeFromTheLiveFeed() {
        typealias Pop = SessionStatusPopoverPresentation
        XCTAssertEqual(Pop.agents(nil), [])
        let early = Date(timeIntervalSince1970: 100), late = Date(timeIntervalSince1970: 200)
        let live = SessionFeedLive(observedAt: late, agents: [
            SessionLiveAgent(ref: .init(toolUseID: "b", type: "Explore", status: "running"), startedAt: late),
            SessionLiveAgent(ref: .init(toolUseID: "a", type: "codex-review", description: "review the diff", status: "running"),
                             startedAt: early, action: SessionLiveAction(tool: "Bash", summary: "go test ./internal/db")),
            SessionLiveAgent(ref: .init(toolUseID: "c", type: "Explore", status: "finished"), startedAt: early),
            SessionLiveAgent(ref: .init(toolUseID: "d", type: "Explore", status: "unknown"), startedAt: early)
        ])
        XCTAssertEqual(Pop.agents(live), [
            Pop.Agent(id: "a", name: "review the diff", doing: "go test ./internal/db", startedAt: early),
            Pop.Agent(id: "b", name: "Explore", doing: nil, startedAt: late)
        ])
    }

    func testHomeFolderNameIsTheLastComponent() {
        XCTAssertEqual(SessionNestingPresentation.homeFolderName(folderPath: "/tmp/acme/watchtower", fallback: "w"),
                       "watchtower")
        XCTAssertEqual(SessionNestingPresentation.homeFolderName(folderPath: "/tmp/acme/app/", fallback: "w"), "app")
        XCTAssertEqual(SessionNestingPresentation.homeFolderName(folderPath: "", fallback: "bench"), "bench")
        XCTAssertEqual(SessionNestingPresentation.homeFolderName(folderPath: "/", fallback: "bench"), "bench")
    }
}
