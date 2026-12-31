import WatchtowerInterface
import XCTest

final class WatchmanGoalProgressTests: XCTestCase {
    private typealias Progress = WatchmanGoalProgress
    private let now = Date(timeIntervalSince1970: 1_796_000_000)

    private func ago(_ minutes: Double) -> Date { now.addingTimeInterval(-minutes * 60) }

    /// The tower's flag is read before the counts, so a payload can carry it with an unmerged task: the line shows
    /// only when the payload's own count says that every task is merged.
    func testTheHeldLineNeedsTheFlagAndEveryTaskMerged() {
        func line(held: Bool = true, merged: Int = 4, tasks: Int = 4, rewrites: Int = 1) -> String? {
            Progress.heldLine(held: held, merged: merged, tasks: tasks, rewrites: rewrites)
        }
        XCTAssertEqual(line(), "All tasks merged · 1 criterion needs a rewrite")
        XCTAssertEqual(line(rewrites: 2), "All tasks merged · 2 criteria need a rewrite")
        XCTAssertNil(line(merged: 3), "a task is not merged")
        XCTAssertNil(line(merged: 0, tasks: 0), "no tasks")
        XCTAssertNil(line(held: false), "no flag")
        XCTAssertNil(line(rewrites: 0), "nothing to rewrite")
    }

    /// One rounding for both devices; 0% and 100% only when none or every task is merged.
    func testThePercentOfMergedTasks() {
        XCTAssertEqual(Progress.percent(1, of: 6), "17%", "rounded, not cut")
        XCTAssertEqual(Progress.percent(2, of: 3), "67%")
        XCTAssertEqual(Progress.percent(0, of: 3), "0%")
        XCTAssertEqual(Progress.percent(3, of: 3), "100%")
        XCTAssertEqual(Progress.percent(0, of: 0), "0%")
        XCTAssertEqual(Progress.percent(1, of: 300), "1%")
        XCTAssertEqual(Progress.percent(299, of: 300), "99%")
    }

    func testAGroupElsewhereSaysItsTasks() {
        XCTAssertEqual(Progress.elsewhere(target: 88, title: "Export pipeline", tasks: 22), "#88 Export pipeline · 22 tasks")
        XCTAssertEqual(Progress.elsewhere(target: 88, title: "Export pipeline", tasks: 1), "#88 Export pipeline · 1 task")
    }

    func testTheCountsAndTheStages() {
        XCTAssertEqual(Progress.tasksCount(merged: 7, total: 10), "7 of 10 tasks")
        XCTAssertEqual(Progress.doneWhen(met: 1, total: 3), "Done when · 1 of 3")
        XCTAssertEqual(Progress.Stage.allCases.map(\.word), ["merged", "in review", "coding", "needs you", "waiting", "planned"])
        XCTAssertEqual(Progress.firstLine("\n  \n  Running tests \n -v"), "Running tests")
        XCTAssertNil(Progress.firstLine(" \n "))
    }

    private var utc: Calendar {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = .gmt
        return calendar
    }

    private func note(
        doing: String = "",
        since: Date? = nil,
        longCall: Bool = false,
        stalled: Bool = false,
        stalledSince: Date? = nil,
        restartedAt: Date? = nil,
        line: Progress.Line? = nil
    ) -> String? {
        Progress.taskNote(
            .init(doing: doing, since: since, longCall: longCall, stalled: stalled, stalledSince: stalledSince,
                  restartedAt: restartedAt, line: line),
            at: now, calendar: utc)
    }

    func testAStalledTaskSaysSinceWhen() {
        XCTAssertEqual(note(stalled: true, stalledSince: ago(21)), "Stalled: no step for 21 min")
        XCTAssertEqual(note(stalled: true, stalledSince: ago(120)), "Stalled: no step for 2 h")
        // 1_796_000_000 is 00:53:20 UTC.
        XCTAssertEqual(
            note(stalled: true, stalledSince: ago(45), restartedAt: ago(20)), "Stalled: no step for 45 min · restarted at 00:33")
        XCTAssertNil(note(doing: "Running tests", since: ago(50), stalled: true), "an older tower: no start, and it does not run")
        XCTAssertNil(note(stalled: true, stalledSince: ago(0.5), restartedAt: ago(1)))
    }

    /// One second line: a stuck line, then a stall, then the run.
    func testWhatATaskSaysFirst() {
        let stuck = Progress.Line(state: "queued", reason: "agent_busy", queuedAt: ago(11))
        let fresh = Progress.Line(state: "queued", reason: "agent_busy", queuedAt: ago(2))
        func said(_ line: Progress.Line?, stalled: Bool) -> String? {
            note(doing: "Running tests", since: ago(14), stalled: stalled, stalledSince: ago(21), line: line)
        }
        XCTAssertEqual(said(stuck, stalled: true), "Watchman’s line waits 11 min: the agent is busy")
        XCTAssertEqual(said(fresh, stalled: true), "Stalled: no step for 21 min")
        XCTAssertEqual(said(fresh, stalled: false), "Running tests · 14 min")
        XCTAssertNil(note())
    }

    func testARunSaysHowLongItsCallIsOpen() {
        func note(_ minutes: Double?, doing: String = "Running tests", long: Bool = false) -> String? {
            self.note(doing: doing, since: minutes.map(ago), longCall: long)
        }
        XCTAssertEqual(note(14), "Running tests · 14 min")
        XCTAssertEqual(note(0.5), "Running tests", "no \"0 min\"")
        XCTAssertEqual(note(-3), "Running tests", "a tower's clock ahead of this one")
        XCTAssertEqual(note(130, long: true), "Running tests · 2 h 10 min · Watchman asked you whether to restart")
        XCTAssertEqual(note(120), "Running tests · 2 h", "no \"0 min\"")
        XCTAssertEqual(note(14, doing: "go test ./... \\\n  -run TestExport"), "go test ./... \\ · 14 min", "one line")
        XCTAssertNil(note(nil), "no open call")
        XCTAssertNil(note(14, doing: ""))
    }

    /// A line shows once it waits five minutes, or failed.
    func testALineSaysWhatItWaitsFor() {
        func note(_ state: String, _ reason: String = "", _ minutes: Double = 11) -> String? {
            Progress.lineNote(.init(state: state, reason: reason, queuedAt: ago(minutes)), at: now)
        }
        XCTAssertEqual(note("queued", "agent_busy"), "Watchman’s line waits 11 min: the agent is busy")
        XCTAssertEqual(note("delivering", "needs_approval"), "Watchman’s line waits 11 min: the agent asks for a permission")
        XCTAssertEqual(note("queued", "held_dialog", 70), "Watchman’s line waits 1 h 10 min: the agent asks for a permission")
        XCTAssertEqual(note("queued", "prompt_has_text"), "Watchman’s line waits 11 min: the session’s input holds unsent text")
        XCTAssertEqual(note("queued", "", 5), "Watchman’s line waits 5 min")
        XCTAssertNil(note("queued", "agent_busy", 4.9))
        XCTAssertEqual(note("queued", "agent_busy", 60), "Watchman’s line waits 1 h: the agent is busy")
        XCTAssertNil(Progress.lineNote(.init(state: "queued", reason: "", queuedAt: nil), at: now), "no time, no wait")
        XCTAssertNil(note("delivered"))
        XCTAssertEqual(note("failed", "not_found", 0), "Watchman’s line was not delivered: the session is closed")
        XCTAssertEqual(note("failed", "not_a_peer"), "Watchman’s line was not delivered: the session is closed")
        XCTAssertEqual(note("failed", "not_running"), "Watchman’s line was not delivered: the session is not running")
        XCTAssertEqual(note("failed", "expired"), "Watchman’s line was not delivered: the session could not take it in time")
        XCTAssertEqual(note("failed", "prompt_not_cleared"), "Watchman’s line was not delivered: the session’s input held unsent text")
        XCTAssertEqual(note("failed", "folder_gone"), "Watchman’s line was not delivered: the session’s folder is gone")
        XCTAssertEqual(note("failed", "from_a_newer_tower"), "Watchman’s line was not delivered: the session cannot take typed lines")
        // It may have gone in.
        for reason in ["delivery_unknown", "unknown_after_restart"] {
            XCTAssertEqual(note("failed", reason), "Watchman’s line: delivery not confirmed")
        }
    }

    func testEachStateOfACriterion() {
        func line(
            _ verdict: Progress.Verdict,
            why: String = "",
            tasks: Int = 0,
            merged: Int = 0,
            waits: [(number: Int, title: String)] = [],
            uncheckable: Bool = false,
            judged: Bool = false
        ) -> [String?] {
            let line = Progress.criterion(
                verdict, why: why, tasks: tasks, merged: merged, waitsFor: waits, uncheckable: uncheckable, judgedAfterMerge: judged)
            return [line.meta, line.note]
        }
        let table = (number: 8, title: "Table of sent items")
        XCTAssertEqual(line(.met, why: "TestExport passes", tasks: 3, merged: 3), ["met", nil])
        XCTAssertEqual(line(.open), ["open", nil], "no task named")
        XCTAssertEqual(line(.open, tasks: 3, merged: 2, waits: [table]), ["2 of 3 tasks", "Waits for 8 · Table of sent items"])
        XCTAssertEqual(line(.open, tasks: 2, waits: [table, (9, "Docs")]), ["0 of 2 tasks", "Waits for 8, 9"])
        XCTAssertEqual(line(.open, tasks: 2, merged: 1), ["1 of 2 tasks", nil], "the task is not in the list")
        XCTAssertEqual(line(.open, tasks: 2, merged: 1, waits: [(61, "")]), ["1 of 2 tasks", "Waits for 61"], "it came without its title")
        XCTAssertEqual(line(.open, tasks: 2, merged: 2), ["all tasks merged", "Being checked now"])
        XCTAssertEqual(
            line(.open, why: "no test runs over the local network", tasks: 2, merged: 2, judged: true),
            ["all tasks merged", "Not shown yet: no test runs over the local network"])
        XCTAssertEqual(line(.open, tasks: 2, merged: 2, judged: true), ["all tasks merged", nil])
        XCTAssertEqual(line(.notMet, why: "It writes first.", tasks: 2, merged: 1, waits: [table]), ["not met", "It writes first."])
        XCTAssertEqual(line(.notMet), ["not met", nil])
        XCTAssertEqual(line(.notMet, why: "\nIt writes first.\nSecond."), ["not met", "It writes first."], "one line")
        XCTAssertEqual(
            line(.open, tasks: 2, merged: 2, uncheckable: true),
            ["rewrite", "No test, review or task can show this. Watchman proposes a wording."])
        XCTAssertEqual(line(.met, uncheckable: true), ["met", nil])
    }
}
