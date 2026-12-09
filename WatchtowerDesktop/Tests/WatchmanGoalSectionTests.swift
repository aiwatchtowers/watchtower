import DesignKit
import SwiftUI
import ViewInspector
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// The Goal field (#2707): it shows the stored goal when it arrives after
/// the section was built, never overwrites the owner's draft, and after a
/// save shows the goal as Go stored it.
@MainActor
final class WatchmanGoalSectionTests: XCTestCase {
    private var row: WatchmanWorkbenchStatus {
        WatchmanStatusFixtures.status(WatchmanStatusFixtures.results).workbenches[0]
    }

    private func section(_ editing: WatchmanEditingData) -> WatchmanGoalSection {
        WatchmanGoalSection(row: row, several: false, editing: editing) { _, _ in true }
    }

    /// Built before the goal is read: no field. Once the goal is in, the
    /// field shows it.
    func testFieldShowsTheGoalOnceRead() throws {
        XCTAssertThrowsError(try section(WatchmanEditingData()).inspect().find(ViewType.TextEditor.self))
        let filled = WatchmanEditingData(goals: [1: "Finish the ticket."])
        XCTAssertEqual(try section(filled).inspect().find(ViewType.TextEditor.self).input(), "Finish the ticket.")
    }

    func testDraftFollowsTheStoredGoalUntilEdited() {
        var draft = WatchmanGoalDraft()
        XCTAssertEqual(draft.text(stored: nil), "")
        XCTAssertEqual(draft.text(stored: "read later"), "read later", "a goal read after the field appeared")

        // Setting the shown text is no edit; it keeps following the goal.
        draft.edit("read later", stored: "read later")
        XCTAssertEqual(draft.text(stored: "read again"), "read again")

        draft.edit("my draft", stored: "read again")
        XCTAssertEqual(draft.text(stored: "a newer read"), "my draft", "a read never overwrites the draft")
    }

    /// A save shows what Go stored (an over-long goal clipped); a failed
    /// save keeps the draft.
    func testSaveShowsTheStoredGoal() {
        let long = String(repeating: "g", count: 2500)
        let clipped = String(repeating: "g", count: 2000)
        var draft = WatchmanGoalDraft()
        draft.edit(long, stored: "")
        XCTAssertEqual(draft.text(stored: ""), long, "a failed save keeps the draft")
        draft.saved()
        XCTAssertEqual(draft.text(stored: clipped), clipped)
    }
}
