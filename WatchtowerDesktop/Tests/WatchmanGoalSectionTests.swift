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

    private func section(_ editing: WatchmanEditingData, refusal: WatchmanGoalRefusal? = nil) -> WatchmanGoalSection {
        WatchmanGoalSection(workbench: row.workbench, editing: editing, save: { _ in .saved }, refusal: refusal)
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
        let section = WatchmanGoalSection(workbench: row.workbench, editing: editing) { sink.yield($0); return .saved }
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
        let editing = WatchmanEditingData(goals: [1: "the goal"])
        let banner = try section(editing, refusal: .changed).inspect().find(WriteErrorBanner.self)
        XCTAssertEqual(try banner.find(ViewType.Text.self).string(), WatchmanSettingsCopy.goalChanged)
        XCTAssertNoThrow(try banner.find(button: "Reload"))

        let goneBanner = try section(editing, refusal: .benchGone).inspect().find(WriteErrorBanner.self)
        XCTAssertEqual(try goneBanner.find(ViewType.Text.self).string(),
                       "This workbench was merged or deleted — the goal was not saved")
        XCTAssertThrowsError(try goneBanner.find(button: "Reload"), "nothing to reload")
        for refusal in [WatchmanGoalRefusal.tooLarge, .containsNUL] {
            let refused = try section(editing, refusal: refusal).inspect().find(WriteErrorBanner.self)
            XCTAssertEqual(try refused.find(ViewType.Text.self).string(), refusal.message)
            XCTAssertThrowsError(try refused.find(button: "Reload"))
        }
        XCTAssertThrowsError(try section(editing).inspect().find(WriteErrorBanner.self))
    }

    /// #2727 fix round 1: the refusal lives with the draft whose Save it
    /// refused — kept with its text, dropped by a Save or Reload — so a
    /// field opened afresh (Settings left and reopened) starts without a
    /// banner over the database's goal.
    func testRefusalLivesWithTheDraft() {
        var draft = WatchmanGoalDraft(workbench: 1)
        draft.edit("my edit", stored: "the goal")
        draft.apply(.refused(.changed))
        XCTAssertEqual(draft.refusal, .changed)
        XCTAssertEqual(draft.text(stored: "the merged goal"), "my edit", "the typed text is kept below")
        draft.apply(.failed)
        XCTAssertNil(draft.refusal, "a failed write shows its line instead")
        draft.apply(.refused(.changed))
        draft.reset()
        XCTAssertNil(draft.refusal, "Reload drops the banner with the draft")
        draft.edit("again", stored: "the merged goal")
        draft.apply(.refused(.tooLarge))
        draft.apply(.saved)
        XCTAssertNil(draft.refusal)
        XCTAssertEqual(draft.text(stored: "x"), "x")

        XCTAssertNil(WatchmanGoalDraft(workbench: 1).refusal, "a fresh field has no banner")
    }

    @MainActor
    private final class HeldDraft {
        var draft: WatchmanGoalDraft
        init(_ draft: WatchmanGoalDraft) { self.draft = draft }
    }

    /// Reload failed under the banner: Retry finishes it, so the field shows
    /// the goal it read. A Retry with no banner on screen keeps the text.
    func testRetryAfterAFailedReloadDropsTheRefusedDraft() async {
        var draft = WatchmanGoalDraft(workbench: 1)
        draft.edit("my edit", stored: "the goal")
        let typed = draft
        draft.apply(.refused(.changed))
        let refused = draft
        let held = HeldDraft(draft)
        let field = Binding(get: { held.draft }, set: { held.draft = $0 })

        let failed = await WatchmanGoalSection.reload(field, stored: "the goal") { _ in false }
        XCTAssertFalse(failed)
        XCTAssertEqual(held.draft, refused)
        let retried = await WatchmanGoalSection.reload(field, stored: "the goal") { $0 == 1 }
        XCTAssertTrue(retried)
        XCTAssertEqual(held.draft, WatchmanGoalDraft(workbench: 1))

        held.draft = refused
        _ = await WatchmanGoalSection.reload(field, stored: nil) { _ in true }
        XCTAssertEqual(held.draft, refused, "the banner was not on screen")
        held.draft = typed
        _ = await WatchmanGoalSection.reload(field, stored: "the goal") { _ in true }
        XCTAssertEqual(held.draft, typed, "nothing was refused")
    }

    /// While the goal reloads (its slot in `saving`) the field and Save are
    /// disabled, so nothing is typed that the reload's reset would drop.
    func testFieldAndSaveAreDisabledWhileTheGoalReloads() throws {
        var editing = WatchmanEditingData(goals: [1: "the goal"])
        editing.saving.insert(.goal(workbench: 1))
        let inspected = try section(editing, refusal: .changed).inspect()
        XCTAssertTrue(try inspected.find(ViewType.TextEditor.self).isDisabled())
        XCTAssertTrue(try inspected.find(button: "Save").isDisabled())
    }
}
