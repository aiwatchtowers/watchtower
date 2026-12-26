import Foundation
import WatchtowerE2ETesting
import XCTest
@testable import WatchtowerKit
@testable import WatchtowerSync

/// `watchman_start` and its draft (#3675): what goes over the wire, what an answer means, and the form they fill.
final class WatchmanStartTests: XCTestCase {
    private let params = WatchmanStartParams(
        workbenchID: 3, brief: "Export the settings", uploadIDs: ["u1", "u2"], goal: "Settings can be exported",
        criteria: ["A file is written", "Tests pass"], revision: 4, autoMerge: "umbrella",
        reviews: WatchmanReviewChoices([.design: .me, .plan: .watchman]), draftedFrom: 34,
        draftedCriteria: ["Tests pass"])

    // MARK: - The wire

    func testStartParamsRoundTrip() throws {
        XCTAssertEqual(WatchmanStartParams.actionKind, .watchmanStart)
        let wire = try params.wireParams()
        XCTAssertEqual(wire, [
            "workbench_id": .integer(3), "brief": .string("Export the settings"),
            "upload_ids": .array([.string("u1"), .string("u2")]), "goal": .string("Settings can be exported"),
            "criteria": .array([.string("A file is written"), .string("Tests pass")]), "revision": .integer(4),
            "auto_merge": .string("umbrella"),
            "reviews": .object(["design": .string("me"), "plan": .string("watchman")]),
            "drafted_from": .integer(34), "drafted_criteria": .array([.string("Tests pass")])
        ])
        XCTAssertEqual(try WatchmanStartParams(wireParams: wire), params)
    }

    func testStartParamsLeaveAbsentOptionalsOut() throws {
        let bare = WatchmanStartParams(workbenchID: 3, goal: "G", criteria: ["C"], revision: 0)
        let wire = try bare.wireParams()
        XCTAssertEqual(Set(wire.keys), ["workbench_id", "upload_ids", "goal", "criteria", "revision"])
        XCTAssertEqual(try WatchmanStartParams(wireParams: wire), bare)
    }

    func testDraftParamsRoundTrip() throws {
        XCTAssertEqual(WatchmanStartDraftParams.actionKind, .watchmanStartDraft)
        let typed = WatchmanStartDraftParams(workbenchID: 3, text: "Export the settings")
        XCTAssertEqual(
            try typed.wireParams(),
            ["workbench_id": .integer(3), "text": .string("Export the settings"), "redraft": .bool(false)])
        XCTAssertEqual(try WatchmanStartDraftParams(wireParams: typed.wireParams()), typed)
        let again = WatchmanStartDraftParams(workbenchID: 3, redraft: true)
        XCTAssertEqual(try again.wireParams(), ["workbench_id": .integer(3), "redraft": .bool(true)])
        XCTAssertEqual(try WatchmanStartDraftParams(wireParams: again.wireParams()), again)
    }

    func testDraftResultRoundTrip() throws {
        let draft = WatchmanStartDraft(
            goal: "G", criteria: ["A", "B"], revision: 5, stored: true, reached: false, clipped: true)
        let data = try RelayCoder.makeEncoder().encode(draft)
        XCTAssertEqual(try RelayCoder.makeDecoder().decode(WatchmanStartDraft.self, from: data), draft)
        XCTAssertEqual(
            WatchmanStartDraft.decode([
                "goal": .string("G"), "criteria": .array([.string("A"), .string("B")]), "revision": .integer(5),
                "stored": .bool(true), "reached": .bool(false), "clipped": .bool(true)
            ]),
            draft)
    }

    /// A reached goal's answer is `{reached, revision}` alone.
    func testDraftResultReadsMissingKeysAsNone() {
        XCTAssertEqual(
            WatchmanStartDraft.decode(["reached": .bool(true), "revision": .integer(7)]),
            WatchmanStartDraft(goal: "", criteria: [], revision: 7, stored: false, reached: true, clipped: false))
        XCTAssertEqual(WatchmanStartDraft.decode([:]), WatchmanStartDraft())
        XCTAssertNil(WatchmanStartDraft.decode(nil))
        XCTAssertNil(WatchmanStartDraft.decode(["goal": .integer(1)]), "not a draft")
    }

    // MARK: - What an answer means

    private func action(_ result: [String: JSONValue]? = nil, entity: String? = "34") -> ActionRequestPayload {
        var action = ActionRequestPayload(
            id: "A1", kind: .watchmanStart, entityID: entity, createdAt: Date(timeIntervalSince1970: 1_700_000_000))
        action.status = .applied
        action.result = result
        return action
    }

    private func row(
        _ state: PendingAction.State,
        reason: ActionReason? = nil,
        message: String? = nil,
        result: [String: JSONValue]? = nil,
        echo: ActionStatus? = nil,
        delivery: Delivery? = .settled,
        answered: Bool = false
    ) -> PendingAction {
        let action = action()
        return PendingAction(
            id: action.id, action: action, entityRecordName: "workbench_target-34", createdAt: action.createdAt,
            state: state, errorMessage: message, reason: reason, result: result, echoStatus: echo, actionSeq: 1,
            epoch: 1, delivery: delivery, undeliveredReason: delivery == .undelivered ? .noAnswer : nil,
            answeredAt: answered ? action.createdAt : nil)
    }

    /// Spec §4's Result table: a failed answer with a session id means the session was started.
    func testFailedWithASessionMeansItRuns() {
        let session: [String: JSONValue] = ["session_id": .integer(12)]
        // applied
        XCTAssertEqual(
            WatchmanStartOutcome(applied: action(["session_id": .integer(12), "target_id": .integer(34)])),
            .handedOver(session: 12, target: 34, warning: nil))
        XCTAssertEqual(
            WatchmanStartOutcome(applied: action([
                "session_id": .integer(12), "target_id": .integer(34), "warning": .string("The board was not updated")
            ])),
            .handedOver(session: 12, target: 34, warning: "The board was not updated"))
        // failed, any reason but outcome_unknown, with a session
        XCTAssertEqual(
            WatchmanStartOutcome(row(
                .failed, reason: .conflict, message: "The goal changed",
                result: ["session_id": .integer(12), "code": .string("stale")])),
            .handOverRefused(session: 12, reason: "The goal changed", code: "stale", cause: .conflict))
        XCTAssertEqual(
            WatchmanStartOutcome(row(.failed, reason: .writeFailed, result: session)),
            .handOverRefused(session: 12, reason: "Your tower could not save this", code: nil, cause: .writeFailed))
        XCTAssertEqual(
            WatchmanStartOutcome(row(.failed, reason: .notFound, message: "The target is gone", result: session)),
            .handOverRefused(session: 12, reason: "The target is gone", code: nil, cause: .notFound))
        // failed, outcome_unknown
        XCTAssertEqual(
            WatchmanStartOutcome(row(.failed, reason: .outcomeUnknown, result: session)), .restarted(session: 12))
        XCTAssertEqual(WatchmanStartOutcome(row(.failed, reason: .outcomeUnknown)), .restartedDuringLaunch)
        // failed, any other reason
        XCTAssertEqual(
            WatchmanStartOutcome(row(.failed, reason: .conflict, result: ["code": .string("goal_reached")])), .notStarted)
        XCTAssertEqual(WatchmanStartOutcome(row(.failed, reason: .expired)), .notStarted)
    }

    /// `not_permitted` is newer than this build's reasons: it reads as none, and the session still runs.
    func testARefusalWithAnUnknownReasonKeepsTheHubsSentence() async throws {
        let (store, outbox) = try await outbox(replicaPath())
        let id = try await outbox.enqueue(
            kind: .watchmanStart, entityRecordName: "workbench_target-34", params: params.wireParams())
        let sent = try queued(store, id)
        var echo = sent.action
        echo.actionSeq = sent.actionSeq
        echo.status = .failed
        echo.reason = .conflict
        echo.errorMessage = "This phone may not hand over"
        echo.result = ["session_id": .integer(12)]
        let wire = try XCTUnwrap(String(data: RelayCoder.makeEncoder().encode(echo), encoding: .utf8))
            .replacingOccurrences(of: #""conflict""#, with: #""not_permitted""#)
        XCTAssertTrue(wire.contains("not_permitted"))
        try await outbox.applyEcho(try RelayCoder.makeDecoder().decode(ActionRequestPayload.self, from: Data(wire.utf8)))
        XCTAssertEqual(
            WatchmanStartOutcome(try queued(store, id)),
            .handOverRefused(session: 12, reason: "This phone may not hand over", code: nil, cause: nil))
    }

    func testAPendingRowWaitsUntilItHasASession() {
        XCTAssertEqual(WatchmanStartOutcome(row(.pending, delivery: .queued)), .waiting)
        XCTAssertEqual(WatchmanStartOutcome(row(.pending, echo: .received, delivery: .sent, answered: true)), .waiting)
        XCTAssertEqual(WatchmanStartOutcome(row(.pending, delivery: .sent, answered: true)), .waiting, "held without an id")
        XCTAssertEqual(
            WatchmanStartOutcome(row(.pending, result: ["session_id": .integer(12)], delivery: .sent, answered: true)),
            .sessionStarted(12))
        XCTAssertEqual(
            WatchmanStartOutcome(row(.pending, result: ["session_id": .integer(0)], delivery: .sent, answered: true)),
            .waiting, "0 is no session")
    }

    /// Withdrawn after 24 h: an answered start may have run, one never answered did not.
    func testAWithdrawnRowIsNotStartedOnlyWhenNeverAnswered() {
        XCTAssertEqual(
            WatchmanStartOutcome(row(
                .failed, result: ["session_id": .integer(12)], delivery: .undelivered, answered: true)),
            .restarted(session: 12))
        XCTAssertEqual(
            WatchmanStartOutcome(row(.failed, echo: .received, delivery: .undelivered, answered: true)),
            .restartedDuringLaunch)
        XCTAssertEqual(
            WatchmanStartOutcome(row(.failed, delivery: .undelivered, answered: true)), .restartedDuringLaunch)
        XCTAssertEqual(WatchmanStartOutcome(row(.failed, delivery: .undelivered)), .notStarted)
        // A legacy row says so by its message only.
        let silent = ActionOutbox.silentPendingMessage
        XCTAssertEqual(
            WatchmanStartOutcome(row(.failed, message: silent, echo: .received, delivery: nil)), .restartedDuringLaunch)
        XCTAssertEqual(WatchmanStartOutcome(row(.failed, message: silent, delivery: nil)), .notStarted)
    }

    /// An applied answer without a session, which no hub sends, is never read as one.
    func testAnAppliedEchoWithoutASessionSaysNothing() {
        XCTAssertEqual(WatchmanStartOutcome(applied: action([:])), .waiting)
        XCTAssertEqual(
            WatchmanStartOutcome(applied: action(["session_id": .integer(12)])),
            .handedOver(session: 12, target: 34, warning: nil), "the target it was sent for")
    }

    // MARK: - The outbox, over a restart of the app

    private func outbox(
        _ path: String, hub: InMemoryCloudTransport = InMemoryCloudTransport()
    ) async throws -> (ReplicaStore, ActionOutbox) {
        let keys = try TestE2E.phoneStore()
        let store = try ReplicaStore(path: path, opener: TestE2E.opener(store: keys))
        let secure = TestE2E.phoneTransport(try TestE2E.phone(store: keys), inner: hub)
        let outbox = ActionOutbox(transport: secure, store: store, deviceID: TestE2E.deviceID.uuidString)
        try await outbox.enableOrderedActions()
        await outbox.setHubID(TestE2E.hubID.uuidString)
        return (store, outbox)
    }

    private func replicaPath() throws -> String {
        let folder = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        addTeardownBlock { try? FileManager.default.removeItem(at: folder) }
        return folder.appendingPathComponent("replica.sqlite").path
    }

    private func queued(_ store: ReplicaStore, _ id: String) throws -> PendingAction {
        try XCTUnwrap(store.pendingActions().first { $0.id == id })
    }

    /// The app was closed between `held` and the answer, and again on the refused screen: the goal, the criteria, the
    /// choices, the reason and the session are all on disk.
    func testFailedWatchmanStartKeepsParamsAcrossReopen() async throws {
        let path = try replicaPath()
        let id: String
        var echo: ActionRequestPayload
        do {
            let (store, outbox) = try await outbox(path)
            id = try await outbox.enqueue(
                kind: .watchmanStart, entityRecordName: "workbench_target-34", params: params.wireParams())
            let row = try queued(store, id)
            echo = row.action
            echo.actionSeq = row.actionSeq
            echo.status = .held
            echo.result = ["session_id": .integer(12)]
            try await outbox.applyEcho(echo)
            try store.reader.close()
        }
        do {
            let (store, outbox) = try await outbox(path)
            XCTAssertEqual(WatchmanStartOutcome(try queued(store, id)), .sessionStarted(12))
            echo.status = .failed
            echo.reason = .conflict
            echo.errorMessage = "The goal changed"
            echo.result = ["session_id": .integer(12), "code": .string("stale")]
            try await outbox.applyEcho(echo)
            try store.reader.close()
        }
        let (store, _) = try await outbox(path)
        let kept = try queued(store, id)
        XCTAssertEqual(try WatchmanStartParams(wireParams: kept.action.params), params)
        XCTAssertEqual(kept.action.entityID, "34")
        XCTAssertEqual(kept.reason, .conflict)
        XCTAssertEqual(kept.result, echo.result)
        XCTAssertEqual(
            WatchmanStartOutcome(kept),
            .handOverRefused(session: 12, reason: "The goal changed", code: "stale", cause: .conflict))
    }

    /// The tower answered and nothing more came for a day: the sweep lists the row, and the session may run.
    func testAStartSweptAfterAnAnswerMayRun() async throws {
        let answers: [(ActionStatus, [String: JSONValue]?, WatchmanStartOutcome)] = [
            (.held, ["session_id": .integer(12)], .restarted(session: 12)), (.received, nil, .restartedDuringLaunch)
        ]
        for (status, result, outcome) in answers {
            let hub = InMemoryCloudTransport()
            let (store, outbox) = try await outbox(replicaPath(), hub: hub)
            let id = try await outbox.enqueue(
                kind: .watchmanStart, entityRecordName: "workbench_target-34", params: params.wireParams())
            let row = try queued(store, id)
            var echo = row.action
            echo.actionSeq = row.actionSeq
            echo.status = status
            echo.result = result
            _ = try await outbox.flush()
            let seq = try XCTUnwrap(row.actionSeq)
            try await TestE2E.hubTransport(inner: hub).save([CloudRecordFactory.orderedRecord(
                for: echo, actionSeq: seq, deviceID: TestE2E.deviceID, modifiedAt: Date())])
            let swept = try await outbox.sweepSilentPending(olderThan: .seconds(-1))
            XCTAssertEqual(swept, [id])
            XCTAssertEqual(WatchmanStartOutcome(try queued(store, id)), outcome)
        }
    }

    /// The final answer came and `held` never did: it names the session itself.
    func testTheFinalAnswerNeedsNoHeld() async throws {
        let (store, outbox) = try await outbox(replicaPath())
        let id = try await outbox.enqueue(
            kind: .watchmanStart, entityRecordName: "workbench_target-34", params: params.wireParams())
        let row = try queued(store, id)
        var echo = row.action
        echo.actionSeq = row.actionSeq
        echo.status = .failed
        echo.reason = .outcomeUnknown
        echo.result = ["session_id": .integer(12)]
        try await outbox.applyEcho(echo)
        XCTAssertEqual(WatchmanStartOutcome(try queued(store, id)), .restarted(session: 12))
    }

    // MARK: - The form

    private func reviews(unset: Set<WatchmanReviewDoc>) -> WatchmanReviews {
        func review(_ doc: WatchmanReviewDoc) -> WatchmanReview {
            WatchmanReview(value: .watchman, isProjectValue: !unset.contains(doc), preFill: .watchman)
        }
        return WatchmanReviews(design: review(.design), spec: review(.spec), plan: review(.plan))
    }

    @MainActor
    private func form(
        merge: Bool = true, unset: Set<WatchmanReviewDoc> = [], text: String? = nil, target: Int64 = 0
    ) -> WatchmanGoalForm {
        WatchmanGoalForm(
            setup: WatchmanSetup(autoMerge: .umbrella, isProjectValue: merge, reviews: reviews(unset: unset)),
            targetText: text, targetID: target)
    }

    @MainActor
    func testFormFromASetupRecord() throws {
        let stored = form(text: " Export the settings ")
        XCTAssertEqual(stored.purpose, .handOver)
        XCTAssertEqual(stored.goal, "Export the settings")
        XCTAssertTrue(stored.criteria.isEmpty)
        XCTAssertFalse(stored.asksMerging)
        XCTAssertTrue(stored.reviewRows.isEmpty)
        XCTAssertNil(stored.startParams(workbenchID: 3, brief: nil, uploadIDs: []), "no criterion yet")
        stored.criteria = [.init(text: " Tests pass "), .init(text: " ")]
        XCTAssertEqual(
            stored.startParams(workbenchID: 3, brief: " ", uploadIDs: ["u1"]),
            WatchmanStartParams(
                workbenchID: 3, uploadIDs: ["u1"], goal: "Export the settings", criteria: ["Tests pass"], revision: 0))

        let asking = form(merge: false, unset: [.spec])
        XCTAssertEqual(asking.goal, "")
        XCTAssertTrue(asking.asksMerging)
        XCTAssertEqual(asking.reviewRows, [.spec])
        asking.goal = "G"
        asking.criteria = [.init(text: "C")]
        XCTAssertNil(asking.startParams(workbenchID: 3, brief: "B", uploadIDs: []), "who merges is not chosen")
        asking.mergePick = .off
        asking.pickReview(.spec, .me)
        XCTAssertEqual(
            asking.startParams(workbenchID: 3, brief: " B ", uploadIDs: []),
            WatchmanStartParams(
                workbenchID: 3, brief: "B", goal: "G", criteria: ["C"], revision: 0, autoMerge: "off",
                reviews: WatchmanReviewChoices([.spec: .me])))
    }

    @MainActor
    func testADraftFillsOnlyUntouchedFields() throws {
        let form = form(text: "Export the settings", target: 34)
        form.startDraft()
        form.goal = "My own goal"
        form.apply(WatchmanStartDraft(goal: "Drafted", criteria: ["A", "B"], revision: 4))
        XCTAssertEqual(form.draft, .filled)
        XCTAssertEqual(form.goal, "My own goal")
        XCTAssertEqual(form.criteria.map(\.text), ["A", "B"])
        form.criteria.append(.init(text: "Mine"))
        let sent = try XCTUnwrap(form.startParams(workbenchID: 3, brief: nil, uploadIDs: []))
        XCTAssertEqual(sent.revision, 4)
        XCTAssertEqual(sent.draftedFrom, 34)
        XCTAssertEqual(sent.draftedCriteria, ["A", "B"])

        form.apply(WatchmanStartDraft(goal: "Again", criteria: ["C"], revision: 5))
        XCTAssertEqual(form.goal, "My own goal")
        XCTAssertEqual(form.criteria.map(\.text), ["A", "B", "Mine"], "changed since: the owner's now")
        XCTAssertEqual(form.startParams(workbenchID: 3, brief: nil, uploadIDs: [])?.revision, 5)
    }

    /// A stored goal is the target's own, and a text has no target: neither is "drafted from".
    @MainActor
    func testOnlyATargetsDraftIsMarkedAsDrafted() throws {
        let stored = form(text: "Export the settings", target: 34)
        stored.startDraft()
        stored.apply(WatchmanStartDraft(goal: "Stored", criteria: ["A"], revision: 4, stored: true))
        XCTAssertEqual(stored.draft, .none)
        XCTAssertEqual(stored.goal, "Stored")
        XCTAssertEqual(stored.criteria.map(\.text), ["A"])
        let sent = try XCTUnwrap(stored.startParams(workbenchID: 3, brief: nil, uploadIDs: []))
        XCTAssertEqual(sent.revision, 4)
        XCTAssertNil(sent.draftedFrom)
        XCTAssertNil(sent.draftedCriteria)

        let typed = form()
        typed.startDraft()
        typed.apply(WatchmanStartDraft(goal: "Drafted", criteria: ["A"]))
        XCTAssertEqual(typed.draft, .filled)
        XCTAssertNil(try XCTUnwrap(typed.startParams(workbenchID: 3, brief: "B", uploadIDs: [])).draftedFrom)
    }

    /// A stored goal the typed text would replace is shown, whole, before Start can replace it.
    @MainActor
    func testAStoredGoalUnderTypedTextIsShown() throws {
        let stored = WatchmanStartDraft(goal: "Stored", criteria: ["A", "B"], revision: 3, stored: true)
        let goal = form(text: "Export the settings", target: 34)
        goal.goal = "Mine"
        goal.apply(stored)
        XCTAssertEqual(goal.goal, "Mine")
        XCTAssertEqual(goal.criteria.map(\.text), ["A", "B"])
        XCTAssertEqual(goal.savedElsewhere?.goal, "Stored")
        XCTAssertEqual(goal.savedElsewhere?.criteria, ["A", "B"])

        // The start was refused as stale; the next answer has the goal stored meanwhile.
        goal.apply(WatchmanStartDraft(goal: "Newer", criteria: ["C"], revision: 4, stored: true))
        XCTAssertEqual(goal.goal, "Mine")
        XCTAssertEqual(goal.savedElsewhere?.goal, "Newer")
        XCTAssertEqual(goal.savedElsewhere?.criteria, ["C"])
        XCTAssertEqual(goal.startParams(workbenchID: 3, brief: nil, uploadIDs: [])?.revision, 4)
        goal.apply(WatchmanStartDraft(goal: "Drafted", criteria: ["D"], revision: 0))
        XCTAssertNil(goal.savedElsewhere, "nothing is stored any more")

        let criteria = form(text: "Export the settings", target: 34)
        criteria.criteria = [.init(text: "Mine")]
        criteria.apply(stored)
        XCTAssertEqual(criteria.goal, "Stored")
        XCTAssertEqual(criteria.criteria.map(\.text), ["Mine"])
        XCTAssertEqual(criteria.savedElsewhere?.goal, "Stored")
        XCTAssertEqual(criteria.savedElsewhere?.criteria, ["A", "B"])

        let untouched = form(text: "Export the settings", target: 34)
        untouched.apply(stored)
        XCTAssertNil(untouched.savedElsewhere)
    }

    /// What was kept with the request comes back as the owner's own text; the revision comes from a new answer.
    @MainActor
    func testKeptParamsRefillTheForm() throws {
        let form = form(merge: false, unset: [.design, .plan], text: "Settings can be exported", target: 34)
        form.refill(from: params)
        let again = try XCTUnwrap(form.startParams(workbenchID: 3, brief: params.brief, uploadIDs: params.uploadIDs))
        var expected = params
        expected.revision = 0
        XCTAssertEqual(again, expected)

        form.apply(WatchmanStartDraft(goal: "Stored", criteria: ["A"], revision: 6, stored: true))
        expected.revision = 6
        XCTAssertEqual(form.startParams(workbenchID: 3, brief: params.brief, uploadIDs: params.uploadIDs), expected)
        XCTAssertEqual(form.savedElsewhere?.goal, "Stored")

        // A new draft on a reached goal has its revision, but nothing stored to replace.
        form.apply(WatchmanStartDraft(goal: "Drafted", criteria: ["D"], revision: 7))
        form.refill(from: params)
        XCTAssertNil(form.savedElsewhere)
        XCTAssertEqual(form.startParams(workbenchID: 3, brief: nil, uploadIDs: [])?.revision, 7)

        // The project has stored its choices since, and the form is for another target.
        let other = self.form(target: 35)
        other.refill(from: params)
        let sent = try XCTUnwrap(other.startParams(workbenchID: 3, brief: nil, uploadIDs: []))
        XCTAssertNil(sent.autoMerge)
        XCTAssertNil(sent.reviews)
        XCTAssertNil(sent.draftedFrom)
        XCTAssertNil(sent.draftedCriteria)
    }

    /// The sheet of a session that runs has its goal from the record: a kept one never replaces it unseen.
    @MainActor
    func testKeptParamsOnASessionsFormShowItsStoredGoal() {
        typealias Phone = WatchmanSessionTestPhone
        let stored = Phone.record(revision: 3, goal: "Stored", criteria: ["A"])
        let form = WatchmanGoalForm(record: stored, purpose: .handOver, targetText: "")
        form.refill(from: params)
        XCTAssertEqual(form.goal, params.goal)
        XCTAssertEqual(form.savedElsewhere?.goal, "Stored")
        XCTAssertEqual(form.savedElsewhere?.criteria, ["A"])

        let same = WatchmanGoalForm(
            record: Phone.record(revision: 3, goal: params.goal, criteria: params.criteria), purpose: .handOver, targetText: "")
        same.refill(from: params)
        XCTAssertNil(same.savedElsewhere)

        let none = WatchmanGoalForm(record: Phone.record(), purpose: .handOver, targetText: "Export the settings")
        none.refill(from: params)
        XCTAssertNil(none.savedElsewhere)

        let moved = WatchmanGoalForm(record: Phone.record(), purpose: .handOver, targetText: "")
        moved.follow(stored)
        XCTAssertEqual(moved.goal, "Stored")
        moved.refill(from: params)
        XCTAssertEqual(moved.savedElsewhere?.goal, "Stored")

        // The record lost its goal: nothing is stored any more.
        let gone = WatchmanGoalForm(record: stored, purpose: .handOver, targetText: "")
        gone.follow(Phone.record())
        gone.refill(from: params)
        XCTAssertNil(gone.savedElsewhere)
    }

    /// A child session shows an ancestor's goal, which its hand-over does not replace: nothing is "saved elsewhere".
    @MainActor
    func testAnAncestorsGoalIsNotSavedElsewhereOnAHandOver() {
        typealias Phone = WatchmanSessionTestPhone
        let ancestor = WatchmanSession.Goal(
            targetID: 99, text: "The parent's", revision: 5, reachedAt: nil, criteria: [.init(id: 1, text: "P", verdict: .open)])
        let child = WatchmanSession(sessionID: 12, targetID: 34, armed: false, since: nil, goal: ancestor, merging: .notSet)
        let form = WatchmanGoalForm(record: child, purpose: .handOver, targetText: "")
        form.refill(from: params)
        XCTAssertNil(form.savedElsewhere)
        XCTAssertEqual(form.handOverParams.revision, 0)

        // The same while the sheet is open: typed text stays, and the ancestor's goal is not shown as replaced.
        let open = WatchmanGoalForm(record: Phone.record(revision: 3, goal: "Own", criteria: ["A"]), purpose: .handOver, targetText: "")
        open.goal = "Typed"
        open.follow(child)
        open.reload(child)
        XCTAssertEqual(open.goal, "Typed")
        XCTAssertNil(open.savedElsewhere)
        open.refill(from: params)
        XCTAssertNil(open.savedElsewhere)

        // A goal edit writes the goal it shows, the ancestor's too: that one is stored.
        let edit = WatchmanGoalForm(record: child, purpose: .goal, targetText: "")
        edit.refill(from: params)
        XCTAssertEqual(edit.savedElsewhere?.goal, "The parent's")
    }

    @MainActor
    func testAReachedGoalLeavesTheFormEmpty() throws {
        let form = form(text: "Export the settings", target: 34)
        form.startDraft()
        form.apply(WatchmanStartDraft(revision: 7, reached: true))
        XCTAssertEqual(form.draft, .none)
        XCTAssertEqual(form.goal, "")
        XCTAssertTrue(form.criteria.isEmpty)
        form.goal = "Next goal"
        form.criteria = [.init(text: "A")]
        XCTAssertEqual(form.startParams(workbenchID: 3, brief: nil, uploadIDs: [])?.revision, 7)

        form.apply(WatchmanStartDraft(revision: 8, reached: true))
        XCTAssertEqual(form.goal, "Next goal", "typed meanwhile: it stays")
        XCTAssertEqual(form.criteria.map(\.text), ["A"])
    }
}
