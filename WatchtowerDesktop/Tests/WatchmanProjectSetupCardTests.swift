import DesignKit
import SwiftUI
import ViewInspector
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// The setup card and the Watchman section of Project setup, as drawn.
@MainActor
final class WatchmanProjectSetupCardTests: XCTestCase {
    /// At its full width the card shows the three segments, not the menu a
    /// narrow pane falls back to.
    func testMergeSegmentsFitTheCard() {
        let card = WatchmanProjectSetupCardContent(
            model: WatchmanProjectSetupModel(
                workbenchID: 1, runner: ScriptedSetupRunner(settings: WatchmanSetupFixtures.settings())
            ) { _ in WatchmanSetupFixtures.rows() }
        )
        let segments = NSHostingView(rootView: card.mergeSegments).fittingSize.width
        XCTAssertGreaterThan(segments, 0)
        XCTAssertLessThanOrEqual(segments, WatchmanProjectSetupCardContent.maxWidth - 2 * Spacing.large)
    }

    /// Merged away at Save: the line stays with Save off until the view goes.
    func testCardShowsASaveOnAGoneWorkbench() async throws {
        let model = WatchmanProjectSetupModel(
            workbenchID: 1, runner: ScriptedSetupRunner(settings: WatchmanSetupFixtures.settings()),
            rows: WatchmanSetupFixtures.rows()
        ) { _ in nil }
        model.pick(.off)
        model.setGoal("Prefer small PRs")
        _ = await model.save()
        let card = WatchmanProjectSetupCardContent(model: model)
        let drawn = try card.inspect()
        XCTAssertNoThrow(try drawn.find(text: WatchmanSettingsCopy.goalBenchGone))
        XCTAssertTrue(try drawn.find(button: "Save").isDisabled())
        try drawn.find(ViewType.VStack.self).callOnDisappear()
        XCTAssertThrowsError(try card.inspect().find(text: WatchmanSettingsCopy.goalBenchGone))
    }

    private func section(
        readError: String? = nil,
        editing: WatchmanEditingData = WatchmanEditingData(),
        actions: WatchmanEditActions = WatchmanEditActions(),
        editsGoal: Bool = false
    ) -> WatchmanProjectSettingsContent {
        WatchmanProjectSettingsContent(
            model: WatchmanProjectSetupModel(
                workbenchID: 1, runner: ScriptedSetupRunner(settings: WatchmanSetupFixtures.settings()),
                rows: WatchmanSetupFixtures.rows(autoMerge: "all")
            ) { _ in nil },
            readError: readError, editing: editing, actions: actions, editsGoal: editsGoal)
    }

    /// An older status without this workbench and a failed reread: the line
    /// and Retry, not a spinner for ever.
    func testFailedStatusReadShowsWithoutARow() async throws {
        let (retries, sink) = AsyncStream<Void>.makeStream()
        var actions = WatchmanEditActions()
        actions.retry = { sink.yield() }
        let failed = try section(readError: "timed out", actions: actions).inspect()
        XCTAssertNoThrow(try failed.find(text: "Couldn't read Watchman's status: timed out"))
        XCTAssertThrowsError(try failed.find(text: WatchmanSettingsCopy.loading))
        try failed.find(button: "Retry").tap()
        var next = retries.makeAsyncIterator()
        _ = await next.next()

        XCTAssertNoThrow(try section().inspect().find(text: WatchmanSettingsCopy.loading))
    }

    /// Edit stays off without the goal, so its failed read has a Retry, in
    /// the row and in the open editor.
    func testFailedGoalReadHasRetry() async throws {
        let (reads, sink) = AsyncStream<Int64>.makeStream()
        var next = reads.makeAsyncIterator()
        var editing = WatchmanEditingData()
        editing.goalReadErrors[1] = "disk I/O error"
        var actions = WatchmanEditActions()
        actions.reloadGoal = { sink.yield($0); return true }
        for editsGoal in [false, true] {
            let drawn = try section(editing: editing, actions: actions, editsGoal: editsGoal).inspect()
            XCTAssertNoThrow(try drawn.find(text: "Couldn't read the goal: disk I/O error"))
            try drawn.find(button: "Retry").tap()
            let workbench = await next.next()
            XCTAssertEqual(workbench, 1)
        }
        editing.saving.insert(.goal(workbench: 1))
        XCTAssertTrue(try section(editing: editing).inspect().find(button: "Retry").isDisabled())
    }

    /// The card asks who approves above who merges, with its hint; the
    /// section shows the three rows under Who approves.
    func testReviewRowsInTheCardAndTheSection() async throws {
        let settings = WatchmanSetupFixtures.settings(reviews: [:])
        let rows = WatchmanSetupFixtures.rows(reviews: [:])
        let model = WatchmanProjectSetupModel(
            workbenchID: 1, runner: ScriptedSetupRunner(settings: settings), rows: rows,
            settings: try JSONDecoder().decode(WatchmanProjectSettings.self, from: Data(settings.utf8))
        ) { _ in rows }
        let card = try WatchmanProjectSetupCardContent(model: model).inspect()
        XCTAssertNoThrow(try card.find(text: WatchmanSetupCopy.reviewsQuestion))
        XCTAssertNoThrow(try card.find(text: WatchmanSetupFixtures.reviewLastHint))
        XCTAssertNoThrow(try card.find(text: "how it is split into tasks"))
        XCTAssertNoThrow(try card.find(text: "Three things for acme-web"))

        let section = try WatchmanProjectSettingsContent(model: model).inspect()
        XCTAssertNoThrow(try section.find(text: WatchmanSetupCopy.whoApproves))
        XCTAssertEqual(try section.findAll(WatchmanReviewRows.self).count, 1)
        XCTAssertNoThrow(try section.find(text: "mockups and layouts"))
    }

    /// A row with no selection: a click on Watchman picks it (the section
    /// saves it). A click on the selected segment does nothing.
    func testUnselectedRowPicksWatchman() throws {
        var picks: [WatchmanReviewDoc: WatchmanReviewer] = [:]
        let rows = WatchmanReviewRows(docs: [.plan], selection: { _ in nil }, onPick: { picks[$0] = $1 })
        let toggles = try rows.inspect().findAll(ViewType.Toggle.self)
        XCTAssertEqual(toggles.count, 2)
        XCTAssertFalse(try toggles[1].isOn())
        try toggles[1].tap()
        XCTAssertEqual(picks, [.plan: .watchman])
    }
}
