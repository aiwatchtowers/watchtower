import XCTest
@testable import WatchtowerCore
import WatchtowerTestSupport

/// The strings of Watchman's learning, rules and goal editing.
final class WatchmanSettingsCopyTests: XCTestCase {
    private typealias Copy = WatchmanSettingsCopy

    func testFixedStrings() {
        XCTAssertEqual(Copy.retry, "Retry")
        XCTAssertEqual(Copy.runningButton, "Running…")
        XCTAssertTrue(Copy.busy.hasPrefix("A backtest is already running"))
        XCTAssertEqual(Copy.relabelling(left: 340), "Sorting earlier decisions: 340 left · the backtest runs after it")
        XCTAssertEqual(Copy.checkedTitle, "Checked by Watchman")
        XCTAssertEqual(Copy.checkedLimits, "Commands it cannot read, files outside the project.")
    }

    func testEstimateAndLearningLines() throws {
        XCTAssertEqual(Copy.estimateLine(WatchmanEstimate(decisions: 1850, needLabels: 1, tokens: 1_600_000)),
                       "~1 850 decisions · est. 1.6 M tokens")
        XCTAssertEqual(Copy.estimateLine(WatchmanEstimate(decisions: 620, needLabels: 1, tokens: 500_000)),
                       "~620 decisions · est. 500 k tokens")
        XCTAssertEqual(Copy.tokens(12_400), "12 k")
        XCTAssertEqual(Copy.tokens(50_000), "50 k")
        XCTAssertEqual(Copy.tokens(1_750), "2 k")
        XCTAssertEqual(Copy.tokens(999_700), "1.0 M")
        XCTAssertEqual(Copy.tokens(2_340_000), "2.3 M")
        XCTAssertEqual(Copy.tokens(900), "900")
        XCTAssertEqual(Copy.estimateUnavailable, "Couldn't count its decisions in time (a large repository).")
        XCTAssertEqual(Copy.count(1_234_567), "1 234 567")

        let learning = try WatchmanStatusFixtures.decode(WatchmanStatusFixtures.learning)
        XCTAssertEqual(Copy.learningLine(learning.workbenches[0]), "Learning… 340 of 1 850")
        // Not on yet (Start learning just pressed): 0 of the estimate.
        XCTAssertEqual(Copy.learningLine(learning.workbenches[1]), "Learning… 0 of 620")
        // Written is capped at the estimate while learning is not done.
        let over = try WatchmanStatusFixtures.decode(
            WatchmanStatusFixtures.learning.replacingOccurrences(of: #""written": 340"#, with: #""written": 2000"#))
        XCTAssertEqual(Copy.learningLine(over.workbenches[0]), "Learning… 1 850 of 1 850")
    }

    func testBacktestLines() throws {
        XCTAssertEqual(Copy.runningLine("ux_text, 18 of 30 · 3 of 8 categories done"),
                       "Backtest running · ux_text, 18 of 30 · 3 of 8 categories done")
        XCTAssertEqual(Copy.runningLine(""), "Backtest running · starting")
        XCTAssertEqual(try XCTUnwrap(Copy.progressFraction("ux_text, 18 of 30 · 3 of 8 categories done")),
                       (3 + 18.0 / 30) / 8, accuracy: 0.0001)
        XCTAssertNil(Copy.progressFraction("permission 12 of 30"))
        XCTAssertEqual(Copy.failedLine("the AI provider hit your plan limit", hasResults: true),
                       "The backtest stopped: the AI provider hit your plan limit. Nothing changed; the last results stay.")
        XCTAssertEqual(Copy.failedLine("interrupted", hasResults: false),
                       "The backtest stopped: it was interrupted. Nothing changed.")
        XCTAssertEqual(Copy.analyticsOffNote(name: "acme-web"),
                       "Agent analytics is off on acme-web, so your typed corrections there are not used.")
        XCTAssertEqual(Copy.readFailed("exit code 1"), "Couldn't read Watchman's status: exit code 1")
        XCTAssertEqual(Copy.refreshFailed("exit code 1"),
                       "Couldn't refresh Watchman's status: exit code 1. Showing the last one read.")
        XCTAssertEqual(Copy.learnFailed("x"),
                       "Learning stopped: x. Watchman stays on; the daemon continues in its next cycles.")
    }

    // MARK: - Editing (phase 2)

    func testEditingCopy() {
        XCTAssertEqual([Copy.edit, Copy.unpin, Copy.save, Copy.cancel, Copy.remove],
                       ["Edit", "Unpin", "Save", "Cancel", "Remove"])
        XCTAssertEqual(Copy.saveFailed("x"), "Couldn't save: x")
        XCTAssertEqual(Copy.unpinFailed("x"), "Couldn't unpin: x")
        XCTAssertEqual(Copy.removeFailed("x"), "Couldn't remove the limit: x")
    }

    func testProfileCopy() {
        XCTAssertEqual(Copy.profileEmpty, "No rules yet: a category needs at least 5 learned decisions. "
            + "They are rebuilt weekly.")
        XCTAssertEqual(Copy.profilePinnedNote, "Saving pins this text: the weekly rebuild leaves it until you unpin it.")
        XCTAssertEqual(Copy.profileEmptyText, "Write at least one rule line.")
        XCTAssertEqual(Copy.profileTooLong(lines: 23), "At most 20 lines; this text has 23.")
        XCTAssertEqual(Copy.profileReadFailed("x"), "Couldn't read what Watchman learned: x")
    }

    func testGoalCopy() {
        XCTAssertEqual(Copy.goalTitle, "Goal")
        XCTAssertEqual(Copy.goalCaption, "What Watchman works toward in every session you hand it in this workbench. "
            + "A target's or a session's instruction refines it. An empty goal clears it.")
        XCTAssertEqual(Copy.goalReadFailed("x"), "Couldn't read the goal: x")
        XCTAssertEqual(Copy.goalChanged, "The goal changed since you opened it (a workbench merge or another save). "
            + "Your text is kept below — Reload shows the saved goal.")
        XCTAssertEqual(Copy.goalBenchGone, "This workbench was merged or deleted — the goal was not saved")
        XCTAssertEqual(Copy.goalTooLarge,
                       "The goal is over 64 KiB — it was not saved; Watchman keeps at most 2000 characters")
        XCTAssertEqual(Copy.goalContainsNUL, "The goal contains a NUL character — it was not saved")
        XCTAssertEqual(Copy.reload, "Reload")
        let saved = Date(timeIntervalSince1970: 1_765_184_520) // 2025-12-08T09:02:00Z
        XCTAssertEqual(Copy.goalSaved(saved, timeZone: .gmt), "Saved 09:02")
    }

    /// A command and a tool limit may share a pattern: the kind tells them apart.
    func testRemoveConfirmationNamesTheLimit() {
        func title(_ kind: String) -> String {
            Copy.removeConfirmTitle(
                WatchmanProjectLimit(id: 1, kind: kind, pattern: "create_page", createdAt: "", addedVia: nil))
        }
        XCTAssertEqual(title("command"), "Remove the command limit “create_page”?")
        XCTAssertEqual(title("tool"), "Remove the tool limit “create_page”?")
        XCTAssertEqual(Copy.removeConfirmMessage, "Watchman may then take this action for you while it holds a session.")
        XCTAssertEqual(Copy.profileLoading, "Reading what Watchman learned…")
    }
}
