import Foundation
@testable import WatchtowerSync
import XCTest
@testable import WatchtowerKit

/// The phone's Watchman setup: what the card and the section show, what a save sends and how each outcome settles.
@MainActor
final class WatchmanSettingsModelTests: XCTestCase {
    private static let refusal = "Couldn't save the Watchman settings: this phone is not allowed to decide for Watchman."

    // MARK: Record

    func testDecodesTheSetupRecord() throws {
        let setup = try WatchmanSetup.decode(payload: Self.payload(
            value: "umbrella", source: "project", goal: "Prefer small PRs.", limits: #"[{"id":4,"kind":"command","pattern":"terraform apply"}]"#))
        XCTAssertEqual(setup, WatchmanSetup(
            goal: "Prefer small PRs.", autoMerge: .umbrella, isProjectValue: true, preFill: .umbrella,
            preFillHint: "Skip it.", limits: [WatchmanLimit(id: 4, pattern: "terraform apply")],
            learningLine: "Not learning on this project yet"))
        XCTAssertEqual(try WatchmanSetup.decode(payload: Self.payload(limits: "null")).limits, [])
        XCTAssertEqual(try WatchmanSetup.decode(payload: Self.payload(value: "sometimes", source: "project")).autoMerge, .off)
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
        phone.source.publish(Self.payload(value: "all", source: "project"))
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
        phone.source.publish(Self.payload(value: "all", source: "project", goal: "Set on the other side"))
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
        phone.source.publish(Self.payload(goal: "Old goal"))
        XCTAssertEqual(phone.model.autoMerge, .off, "the record from before the save does not bring the old value back")
        XCTAssertEqual(phone.model.goal, "New goal")
        phone.source.publish(Self.payload(value: "off", source: "project", goal: "New goal"))
        phone.source.publish(Self.payload(value: "umbrella", source: "project", goal: "Changed later"))
        XCTAssertEqual(phone.model.autoMerge, .umbrella)
        XCTAssertEqual(phone.model.goal, "Changed later")
    }

    func testNewerRecordOverridesAnAppliedSave() async {
        let phone = Phone(value: "off", source: "project")
        phone.model.setAutoMerge(.umbrella)
        await phone.model.sending?.value
        phone.model.receiveApplied(phone.row().action)
        phone.source.publish(Self.payload(value: "all", source: "project"))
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

    /// A phone without the permission: the tower's sentence, and the card is back at its pre-fill.
    func testNotPermittedShowsReason() async {
        let phone = Phone(preFill: "umbrella")
        phone.model.pick(.all)
        phone.model.save()
        await phone.model.sending?.value
        phone.model.receive(rows: [phone.row(.failed, reason: .deviceNotAllowed, message: Self.refusal)])
        XCTAssertEqual(phone.model.problem, Self.refusal)
        XCTAssertEqual(phone.model.choice, .umbrella)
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
        phone.source.publish(Self.payload(value: "all", source: "project"))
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
        after.source.publish(Self.payload())
        XCTAssertTrue(after.model.isSaving)
        XCTAssertEqual(after.model.choice, .off)
        XCTAssertEqual(after.model.goal, "New goal")
        after.model.receive(rows: [before.row(.failed, reason: .writeFailed, message: "Couldn't save.")])
        XCTAssertEqual(after.model.choice, .umbrella)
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

    // MARK: Fixtures

    fileprivate static func payload(
        value: String = "all",
        source: String = "default",
        goal: String = "",
        preFill: String = "umbrella",
        hint: String = "Skip it.",
        armed: Bool = false,
        limits: String = "[]"
    ) -> Data {
        Data("""
        {"workbench_id":7,"instructions":"","procedure":null,"columns":[],"goal":"\(goal)","watchman":{
        "settings":{"auto_merge":{"value":"\(value)","source":"\(source)"}},"last_saved":null,"armed":\(armed),
        "pre_fill":"\(preFill)","pre_fill_hint":"\(hint)","limits":\(limits),"learning_line":"Not learning on this project yet"}}
        """.utf8)
    }
}

/// One workbench's model with a fake record source and outbox.
@MainActor
private final class Phone {
    static let tapped = Date(timeIntervalSince1970: 1_765_000_000)

    let source = FakeSetupSource()
    private(set) var sent: [(id: String, params: WatchmanSettingsSetParams)] = []
    private(set) var dismissed: [String] = []
    var error: Error?
    private let workbenchID: Int64
    private(set) lazy var model = WatchmanSettingsModel(workbenchID: workbenchID, link: .init(
        send: { [weak self] id, params in
            if let error = self?.error { throw error }
            self?.sent.append((id, params))
        },
        dismiss: { [weak self] in self?.dismissed.append($0) },
        sendError: { _ in "Not sent" },
        undelivered: { "Not delivered" }
    ))

    init(
        workbenchID: Int64 = 7,
        value: String = "all",
        source kind: String = "default",
        goal: String = "",
        preFill: String = "umbrella",
        hint: String = "Skip it.",
        armed: Bool = false,
        publishes: Bool = true
    ) {
        self.workbenchID = workbenchID
        model.read(from: source)
        if publishes {
            source.publish(WatchmanSettingsModelTests.payload(
                value: value, source: kind, goal: goal, preFill: preFill, hint: hint, armed: armed))
        }
    }

    /// The last save's row in the outbox.
    func row(
        _ state: PendingAction.State = .pending,
        id: String? = nil,
        reason: ActionReason? = nil,
        message: String? = nil,
        delivery: Delivery? = nil
    ) -> PendingAction {
        let last = sent[sent.count - 1]
        let action = ActionRequestPayload(
            id: id ?? last.id, kind: .watchmanAct, entityID: nil,
            params: (try? last.params.wireParams()) ?? [:], createdAt: Self.tapped)
        return Self.row(action, state, reason: reason, message: message, delivery: delivery)
    }

    static func row(
        _ action: ActionRequestPayload,
        _ state: PendingAction.State,
        reason: ActionReason? = nil,
        message: String? = nil,
        delivery: Delivery? = nil
    ) -> PendingAction {
        PendingAction(
            id: action.id, action: action, entityRecordName: nil, createdAt: action.createdAt, state: state,
            errorMessage: message, reason: reason, result: nil, echoStatus: nil,
            actionSeq: nil, epoch: nil, delivery: delivery, undeliveredReason: nil)
    }
}

@MainActor
private final class FakeSetupSource: WatchmanSetupReading {
    private var onChange: (@MainActor (Data?) -> Void)?

    func observeSetup(workbenchID: Int64, onChange: @escaping @MainActor (Data?) -> Void) -> AnyObject {
        self.onChange = onChange
        return NSObject()
    }

    func publish(_ payload: Data?) { onChange?(payload) }
}
