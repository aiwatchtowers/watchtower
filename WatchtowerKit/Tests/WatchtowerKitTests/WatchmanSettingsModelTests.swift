import Foundation
@testable import WatchtowerSync
import XCTest
@testable import WatchtowerKit

/// The phone's Watchman setup: what the card and the section show, what a save sends and how each outcome settles.
@MainActor
final class WatchmanSettingsModelTests: XCTestCase {
    private typealias Phone = WatchmanTestPhone
    private static let refusal = "Couldn't save the Watchman settings: this phone is not allowed to decide for Watchman."

    // MARK: Record

    func testDecodesTheSetupRecord() throws {
        let setup = try WatchmanSetup.decode(payload: Phone.payload(
            value: "umbrella", source: "project", goal: "Prefer small PRs.", limits: #"[{"id":4,"kind":"command","pattern":"terraform apply"}]"#))
        XCTAssertEqual(setup, WatchmanSetup(
            goal: "Prefer small PRs.", autoMerge: .umbrella, isProjectValue: true, preFill: .umbrella,
            preFillHint: "Skip it.", limits: [WatchmanLimit(id: 4, pattern: "terraform apply")],
            learningLine: "Not learning on this project yet"))
        XCTAssertEqual(try WatchmanSetup.decode(payload: Phone.payload(limits: "null")).limits, [])
        XCTAssertEqual(try WatchmanSetup.decode(payload: Phone.payload(value: "sometimes", source: "project")).autoMerge, .off)
        XCTAssertThrowsError(try WatchmanSetup.decode(payload: Data(#"{"workbench_id":7,"goal":""}"#.utf8)))
    }

    func testNoRecordYetGuessesNothing() {
        let phone = Phone()
        phone.source.publish(nil)
        XCTAssertFalse(phone.model.needsSetup)
        XCTAssertNil(phone.model.choice)
        XCTAssertNil(phone.model.autoMerge)
        XCTAssertFalse(phone.model.canEdit)
        phone.model.pick(.all)
        phone.model.editGoal("Typed too early")
        phone.model.save()
        phone.model.setAutoMerge(.all)
        phone.model.saveGoal()
        XCTAssertNil(phone.model.sending)
        XCTAssertEqual(phone.model.goal, "")
    }

    func testUnreadableRecordKeepsTheLastGoodOne() {
        let phone = Phone(value: "off", source: "project")
        phone.source.publish(Data("{}".utf8))
        XCTAssertEqual(phone.model.autoMerge, .off)
        XCTAssertEqual(phone.model.problem, WatchmanSettingsModel.unreadable)
        phone.source.publish(Phone.payload(value: "all", source: "project"))
        XCTAssertEqual(phone.model.autoMerge, .all)
        XCTAssertNil(phone.model.problem)
    }

    /// An armed project with no value: the card offers what is in force today, not the usual pre-fill.
    func testArmedPreFill() {
        let hint = "Now: Watchman merges everything, as before. Pick another and Save to change it."
        let phone = Phone(preFill: "all", hint: hint, armed: true)
        XCTAssertTrue(phone.model.needsSetup)
        XCTAssertEqual(phone.model.choice, .all)
        XCTAssertEqual(phone.model.armedHint, hint)
        XCTAssertNil(Phone().model.armedHint)
        XCTAssertEqual(Phone(preFill: "umbrella").model.choice, .umbrella)
        XCTAssertEqual(Phone(preFill: "umbrella").model.autoMerge, .all, "the section shows the value in force")
    }

    func testFreshRecordKeepsTheTypedGoal() {
        let phone = Phone(value: "off", source: "project", goal: "Old goal")
        phone.model.editGoal("Never touch bil")
        phone.source.publish(Phone.payload(value: "all", source: "project", goal: "Set on the other side"))
        XCTAssertEqual(phone.model.goal, "Never touch bil")
        XCTAssertEqual(phone.model.autoMerge, .all)
    }

    // MARK: Save

    func testSaveSendsMergeAndGoal() async throws {
        let phone = Phone(preFill: "umbrella")
        phone.model.pick(.off)
        phone.model.editGoal("  Never touch billing. ")
        phone.model.save()
        XCTAssertTrue(phone.model.isSaving)
        await phone.model.sending?.value
        let sent = try XCTUnwrap(phone.sent.first)
        XCTAssertEqual(try sent.params.wireParams(), [
            "command": .string("watchman.settings_set"),
            "params": .object([
                "request_id": .string(sent.id), "workbench_id": .integer(7),
                "key": .string("auto_merge"), "value": .string("off"), "goal": .string("Never touch billing.")
            ])
        ])
        XCTAssertEqual(WatchmanSettingsSetParams.actionKind, .watchmanAct)
    }

    func testSaveKeepsUntouchedGoal() async throws {
        let phone = Phone(goal: "Prefer small PRs.")
        phone.model.editGoal("Prefer small PRs. And")
        phone.model.editGoal("Prefer small PRs.")
        phone.model.save()
        await phone.model.sending?.value
        XCTAssertNil(try XCTUnwrap(phone.sent.first).params.params.goal)
        guard case let .object(params)? = try phone.sent[0].params.wireParams()["params"] else { return XCTFail("no params") }
        XCTAssertNil(params["goal"], "an absent goal leaves the saved one alone; an empty one clears it")
    }

    func testClearedGoalIsSentEmpty() async {
        let phone = Phone(value: "off", source: "project", goal: "Prefer small PRs.")
        phone.model.editGoal("")
        phone.model.saveGoal()
        await phone.model.sending?.value
        XCTAssertEqual(phone.sent.first?.params.params.goal, "")
        XCTAssertNil(phone.sent.first?.params.params.key)
    }

    func testDoubleSaveSendsOnce() async {
        let phone = Phone()
        phone.model.save()
        phone.model.save()
        await phone.model.sending?.value
        phone.model.save()
        XCTAssertEqual(phone.sent.count, 1)
    }

    func testAppliedSaveHoldsUntilTheRecordShowsIt() async {
        let phone = Phone(goal: "Old goal")
        phone.model.pick(.off)
        phone.model.editGoal("New goal")
        phone.model.save()
        await phone.model.sending?.value
        phone.model.receiveApplied(phone.row().action)
        XCTAssertFalse(phone.model.isSaving)
        XCTAssertFalse(phone.model.needsSetup, "the card is done")
        phone.source.publish(Phone.payload(goal: "Old goal"))
        XCTAssertEqual(phone.model.autoMerge, .off, "the record from before the save does not bring the old value back")
        XCTAssertEqual(phone.model.goal, "New goal")
        phone.source.publish(Phone.payload(value: "off", source: "project", goal: "New goal"))
        phone.source.publish(Phone.payload(value: "umbrella", source: "project", goal: "Changed later"))
        XCTAssertEqual(phone.model.autoMerge, .umbrella)
        XCTAssertEqual(phone.model.goal, "Changed later")
    }

    func testNewerRecordOverridesAnAppliedSave() async {
        let phone = Phone(value: "off", source: "project")
        phone.model.setAutoMerge(.umbrella)
        await phone.model.sending?.value
        phone.model.receiveApplied(phone.row().action)
        phone.source.publish(Phone.payload(value: "all", source: "project"))
        XCTAssertEqual(phone.model.autoMerge, .all)
    }

    /// The echo can be missed (a relaunch of the observer): a queued row goes away only when it was applied.
    func testQueuedRowGoneMeansApplied() async {
        let phone = Phone()
        phone.model.save()
        await phone.model.sending?.value
        phone.model.receive(rows: [])
        XCTAssertTrue(phone.model.isSaving, "rows read before the save was queued say nothing about it")
        phone.model.receive(rows: [phone.row()])
        phone.model.receive(rows: [])
        XCTAssertFalse(phone.model.isSaving)
        XCTAssertFalse(phone.model.needsSetup)
    }

    // MARK: Failures

    func testFailedSetRestoresValue() async {
        let reasons: [(ActionReason, String)] = [
            (.writeFailed, "Couldn't save: the database is busy."), (.invalidParams, "Couldn't save: bad request."),
            (.notSupported, "Update Watchtower on your tower."), (.notFound, "Couldn't save: this workbench is gone."),
            (.conflict, "Couldn't save: it changed."), (.expired, "Your tower did not get this in time — send it again")
        ]
        for (reason, text) in reasons {
            let phone = Phone(value: "off", source: "project", goal: "Old goal")
            phone.model.editGoal("New goal")
            phone.model.setAutoMerge(.all)
            XCTAssertEqual(phone.model.autoMerge, .all, "the tap shows at once")
            await phone.model.sending?.value
            phone.model.receive(rows: [phone.row()])
            phone.model.receive(rows: [phone.row(.failed, reason: reason, message: text)])
            XCTAssertEqual(phone.model.autoMerge, .off, reason.rawValue)
            XCTAssertEqual(phone.model.problem, text)
            XCTAssertTrue(phone.model.canEdit)
            XCTAssertEqual(phone.model.goal, "New goal", "the typed text stays next to the reason")
            phone.model.forgetSeenFailure()
            XCTAssertEqual(phone.model.goal, "Old goal", "a later visit does not show it as saved")
            XCTAssertNil(phone.model.problem)
            XCTAssertEqual(phone.dismissed, [phone.sent[0].id])
        }
    }

    /// A phone without the permission: the tower's sentence, the section back at the record's value, and the owner's
    /// pick still in the card.
    func testNotPermittedShowsReason() async {
        let phone = Phone(preFill: "umbrella")
        phone.model.pick(.off)
        phone.model.save()
        await phone.model.sending?.value
        phone.model.receive(rows: [phone.row(.failed, reason: .deviceNotAllowed, message: Self.refusal)])
        XCTAssertEqual(phone.model.problem, Self.refusal)
        XCTAssertEqual(phone.model.choice, .off, "the next Save must not send the looser pre-fill")
        XCTAssertEqual(phone.model.autoMerge, .all, "the record's value is in force")
        XCTAssertTrue(phone.model.needsSetup)
    }

    /// The tower may have saved it: nothing is sent again by itself, and its next record says what holds.
    func testOutcomeUnknownWaitsForTheRecord() async {
        let phone = Phone(value: "off", source: "project")
        phone.model.setAutoMerge(.all)
        await phone.model.sending?.value
        phone.model.receive(rows: [phone.row(.failed, reason: .outcomeUnknown)])
        XCTAssertEqual(phone.model.problem, "Your tower may have done this — check it there")
        XCTAssertEqual(phone.model.autoMerge, .off)
        phone.source.publish(Phone.payload(value: "all", source: "project"))
        XCTAssertEqual(phone.model.autoMerge, .all)
        XCTAssertEqual(phone.sent.count, 1)
    }

    func testSendErrorRestoresValueAndText() async {
        let phone = Phone(value: "off", source: "project")
        phone.error = URLError(.cannotOpenFile)
        phone.model.editGoal("New goal")
        phone.model.setAutoMerge(.all)
        await phone.model.sending?.value
        XCTAssertEqual(phone.model.autoMerge, .off)
        XCTAssertEqual(phone.model.goal, "New goal")
        XCTAssertEqual(phone.model.problem, "Not sent")
    }

    func testUndeliveredStaysForTheNotDeliveredList() async {
        let phone = Phone(value: "off", source: "project")
        phone.model.setAutoMerge(.all)
        await phone.model.sending?.value
        phone.model.receive(rows: [phone.row(.failed, message: "x", delivery: .undelivered)])
        XCTAssertEqual(phone.model.problem, "Not delivered")
        XCTAssertEqual(phone.model.autoMerge, .off)
        phone.model.forgetSeenFailure()
        XCTAssertEqual(phone.model.problem, "Not delivered")
        XCTAssertEqual(phone.dismissed, [])
        // Its Retry sends the same params under a new id.
        phone.model.receive(rows: [phone.row(id: "again")])
        XCTAssertTrue(phone.model.isSaving)
        XCTAssertEqual(phone.model.autoMerge, .all)
    }

    func testNewSaveReplacesAFailedOne() async {
        let phone = Phone(value: "off", source: "project")
        phone.model.setAutoMerge(.all)
        await phone.model.sending?.value
        let failed = phone.row(.failed, message: "x", delivery: .undelivered)
        phone.model.receive(rows: [failed])
        phone.model.setAutoMerge(.umbrella)
        await phone.model.sending?.value
        XCTAssertEqual(phone.dismissed, [failed.id], "its Retry would bring the older value back")
        phone.model.receiveApplied(phone.row().action)
        phone.model.receive(rows: [failed])
        XCTAssertNil(phone.model.problem)
    }

    // MARK: Workbenches and relaunch

    /// The owner opens another workbench while a save is on its way: the outcome lands only where it was made.
    func testLateOutcomeStaysInItsWorkbench() async {
        let first = Phone(value: "off", source: "project")
        let second = Phone(workbenchID: 8, value: "umbrella", source: "project")
        first.model.setAutoMerge(.all)
        await first.model.sending?.value
        for model in [first.model, second.model] {
            model.receive(rows: [first.row()])
        }
        XCTAssertFalse(second.model.isSaving)
        let failed = first.row(.failed, reason: .writeFailed, message: "Couldn't save.")
        for model in [first.model, second.model] {
            model.receive(rows: [failed])
            model.receiveApplied(failed.action)
        }
        XCTAssertEqual(first.model.problem, "Couldn't save.")
        XCTAssertNil(second.model.problem)
        XCTAssertEqual(second.model.autoMerge, .umbrella)
    }

    func testRelaunchPicksUpTheQueuedSave() async {
        let before = Phone()
        before.model.editGoal("New goal")
        before.model.pick(.off)
        before.model.save()
        await before.model.sending?.value
        let after = Phone(publishes: false)
        after.model.receive(rows: [before.row()])
        after.source.publish(Phone.payload())
        XCTAssertTrue(after.model.isSaving)
        XCTAssertEqual(after.model.choice, .off)
        XCTAssertEqual(after.model.goal, "New goal")
        after.model.receive(rows: [before.row(.failed, reason: .writeFailed, message: "Couldn't save.")])
        XCTAssertEqual(after.model.choice, .off)
        XCTAssertEqual(after.model.goal, "New goal")
    }

    func testOtherWatchmanCommandsAreNotSaves() {
        let phone = Phone()
        let merged = ActionRequestPayload(
            id: "m", kind: .watchmanAct, entityID: nil,
            params: ["command": .string("watchman.merged"), "params": .object(["request_id": .string("m"), "workbench_id": .integer(7)])],
            createdAt: Phone.tapped)
        XCTAssertNil(WatchmanSettingsSetParams(action: merged))
        phone.model.receive(rows: [Phone.row(merged, .pending)])
        XCTAssertFalse(phone.model.isSaving)
    }

    // MARK: Who approves

    /// The card asks the ones the project has not stored, pre-filled, and Save stores them with the merge choice and
    /// the goal in one action.
    func testCardSavesReviewsMergeAndGoalInOneAction() async throws {
        let phone = Phone(preFill: "umbrella", reviews: ["me", nil, nil])
        XCTAssertEqual(phone.model.cardReviewDocs, [.spec, .plan])
        XCTAssertEqual(phone.model.reviewChoice(.spec), .me, "the pre-fill")
        XCTAssertEqual(phone.model.reviewChoice(.plan), .watchman)
        XCTAssertEqual(phone.model.reviewHint, "As last saved")
        phone.model.pickReview(.spec, .watchman)
        phone.model.editGoal("Never touch billing.")
        phone.model.save()
        await phone.model.sending?.value
        XCTAssertEqual(phone.sent.count, 1)
        let sent = try XCTUnwrap(phone.sent.first)
        XCTAssertEqual(try sent.params.wireParams(), [
            "command": .string("watchman.settings_set"),
            "params": .object([
                "request_id": .string(sent.id), "workbench_id": .integer(7),
                "key": .string("auto_merge"), "value": .string("umbrella"), "goal": .string("Never touch billing."),
                "settings": .object(["review_spec": .string("watchman"), "review_plan": .string("watchman")])
            ])
        ], "a stored one is not written again")
        XCTAssertEqual(phone.model.review(.spec), .watchman, "the save shows at once")
    }

    /// A row of the section saves its own key alone, at once.
    func testRowSavesItsOwnKey() async throws {
        let phone = Phone(value: "off", source: "project", reviews: ["me", nil, "watchman"])
        XCTAssertFalse(phone.model.needsSetup)
        XCTAssertTrue(phone.model.showsReviews)
        XCTAssertEqual(phone.model.review(.design), .me)
        XCTAssertNil(phone.model.review(.spec), "unset: no segment, so either tap saves")
        phone.model.setReview(.design, .me)
        XCTAssertNil(phone.model.sending, "the stored value is not sent again")
        phone.model.setReview(.spec, .me)
        XCTAssertEqual(phone.model.review(.spec), .me)
        await phone.model.sending?.value
        let sent = try XCTUnwrap(phone.sent.first)
        XCTAssertEqual(try sent.params.wireParams(), [
            "command": .string("watchman.settings_set"),
            "params": .object([
                "request_id": .string(sent.id), "workbench_id": .integer(7),
                "settings": .object(["review_spec": .string("me")])
            ])
        ])
        phone.model.receiveApplied(phone.row().action)
        phone.source.publish(Phone.payload(value: "off", source: "project", reviews: ["me", "me", "watchman"]))
        XCTAssertEqual(phone.model.review(.spec), .me)
    }

    /// A hub that does not send them: no rows, no question on the card, and no keys in any write.
    func testRecordWithoutReviewsShowsAndSavesNone() async throws {
        let phone = Phone(preFill: "umbrella")
        XCTAssertFalse(phone.model.showsReviews)
        XCTAssertEqual(phone.model.cardReviewDocs, [])
        XCTAssertNil(phone.model.reviewHint)
        phone.model.pickReview(.spec, .watchman)
        phone.model.setReview(.plan, .me)
        XCTAssertNil(phone.model.sending)
        phone.model.save()
        await phone.model.sending?.value
        XCTAssertEqual(phone.sent.count, 1)
        XCTAssertNil(phone.sent[0].params.params.settings)
        guard case let .object(params)? = try phone.sent[0].params.wireParams()["params"] else { return XCTFail("no params") }
        XCTAssertNil(params["settings"])
    }

    /// Refused, or not answered in time: the stored value is back in the section, and the card keeps the picks.
    func testFailedReviewSaveRestoresTheStoredValue() async {
        let phone = Phone(value: "off", source: "project", reviews: ["me", "me", "me"])
        phone.model.setReview(.plan, .watchman)
        XCTAssertEqual(phone.model.review(.plan), .watchman)
        await phone.model.sending?.value
        phone.model.receive(rows: [phone.row()])
        phone.model.receive(rows: [phone.row(.failed, reason: .deviceNotAllowed, message: Self.refusal)])
        XCTAssertEqual(phone.model.review(.plan), .me)
        XCTAssertEqual(phone.model.problem, Self.refusal)

        let late = Phone(value: "off", source: "project", reviews: ["me", "me", "me"])
        late.model.setReview(.design, .watchman)
        await late.model.sending?.value
        late.model.receive(rows: [late.row()])
        await late.passLimit()
        XCTAssertEqual(late.model.review(.design), .me)
        XCTAssertEqual(late.model.problem, WatchmanSettingsModel.noAnswer)
        XCTAssertEqual(late.withdrawn, [late.sent[0].id])

        let card = Phone(preFill: "umbrella", reviews: [nil, nil, nil])
        card.model.pickReview(.design, .watchman)
        card.model.save()
        await card.model.sending?.value
        card.model.receive(rows: [card.row(.failed, reason: .deviceNotAllowed, message: Self.refusal)])
        XCTAssertTrue(card.model.needsSetup)
        XCTAssertEqual(card.model.reviewChoice(.design), .watchman, "the pick stays in the card")
        XCTAssertNil(card.model.review(.design), "nothing stored")
        card.model.forgetSeenFailure()
        XCTAssertEqual(card.model.reviewChoice(.design), .me, "a later visit shows the pre-fill again")
    }

    /// A save from before a relaunch carries its keys: the section shows them until the record does.
    func testRelaunchPicksUpTheQueuedReviewSave() async {
        let before = Phone(value: "off", source: "project", reviews: ["me", "me", "me"])
        before.model.setReview(.spec, .watchman)
        await before.model.sending?.value
        let after = Phone(value: "off", source: "project", reviews: ["me", "me", "me"])
        after.model.receive(rows: [before.row()])
        XCTAssertTrue(after.model.isSaving)
        XCTAssertEqual(after.model.review(.spec), .watchman)
        after.model.receive(rows: [before.row(.failed, reason: .writeFailed, message: "Couldn't save.")])
        XCTAssertEqual(after.model.review(.spec), .me)
    }

    // MARK: Progress report

    /// The row saves `checkin_every` alone, at once, with no merge key; the record's value shows until then.
    func testSetCheckinEverySubmits() async throws {
        let phone = Phone(value: "off", source: "project", checkin: "2h")
        XCTAssertEqual(phone.model.checkinEvery, .every2h, "the default in force")
        phone.model.setCheckinEvery(.every6h)
        XCTAssertEqual(phone.model.checkinEvery, .every6h, "the save shows at once")
        await phone.model.sending?.value
        XCTAssertEqual(phone.sent.count, 1)
        let sent = try XCTUnwrap(phone.sent.first)
        XCTAssertEqual(try sent.params.wireParams(), [
            "command": .string("watchman.settings_set"),
            "params": .object([
                "request_id": .string(sent.id), "workbench_id": .integer(7),
                "settings": .object(["checkin_every": .string("6h")])
            ])
        ])
        phone.model.receiveApplied(phone.row().action)
        phone.source.publish(Phone.payload(value: "off", source: "project", checkin: "6h", checkinSource: "project"))
        XCTAssertEqual(phone.model.checkinEvery, .every6h)

        // The default's own value is a pick too: it gives the project its own value.
        let fresh = Phone(value: "off", source: "project", checkin: "2h")
        fresh.model.setCheckinEvery(.every2h)
        await fresh.model.sending?.value
        XCTAssertEqual(fresh.sent.count, 1)
    }

    /// A record without it (an older tower): no row and nothing sent; a value this build does not know reads off.
    func testRecordWithoutCheckinShowsAndSavesNone() async throws {
        let phone = Phone(value: "off", source: "project")
        XCTAssertNil(phone.model.checkinEvery)
        phone.model.setCheckinEvery(.every1h)
        XCTAssertNil(phone.model.sending)
        XCTAssertEqual(try WatchmanSetup.decode(payload: Phone.payload(checkin: "12h", checkinSource: "project")).checkinEvery,
                       .off)
    }

    /// The same for sessions at once: an older tower neither holds nor saves the number, so none is shown.
    func testRecordWithoutSessionsShowsAndSavesNone() async throws {
        let phone = Phone(value: "off", source: "project")
        XCTAssertNil(try WatchmanSetup.decode(payload: Phone.payload()).parallelSessions)
        XCTAssertNil(phone.model.parallelSessions)
        phone.model.setParallelSessions(.two)
        XCTAssertNil(phone.model.sending)
        XCTAssertTrue(phone.sent.isEmpty)
    }

    func testCheckinEvery_HasMinuteValues() {
        XCTAssertEqual(WatchmanCheckinEvery.allCases.map(\.rawValue), ["off", "15m", "30m", "1h", "2h", "3h", "4h", "6h"])
        for value in WatchmanCheckinEvery.allCases { XCTAssertEqual(WatchmanCheckinEvery(wire: value.rawValue), value) }
    }

    func testCheckinEvery_DefaultIs30m() throws {
        XCTAssertEqual(WatchmanCheckinEvery.unset, .m30)
        XCTAssertEqual(try WatchmanSetup.decode(payload: Phone.payload(checkin: "30m")).checkinEvery, .m30)
    }

    /// The menu's "N h" / "N min" come from the model, so both apps name a value the same way.
    func testCheckinPill_Minutes() {
        XCTAssertEqual(WatchmanCheckinEvery.m15.pill, "15 min")
        XCTAssertEqual(WatchmanCheckinEvery.m30.pill, "30 min")
        XCTAssertEqual(WatchmanCheckinEvery.every2h.pill, "2 h")
        XCTAssertEqual(WatchmanCheckinEvery.off.pill, "Off")
    }

    /// A newer tower's value reads as the strictest, as in Go: never more than what is in force.
    func testCheckinEvery_UnknownValueFallsBack() {
        for wire in ["", "7h", "45m", "many"] {
            XCTAssertEqual(WatchmanCheckinEvery(wire: wire), .off, wire)
        }
    }

    // MARK: Sessions at once

    func testParallelSessions_DefaultAndRange() throws {
        XCTAssertEqual(WatchmanParallelSessions.allCases.map(\.rawValue), ["1", "2", "3", "4", "5", "6"])
        XCTAssertEqual(WatchmanParallelSessions.unset, .three)
        XCTAssertEqual(try WatchmanSetup.decode(payload: Phone.payload(sessions: "6")).parallelSessions, .six)
        XCTAssertNil(Phone(publishes: false).model.parallelSessions, "nothing before the first record")
    }

    /// An unlisted value reads as 1, the cap the tower then holds.
    func testParallelSessions_UnknownReadsAsOne() throws {
        for stored in ["", "0", "7", "many"] {
            XCTAssertEqual(WatchmanParallelSessions(wire: stored), .one, stored)
        }
        XCTAssertEqual(try WatchmanSetup.decode(payload: Phone.payload(sessions: "9")).parallelSessions, .one)
    }

    /// The row saves `parallel_sessions` alone, at once; the record's value shows until then.
    func testSetParallelSessionsSubmits() async throws {
        let phone = Phone(value: "off", source: "project", sessions: "3")
        phone.model.setParallelSessions(.five)
        XCTAssertEqual(phone.model.parallelSessions, .five, "the save shows at once")
        await phone.model.sending?.value
        let sent = try XCTUnwrap(phone.sent.first)
        XCTAssertEqual(try sent.params.wireParams(), [
            "command": .string("watchman.settings_set"),
            "params": .object([
                "request_id": .string(sent.id), "workbench_id": .integer(7),
                "settings": .object(["parallel_sessions": .string("5")])
            ])
        ])
        phone.model.receiveApplied(phone.row().action)
        phone.source.publish(Phone.payload(value: "off", source: "project", sessions: "5", sessionsSource: "project"))
        XCTAssertEqual(phone.model.parallelSessions, .five)

        // The project's own value again is nothing to save.
        phone.model.setParallelSessions(.five)
        XCTAssertEqual(phone.sent.count, 1)
    }

    /// Refused, or not sent at all: the stored value is back, under the failure line.
    func testFailedSessionsSaveRestoresTheStoredValue() async {
        let phone = Phone(value: "off", source: "project", sessions: "2")
        phone.model.setParallelSessions(.six)
        await phone.model.sending?.value
        phone.model.receive(rows: [phone.row()])
        phone.model.receive(rows: [phone.row(.failed, reason: .deviceNotAllowed, message: Self.refusal)])
        XCTAssertEqual(phone.model.parallelSessions, .two)
        XCTAssertEqual(phone.model.problem, Self.refusal)

        let closed = Phone(value: "off", source: "project", sessions: "2")
        closed.error = CancellationError()
        closed.model.setParallelSessions(.six)
        await closed.model.sending?.value
        XCTAssertEqual(closed.model.parallelSessions, .two)
        XCTAssertEqual(closed.model.problem, "Not sent")
    }

    /// A save from before a relaunch carries its value: the row shows it until the record does.
    func testRelaunchPicksUpTheQueuedSessionsSave() async {
        let before = Phone(value: "off", source: "project", sessions: "3")
        before.model.setParallelSessions(.one)
        await before.model.sending?.value
        let after = Phone(value: "off", source: "project", sessions: "3")
        after.model.receive(rows: [before.row()])
        XCTAssertTrue(after.model.isSaving)
        XCTAssertEqual(after.model.parallelSessions, .one)
    }

    /// Refused: the stored value is back, under the failure line.
    func testFailedCheckinSaveRestoresTheStoredValue() async {
        let phone = Phone(value: "off", source: "project", checkin: "3h")
        phone.model.setCheckinEvery(.every1h)
        await phone.model.sending?.value
        phone.model.receive(rows: [phone.row()])
        phone.model.receive(rows: [phone.row(.failed, reason: .deviceNotAllowed, message: Self.refusal)])
        XCTAssertEqual(phone.model.checkinEvery, .every3h)
        XCTAssertEqual(phone.model.problem, Self.refusal)
    }

    /// A save from before a relaunch carries its value: the row shows it until the record does.
    func testRelaunchPicksUpTheQueuedCheckinSave() async {
        let before = Phone(value: "off", source: "project", checkin: "2h")
        before.model.setCheckinEvery(.off)
        await before.model.sending?.value
        let after = Phone(value: "off", source: "project", checkin: "2h")
        after.model.receive(rows: [before.row()])
        XCTAssertTrue(after.model.isSaving)
        XCTAssertEqual(after.model.checkinEvery, .off)
    }
}
