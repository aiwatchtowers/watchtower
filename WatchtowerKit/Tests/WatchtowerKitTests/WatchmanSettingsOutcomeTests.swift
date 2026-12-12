import Foundation
@testable import WatchtowerSync
import XCTest
@testable import WatchtowerKit

/// How a Watchman save ends when the record, the echo and the owner's next edits cross: what holds, what comes back
/// and what the time limits decide.
@MainActor
final class WatchmanSettingsOutcomeTests: XCTestCase {
    private typealias Phone = WatchmanTestPhone

    private func project(_ value: String, goal: String = "") -> Data {
        Phone.payload(value: value, source: "project", goal: goal)
    }

    // MARK: An applied save gives way

    /// The Mac set the old value again before the phone saw the record of its save: only the limit can tell.
    func testAppliedSaveEndsAtItsLimitWithoutARecord() async {
        let phone = Phone(value: "off", source: "project", goal: "Old goal")
        phone.model.editGoal("New goal")
        phone.model.setAutoMerge(.all)
        await phone.model.sending?.value
        phone.model.receiveApplied(phone.row().action)
        phone.source.publish(project("off", goal: "Old goal"))
        phone.clock.advance(599)
        phone.source.publish(project("off", goal: "Old goal"))
        XCTAssertEqual(phone.model.autoMerge, .all)
        XCTAssertEqual(phone.model.goal, "New goal")
        await phone.passLimit(1)
        XCTAssertEqual(phone.model.autoMerge, .off)
        XCTAssertEqual(phone.model.goal, "Old goal")
        XCTAssertNil(phone.model.problem)
        XCTAssertEqual(phone.withdrawn, [])
    }

    func testRecordsBeforeALateEchoCount() async {
        let phone = Phone(value: "off", source: "project", goal: "Old goal")
        phone.model.editGoal("New goal")
        phone.model.setAutoMerge(.all)
        await phone.model.sending?.value
        phone.source.publish(project("all", goal: "New goal"))
        phone.source.publish(project("off", goal: "Old goal"))
        XCTAssertEqual(phone.model.autoMerge, .all, "not answered yet")
        phone.model.receiveApplied(phone.row().action)
        XCTAssertEqual(phone.model.autoMerge, .off)
        XCTAssertEqual(phone.model.goal, "Old goal")
    }

    /// The tower had applied the first one, so it answers the Retry from its ledger and writes nothing.
    func testRetryAnsweredWithoutAWriteEndsAtItsLimit() async {
        let phone = Phone(value: "off", source: "project")
        phone.model.setAutoMerge(.all)
        await phone.model.sending?.value
        phone.model.receive(rows: [phone.row(.failed, message: "x", delivery: .undelivered)])
        let again = phone.row(id: "again")
        phone.model.receive(rows: [again])
        phone.model.receiveApplied(again.action)
        XCTAssertEqual(phone.model.autoMerge, .all)
        await phone.passLimit()
        XCTAssertEqual(phone.model.autoMerge, .off)
    }

    func testMergeAndGoalSettleSeparately() async {
        let phone = Phone(value: "off", source: "project", goal: "Old goal")
        phone.model.editGoal("New goal")
        phone.model.setAutoMerge(.all)
        await phone.model.sending?.value
        phone.model.receiveApplied(phone.row().action)
        phone.source.publish(project("umbrella", goal: "Old goal"))
        XCTAssertEqual(phone.model.autoMerge, .umbrella)
        XCTAssertEqual(phone.model.goal, "New goal", "the goal's record did not move")
    }

    // MARK: A second save before the record

    func testSecondSaveKeepsTheAppliedFirst() async {
        let phone = Phone(goal: "Old goal")
        phone.model.pick(.off)
        phone.model.save()
        await phone.model.sending?.value
        phone.model.receiveApplied(phone.row().action)
        phone.model.editGoal("New goal")
        phone.model.saveGoal()
        await phone.model.sending?.value
        XCTAssertTrue(phone.model.isSaving)
        XCTAssertEqual(phone.model.autoMerge, .off)
        XCTAssertFalse(phone.model.needsSetup, "the card does not come back")

        phone.model.receive(rows: [phone.row(.failed, reason: .writeFailed, message: "Couldn't save.")])
        XCTAssertEqual(phone.model.problem, "Couldn't save.")
        XCTAssertEqual(phone.model.autoMerge, .off, "the first save was applied")
        XCTAssertFalse(phone.model.needsSetup)
        phone.model.forgetSeenFailure()
        XCTAssertEqual(phone.model.goal, "Old goal")
    }

    func testSecondSaveOfTheSameField() async {
        let phone = Phone(value: "off", source: "project")
        phone.model.setAutoMerge(.umbrella)
        await phone.model.sending?.value
        phone.model.receiveApplied(phone.row().action)
        phone.model.setAutoMerge(.all)
        await phone.model.sending?.value
        phone.model.receiveApplied(phone.row().action)
        phone.source.publish(project("umbrella"))
        XCTAssertEqual(phone.model.autoMerge, .all, "the first save's record says nothing about the second")
        phone.source.publish(project("off"))
        XCTAssertEqual(phone.model.autoMerge, .off)
    }

    /// Both saves applied, and the first record after them is neither's: somebody changed the field on the Mac.
    func testRecordOfNeitherSaveOverridesBoth() async {
        let phone = Phone(value: "off", source: "project", goal: "Old goal")
        for goal in ["First goal", "Second goal"] {
            phone.model.editGoal(goal)
            phone.model.saveGoal()
            await phone.model.sending?.value
            phone.model.receiveApplied(phone.row().action)
        }
        XCTAssertEqual(phone.model.goal, "Second goal")
        phone.source.publish(Phone.payload(value: "off", source: "project", goal: "Goal from the Mac"))
        XCTAssertEqual(phone.model.goal, "Goal from the Mac")
    }

    /// Three saves applied and only the first one's record came: it counts against neither of the later two.
    func testFirstSavesRecordDoesNotEndTheThird() async {
        let phone = Phone(value: "off", source: "project", goal: "Old goal")
        for goal in ["First goal", "Second goal", "Third goal"] {
            if goal == "Third goal" { phone.clock.advance(300) }
            phone.model.editGoal(goal)
            phone.model.saveGoal()
            await phone.model.sending?.value
            phone.model.receiveApplied(phone.row().action)
        }
        phone.source.publish(Phone.payload(value: "off", source: "project", goal: "First goal"))
        XCTAssertEqual(phone.model.goal, "Third goal")
        await phone.passLimit(300)
        XCTAssertEqual(phone.model.goal, "Third goal", "only the second save is at its limit")
        await phone.passLimit(300)
        XCTAssertEqual(phone.model.goal, "First goal")
    }

    func testFailedSecondSaveOfTheSameFieldShowsTheFirst() async {
        let phone = Phone(value: "off", source: "project")
        phone.model.setAutoMerge(.umbrella)
        await phone.model.sending?.value
        phone.model.receiveApplied(phone.row().action)
        phone.model.setAutoMerge(.all)
        await phone.model.sending?.value
        phone.model.receive(rows: [phone.row(.failed, reason: .writeFailed, message: "Couldn't save.")])
        XCTAssertEqual(phone.model.autoMerge, .umbrella)
    }

    // MARK: The pick and the text come back

    func testEveryFailureGivesThePickBack() async {
        let failures: [(String, @MainActor (Phone) async -> Void)] = [
            ("refused", { $0.model.receive(rows: [$0.row(.failed, reason: .writeFailed, message: "x")]) }),
            ("undelivered", { $0.model.receive(rows: [$0.row(.failed, delivery: .undelivered)]) }),
            ("no answer", { await $0.passLimit() })
        ]
        for (name, fail) in failures {
            let phone = Phone(preFill: "umbrella")
            phone.model.pick(.off)
            phone.model.save()
            await phone.model.sending?.value
            await fail(phone)
            XCTAssertEqual(phone.model.choice, .off, name)
            phone.model.save()
            await phone.model.sending?.value
            XCTAssertEqual(phone.sent.map(\.params.autoMerge), [.off, .off], name)
        }
    }

    func testSendErrorGivesThePickBackUntilSeen() async {
        let phone = Phone(preFill: "umbrella")
        phone.error = URLError(.cannotOpenFile)
        phone.model.pick(.off)
        phone.model.save()
        await phone.model.sending?.value
        XCTAssertEqual(phone.model.problem, "Not sent")
        XCTAssertEqual(phone.model.choice, .off)
        phone.model.forgetSeenFailure()
        XCTAssertEqual(phone.model.choice, .umbrella)
        XCTAssertNil(phone.model.problem)
    }

    func testForgettingKeepsWhatChangedSinceTheRefusal() async {
        let phone = Phone(preFill: "umbrella")
        phone.model.pick(.all)
        phone.model.editGoal("Refused goal")
        phone.model.save()
        await phone.model.sending?.value
        phone.model.receive(rows: [phone.row(.failed, reason: .writeFailed, message: "x")])
        phone.model.pick(.off)
        phone.model.editGoal("Typed later")
        phone.model.forgetSeenFailure()
        XCTAssertEqual(phone.model.choice, .off)
        XCTAssertEqual(phone.model.goal, "Typed later")
        XCTAssertNil(phone.model.problem)
    }

    /// SwiftUI may run the field's and the screen's `onDisappear` in either order.
    func testLeavingTheScreenEndsTheSameInBothOrders() async {
        for typed in [nil, "Typed later"] {
            for fieldFirst in [true, false] {
                let phone = Phone(value: "off", source: "project", goal: "Old goal")
                phone.model.editGoal("Refused goal")
                phone.model.saveGoal()
                await phone.model.sending?.value
                let refused = phone.row(.failed, reason: .writeFailed, message: "x")
                phone.model.receive(rows: [refused])
                if let typed { phone.model.editGoal(typed) }
                if fieldFirst {
                    phone.model.leaveGoal()
                    phone.model.forgetSeenFailure()
                } else {
                    phone.model.forgetSeenFailure()
                    phone.model.leaveGoal()
                }
                await phone.model.sending?.value
                let order = "typed \(typed ?? "nothing"), field first: \(fieldFirst)"
                XCTAssertEqual(phone.sent.map(\.params.params.goal), ["Refused goal"] + (typed.map { [$0] } ?? []), order)
                XCTAssertEqual(phone.model.goal, typed ?? "Old goal", order)
                XCTAssertEqual(phone.model.isSaving, typed != nil, order)
                XCTAssertEqual(phone.dismissed, [refused.id], order)
                XCTAssertNil(phone.model.problem, order)
            }
        }
    }

    func testReturnSendsARefusedGoalAgain() async {
        let phone = Phone(value: "off", source: "project")
        phone.model.editGoal("New goal")
        phone.model.saveGoal()
        await phone.model.sending?.value
        phone.model.receive(rows: [phone.row(.failed, reason: .writeFailed, message: "x")])
        phone.model.leaveGoal()
        XCTAssertFalse(phone.model.isSaving)
        phone.model.saveGoal()
        await phone.model.sending?.value
        XCTAssertEqual(phone.sent.map(\.params.params.goal), ["New goal", "New goal"])
    }

    // MARK: Older failed rows

    func testGoalSaveKeepsAnOlderFailedMergeChoice() async {
        let phone = Phone(value: "off", source: "project")
        phone.model.setAutoMerge(.all)
        await phone.model.sending?.value
        let merge = phone.row(.failed, message: "x", delivery: .undelivered)
        phone.model.receive(rows: [merge])
        phone.clock.advance(1)
        phone.model.editGoal("New goal")
        phone.model.saveGoal()
        await phone.model.sending?.value
        XCTAssertEqual(phone.dismissed, [])
        phone.model.receiveApplied(phone.row().action)
        phone.model.receive(rows: [merge])
        XCTAssertEqual(phone.model.problem, "Not delivered")

        phone.model.setAutoMerge(.umbrella)
        await phone.model.sending?.value
        XCTAssertEqual(phone.dismissed, [merge.id], "a save of the same field replaces it")
    }

    /// Its Retry would write the old merge choice over the new one.
    func testMergeSaveReplacesAFailedSaveOfBothFields() async {
        let phone = Phone(value: "umbrella", source: "project", goal: "Old goal")
        phone.model.editGoal("New goal")
        phone.model.setAutoMerge(.all)
        await phone.model.sending?.value
        let both = phone.row(.failed, message: "x", delivery: .undelivered)
        phone.model.receive(rows: [both])
        phone.model.editGoal("Old goal")
        phone.model.setAutoMerge(.off)
        await phone.model.sending?.value
        XCTAssertNil(phone.sent[1].params.params.goal)
        XCTAssertEqual(phone.dismissed, [both.id])
        phone.model.receiveApplied(phone.row().action)
        XCTAssertNil(phone.model.problem)
        XCTAssertEqual(phone.model.autoMerge, .off)
    }

    func testGoalSaveReplacesAFailedSaveOfBothFields() async {
        let phone = Phone(value: "all", preFill: "umbrella")
        phone.model.pick(.off)
        phone.model.editGoal("First goal")
        phone.model.save()
        await phone.model.sending?.value
        let both = phone.row(.failed, message: "x", delivery: .undelivered)
        phone.model.receive(rows: [both])
        phone.model.editGoal("Second goal")
        phone.model.saveGoal()
        await phone.model.sending?.value
        XCTAssertNil(phone.sent[1].params.autoMerge)
        XCTAssertEqual(phone.dismissed, [both.id])
        phone.model.receiveApplied(phone.row().action)
        phone.model.receive(rows: [])
        XCTAssertNil(phone.model.problem)
        XCTAssertEqual(phone.model.autoMerge, .all, "the stored value is in force")
        XCTAssertEqual(phone.model.choice, .off, "the pick stays in the card")
    }

    func testMergeSaveKeepsAnOlderFailedGoal() async {
        let phone = Phone(value: "off", source: "project", goal: "Old goal")
        phone.model.editGoal("New goal")
        phone.model.saveGoal()
        await phone.model.sending?.value
        let goal = phone.row(.failed, message: "x", delivery: .undelivered)
        phone.model.receive(rows: [goal])
        phone.model.editGoal("Old goal")
        phone.model.setAutoMerge(.all)
        await phone.model.sending?.value
        phone.model.receiveApplied(phone.row().action)
        XCTAssertEqual(phone.dismissed, [])
        XCTAssertEqual(phone.model.problem, "Not delivered")
        phone.model.receive(rows: [phone.row(at: 0, id: "again")])
        XCTAssertTrue(phone.model.isSaving)
        XCTAssertEqual(phone.model.goal, "New goal")
        XCTAssertEqual(phone.model.autoMerge, .all)
    }

    func testTheNewestFailureIsShown() async {
        let phone = Phone(value: "off", source: "project")
        phone.model.setAutoMerge(.all)
        await phone.model.sending?.value
        await phone.passLimit()
        phone.model.editGoal("New goal")
        phone.model.saveGoal()
        await phone.model.sending?.value
        phone.model.receive(rows: [phone.row(.failed, reason: .writeFailed, message: "Couldn't save.")])
        XCTAssertEqual(phone.model.problem, "Couldn't save.")
    }

    // MARK: No answer

    func testUnansweredSaveFailsAfterTenMinutes() async {
        let phone = Phone(value: "off", source: "project", goal: "Old goal")
        phone.model.editGoal("New goal")
        phone.model.setAutoMerge(.all)
        await phone.model.sending?.value
        let waiting = phone.row()
        phone.model.receive(rows: [waiting])
        phone.clock.advance(599)
        phone.model.receive(rows: [waiting])
        XCTAssertTrue(phone.model.isSaving)
        await phone.passLimit(1)
        XCTAssertEqual(phone.model.autoMerge, .off)
        XCTAssertEqual(phone.model.goal, "New goal", "the typed text stays")
        XCTAssertEqual(phone.model.problem, WatchmanSettingsModel.noAnswer)
        XCTAssertTrue(phone.model.canEdit)
        XCTAssertEqual(phone.withdrawn, [waiting.id])

        // On its way already, so the withdrawal left it; or withdrawn, which marks the row and then removes it.
        phone.model.receive(rows: [waiting])
        XCTAssertFalse(phone.model.isSaving)
        phone.model.receive(rows: [phone.row(.failed, delivery: .undelivered)])
        phone.model.receive(rows: [])
        XCTAssertEqual(phone.model.problem, WatchmanSettingsModel.noAnswer)
        XCTAssertEqual(phone.model.goal, "New goal")
        phone.model.forgetSeenFailure()
        XCTAssertNil(phone.model.problem)
        XCTAssertEqual(phone.model.goal, "Old goal")
    }

    func testRelaunchPastTheWindowDoesNotWait() async {
        let before = Phone()
        before.model.pick(.off)
        before.model.editGoal("New goal")
        before.model.save()
        await before.model.sending?.value
        let after = Phone(now: Phone.tapped + 601)
        after.model.receive(rows: [before.row()])
        await after.model.withdrawing?.value
        XCTAssertFalse(after.model.isSaving)
        XCTAssertEqual(after.model.choice, .off)
        XCTAssertEqual(after.model.goal, "New goal")
        XCTAssertEqual(after.model.problem, WatchmanSettingsModel.noAnswer)
        XCTAssertEqual(after.withdrawn, [before.sent[0].id])
    }

    /// #2732 S3: an outbox snapshot that comes after the applied echo and still shows the save pending never opens
    /// it again: no save in flight, and the record's later value shows once the applied save's limit holds no more.
    func testALateSnapshotOfAnAppliedSaveDoesNotReopenIt() async {
        let phone = Phone(value: "off", source: "project")
        phone.model.setAutoMerge(.all)
        await phone.model.sending?.value
        let pending = phone.row()
        phone.model.receive(rows: [pending])
        phone.model.receiveApplied(pending.action)
        phone.source.publish(project("all"))
        XCTAssertFalse(phone.model.isSaving)

        phone.model.receive(rows: [pending])

        XCTAssertFalse(phone.model.isSaving, "the applied save is not sent again")
        XCTAssertEqual(phone.sent.count, 1)
        phone.source.publish(project("off"))
        XCTAssertEqual(phone.model.autoMerge, .off, "the Mac's later value shows, no optimistic value held")
    }

    /// The tower got it in time and only its answer was late.
    func testLateAppliedEchoTakesTheFailureBack() async {
        let phone = Phone(value: "off", source: "project")
        phone.model.editGoal("New goal")
        phone.model.setAutoMerge(.all)
        await phone.model.sending?.value
        await phone.passLimit()
        phone.model.receiveApplied(phone.row().action)
        XCTAssertNil(phone.model.problem)
        phone.source.publish(project("all", goal: "New goal"))
        XCTAssertEqual(phone.model.autoMerge, .all)
        XCTAssertEqual(phone.model.goal, "New goal")
    }

    func testLateRefusalReplacesTheNoAnswerLine() async {
        let phone = Phone(value: "off", source: "project", goal: "Old goal")
        phone.model.editGoal("New goal")
        phone.model.setAutoMerge(.all)
        await phone.model.sending?.value
        await phone.passLimit()
        phone.model.receive(rows: [phone.row(.failed, reason: .deviceNotAllowed, message: "Not allowed.", delivery: .settled)])
        XCTAssertEqual(phone.model.problem, "Not allowed.")
        XCTAssertEqual(phone.model.goal, "New goal")
        XCTAssertEqual(phone.model.autoMerge, .off)
        phone.model.forgetSeenFailure()
        XCTAssertNil(phone.model.problem)
        XCTAssertEqual(phone.model.goal, "Old goal")
        XCTAssertEqual(phone.dismissed, [phone.sent[0].id])
    }

    func testLateExpiredEchoKeepsTheNoAnswerLine() async {
        let phone = Phone(value: "off", source: "project")
        phone.model.setAutoMerge(.all)
        await phone.model.sending?.value
        await phone.passLimit()
        phone.model.receive(rows: [phone.row(.failed, reason: .expired, message: "Too late.", delivery: .settled)])
        XCTAssertEqual(phone.model.problem, WatchmanSettingsModel.noAnswer)
        phone.model.forgetSeenFailure()
        XCTAssertNil(phone.model.problem)
    }

    /// Any late failure of a save the owner has replaced is removed unseen.
    func testLateFailureOfAReplacedSaveIsNotShown() async {
        for reason in [ActionReason.expired, .deviceNotAllowed] {
            await checkLateFailureOfAReplacedSave(reason)
        }
    }

    private func checkLateFailureOfAReplacedSave(_ reason: ActionReason) async {
        let phone = Phone(value: "off", source: "project")
        phone.model.setAutoMerge(.all)
        await phone.model.sending?.value
        await phone.passLimit()
        phone.model.setAutoMerge(.umbrella)
        await phone.model.sending?.value
        let late = phone.row(.failed, at: 0, reason: reason, message: "Late.", delivery: .settled)
        phone.model.receive(rows: [late, phone.row()])
        XCTAssertEqual(phone.dismissed, [late.id])
        XCTAssertTrue(phone.model.isSaving)
        phone.model.receiveApplied(phone.row().action)
        XCTAssertNil(phone.model.problem)
        XCTAssertEqual(phone.model.autoMerge, .umbrella)
    }

    /// A Retry is a new action dated at its tap, so it waits its own ten minutes.
    func testRetryGetsAFreshWindow() async {
        let phone = Phone(value: "off", source: "project")
        phone.model.setAutoMerge(.all)
        await phone.model.sending?.value
        phone.model.receive(rows: [phone.row(.failed, reason: .expired, delivery: .undelivered)])
        phone.clock.advance(3600)
        phone.model.receive(rows: [phone.row(id: "again", createdAt: phone.clock.now)])
        XCTAssertTrue(phone.model.isSaving)
        XCTAssertEqual(phone.model.autoMerge, .all)
        await phone.passLimit()
        XCTAssertEqual(phone.model.problem, WatchmanSettingsModel.noAnswer)
        XCTAssertEqual(phone.withdrawn, ["again"])
    }
}
