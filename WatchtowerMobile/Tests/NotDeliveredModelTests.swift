import WatchtowerKit
import XCTest
@testable import WatchtowerMobile
@testable import WatchtowerSync

/// The Not delivered list (relay client Phase 1, mockup 5a): one row per action that never reached the Mac, oldest
/// first, its one-line summary, its time and why; Retry per row and Dismiss All behind a confirmation.
final class NotDeliveredModelTests: XCTestCase {
    /// Pinned at local noon today: an offset of a few hours never crosses midnight.
    private let now = Calendar.current.date(bySettingHour: 12, minute: 0, second: 0, of: Date()) ?? Date()

    private func item(
        _ id: String,
        _ kind: ActionKind,
        entity: String?,
        params: [String: JSONValue] = [:],
        seq: UInt64 = 1,
        at: Date? = nil,
        delivery: Delivery = .undelivered,
        reason: UndeliveredReason? = .refused,
        isAnswered: Bool = false
    ) -> OutboxItem {
        OutboxItem(
            id: id, kind: kind, entityRecordName: entity, params: params, createdAt: at ?? now, seq: seq,
            delivery: delivery, reason: reason, isAnswered: isAnswered)
    }

    private func model(
        _ items: [OutboxItem], retrying: Set<String> = [], errors: [String: String] = [:]
    ) throws -> NotDeliveredModel {
        // As the view builds it: the Not delivered rows, oldest first.
        NotDeliveredModel(
            items: OutboxItem.ordered(items, .undelivered), snapshot: try demoSnapshot(now: now), macName: "Acme Mac", now: now, calendar: .current,
            retrying: retrying, errors: errors)
    }

    // MARK: - Summaries

    func testTheSummaryPerKind() throws {
        let snapshot = try demoSnapshot(now: now)
        let pick = try AskAnswerParams(
            workbenchID: DemoSeed.acmeID, answer: OwnerAskAnswer(answers: [.init(id: "q1", labels: ["Archive Now"])])
        ).wireParams()
        let approve = try AskAnswerParams(workbenchID: DemoSeed.acmeID, answer: OwnerAskAnswer(verdict: .approved)).wireParams()
        let done = try BoardTargetStatusParams(workbenchID: DemoSeed.acmeID, status: .done, fromStatus: .todo).wireParams()
        let comment = try BoardCommentAddParams(workbenchID: DemoSeed.acmeID, body: "Looks good").wireParams()
        let create = try BoardTargetCreateParams(
            workbenchID: DemoSeed.acmeID, parentID: nil, text: "Write the release notes", intent: "", priority: .medium
        ).wireParams()
        let start = try SessionStartParams(workbenchID: DemoSeed.acmeID, mode: .new, planFirst: false, bringForward: false).wireParams()
        let long = String(repeating: "a", count: 58) + " bcdef"
        let input = try SessionInputParams(text: long).wireParams()
        let allow = try PermissionAnswerParams(requestID: 7, behavior: .allow).wireParams()
        let deny = try PermissionAnswerParams(requestID: 7, behavior: .deny).wireParams()
        let run = try AutomationRunParams(workbenchID: DemoSeed.acmeID, confirmed: true).wireParams()
        let acme = try XCTUnwrap(snapshot.workbench(DemoSeed.acmeID)?.name)
        func watchman(_ id: Int64) throws -> [String: JSONValue] {
            try WatchmanSettingsSetParams(requestID: "r", workbenchID: id, autoMerge: .off, goal: nil).wireParams()
        }
        let cases: [(ActionKind, String?, [String: JSONValue], String)] = try [
            (.askAnswer, "owner_ask-109", pick, "Answer “Which menu wording?” — Archive Now"),
            (.askAnswer, "owner_ask-110", approve, "Answer “Review the ask guard plan” — Approved"),
            (.askAnswer, "owner_ask-999", pick, "Answer an ask — Archive Now"),
            (.boardTargetStatus, "workbench_target-416", done, "Move “Undo Archive Now” to Done"),
            (.boardTargetStatus, "workbench_target-999", done, "Move a task to Done"),
            (.boardCommentAdd, "workbench_target-415", comment, "Comment on “Archive Closed Targets Now”"),
            (.boardCommentReply, "workbench_comment-82", comment, "Comment on “Lane totals”"),
            (.boardTargetCreate, nil, create, "New task “Write the release notes”"),
            (.sessionStart, "workbench_target-415", start, "Start a session for “Archive Closed Targets Now”"),
            (.sessionInput, "terminal_session-10", input, "Send “\(String(long.prefix(60)))…”"),
            (.sessionStop, "terminal_session-10", [:], "Stop “Session report”"),
            (.sessionFinishRequest, "terminal_session-10", [:], "Finish “Session report”"),
            (.sessionInterrupt, "terminal_session-10", [:], "Interrupt “Session report”"),
            (.sessionStop, "terminal_session-999", [:], "Stop a session"),
            (.permissionAnswer, "terminal_session-12", allow, "Allow a permission request"),
            (.permissionAnswer, "terminal_session-12", deny, "Deny a permission request"),
            (.automationRun, "automation-71", run, "Run “Release notes”"),
            (.automationRun, "automation-999", run, "Run an automation"),
            (.watchmanAct, nil, watchman(DemoSeed.acmeID), "Save Watchman settings for “\(acme)”"),
            (.watchmanAct, nil, watchman(999), "Save Watchman settings for a workbench"),
            (.watchmanAct, nil, ["command": .string("watchman.merged")], "Tell Watchman a merge is done"),
            (.watchmanAct, nil, [:], "A Watchman action"),
            // The console's taps and its chat turns went with #3058: an older row of theirs still has a line.
            (.watchmanAct, nil, ["command": .string("orchestrator.undo")], "A Watchman action"),
            (.tuneTurn, nil, ["context_type": .string("orchestrator"), "context_id": .string("7"), "text": .string("stop #59")],
             "An action from this iPhone"),
            (.tuneTurn, nil, ["context_type": .string("session")], "An action from this iPhone"),
            (.boardTargetPriority, "workbench_target-415", [:], "An action from this iPhone")
        ]
        for (kind, entity, params, expected) in cases {
            let row = item("a", kind, entity: entity, params: params)
            XCTAssertEqual(ActionSummary.text(for: row, snapshot: snapshot), expected, "\(kind.rawValue) \(entity ?? "-")")
        }
    }

    /// A Watchman start the tower answered and never finished (#3675) may run: sent again it would start a second
    /// session. One the tower never answered started nothing.
    func testAnsweredWatchmanStartHasNoRetry() async throws {
        for (status, session) in [(ActionStatus.received, Int64?.none), (.held, nil), (.held, 10)] {
            let hub = try await WatchmanStartHub()
            try await hub.giveUp(try await hub.start(), after: status, session: session)
            let pending = try await hub.pending()
            let model = try model(OutboxItem.rows(pending, .undelivered))
            let row = try XCTUnwrap(model.rows.first)
            XCTAssertFalse(row.canRetry, status.rawValue)
            XCTAssertTrue(
                row.detail.hasSuffix("got it but never said how it ended. The session may be running: check Workbench"), row.detail)
            XCTAssertTrue(model.footer.contains("or it never said how they ended"), model.footer)
        }
        let silent = try model([item("a", .watchmanStart, entity: "workbench_target-415", reason: .noAnswer)])
        XCTAssertEqual(silent.rows.first?.canRetry, true)
        XCTAssertFalse(silent.footer.contains("never said"), "today's footer")
        // Another action the tower answered keeps its Retry.
        let ordinary = try model([item("a", .sessionStart, entity: "workbench_target-415", reason: .noAnswer, isAnswered: true)])
        XCTAssertEqual(ordinary.rows.first?.canRetry, true)
    }

    func testTheWatchmanModeSummaries() throws {
        let snapshot = try demoSnapshot(now: now)
        let edit: [String: JSONValue] = ["target_id": .integer(415), "goal": .string("g"),
                                         "criteria": .array([.string("c")]), "revision": .integer(1)]
        let cases: [(ActionKind, String?, [String: JSONValue], String)] = [
            (.watchmanHandOver, "terminal_session-10", [:], "Hand “Session report” to Watchman"),
            (.watchmanStart, "workbench_target-415", [:], "Start Watchman on “Archive Closed Targets Now”"),
            (.watchmanStart, nil, ["brief": .string("Fix the header")], "Start Watchman on “Fix the header”"),
            (.watchmanStartDraft, "workbench_target-415", [:], "Draft a goal for “Archive Closed Targets Now”"),
            (.watchmanGoalEdit, "terminal_session-10", edit, "Change Watchman's goal on “Session report”"),
            (.watchmanInstructionEdit, "terminal_session-10", ["instruction": .string("i")],
             "Change Watchman's instruction on “Session report”"),
            (.watchmanTakeBack, "terminal_session-10", [:], "Take back “Session report”"),
            (.watchmanUndoTakeBack, "terminal_session-999", [:], "Hand a session back to Watchman"),
            (.watchmanGoalSet, "workbench_target-415", [:], "Set the goal of “Archive Closed Targets Now”"),
            (.watchmanFeedback, "watchman_item-12", ["verdict": .string("ok"), "text": .string("")],
             "OK a Watchman decision"),
            (.watchmanFeedback, "watchman_item-12", ["verdict": .string("corrected"), "text": .string("Drop it")],
             "Correct a Watchman decision")
        ]
        for (kind, entity, params, expected) in cases {
            let row = item("a", kind, entity: entity, params: params)
            XCTAssertEqual(ActionSummary.text(for: row, snapshot: snapshot), expected, "\(kind.rawValue) \(entity ?? "-")")
        }
    }

    func testAShortInputIsQuotedWhole() throws {
        let input = try SessionInputParams(text: "Run the tests\nagain").wireParams()
        let row = item("a", .sessionInput, entity: "terminal_session-10", params: input)
        XCTAssertEqual(ActionSummary.text(for: row, snapshot: try demoSnapshot(now: now)), "Send “Run the tests again”")
    }

    // MARK: - The list

    func testTheTitleAndTheFooterNameTheMac() throws {
        XCTAssertEqual(NotDeliveredModel.title, "Not delivered")
        XCTAssertEqual(
            try model([]).footer,
            "These actions never reached Acme Mac. Retry sends them again, after anything you did since.")
    }

    func testRowsAreOldestFirstAndOnlyNotDelivered() throws {
        let model = try model([
            item("c", .sessionStop, entity: "terminal_session-10", seq: 3),
            item("a", .sessionStop, entity: "terminal_session-10", seq: 1),
            item("q", .sessionStop, entity: "terminal_session-10", seq: 4, delivery: .queued, reason: nil),
            item("b", .sessionStop, entity: "terminal_session-10", seq: 2)
        ])
        XCTAssertEqual(model.rows.map(\.id), ["a", "b", "c"])
    }

    func testTheSubLinePerReason() throws {
        let model = try model([
            item("old", .sessionStop, entity: "terminal_session-10", seq: 1, at: now.addingTimeInterval(-26 * 3_600), reason: .noAnswer),
            item("new", .sessionStop, entity: "terminal_session-10", seq: 2, at: now.addingTimeInterval(-2 * 3_600), reason: .refused)
        ])
        let withdrawn = try XCTUnwrap(model.rows.first)
        XCTAssertEqual(withdrawn.detail, "Yesterday 10:00 · No answer from Acme Mac for 24 hours")
        let refused = try XCTUnwrap(model.rows.last)
        XCTAssertEqual(refused.detail, "Today 10:00", "a refused row shows its time only")
    }

    /// R32 (relay client Phase 3, mockup 7.7): an action the hub's move to Relay left behind says only that, in the
    /// Mac's name; its Retry stays.
    func testHubOnRelaySubLine() throws {
        let model = try model([
            item("relay", .boardTargetStatus, entity: "workbench_target-415", seq: 1, reason: .hubOnRelay),
            item("refused", .sessionStop, entity: "terminal_session-10", seq: 2, at: now.addingTimeInterval(-2 * 3_600))
        ])
        XCTAssertEqual(model.rows.map(\.detail), ["Acme Mac runs over Relay now", "Today 10:00"])
        let nameless = NotDeliveredModel(
            items: [item("relay", .sessionStop, entity: nil, reason: .hubOnRelay)], snapshot: try demoSnapshot(now: now),
            macName: "", now: now, calendar: .current, retrying: [], errors: [:])
        XCTAssertEqual(nameless.rows.first?.detail, "Your tower runs over Relay now")
    }

    func testTheDismissAllConfirmationCountsTheActions() throws {
        let two = try model([
            item("a", .sessionStop, entity: "terminal_session-10", seq: 1),
            item("b", .sessionStop, entity: "terminal_session-10", seq: 2)
        ])
        XCTAssertEqual(NotDeliveredModel.dismissAllTitle, "Dismiss All")
        XCTAssertEqual(two.confirmTitle, "Dismiss 2 actions? They won't be sent.")
        let one = try model([item("a", .sessionStop, entity: "terminal_session-10")])
        XCTAssertEqual(one.confirmTitle, "Dismiss 1 action? It won't be sent.")
    }

    func testRetryIsDisabledAndItsErrorShownOnItsOwnRowOnly() throws {
        let model = try model(
            [
                item("a", .sessionStop, entity: "terminal_session-10", seq: 1),
                item("b", .sessionStop, entity: "terminal_session-10", seq: 2)
            ],
            retrying: ["a"], errors: ["a": NotDeliveredModel.lockedRetryError])
        XCTAssertEqual(model.rows.map(\.isRetrying), [true, false])
        XCTAssertEqual(model.rows.map(\.error), [NotDeliveredModel.lockedRetryError, nil])
        XCTAssertEqual(NotDeliveredModel.retryTitle, "Retry")
    }

    /// The Watchman chat retired with #3058: its queued message or tap reads generic and is dismiss-only — Retry would
    /// send an older tower an action the owner cannot tell apart. A merge tap and a settings save keep Retry.
    func testRetiredConsoleRowsHaveNoRetry() throws {
        let model = try model([
            item("turn", .tuneTurn, entity: nil, params: ["context_type": .string("orchestrator"), "context_id": .string("7")], seq: 1),
            item("undo", .watchmanAct, entity: nil, params: ["command": .string("orchestrator.undo")], seq: 2),
            item("refresh", .watchmanAct, entity: nil, params: ["command": .string("orchestrator.now_refresh")], seq: 3),
            item("merged", .watchmanAct, entity: nil, params: ["command": .string("watchman.merged")], seq: 4),
            item("save", .watchmanAct, entity: nil, params: ["command": .string("watchman.settings_set")], seq: 5),
            item("tune", .tuneTurn, entity: nil, params: ["context_type": .string("session")], seq: 6)
        ])
        XCTAssertEqual(model.rows.map(\.canRetry), [false, false, false, true, true, true])
        XCTAssertEqual(model.rows.first?.detail, "Today 12:00 · The Watchman chat is gone — dismiss it")
        XCTAssertEqual(model.rows[3].detail, "Today 12:00", "a merge tap keeps the plain line")
    }

    func testTheRetryErrors() {
        XCTAssertEqual(NotDeliveredModel.retryErrorText(KeyStoreError.locked), "Unlock your iPhone to retry.")
        XCTAssertEqual(NotDeliveredModel.retryErrorText(ActionOutboxError.notRetryable), "Couldn't retry. Try again.")
        XCTAssertEqual(NotDeliveredModel.dismissErrorText, "Couldn't dismiss. Try again.")
    }

    func testTheListIsNeverOrange() throws {
        let model = try model([item("a", .sessionStop, entity: "terminal_session-10")], errors: ["a": "x"])
        XCTAssertFalse(model.toneUses.isEmpty)
        XCTAssertTrue(model.toneUses.allSatisfy { $0.tone != .orange })
        XCTAssertTrue(model.toneUses.contains { $0.element == "dismiss all" && $0.tone == .red && $0.role == .status })
    }
}

/// Dismiss on one Not delivered row without Retry (#3058): it removes that row from the replica through the session,
/// leaves the others, is a no-op on a row gone already, and on a failed write keeps the row with `dismissErrorText`.
/// Writers of the row: this Dismiss, Dismiss All and a Retry (it deletes the old row) on this phone — whichever runs
/// first removes it and the later ones find nothing; the hub never writes the phone's overlay.
@MainActor
final class NotDeliveredDismissTests: XCTestCase {
    /// A console message, a console tap and a merge tap, listed under Not delivered on an ordered session.
    private func listed(_ bed: Bed) async throws -> (session: HubSession, ids: [String]) {
        let session = try await bed.orderedSession()
        var ids: [String] = []
        for (kind, params) in [
            (ActionKind.tuneTurn, ["context_type": JSONValue.string("orchestrator"), "context_id": .string("7")]),
            (.watchmanAct, ["command": .string("orchestrator.undo")]),
            (.watchmanAct, ["command": .string("watchman.merged")])
        ] {
            ids.append(try await session.outbox.enqueue(kind: kind, entityRecordName: nil, params: params))
        }
        _ = try? await session.outbox.flush()
        try session.store.markUndelivered(actionIDs: ids, reason: .noAnswer, message: "No answer")
        XCTAssertEqual(try undelivered(session).map(\.id), ids)
        return (session, ids)
    }

    private func undelivered(_ session: HubSession) throws -> [OutboxItem] {
        OutboxItem.rows(try session.store.pendingActions(), .undelivered)
    }

    func testDismissingARetiredRowLeavesTheOthersAcrossARelaunch() async throws {
        let bed = try await Bed.make(self, on: .cloudKit)
        let (session, ids) = try await listed(bed)
        XCTAssertEqual(try undelivered(session).map(NotDeliveredModel.retries), [false, false, true])

        XCTAssertNil(NotDeliveredModel.dismissError(ids[0]) { try session.dismissUndelivered(actionID: $0) })
        XCTAssertEqual(try undelivered(session).map(\.id), [ids[1], ids[2]], "only the dismissed row went")

        try await bed.relaunch(self)
        let reopened = try bed.session()
        await reopened.waitForBoot()
        XCTAssertEqual(try undelivered(reopened).map(\.id), [ids[1], ids[2]], "the dismiss outlives a relaunch")
        XCTAssertEqual(try undelivered(reopened).map(NotDeliveredModel.retries), [false, true], "the merge keeps Retry")
    }

    func testDismissingARowGoneAlreadyIsANoOp() async throws {
        let bed = try await Bed.make(self, on: .cloudKit)
        let (session, ids) = try await listed(bed)
        XCTAssertTrue(try session.dismissUndelivered(actionID: ids[1]))
        XCTAssertFalse(try session.dismissUndelivered(actionID: ids[1]), "the second dismiss finds nothing")
        XCTAssertNil(NotDeliveredModel.dismissError(ids[1]) { try session.dismissUndelivered(actionID: $0) },
                     "no error shown for a row gone already")
        try session.dismissAllUndelivered()
        XCTAssertNil(NotDeliveredModel.dismissError(ids[0]) { try session.dismissUndelivered(actionID: $0) },
                     "nor after Dismiss All took it")
        XCTAssertTrue(try undelivered(session).isEmpty)
    }

    func testADismissAfterTheHubSettledTheRowKeepsItsAnswer() async throws {
        let bed = try await Bed.make(self, on: .cloudKit)
        let (session, ids) = try await listed(bed)
        // The hub's late refusal settles the row between the list's render and the tap.
        try session.store.settleFailedAction(id: ids[0], errorMessage: "refused", reason: .conflict, result: nil)
        XCTAssertFalse(try session.dismissUndelivered(actionID: ids[0]))
        XCTAssertNil(NotDeliveredModel.dismissError(ids[0]) { try session.dismissUndelivered(actionID: $0) }, "no error")
        let row = try XCTUnwrap(try session.store.pendingActions().first { $0.id == ids[0] }, "the answer stays")
        XCTAssertEqual(row.delivery, .settled)
        XCTAssertEqual(row.errorMessage, "refused")
    }

    /// The list's Retry and Dismiss on a start of a session reach the starter: never a second start, and an open start
    /// sheet follows (#3675).
    func testAStartsRetryAndDismissReachTheStarter() async throws {
        let bed = try await Bed.make(self, on: .cloudKit)
        let session = try await bed.orderedSession()
        let starter = session.sessionStarts
        let subject = StartSubject.untargeted(workbenchID: DemoSeed.acmeID)
        func undeliveredStart() async throws -> String {
            await starter.startWatchman(subject, params: WatchmanStartHub.params)
            let id = try XCTUnwrap(starter.watchmanAttempts[subject]?.actionID)
            _ = try? await session.outbox.flush()
            try session.store.markUndelivered(actionIDs: [id], reason: .noAnswer, message: "No answer")
            return id
        }
        let first = try await undeliveredStart()
        try await session.retry(actionID: first)
        let second = try XCTUnwrap(starter.watchmanAttempts[subject]?.actionID)
        XCTAssertNotEqual(second, first, "the sheet follows the new action")
        _ = try? await session.outbox.flush()
        try session.store.markUndelivered(actionIDs: [second], reason: .noAnswer, message: "No answer")

        let ordinary = SessionStartParams(
            workbenchID: DemoSeed.acmeID, mode: .new, planFirst: false, bringForward: false, brief: "Fix the header")
        let other = try await session.outbox.enqueue(
            kind: .sessionStart, entityRecordName: nil, params: try ordinary.wireParams())
        do {
            try await session.retry(actionID: second)
            XCTFail("a second start was sent")
        } catch {
            XCTAssertEqual(NotDeliveredModel.retryErrorText(error), "A start is already on its way.")
        }
        XCTAssertEqual(Set(try session.store.pendingActions().map(\.id)), [second, other])

        XCTAssertTrue(try session.dismissUndelivered(actionID: second))
        XCTAssertNil(starter.watchmanAttempts[subject], "the form is back")
        try session.store.settleFailedAction(id: other, errorMessage: "refused", reason: .conflict, result: nil)
        XCTAssertTrue(try session.store.dismissAction(id: other), "nothing is on its way")
        _ = try await undeliveredStart()
        try session.dismissAllUndelivered()
        XCTAssertNil(starter.watchmanAttempts[subject])
    }

    func testAFailedDismissKeepsTheRowWithTheError() async throws {
        let bed = try await Bed.make(self, on: .cloudKit)
        let (session, ids) = try await listed(bed)
        // The replica closed under the write: the delete never runs.
        session.closeDatabases()
        let error = NotDeliveredModel.dismissError(ids[0]) { try session.dismissUndelivered(actionID: $0) }
        XCTAssertEqual(error, NotDeliveredModel.dismissErrorText)

        try await bed.relaunch(self)
        let reopened = try bed.session()
        await reopened.waitForBoot()
        let items = try undelivered(reopened)
        XCTAssertEqual(items.map(\.id), ids, "the row stays")
        let model = NotDeliveredModel(
            items: items, snapshot: reopened.workbenchReplica.snapshot, macName: "", now: Date(), calendar: .current,
            retrying: [], errors: [ids[0]: try XCTUnwrap(error)])
        XCTAssertEqual(model.rows.first?.error, "Couldn't dismiss. Try again.", "the message under that row")
        XCTAssertEqual(model.rows.map(\.canRetry), [false, false, true])
    }
}
