import WatchtowerInterface
import WatchtowerKit
import XCTest
@testable import WatchtowerMobile

/// Each kind of row on the Watchman Progress screen, and its line under the goal.
@MainActor
final class WatchmanProgressRowsTests: XCTestCase {
    private let now = Date(timeIntervalSince1970: 1_796_000_000)

    private func ago(_ minutes: Double) -> Date { now.addingTimeInterval(-minutes * 60) }

    private func rows(_ progress: WatchmanProgress, criteria: [WatchmanSession.Criterion] = [], armed: Bool = true) -> WatchmanProgressRows {
        WatchmanProgressRows(
            WatchmanSession(
                sessionID: 12, targetID: 120, armed: armed, since: armed ? ago(600) : nil,
                goal: .init(targetID: 120, text: "Export recordings", revision: 1, criteria: criteria),
                merging: .stored(.umbrella), progress: progress),
            progress: progress, now: now, asOf: nil, calendar: utc)
    }

    private var utc: Calendar {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = .gmt
        return calendar
    }

    private func row(_ item: WatchmanProgress.Item) -> WatchmanProgressRow? {
        rows(.init(met: 0, total: 3, merged: 0, tasks: 1, items: [item])).tasks.first
    }

    private func line(_ state: String, _ reason: String, _ minutes: Double) -> WatchmanProgress.Line {
        .init(messageID: 1, sessionID: 13, state: state, reason: reason, queuedAt: ago(minutes))
    }

    private func texts(_ row: WatchmanProgressRow?) -> [String?] { [row?.title, row?.meta, row?.note] }

    func testTheLineUnderTheGoalCountsTasks() {
        XCTAssertEqual(rows(.init(met: 1, total: 3, merged: 7, tasks: 10)).top, .plain("Working · 7 of 10 tasks"))
        XCTAssertEqual(rows(.init(met: 1, total: 3, merged: 7, tasks: 10), armed: false).top, .plain("7 of 10 tasks"))
        XCTAssertEqual(rows(.init(met: 0, total: 3, merged: 0, tasks: 0)).top, .plain("No tasks under the goal yet"))
        // Without a goal the tower's zero says nothing.
        let none = WatchmanProgress(met: 0, total: 0, merged: 0, tasks: 0)
        XCTAssertNil(WatchmanProgressRows(
            WatchmanSession(sessionID: 12, targetID: 0, armed: true, since: nil, goal: nil, merging: .stored(.umbrella), progress: none),
            progress: none, now: now, asOf: nil, calendar: utc).top)
    }

    /// The tower's flag alone does not hide an unmerged task.
    func testARewriteHoldsTheGoal() {
        let rewrite = [WatchmanProgress.Criterion(id: 3, uncheckable: true)]
        XCTAssertEqual(
            rows(.init(met: 2, total: 3, merged: 10, tasks: 10, criteria: rewrite, heldByRewrite: true)).top,
            .held("All tasks merged · 1 criterion needs a rewrite"))
        XCTAssertEqual(
            rows(.init(met: 2, total: 3, merged: 9, tasks: 10, criteria: rewrite, heldByRewrite: true)).top,
            .plain("Working · 9 of 10 tasks"))
    }

    /// Facts only: it opens nothing and has no second line.
    func testAGroupElsewhere() {
        let row = rows(.init(met: 0, total: 3, merged: 0, tasks: 0, elsewhere: [
            .init(targetID: 88, title: "Export pipeline", openLeaves: 22, clean: true)
        ])).elsewhere.first
        XCTAssertEqual(texts(row), ["#88 Export pipeline · 22 tasks", nil, nil])
        XCTAssertEqual(row?.symbol, WatchmanShield.symbol)
        XCTAssertNil(row?.route)
    }

    /// The mark of a blocked task has the tone of its dot in the panel's legend.
    func testABlockedTasksMarkHasTheLegendsTone() {
        let item = WatchmanProgress.Item(targetID: 1, title: "Guide", stage: .code, blocked: true, sessionID: 12)
        let bar = WatchmanTasksBarModel(WatchmanProgress(met: 0, total: 1, merged: 0, tasks: 1, items: [item]))
        XCTAssertEqual(WatchmanMark.symbol(item).1, bar.parts.first?.tone)
    }

    func testTheTaskRows() {
        let line = WatchmanProgress.Line(messageID: 1, sessionID: 13, state: "queued", reason: "agent_busy", queuedAt: ago(11))
        let tasks = rows(.init(met: 0, total: 3, merged: 1, tasks: 7, items: [
            .init(targetID: 201, title: "Settings", stage: .merged),
            .init(targetID: 202, title: "Start from the menu", stage: .code, now: "Running tests", sessionID: 12, nowSince: ago(14)),
            .init(targetID: 203, title: "Table of sent items", stage: .review, now: "Reading", sessionID: 13,
                  rounds: [.init(start: ago(20))], line: line, nowSince: ago(2)),
            .init(targetID: 204, title: "Docs", stage: .plan),
            .init(targetID: 205, title: "Retry", stage: .code, sessionID: 14, stalled: true),
            .init(targetID: 206, title: "Upload", stage: .code, now: "Running tests", sessionID: 15, nowSince: ago(130), longCall: true),
            .init(targetID: 207, title: "Guide", stage: .plan, blocked: true)
        ])).tasks
        XCTAssertEqual(tasks.map(texts), [
            ["1 · Settings", "merged", nil],
            ["2 · Start from the menu", "coding · #12", "Running tests · 14 min"],
            ["3 · Table of sent items", "in review · #13", "Watchman’s line waits 11 min: the agent is busy"],
            ["4 · Docs", "planned", nil],
            // An older tower sends no start of a stall: the row stays without its second line.
            ["5 · Retry", "coding · #14", nil],
            ["6 · Upload", "coding · #15", "Running tests · 2 h 10 min · Watchman asked you whether to restart"],
            ["7 · Guide", "blocked", nil]
        ])
        XCTAssertEqual(tasks.map(\.route), (201...207).map { .item($0) })
        XCTAssertEqual(tasks[1].tone, .purple)
        XCTAssertEqual(tasks[2].tone, .blue)
        XCTAssertNotEqual(tasks[1].symbol, tasks[2].symbol)
    }

    func testTheCriterionRows() {
        let progress = WatchmanProgress(met: 1, total: 5, merged: 1, tasks: 2, items: [
            .init(targetID: 201, title: "Settings", stage: .merged),
            .init(targetID: 202, title: "Table of sent items", stage: .review, sessionID: 13)
        ], criteria: [
            .init(id: 1, tasks: 1, merged: 1, judgedAfterMerge: true),
            .init(id: 2, tasks: 2, merged: 1, waitsFor: [202]),
            .init(id: 3, uncheckable: true),
            .init(id: 4, tasks: 1, merged: 1)
        ])
        let rows = rows(progress, criteria: [
            .init(id: 1, text: "Settings block", verdict: .met), .init(id: 2, text: "Setup guide", verdict: .open),
            .init(id: 3, text: "Feels fast", verdict: .open), .init(id: 4, text: "One file", verdict: .open),
            .init(id: 5, text: "Works offline", verdict: .notMet, why: "It needs the network.")
        ])
        XCTAssertEqual(rows.doneWhen, "Done when · 1 of 5")
        XCTAssertEqual(rows.criteria.map(texts), [
            ["Settings block", "met", nil],
            ["Setup guide", "1 of 2 tasks", "Waits for 2 · Table of sent items"],
            ["Feels fast", "rewrite", "No test, review or task can show this. Watchman proposes a wording."],
            ["One file", "all tasks merged", "Being checked now"],
            // An older tower has no links for it.
            ["Works offline", "not met", "It needs the network."]
        ])
        XCTAssertEqual(rows.criteria.map(\.tone), [.green, .gray, .orange, .gray, .red])
        XCTAssertEqual(rows.criteria.map(\.route), (1...5).map { .criterion($0) })
    }

    /// A line of a merged task is history, and so is its run: nothing about them is true any more.
    func testAMergedTaskHasNoSecondLine() {
        for state in ["queued", "failed"] {
            let line = WatchmanProgress.Line(messageID: 1, sessionID: 13, state: state, reason: "agent_busy", queuedAt: ago(11))
            let row = rows(.init(met: 0, total: 3, merged: 1, tasks: 1, items: [
                .init(targetID: 201, title: "Settings", stage: .merged, now: "Running tests", sessionID: 13, line: line, nowSince: ago(14))
            ])).tasks.first
            XCTAssertEqual(texts(row), ["1 · Settings", "merged · #13", nil], state)
        }
    }

    /// A blocked task runs nothing worth a line, but Watchman's own line to it can be stuck.
    func testABlockedTaskSaysItsStuckLineOnly() {
        func note(_ line: WatchmanProgress.Line?) -> String? {
            row(.init(targetID: 201, title: "Guide", stage: .code, blocked: true, now: "Running tests", sessionID: 13,
                      line: line, nowSince: ago(14)))?.note
        }
        XCTAssertEqual(note(line("queued", "agent_busy", 11)), "Watchman’s line waits 11 min: the agent is busy")
        XCTAssertEqual(note(line("failed", "not_running", 1)), "Watchman’s line was not delivered: the session is not running")
        XCTAssertNil(note(line("queued", "agent_busy", 2)), "not stuck yet: the run is not said")
        XCTAssertNil(note(nil))
    }

    /// A line queued 6 min, a call open for 14 min and a stall of 21 min at `at`.
    private func timed(at: Date) -> (record: WatchmanSession, progress: WatchmanProgress) {
        func before(_ minutes: Double) -> Date { at.addingTimeInterval(-minutes * 60) }
        let line = WatchmanProgress.Line(messageID: 1, sessionID: 13, state: "queued", reason: "agent_busy", queuedAt: before(6))
        let progress = WatchmanProgress(met: 0, total: 1, merged: 0, tasks: 3, items: [
            .init(targetID: 201, title: "Menu", stage: .code, sessionID: 13, line: line),
            .init(targetID: 202, title: "Table", stage: .code, now: "Running tests", sessionID: 14, nowSince: before(14)),
            .init(targetID: 203, title: "Retry", stage: .code, sessionID: 15, stalled: true, stalledSince: before(21))
        ])
        return (WatchmanSession(sessionID: 12, targetID: 120, armed: true, since: before(600), goal: nil, merging: .notSet, progress: progress),
                progress)
    }

    private let timedNotes = [
        "Watchman’s line waits 6 min: the agent is busy", "Running tests · 14 min", "Stalled: no step for 21 min"
    ]

    /// With the Mac asleep nothing grows past what it reported ("Honest staleness"), and a line not stuck by then does
    /// not become stuck.
    func testNoTimeGrowsWhileTheMacIsAway() {
        let (record, progress) = timed(at: now)
        func notes(after minutes: Double, asOf: Date?) -> [String?] {
            WatchmanProgressRows(
                record, progress: progress, now: now.addingTimeInterval(minutes * 60), asOf: asOf, calendar: utc).tasks.map(\.note)
        }
        XCTAssertEqual(notes(after: 120, asOf: now), timedNotes)
        XCTAssertNil(notes(after: 120, asOf: ago(4))[0], "queued for 2 min when the data was read")
        XCTAssertEqual(notes(after: 10, asOf: nil), [
            "Watchman’s line waits 16 min: the agent is busy", "Running tests · 24 min", "Stalled: no step for 31 min"
        ], "with the Mac online the time is live")
    }

    /// The hub stamps its heartbeat every 15 min and publishes a record on its own: a record newer than the heartbeat
    /// is counted up to its own time, not to a moment before its line was queued.
    func testARecordNewerThanTheHeartbeatKeepsItsTimes() {
        let (record, progress) = timed(at: now)
        func notes(after minutes: Double, asOf: Date?, publishedAt: Date?) -> [String?] {
            WatchmanProgressRows(
                record, progress: progress, now: now.addingTimeInterval(minutes * 60), asOf: asOf, publishedAt: publishedAt,
                calendar: utc).tasks.map(\.note)
        }
        XCTAssertEqual(notes(after: 120, asOf: ago(30), publishedAt: now), timedNotes, "the heartbeat is older than all three")
        XCTAssertEqual(notes(after: 120, asOf: now, publishedAt: ago(5)), timedNotes, "an older record: the data's time")
        XCTAssertEqual(
            notes(after: 0, asOf: ago(30), publishedAt: now.addingTimeInterval(600)), timedNotes, "never past the live clock")
        XCTAssertEqual(notes(after: 10, asOf: nil, publishedAt: now), [
            "Watchman’s line waits 16 min: the agent is busy", "Running tests · 24 min", "Stalled: no step for 31 min"
        ], "with the Mac online the time is live")
    }

    /// Both screens take the record's time from the replica: a line queued a minute after the last heartbeat, in a
    /// record published at its eighth minute.
    func testTheScreensReadWhenTheRecordWasPublished() async throws {
        let (root, publish) = try await WorkbenchHostedDemo.publishing(self)
        let stamped = try XCTUnwrap(root.env.workbenchReplica.snapshot.heartbeat).dataUpdatedAt
        let queued = DemoSeed.JSON.stamp(stamped.addingTimeInterval(60))
        let line: [String: Any] = ["message_id": 1, "session_id": 24, "state": "queued", "reason": "agent_busy", "queued_at": queued]
        let item: [String: Any] = ["target_id": 442, "title": "Atomic apply", "stage": "code", "session_id": 24, "line": line]
        try await publish([DemoSeed.record(
            kind: .watchmanSession, id: 24,
            json: [
                "session_id": 24, "target_id": 440, "armed": true, "since": queued,
                "progress": ["met": 0, "total": 0, "merged": 0, "tasks": 1, "items": [item], "timeline": []]
            ],
            modifiedAt: stamped.addingTimeInterval(8 * 60))])
        let model = root.env.watchmanSessions.model(sessionID: 24)
        func shown() -> WatchmanSession? { root.env.workbenchReplica.snapshot.watchmanSessions.first { $0.sessionID == 24 } }
        try await poll({ model.record?.progress?.items.first?.line != nil && shown() == model.record }, "the record arrived")

        let record = try XCTUnwrap(model.record)
        let progress = try XCTUnwrap(record.progress)
        let later = stamped.addingTimeInterval(3 * 3600)
        let asOf = try XCTUnwrap(root.env.macReachability(now: later).asOf, "the Mac is asleep")
        XCTAssertEqual(
            WatchmanProgressView.rows(record, progress: progress, env: root.env, now: later).tasks.map(\.note),
            ["Watchman’s line waits 7 min: the agent is busy"])
        let menu = try XCTUnwrap(WorkbenchMenuModel(
            workbenchID: DemoSeed.acmeID, snapshot: root.env.workbenchReplica.snapshot, now: later, asOf: asOf))
        XCTAssertEqual(menu.watchman.first { $0.id == 24 }?.time, "7 m")
    }

    /// The screen takes the clock from the Mac's heartbeat, as the workbench's list does.
    func testTheScreenAsksWhetherTheMacIsAway() async throws {
        let root = try await WorkbenchHostedDemo.root(self)
        let heartbeat = try XCTUnwrap(root.env.workbenchReplica.snapshot.heartbeat)
        func notes(dataAt: Date, now: Date) -> [String?] {
            let (record, progress) = timed(at: dataAt)
            return WatchmanProgressView.rows(record, progress: progress, env: root.env, now: now).tasks.map(\.note)
        }
        XCTAssertEqual(notes(dataAt: heartbeat.updatedAt, now: heartbeat.updatedAt), timedNotes, "online: the live clock")
        XCTAssertEqual(
            notes(dataAt: heartbeat.dataUpdatedAt, now: heartbeat.updatedAt.addingTimeInterval(3 * 3600)), timedNotes, "asleep: the data's time")
    }

    /// The row says what `WatchmanGoalProgress` says, whatever the task's facts are. The Mac has the same cases
    /// (`WatchmanPanelPlanTests.testARowSaysTheSharedWords`).
    func testARowSaysTheSharedWords() {
        struct Case {
            var doing = "", since: Double?, long = false, stalled = false, stood: Double?, restarted: Double?
            var line: WatchmanProgress.Line?
            let says: String?
        }
        let cases = [
            Case(doing: "Running tests\n -v", since: 120, says: "Running tests · 2 h"),
            Case(doing: "Running tests", since: 130, long: true, says: "Running tests · 2 h 10 min · Watchman asked you whether to restart"),
            Case(doing: "Running tests", since: 50, stalled: true, stood: 21, says: "Stalled: no step for 21 min"),
            // `now` is 00:53:20 UTC.
            Case(stalled: true, stood: 45, restarted: 20, says: "Stalled: no step for 45 min · restarted at 00:33"),
            Case(doing: "Running tests", since: 50, stalled: true, says: nil),
            Case(stalled: true, stood: 21, line: line("queued", "prompt_has_text", 60),
                 says: "Watchman’s line waits 1 h: the session’s input holds unsent text"),
            Case(line: line("failed", "delivery_unknown", 1), says: "Watchman’s line: delivery not confirmed")
        ]
        for one in cases {
            let item = WatchmanProgress.Item(
                targetID: 201, title: "Guide", stage: .code, now: one.doing, sessionID: 13, line: one.line, nowSince: one.since.map(ago),
                stalled: one.stalled, longCall: one.long, stalledSince: one.stood.map(ago), restartedAt: one.restarted.map(ago))
            XCTAssertEqual(row(item)?.note, one.says)
        }
        let stages: [(WatchmanProgress.Stage, WatchmanGoalProgress.Stage)] = [
            (.merged, .merged), (.review, .review), (.code, .coding), (.plan, .planned)
        ]
        for (stage, shared) in stages {
            XCTAssertEqual(row(.init(targetID: 201, title: "Guide", stage: stage))?.meta, shared.word)
        }
    }

    /// The tower cuts a long plan: the numbers stay those of the whole plan, the Mac's, and a cut blocker is named by
    /// its number alone.
    func testTheNumbersAreOfTheWholePlan() {
        let items: [WatchmanProgress.Item] = [
            .init(targetID: 205, title: "Retry", stage: .code, number: 5), .init(targetID: 263, title: "Docs", stage: .plan, number: 63)
        ]
        let rows = rows(.init(met: 0, total: 3, merged: 0, tasks: 65, items: items, criteria: [
            .init(id: 1, tasks: 1, waitsFor: [263], waitsForNumbers: [63]),
            .init(id: 2, tasks: 1, waitsFor: [264], waitsForNumbers: [64]),
            .init(id: 3, tasks: 2, waitsFor: [205, 264], waitsForNumbers: [5, 64])
        ]), criteria: (1...3).map { .init(id: $0, text: "c", verdict: .open) })
        XCTAssertEqual(rows.tasks.map(\.title), ["5 · Retry", "63 · Docs"])
        XCTAssertEqual(rows.criteria.map(\.note), ["Waits for 63 · Docs", "Waits for 64", "Waits for 5, 64"])
    }

    /// Merged wins over a stale blocked flag, in the words as in the mark.
    func testAMergedTaskThatIsAlsoBlockedReadsMerged() {
        let row = rows(.init(met: 0, total: 3, merged: 1, tasks: 1, items: [
            .init(targetID: 201, title: "Guide", stage: .merged, blocked: true)
        ])).tasks.first
        XCTAssertEqual(texts(row), ["1 · Guide", "merged", nil])
        XCTAssertEqual(row?.tone, .green)
    }

    /// What VoiceOver reads for a row.
    func testARowIsSpokenWhole() {
        let row = rows(.init(met: 0, total: 1, merged: 0, tasks: 1, items: [
            .init(targetID: 201, title: "Menu", stage: .code, now: "Running tests", sessionID: 12, nowSince: ago(14))
        ])).tasks.first
        XCTAssertEqual(row?.spoken, "1 · Menu, coding · #12, Running tests · 14 min")
    }
}
