import WatchtowerKit
import XCTest
@testable import WatchtowerMobile

/// The workchat's live line (#2936, spec 2026-12-13 §3.1): pure, from the hook state and the chat's `activity`.
final class WorkchatLiveLineModelTests: XCTestCase {
    private let t0 = Date(timeIntervalSince1970: 1_700_000_000)

    private func make(
        _ kind: TerminalSessionState.Kind = .working,
        stateAt: Date? = nil,
        activity: SessionChat.Activity?,
        macOnline: Bool = true,
        fromKeptCopy: Bool = false,
        glyph: String? = "",
        dataAt: Date? = nil
    ) -> WorkchatLiveLineModel? {
        WorkchatLiveLineModel.make(
            stateKind: kind, stateGlyph: glyph, stateAt: stateAt, activity: activity, macOnline: macOnline,
            fromKeptCopy: fromKeptCopy, dataAt: dataAt
        )
    }

    /// The view's gate for a live Working session.
    private func gate(_ activity: SessionChat.Activity?, fromKeptCopy: Bool, glyph: String? = "") -> Bool {
        WorkchatLiveLineModel.shows(
            live: true, stateKind: .working, stateGlyph: glyph, activity: activity, fromKeptCopy: fromKeptCopy
        )
    }

    private var working: SessionChat.Activity {
        .init(
            turnActive: true, turnAt: t0,
            current: .init(tool: "Bash", summary: "go test", startedAt: t0.addingTimeInterval(30)),
            latest: .init(tool: "Read", summary: "main.go", startedAt: t0.addingTimeInterval(10), completedAt: t0.addingTimeInterval(20))
        )
    }

    func testWorkingWithCurrentShowsTool() throws {
        let line = try XCTUnwrap(make(stateAt: t0, activity: working))
        XCTAssertEqual(line.kind, .tool("Bash", "go test"))
        XCTAssertEqual(line.since, t0.addingTimeInterval(30))
        XCTAssertFalse(line.stale)
        XCTAssertNil(line.asOf)
        XCTAssertEqual(line.text, "Bash · go test")
        XCTAssertEqual(line.time(now: t0.addingTimeInterval(95)), "1:05")
    }

    func testWorkingNoCurrentShowsThinking() throws {
        let turnAt = t0.addingTimeInterval(5)
        let line = try XCTUnwrap(make(stateAt: t0, activity: .init(turnActive: true, turnAt: turnAt)))
        XCTAssertEqual(line.kind, .thinking)
        XCTAssertEqual(line.since, turnAt)
        XCTAssertEqual(line.text, "Thinking…")
    }

    /// An older Mac, a failed read, a subagent-less tail: the hook's Working, timed from its `state_at`.
    func testNoActivityFallsBackToHookState() throws {
        let line = try XCTUnwrap(make(stateAt: t0, activity: nil))
        XCTAssertEqual(line, WorkchatLiveLineModel(kind: .thinking, since: t0, stale: false, asOf: nil))
    }

    /// The hub's Working for background work or live sub-sessions after the turn: the main agent is at its prompt,
    /// so no "Thinking…" (fix round 2; replaces "the hook's Working wins over turn_active == false").
    func testBackgroundWorkWithoutTurnHidesRow() {
        XCTAssertNil(make(stateAt: t0, activity: .init(turnActive: false), fromKeptCopy: false))
        XCTAssertFalse(gate(.init(turnActive: false), fromKeptCopy: false))
    }

    /// A kept copy's "no turn" may predate a turn the owner started on the Mac since: the hook's Working wins.
    func testKeptCopyNoTurnStillShowsThinking() throws {
        let stale = SessionChat.Activity(
            turnActive: false, turnAt: t0, latest: .init(tool: "Read", summary: "a.go", startedAt: t0, completedAt: t0)
        )
        let stateAt = t0.addingTimeInterval(600)
        XCTAssertTrue(gate(stale, fromKeptCopy: true))
        let line = try XCTUnwrap(make(stateAt: stateAt, activity: stale, fromKeptCopy: true, dataAt: t0))
        XCTAssertEqual(line.kind, .thinking)
        XCTAssertEqual(line.text, "Thinking…")
        XCTAssertEqual(line.since, stateAt)
        XCTAssertTrue(line.stale)
    }

    /// The record itself (not a kept copy) saying "no turn": background work, hidden. The payload carries no read
    /// time, so the record is trusted (fix round 3).
    func testFreshRecordNoTurnHidesRow() {
        let fresh = SessionChat.Activity(turnActive: false, turnAt: t0)
        XCTAssertFalse(gate(fresh, fromKeptCopy: false))
        XCTAssertNil(make(stateAt: t0.addingTimeInterval(5), activity: fresh))
    }

    /// A kept copy with a tool running still shows that tool.
    func testKeptCopyRunningToolShowsTool() throws {
        let line = try XCTUnwrap(make(stateAt: t0, activity: working, fromKeptCopy: true, dataAt: t0))
        XCTAssertEqual(line.kind, .tool("Bash", "go test"))
    }

    /// The hub sends background agents ("person.2.fill") and background shells or live sub-sessions ("hourglass")
    /// as Working; a kept copy's "no turn" agrees with that, so the row stays hidden (fix round 4).
    func testKeptCopyBackgroundGlyphNoTurnHidesRow() {
        let noTurn = SessionChat.Activity(turnActive: false, turnAt: t0)
        for glyph in ["person.2.fill", "hourglass"] {
            XCTAssertNil(make(stateAt: t0, activity: noTurn, fromKeptCopy: true, glyph: glyph, dataAt: t0), glyph)
            XCTAssertFalse(gate(noTurn, fromKeptCopy: true, glyph: glyph), glyph)
        }
    }

    /// A plain Working (no glyph) over a kept copy's "no turn": the hook overtook the copy, "Thinking…".
    func testKeptCopyPlainWorkingGlyphShowsThinking() throws {
        let noTurn = SessionChat.Activity(turnActive: false, turnAt: t0)
        let line = try XCTUnwrap(make(stateAt: t0, activity: noTurn, fromKeptCopy: true, glyph: "", dataAt: t0))
        XCTAssertEqual(line.text, "Thinking…")
    }

    /// An open ask's glyph on Working is ambiguous (plain or background work with asks): the row shows.
    func testKeptCopyAskGlyphShowsThinking() throws {
        let noTurn = SessionChat.Activity(turnActive: false, turnAt: t0)
        let line = try XCTUnwrap(make(stateAt: t0, activity: noTurn, fromKeptCopy: true, glyph: "questionmark", dataAt: t0))
        XCTAssertEqual(line.kind, .thinking)
    }

    /// A tool running in the kept copy shows even on a background glyph.
    func testKeptCopyBackgroundGlyphRunningToolShowsTool() throws {
        let running = SessionChat.Activity(
            turnActive: false, turnAt: t0, current: .init(tool: "Bash", summary: "go test", startedAt: t0)
        )
        let line = try XCTUnwrap(make(stateAt: t0, activity: running, fromKeptCopy: true, glyph: "person.2.fill", dataAt: t0))
        XCTAssertEqual(line.text, "Bash · go test")
    }

    /// The hook overtook the kept copy: the "Thinking…" line is the hook's, so "as of" is its `state_at`, not the
    /// older kept time (fix round 4).
    func testKeptCopyOvertakenByHookIsAsOfStateAt() throws {
        let noTurn = SessionChat.Activity(turnActive: false, turnAt: t0)
        let stateAt = t0.addingTimeInterval(60)
        let line = try XCTUnwrap(make(stateAt: stateAt, activity: noTurn, fromKeptCopy: true, glyph: "", dataAt: t0))
        XCTAssertEqual(line.kind, .thinking)
        XCTAssertTrue(line.stale)
        XCTAssertEqual(line.asOf, stateAt)
    }

    func testGateShowsActiveTurnAndUnknownActivity() {
        XCTAssertTrue(gate(.init(turnActive: true), fromKeptCopy: false))
        XCTAssertTrue(gate(nil, fromKeptCopy: false))
    }

    /// A tool still running with the turn flag off (a read between the two): the tool shows.
    func testRunningToolWithoutTurnShowsTool() throws {
        let activity = SessionChat.Activity(
            turnActive: false, turnAt: t0, current: .init(tool: "Bash", summary: "make", startedAt: t0.addingTimeInterval(4))
        )
        XCTAssertTrue(gate(activity, fromKeptCopy: false))
        let line = try XCTUnwrap(make(stateAt: t0, activity: activity))
        XCTAssertEqual(line.kind, .tool("Bash", "make"))
        XCTAssertEqual(line.since, t0.addingTimeInterval(4))
    }

    func testBetweenToolsShowsLast() throws {
        let activity = SessionChat.Activity(turnActive: true, turnAt: t0, latest: working.latest)
        let line = try XCTUnwrap(make(stateAt: t0, activity: activity))
        XCTAssertEqual(line.kind, .last("Read", "main.go"))
        XCTAssertEqual(line.since, t0)
        XCTAssertEqual(line.text, "Last · Read · main.go")
    }

    func testWaitingOrApprovalHidesRow() {
        XCTAssertNil(make(.waitingOnAsk, stateAt: t0, activity: working))
        XCTAssertNil(make(.needsApproval, stateAt: t0, activity: working))
    }

    func testIdleHidesRow() {
        for kind: TerminalSessionState.Kind in [.stopped, .finished, .running, .failed, .readyToCheck, .notStarted] {
            XCTAssertNil(make(kind, stateAt: t0, activity: working), kind.rawValue)
        }
    }

    func testMacAwayShowsAsOf() throws {
        let dataAt = t0.addingTimeInterval(40)
        let line = try XCTUnwrap(make(stateAt: t0, activity: working, macOnline: false, dataAt: dataAt))
        XCTAssertTrue(line.stale)
        XCTAssertEqual(line.asOf, dataAt)
        XCTAssertEqual(line.time(now: dataAt.addingTimeInterval(120)), "as of \(LastSeen.phrase(dataAt, now: dataAt.addingTimeInterval(120)))")
        // No data time known (an unlinked Mac): the newest time the line carries.
        XCTAssertEqual(make(stateAt: t0, activity: working, macOnline: false)?.asOf, t0.addingTimeInterval(30))
    }

    func testKeptCopyLiveShowsAsOf() throws {
        let keptAt = t0.addingTimeInterval(50)
        let line = try XCTUnwrap(make(stateAt: t0, activity: working, fromKeptCopy: true, dataAt: keptAt))
        XCTAssertTrue(line.stale)
        XCTAssertEqual(line.asOf, keptAt)
        XCTAssertEqual(line.kind, .tool("Bash", "go test"))
    }

    /// An away Mac with nothing dated (an unlinked Mac, no `state_at`, no live line): stale all the same, with no
    /// timer and no "as of".
    func testMacAwayWithNoTimesIsStaleWithoutAsOf() throws {
        let line = try XCTUnwrap(make(stateAt: nil, activity: nil, macOnline: false))
        XCTAssertTrue(line.stale)
        XCTAssertNil(line.asOf)
        XCTAssertNil(line.time(now: t0))
    }

    /// A stale line never counts, even with a `since`.
    func testStaleLineHasNoTimer() throws {
        let line = WorkchatLiveLineModel(kind: .thinking, since: t0, stale: true, asOf: nil)
        XCTAssertNil(line.time(now: t0.addingTimeInterval(60)))
    }

    // MARK: - The view's gate

    private func session(_ overrides: [String: Any]) throws -> TerminalSessionState {
        try mirror(TerminalSessionState.self, DemoSeed.JSON.session(31, workbench: 7, overrides))
    }

    private func shows(_ session: TerminalSessionState) -> Bool {
        WorkchatLiveLineModel.shows(
            live: session.live, stateKind: session.stateKind, stateGlyph: session.stateGlyph, activity: nil, fromKeptCopy: false
        )
    }

    /// Spec §v1 limits: a Codex session gets the line but no composer (an older Mac's record, no `phone` key).
    func testCodexWithoutComposerWorkingShowsRow() throws {
        let codex = try session(["agent": "codex_cli", "state_kind": "working"])
        XCTAssertFalse(codex.takesFromPhone.input, "no composer for this session")
        XCTAssertTrue(shows(codex))
    }

    func testNotLiveHidesRow() throws {
        XCTAssertFalse(shows(try session(["live": false, "state_kind": "working"])))
    }

    func testWaitingHidesRowInTheView() throws {
        XCTAssertFalse(shows(try session(["state_kind": "waiting_on_ask"])))
        XCTAssertFalse(shows(try session(["state_kind": "needs_approval"])))
        XCTAssertTrue(shows(try session(["state_kind": "working"])))
    }
}
