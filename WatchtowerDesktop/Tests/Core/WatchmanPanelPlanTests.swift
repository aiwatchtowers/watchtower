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
        let plan = WatchmanPanelPlan(tasks: [
            try task(1, "merged"), try task(2, "code"), try task(3, "code", blocked: true), try task(4, "plan")
        ])
        XCTAssertEqual(WatchmanSessionCopy.tasksSentence(plan), "1 of 4 tasks merged, 1 coding, 1 needs you, 1 planned")
    }

    /// The evidence is in the criterion's detail: as the row's trailing note it made the panel wider than itself.
    func testCriterionRowHasNoEvidence() {
        let evidence = WatchmanGoalPanel.Evidence(kind: "test", ref: "a", label: String(repeating: "long proof ", count: 30))
        let texts = [WatchmanGoalPanel.Verdict.met, .notMet, .open].map {
            WatchmanSessionCopy.criterionMeta(.init(id: 1, text: "a", verdict: $0, evidence: [evidence]))
        }
        XCTAssertEqual(texts, ["met", "not met", "open"])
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
        XCTAssertEqual(WatchmanSessionCopy.doneWhenCount(plain), "Done when: 1 of 3")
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
