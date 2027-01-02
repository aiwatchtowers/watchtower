import Foundation
import XCTest
@testable import WatchtowerSync
@testable import WatchtowerKit

@MainActor
final class WatchmanSessionViewModelTests: XCTestCase {
    private typealias Phone = WatchmanSessionTestPhone

    // MARK: - Which screen

    func testArmedOpensWatchmanView() {
        let phone = Phone()
        phone.model.receive(record: Phone.record(armed: true, revision: 3))
        XCTAssertEqual(phone.model.screen, .watchman)
        XCTAssertTrue(phone.model.showsWatchmanButton)
        XCTAssertTrue(phone.model.canTakeBack)
        XCTAssertFalse(phone.model.canHandOver)
    }

    /// One goal shows one Watchman view: its other sessions open as themselves, still Watchman's. Without an umbrella (the
    /// umbrella itself, or an older tower) the same record is the Watchman view.
    func testASessionUnderAnUmbrellaOpensAsItself() {
        for (umbrella, screen) in [(Int64(0), WatchmanSessionViewModel.Screen.watchman), (400, .workchat)] {
            let phone = Phone()
            phone.model.receive(record: Phone.record(armed: true, armedSessionID: 400, umbrellaSessionID: umbrella, revision: 3))
            XCTAssertEqual(phone.model.screen, screen, "umbrella \(umbrella)")
            XCTAssertTrue(phone.model.showsWatchmanButton, "umbrella \(umbrella)")
            XCTAssertFalse(phone.model.canHandOver, "umbrella \(umbrella)")
        }
    }

    func testUnarmedKeepsWorkchat() {
        let phone = Phone()
        phone.model.receive(record: Phone.record(revision: 3))
        XCTAssertEqual(phone.model.screen, .workchat)
        XCTAssertFalse(phone.model.showsWatchmanButton)
        XCTAssertTrue(phone.model.canHandOver)
    }

    /// The Mac's rule (`TerminalSession.Kind.canBeHandedToWatchman`): only an agent the registry says Watchman takes.
    func testOnlyAnAgentWatchmanTakesIsOffered() throws {
        let phone = Phone()
        phone.model.receive(record: Phone.record(revision: 3))
        for (agent, offered) in [("claude_code", true), ("codex_cli", true), ("opencode", true), ("copilot", true), ("newer", false), ("", false)] {
            phone.model.receive(agent: .init(rawValue: agent))
            XCTAssertEqual(phone.model.canHandOver, offered, agent)
            phone.model.openHandOver(targetText: "Export")
            XCTAssertEqual(phone.model.form != nil, offered, agent)
            phone.model.closeForm()
        }
        phone.model.receive(agent: nil)
        XCTAssertFalse(phone.model.canHandOver, "its record is not here yet")
    }

    /// An agent it cannot take now may be held already (an older tower): that stays in sight, with Take back.
    func testAHeldSessionShowsWhateverItsAgent() {
        let phone = Phone()
        phone.model.receive(agent: .init(rawValue: "newer"))
        phone.model.receive(record: Phone.record(armed: true, revision: 3))
        XCTAssertEqual(phone.model.screen, .watchman)
        XCTAssertTrue(phone.model.canTakeBack)
    }

    /// A tower from before the slice: today's screen, and nothing of Watchman on it.
    func testOlderMacKeepsWorkchatWithoutEntry() {
        let phone = Phone()
        XCTAssertEqual(phone.model.screen, .workchat)
        XCTAssertFalse(phone.model.canHandOver)
        XCTAssertFalse(phone.model.showsWatchmanButton)
        phone.model.openHandOver(targetText: "Export")
        XCTAssertNil(phone.model.form)
    }

    func testLegacyGoallessKeepsWorkchatWithGoalEntry() async throws {
        let phone = Phone()
        phone.model.receive(record: Phone.record(armed: true))
        XCTAssertEqual(phone.model.screen, .workchat)
        XCTAssertTrue(phone.model.showsWatchmanButton)
        XCTAssertFalse(phone.model.canEditInstruction)

        phone.model.openGoal(targetText: "Export")
        await phone.model.sending?.value
        let form = try XCTUnwrap(phone.model.form)
        XCTAssertEqual(form.purpose, .goalOfArmed)
        form.criteria = [.init(text: "Works")]
        await phone.submit()
        // Its own kind: a tower that does not know it refuses it, instead of reading a hand-over that arms again.
        XCTAssertEqual(phone.last.kind, .watchmanGoalEdit)
        XCTAssertEqual(phone.last.entity, "terminal_session-412")
        XCTAssertEqual(phone.last.params, [
            "target_id": .integer(318), "goal": .string("Export"), "criteria": .array([.string("Works")]),
            "revision": .integer(0)
        ])
        XCTAssertFalse(phone.model.canEditGoal, "one edit at a time")
    }

    /// Held through a target above whose goal it shows (its own target has none): the Watchman screen, as on the Mac,
    /// and the goal is written where it is stored.
    func testArmedThroughParentWithItsGoalOpensWatchmanView() async throws {
        let phone = Phone()
        phone.model.receive(record: Phone.record(armed: true, armedTargetID: 300, revision: 2, goalTargetID: 300))
        XCTAssertEqual(phone.model.screen, .watchman)
        phone.model.openGoal(targetText: "")
        let form = try XCTUnwrap(phone.model.form)
        XCTAssertEqual(form.purpose, .goal)
        form.goal = "Mine"
        await phone.submit()
        XCTAssertEqual(phone.last.kind, .watchmanGoalSet)
        XCTAssertEqual(phone.last.entity, "workbench_target-300")
        XCTAssertEqual(phone.last.params["revision"], .integer(2))
        let save = phone.last
        phone.model.receive(record: Phone.record(armed: true, armedTargetID: 300, revision: 2, goalTargetID: 300))
        XCTAssertFalse(form.isStale, "the same goal, on the target it is stored on")
        phone.model.receiveApplied(phone.action(save, result: ["revision": .integer(3)]))
        XCTAssertNil(phone.model.form, "its echo is this session's")
    }

    /// A child session with no goal of its own shows its ancestor's reached goal: a hand-over writes the child's
    /// target, whose goal is absent, so it goes with revision 0, never the ancestor's (#2811).
    func testHandOverOfAChildShowingItsAncestorsGoalSendsRevisionZero() async throws {
        let phone = Phone()
        let record = Phone.record(revision: 2, reachedAt: Date(timeIntervalSince1970: 1_764_000_000), goalTargetID: 300)
        phone.model.receive(record: record)
        phone.model.openHandOver(targetText: "Export")
        let form = try XCTUnwrap(phone.model.form)
        XCTAssertEqual(form.purpose, .handOver)
        form.goal = "Child goal"
        form.criteria = [.init(text: "Child criterion")]
        await phone.submit()
        XCTAssertEqual(phone.last.kind, .watchmanHandOver)
        XCTAssertEqual(phone.last.params["target_id"], .integer(318), "the child's own target")
        XCTAssertEqual(phone.last.params["revision"], .integer(0), "the child's goal is absent")
        phone.model.receive(record: record)
        XCTAssertFalse(form.isStale, "the same record")
    }

    /// Held through its target: it has no arming of its own to take back or to keep an instruction on.
    func testArmedThroughTargetHasNoTakeBack() async throws {
        let phone = Phone()
        phone.model.receive(record: Phone.record(armed: true, armedTargetID: 300, revision: 2))
        XCTAssertEqual(phone.model.screen, .watchman)
        XCTAssertFalse(phone.model.canTakeBack)
        XCTAssertFalse(phone.model.canEditInstruction)
        phone.model.receive(record: Phone.record(armed: true, armedTargetID: 300))
        phone.model.openGoal(targetText: "Export")
        XCTAssertEqual(try XCTUnwrap(phone.model.form).purpose, .goal)
    }

    /// Held through the session that started it, whose own row covers it (no target): it is taken back there.
    func testThroughSessionHasNoTakeBack() {
        let phone = Phone()
        phone.model.receive(record: Phone.record(armed: true, armedSessionID: 12, revision: 2))
        XCTAssertEqual(phone.model.screen, .watchman)
        XCTAssertFalse(phone.model.canTakeBack)
        XCTAssertFalse(phone.model.canEditInstruction)
        phone.model.receive(record: Phone.record(armed: true, revision: 2))
        XCTAssertTrue(phone.model.canTakeBack, "handed over itself")
    }

    // MARK: - On its way

    func testSentWaitsForMac() async throws {
        let phone = Phone()
        _ = try await phone.openFilled()
        await phone.submit()
        XCTAssertEqual(phone.last.entity, "terminal_session-412")
        XCTAssertEqual(phone.model.waitingText, "Sent — waits for your tower")
        XCTAssertEqual(phone.model.form?.canSubmit, false)
        XCTAssertFalse(phone.model.canHandOver)
        let handOver = phone.last
        phone.model.receive(rows: [phone.row(handOver)])

        // Applied, but the record still says otherwise.
        phone.model.receiveApplied(phone.action(handOver, result: ["revision": .integer(1)]))
        phone.model.receive(rows: [])
        XCTAssertNil(phone.model.form)
        XCTAssertNotNil(phone.model.waitingText)
        phone.model.receive(record: Phone.record(armed: true, revision: 1, goal: "Typed goal"))
        XCTAssertNil(phone.model.waitingText)
        XCTAssertEqual(phone.model.screen, .watchman)
    }

    /// An applied change whose record never comes does not hold the screen for ever.
    func testAppliedStopsWaitingAtItsLimit() async {
        let phone = Phone()
        phone.model.receive(record: Phone.record(armed: true, revision: 1))
        phone.model.takeBack()
        await phone.model.sending?.value
        phone.model.receiveApplied(phone.action())
        XCTAssertNotNil(phone.model.waitingText)
        await phone.pass(60)
        XCTAssertNil(phone.model.waitingText)
    }

    func testRestartKeepsActionInFlight() async throws {
        let phone = Phone()
        _ = try await phone.openFilled()
        await phone.submit()
        let handOver = phone.last

        let relaunched = phone.makeModel()
        relaunched.receive(record: Phone.record())
        relaunched.receive(rows: [phone.row(handOver)])
        XCTAssertNotNil(relaunched.waitingText)
        XCTAssertFalse(relaunched.canHandOver)

        // Refused while nobody looked: the line says why, and the sheet has the text.
        relaunched.receive(rows: [phone.row(handOver, .failed, message: "No")])
        XCTAssertNil(relaunched.waitingText)
        XCTAssertEqual(relaunched.problem, "No")
        relaunched.openHandOver(targetText: "Export")
        XCTAssertEqual(relaunched.form?.goal, "Typed goal")
        XCTAssertEqual(relaunched.form?.criteria.map(\.text), ["Typed criterion"])
        XCTAssertEqual(relaunched.form?.draft, WatchmanGoalForm.Draft.none)
    }

    /// The hand-over after a Watchman start that did not get that far (#3675): the sheet opens with what the owner wrote
    /// on the start form, and no draft is asked for over it.
    func testHandOverSheetIsFilledFromAKeptStart() async throws {
        let phone = Phone()
        phone.model.receive(record: Phone.record(merging: .notSet))
        let kept = WatchmanStartParams(
            workbenchID: 1, brief: "Mind the header", goal: "Kept goal", criteria: ["Kept criterion"], revision: 0,
            autoMerge: "off")
        phone.model.openHandOver(targetText: "Export", kept: kept)
        await phone.model.sending?.value
        let form = try XCTUnwrap(phone.model.form)
        XCTAssertEqual(form.purpose, .handOver)
        XCTAssertEqual(form.goal, "Kept goal")
        XCTAssertEqual(form.criteria.map(\.text), ["Kept criterion"])
        XCTAssertEqual(form.mergePick, .off)
        XCTAssertEqual(form.draft, .none)
        XCTAssertTrue(phone.sent.isEmpty)

        // Watchman works already: nothing to hand over.
        let armed = Phone()
        armed.model.receive(record: Phone.record(armed: true, revision: 1))
        armed.model.openHandOver(targetText: "Export", kept: kept)
        XCTAssertNil(armed.model.form)
    }

    /// Watchman has the session through a target above it, without the kept goal: the kept start is still handed over.
    func testAKeptStartIsHandedOverUnderAnArmedTarget() async throws {
        func covered(revision: Int = 3) -> WatchmanSession {
            Phone.record(armed: true, armedTargetID: 300, revision: revision, goal: "Parent goal", merging: .notSet, goalTargetID: 300)
        }
        let kept = WatchmanStartParams(
            workbenchID: 1, brief: nil, goal: "Kept goal", criteria: ["Kept criterion"], revision: 0, autoMerge: "off")
        let phone = Phone()
        phone.model.receive(record: covered())
        XCTAssertFalse(phone.model.canHandOver, "the shield does not offer it")
        XCTAssertTrue(phone.model.canHandOverKept)
        phone.model.openHandOver(targetText: "Export")
        XCTAssertNil(phone.model.form, "nothing kept, nothing to hand over")

        phone.model.openHandOver(targetText: "Export", kept: kept)
        let form = try XCTUnwrap(phone.model.form)
        XCTAssertEqual(form.purpose, .handOver)
        XCTAssertEqual(form.goal, "Kept goal")
        // The parent's goal moves meanwhile: it is not the one that is written.
        phone.model.receive(record: covered(revision: 4))
        XCTAssertFalse(form.isStale)
        XCTAssertTrue(form.canSubmit)
        await phone.submit()
        XCTAssertEqual(phone.last.kind, .watchmanHandOver)
        XCTAssertEqual(phone.last.params["goal"], .string("Kept goal"))
        XCTAssertEqual(phone.last.params["target_id"], .integer(Phone.targetID), "its own target, not the armed one")
        XCTAssertFalse(phone.model.canHandOverKept, "on its way")

        // Applied: the parent's record is not the answer, its own arming is.
        phone.model.receiveApplied(phone.action(result: ["revision": .integer(1)]))
        XCTAssertFalse(phone.model.canHandOverKept, "still waited for")
        phone.model.receive(record: Phone.record(armed: true, revision: 1, goal: "Kept goal"))
        XCTAssertNil(phone.model.waitingText)
        XCTAssertFalse(phone.model.canHandOverKept, "Watchman has it with a goal of its own")

        // Handed over elsewhere while the sheet is open: nothing is overwritten unseen.
        let other = Phone()
        other.model.receive(record: covered())
        other.model.openHandOver(targetText: "Export", kept: kept)
        other.model.receive(record: Phone.record(armed: true, revision: 1, goal: "Another goal"))
        XCTAssertEqual(other.model.form?.isStale, true)
        XCTAssertEqual(other.model.form?.goal, "Kept goal")
    }

    /// The kept goal is never written on an armed target above the session, whenever that one was armed.
    func testAKeptHandOverIsNoGoalEditOfTheArmedTargetAbove() async throws {
        let covered = Phone.record(
            armed: true, armedTargetID: 300, revision: 3, goal: "Parent goal", merging: .notSet, goalTargetID: 300)
        let kept = WatchmanStartParams(
            workbenchID: 1, brief: nil, goal: "Kept goal", criteria: ["Kept criterion"], revision: 0, autoMerge: "off")

        // Armed while the sheet is open.
        let phone = Phone()
        phone.model.receive(record: Phone.record(merging: .notSet))
        phone.model.openHandOver(targetText: "Export", kept: kept)
        phone.model.receive(record: covered)
        phone.model.reload()
        XCTAssertEqual(phone.model.form?.purpose, .handOver)
        XCTAssertEqual(phone.model.form?.goal, "Kept goal")
        await phone.submit()
        XCTAssertEqual(phone.last.kind, .watchmanHandOver)
        XCTAssertEqual(phone.last.params["target_id"], .integer(Phone.targetID))

        // The sheet was closed, and the goal of the target above is edited next.
        let closed = Phone()
        closed.model.receive(record: covered)
        closed.model.openHandOver(targetText: "Export", kept: kept)
        closed.model.closeForm()
        closed.model.openGoal(targetText: "Export")
        XCTAssertEqual(closed.model.form?.purpose, .goal)
        XCTAssertEqual(closed.model.form?.goal, "Parent goal")

        // Handed over and taken back elsewhere: a goal edit does not turn into a hand-over again.
        let back = Phone()
        back.model.receive(record: covered)
        back.model.openHandOver(targetText: "Export", kept: kept)
        back.model.receive(record: Phone.record(armed: true, revision: 1, goal: "Another goal"))
        back.model.reload()
        XCTAssertEqual(back.model.form?.purpose, .goal)
        back.model.receive(record: covered)
        back.model.reload()
        XCTAssertEqual(back.model.form?.purpose, .goal)
        XCTAssertEqual(back.model.form?.goal, "Parent goal")
        back.model.closeForm()
        back.model.openHandOver(targetText: "Export", kept: kept)
        XCTAssertEqual(back.model.form?.goal, "Kept goal")

        // An ordinary hand-over does the same once a target above is armed.
        let plain = Phone()
        plain.model.receive(record: Phone.record(merging: .notSet))
        plain.model.openHandOver(targetText: "Export")
        try XCTUnwrap(plain.model.form).goal = "Typed goal"
        plain.model.receive(record: covered)
        plain.model.reload()
        XCTAssertEqual(plain.model.form?.goal, "Parent goal")
        plain.model.closeForm()
        plain.model.receive(record: Phone.record(merging: .notSet))
        plain.model.openHandOver(targetText: "Export")
        XCTAssertEqual(plain.model.form?.goal, "Typed goal")
    }

    /// Each target has its own kept text: a goal sheet of the target above, closed as it was or with an edit, leaves
    /// the text of the hand-over and its link.
    func testAClosedGoalSheetOfTheTargetAboveLeavesTheHandOverText() async throws {
        let covered = Phone.record(
            armed: true, armedTargetID: 300, revision: 3, goal: "Parent goal", merging: .notSet, goalTargetID: 300)
        let kept = WatchmanStartParams(
            workbenchID: 1, brief: nil, goal: "Kept goal", criteria: ["Kept criterion"], revision: 0, autoMerge: "off")
        for edit in [nil, "Edited parent goal"] {
            let phone = Phone()
            phone.model.receive(record: covered)
            var named: [String] = []
            phone.model.openHandOver(targetText: "Export", kept: kept) { named.append($0) }
            try XCTUnwrap(phone.model.form).goal = "Edited hand-over"
            phone.model.closeForm()

            phone.model.openGoal(targetText: "Export")
            if let edit { try XCTUnwrap(phone.model.form).goal = edit }
            phone.model.closeForm()
            phone.model.openGoal(targetText: "Export")
            XCTAssertEqual(phone.model.form?.goal, edit ?? "Parent goal")
            phone.model.closeForm()

            phone.model.openHandOver(targetText: "Export", kept: kept)
            XCTAssertEqual(phone.model.form?.goal, "Edited hand-over")
            await phone.submit()
            XCTAssertEqual(phone.last.params["target_id"], .integer(Phone.targetID))
            XCTAssertEqual(named, [phone.last.id])
        }
    }

    /// The goal is shown by another session now: what was typed in the closed goal sheet of the one before comes up in
    /// its sheet, once. Text typed for a hand-over, or for another goal, stays where it was typed.
    func testTypedGoalMovesToTheSessionThatShowsTheGoal() throws {
        let goalRecord = Phone.record(armed: true, revision: 3)
        func typed(_ record: WatchmanSession = goalRecord) throws -> Phone {
            let phone = Phone()
            phone.model.receive(record: record)
            phone.model.openGoal(targetText: "")
            try XCTUnwrap(phone.model.form).goal = "Typed goal"
            phone.model.closeForm()
            return phone
        }
        let (old, new) = (try typed(), Phone())
        new.model.receive(record: goalRecord)
        new.model.takeTypedGoal(from: old.model)
        new.model.openGoal(targetText: "")
        XCTAssertEqual(new.model.form?.goal, "Typed goal")
        old.model.openGoal(targetText: "")
        XCTAssertEqual(old.model.form?.goal, "Export settings", "taken, not copied")

        let otherGoal = Phone.record(armed: true, revision: 3, goalTargetID: 300)
        for (name, before) in [("another goal", otherGoal), ("taken back", Phone.record(revision: 3))] {
            let (old, new) = (try typed(), Phone())
            old.model.receive(record: before)
            new.model.receive(record: goalRecord)
            new.model.takeTypedGoal(from: old.model)
            new.model.openGoal(targetText: "")
            XCTAssertEqual(new.model.form?.goal, "Export settings", name)
        }
    }

    /// Saved, the sheet closed before the answer, and refused once another session shows the goal: the text comes up there.
    /// While the save is on its way, or only undelivered (the Not delivered list can send it again), it stays.
    func testARefusedGoalMovesToTheSessionThatShowsTheGoal() async throws {
        enum Answer: CaseIterable { case none, refused, undelivered, notSent }
        for answer in Answer.allCases {
            let (old, new) = (Phone(), Phone())
            for phone in [old, new] { phone.model.receive(record: Phone.record(armed: true, revision: 3)) }
            old.model.openGoal(targetText: "")
            try XCTUnwrap(old.model.form).goal = "Typed goal"
            if answer == .notSent { old.error = Phone.NoLink() }
            old.model.submit()
            old.model.closeForm()
            await old.model.sending?.value
            switch answer {
            case .none, .notSent: break
            case .refused: old.model.receive(rows: [old.row(nil, .failed, message: "No", code: "stale")])
            case .undelivered: old.model.receive(rows: [old.row(nil, .failed, delivery: .undelivered)])
            }
            new.model.takeTypedGoal(from: old.model)
            new.model.openGoal(targetText: "")
            let moves = answer == .refused || answer == .notSent
            XCTAssertEqual(new.model.form?.goal, moves ? "Typed goal" : "Export settings", "\(answer)")
        }
    }

    /// An untouched goal sheet follows the record to the session's own target; closed there, it erases nothing.
    func testAnUntouchedSheetThatFollowedTheRecordLeavesTheKeptText() throws {
        let phone = Phone()
        phone.model.receive(record: Phone.record(merging: .notSet))
        phone.model.openHandOver(targetText: "Export")
        try XCTUnwrap(phone.model.form).goal = "Typed goal"
        phone.model.closeForm()
        phone.model.receive(record: Phone.record(
            armed: true, armedTargetID: 300, revision: 3, goal: "Parent goal", merging: .notSet, goalTargetID: 300))
        phone.model.openGoal(targetText: "Export")
        phone.model.receive(record: Phone.record(armed: true, revision: 1, goal: "Own goal", merging: .notSet))
        XCTAssertEqual(phone.model.form?.goal, "Own goal")
        phone.model.closeForm()
        phone.model.openGoal(targetText: "Export")
        XCTAssertEqual(phone.model.form?.goal, "Typed goal")
    }

    /// The session got its target only after the sheet was closed: the text comes back in the goal edit.
    func testTextTypedBeforeTheSessionHadATargetIsRestored() throws {
        let phone = Phone()
        phone.model.receive(record: Phone.record(targetID: 0, merging: .notSet))
        phone.model.openHandOver(targetText: "")
        try XCTUnwrap(phone.model.form).goal = "Early goal"
        phone.model.closeForm()
        phone.model.receive(record: Phone.record(armed: true, revision: 1, goal: "Stored goal"))
        phone.model.openGoal(targetText: "Export")
        XCTAssertEqual(phone.model.form?.goal, "Early goal")
    }

    /// The caller hears the id of a hand-over sent from the sheet its kept start filled, and of no other.
    func testOnlyTheSheetAKeptStartFilledNamesItsHandOver() async throws {
        let kept = WatchmanStartParams(
            workbenchID: 1, brief: nil, goal: "Kept goal", criteria: ["Kept criterion"], revision: 0, autoMerge: nil)
        let phone = Phone()
        phone.model.receive(record: Phone.record())
        var named: [String] = []
        phone.model.openHandOver(targetText: "Export", kept: kept) { named.append($0) }
        try XCTUnwrap(phone.model.form).goal = "Edited"
        XCTAssertEqual(named, [])
        await phone.submit()
        XCTAssertEqual(named, [phone.last.id])

        // The owner's own text, from a sheet no kept start filled: it fills the sheet the next time, not the kept start.
        let typed = Phone()
        _ = try await typed.openFilled()
        typed.model.closeForm()
        typed.model.openHandOver(targetText: "Export", kept: kept) { named.append($0) }
        XCTAssertEqual(typed.model.form?.goal, "Typed goal")
        await typed.submit()
        XCTAssertEqual(typed.last.kind, .watchmanHandOver)
        XCTAssertEqual(named.count, 1)
    }

    /// What the sheet a kept start filled had typed keeps its link while the sheet is closed, whatever closed it.
    func testAReopenedSheetStillNamesItsHandOver() async throws {
        let kept = WatchmanStartParams(
            workbenchID: 1, brief: nil, goal: "Kept goal", criteria: ["Kept criterion"], revision: 0, autoMerge: nil)
        enum Closed: CaseIterable { case unsent, refused, beforeTheRefusal, beforeTheReviewsRefusal }
        for closed in Closed.allCases {
            let phone = Phone()
            let set = Phone.reviews([.me, .me, .watchman])
            phone.model.receive(record: Phone.record(reviews: set))
            var named: [String] = []
            phone.model.openHandOver(targetText: "Export", kept: kept) { named.append($0) }
            try XCTUnwrap(phone.model.form).goal = "Edited"
            if closed != .unsent { await phone.submit() }
            let code = closed == .beforeTheReviewsRefusal ? "reviews_changed" : nil
            if closed == .refused { phone.model.receive(rows: [phone.row(nil, .failed, message: "No")]) }
            phone.model.closeForm()
            if closed == .beforeTheRefusal || closed == .beforeTheReviewsRefusal {
                phone.model.receive(rows: [phone.row(nil, .failed, message: "No", code: code)])
            }
            let before = named.count
            XCTAssertEqual(before, closed == .unsent ? 0 : 1, "\(closed): closing names nothing")

            phone.model.openHandOver(targetText: "Export")
            XCTAssertEqual(phone.model.form?.goal, "Edited", "\(closed)")
            if phone.model.canReload { phone.model.reload() }
            await phone.submit()
            XCTAssertEqual(named.count, before + 1, "\(closed)")
            XCTAssertEqual(named.last, phone.last.id, "\(closed)")
        }
    }

    /// A drafted hand-over or goal edit refused while nobody looked, after a relaunch: the sheet opened again still
    /// tells the draft's criteria from the owner's, so a save sends the draft's mark again (#2811).
    func testRestartKeepsTheDraftsMarkOfARefusedSave() async throws {
        let drafted: [String: JSONValue] = ["drafted_from": .integer(318), "drafted_criteria": .array([.string("Typed criterion")])]
        for (kind, record, open) in [
            (ActionKind.watchmanHandOver, Phone.record(), { (model: WatchmanSessionViewModel) in model.openHandOver(targetText: "Export") }),
            (ActionKind.watchmanGoalEdit, Phone.record(armed: true), { (model: WatchmanSessionViewModel) in model.openGoal(targetText: "Export") })
        ] {
            let phone = Phone()
            let params: [String: JSONValue] = [
                "target_id": .integer(318), "goal": .string("Typed goal"),
                "criteria": .array([.string("Typed criterion"), .string("Mine")]), "revision": .integer(0)
            ].merging(drafted) { $1 }
            let sent = Phone.Sent(id: "w-\(kind.rawValue)", kind: kind, entity: "terminal_session-412", params: params, at: phone.clock.now)

            let relaunched = phone.makeModel()
            relaunched.receive(record: record)
            relaunched.receive(rows: [phone.row(sent, .failed, message: "No")])
            open(relaunched)
            let form = try XCTUnwrap(relaunched.form, "\(kind)")
            XCTAssertEqual(form.draftedFrom, 318, "\(kind)")
            XCTAssertEqual(form.sentDraftedFrom, 318, "\(kind)")
            XCTAssertEqual(form.sentDraftedCriteria, ["Typed criterion"], "\(kind): only the draft's criterion")
        }
    }

    func testSendThatThrewIsToldInTheSheet() async throws {
        let phone = Phone()
        let form = try await phone.openFilled()
        phone.error = Phone.NoLink()
        await phone.submit()
        XCTAssertEqual(form.problem, "Not sent")
        XCTAssertTrue(form.canSubmit)
        XCTAssertNil(phone.model.waitingText)
    }

    // MARK: - Refused

    func testNotPermittedShowsReason() async throws {
        let phone = Phone()
        let form = try await phone.openFilled()
        await phone.submit()
        phone.model.receive(rows: [phone.row(nil, .failed, message: "This phone is not allowed to hand sessions to Watchman")])
        XCTAssertEqual(form.problem, "This phone is not allowed to hand sessions to Watchman")
        XCTAssertNil(phone.model.problem, "the sheet says it")
        XCTAssertEqual(form.goal, "Typed goal")

        // The next try replaces the refused one.
        let refused = phone.last.id
        await phone.submit()
        XCTAssertEqual(phone.dismissed.last, refused)
        XCTAssertNil(form.problem)
    }

    func testRefusedAfterSheetClosed() async throws {
        let phone = Phone()
        _ = try await phone.openFilled()
        await phone.submit()
        phone.model.receive(rows: [phone.row()])
        phone.model.closeForm()
        phone.model.receive(rows: [phone.row(nil, .failed, reason: .conflict, message: "This session is finished", code: "finished")])
        XCTAssertEqual(phone.model.problem, "This session is finished")
        phone.model.openHandOver(targetText: "Export")
        XCTAssertEqual(phone.model.form?.goal, "Typed goal")
        phone.model.closeForm()
        phone.model.dismissProblem()
        XCTAssertNil(phone.model.problem)
        XCTAssertEqual(phone.dismissed.last, phone.last.id)
    }

    /// One the tower never got stays in the Not delivered list, which can send it again.
    func testUndeliveredIsHiddenNotDismissed() async {
        let phone = Phone()
        phone.model.receive(record: Phone.record(armed: true, revision: 1))
        phone.model.takeBack()
        await phone.model.sending?.value
        let row = phone.row(nil, .failed, delivery: .undelivered)
        phone.model.receive(rows: [row])
        XCTAssertEqual(phone.model.problem, "Not delivered")
        phone.model.dismissProblem()
        phone.model.receive(rows: [row])
        XCTAssertNil(phone.model.problem)
        XCTAssertTrue(phone.dismissed.isEmpty)
    }

    // MARK: - Changed elsewhere

    func testStaleRevisionReloads() async throws {
        let phone = Phone()
        phone.model.receive(record: Phone.record(armed: true, revision: 3))
        phone.model.openGoal(targetText: "")
        let form = try XCTUnwrap(phone.model.form)
        XCTAssertEqual(form.purpose, .goal)
        form.goal = "Mine"
        await phone.submit()
        XCTAssertEqual(phone.last.kind, .watchmanGoalSet)
        XCTAssertEqual(phone.last.entity, "workbench_target-318")
        XCTAssertEqual(phone.last.params["revision"], .integer(3))

        phone.model.receive(rows: [phone.row(nil, .failed, reason: .conflict, message: "Changed elsewhere — reload", code: "stale")])
        XCTAssertTrue(form.isStale)
        XCTAssertFalse(form.canSubmit)
        XCTAssertEqual(form.goal, "Mine")

        phone.model.receive(record: Phone.record(armed: true, revision: 4, goal: "Theirs", criteria: ["Other"]))
        phone.model.reload()
        XCTAssertFalse(form.isStale)
        XCTAssertEqual(form.goal, "Mine", "what was typed stays")
        XCTAssertEqual(form.criteria.map(\.text), ["Other"], "what was not typed follows")
        XCTAssertEqual(form.savedElsewhere?.goal, "Theirs", "nothing is overwritten unseen")
        await phone.submit()
        XCTAssertEqual(phone.last.params["revision"], .integer(4))
        XCTAssertEqual(phone.last.params["goal"], .string("Mine"))
    }

    /// The refusal can be here before the record that explains it: Reload has nothing new to take yet.
    func testReloadWaitsForTheNewRecord() async throws {
        let phone = Phone()
        phone.model.receive(record: Phone.record(armed: true, revision: 3))
        phone.model.openGoal(targetText: "")
        let form = try XCTUnwrap(phone.model.form)
        form.goal = "Mine"
        await phone.submit()
        phone.model.receive(rows: [phone.row(nil, .failed, reason: .conflict, message: "Changed elsewhere — reload", code: "stale")])
        XCTAssertFalse(phone.model.canReload)
        phone.model.reload()
        XCTAssertTrue(form.isStale)
        phone.model.receive(record: Phone.record(armed: true, revision: 4))
        XCTAssertTrue(phone.model.canReload)
    }

    func testGoalEditedElsewhereWhileTyping() throws {
        let phone = Phone()
        phone.model.receive(record: Phone.record(armed: true, revision: 3))
        phone.model.openGoal(targetText: "")
        let form = try XCTUnwrap(phone.model.form)
        // Untouched: the sheet follows.
        phone.model.receive(record: Phone.record(armed: true, revision: 4, goal: "Theirs"))
        XCTAssertEqual(form.goal, "Theirs")
        XCTAssertFalse(form.isStale)
        // Typed: it stays, and Save waits for Reload.
        form.goal = "Mine"
        phone.model.receive(record: Phone.record(armed: true, revision: 5, goal: "Theirs again"))
        XCTAssertEqual(form.goal, "Mine")
        XCTAssertTrue(form.isStale)
        XCTAssertFalse(form.canSubmit)
    }

    /// An edit never hands a session over again.
    func testTakenBackElsewhereDuringGoallessEdit() async throws {
        let phone = Phone()
        phone.model.receive(record: Phone.record(armed: true))
        phone.model.openGoal(targetText: "Export")
        await phone.model.sending?.value
        let form = try XCTUnwrap(phone.model.form)
        form.criteria = [.init(text: "Mine")]
        phone.model.receive(record: Phone.record())
        XCTAssertFalse(form.canSubmit)
        XCTAssertEqual(form.purpose, .goalOfArmed)
        XCTAssertEqual(form.problem, WatchmanText.goalTakenBack)
        phone.model.reload()
        XCTAssertEqual(form.purpose, .goal)
        await phone.submit()
        XCTAssertEqual(phone.last.kind, .watchmanGoalSet)

        // Without a target there is nowhere to keep a goal.
        let bare = Phone()
        bare.model.receive(record: Phone.record(targetID: 0, armed: true))
        bare.model.openGoal(targetText: "")
        bare.model.receive(record: Phone.record(targetID: 0))
        XCTAssertEqual(bare.model.form?.problem, WatchmanText.goalTakenBackNoTarget)
        XCTAssertFalse(bare.model.canReload)
    }

    /// The sheet was open when the Mac handed the session over.
    func testHandedOverElsewhereTurnsIntoAnEditOnReload() async throws {
        let phone = Phone()
        let form = try await phone.openFilled()
        phone.model.receive(record: Phone.record(armed: true, revision: 1, goal: "Theirs"))
        XCTAssertTrue(form.isStale)
        phone.model.reload()
        XCTAssertEqual(form.purpose, .goal)
    }

    func testTakenBackElsewhereWithDrillInOpen() {
        let phone = Phone()
        let item = WatchmanProgress.Item(targetID: 5, title: "Atomic apply", stage: .review)
        let progress = WatchmanProgress(met: 0, total: 1, merged: 0, tasks: 1, items: [item])
        phone.model.receive(record: Phone.record(armed: true, revision: 1, progress: progress))
        XCTAssertEqual(phone.model.item(5), item)
        XCTAssertEqual(phone.model.criterion(1)?.number, 1)
        phone.model.receive(record: Phone.record(revision: 1, progress: progress))
        XCTAssertEqual(phone.model.screen, .workchat)
        XCTAssertFalse(phone.model.canTakeBack)
        XCTAssertEqual(phone.model.item(5), item, "the open screen keeps what it shows")
        phone.model.receive(record: Phone.record(revision: 2, criteria: []))
        XCTAssertNil(phone.model.item(5))
        XCTAssertNil(phone.model.criterion(1))
    }

    // MARK: - Take back and Undo

    func testUndoToast() async {
        let phone = Phone()
        phone.model.receive(record: Phone.record(armed: true, revision: 1))
        phone.model.takeBack()
        await phone.model.sending?.value
        XCTAssertEqual(phone.last.kind, .watchmanTakeBack)
        XCTAssertFalse(phone.model.canTakeBack)
        XCTAssertNil(phone.model.toast, "only once the tower took it back")
        let takenAt = "2026-12-10T09:30:00.123456789Z"
        phone.model.receiveApplied(phone.action(result: ["taken_at": .string(takenAt)]))
        phone.model.receive(record: Phone.record(revision: 1))
        XCTAssertEqual(phone.model.toast?.takenAt, takenAt)
        phone.model.undo()
        await phone.model.sending?.value
        XCTAssertNil(phone.model.toast)
        XCTAssertEqual(phone.last.kind, .watchmanUndoTakeBack)
        XCTAssertEqual(phone.last.params, ["taken_at": .string(takenAt)])
        phone.model.receive(rows: [phone.row(nil, .failed, reason: .conflict, message: "The tower's words", code: "too_late")])
        XCTAssertEqual(phone.model.problem, WatchmanText.tooLateToUndo)
    }

    func testToastLeavesAfterEightSecondsAndHasNoUndoWithoutTakenAt() async {
        let phone = Phone()
        phone.model.receive(record: Phone.record(armed: true, revision: 1))
        phone.model.takeBack()
        await phone.model.sending?.value
        phone.model.receive(record: Phone.record(revision: 1))
        phone.model.receiveApplied(phone.action(result: ["warning": .string("Still covered")]))
        XCTAssertNotNil(phone.model.toast)
        XCTAssertNil(phone.model.toast?.takenAt)
        XCTAssertEqual(phone.model.notice, "Still covered")
        phone.model.undo()
        XCTAssertEqual(phone.sent.count, 1)
        await phone.pass(8)
        XCTAssertNil(phone.model.toast)
    }

    /// Taken back while a target above still hands the session to Watchman: it is not his, so no "Session is yours",
    /// and the Mac's sentence says what still holds it.
    func testTakeBackUnderAnArmedTargetSaysItIsStillHandedOver() async {
        let phone = Phone()
        phone.model.receive(record: Phone.record(armed: true, revision: 1))
        phone.model.takeBack()
        await phone.model.sending?.value
        phone.model.receiveApplied(phone.action(result: ["taken_at": .string("2026-12-10T09:30:00Z"), "warning": .string("Still")]))
        XCTAssertNil(phone.model.toast, "the record has not said yet")
        phone.model.receive(record: Phone.record(armed: true, armedTargetID: 300, revision: 1))
        XCTAssertNil(phone.model.toast)
        XCTAssertEqual(phone.model.notice, WatchmanText.stillHandedOver(target: 300))
        XCTAssertEqual(
            phone.model.notice, "#300 is still handed over: take it back on its panel too, or Watchman keeps working on it")
        await phone.pass(60)
        XCTAssertNil(phone.model.toast)
    }

    /// The same under a parent session, which is named also when a target covers that one.
    func testTakeBackUnderACoveredParentNamesTheSession() async {
        for target: Int64 in [0, 300] {
            let phone = Phone()
            phone.model.receive(record: Phone.record(armed: true, revision: 1))
            phone.model.takeBack()
            await phone.model.sending?.value
            phone.model.receiveApplied(phone.action(result: ["taken_at": .string("2026-12-10T09:30:00Z")]))
            phone.model.receive(record: Phone.record(armed: true, armedTargetID: target, armedSessionID: 12, revision: 1))
            XCTAssertNil(phone.model.toast)
            XCTAssertEqual(
                phone.model.notice,
                "Session 12 is still handed over: take it back there too, or Watchman keeps working on it")
        }
    }

    /// The record's own words replace the tower's cover line, not the line that names the sessions released with it.
    func testTakeBackStillCoveredKeepsTheReleasedLine() async {
        for recordFirst in [false, true] {
            let phone = Phone()
            phone.model.receive(record: Phone.record(armed: true, revision: 1))
            phone.model.takeBack()
            await phone.model.sending?.value
            let covered = Phone.record(armed: true, armedSessionID: 12, revision: 1)
            if recordFirst { phone.model.receive(record: covered) }
            phone.model.receiveApplied(phone.action(result: [
                "taken_at": .string("2026-12-10T09:30:00Z"),
                "warning": .string("Session 12 still covers it\nReleased with it: session 7")
            ]))
            if !recordFirst { phone.model.receive(record: covered) }
            XCTAssertEqual(
                phone.model.notice,
                WatchmanText.stillHandedOver(session: 12) + "\nReleased with it: session 7", "record first: \(recordFirst)")
        }
    }

    /// The tower keeps a Take back for its undo 38 s (`db.WatchmanTakebackKeep`): a record that comes late never offers
    /// an Undo the tower would refuse as too late. The toast always shows its 8 s; only its Undo ends `undoWait` after
    /// the applied echo, and past that window the toast comes without Undo.
    func testTakeBackUndoEndsBeforeTheTowerForgetsIt() async throws {
        XCTAssertLessThanOrEqual(WatchmanSessionViewModel.undoWait, 38 - 5, "margin for the undo's way to the tower")
        let toastTime = WatchmanSessionViewModel.toastTime
        for (late, undoFor) in [(0.0, toastTime), (29.0, 1.0), (35.0, 0.0)] {
            let phone = Phone()
            phone.model.receive(record: Phone.record(armed: true, revision: 1))
            phone.model.takeBack()
            await phone.model.sending?.value
            phone.model.receiveApplied(phone.action(result: ["taken_at": .string("2026-12-10T09:30:00Z")]))
            // The clock moves by hand: nothing the model waits for is due yet, so `pass` would wait forever.
            phone.clock.advance(late)
            phone.model.receive(record: Phone.record(revision: 1))
            let toast = try XCTUnwrap(phone.model.toast, "a toast, Undo or not (record after \(late) s)")
            XCTAssertEqual(toast.takenAt != nil, undoFor > 0, "Undo after \(late) s")
            let undoEnds = undoFor > 0 && undoFor < toastTime ? undoFor : 0
            if undoEnds > 0 {
                await phone.pass(undoEnds)
                XCTAssertNotNil(phone.model.toast, "the toast outlives its Undo (record after \(late) s)")
                XCTAssertNil(phone.model.toast?.takenAt, "no Undo past the window (record after \(late) s)")
            }
            // Short of the timer's due time `pass` would wait forever: move the clock by hand.
            phone.clock.advance(toastTime - undoEnds - 1)
            XCTAssertNotNil(phone.model.toast, "the toast is still there before 8 s (record after \(late) s)")
            await phone.pass(1)
            XCTAssertNil(phone.model.toast, "the toast shows 8 s (record after \(late) s)")
        }
    }

    // MARK: - The draft

    func testDraftFillsOnlyWhatIsUntouched() async throws {
        let phone = Phone()
        phone.model.receive(record: Phone.record())
        phone.model.openHandOver(targetText: "Export")
        await phone.model.sending?.value
        let form = try XCTUnwrap(phone.model.form)
        XCTAssertEqual(form.goal, "Export")
        XCTAssertEqual(form.draft, .running)
        XCTAssertFalse(form.canSubmit)
        form.goal = "Mine"
        phone.model.receiveApplied(phone.action(result: [
            "target_id": .integer(318), "goal": .string("Drafted"), "criteria": .array([.string("A"), .string("B")])
        ]))
        XCTAssertEqual(form.goal, "Mine")
        XCTAssertEqual(form.criteria.map(\.text), ["A", "B"])
        XCTAssertEqual(form.draft, .filled)
        XCTAssertTrue(form.canSubmit)
    }

    /// A hand-over whose criteria the draft wrote says so ("drafted from #N"); criteria the owner typed do not.
    func testHandOverCarriesTheDraftedTarget() async throws {
        for typed in [false, true] {
            let phone = Phone()
            phone.model.receive(record: Phone.record())
            phone.model.openHandOver(targetText: "Export")
            await phone.model.sending?.value
            let form = try XCTUnwrap(phone.model.form)
            if typed { form.criteria = [.init(text: "Mine")] }
            phone.model.receiveApplied(phone.action(result: [
                "target_id": .integer(318), "goal": .string("Drafted"), "criteria": .array([.string("A")])
            ]))
            XCTAssertEqual(form.draftedFrom, typed ? nil : 318)
            await phone.submit()
            XCTAssertEqual(phone.last.kind, .watchmanHandOver)
            XCTAssertEqual(phone.last.params["drafted_from"], typed ? nil : .integer(318), "typed: \(typed)")
        }
    }

    /// A legacy session's first goal is drafted the same: its goal edit carries "drafted from #N" (F8).
    func testGoalEditOfALegacySessionCarriesTheDraftedTarget() async throws {
        let phone = Phone()
        phone.model.receive(record: Phone.record(armed: true))
        phone.model.openGoal(targetText: "Export")
        await phone.model.sending?.value
        let form = try XCTUnwrap(phone.model.form)
        XCTAssertEqual(form.purpose, .goalOfArmed)
        phone.model.receiveApplied(phone.action(result: [
            "target_id": .integer(318), "goal": .string("Drafted"), "criteria": .array([.string("A"), .string("B")])
        ]))
        form.criteria = [.init(text: "A"), .init(text: "Mine")]
        await phone.submit()
        XCTAssertEqual(phone.last.kind, .watchmanGoalEdit)
        XCTAssertEqual(phone.last.params["drafted_from"], .integer(318), "one criterion is still the draft's")
    }

    /// Every drafted criterion retyped: nothing sent came from the draft, so nothing says it did (F8).
    func testDraftedTargetIsDroppedOnceEveryCriterionIsRetyped() async throws {
        for editing in [false, true] {
            let phone = Phone()
            phone.model.receive(record: Phone.record(armed: editing))
            if editing { phone.model.openGoal(targetText: "Export") } else { phone.model.openHandOver(targetText: "Export") }
            await phone.model.sending?.value
            let form = try XCTUnwrap(phone.model.form)
            phone.model.receiveApplied(phone.action(result: [
                "target_id": .integer(318), "goal": .string("Drafted"), "criteria": .array([.string("A")])
            ]))
            form.criteria = [.init(text: "Mine")]
            await phone.submit()
            XCTAssertNil(phone.last.params["drafted_from"], "editing: \(editing)")
        }
    }

    /// H6: a sheet closed and opened again keeps which criteria the draft wrote, not every criterion it kept: one
    /// retyped before the close and one after leave none of the draft's, so nothing says it was drafted.
    func testDraftedCriteriaSurviveCloseAndReopen() async throws {
        let phone = Phone()
        phone.model.receive(record: Phone.record())
        phone.model.openHandOver(targetText: "Export")
        await phone.model.sending?.value
        let form = try XCTUnwrap(phone.model.form)
        phone.model.receiveApplied(phone.action(result: [
            "target_id": .integer(318), "goal": .string("Drafted"), "criteria": .array([.string("A"), .string("B")])
        ]))
        form.criteria = [.init(text: "Mine"), .init(text: "B")]
        phone.model.closeForm()
        phone.model.openHandOver(targetText: "Export")
        let again = try XCTUnwrap(phone.model.form)
        XCTAssertEqual(again.criteria.map(\.text), ["Mine", "B"])
        XCTAssertEqual(again.draftedFrom, 318, "B is still the draft's")
        again.criteria = [.init(text: "Mine"), .init(text: "Also mine")]
        await phone.submit()
        XCTAssertNil(phone.last.params["drafted_from"])
    }

    func testSendsOnlyTheDraftsCriteriaAsDrafted() async throws {
        let phone = Phone()
        phone.model.receive(record: Phone.record())
        phone.model.openHandOver(targetText: "Export")
        await phone.model.sending?.value
        let form = try XCTUnwrap(phone.model.form)
        phone.model.receiveApplied(phone.action(result: [
            "target_id": .integer(318), "goal": .string("Drafted"), "criteria": .array([.string("A"), .string("B")])
        ]))
        form.criteria = [.init(text: "A"), .init(text: "Mine")]
        await phone.submit()
        XCTAssertEqual(phone.last.params["drafted_from"], .integer(318))
        XCTAssertEqual(phone.last.params["drafted_criteria"], .array([.string("A")]), "Mine is the owner's, not the draft's")
    }

    func testDraftForAnotherTargetOrLateIsDropped() async throws {
        let phone = Phone()
        phone.model.receive(record: Phone.record())
        phone.model.openHandOver(targetText: "Export")
        await phone.model.sending?.value
        let form = try XCTUnwrap(phone.model.form)
        phone.model.receiveApplied(phone.action(result: [
            "target_id": .integer(9), "goal": .string("Drafted"), "criteria": .array([.string("A")])
        ]))
        XCTAssertEqual(form.draft, .failed)
        XCTAssertEqual(form.goal, "Export")

        let late = Phone()
        late.model.receive(record: Phone.record())
        late.model.openHandOver(targetText: "Export")
        await late.model.sending?.value
        let draft = late.last
        let lateForm = try XCTUnwrap(late.model.form)
        lateForm.criteria = [.init(text: "Mine")]
        await late.submit()
        await late.model.withdrawing?.value
        XCTAssertEqual(late.withdrawn, [draft.id])
        late.model.receiveApplied(late.action(draft, result: [
            "target_id": .integer(318), "goal": .string("Drafted"), "criteria": .array([.string("A")])
        ]))
        XCTAssertEqual(lateForm.goal, "Export")
        XCTAssertEqual(lateForm.criteria.map(\.text), ["Mine"])
    }

    func testDraftWithoutAnswerEnds() async throws {
        let phone = Phone()
        phone.model.receive(record: Phone.record())
        phone.model.openHandOver(targetText: "Export")
        await phone.model.sending?.value
        await phone.pass(120)
        XCTAssertEqual(phone.model.form?.draft, .failed)
        XCTAssertEqual(phone.withdrawn, [phone.last.id])
    }

    /// A draft nobody waits for is never listed as a failure.
    func testDraftRowOfAnEarlierRunIsRemoved() async {
        let phone = Phone()
        phone.model.receive(record: Phone.record())
        phone.model.openHandOver(targetText: "Export")
        await phone.model.sending?.value
        let relaunched = phone.makeModel()
        relaunched.receive(rows: [phone.row()])
        await relaunched.withdrawing?.value
        XCTAssertEqual(phone.withdrawn, [phone.last.id])
        relaunched.receive(rows: [phone.row(nil, .failed, message: "x")])
        XCTAssertEqual(phone.dismissed, [phone.last.id])
        XCTAssertNil(relaunched.problem)
        XCTAssertNil(relaunched.waitingText)
    }

    func testExistingGoalOpensWithoutDraft() {
        let phone = Phone()
        phone.model.receive(record: Phone.record(revision: 2))
        phone.model.openHandOver(targetText: "Export")
        XCTAssertEqual(phone.model.form?.goal, "Export settings")
        XCTAssertEqual(phone.model.form?.draft, WatchmanGoalForm.Draft.none)
        XCTAssertTrue(phone.sent.isEmpty)
    }

    // MARK: - Who merges

    /// Nobody chose yet: no pick, no hand-over; the pick goes with it.
    func testMergingNotSetNeedsAPick() async throws {
        let phone = Phone()
        let form = try await phone.openFilled(Phone.record(merging: .notSet))
        XCTAssertTrue(form.asksMerging)
        XCTAssertNil(form.mergePick)
        XCTAssertFalse(form.canSubmit)
        phone.model.submit()
        XCTAssertFalse(phone.sent.contains { $0.kind == .watchmanHandOver })
        form.mergePick = .off
        XCTAssertTrue(form.canSubmit)
        await phone.submit()
        XCTAssertEqual(phone.last.params["auto_merge"], .string("off"))
    }

    func testMergingUnknownOffersNoHandOver() async throws {
        let phone = Phone()
        let form = try await phone.openFilled(Phone.record(merging: .unknown))
        XCTAssertFalse(form.offersSubmit)
        XCTAssertFalse(form.canSubmit)
        XCTAssertEqual(form.mergingLine, WatchmanText.mergingUnknown)
        form.mergePick = .off
        XCTAssertFalse(form.canSubmit)
        phone.model.submit()
        XCTAssertFalse(phone.sent.contains { $0.kind == .watchmanHandOver })
    }

    func testMergingStoredIsReadOnlyAndNotSent() async throws {
        let phone = Phone()
        let form = try await phone.openFilled(Phone.record(merging: .stored(.all)))
        XCTAssertFalse(form.asksMerging)
        XCTAssertEqual(form.mergingLine, "Merging on this project: Watchman merges everything, main included.")
        form.mergePick = .off
        await phone.submit()
        XCTAssertEqual(phone.last.kind, .watchmanHandOver)
        XCTAssertNil(phone.last.params["auto_merge"])
        XCTAssertNil(phone.last.params["only_armed"])
    }

    /// Chosen on the Mac while the sheet asked: the pick is dropped and the stored choice shows. The other way round
    /// the sheet asks again, and a state that stopped reading stops the hand-over.
    func testMergingFollowsTheRecord() async throws {
        let phone = Phone()
        let form = try await phone.openFilled(Phone.record(merging: .notSet))
        form.mergePick = .all
        phone.model.receive(record: Phone.record(merging: .stored(.off)))
        XCTAssertNil(form.mergePick)
        XCTAssertFalse(form.isStale)
        XCTAssertTrue(form.canSubmit)
        phone.model.receive(record: Phone.record(merging: .notSet))
        XCTAssertFalse(form.canSubmit)
        phone.model.receive(record: Phone.record(merging: .unknown))
        XCTAssertFalse(form.offersSubmit)
    }

    func testLimitsLineNamesMainOnlyWhileItIsTheOwners() async throws {
        let phone = Phone()
        let form = try await phone.openFilled(Phone.record(merging: .notSet))
        XCTAssertTrue(form.limitsLine.contains("Merging to main, messages to people and releases stay yours."))
        form.mergePick = .all
        XCTAssertTrue(form.limitsLine.contains("until you take it back. Messages to people and releases stay yours."))
    }

    // MARK: - Who approves

    /// The first hand-over asks only what the project has not stored, pre-filled; later it is one line.
    func testReviewRowsOnFirstHandOverOnlyTheUnsetOnes() async throws {
        let phone = Phone()
        let form = try await phone.openFilled(Phone.record(reviews: Phone.reviews([.me, nil, nil])))
        XCTAssertEqual(form.reviewRows, [.spec, .plan])
        XCTAssertNil(form.approvalsLine)
        XCTAssertEqual(form.reviewHint, "As last saved")
        XCTAssertEqual(form.reviewPick(.spec), .me, "the pre-fill")
        XCTAssertEqual(form.reviewPick(.plan), .watchman)
        XCTAssertTrue(form.canSubmit, "a pre-filled row needs no tap")
        form.pickReview(.spec, .watchman)
        await phone.submit()
        XCTAssertEqual(phone.last.kind, .watchmanHandOver)
        XCTAssertEqual(phone.last.params["reviews"], .object(["spec": .string("watchman"), "plan": .string("watchman")]),
                       "a stored one is never sent")

        let later = Phone()
        let stored = try await later.openFilled(Phone.record(reviews: Phone.reviews([.me, .watchman, .me])))
        XCTAssertEqual(stored.reviewRows, [])
        XCTAssertNil(stored.reviewHint)
        XCTAssertEqual(stored.approvalsLine, "Approvals on this project: design and plan are yours; Watchman approves specs.")
        await later.submit()
        XCTAssertNil(later.last.params["reviews"])
    }

    /// `reviews_unset`: the sentence, the typed text kept, and no Hand over until the record read again shows them.
    func testReviewsUnsetShowsItsSentenceAndWaitsForTheRecord() async throws {
        let phone = Phone()
        let record = Phone.record(reviews: Phone.reviews([nil, nil, nil]))
        let form = try await phone.openFilled(record)
        form.pickReview(.design, .watchman)
        await phone.submit()
        phone.model.receive(rows: [phone.row(nil, .failed, reason: .conflict, message: "tower: unset", code: "reviews_unset")])
        XCTAssertIdentical(phone.model.form, form)
        XCTAssertEqual(form.problem, WatchmanText.reviewsToChoose)
        XCTAssertEqual(form.goal, "Typed goal")
        XCTAssertEqual(form.criteria.map(\.text), ["Typed criterion"])
        XCTAssertFalse(form.canSubmit, "the same record again would be refused again")
        phone.model.receive(record: record)
        XCTAssertFalse(form.canSubmit)
        phone.model.submit()
        XCTAssertEqual(phone.sent.filter { $0.kind == .watchmanHandOver }.count, 1)
        phone.model.receive(record: Phone.record(reviews: Phone.reviews([nil, .me, nil])))
        XCTAssertEqual(form.reviewRows, [.design, .plan])
        XCTAssertEqual(form.reviewPick(.design), .watchman, "the pick stays")
        XCTAssertFalse(form.canSubmit, "a record alone does not lift it: Reload does")
        XCTAssertTrue(phone.model.canReload)
        phone.model.reload()
        XCTAssertTrue(form.canSubmit)
        XCTAssertNil(form.problem)
        XCTAssertEqual(form.goal, "Typed goal")
    }

    /// `reviews_changed`: set elsewhere meanwhile; the sheet says so and shows the record once it arrives.
    func testReviewsChangedShowsItsSentenceAndTheStoredValue() async throws {
        let phone = Phone()
        let form = try await phone.openFilled(Phone.record(reviews: Phone.reviews([nil, .me, .me])))
        form.pickReview(.design, .watchman)
        await phone.submit()
        phone.model.receive(rows: [phone.row(nil, .failed, reason: .conflict, message: "tower: changed", code: "reviews_changed")])
        XCTAssertEqual(form.problem, WatchmanText.reviewsSetElsewhere)
        XCTAssertEqual(form.goal, "Typed goal")
        XCTAssertFalse(form.canSubmit)
        phone.model.receive(record: Phone.record(reviews: Phone.reviews([.me, .me, .me])))
        XCTAssertEqual(form.reviewRows, [])
        XCTAssertEqual(form.approvalsLine, "Approvals on this project: design, spec and plan are yours.")
        XCTAssertFalse(form.canSubmit)
        phone.model.reload()
        XCTAssertTrue(form.canSubmit)
        await phone.submit()
        XCTAssertNil(phone.last.params["reviews"], "a pick for a stored one is not sent")
    }

    /// The record had already moved when the refusal came: Reload needs no other record.
    func testReviewsRefusalAfterTheRecordMovedNeedsOnlyReload() async throws {
        let phone = Phone()
        let form = try await phone.openFilled(Phone.record(reviews: Phone.reviews([nil, .me, .me])))
        await phone.submit()
        phone.model.receive(record: Phone.record(reviews: Phone.reviews([.watchman, .me, .me])))
        phone.model.receive(rows: [phone.row(nil, .failed, reason: .conflict, message: "tower: changed", code: "reviews_changed")])
        XCTAssertEqual(form.problem, WatchmanText.reviewsSetElsewhere)
        XCTAssertFalse(form.canSubmit)
        XCTAssertTrue(phone.model.canReload)
        phone.model.reload()
        XCTAssertTrue(form.canSubmit)
    }

    /// Refused after the sheet closed while the hand-over was on its way: the next sheet says why and waits for Reload.
    func testReviewsRefusalReachingAClosedSheetComesBackWithIt() async throws {
        let phone = Phone()
        let record = Phone.record(reviews: Phone.reviews([nil, .me, .me]))
        let form = try await phone.openFilled(record)
        form.pickReview(.design, .watchman)
        await phone.submit()
        phone.model.receive(rows: [phone.row()])
        phone.model.closeForm()
        phone.model.receive(rows: [phone.row(nil, .failed, reason: .conflict, message: "tower: changed", code: "reviews_changed")])
        phone.model.openHandOver(targetText: "Export")
        let again = try XCTUnwrap(phone.model.form)
        XCTAssertEqual(again.problem, WatchmanText.reviewsSetElsewhere)
        XCTAssertNil(phone.model.problem, "said once, in the sheet")
        XCTAssertEqual(again.goal, "Typed goal")
        XCTAssertEqual(again.reviewPick(.design), .watchman)
        XCTAssertFalse(again.canSubmit)
        phone.model.reload()
        XCTAssertTrue(again.canSubmit)
    }

    /// Refused with the sheet open, then closed and opened again: still waiting for Reload.
    func testReviewsRefusalSurvivesClosingTheSheet() async throws {
        let phone = Phone()
        let form = try await phone.openFilled(Phone.record(reviews: Phone.reviews([nil, nil, nil])))
        await phone.submit()
        phone.model.receive(rows: [phone.row(nil, .failed, reason: .conflict, message: "tower: unset", code: "reviews_unset")])
        XCTAssertFalse(form.canSubmit)
        phone.model.closeForm()
        phone.model.openHandOver(targetText: "Export")
        let again = try XCTUnwrap(phone.model.form)
        XCTAssertEqual(again.problem, WatchmanText.reviewsToChoose)
        XCTAssertEqual(again.goal, "Typed goal")
        XCTAssertFalse(again.canSubmit)
        phone.model.reload()
        XCTAssertTrue(again.canSubmit)
    }

    /// After a relaunch the refused row is all there is: the sheet waits for Reload all the same.
    func testReviewsRefusalAfterARelaunchWaitsForReload() async throws {
        let phone = Phone()
        let record = Phone.record(reviews: Phone.reviews([nil, nil, .me]))
        _ = try await phone.openFilled(record)
        await phone.submit()
        let sent = phone.last

        let relaunched = Phone()
        relaunched.model.receive(record: record)
        relaunched.model.receive(rows: [phone.row(sent, .failed, reason: .conflict, message: "tower: unset", code: "reviews_unset")])
        relaunched.model.openHandOver(targetText: "Export")
        let restored = try XCTUnwrap(relaunched.model.form)
        XCTAssertEqual(restored.problem, WatchmanText.reviewsToChoose)
        XCTAssertEqual(restored.goal, "Typed goal")
        XCTAssertFalse(restored.canSubmit, "no send on a record nobody read again")
        relaunched.model.reload()
        XCTAssertTrue(restored.canSubmit)
    }

    /// `reviews_changed` while other rows are still asked: the choice made elsewhere is shown next to them.
    func testReviewsChangedElsewhereShownNextToTheUnsetRows() async throws {
        let phone = Phone()
        let form = try await phone.openFilled(Phone.record(reviews: Phone.reviews([nil, nil, .me])))
        form.pickReview(.design, .me)
        await phone.submit()
        phone.model.receive(record: Phone.record(reviews: Phone.reviews([.watchman, nil, .me])))
        phone.model.receive(rows: [phone.row(nil, .failed, reason: .conflict, message: "tower: changed", code: "reviews_changed")])
        XCTAssertEqual(form.reviewRows, [.spec])
        XCTAssertNil(form.approvalsLine)
        XCTAssertEqual(form.reviewsSetMeanwhile, "Set elsewhere meanwhile: Design — Watchman.")
        XCTAssertFalse(form.canSubmit)
        phone.model.reload()
        XCTAssertTrue(form.canSubmit)
        XCTAssertEqual(form.reviewsSetMeanwhile, "Set elsewhere meanwhile: Design — Watchman.", "still shown after Reload")
        await phone.submit()
        XCTAssertEqual(phone.last.params["reviews"], .object(["spec": .string("me")]))
    }

    /// Changed elsewhere and back again (A→B→A): the record is what was sent, and only Reload lifts the wait.
    func testReviewsCheckLiftsOnReloadEvenWhenTheRecordCameBack() async throws {
        let phone = Phone()
        let record = Phone.record(reviews: Phone.reviews([nil, .me, .me]))
        let form = try await phone.openFilled(record)
        await phone.submit()
        phone.model.receive(record: Phone.record(reviews: Phone.reviews([.watchman, .me, .me])))
        phone.model.receive(record: record)
        phone.model.receive(rows: [phone.row(nil, .failed, reason: .conflict, message: "tower: changed", code: "reviews_changed")])
        XCTAssertFalse(form.canSubmit)
        XCTAssertTrue(phone.model.canReload)
        phone.model.reload()
        XCTAssertTrue(form.canSubmit)
    }

    /// A new hint alone is not a read of who approves.
    func testReviewsHintChangeDoesNotLiftTheWait() async throws {
        let phone = Phone()
        let form = try await phone.openFilled(Phone.record(reviews: Phone.reviews([nil, nil, nil])))
        await phone.submit()
        phone.model.receive(rows: [phone.row(nil, .failed, reason: .conflict, message: "tower: unset", code: "reviews_unset")])
        phone.model.receive(record: Phone.record(reviews: Phone.reviews([nil, nil, nil], hint: "From project acme")))
        XCTAssertFalse(form.canSubmit)
        XCTAssertEqual(form.reviewHint, "From project acme")
    }

    /// While the Mac has not answered, the rows show what went, not a pre-fill that changed meanwhile.
    func testWaitingHandOverShowsTheSentValuesNotANewPreFill() async throws {
        let phone = Phone()
        let form = try await phone.openFilled(Phone.record(reviews: Phone.reviews([nil, nil, nil])))
        form.pickReview(.spec, .watchman)
        await phone.submit()
        phone.model.receive(rows: [phone.row()])
        phone.model.receive(record: Phone.record(reviews: Phone.reviews([.me, nil, nil], preFill: [.watchman, .watchman, .me])))
        XCTAssertTrue(form.isReadOnly)
        XCTAssertEqual(form.reviewRows, [.design, .spec, .plan], "the rows it sent")
        XCTAssertEqual(form.reviewPick(.design), .me, "the untouched pre-fill as sent")
        XCTAssertEqual(form.reviewPick(.spec), .watchman)
        XCTAssertEqual(form.reviewPick(.plan), .watchman)
    }

    /// A record whose who-approves cannot be read: never a guess, and no hand-over from here.
    func testUnreadableReviewsBlockHandOver() async throws {
        let phone = Phone()
        let form = try await phone.openFilled(Phone.record(reviewsUnreadable: true))
        XCTAssertEqual(form.reviewRows, [])
        XCTAssertNil(form.approvalsLine)
        XCTAssertEqual(form.reviewsUnreadableLine, WatchmanText.reviewsUnreadable)
        XCTAssertFalse(form.canSubmit)
        phone.model.receive(record: Phone.record(reviews: Phone.reviews([.me, .me, .me])))
        XCTAssertNil(form.reviewsUnreadableLine)
        XCTAssertTrue(form.canSubmit)

        let armed = Phone()
        armed.model.receive(record: Phone.record(armed: true, reviewsUnreadable: true))
        armed.model.openGoal(targetText: "Export")
        await armed.model.sending?.value
        let edit = try XCTUnwrap(armed.model.form)
        edit.goal = "Typed goal"
        edit.criteria = [.init(text: "Typed criterion")]
        XCTAssertNil(edit.reviewsUnreadableLine, "C7: a goal edit never waits for who approves")
        XCTAssertTrue(edit.canSubmit)
    }

    /// C7: a hand-over refused for who approves, then armed elsewhere: the next sheet is a goal edit, which saves
    /// whatever the record says about who approves (stored, absent or unreadable), and Undo of a Take back is not held.
    func testKeptReviewsRefusalDoesNotHoldAGoalEdit() async throws {
        let armedRecords: [(String, WatchmanSession)] = [
            ("with reviews", Phone.record(armed: true, reviews: Phone.reviews([nil, nil, nil]))),
            ("without reviews", Phone.record(armed: true)),
            ("unreadable reviews", Phone.record(armed: true, reviewsUnreadable: true))
        ]
        for (name, armed) in armedRecords {
            let phone = Phone()
            _ = try await phone.openFilled(Phone.record(reviews: Phone.reviews([nil, nil, nil])))
            await phone.submit()
            phone.model.receive(rows: [phone.row()])
            phone.model.closeForm()
            phone.model.receive(rows: [phone.row(nil, .failed, reason: .conflict, message: "tower: unset", code: "reviews_unset")])
            phone.model.receive(record: armed)
            phone.model.openGoal(targetText: "Export")
            await phone.model.sending?.value
            let edit = try XCTUnwrap(phone.model.form, name)
            XCTAssertEqual(edit.purpose, .goalOfArmed, name)
            XCTAssertEqual(edit.goal, "Typed goal", name)
            XCTAssertFalse(edit.waitsForReviews, name)
            XCTAssertNotEqual(edit.problem, WatchmanText.reviewsToChoose, name)
            XCTAssertTrue(edit.canSubmit, name)
            await phone.submit()
            XCTAssertEqual(phone.last.kind, .watchmanGoalEdit, name)
        }

        let undo = Phone()
        _ = try await undo.openFilled(Phone.record(revision: 1, reviews: Phone.reviews([nil, nil, nil])))
        await undo.submit()
        undo.model.receive(rows: [undo.row(nil, .failed, reason: .conflict, message: "tower: unset", code: "reviews_unset")])
        undo.model.closeForm()
        undo.model.receive(record: Phone.record(armed: true, revision: 1))
        undo.model.takeBack()
        await undo.model.sending?.value
        undo.model.receiveApplied(undo.action(result: ["taken_at": .string("2026-12-10T09:30:00Z")]))
        undo.model.receive(record: Phone.record(revision: 1))
        undo.model.undo()
        await undo.model.sending?.value
        XCTAssertEqual(undo.last.kind, .watchmanUndoTakeBack)
    }

    /// A phone without the `permissions` grant: the tower's reason, and the typed text and picks stay.
    func testHandOverWithoutTheGrantShowsTheRefusal() async throws {
        let phone = Phone()
        let refusal = "This phone is not allowed to decide for Watchman."
        let form = try await phone.openFilled(Phone.record(reviews: Phone.reviews([nil, nil, nil])))
        form.pickReview(.plan, .me)
        await phone.submit()
        phone.model.receive(rows: [phone.row(nil, .failed, reason: .deviceNotAllowed, message: refusal)])
        XCTAssertEqual(form.problem, refusal)
        XCTAssertEqual(form.reviewPick(.plan), .me)
        XCTAssertEqual(form.goal, "Typed goal")
        XCTAssertTrue(form.canSubmit, "not about who approves: sending again is up to the owner")
    }

    /// A hand-over waiting for the Mac shows what it sends; refused after the sheet closed, or after a relaunch,
    /// the next sheet has the same choices.
    func testWaitingHandOverKeepsItsChoices() async throws {
        let phone = Phone()
        let record = Phone.record(reviews: Phone.reviews([nil, nil, nil]))
        let form = try await phone.openFilled(record)
        form.pickReview(.spec, .watchman)
        form.pickReview(.plan, .me)
        await phone.submit()
        phone.model.receive(rows: [phone.row()])
        XCTAssertTrue(form.isReadOnly)
        XCTAssertEqual(form.reviewPick(.spec), .watchman)
        phone.model.closeForm()
        let sent = phone.last
        phone.model.receive(rows: [phone.row(nil, .failed, reason: .writeFailed, message: "Couldn't save.")])
        phone.model.openHandOver(targetText: "Export")
        let again = try XCTUnwrap(phone.model.form)
        XCTAssertEqual(again.goal, "Typed goal")
        XCTAssertEqual(again.reviewPick(.spec), .watchman)
        XCTAssertEqual(again.reviewPick(.plan), .me)

        let relaunched = Phone()
        relaunched.model.receive(record: record)
        relaunched.model.receive(rows: [phone.row(sent, .failed, reason: .writeFailed, message: "Couldn't save.")])
        relaunched.model.openHandOver(targetText: "Export")
        let restored = try XCTUnwrap(relaunched.model.form)
        XCTAssertEqual(restored.reviewPick(.spec), .watchman)
        XCTAssertEqual(restored.reviewPick(.plan), .me)
        XCTAssertEqual(restored.reviewPick(.design), .me, "the pre-fill, as it was sent")
    }

    /// An older Mac sends no reviews and does not ask for them: no rows, no line, Hand over as before. Updated
    /// meanwhile, it refuses with `reviews_unset`, and the rows show once its new record arrives.
    func testHandOverWithoutReviewsInTheRecord() async throws {
        let phone = Phone()
        let form = try await phone.openFilled(Phone.record())
        XCTAssertEqual(form.reviewRows, [])
        XCTAssertNil(form.approvalsLine)
        XCTAssertNil(form.reviewHint)
        XCTAssertTrue(form.canSubmit)
        await phone.submit()
        XCTAssertNil(phone.last.params["reviews"])
        phone.model.receive(rows: [phone.row(nil, .failed, reason: .conflict, message: "tower: unset", code: "reviews_unset")])
        XCTAssertEqual(form.problem, WatchmanText.reviewsToChoose)
        XCTAssertEqual(form.goal, "Typed goal")
        XCTAssertEqual(form.reviewRows, [])
        XCTAssertFalse(form.canSubmit)
        XCTAssertFalse(phone.model.canReload, "nothing to read yet")
        phone.model.receive(record: Phone.record(reviews: Phone.reviews([nil, nil, nil])))
        XCTAssertEqual(form.reviewRows, [.design, .spec, .plan])
        XCTAssertFalse(form.canSubmit)
        phone.model.reload()
        XCTAssertTrue(form.canSubmit)
        await phone.submit()
        XCTAssertEqual(phone.last.params["reviews"],
                       .object(["design": .string("me"), "spec": .string("me"), "plan": .string("watchman")]))
    }

    /// C7: a goal for a session Watchman already has, and Undo of a Take back, never ask who approves.
    func testGoalEditAndUndoNeedNoReviewChoice() async throws {
        let phone = Phone()
        phone.model.receive(record: Phone.record(armed: true, reviews: Phone.reviews([nil, nil, nil])))
        phone.model.openGoal(targetText: "Export")
        await phone.model.sending?.value
        let form = try XCTUnwrap(phone.model.form)
        XCTAssertEqual(form.purpose, .goalOfArmed)
        XCTAssertEqual(form.reviewRows, [])
        XCTAssertNil(form.approvalsLine)
        form.goal = "Typed goal"
        form.criteria = [.init(text: "Typed criterion")]
        XCTAssertTrue(form.canSubmit)
        await phone.submit()
        XCTAssertEqual(phone.last.kind, .watchmanGoalEdit)
        XCTAssertNil(phone.last.params["reviews"])

        let undo = Phone()
        undo.model.receive(record: Phone.record(armed: true, revision: 1, reviews: Phone.reviews([nil, nil, nil])))
        undo.model.takeBack()
        await undo.model.sending?.value
        undo.model.receiveApplied(undo.action(result: ["taken_at": .string("2026-12-10T09:30:00Z")]))
        undo.model.receive(record: Phone.record(revision: 1, reviews: Phone.reviews([nil, nil, nil])))
        undo.model.undo()
        await undo.model.sending?.value
        XCTAssertEqual(undo.last.kind, .watchmanUndoTakeBack)
        XCTAssertEqual(undo.last.params, ["taken_at": .string("2026-12-10T09:30:00Z")])
    }

    // MARK: - The form's limits

    func testFormRefusesWhatTheTowerWould() async throws {
        let phone = Phone()
        let form = try await phone.openFilled()
        form.goal = String(repeating: "a", count: 501)
        XCTAssertEqual(form.goalProblem, "The goal has 501 characters, at most 500 are kept")
        XCTAssertFalse(form.canSubmit)
        form.goal = "  "
        XCTAssertFalse(form.canSubmit)
        form.goal = " Goal "
        form.criteria = [.init(text: "A"), .init(text: " A "), .init(text: " ")]
        XCTAssertEqual(form.criteriaProblem, "Criterion repeats: A")
        form.criteria = [.init(text: String(repeating: "b", count: 301))]
        XCTAssertEqual(form.criteriaProblem, "A criterion has 301 characters, at most 300 are kept")
        form.criteria = (0..<13).map { .init(text: "c\($0)") }
        XCTAssertEqual(form.criteriaProblem, "13 criteria, at most 12 are kept")
        form.criteria = [.init(text: " A "), .init(text: "")]
        await phone.submit()
        XCTAssertEqual(phone.last.params["goal"], .string("Goal"))
        XCTAssertEqual(phone.last.params["criteria"], .array([.string("A")]))
    }

    // MARK: - The instruction

    /// The instruction goes alone, on a kind of its own: the goal, its revision and its end stay as they are.
    func testInstructionEditSendsOnlyTheInstruction() async throws {
        let phone = Phone()
        phone.model.receive(record: Phone.record(armed: true, instruction: "Old", revision: 3, merging: .unknown))
        phone.model.openInstruction()
        let form = try XCTUnwrap(phone.model.form)
        XCTAssertEqual(form.instruction, "Old")
        XCTAssertTrue(form.canSubmit)
        form.instruction = " New "
        // The goal moved: the instruction does not care.
        phone.model.receive(record: Phone.record(armed: true, instruction: "Old", revision: 4, goal: "Theirs", merging: .unknown))
        XCTAssertFalse(form.isStale)
        await phone.submit()
        XCTAssertEqual(phone.last.kind, .watchmanInstructionEdit)
        XCTAssertEqual(phone.last.entity, "terminal_session-412")
        XCTAssertEqual(phone.last.params, ["instruction": .string("New")])
        XCTAssertTrue(phone.model.canEditGoal, "the goal is not being written")
        phone.model.receive(rows: [phone.row(nil, .failed, reason: .conflict, message: "Taken back", code: "taken_back")])
        XCTAssertEqual(form.instruction, " New ")
        XCTAssertEqual(form.problem, WatchmanText.instructionTakenBack)
        XCTAssertFalse(form.canSubmit)
    }

    /// The spec's sentences, not the tower's, for the conflicts it names.
    func testRefusalCodesUseTheSpecCopy() async throws {
        let phone = Phone()
        phone.model.receive(record: Phone.record(armed: true, revision: 3))
        phone.model.openGoal(targetText: "")
        try XCTUnwrap(phone.model.form).goal = "Mine"
        await phone.submit()
        phone.model.closeForm()
        phone.model.receive(rows: [phone.row(nil, .failed, reason: .conflict, message: "tower: stale", code: "stale")])
        XCTAssertEqual(phone.model.problem, WatchmanText.changedElsewhere)
        phone.model.dismissProblem()

        let other = Phone()
        _ = try await other.openFilled()
        await other.submit()
        other.model.closeForm()
        other.model.receive(rows: [other.row(nil, .failed, reason: .conflict, message: "tower: taken", code: "taken_back")])
        XCTAssertEqual(other.model.problem, WatchmanText.handOverTakenBack)
    }

    /// A kept text taken into a sheet is the sheet's: once that sheet's save lands, it never comes back.
    func testRestoredDraftNeverComesBack() async throws {
        let phone = Phone()
        phone.model.receive(record: Phone.record(armed: true, instruction: "Old", revision: 1))
        phone.model.openGoal(targetText: "")
        try XCTUnwrap(phone.model.form).goal = "Draft"
        phone.model.closeForm()
        phone.model.openGoal(targetText: "")
        let form = try XCTUnwrap(phone.model.form)
        XCTAssertEqual(form.goal, "Draft")
        form.goal = "Final"
        await phone.submit()
        phone.model.receiveApplied(phone.action(result: ["revision": .integer(2)]))
        phone.model.receive(record: Phone.record(armed: true, instruction: "Old", revision: 2, goal: "Final"))
        phone.model.openGoal(targetText: "")
        XCTAssertEqual(phone.model.form?.goal, "Final")
        phone.model.closeForm()

        phone.model.openInstruction()
        try XCTUnwrap(phone.model.form).instruction = "Draft"
        phone.model.closeForm()
        phone.model.openInstruction()
        try XCTUnwrap(phone.model.form).instruction = "Final"
        await phone.submit()
        phone.model.receiveApplied(phone.action())
        phone.model.receive(record: Phone.record(armed: true, instruction: "Final", revision: 2, goal: "Final"))
        phone.model.openInstruction()
        XCTAssertEqual(phone.model.form?.instruction, "Final")
    }

    /// A restored text over a goal saved elsewhere since: the sheet is not stale, and still has the saved goal to show.
    func testRestoredOverAGoalSavedElsewhereKeepsItToShow() async throws {
        let phone = Phone()
        phone.model.receive(record: Phone.record(armed: true, revision: 1))
        phone.model.openGoal(targetText: "")
        try XCTUnwrap(phone.model.form).goal = "Mine"
        phone.model.closeForm()
        phone.model.receive(record: Phone.record(armed: true, revision: 2, goal: "Theirs"))
        phone.model.openGoal(targetText: "")
        let form = try XCTUnwrap(phone.model.form)
        XCTAssertFalse(form.isStale)
        XCTAssertEqual(form.goal, "Mine")
        XCTAssertEqual(form.savedElsewhere?.goal, "Theirs")
    }

    /// What is on its way stays as it was sent; the list's drag moves criteria otherwise.
    func testFieldsAreReadOnlyWhileSendingAndCriteriaMove() async throws {
        let phone = Phone()
        phone.model.receive(record: Phone.record(armed: true, revision: 1, criteria: ["A", "B", "C"]))
        phone.model.openGoal(targetText: "")
        let form = try XCTUnwrap(phone.model.form)
        XCTAssertFalse(form.isReadOnly)
        form.moveCriteria(fromOffsets: IndexSet(integer: 0), toOffset: 3)
        XCTAssertEqual(form.criteria.map(\.text), ["B", "C", "A"])
        form.moveCriteria(fromOffsets: IndexSet([1, 2]), toOffset: 0)
        XCTAssertEqual(form.criteria.map(\.text), ["C", "A", "B"])
        await phone.submit()
        XCTAssertEqual(phone.last.params["criteria"], .array([.string("C"), .string("A"), .string("B")]))
        XCTAssertTrue(form.isReadOnly)
        form.moveCriteria(fromOffsets: IndexSet(integer: 0), toOffset: 3)
        XCTAssertEqual(form.criteria.map(\.text), ["C", "A", "B"])
    }

    func testInstructionLimit() throws {
        let phone = Phone()
        phone.model.receive(record: Phone.record(armed: true, revision: 3))
        phone.model.openInstruction()
        let form = try XCTUnwrap(phone.model.form)
        form.instruction = String(repeating: "a", count: 2001)
        XCTAssertFalse(form.canSubmit)
    }

    // MARK: - Goal reached

    func testGoalReachedShowsUntilTheNextEdit() {
        let phone = Phone()
        let end = Date(timeIntervalSince1970: 1_764_999_000)
        phone.model.receive(record: Phone.record(revision: 3, reachedAt: end))
        XCTAssertEqual(phone.model.screen, .workchat)
        XCTAssertNotNil(phone.model.reachedGoal)
        phone.model.receive(record: Phone.record(armed: true, armedTargetID: 300, revision: 3, reachedAt: end))
        XCTAssertEqual(phone.model.screen, .watchman, "still held through a target above")
        XCTAssertNil(phone.model.reachedGoal)
        phone.model.receive(record: Phone.record(revision: 4))
        XCTAssertNil(phone.model.reachedGoal)
    }

    /// "New goal…" opens the hand-over: without one to open there is no button.
    func testTheReachedCardOffersANewGoalOnlyWithAHandOver() async {
        let phone = Phone()
        phone.model.receive(record: Phone.record(revision: 3, reachedAt: Date(timeIntervalSince1970: 1_764_999_000)))
        XCTAssertEqual(phone.model.reachedActions, [.finish, .newGoal])
        phone.model.receive(agent: .init(rawValue: "newer"))
        XCTAssertNotNil(phone.model.reachedGoal)
        XCTAssertEqual(phone.model.reachedActions, [.finish], "an agent Watchman does not take")
        phone.model.receive(agent: .init(rawValue: "opencode"))
        XCTAssertEqual(phone.model.reachedActions, [.finish, .newGoal])
        phone.model.receive(agent: nil)
        XCTAssertEqual(phone.model.reachedActions, [.finish], "its terminal_session record is not here yet")
        phone.model.receive(agent: .codexCLI)
        XCTAssertEqual(phone.model.reachedActions, [.finish, .newGoal])
    }

    /// A row of another session is none of this one's business.
    func testOtherSessionsRowsAreIgnored() async {
        let phone = Phone()
        phone.model.receive(record: Phone.record(armed: true, revision: 1))
        phone.model.takeBack()
        await phone.model.sending?.value
        let other = WatchmanSessionViewModel(
            sessionID: 9, link: .init(send: { _, _, _, _ in }, dismiss: { _ in }, withdraw: { _ in }, sendError: { _ in "" }, undelivered: { "" }))
        other.receive(rows: [phone.row()])
        other.receiveApplied(phone.action())
        XCTAssertNil(other.waitingText)
        XCTAssertNil(other.toast)
    }
}
