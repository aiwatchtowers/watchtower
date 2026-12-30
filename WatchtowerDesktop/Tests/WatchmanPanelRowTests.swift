import SwiftUI
import WatchtowerCore
import XCTest
@testable import WatchtowerDesktop

/// A row of the Watchman side panel never grows past the panel (#1395): a long trailing note used to widen the whole
/// content, so the panel's border ran through the text.
@MainActor
final class WatchmanPanelRowTests: XCTestCase {
    private let long = String(repeating: "a very long proof ", count: 20)

    private func size(_ row: WatchmanPanelRow, width: CGFloat) -> CGSize {
        NSHostingController(rootView: row).sizeThatFits(in: CGSize(width: width, height: 1000))
    }

    func testLongNoteNeverWidensTheRow() {
        for width: CGFloat in [240, 300, 440] {
            let row = WatchmanPanelRow(mark: "✓", text: "Settings block", meta: long)
            XCTAssertLessThanOrEqual(size(row, width: width).width, width)
            let both = WatchmanPanelRow(mark: "✓", text: long, meta: long)
            XCTAssertLessThanOrEqual(size(both, width: width).width, width)
            XCTAssertEqual(size(both, width: width).height,
                           size(.init(mark: "✓", text: "a", meta: "b"), width: width).height, "one line")
        }
    }

    /// A note takes at most 40% of the row; the title keeps the rest, all of it beside a short note.
    func testNoteTakesAtMostFortyPercent() {
        XCTAssertEqual(WatchmanRowLayout.widths(ideal: [14, 900, 900], row: 200, spacing: 6), [14, 94, 80])
        XCTAssertEqual(WatchmanRowLayout.widths(ideal: [14, 900, 30], row: 200, spacing: 6), [14, 144, 30])
        XCTAssertEqual(WatchmanRowLayout.widths(ideal: [14, 900], row: 200, spacing: 6), [14, 180])
    }

    /// A blocked row's note: under the title, cut at two lines (a stall's restart time comes at the end), as narrow as
    /// the row.
    func testNoteIsASecondLine() {
        func row(_ note: String?) -> WatchmanPanelRow {
            WatchmanPanelRow(mark: "!", text: long, chip: .needsYou, note: note)
        }
        for width: CGFloat in [240, 440] {
            let plain = size(row(nil), width: width)
            let short = size(row("Waits for #31"), width: width)
            XCTAssertGreaterThan(short.height, plain.height)
            let cut = size(row(long), width: width)
            // A wrapped pair of lines and a pair with a line break differ by a point of rounding; a third line adds a
            // whole line height.
            XCTAssertEqual(cut.height, size(row("one\ntwo"), width: width).height, accuracy: 1, "a long note takes two lines")
            XCTAssertEqual(size(row(long + long), width: width), cut, "a longer note is cut at two lines, not wrapped on")
            XCTAssertLessThanOrEqual(cut.width, width)
            XCTAssertLessThanOrEqual(short.width, width)
        }
    }

    /// What is over the rows fits too: the task bar with the legend of every stage, and a long error in the tasks' place.
    func testProgressBarsFitTheNarrowPanel() throws {
        func height(_ plan: WatchmanPanelPlan?, error: String? = nil) -> CGFloat {
            let criteria = (1...20).map { WatchmanGoalPanel.Criterion(id: Int64($0), text: long, verdict: .met) }
            let bars = WatchmanProgressBars(criteria: criteria, isReached: false, plan: plan, error: error) {}
            let fitted = NSHostingController(rootView: bars).sizeThatFits(in: CGSize(width: 240, height: 1000))
            XCTAssertLessThanOrEqual(fitted.width, 240)
            return fitted.height
        }
        let plan = WatchmanPanelPlan(tasks: try tasks(["merged", "review", "code", "blocked", "plan"]))
        XCTAssertEqual(plan.counts.filter { $0.value > 0 }.count, 5, "every stage a task can have today")
        XCTAssertGreaterThan(height(plan), height(nil), "the task bar and the legend are drawn")
        XCTAssertGreaterThan(height(nil, error: long), height(nil), "a long error wraps")
        let line = try JSONDecoder().decode(WatchmanProgress.Line.self, from: Data(
            #"{"message_id":1,"session_id":42,"state":"failed","reason":"not_running"}"#.utf8
        ))
        XCTAssertGreaterThan(height(WatchmanPanelPlan(tasks: [], rootLine: line)), height(WatchmanPanelPlan(tasks: [])),
                             "what the goal's own session waits for is drawn, with no tasks too")
    }

    /// Unfolded lists fold when the panel shows another goal, with no press there, and stay folded on the way back.
    func testListsFoldWhenAnotherGoalIsShown() async throws {
        let shown = Shown()
        let progress = try progress(items: 30)
        let model = WatchmanSessionViewModel(sessionID: 42, deps: .init(
            read: { _ in await shown.snapshot },
            progress: { _, _, _ in .success(progress) },
            ok: { _ in nil },
            correct: { _ in }
        ))
        func show(_ goal: Int64) async {
            await shown.show(goal)
            await model.load()
            await model.readProgress()
        }
        await show(4)
        var folds = WatchmanPanelFolds()
        folds.toggle(.next, goal: 4)
        let host = NSHostingView(rootView: WatchmanSidePanel(model: model, actions: .init(), state: .unarmed,
                                                             folds: folds))
        host.frame = NSRect(x: 0, y: 0, width: 300, height: 400)
        let window = NSWindow(contentRect: host.frame, styleMask: [.borderless], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.contentView = host
        defer { window.close() }

        let unfolded = try contentHeight(host)
        await show(5)
        let other = try contentHeight(host)
        XCTAssertLessThan(other, unfolded - 300, "another goal starts folded")
        await show(4)
        XCTAssertEqual(try contentHeight(host), other, accuracy: 1, "back on the first goal: folded")
    }

    /// The goal the panel reads.
    private actor Shown {
        private var goal: Int64 = 0
        func show(_ goal: Int64) { self.goal = goal }
        var snapshot: WatchmanSessionSnapshot {
            WatchmanSessionSnapshot(panel: .init(session: 42, workbenchID: 1, targetID: goal, goal: "Ship it",
                                                 criteria: []), decisions: WatchmanDecisions())
        }
    }

    private func contentHeight(_ host: NSView) throws -> CGFloat {
        host.layoutSubtreeIfNeeded()
        RunLoop.main.run(until: Date().addingTimeInterval(0.2))
        host.layoutSubtreeIfNeeded()
        func scroll(_ view: NSView) -> NSScrollView? {
            (view as? NSScrollView) ?? view.subviews.lazy.compactMap(scroll).first
        }
        return try XCTUnwrap(scroll(host)?.documentView).frame.height
    }

    private func itemsJSON(_ stages: [String]) -> String {
        let items = stages.enumerated().map { index, stage in
            """
            {"target_id":\(100 + index),"title":"Task","stage":"\(stage == "blocked" ? "code" : stage)",
            "blocked":\(stage == "blocked"),"session_id":0}
            """
        }
        return "[\(items.joined(separator: ","))]"
    }

    private func tasks(_ stages: [String]) throws -> [WatchmanProgress.Item] {
        try JSONDecoder().decode([WatchmanProgress.Item].self, from: Data(itemsJSON(stages).utf8))
    }

    private func progress(items: Int) throws -> WatchmanProgress {
        try JSONDecoder().decode(WatchmanProgress.self, from: Data("""
            {"target_id":4,"met":0,"total":0,"merged":0,"tasks":\(items),"running":0,"rounds_today":0,"decisions":0,
            "corrections":0,"timeline":[],"items":\(itemsJSON(Array(repeating: "plan", count: items)))}
            """.utf8))
    }
}
