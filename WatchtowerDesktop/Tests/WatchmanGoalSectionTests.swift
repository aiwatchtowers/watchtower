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
        WatchmanGoalSection(row: row, several: false, editing: editing) { _ in true }
    }

    /// Built before the goal is read: no field. Once the goal is in, the
    /// field shows it.
    func testFieldShowsTheGoalOnceRead() throws {
        XCTAssertThrowsError(try section(WatchmanEditingData()).inspect().find(ViewType.TextEditor.self))
        let filled = WatchmanEditingData(goals: [1: "Finish the ticket."])
        XCTAssertEqual(try section(filled).inspect().find(ViewType.TextEditor.self).input(), "Finish the ticket.")
    }

    func testDraftFollowsTheStoredGoalUntilEdited() {
        var draft = WatchmanGoalDraft(workbench: 1)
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
        var draft = WatchmanGoalDraft(workbench: 1)
        draft.edit(long, stored: "")
        XCTAssertEqual(draft.text(stored: ""), long, "a failed save keeps the draft")
        draft.reset()
        XCTAssertEqual(draft.text(stored: clipped), clipped)
    }

    /// #2727 §6: Save is a compare-and-set on the goal the owner started
    /// typing over, not on whatever a later read stored.
    func testSaveCarriesTheLoadedGoal() {
        var draft = WatchmanGoalDraft(workbench: 1)
        XCTAssertEqual(draft.save(stored: nil), WatchmanGoalSave(workbench: 1, loaded: "", text: ""))
        XCTAssertEqual(draft.save(stored: "the goal"), WatchmanGoalSave(workbench: 1, loaded: "the goal", text: "the goal"),
                       "nothing typed: the shown goal is the base")
        draft.edit("my draft", stored: "the goal")
        XCTAssertEqual(draft.save(stored: "the goal\n\nFrom workbench tools:\nmerged"),
                       WatchmanGoalSave(workbench: 1, loaded: "the goal", text: "my draft"),
                       "a goal a merge wrote after the edit started is not the base")
        draft.edit("my draft, longer", stored: "a newer read")
        XCTAssertEqual(draft.save(stored: "a newer read").loaded, "the goal", "further typing keeps the first base")
        draft.reset()
        draft.edit("typed over none", stored: nil)
        XCTAssertEqual(draft.save(stored: "inserted meanwhile"), WatchmanGoalSave(workbench: 1, loaded: "", text: "typed over none"))
    }

    /// #2727 §6, the Save wiring: Save sends the draft's own workbench —
    /// the one the field was opened for — with the goal it loaded. The body
    /// reads and saves by `draft.workbench`, so a selection that hands the
    /// view another row cannot redirect a Save.
    func testSaveButtonSavesToTheWorkbenchTheFieldWasOpenedFor() async throws {
        let (requests, sink) = AsyncStream<WatchmanGoalSave>.makeStream()
        let editing = WatchmanEditingData(goals: [1: "goal of 1", 2: "goal of 2"])
        let section = WatchmanGoalSection(row: row, several: true, editing: editing) { sink.yield($0); return true }
        try section.inspect().find(button: "Save").tap()
        var next = requests.makeAsyncIterator()
        let request = await next.next()
        XCTAssertEqual(request, WatchmanGoalSave(workbench: 1, loaded: "goal of 1", text: "goal of 1"))

        var draft = WatchmanGoalDraft(workbench: 1)
        draft.edit("typed for 1", stored: "goal of 1")
        XCTAssertEqual(draft.save(stored: editing.goals[2]).workbench, 1, "the draft keeps its workbench")
    }

    /// A Save that wrote nothing shows its banner above the field and the
    /// field keeps the typed text; Reload only for a changed goal.
    func testRefusalShowsItsBanner() throws {
        var changed = WatchmanEditingData(goals: [1: "the goal"])
        changed.goalRefusals[1] = .changed
        let banner = try section(changed).inspect().find(WriteErrorBanner.self)
        XCTAssertEqual(try banner.find(ViewType.Text.self).string(), WatchmanSettingsCopy.goalChanged)
        XCTAssertNoThrow(try banner.find(button: "Reload"))

        var gone = WatchmanEditingData(goals: [1: "the goal"])
        gone.goalRefusals[1] = .benchGone
        let goneBanner = try section(gone).inspect().find(WriteErrorBanner.self)
        XCTAssertEqual(try goneBanner.find(ViewType.Text.self).string(),
                       "This workbench was merged or deleted — the goal was not saved")
        XCTAssertThrowsError(try goneBanner.find(button: "Reload"), "nothing to reload")
        XCTAssertThrowsError(try section(WatchmanEditingData(goals: [1: "the goal"])).inspect().find(WriteErrorBanner.self))
    }
}
