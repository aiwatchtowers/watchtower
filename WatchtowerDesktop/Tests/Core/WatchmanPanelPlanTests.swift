import WatchtowerInterface
import XCTest
@testable import WatchtowerCore

/// The side panel's plan and progress (spec 2026-12-25-watchman-fewer-handoffs, part 2, #1395): how the tasks are
/// grouped, how wide each stage's part of the bar is, and the words.
final class WatchmanPanelPlanTests: XCTestCase {
    private func task(
        _ id: Int64,
        _ stage: String,
        blocked: Bool = false,
        snoozed: Bool = false
    ) throws -> WatchmanProgress.Item {
        let until = snoozed ? #""snoozed_until":"2026-12-27T09:00:00Z","# : ""
        return try JSONDecoder().decode(WatchmanProgress.Item.self, from: Data("""
            {"target_id":\(id),"title":"Task \(id)","stage":"\(stage)","blocked":\(blocked),\(until)"session_id":0}
            """.utf8))
    }

    func testGroupsAndOrder() throws {
        let plan = WatchmanPanelPlan(tasks: [
            try task(101, "review"),
            try task(102, "code"),
            try task(103, "merged", blocked: true),
            try task(104, "plan"),
            try task(105, "code", blocked: true),
            try task(106, "plan", snoozed: true),
            try task(107, "code"),
            try task(108, "review", blocked: true),
            try task(109, "merged"),
            try task(110, "a stage of a newer tower")
        ])
        XCTAssertEqual(plan.inWork.map(\.number), [5, 8, 2, 7, 1], "needs you, coding, in review, each in plan order")
        XCTAssertEqual(plan.inWork.map(\.stage), [.needsYou, .needsYou, .coding, .coding, .review])
        XCTAssertEqual(plan.next.map(\.number), [4, 6, 10], "a snoozed task and an unknown stage are planned")
        XCTAssertEqual(plan.merged.map(\.number), [3, 9], "merged wins over blocked")
        XCTAssertEqual(plan.merged.map(\.id), [103, 109], "a row opens its own target")
        XCTAssertEqual(plan.counts, [.merged: 2, .review: 1, .coding: 2, .needsYou: 2, .waiting: 0, .planned: 3])
        XCTAssertEqual(plan.total, 10)
        XCTAssertTrue((plan.inWork + plan.next + plan.merged).allSatisfy { $0.note == nil })
    }

    /// Waiting comes right after needs you, and every stage in work is listed.
    func testStagesInWork() {
        XCTAssertEqual(WatchmanPanelPlan.stagesInWork, [.needsYou, .waiting, .coding, .review])
        XCTAssertEqual(WatchmanPanelStage.allCases, [.merged, .review, .coding, .needsYou, .waiting, .planned])
    }

    func testNoTasks() {
        let plan = WatchmanPanelPlan(tasks: [])
        XCTAssertEqual(plan.total, 0)
        XCTAssertTrue(plan.inWork.isEmpty && plan.next.isEmpty && plan.merged.isEmpty)
    }

    func testWidths() {
        let one = WatchmanBarLayout.widths(counts: [299, 0, 1, 0, 0, 0], total: 200, minimum: 3)
        XCTAssertEqual(one[2], 3, "1 of 300 tasks is still seen")
        XCTAssertEqual(one[1], 0, "an empty stage has no part")
        XCTAssertEqual(one.reduce(0, +), 200, accuracy: 0.001)

        let even = WatchmanBarLayout.widths(counts: [1, 3], total: 200, minimum: 3)
        XCTAssertEqual(even[0], 50, accuracy: 0.001)
        XCTAssertEqual(even[1], 150, accuracy: 0.001)

        // Raising the small ones takes from the rest, which pushes the next one under the minimum too.
        let many = WatchmanBarLayout.widths(counts: [1000, 1, 1, 1, 1, 16], total: 200, minimum: 3)
        XCTAssertEqual(many.reduce(0, +), 200, accuracy: 0.001)
        XCTAssertTrue(many.allSatisfy { $0 >= 3 }, "\(many)")

        let narrow = WatchmanBarLayout.widths(counts: [5, 1, 1, 1], total: 8, minimum: 3)
        XCTAssertEqual(narrow, [2, 2, 2, 2], "no room for the minimum: equal parts, never wider than the bar")
        XCTAssertEqual(WatchmanBarLayout.widths(counts: [0, 0], total: 200, minimum: 3), [0, 0])
        XCTAssertEqual(WatchmanBarLayout.widths(counts: [2, 1], total: 0, minimum: 3), [0, 0])
    }

    func testCopy() throws {
        XCTAssertEqual(WatchmanSessionCopy.criteriaCount(met: 1, total: 4), "1 of 4 criteria")
        XCTAssertEqual(WatchmanSessionCopy.tasksCount(merged: 22, total: 46), "22 of 46 tasks")
        XCTAssertEqual(WatchmanSessionCopy.percent(22, of: 46), "48%")
        XCTAssertEqual(WatchmanSessionCopy.percent(299, of: 300), "99%", "100% only when every task is merged")
        XCTAssertEqual(WatchmanSessionCopy.percent(1, of: 300), "1%", "0% only when none is")
        XCTAssertEqual(WatchmanSessionCopy.percent(0, of: 3), "0%")
        XCTAssertEqual(WatchmanSessionCopy.percent(3, of: 3), "100%")
        XCTAssertEqual(WatchmanSessionCopy.percent(0, of: 0), "0%")
        XCTAssertEqual(WatchmanSessionCopy.inWork(6), "In work · 6")
        XCTAssertEqual(WatchmanSessionCopy.inWork(nil), "In work", "not read yet: no number")
        XCTAssertEqual(WatchmanSessionCopy.next(18), "Next · 18")
        XCTAssertEqual(WatchmanSessionCopy.more(15), "15 more ›")
        XCTAssertEqual(WatchmanSessionCopy.showLess, "Show less")
        XCTAssertEqual(WatchmanSessionCopy.mergedCount(22), "22 merged")
        XCTAssertEqual(WatchmanSessionCopy.show, "Show ›")
        XCTAssertEqual(WatchmanSessionCopy.hide, "Hide ›")
        XCTAssertEqual(WatchmanSessionCopy.nothingInWork, "Nothing in work")
        XCTAssertEqual(WatchmanPanelStage.allCases.map(WatchmanSessionCopy.stageLabel),
                       ["merged", "in review", "coding", "needs you", "waiting", "planned"])
    }

    /// VoiceOver reads each bar as one sentence with its counts; what is empty is left out.
    func testBarSentences() throws {
        let criteria: [WatchmanGoalPanel.Criterion] = [
            .init(id: 1, text: "a", verdict: .met), .init(id: 2, text: "b", verdict: .notMet),
            .init(id: 3, text: "c"), .init(id: 4, text: "d")
        ]
        XCTAssertEqual(WatchmanSessionCopy.criteriaSentence(criteria), "1 of 4 criteria met, 1 not met, 2 open")
        XCTAssertEqual(WatchmanSessionCopy.criteriaSentence([criteria[0]]), "1 of 1 criteria met")
        XCTAssertEqual(WatchmanSessionCopy.doneWhenSpoken(criteria), "Done when, 1 of 4 criteria met, 1 not met, 2 open")
        XCTAssertEqual(WatchmanSessionCopy.doneWhenSpoken([]), "Done when")
        let plan = WatchmanPanelPlan(tasks: [
            try task(1, "merged"), try task(2, "code"), try task(3, "code", blocked: true), try task(4, "plan")
        ])
        XCTAssertEqual(WatchmanSessionCopy.tasksSentence(plan), "1 of 4 tasks merged, 1 coding, 1 needs you, 1 planned")
    }

    /// The evidence is in the criterion's detail: as the row's trailing note it made the panel wider than itself.
    func testCriterionRowHasNoEvidence() {
        let evidence = WatchmanGoalPanel.Evidence(kind: "test", ref: "a", label: String(repeating: "long proof ", count: 30))
        let texts = [WatchmanGoalPanel.Verdict.met, .notMet, .open].map {
            WatchmanPanelPlan(tasks: []).line(of: .init(id: 1, text: "a", verdict: $0, evidence: [evidence])).meta
        }
        XCTAssertEqual(texts, ["met ›", "not met ›", "open ›"])
    }

    /// The detail's line: the round is a review's, so a blocked task shows no number after "blocked".
    func testBlockedTaskHasNoRoundNumber() throws {
        func line(blocked: Bool) throws -> String {
            WatchmanSessionCopy.taskMeta(try JSONDecoder().decode(WatchmanProgress.Item.self, from: Data("""
                {"target_id":1,"title":"a","stage":"review","blocked":\(blocked),"session_id":7,"rounds":[{},{}]}
                """.utf8)))
        }
        XCTAssertEqual(try line(blocked: true), "#7 · blocked")
        XCTAssertEqual(try line(blocked: false), "#7 · review 2")
    }

    /// Unfolded lists stay open through a drill-in, and fold when the panel shows another goal.
    func testFoldsAreKeyedByTheGoal() {
        var folds = WatchmanPanelFolds()
        XCTAssertFalse(folds.isOpen(.next, goal: 4))
        folds.toggle(.next, goal: 4)
        XCTAssertTrue(folds.isOpen(.next, goal: 4))
        XCTAssertFalse(folds.isOpen(.merged, goal: 4))
        XCTAssertFalse(folds.isOpen(.next, goal: 5), "another goal starts folded")
        folds.toggle(.merged, goal: 5)
        XCTAssertFalse(folds.isOpen(.next, goal: 4), "a press on another goal forgets the first one's lists")
        folds.toggle(.merged, goal: 5)
        XCTAssertFalse(folds.isOpen(.merged, goal: 5))
    }

    /// The counters line starts with the tasks; the criteria have a line of their own.
    func testCountersCountTasks() throws {
        func progress(corrections: Int) throws -> WatchmanProgress {
            try JSONDecoder().decode(WatchmanProgress.self, from: Data("""
                {"target_id":7,"met":1,"total":3,"merged":7,"tasks":10,"running":2,"rounds_today":3,"decisions":4,
                "corrections":\(corrections),"items":[],"timeline":[]}
                """.utf8))
        }
        let plain = try progress(corrections: 0)
        XCTAssertEqual(WatchmanSessionCopy.counters(plain), "7/10 tasks merged · 2 running · 3 rounds today · 4 decisions")
        XCTAssertEqual(WatchmanSessionCopy.doneWhenLine(met: plain.met, total: plain.total), "Done when: 1 of 3")
        XCTAssertTrue(WatchmanSessionCopy.counters(try progress(corrections: 1)).hasSuffix(" · 4 decisions · 1 correction"))
    }

    /// No "0/0": the panel's and the phone's words.
    func testCountersWithoutTasks() throws {
        let progress = try JSONDecoder().decode(WatchmanProgress.self, from: Data("""
            {"target_id":7,"met":0,"total":3,"merged":0,"tasks":0,"running":1,"rounds_today":0,"decisions":2,
            "corrections":0,"items":[],"timeline":[]}
            """.utf8))
        XCTAssertEqual(WatchmanSessionCopy.counters(progress), "No tasks under the goal yet · 1 running · 0 rounds today · 2 decisions")
    }

    /// The phone's number (`WatchmanGoalProgress.percent`).
    func testThePercentIsThePhonesNumber() {
        for (merged, tasks) in [(1, 6), (2, 3), (0, 3), (3, 3), (0, 0)] {
            XCTAssertEqual(WatchmanSessionCopy.percent(merged, of: tasks), WatchmanGoalProgress.percent(merged, of: tasks))
        }
    }
}

/// The rows of the mockup `watchman-manager` (spec 2026-12-29-watchman-manager, part 5): the tasks are the progress,
/// "Done when" says what each line waits for, a task says what its agent does.
extension WatchmanPanelPlanTests {
    private static let now = Date(timeIntervalSince1970: 1_796_900_000)

    private static func ago(_ minutes: Double) -> String {
        ISO8601DateFormatter().string(from: now.addingTimeInterval(-minutes * 60))
    }

    private func item(_ id: Int64, _ stage: String, title: String = "Task", _ more: String = "") throws
        -> WatchmanProgress.Item {
        try JSONDecoder().decode(WatchmanProgress.Item.self, from: Data("""
            {"target_id":\(id),"title":"\(title)","stage":"\(stage)","session_id":12\(more.isEmpty ? "" : ",")\(more)}
            """.utf8))
    }

    private func plan(
        _ items: [WatchmanProgress.Item],
        criteria: [WatchmanProgress.Criterion] = [],
        heldByRewrite: Bool = false
    ) -> WatchmanPanelPlan {
        WatchmanPanelPlan(tasks: items, now: Self.now, criteria: criteria, heldByRewrite: heldByRewrite)
    }

    private func stages(merged: Int, open: Int) throws -> [WatchmanProgress.Item] {
        try (0..<merged + open).map { try item(Int64(100 + $0), $0 < merged ? "merged" : "code") }
    }

    // MARK: The top line

    func testTopCountsTheTasks() throws {
        XCTAssertEqual(plan(try stages(merged: 7, open: 3)).top([], isReached: false),
                       .init(title: "7 of 10 tasks", state: "Working"))
        XCTAssertEqual(plan(try stages(merged: 10, open: 0)).top([], isReached: true),
                       .init(title: "10 of 10 tasks", state: "Goal reached"))
        XCTAssertEqual(plan([]).top([], isReached: false),
                       .init(title: "No tasks under the goal yet", state: "Working"))
    }

    /// Go's `held_by_rewrite` can outlive the last merge (a merged task went back to review): the line stands only
    /// when the panel's own count agrees.
    func testTopWhenOnlyARewriteHoldsTheGoal() throws {
        let criteria: [WatchmanGoalPanel.Criterion] = [
            .init(id: 1, text: "a", verdict: .met), .init(id: 2, text: "b"), .init(id: 3, text: "c")
        ]
        func top(open: Int, held: Bool, uncheckable: [Int64], reached: Bool = false) throws -> WatchmanPanelPlan.Top {
            plan(try stages(merged: 4, open: open), criteria: uncheckable.map { .init(id: $0, uncheckable: true) },
                 heldByRewrite: held).top(criteria, isReached: reached)
        }
        XCTAssertEqual(try top(open: 0, held: true, uncheckable: [2]),
                       .init(title: "All tasks merged · 1 criterion needs a rewrite", state: nil))
        XCTAssertEqual(try top(open: 0, held: true, uncheckable: [2, 3]).title,
                       "All tasks merged · 2 criteria need a rewrite")
        XCTAssertEqual(try top(open: 1, held: true, uncheckable: [2]), .init(title: "4 of 5 tasks", state: "Working"),
                       "a task went back to review: the ordinary line")
        XCTAssertEqual(try top(open: 0, held: false, uncheckable: [2]).title, "4 of 4 tasks")
        XCTAssertEqual(try top(open: 0, held: true, uncheckable: []).title, "4 of 4 tasks", "no criterion to rewrite")
        XCTAssertEqual(try top(open: 0, held: true, uncheckable: [1]).title, "4 of 4 tasks", "met since")
        XCTAssertEqual(try top(open: 0, held: true, uncheckable: [2], reached: true).title, "4 of 4 tasks")
        XCTAssertEqual(plan([], heldByRewrite: true).top(criteria, isReached: false).title,
                       "No tasks under the goal yet")
    }

    // MARK: Done when

    func testDoneWhenHeader() {
        let criteria: [WatchmanGoalPanel.Criterion] = [
            .init(id: 1, text: "a", verdict: .met), .init(id: 2, text: "b", verdict: .notMet), .init(id: 3, text: "c")
        ]
        XCTAssertEqual(WatchmanSessionCopy.doneWhen(criteria), "Done when · 1 of 3")
        XCTAssertEqual(WatchmanSessionCopy.doneWhen([]), "Done when")
    }

    func testCriterionSaysWhatItWaitsFor() throws {
        let items = try (1...9).map { try item(Int64(100 + $0), "code", title: "Title \($0)") }
        func line(_ verdict: WatchmanGoalPanel.Verdict, why: String = "") -> WatchmanPanelPlan.CriterionLine {
            plan(items).line(of: .init(id: 5, text: "a", verdict: verdict, why: why))
        }
        func open(_ progress: WatchmanProgress.Criterion, why: String = "") -> WatchmanPanelPlan.CriterionLine {
            plan(items, criteria: [progress]).line(of: .init(id: 5, text: "a", why: why))
        }
        XCTAssertEqual(line(.met, why: "it is there"), .init(mark: .verdict(.met), meta: "met ›", note: nil))
        XCTAssertEqual(line(.notMet, why: "The guide has no step for a second Mac\nand more"),
                       .init(mark: .verdict(.notMet), meta: "not met ›", note: "The guide has no step for a second Mac"))
        XCTAssertEqual(line(.notMet), .init(mark: .verdict(.notMet), meta: "not met ›", note: nil))

        // One open task by its number and title, several by their numbers.
        XCTAssertEqual(open(.init(id: 5, tasks: 4, merged: 3, waitsFor: [107])),
                       .init(mark: .verdict(.open), meta: "3 of 4 tasks ›", note: "Waits for 7 · Title 7"))
        XCTAssertEqual(open(.init(id: 5, tasks: 2, waitsFor: [108, 109])),
                       .init(mark: .verdict(.open), meta: "0 of 2 tasks ›", note: "Waits for 8, 9"))
        XCTAssertEqual(open(.init(id: 5, tasks: 2, merged: 1, waitsFor: [999])).note, nil, "no such task in the plan")
        XCTAssertEqual(open(.init(id: 5, tasks: 2, waitsFor: [])).note, nil)

        // All merged: the judge did not look since, or looked and left it open.
        let merged = WatchmanProgress.Criterion(id: 5, tasks: 2, merged: 2)
        let judged = WatchmanProgress.Criterion(id: 5, tasks: 2, merged: 2, judgedAfterMerge: true)
        XCTAssertEqual(open(merged, why: "an old reason"),
                       .init(mark: .verdict(.open), meta: "all tasks merged ›", note: "Being checked now"))
        XCTAssertEqual(open(judged, why: "no test runs over the local network"),
                       .init(mark: .verdict(.open), meta: "all tasks merged ›",
                             note: "Not shown yet: no test runs over the local network"))
        XCTAssertEqual(open(judged).note, nil, "no reason stored")

        // No task named, or an older tower.
        XCTAssertEqual(line(.open, why: "nothing yet"), .init(mark: .verdict(.open), meta: "open ›", note: nil))
        XCTAssertEqual(open(.init(id: 5), why: "nothing yet"), .init(mark: .verdict(.open), meta: "open ›", note: nil))
    }

    func testCriterionNobodyCanCheck() throws {
        func line(_ verdict: WatchmanGoalPanel.Verdict) -> WatchmanPanelPlan.CriterionLine {
            plan([], criteria: [.init(id: 5, tasks: 2, merged: 2, uncheckable: true)])
                .line(of: .init(id: 5, text: "Feels fast on a slow network", verdict: verdict))
        }
        XCTAssertEqual(line(.open), .init(
            mark: .rewrite, meta: "rewrite ›",
            note: "No test, review or task can show this. Watchman proposes a wording."
        ))
        XCTAssertEqual(line(.met).mark, .verdict(.met), "met since: nothing to rewrite")
    }

    // MARK: A task's second line

    private func note(_ more: String, stage: String = "code") throws -> String? {
        let plan = plan([try item(1, stage, more)])
        return (plan.inWork + plan.next + plan.merged).first?.note
    }

    func testRunSaysHowLong() throws {
        func run(_ minutes: Double) throws -> String? {
            try note(#""now":"Running tests","now_since":"\#(Self.ago(minutes))""#)
        }
        XCTAssertEqual(try run(14), "Running tests · 14 min")
        XCTAssertEqual(try run(1), "Running tests · 1 min")
        XCTAssertEqual(try run(0.9), "Running tests", "under a minute: no duration")
        XCTAssertEqual(try run(-3), "Running tests", "the tower's clock is ahead")
        XCTAssertEqual(try run(120), "Running tests · 2 h")
        XCTAssertEqual(try run(130), "Running tests · 2 h 10 min")
        XCTAssertNil(try note(#""now":"last: Run tests""#), "no open call: no second line")
        XCTAssertNil(try note(#""now":"","now_since":"\#(Self.ago(14))""#))
        XCTAssertNil(try note(#""now":"Running tests","now_since":"\#(Self.ago(14))""#, stage: "merged"))
    }

    func testLongCallSaysTheOwnerWasAsked() throws {
        XCTAssertEqual(try note(#""now":"Running tests","now_since":"\#(Self.ago(130))","long_call":true"#),
                       "Running tests · 2 h 10 min · Watchman asked you whether to restart")
    }

    private func line(_ state: String, _ reason: String, minutes: Double = 11) -> String {
        #""line":{"message_id":3,"session_id":12,"state":"\#(state)","reason":"\#(reason)","queued_at":"\#(Self.ago(minutes))"}"#
    }

    func testLineThatWaits() throws {
        XCTAssertEqual(try note(line("queued", "agent_busy")), "Watchman’s line waits 11 min: the agent is busy")
        XCTAssertEqual(try note(line("delivering", "needs_approval", minutes: 5)),
                       "Watchman’s line waits 5 min: the agent asks for a permission")
        XCTAssertEqual(try note(line("queued", "")), "Watchman’s line waits 11 min")
        XCTAssertNil(try note(line("queued", "agent_busy", minutes: 4.9)), "said from 5 min on")
        XCTAssertNil(try note(#""line":{"message_id":3,"session_id":12,"state":"queued"}"#), "since when is not known")
        XCTAssertNil(try note(line("a state of a newer tower", "agent_busy")))
        let run = #""now":"Running tests","now_since":"\#(Self.ago(14))""#
        XCTAssertEqual(try note("\(run),\(line("queued", "agent_busy"))"),
                       "Watchman’s line waits 11 min: the agent is busy", "what is stuck comes before the run")
        XCTAssertEqual(try note("\(run),\(line("queued", "agent_busy", minutes: 1))"), "Running tests · 14 min")
    }

    func testLineThatFailed() throws {
        XCTAssertEqual(try note(line("failed", "not_found", minutes: 1)),
                       "Watchman’s line was not delivered: the session is closed")
        XCTAssertEqual(try note(line("failed", "not_running")),
                       "Watchman’s line was not delivered: the session is not running")
        XCTAssertEqual(try note(line("failed", "delivery_unknown")), "Watchman’s line: delivery not confirmed",
                       "it may have gone in: never 'not delivered'")
    }

    /// A blocked task keeps its own second line, and what the tower does not say draws none.
    func testBlockedKeepsItsNoteAndNothingKnownDrawsNone() throws {
        let block = #""blocked":true,"block":{"row":4,"needs_owner":true,"lines":["Which folder?"]}"#
        XCTAssertEqual(try note("\(block),\(line("queued", "agent_busy"))"), "Which folder?")
        XCTAssertNil(try note(#""blocked":true,\#(line("queued", "agent_busy"))"#), "only rows not blocked say more")
        XCTAssertNil(try note(#""blocked":false"#))
        XCTAssertNil(try note(#""stalled":true,"since_change_ns":720000000000"#), "an older tower: since when is not known")
    }

    // MARK: The tasks are elsewhere, your decisions

    func testTasksElsewhere() throws {
        let reply = try JSONDecoder().decode(WatchmanProgress.self, from: Data("""
            {"target_id":4,"met":0,"total":1,"merged":0,"tasks":0,"running":0,"rounds_today":0,"decisions":0,
            "corrections":0,"items":null,"timeline":null,"criteria":[{"id":5,"uncheckable":true}],"held_by_rewrite":true,
            "elsewhere":[{"target_id":88,"title":"Export pipeline","open_leaves":22,"clean":true},
            {"target_id":89,"title":"Docs","open_leaves":1,"clean":false}]}
            """.utf8))
        let plan = WatchmanPanelPlan(reply)
        XCTAssertEqual(plan.elsewhere.map(\.targetID), [88, 89])
        XCTAssertEqual(plan.elsewhere.map(WatchmanSessionCopy.elsewhere),
                       ["#88 Export pipeline · 22 tasks", "#89 Docs · 1 task"])
        XCTAssertEqual(WatchmanSessionCopy.tasksElsewhere, "The tasks are elsewhere")
        XCTAssertEqual(WatchmanSessionCopy.elsewhereNote, "The session works there. Watchman moves it under the goal.")
        XCTAssertEqual(plan.line(of: .init(id: 5, text: "a")).mark, .rewrite, "the reply's criteria are read")
        XCTAssertEqual(plan.top([.init(id: 5, text: "a")], isReached: false).title, "No tasks under the goal yet")
    }

    /// Yours are in the list by their time, newest first.
    func testYourDecisionsAmongWatchmans() throws {
        func mine(_ id: Int64, _ at: String, _ text: String) -> SessionDecision {
            SessionDecision(id: id, workbenchID: 1, sessionID: nil, targetID: 4, askID: nil, decidedBy: .owner,
                            decision: text, why: "", ifWrong: "", ownerQuote: "", createdAt: at, sessionTitle: nil,
                            targetTitle: nil)
        }
        func watchmans(_ id: Int64, _ at: String) throws -> WatchmanItem {
            WatchmanItem(id: id, kind: "ask", createdAt: try XCTUnwrap(TimeFormatting.parseISO(at)))
        }
        let decisions = WatchmanDecisions(
            items: [try watchmans(7, "2026-12-29T02:52:00Z"), try watchmans(6, "2026-12-29T02:29:00Z")],
            total: 4,
            new: 1,
            owner: [mine(7, "2026-12-29T12:31:00Z", "do all tasks, keep task 8\nmore"), mine(3, "2026-12-29T02:40:00Z", "b")]
        )
        XCTAssertEqual(decisions.rows.map(\.id), ["owner 7", "watchman 7", "owner 3", "watchman 6"])
        XCTAssertEqual(WatchmanSessionCopy.ownerDecision(decisions.owner[0]), "You: do all tasks, keep task 8")
    }

    func testProgressScreenCountsTheCriteria() {
        XCTAssertEqual(WatchmanSessionCopy.doneWhenLine(met: 1, total: 3), "Done when: 1 of 3")
        XCTAssertNil(WatchmanSessionCopy.doneWhenLine(met: 0, total: 0))
    }
}

/// What the fix round of the panel added: the times of a stall, the line of the goal's own session, and which texts
/// and which legend stand at the top.
extension WatchmanPanelPlanTests {
    private static var utc: Calendar {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = .gmt
        return calendar
    }

    private func stalled(_ more: String) throws -> WatchmanPanelPlan.Row? {
        let item = try item(7, "code", title: "Start the export from the menu", #""stalled":true\#(more)"#)
        return WatchmanPanelPlan(tasks: [item], now: Self.now, calendar: Self.utc).inWork.first
    }

    /// The mockup's "A real stall": the chip stays the task's stage, the second line says it stands.
    func testStalledSaysSinceWhenAndWhenItWasRestarted() throws {
        let since = #","stalled_since":"\#(Self.ago(12))""#
        let clock = WatchmanJournalCopy.time(Self.now.addingTimeInterval(-600), calendar: Self.utc)
        let row = try XCTUnwrap(stalled(since + #","restarted_at":"\#(Self.ago(10))""#))
        XCTAssertEqual(row.note, "Stalled: no step for 12 min · restarted at \(clock)")
        XCTAssertEqual(row.stage, .coding)
        XCTAssertEqual(try stalled(since)?.note, "Stalled: no step for 12 min", "never restarted, or the restart failed")
        XCTAssertNil(try stalled(#","restarted_at":"\#(Self.ago(10))""#)?.note, "an older tower: since when is not known")
        XCTAssertNil(try stalled("")?.note)
        XCTAssertNil(try stalled(#","stalled_since":"\#(Self.ago(-3))""#)?.note, "the tower's clock is ahead")
        XCTAssertNil(try note(#""stalled_since":"\#(Self.ago(12))""#), "only `stalled` says stalled")
        XCTAssertEqual(try stalled("\(since),\(line("failed", "not_running"))")?.note,
                       "Watchman’s line was not delivered: the session is not running", "what is stuck comes first")
    }

    /// The row says what `WatchmanGoalProgress` says, whatever the task's facts are. The phone has the same cases
    /// (`WatchmanProgressRowsTests.testARowSaysTheSharedWords`).
    func testARowSaysTheSharedWords() throws {
        func run(_ minutes: Double, _ more: String = "") -> String {
            #""now":"Running tests\n -v","now_since":"\#(Self.ago(minutes))"\#(more)"#
        }
        func stall(_ minutes: Double) -> String { #""stalled":true,"stalled_since":"\#(Self.ago(minutes))""# }
        // `now` is 10:53:20 UTC.
        let cases: [(facts: String, says: String?)] = [
            (run(120), "Running tests · 2 h"),
            (run(130, #","long_call":true"#), "Running tests · 2 h 10 min · Watchman asked you whether to restart"),
            ("\(run(50)),\(stall(21))", "Stalled: no step for 21 min"),
            (stall(45) + #","restarted_at":"\#(Self.ago(20))""#, "Stalled: no step for 45 min · restarted at 10:33"),
            (run(50, #","stalled":true"#), nil),
            ("\(stall(21)),\(line("queued", "prompt_has_text", minutes: 60))",
             "Watchman’s line waits 1 h: the session’s input holds unsent text"),
            (line("failed", "delivery_unknown", minutes: 1), "Watchman’s line: delivery not confirmed")
        ]
        for (facts, says) in cases {
            let row = WatchmanPanelPlan(tasks: [try item(7, "code", facts)], now: Self.now, calendar: Self.utc).inWork.first
            XCTAssertEqual(row?.note, says, facts)
        }
    }

    /// The task's detail: the stuck line or the stall its row says, not what runs (the detail shows that itself).
    func testStuckNoteOfATask() throws {
        func note(_ facts: String, stage: String = "code") throws -> String? {
            WatchmanPanelPlan.stuckNote(try item(7, stage, facts), now: Self.now, calendar: Self.utc)
        }
        let stall = #""stalled":true,"stalled_since":"\#(Self.ago(45))","restarted_at":"\#(Self.ago(20))""#
        XCTAssertEqual(try note(stall), "Stalled: no step for 45 min · restarted at 10:33")
        XCTAssertNil(try note(#""now":"Running tests","now_since":"\#(Self.ago(20))""#), "what runs is not stuck")
        XCTAssertNil(try note(stall, stage: "merged"), "nothing is left to do")
    }

    /// The session on the goal itself has no row: its line stands under the goal.
    func testLineOfTheGoalsOwnSession() throws {
        func root(_ line: String, tasks: String = "", reached: Bool = false) throws -> String? {
            let reply = try JSONDecoder().decode(WatchmanProgress.self, from: Data("""
                {"target_id":4,"met":0,"total":1,"merged":0,"tasks":0,"running":0,"rounds_today":0,"decisions":0,
                "corrections":0,"items":[\(tasks)],"timeline":null\(line.isEmpty ? "" : ",")\(line)}
                """.utf8))
            return WatchmanPanelPlan(reply, now: Self.now).rootNote(isReached: reached)
        }
        func rootLine(_ state: String, _ reason: String, minutes: Double = 11) -> String {
            line(state, reason, minutes: minutes).replacingOccurrences(of: #""line""#, with: #""root_line""#)
        }
        XCTAssertEqual(try root(rootLine("queued", "agent_busy")), "Watchman’s line waits 11 min: the agent is busy")
        XCTAssertEqual(try root(rootLine("failed", "not_found"), tasks: #"{"target_id":5,"title":"a","stage":"code"}"#),
                       "Watchman’s line was not delivered: the session is closed", "with tasks too")
        XCTAssertNil(try root(rootLine("queued", "agent_busy", minutes: 4)), "said from 5 min on")
        XCTAssertEqual(try root(rootLine("failed", "not_found"), reached: true),
                       "Watchman’s line was not delivered: the session is closed", "a failure is said after the reach too")
        XCTAssertNil(try root(rootLine("queued", "agent_busy"), reached: true), "nothing is left to wait for")
        XCTAssertNil(try root(""), "an older tower, or no such line")
    }

    /// Every text of the goal's part, before there is a plan too.
    func testTopWithoutAPlan() throws {
        func top(_ plan: WatchmanPanelPlan?, error: String? = nil, reached: Bool = false) -> WatchmanPanelPlan.Top {
            WatchmanPanelPlan.top(plan, error: error, criteria: [], isReached: reached)
        }
        XCTAssertEqual(top(nil), .init(title: "Reading the progress…", state: "Working"))
        XCTAssertEqual(top(nil, error: "Could not read it."), .init(title: "Could not read it.", state: "Working"))
        XCTAssertEqual(top(nil, reached: true).state, "Goal reached")
        XCTAssertEqual(top(plan([]), error: "Could not read it."), .init(title: "No tasks under the goal yet", state: "Working"),
                       "what was read stays when a later read fails")
        XCTAssertEqual(top(plan(try stages(merged: 1, open: 2))), .init(title: "1 of 3 tasks", state: "Working"))
    }

    /// The mockup draws the legend in the main panel only: a bar of up to three parts has none.
    func testLegendWhereTheMockupDrawsIt() throws {
        func legend(_ stages: [String: Int], held: Bool = false, reached: Bool = false) throws -> [WatchmanPanelStage] {
            let items = try stages.flatMap { stage, count in try (0..<count).map { try item(Int64($0), stage) } }
            return plan(items, heldByRewrite: held).legend(isReached: reached)
        }
        XCTAssertEqual(try legend(["merged": 7, "review": 1, "code": 1, "plan": 1]), [.merged, .review, .coding, .planned])
        XCTAssertEqual(try legend(["merged": 3, "code": 2, "plan": 17]), [], "The same, after Watchman moved it")
        XCTAssertEqual(try legend(["merged": 10], reached: true), [], "Goal reached")
        XCTAssertEqual(try legend(["merged": 9, "review": 1, "code": 1, "plan": 1], reached: true), [], "Goal reached")
        XCTAssertEqual(try legend(["merged": 10], held: true), [], "All tasks merged, one criterion needs a rewrite")
        XCTAssertEqual(try legend([:]), [], "The tasks are under another target")
    }

    /// The title is another target's words: what does not show is spelled out.
    func testElsewhereShowsHiddenCharacters() throws {
        let group = try JSONDecoder().decode(WatchmanProgress.Elsewhere.self, from: Data(
            #"{"target_id":88,"title":"Export\u202Etxt\u200B","open_leaves":2,"clean":true}"#.utf8
        ))
        let text = WatchmanSessionCopy.elsewhere(group)
        XCTAssertFalse(text.unicodeScalars.contains { ["\u{202E}", "\u{200B}"].contains($0) }, text)
        XCTAssertEqual(text, "#88 \(HiddenCharacters.visible("Export\u{202E}txt\u{200B}")) · 2 tasks")
    }
}
