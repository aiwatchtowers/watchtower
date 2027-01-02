import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The start form with Watchman chosen (phone Watchman spec §3.2, screens F–I, M, O, P): what blocks it, what it asks,
/// the draft and a start refused before it ran anything.
@MainActor
final class WatchmanStartTests: XCTestCase {
    private typealias Text = WatchmanPhoneText

    private func model(_ hub: WatchmanStartHub, target: Int64? = WatchmanStartHub.targetID) -> WatchmanStartModel {
        hub.forms.make(workbenchID: DemoSeed.acmeID, targetID: target)
    }

    private func sentDraft(_ hub: WatchmanStartHub) async throws -> PendingAction {
        try await poll({ (try? hub.rows(.watchmanStartDraft).isEmpty) == false }, "the draft asked for")
        return try hub.row(.watchmanStartDraft)
    }

    private func answer(
        _ hub: WatchmanStartHub,
        _ row: PendingAction,
        goal: String = "",
        criteria: [String] = [],
        revision: Int64 = 0,
        stored: Bool = false,
        reached: Bool = false,
        clipped: Bool = false
    ) async throws {
        try await hub.answer(row, .applied, more: [
            "goal": .string(goal), "criteria": .array(criteria.map(JSONValue.string)), "revision": .integer(revision),
            "stored": .bool(stored), "reached": .bool(reached), "clipped": .bool(clipped)
        ])
    }

    private func block(_ hub: WatchmanStartHub, _ snapshot: WorkbenchReplicaSnapshot, turnedOn: Bool = true) -> WatchmanStartBlock? {
        WatchmanStartBlock.of(
            targetID: WatchmanStartHub.targetID, snapshot: snapshot, grant: snapshot.grant(for: TestPhone.deviceID()),
            startsTurnedOn: turnedOn)
    }

    /// "Already works on this task" opens the goal's Watchman view: the umbrella, whichever record comes first. Alone, a
    /// session under an umbrella is still what works on it.
    func testTheWorkingSessionIsTheUmbrella() async throws {
        let hub = try await WatchmanStartHub()
        func record(_ id: Int64, umbrella: Int64) -> WatchmanSession {
            WatchmanSession(sessionID: id, targetID: WatchmanStartHub.targetID, armed: true, umbrellaSessionID: umbrella)
        }
        let (umbrella, sub) = (record(21, umbrella: 0), record(20, umbrella: 21))
        for (records, opens) in [([umbrella, sub], Int64(21)), ([sub, umbrella], 21), ([sub], 20)] {
            var snapshot = WorkbenchReplicaSnapshot()
            snapshot.watchmanSessions = records
            XCTAssertEqual(block(hub, snapshot), .working(sessionID: opens), "\(records.map(\.sessionID))")
        }
    }

    func testStartOffWithoutGoalAndCriterion() async throws {
        let hub = try await WatchmanStartHub()
        let model = model(hub, target: nil)
        let form = try XCTUnwrap(model.form)
        XCTAssertFalse(model.canStart(hasTask: true))
        XCTAssertEqual(model.startCaption(hasTask: true), Text.needsGoalAndCriterion)
        form.goal = "The board exports as CSV"
        XCTAssertFalse(model.canStart(hasTask: true), "no criterion")
        form.criteria = [.init(text: "  ")]
        XCTAssertFalse(model.canStart(hasTask: true), "a blank criterion is none")
        form.criteria = [.init(text: "Tests pass")]
        XCTAssertTrue(model.canStart(hasTask: true))
        XCTAssertNil(model.startCaption(hasTask: true))
        XCTAssertFalse(model.canStart(hasTask: false), "no target and no task")
        XCTAssertEqual(model.startCaption(hasTask: false), SessionStartText.describeTask)
    }

    /// Each setting is asked for only when the project lacks it, and only an asked one is sent.
    func testOnlyMissingChoicesAreAsked() async throws {
        let stored = try await WatchmanStartHub(setup: WatchmanSetupFixture(
            value: "umbrella", source: "project", reviews: ["me", "me", "watchman"]))
        let known = try XCTUnwrap(model(stored).form)
        XCTAssertFalse(known.asksMerging)
        XCTAssertEqual(known.reviewRows, [])

        let unset = try await WatchmanStartHub(setup: WatchmanSetupFixture(reviews: ["me", nil, nil]))
        let model = model(unset)
        let form = try XCTUnwrap(model.form)
        XCTAssertTrue(form.asksMerging)
        XCTAssertEqual(form.reviewRows, [.spec, .plan])
        (form.goal, form.criteria) = ("The board exports as CSV", [.init(text: "Tests pass")])
        XCTAssertFalse(model.canStart(hasTask: true), "nobody chose who merges")
        XCTAssertEqual(model.startCaption(hasTask: true), "Choose who merges on this project.")
        form.mergePick = .umbrella
        form.pickReview(.plan, .me)
        XCTAssertTrue(model.canStart(hasTask: true))
        XCTAssertNil(model.startCaption(hasTask: true))
        let params = try XCTUnwrap(model.params(brief: nil, uploadIDs: []))
        XCTAssertEqual(params.autoMerge, "umbrella")
        XCTAssertEqual(params.reviews, WatchmanReviewChoices([.spec: .me, .plan: .me]))
    }

    /// Mockup O: the choice is off, the working session is offered, the ordinary start stays usable.
    func testWatchmanOffWhileItWorksOnTheTarget() async throws {
        let hub = try await WatchmanStartHub()
        try hub.publish(armed: true)
        let snapshot = try hub.snapshot()
        let block = try XCTUnwrap(block(hub, snapshot))
        XCTAssertEqual(block, .working(sessionID: WatchmanStartHub.sessionID))
        XCTAssertEqual(block.text, "Watchman already works on this task.")
        XCTAssertEqual(block.workingSession, WatchmanStartHub.sessionID)
        func form(_ runner: SessionRunner) throws -> StartSessionFormModel {
            try XCTUnwrap(StartSessionFormModel(
                workbenchID: DemoSeed.acmeID, targetID: WatchmanStartHub.targetID, snapshot: snapshot,
                grant: snapshot.grant(for: TestPhone.deviceID()), attempt: nil, inFlight: [], now: hub.clock.now, runner: runner))
        }
        XCTAssertTrue(try form(.me).canStart)
        XCTAssertEqual(try form(.watchman).runner, .me, "a blocked choice falls back to Me")
        try hub.publish(armed: false)
        XCTAssertNil(self.block(hub, try hub.snapshot()), "taken back: Watchman can be chosen again")
    }

    /// Mockup M: an older tower, and a grant that lacks what a hand-over needs.
    func testWatchmanChoiceOffWithoutCapability() async throws {
        let hub = try await WatchmanStartHub()
        XCTAssertNil(block(hub, try hub.snapshot()))
        XCTAssertEqual(block(hub, try hub.snapshot(watchmanStart: nil)), .oldHub)
        XCTAssertEqual(WatchmanStartBlock.oldHub.text, "Update Watchtower on your tower")
        XCTAssertEqual(
            block(hub, try hub.snapshot(permissions: false))?.text,
            "This iPhone may not hand sessions to Watchman. Allow permission answers for it on your tower.")
        XCTAssertEqual(
            block(hub, try hub.snapshot(permissions: false, typing: false, starts: false))?.text,
            "This iPhone may not hand sessions to Watchman. Allow permission answers, typing and starting sessions for it on your tower.")
        XCTAssertEqual(block(hub, try hub.snapshot(), turnedOn: false), .missingGrant(SessionStartText.turnedOff))
    }

    /// Mockup P: nothing is drafted for a reached goal until the owner taps, and the tap says so.
    func testReachedGoalStartsEmpty() async throws {
        let hub = try await WatchmanStartHub()
        let model = model(hub)
        model.show()
        let first = try await sentDraft(hub)
        XCTAssertEqual(first.action.entityID, "432")
        XCTAssertEqual(first.action.params["redraft"], .bool(false))
        try await answer(hub, first, revision: 3, reached: true)
        try await poll({ model.isReached }, "the reached goal")
        let form = try XCTUnwrap(model.form)
        XCTAssertEqual(form.goal, "")
        XCTAssertFalse(model.isDrafting)
        XCTAssertFalse(model.canStart(hasTask: true))
        model.show()
        XCTAssertEqual(try hub.rows(.watchmanStartDraft), [], "no draft before the owner's tap")

        model.draftTapped(text: nil)
        let second = try await sentDraft(hub)
        XCTAssertEqual(second.action.params["redraft"], .bool(true))
        try await answer(hub, second, goal: "Imports work", criteria: ["Tests pass"], revision: 3)
        try await poll({ form.goal == "Imports work" }, "the new draft")
        XCTAssertFalse(model.isReached)
        XCTAssertEqual(model.params(brief: nil, uploadIDs: [])?.revision, 3)
        XCTAssertTrue(model.offersDraft, "the button for the next one is still there")

        model.draftTapped(text: nil)
        let third = try await sentDraft(hub)
        XCTAssertEqual(third.action.params["redraft"], .bool(true), "or the tower answers the old goal is reached")
    }

    func testClippedDraftSaysSo() async throws {
        let hub = try await WatchmanStartHub()
        let model = model(hub)
        model.show()
        try await answer(
            hub, try await sentDraft(hub), goal: "The board exports", criteria: ["Tests pass"], clipped: true)
        try await poll({ model.isClipped }, "the clipped draft")
        XCTAssertEqual(model.form?.goal, "The board exports")
        XCTAssertEqual(model.form?.draftedFrom, WatchmanStartHub.targetID)
        XCTAssertEqual(model.draftNote, "Drafted from the first part of the text")
        model.draftTapped(text: nil)
        XCTAssertNil(model.draftNote, "gone with the next draft")
    }

    /// A kept start fills the fields; the goal's revision is asked for, and its goal is reached: nothing stands empty.
    func testReachedGoalUnderFilledFieldsSaysNothing() async throws {
        let hub = try await WatchmanStartHub()
        let model = model(hub)
        var params = WatchmanStartHub.params
        params.revision = 2
        model.fill(from: params)
        model.show()
        try await answer(hub, try await sentDraft(hub), revision: 3, reached: true)
        try await poll({ !model.isDrafting }, "the revision")
        XCTAssertEqual(model.form?.goal, params.goal)
        XCTAssertFalse(model.isReached, "'Write a new one.' over a goal that is written")
        XCTAssertTrue(model.offersDraft, "the draft of a new goal is still the owner's to ask for")
    }

    /// The owner typed before the answer came, or types after it: the note goes, the button and his text stay.
    func testReachedGoalOverTypedTextStillOffersTheDraft() async throws {
        let hub = try await WatchmanStartHub()
        let model = model(hub)
        model.show()
        let form = try XCTUnwrap(model.form)
        XCTAssertFalse(model.offersDraft, "the target's draft comes by itself")
        form.goal = "Mine"
        form.criteria = [.init(text: "My criterion")]
        try await answer(hub, try await sentDraft(hub), revision: 3, reached: true)
        try await poll({ !model.isDrafting }, "the answer")
        XCTAssertEqual(form.goal, "Mine")
        XCTAssertEqual(form.criteria.map(\.text), ["My criterion"])
        XCTAssertFalse(model.isReached)
        XCTAssertTrue(model.offersDraft)

        (form.goal, form.criteria) = ("", [])
        XCTAssertTrue(model.isReached, "blank again: the note says why")
        XCTAssertTrue(model.offersDraft)
    }

    /// While Watchman cannot be chosen nothing is asked for on its behalf; once it can, the draft is.
    func testABlockedFormAsksForNoDraft() async throws {
        let hub = try await WatchmanStartHub()
        let fresh = model(hub)
        fresh.holdsDrafts = true
        fresh.show()
        XCTAssertFalse(fresh.isDrafting)
        // A refusal that needs the goal's revision again, seen meanwhile.
        let refused = model(hub)
        refused.holdsDrafts = true
        let row = try await hub.start()
        try await hub.answer(row, .failed, code: "stale", reason: .conflict, message: "Stale")
        XCTAssertTrue(refused.refused(try hub.row()))
        XCTAssertFalse(refused.isDrafting)
        XCTAssertEqual(try hub.rows(.watchmanStartDraft), [])

        for model in [fresh, refused] {
            model.holdsDrafts = false
            model.show()
            XCTAssertTrue(model.isDrafting)
        }
        try await poll({ (try? hub.rows(.watchmanStartDraft).count) == 2 }, "one draft each")
    }

    /// The tower no longer has them: a next start with the same ids would be refused as well.
    func testMissingImagesAreNotSentAgain() async throws {
        let hub = try await WatchmanStartHub()
        let model = model(hub)
        var params = WatchmanStartHub.params
        params.uploadIDs = ["a", "b"]
        let row = try await hub.start(params: params)
        try await hub.answer(row, .failed, reason: .attachmentMissing, message: "Images missing")
        XCTAssertTrue(model.refused(try hub.row()))
        XCTAssertEqual(model.kept?.uploadIDs ?? [], [])
        XCTAssertEqual(model.refusedUploads, ["a", "b"])
        XCTAssertEqual(model.params(brief: "x", uploadIDs: ["a", "b", "c"])?.uploadIDs, ["c"], "the strip still holds them")
    }

    func testDraftKeepsTypedFields() async throws {
        let hub = try await WatchmanStartHub()
        let model = model(hub)
        model.show()
        let form = try XCTUnwrap(model.form)
        let row = try await sentDraft(hub)
        XCTAssertTrue(model.isDrafting)
        form.goal = "My own goal"
        try await answer(hub, row, goal: "Drafted", criteria: ["Tests pass"])
        try await poll({ !model.isDrafting }, "the draft")
        XCTAssertEqual(form.goal, "My own goal")
        XCTAssertEqual(form.criteria.map(\.text), ["Tests pass"])
    }

    /// The task changed, or the sheet is gone: what the tower drafted on the older one is not taken.
    func testDraftForAnOlderTextOrAClosedFormIsDropped() async throws {
        let hub = try await WatchmanStartHub()
        let model = model(hub, target: nil)
        let form = try XCTUnwrap(model.form)
        model.draftTapped(text: "  ")
        XCTAssertFalse(model.isDrafting, "nothing to draft from")
        model.draftTapped(text: "Export the board")
        let older = try await sentDraft(hub)
        XCTAssertNil(older.action.entityID)
        XCTAssertEqual(older.action.params["text"], .string("Export the board"))
        model.textChanged("Import the board")
        XCTAssertFalse(model.isDrafting)
        var echo = older.action
        echo.status = .applied
        echo.result = [
            "goal": .string("Old"), "criteria": .array([.string("Old")]), "revision": .integer(0), "stored": .bool(false),
            "reached": .bool(false), "clipped": .bool(false)
        ]
        hub.forms.receiveApplied(echo)
        XCTAssertEqual(form.goal, "")

        model.draftTapped(text: "Import the board")
        try await poll({ (try? hub.rows(.watchmanStartDraft).contains { $0.action.params["text"] == .string("Import the board") }) == true },
                       "the second draft")
        model.close()
        var closed = try XCTUnwrap(try hub.rows(.watchmanStartDraft).last).action
        closed.status = .applied
        closed.result = echo.result
        hub.forms.receiveApplied(closed)
        XCTAssertEqual(form.goal, "")
    }

    /// The tower refused the draft, answered nonsense, or never answered: the fields stay the owner's.
    func testDraftFailureKeepsTheForm() async throws {
        let hub = try await WatchmanStartHub()
        let model = model(hub)
        model.show()
        let form = try XCTUnwrap(model.form)
        form.goal = "My own goal"
        try await hub.answer(try await sentDraft(hub), .failed, reason: .conflict, message: "Couldn't draft")
        model.receive(rows: try hub.store.pendingActions())
        XCTAssertEqual(form.draft, .failed)
        XCTAssertEqual(form.goal, "My own goal")
        XCTAssertEqual(try hub.rows(.watchmanStartDraft), [], "a draft's refusal is not the owner's to retry")
        XCTAssertEqual(WatchmanText.draftFailed, "Couldn't draft — write them yourself")

        model.draftTapped(text: nil)
        try await hub.answer(try await sentDraft(hub), .applied, more: ["goal": .integer(1)])
        try await poll({ form.draft == .failed }, "an unreadable answer")

        model.draftTapped(text: nil)
        _ = try await sentDraft(hub)
        try await poll({ hub.sleeper.waitingCount == 1 }, "the wait for the draft")
        XCTAssertEqual(hub.sleeper.requested.last, .seconds(WatchmanStartModel.draftWait))
        hub.sleeper.tick()
        try await poll({ form.draft == .failed }, "the tower is away")
        form.criteria = [.init(text: "Tests pass")]
        XCTAssertTrue(model.canStart(hasTask: true), "a failed draft does not stop the start")
    }

    /// Spec decision 3: `stale` before the launch keeps what was typed and learns the goal's revision again.
    func testStaleBeforeTheLaunchKeepsTheForm() async throws {
        let hub = try await WatchmanStartHub()
        let model = model(hub)
        model.show()
        try await answer(hub, try await sentDraft(hub), goal: "Drafted", criteria: ["Tests pass"], revision: 1, stored: true)
        try await poll({ model.form?.goal == "Drafted" }, "the draft")
        model.form?.goal = "Typed"
        let params = try XCTUnwrap(model.params(brief: "Mind the header", uploadIDs: ["image"]))
        XCTAssertEqual(params.revision, 1)
        let sent = try await hub.start(params: params)
        try await hub.answer(sent, .failed, code: "stale", reason: .conflict, message: "The goal changed")
        let progress = try XCTUnwrap(try hub.progress())
        XCTAssertEqual(progress.phase, .notStarted)
        XCTAssertEqual(progress.place(followed: sent.id, forWatchman: true, startsAnew: false), .form)
        let row = try XCTUnwrap(progress.row)
        XCTAssertTrue(model.refused(row))
        XCTAssertFalse(model.refused(row), "a refusal is taken once")
        XCTAssertEqual(model.form?.goal, "Typed")
        XCTAssertEqual(model.refusal, "The goal changed on your tower. Check it and start again.")
        XCTAssertEqual(model.kept?.uploadIDs, ["image"])
        try await answer(hub, try await sentDraft(hub), goal: "Stored now", criteria: ["Other"], revision: 2, stored: true)
        try await poll({ model.params(brief: nil, uploadIDs: [])?.revision == 2 }, "the revision learned again")
        XCTAssertEqual(model.form?.goal, "Typed")
        XCTAssertEqual(model.form?.criteria.map(\.text), ["Tests pass"])
    }

    func testTwoTapsSendOneStart() async throws {
        let hub = try await WatchmanStartHub()
        async let first: Void = hub.starter.startWatchman(WatchmanStartHub.target, params: WatchmanStartHub.params)
        async let second: Void = hub.starter.startWatchman(WatchmanStartHub.target, params: WatchmanStartHub.params)
        _ = await (first, second)
        await hub.starter.startWatchman(WatchmanStartHub.target, params: WatchmanStartHub.params)
        XCTAssertEqual(try hub.rows().count, 1)
        XCTAssertNil(hub.starter.watchmanSendError)
    }
}
