import XCTest
@testable import WatchtowerCore
import WatchtowerTestSupport

/// Every string of the project setup card and the Watchman section
/// (`docs/design/mockups/watchman-settings`, screens 1 and 3).
final class WatchmanSetupCopyTests: XCTestCase {
    private typealias Copy = WatchmanSetupCopy
    private typealias Fixtures = WatchmanSetupFixtures
    private let utc = TimeZone(identifier: "UTC") ?? .current

    func testCardStrings() {
        XCTAssertEqual(Copy.cardTitle("acme-web"), "Three things for acme-web")
        XCTAssertEqual(Copy.cardCaption, "Asked once per project. This only shapes how it drives the sessions you hand "
            + "it. It never releases and never writes to people.")
        XCTAssertEqual(Copy.mergeQuestion, "Who merges finished work?")
        XCTAssertEqual(Copy.mergeQuestionCaption, "A big piece of work is split into tasks; each task is merged into "
            + "the feature's own branch, and that branch is merged into main once at the end.")
        XCTAssertEqual(WatchmanMergeChoice.allCases.map(Copy.choice),
                       ["I merge everything", "Watchman merges tasks, I merge into main", "Watchman merges everything"])
        XCTAssertEqual(Copy.goalQuestion, "Goal for this project")
        XCTAssertEqual(Copy.goalQuestionCaption, "Optional. What it steers toward on every decision here.")
        XCTAssertEqual(Copy.goalPlaceholder, "e.g. Never touch billing without asking me. Prefer small PRs.")
        XCTAssertEqual(WatchmanSettingsCopy.save, "Save")
        XCTAssertEqual(Copy.goalChanged,
                       "The goal changed meanwhile, so nothing was saved. Save again to replace it with yours.")
    }

    func testReviewStrings() {
        XCTAssertEqual(Copy.reviewsQuestion, "Who approves before work goes on?")
        XCTAssertEqual(Copy.reviewsQuestionCaption, "Yours wait in your asks. Watchman answers the rest.")
        XCTAssertEqual(Copy.whoApproves, "Who approves")
        XCTAssertEqual(Copy.whoApprovesCaption, "Yours wait in your asks. A change counts from the next review; one "
            + "already waiting for you stays yours.")
        XCTAssertEqual(WatchmanReviewDoc.allCases.map(Copy.reviewDoc), ["Design", "Spec", "Plan"])
        XCTAssertEqual(WatchmanReviewDoc.allCases.map(Copy.reviewDocCaption),
                       ["mockups and layouts", "what gets built", "how it is split into tasks"])
        XCTAssertEqual(WatchmanReviewer.allCases.map(Copy.reviewer), ["Me", "Watchman"])
        XCTAssertEqual(WatchmanReviewDoc.allCases.map(\.key), ["review_design", "review_spec", "review_plan"])
        XCTAssertEqual(WatchmanReviewer(stored: "someday"), .me, "an unlisted value reads me, as in Go")
    }

    /// All eight combinations, written out.
    func testApprovalsLine() {
        func line(_ design: WatchmanReviewer, _ spec: WatchmanReviewer, _ plan: WatchmanReviewer) -> String {
            Copy.approvalsLine([.design: design, .spec: spec, .plan: plan])
        }
        let head = "Approvals on this project: "
        XCTAssertEqual(line(.me, .me, .me), head + "design, spec and plan are yours.")
        XCTAssertEqual(line(.watchman, .watchman, .watchman), head + "Watchman approves designs, specs and plans.")
        XCTAssertEqual(line(.me, .me, .watchman), head + "design and spec are yours; Watchman approves plans.")
        XCTAssertEqual(line(.me, .watchman, .me), head + "design and plan are yours; Watchman approves specs.")
        XCTAssertEqual(line(.watchman, .me, .me), head + "spec and plan are yours; Watchman approves designs.")
        XCTAssertEqual(line(.me, .watchman, .watchman), head + "design is yours; Watchman approves specs and plans.")
        XCTAssertEqual(line(.watchman, .me, .watchman), head + "spec is yours; Watchman approves designs and plans.")
        XCTAssertEqual(line(.watchman, .watchman, .me), head + "plan is yours; Watchman approves designs and specs.")
        XCTAssertEqual(Copy.approvalsLine([:]), head + "design, spec and plan are yours.", "a missing one is yours")
    }

    /// The values `watchman settings set --value` takes.
    func testChoiceValues() {
        XCTAssertEqual(WatchmanMergeChoice.allCases.map(\.rawValue), ["off", "umbrella", "all"])
    }

    /// Handed-over sessions from before the settings: all is selected and
    /// the hint says it stays as it was.
    @MainActor
    func testArmedProjectPrefillsAll() async {
        let model = await Fixtures.model(rows: Fixtures.rows(), settings: Fixtures.armed)
        XCTAssertTrue(model.needsSetup)
        XCTAssertEqual(model.choice, .all)
        XCTAssertEqual(model.hint, "Now: Watchman merges everything, as before. Pick another and Save to change it.")
    }

    @MainActor
    func testHintAndChoiceFollowTheLastProject() async {
        let last = await Fixtures.model(rows: Fixtures.rows(), settings: Fixtures.settings())
        XCTAssertEqual(last.choice, .umbrella)
        XCTAssertEqual(last.hint, "Pre-filled from your last project. Skip it and the first hand-over asks. "
            + "Anything else — tell it in the chat below.")
        let first = await Fixtures.model(rows: Fixtures.rows(),
                                         settings: Fixtures.settings(preFill: "off", hint: Fixtures.firstHint))
        XCTAssertEqual(first.choice, .off)
        XCTAssertEqual(first.hint, "Skip it and the first hand-over asks. Anything else — tell it in the chat below.")
    }

    func testSectionStrings() {
        XCTAssertEqual(Copy.sectionTitle, "Watchman")
        XCTAssertEqual(Copy.whoMerges, "Who merges")
        XCTAssertEqual(Copy.whoMergesCaption,
                       "I merge everything · Watchman merges tasks, I merge into main · Watchman merges everything")
        XCTAssertEqual(Copy.whoMergesOffNote, "Off: Watchman does not merge and asks the agent not to.")
        XCTAssertEqual(WatchmanMergeChoice.allCases.map(Copy.pill),
                       ["I merge everything", "Watchman merges tasks", "Watchman merges everything"])
        XCTAssertEqual(WatchmanSettingsCopy.goalTitle, "Goal")
        XCTAssertEqual(Copy.limitsTitle, "Limits, all projects")
        XCTAssertEqual(Copy.builtinLimits, "Built-in: main, releases, messages to people.")
        XCTAssertEqual(Copy.learningTitle, "Learning")
        XCTAssertEqual(Copy.notLearning, "Not learning on this project yet")
        XCTAssertEqual([Copy.startLearning, Copy.runBacktest], ["Start learning", "Run backtest"])
        XCTAssertEqual(Copy.rulesTitle, "Learned rules")
        XCTAssertEqual([WatchmanSettingsCopy.edit, WatchmanSettingsCopy.remove, WatchmanSettingsCopy.unpin],
                       ["Edit", "Remove", "Unpin"])
        XCTAssertEqual(Copy.workbenchGone, "This workbench was merged or deleted.")
    }

    /// A row from before `added_via` (or the CLI) names only the date; an
    /// unreadable date names only where it came from.
    func testLimitDetail() {
        func limit(_ via: String?, kind: String = "command", at: String = "2026-12-09T12:00:00Z") -> WatchmanProjectLimit {
            WatchmanProjectLimit(id: 1, kind: kind, pattern: "terraform apply", createdAt: at, addedVia: via)
        }
        XCTAssertEqual(Copy.limitDetail(limit("chat"), timeZone: utc), "command · added from the chat 9 Dec")
        XCTAssertEqual(Copy.limitDetail(limit("chat", kind: "tool"), timeZone: utc), "tool · added from the chat 9 Dec",
                       "the same pattern may be limited as both")
        XCTAssertEqual(Copy.limitDetail(limit("cli"), timeZone: utc), "command · added 9 Dec")
        XCTAssertEqual(Copy.limitDetail(limit(nil), timeZone: utc), "command · added 9 Dec")
        XCTAssertEqual(Copy.limitDetail(limit("chat", at: "")), "command · added from the chat")
        XCTAssertEqual(Copy.limitDetail(limit(nil, at: "")), "command · added")
    }

    func testRuleLine() {
        func entry(_ text: String, pinned: Bool) -> WatchmanProfileEntry {
            WatchmanProfileEntry(key: "design", text: text, pinned: pinned, updatedAt: "")
        }
        XCTAssertEqual(Copy.rule(entry("Prefers small PRs", pinned: true)), "\"Prefers small PRs\" · pinned")
        XCTAssertEqual(Copy.rule(entry("Answers spec reviews within a day\n\nAsks first\n", pinned: false)),
                       "\"Answers spec reviews within a day\" · \"Asks first\"")
    }

    /// The live line while something runs, else the CLI's line, else (an
    /// older CLI) what the status says.
    func testLearningText() throws {
        typealias Status = WatchmanStatusFixtures
        func text(_ json: String, _ line: String? = nil) throws -> String {
            let row = try XCTUnwrap(Status.decode(json).workbenches.first)
            return Copy.learningText(row: row, phase: .of(row), line: line, timeZone: utc)
        }
        let line = "Agrees with you on 86% · backtest 6 Dec"
        XCTAssertEqual(try text(Status.notLearned, line), "Not learning on this project yet")
        XCTAssertTrue(try text(Status.learning, line).hasPrefix("Learning… "))
        XCTAssertTrue(try text(Status.running, line).hasPrefix("Backtest running · "))
        XCTAssertEqual(try text(Status.results, line), line)
        XCTAssertTrue(try text(Status.results).hasPrefix("Backtest "))
        XCTAssertEqual(try text(Status.neverRun), "No backtest yet")
    }
}
