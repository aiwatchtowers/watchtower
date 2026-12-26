import SwiftUI
import ViewInspector
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore

/// The Changes pane's Plan 3 view logic (board #328): Undo reasons and
/// zones, note zones, the overview line, the walkthrough and the diff
/// page's Undo message check.
@MainActor
final class ReviewPresentationTests: XCTestCase {
    private var fixtures: [ReviewFixture] = []

    override func tearDown() {
        fixtures.forEach { $0.cleanUp() }
        fixtures = []
        super.tearDown()
    }

    private func fixture(
        _ files: [ReviewFixture.File],
        since: [ReviewFixture.File]? = nil,
        status: String = "open",
        drafts: Int = 0
    ) async throws -> ReviewFixture {
        let fixture = try ReviewFixture(files: files, sinceFiles: since, status: status, drafts: drafts)
        fixtures.append(fixture)
        await fixture.open()
        return fixture
    }

    private func texts(_ view: some View) throws -> [String] {
        try view.inspect().findAll(ViewType.Text.self).map { try $0.string() }
    }

    private func note(_ id: Int64, path: String, start: Int, end: Int, kind: String = "note") throws -> ReviewNote {
        let json = """
        {"id":\(id),"kind":"\(kind)","ord":\(id),"path":"\(path)","start_line":\(start),"end_line":\(end),"quote":"q",
         "text":"note \(id)","paths_json":[],"core":false,"why":"","tree_sha":"t"}
        """
        return try JSONDecoder().decode(ReviewNote.self, from: Data(json.utf8))
    }

    private func overview(_ json: String) throws -> ReviewOverview {
        try JSONDecoder().decode(ReviewOverview.self, from: Data(json.utf8))
    }

    func testUndoReasonByState() {
        XCTAssertEqual(ReviewPresentation.undoReason(roundOpen: true, canUndo: true, busy: false), "")
        XCTAssertEqual(ReviewPresentation.undoReason(roundOpen: false, canUndo: false, busy: false), "Round already sent")
        XCTAssertEqual(ReviewPresentation.undoReason(roundOpen: true, canUndo: false, busy: false),
                       "Undo is off while the agent is working")
        XCTAssertEqual(ReviewPresentation.undoReason(roundOpen: true, canUndo: false, busy: true),
                       "Undo is off while another action runs")
        XCTAssertEqual(ReviewPresentation.undoReason(roundOpen: true, canUndo: false, busy: false, branchTip: true),
                       "Undo is off on a branch review — it reads the branch's commits")
    }

    func testHunkZonesCarryTheStateAndReason() throws {
        let json = """
        {"path":"a.go","status":"modified","additions":1,"deletions":1,"binary":false,"new_blob":"b","new_mode":"100644",
         "hunks":[{"hunk_id":"0123456789abcdef","header":"@@ -1 +1 @@","old_start":1,"old_lines":1,"new_start":4,"new_lines":1,"lines":[]}]}
        """
        let decoder = JSONDecoder()
        decoder.keyDecodingStrategy = .convertFromSnakeCase
        let file = try decoder.decode(ReviewDiffFile.self, from: Data(json.utf8))
        let on = ReviewPresentation.hunks(of: file, roundOpen: true, canUndo: true, busy: false)
        XCTAssertEqual(on, [.init(id: "0123456789abcdef", newStart: 4, canUndo: true, reason: "")])
        let off = ReviewPresentation.hunks(of: file, roundOpen: false, canUndo: false, busy: false)
        XCTAssertEqual(off.first?.canUndo, false)
        XCTAssertEqual(off.first?.reason, "Round already sent")
        XCTAssertEqual(ReviewPresentation.hunks(of: nil, roundOpen: true, canUndo: true, busy: false), [])
    }

    func testNoteZonesOnlyForPlacedNotesOfTheFile() throws {
        let notes = [
            try note(1, path: "a.go", start: 3, end: 4), try note(2, path: "a.go", start: 9, end: 9),
            try note(3, path: "b.go", start: 1, end: 1), try note(4, path: "a.go", start: 1, end: 1, kind: "chapter")
        ]
        let zones = ReviewPresentation.noteZones(notes, path: "a.go", placements: [
            1: .init(startLine: 5, endLine: 6), 3: .init(startLine: 1, endLine: 1)
        ])
        XCTAssertEqual(zones, [.init(startLine: 5, endLine: 6, text: "note 1")], "moved lines; unplaced, other file and chapter rows have no zone")
    }

    func testOverviewLines() throws {
        let ready = try overview("""
        {"summary":"\\n  First line.\\nSecond.","coverage":[],"out_of_scope":[],"chapters":[],
         "risk":[{"path":"a","level":"high","why":""},{"path":"b","level":"medium","why":""},{"path":"c","level":"low","why":""},
                 {"path":"d","level":"high","why":""}]}
        """.replacingOccurrences(of: "out_of_scope", with: "outOfScope"))
        XCTAssertEqual(ReviewPresentation.firstLine(ready.summary), "First line.")
        XCTAssertEqual(ReviewPresentation.riskLine(ready), "2 high · 1 medium risk")
        XCTAssertEqual(ReviewPresentation.sizeLine(changedLines: 120, minutes: 8), "120 changed lines · about 8 min")
        let calm = try overview(#"{"summary":"s"}"#)
        XCTAssertEqual(ReviewPresentation.riskLine(calm), "")
    }

    func testCoveragePathAcceptsPathOrPathWithLines() {
        let files = [ReviewDiffFile(path: "pkg/a.go", additions: 1, deletions: 0)]
        XCTAssertEqual(ReviewPresentation.coveragePath("pkg/a.go", files: files), "pkg/a.go")
        XCTAssertEqual(ReviewPresentation.coveragePath("pkg/a.go:10-12", files: files), "pkg/a.go")
        XCTAssertNil(ReviewPresentation.coveragePath("pkg/gone.go", files: files))
    }

    func testWalkthroughMarksNotesThatLostTheirPlace() throws {
        let files = [ReviewDiffFile(path: "a.go", additions: 1, deletions: 0)]
        let notes = [
            try note(1, path: "a.go", start: 3, end: 3), try note(2, path: "a.go", start: 8, end: 9),
            try note(3, path: "gone.go", start: 1, end: 2), try note(4, path: "a.go", start: 1, end: 1, kind: "chapter")
        ]
        let rows = ReviewPresentation.walkthrough(notes, files: files, selectedPath: "a.go", placements: [1: .init(startLine: 4, endLine: 4)])
        XCTAssertEqual(rows.map(\.place), ["a.go:4", "a.go:8–9", "gone.go:1–2"])
        XCTAssertEqual(rows.map(\.placed), [true, false, false])
    }

    func testLessonsEmptyTextBeforeAndAfterASearch() {
        typealias Pres = ReviewPresentation
        XCTAssertEqual(Pres.lessonsEmptyText(searched: false, finding: false, count: 0, failed: false),
                       "No stored proposals. Find Repeats looks for comments you keep repeating.")
        XCTAssertEqual(Pres.lessonsEmptyText(searched: true, finding: false, count: 0, failed: false),
                       "No repeated comments found in the last 20 rounds.")
        XCTAssertNil(Pres.lessonsEmptyText(searched: true, finding: true, count: 0, failed: false), "searching")
        XCTAssertNil(Pres.lessonsEmptyText(searched: false, finding: false, count: 2, failed: false), "stored proposals show")
        XCTAssertNil(Pres.lessonsEmptyText(searched: true, finding: false, count: 0, failed: true), "the error shows instead")
    }

    func testUndoMessageIsHonouredOnlyForAShownHunkWithAWellFormedID() {
        let shown: [MonacoDiffView.Payload.Hunk] = [
            .init(id: "0123456789abcdef", newStart: 1, canUndo: true, reason: ""),
            .init(id: "fedcba9876543210", newStart: 5, canUndo: false, reason: "Round already sent")
        ]
        typealias Coordinator = MonacoDiffView.Coordinator
        XCTAssertEqual(Coordinator.undoTarget("0123456789abcdef", shown: shown), "0123456789abcdef")
        XCTAssertNil(Coordinator.undoTarget("fedcba9876543210", shown: shown), "a disabled hunk")
        XCTAssertNil(Coordinator.undoTarget("aaaaaaaaaaaaaaaa", shown: shown), "not in the shown file")
        XCTAssertNil(Coordinator.undoTarget("0123456789ABCDEF", shown: shown), "uppercase is not a hunk id")
        XCTAssertNil(Coordinator.undoTarget("0123456789abcde", shown: shown), "too short")
        XCTAssertNil(Coordinator.undoTarget(["0123456789abcdef"], shown: shown), "not a string")
        XCTAssertNil(Coordinator.undoTarget(nil, shown: shown))
    }

    // MARK: - Branch review pane (board #712)

    func testEmptyRoundShowsOneEmptyStateAndNoToolbar() async throws {
        let f = try await fixture([])
        XCTAssertEqual(f.model.load, .ready)
        let onMain = WorkbenchGitStatus(branch: "main", head: "b1")
        let pane = ReviewChangesPaneView(model: f.model, identity: f.identity(place: .main, mainStatus: onMain))
        let all = try texts(pane)
        XCTAssertEqual(all.filter { $0 == "Nothing to review" }.count, 1, "\(all)")
        XCTAssertTrue(all.contains("No uncommitted edits in the main folder."), "\(all)")
        XCTAssertFalse(all.contains { $0.hasPrefix("Request changes") }, "no toolbar on an empty round: \(all)")
        XCTAssertFalse(all.contains("Files"), "no file column on an empty round: \(all)")
    }

    func testIdentityBarNamesSessionBranchAndPlace() async throws {
        let f = try await fixture([.init(path: "a.go")])
        let place = SessionPlace.worktree(name: "x", root: URL(fileURLWithPath: "/tmp/acme-x"),
                                          status: WorkbenchGitStatus(branch: "feature/x", dirty: true, changes: 2))
        let all = try texts(ReviewIdentityBar(identity: f.identity(place: place), model: f.model)).joined(separator: " | ")
        for part in ["Fix the record capsule overlap", "feature/x", "main", "worktree x", "2 uncommitted", "Round 2 · open"] {
            XCTAssertTrue(all.contains(part), "\(part) missing from \(all)")
        }
    }

    func testForLineFoldsExtraTargets() throws {
        let items = [
            ReviewContextItem(targetId: 128, text: "Capsule covers the controls", intent: "intent A"),
            ReviewContextItem(targetId: 131, text: "Move the capsule", intent: "intent B"),
            ReviewContextItem(targetId: 133, text: "Corner in Settings", intent: "intent C")
        ]
        var expanded = false
        let binding = Binding(get: { expanded }, set: { expanded = $0 })
        let folded = ReviewForLine(items: items, alwaysOpen: false, expanded: binding)
        XCTAssertNoThrow(try folded.inspect().find(text: "#128"))
        XCTAssertThrowsError(try folded.inspect().find(text: "intent B"), "the cards are folded")
        try folded.inspect().find(button: "+2 more").tap()
        XCTAssertTrue(expanded)
        let open = ReviewForLine(items: items, alwaysOpen: false, expanded: binding)
        XCTAssertNoThrow(try open.inspect().find(text: "intent B"))
        XCTAssertNoThrow(try open.inspect().find(text: "Corner in Settings"))
    }

    func testSentRoundOffersStartNextRound() async throws {
        let f = try await fixture([.init(path: "a.go")], status: "sent")
        var refreshed = false
        let toolbar = ReviewToolbar(model: f.model, inline: .constant(false)) { refreshed = true }
        try toolbar.inspect().find(button: "Start next round").tap()
        XCTAssertTrue(refreshed)
        XCTAssertThrowsError(try toolbar.inspect().find(text: "Request changes (0)"))
        XCTAssertThrowsError(try toolbar.inspect().find(button: "Approve"))
        XCTAssertFalse(ReviewToolbar.canApprove(f.model), "a closed round takes no verdict")
    }

    // MARK: - Approve (#964)

    func testOpenRoundWithDraftsOffersRequestChangesAndBlocksApprove() async throws {
        let f = try await fixture([.init(path: "a.go")], drafts: 2)
        let toolbar = ReviewToolbar(model: f.model, inline: .constant(false)) {}
        XCTAssertNoThrow(try toolbar.inspect().find(button: "Request changes (2)"))
        XCTAssertTrue(try toolbar.inspect().find(button: "Approve").isDisabled())
        XCTAssertFalse(ReviewToolbar.canApprove(f.model))
        XCTAssertEqual(f.model.approvalBlocker, "Send or delete the 2 drafts first")
        XCTAssertEqual(ReviewToolbar.prominentVerdict(f.model), .requestChanges)
    }

    func testWithoutDraftsApproveIsTheProminentVerdict() async throws {
        let f = try await fixture([.init(path: "a.go")])
        XCTAssertEqual(ReviewToolbar.prominentVerdict(f.model), .approve)
    }

    func testOpenRoundWithoutDraftsCanApprove() async throws {
        let f = try await fixture([.init(path: "a.go")])
        XCTAssertTrue(ReviewToolbar.canApprove(f.model))
        let toolbar = ReviewToolbar(model: f.model, inline: .constant(false)) {}
        XCTAssertFalse(try toolbar.inspect().find(button: "Approve").isDisabled())
    }

    func testApprovePopoverTextAndButton() async throws {
        let f = try await fixture([.init(path: "a.go"), .init(path: "b.go")])
        let popover = ReviewApprovePopover(model: f.model, branch: "feature/x") {}
        let all = try texts(popover)
        XCTAssertTrue(all.contains("Approve feature/x?"), "\(all)")
        XCTAssertTrue(all.contains { $0.contains("finish_session") }, "\(all)")
        XCTAssertNoThrow(try popover.inspect().find(button: "Approve"))
        XCTAssertNoThrow(try popover.inspect().find(button: "Cancel"))
    }

    func testApprovePresentation() {
        XCTAssertEqual(ReviewApprovePresentation.title(branch: ""), "Approve this branch?")
        XCTAssertEqual(ReviewApprovePresentation.buttonTitle(openEarlier: 0), "Approve")
        XCTAssertEqual(ReviewApprovePresentation.buttonTitle(openEarlier: 3), "Resolve 3 and approve")
        XCTAssertEqual(ReviewApprovePresentation.outcomeText("approved"), "Approved")
        XCTAssertEqual(ReviewApprovePresentation.outcomeText("changes"), "Changes requested")
        XCTAssertNil(ReviewApprovePresentation.outcomeText(""))
        XCTAssertTrue(ReviewApprovePresentation.delivery(.submitted).reached)
        XCTAssertTrue(ReviewApprovePresentation.delivery(.typed).reached)
        for undelivered: SessionLineDelivery.Delivery? in [.held, .noSession, nil] {
            XCTAssertEqual(ReviewApprovePresentation.delivery(undelivered).text, "the agent will see it in its next brief")
            XCTAssertFalse(ReviewApprovePresentation.delivery(undelivered).reached)
        }
        // P25: the channel did not confirm the round's line.
        XCTAssertEqual(ReviewApprovePresentation.delivery(.unknown).text,
                       "May not have reached the session. The review is saved.")
        XCTAssertFalse(ReviewApprovePresentation.delivery(.unknown).reached)
    }

    func testApproveWarningsCountUnviewedLines() async throws {
        let f = try await fixture([.init(path: "a.go", additions: 10, deletions: 2), .init(path: "b.go", additions: 3, deletions: 0)])
        let warnings = ReviewApprovePresentation.warnings(f.model)
        XCTAssertEqual(warnings.count, 1, "\(warnings)")
        XCTAssertTrue(warnings.first?.hasPrefix("Not viewed:") == true, "\(warnings)")
        XCTAssertTrue(warnings.first?.contains("15 lines") == true, "\(warnings)")
        try await f.model.toggleViewed("a.go")
        try await f.model.toggleViewed("b.go")
        XCTAssertEqual(ReviewApprovePresentation.warnings(f.model), [])
    }

    func testFileHeaderViewedTogglesTheMark() async throws {
        let f = try await fixture([.init(path: "a.go"), .init(path: "b.go")])
        let file = try XCTUnwrap(f.model.files.first)
        XCTAssertFalse(f.model.isViewed("a.go"))
        try ReviewFileHeader(model: f.model, file: file).inspect().find(ViewType.Toggle.self).tap()
        for _ in 0..<200 where !f.model.isViewed("a.go") { try await Task.sleep(nanoseconds: 10_000_000) }
        XCTAssertTrue(f.model.isViewed("a.go"))
    }

    func testBranchLineSizeIsTheWholeDiffInTheSinceView() async throws {
        let all: [ReviewFixture.File] = [.init(path: "a.go", additions: 10, deletions: 2),
                                         .init(path: "b.go", additions: 5, deletions: 1)]
        let f = try await fixture(all, since: [all[0]])
        XCTAssertEqual(f.model.view, .sinceLastRound)
        XCTAssertEqual(f.model.files.count, 1, "the Since view shows fewer files")
        let place = SessionPlace.worktree(name: "x", root: URL(fileURLWithPath: "/tmp/acme-x"),
                                          status: WorkbenchGitStatus(branch: "feature/x"))
        let all1 = try texts(ReviewIdentityBar(identity: f.identity(place: place), model: f.model))
        XCTAssertTrue(all1.contains("2 files · +15 −3"), "\(all1)")
    }

    func testSinceViewWithNothingNewSaysSo() async throws {
        let f = try await fixture([.init(path: "a.go")], since: [])
        XCTAssertTrue(f.model.hasChanges)
        XCTAssertEqual(ReviewChangesPaneView.noFileText(f.model), "Nothing new since round 1")
        let column = try texts(ReviewFileListView(model: f.model))
        XCTAssertTrue(column.contains("Nothing new since round 1"), "\(column)")
        XCTAssertFalse(column.contains("No changes"), "\(column)")
        await f.model.setView(.all)
        f.model.selectedPath = nil
        XCTAssertEqual(ReviewChangesPaneView.noFileText(f.model), "Pick a file")
    }

    /// #1945: a turn ending in the spec review loop refreshes the pane, as
    /// the `.stopped` it read before did; a turn-over → turn-over move does not.
    func testSpecReviewEndsTheTurn() {
        XCTAssertTrue(ReviewChangesPaneView.endsTurn(from: .working, to: .specReview))
        XCTAssertTrue(ReviewChangesPaneView.endsTurn(from: .working, to: .stopped))
        XCTAssertFalse(ReviewChangesPaneView.endsTurn(from: .specReview, to: .waitingOnAsk))
        XCTAssertFalse(ReviewChangesPaneView.endsTurn(from: .finished, to: .stopped))
        XCTAssertFalse(ReviewChangesPaneView.endsTurn(from: .specReview, to: .working))
        XCTAssertFalse(ReviewChangesPaneView.endsTurn(from: .working, to: nil))
    }

    func testSentEmptyRoundOffersOnlyStartNextRound() async throws {
        let f = try await fixture([], status: "sent")
        let onMain = WorkbenchGitStatus(branch: "main", head: "b1")
        let pane = ReviewChangesPaneView(model: f.model, identity: f.identity(place: .main, mainStatus: onMain))
        XCTAssertNoThrow(try pane.inspect().find(button: "Start next round"))
        let empty = try pane.inspect().find(ViewType.ContentUnavailableView.self)
        XCTAssertNoThrow(try empty.find(text: "Nothing to review"))
        XCTAssertThrowsError(try empty.find(button: "Refresh"), "the empty state's Refresh duplicates Start next round")
    }

    func testDeepStepsOfferTheirNextStep() async throws {
        func nextButtons(phase: String) async throws -> [String] {
            let f = try ReviewFixture(files: [.init(path: "a.go")], mode: "deep", phase: phase)
            fixtures.append(f)
            await f.open()
            let buttons = try ReviewNextStepButton(model: f.model).inspect().findAll(ViewType.Button.self)
            return try buttons.map { try $0.labelView().text().string() }
        }
        let meaning = try await nextButtons(phase: "meaning")
        XCTAssertEqual(meaning, ["Next: Chapters →"])
        let chapters = try await nextButtons(phase: "chapters")
        XCTAssertEqual(chapters, ["Next: Wrap-up →"])
        let wrapup = try await nextButtons(phase: "wrapup")
        XCTAssertEqual(wrapup, [], "Wrap-up's Send is the toolbar's")
    }
}
