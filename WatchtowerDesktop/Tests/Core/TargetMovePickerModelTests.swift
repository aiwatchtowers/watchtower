import XCTest
import GRDB
import WatchtowerTestSupport
@testable import WatchtowerCore

/// The Targets tab's Move to… sheet as a value: the tree it offers, its
/// search and Show closed, and what Return picks.
final class TargetMovePickerModelTests: XCTestCase {
    private typealias Candidate = TargetMovePickerModel.Candidate

    /// Team ─ Hiring ─ Offer letter ─ Draft; Team ─ Budget (done);
    /// Personal; Archive (dismissed) ─ Taxes.
    private let tree: [Candidate] = [
        Candidate(id: 1, text: "Team", parentID: nil, status: "in_progress"),
        Candidate(id: 2, text: "Hiring", parentID: 1, status: "todo"),
        Candidate(id: 3, text: "Offer letter", parentID: 2, status: "todo"),
        Candidate(id: 4, text: "Draft", parentID: 3, status: "todo"),
        Candidate(id: 5, text: "Budget", parentID: 1, status: "done"),
        Candidate(id: 6, text: "Personal", parentID: nil, status: "todo"),
        Candidate(id: 7, text: "Archive", parentID: nil, status: "dismissed"),
        Candidate(id: 8, text: "Taxes", parentID: 7, status: "todo")
    ]

    private func ids(_ model: TargetMovePickerModel) -> [Int] { model.rows.map(\.id) }

    func testExcludesTheTargetAndItsDescendants() {
        let model = TargetMovePickerModel(moving: 3, candidates: tree)
        XCTAssertFalse(ids(model).contains(3), "the target itself")
        XCTAssertFalse(ids(model).contains(4), "its sub-target")
        XCTAssertEqual(ids(model), [1, 2, 6, 7, 8])
    }

    func testRowsAreTheTreeDepthFirstWithDepth() {
        let model = TargetMovePickerModel(moving: 6, candidates: tree)
        XCTAssertEqual(model.rows.map(\.depth), [0, 1, 2, 3, 0, 1])
        XCTAssertEqual(ids(model), [1, 2, 3, 4, 7, 8])
    }

    func testAnOrphanOrAWorkbenchParentIsARoot() {
        let model = TargetMovePickerModel(moving: 1, candidates: [
            Candidate(id: 1, text: "Moving", parentID: nil, status: "todo"),
            Candidate(id: 2, text: "Orphan", parentID: 99, status: "todo")
        ])
        XCTAssertEqual(model.rows.map(\.depth), [0])
        XCTAssertEqual(ids(model), [2])
    }

    func testSearchFiltersByTitleCaseInsensitivelyAndKeepsAncestors() {
        var model = TargetMovePickerModel(moving: 6, candidates: tree)
        model.query = "  oFFer "
        XCTAssertEqual(ids(model), [1, 2, 3])
        XCTAssertEqual(model.rows.map(\.isMatch), [false, false, true])
        XCTAssertEqual(model.rows.map(\.depth), [0, 1, 2])
    }

    func testSearchDoesNotShowDescendantsOfAMatch() {
        var model = TargetMovePickerModel(moving: 6, candidates: tree)
        model.query = "hir"
        XCTAssertEqual(ids(model), [1, 2])
    }

    func testSearchWithNoMatchIsEmpty() {
        var model = TargetMovePickerModel(moving: 6, candidates: tree)
        model.query = "zzz"
        XCTAssertEqual(model.rows, [])
    }

    func testShowClosedOffHidesDoneAndDismissed() {
        let model = TargetMovePickerModel(moving: 6, candidates: tree)
        XCTAssertFalse(model.showClosed)
        XCTAssertFalse(ids(model).contains(5), "a done leaf is hidden")
        // A dismissed folder with an open sub-target stays as its context,
        // dimmed and not pickable.
        let archive = model.rows.first { $0.id == 7 }
        XCTAssertEqual(archive?.isClosed, true)
        XCTAssertEqual(archive?.isPickable, false)
        XCTAssertEqual(model.rows.first { $0.id == 8 }?.isPickable, true)
    }

    func testAClosedMatchIsHiddenWithShowClosedOffUnlessItIsContext() {
        var model = TargetMovePickerModel(moving: 6, candidates: tree)
        model.query = "budget"
        XCTAssertEqual(model.rows, [], "a done match alone is hidden")
        model.query = "tax"
        XCTAssertEqual(ids(model), [7, 8], "a dismissed folder of an open match stays as context")
        XCTAssertEqual(model.rows.first?.isPickable, false)
        model.showClosed = true
        model.query = "budget"
        XCTAssertEqual(ids(model), [1, 5])
    }

    func testTypingSelectsTheFirstPickableMatch() {
        var model = TargetMovePickerModel(moving: 3, candidates: tree)
        model.query = "a"
        // Team (context, a match) is the first pickable match; Archive is not pickable.
        XCTAssertEqual(model.selection, 1)
        model.query = "tax"
        XCTAssertEqual(model.selection, 8, "Taxes, the only match")
        XCTAssertEqual(model.submit(), 8, "type, then Return picks")
        model.query = "hir"
        XCTAssertNil(model.selection, "Hiring is the current parent, not pickable")
        model.query = "zzz"
        XCTAssertNil(model.selection)
        model.selection = 6
        model.query = ""
        XCTAssertEqual(model.selection, 6, "clearing the search keeps the selection")
    }

    func testShowClosedOnOffersClosedTargetsDimmed() {
        var model = TargetMovePickerModel(moving: 6, candidates: tree)
        model.showClosed = true
        XCTAssertEqual(ids(model), [1, 2, 3, 4, 5, 7, 8])
        let budget = model.rows.first { $0.id == 5 }
        XCTAssertEqual(budget?.isClosed, true)
        XCTAssertEqual(budget?.isPickable, true, "a closed target is a valid folder")
    }

    func testTheCurrentParentIsShownButNotPickable() {
        var model = TargetMovePickerModel(moving: 3, candidates: tree)
        let parent = model.rows.first { $0.id == 2 }
        XCTAssertEqual(parent?.isCurrentParent, true)
        XCTAssertEqual(parent?.isPickable, false)
        model.selection = 2
        XCTAssertNil(model.submit())
    }

    func testSubmitReturnsTheSelection() {
        var model = TargetMovePickerModel(moving: 3, candidates: tree)
        XCTAssertNil(model.submit(), "nothing selected")
        model.selection = 6
        XCTAssertEqual(model.submit(), 6)
    }

    func testSubmitRefusesASelectionNoLongerListed() {
        var model = TargetMovePickerModel(moving: 3, candidates: tree)
        model.query = "team"
        model.selection = 6
        XCTAssertNil(model.submit(), "the selection is filtered out")
        model.selection = 4
        XCTAssertNil(model.submit(), "a descendant is never offered")
    }

    func testMoveSelectionStepsOverPickableRows() {
        var model = TargetMovePickerModel(moving: 6, candidates: tree)
        model.moveSelection(by: 1)
        XCTAssertEqual(model.selection, 1, "the first row")
        model.moveSelection(by: 3)
        XCTAssertEqual(model.selection, 4)
        model.moveSelection(by: 1)
        XCTAssertEqual(model.selection, 8, "Archive is context only")
        model.moveSelection(by: 1)
        XCTAssertEqual(model.selection, 8, "stays on the last row")
        model.moveSelection(by: -1)
        XCTAssertEqual(model.selection, 4)
    }

    func testTitleNamesTheTarget() {
        let model = TargetMovePickerModel(moving: 3, candidates: tree)
        XCTAssertEqual(model.title, "Move \u{201C}Offer letter\u{201D} to…")
    }

    func testCandidatesAreThePersonalTargetsInListOrder() throws {
        let queue = try TestDatabase.create()
        let candidates = try queue.write { db -> [Candidate] in
            try db.execute(sql: "INSERT INTO projects (id, name, folder_path) VALUES (1, 'acme', '/tmp/acme-board')")
            try db.execute(sql: """
                INSERT INTO targets (id, text, level, status, priority, period_start, period_end, source_type, parent_id, project_id, created_at)
                VALUES (1, 'Week task', 'week', 'todo', 'medium', '2026-12-14', '2026-12-20', 'manual', NULL, NULL, '2026-12-15T10:00:00Z'),
                       (2, 'Quarter goal', 'quarter', 'done', 'medium', '2026-10-01', '2026-12-31', 'manual', NULL, NULL, '2026-12-01T10:00:00Z'),
                       (3, 'Under goal', 'week', 'todo', 'medium', '2026-12-14', '2026-12-20', 'manual', 2, NULL, '2026-12-14T10:00:00Z'),
                       (4, 'Board card', 'custom', 'todo', 'medium', '2026-12-14', '2026-12-20', 'chat', NULL, 1, '2026-12-14T10:00:00Z')
                """)
            return try TargetQueries.fetchMoveCandidates(db)
        }
        XCTAssertEqual(candidates, [
            Candidate(id: 2, text: "Quarter goal", parentID: nil, status: "done"),
            Candidate(id: 1, text: "Week task", parentID: nil, status: "todo"),
            Candidate(id: 3, text: "Under goal", parentID: 2, status: "todo")
        ])
    }
}
