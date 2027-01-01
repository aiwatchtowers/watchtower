import WatchtowerKit
import XCTest
@testable import WatchtowerMobile
@testable import WatchtowerSync

/// One start per subject, whatever sends it (#3675): the Start buttons, Try again, or Retry in Not delivered; and which
/// hand-over settles a start the tower never named.
@MainActor
final class WatchmanStartRetryTests: XCTestCase {
    private typealias Hub = WatchmanStartHub
    private let session = WatchmanStartHub.sessionID
    private let subjects = [WatchmanStartHub.target, WatchmanStartHub.untargeted]

    private func ordinaryParams(_ workbench: Int64 = DemoSeed.acmeID) -> SessionStartParams {
        SessionStartParams(workbenchID: workbench, mode: .new, planFirst: false, bringForward: false, brief: "Fix the header")
    }

    @discardableResult
    private func ordinary(_ hub: Hub, _ subject: StartSubject) async throws -> Bool {
        let sent = switch subject {
        case let .target(id): try await hub.starter.start(targetID: id, params: ordinaryParams())
        case .untargeted: try await hub.starter.startUntargeted(params: ordinaryParams())
        }
        try hub.refresh()
        return sent
    }

    /// A start of `kind` the tower never answered for a day.
    private func undelivered(_ hub: Hub, _ kind: ActionKind, _ subject: StartSubject) async throws -> PendingAction {
        if kind == .watchmanStart {
            try await hub.start(subject)
        } else {
            let sent = try await ordinary(hub, subject)
            XCTAssertTrue(sent)
        }
        let row = try hub.row(kind)
        try await hub.giveUp(row, after: .pending)
        let left = try XCTUnwrap(try hub.rows(kind).first { $0.id == row.id })
        XCTAssertEqual(left.state, .failed)
        XCTAssertFalse(left.hubAnswered)
        return left
    }

    private func starts(_ hub: Hub) throws -> [PendingAction] {
        try hub.pending().filter { [.sessionStart, .watchmanStart].contains($0.action.kind) }
    }

    // MARK: - One start

    func testANewStartRemovesTheOtherKindsUndeliveredOne() async throws {
        for subject in subjects {
            let watchman = try await Hub()
            _ = try await undelivered(watchman, .watchmanStart, subject)
            try await ordinary(watchman, subject)
            XCTAssertEqual(try starts(watchman).map(\.action.kind), [.sessionStart], "its Retry would start a second session")
            XCTAssertNil(watchman.starter.watchmanAttempts[subject], "the sheet does not wait for the row that went")

            let plain = try await Hub()
            _ = try await undelivered(plain, .sessionStart, subject)
            try await plain.start(subject)
            XCTAssertEqual(try starts(plain).map(\.action.kind), [.watchmanStart])
            XCTAssertNil(plain.starter.attempt(subject))
        }
        // Another subject's stays.
        let hub = try await Hub()
        let other = try await undelivered(hub, .watchmanStart, .target(433))
        try await ordinary(hub, Hub.target)
        XCTAssertTrue(try starts(hub).contains { $0.id == other.id })
    }

    /// Both kinds are in Not delivered, or one is there and the other was sent since.
    func testRetryBesideAStartOnItsWaySendsNothing() async throws {
        for subject in subjects {
            for kind in [ActionKind.watchmanStart, .sessionStart] {
                let hub = try await Hub()
                let old = try await undelivered(hub, kind, subject)
                // Sent behind the starter's back, as from an app killed before it removed the old row.
                if kind == .watchmanStart {
                    _ = try await hub.outbox.enqueue(
                        kind: .sessionStart, entityRecordName: subject.entityRecordName, params: try ordinaryParams().wireParams())
                } else {
                    _ = try await hub.outbox.enqueue(
                        kind: .watchmanStart, entityRecordName: subject.entityRecordName, params: try Hub.params.wireParams())
                }
                let before = try starts(hub).map(\.id)
                do {
                    try await hub.retry(old)
                    XCTFail("a second start was sent")
                } catch {
                    XCTAssertEqual(error as? StartRetryError, .onItsWay)
                    XCTAssertEqual(NotDeliveredModel.retryErrorText(error), "A start is already on its way.")
                }
                XCTAssertEqual(try starts(hub).map(\.id), before)
            }
        }
    }

    /// Two undelivered starts of one task, both tapped at once: one goes.
    func testTwoQuickRetriesSendOne() async throws {
        for subject in subjects {
            let hub = try await Hub()
            let plain = try await undelivered(hub, .sessionStart, subject)
            let id = try await hub.outbox.enqueue(
                kind: .watchmanStart, entityRecordName: subject.entityRecordName, params: try Hub.params.wireParams())
            try hub.store.markUndelivered(actionIDs: [id], reason: .noAnswer, message: "No answer")
            let other = try XCTUnwrap(try hub.rows().first { $0.id == id })
            XCTAssertEqual(try starts(hub).filter { $0.state == .failed }.count, 2)

            async let first: Void = hub.retry(plain)
            async let second: Void = hub.retry(other)
            var refused = 0
            do { try await first } catch StartRetryError.onItsWay { refused += 1 }
            do { try await second } catch StartRetryError.onItsWay { refused += 1 }
            XCTAssertEqual(refused, 1)
            XCTAssertEqual(try starts(hub).count, 1, "one start, and no other row to retry")
            XCTAssertEqual(try starts(hub).first?.state, .pending)
        }
    }

    /// The Start button while a Retry is being queued, and once it is.
    func testStartBesideARetrySendsOne() async throws {
        for subject in subjects {
            let hub = try await Hub()
            let old = try await undelivered(hub, .watchmanStart, subject)
            async let retried: Void = hub.retry(old)
            async let started = ordinary(hub, subject)
            var sent = (try? await retried) == nil ? 0 : 1
            if try await started { sent += 1 }
            XCTAssertEqual(sent, 1)
            XCTAssertEqual(try starts(hub).filter { $0.state == .pending }.count, 1)
            let again = try await ordinary(hub, subject)
            XCTAssertFalse(again)
        }
    }

    /// The app was killed after the new start was queued and before the old row went: the tower's answer removes it.
    func testAnAppliedStartRemovesAnOlderUndeliveredOne() async throws {
        let hub = try await Hub()
        let old = try await undelivered(hub, .watchmanStart, Hub.target)
        hub.clock.advance(5)
        let id = try await hub.outbox.enqueue(
            kind: .sessionStart, entityRecordName: Hub.target.entityRecordName, params: try ordinaryParams().wireParams())
        try await hub.relaunch()
        XCTAssertTrue(try starts(hub).contains { $0.id == old.id })
        try await hub.answer(try XCTUnwrap(try hub.rows(.sessionStart).first { $0.id == id }), .applied, session: session)
        try await poll({ (try? self.starts(hub).isEmpty) == true }, "the old row removed")
    }

    /// The new start is on its way: an old row that did not go is not "Couldn't send".
    func testAFailedRemovalIsNotAFailedStart() async throws {
        let hub = try await Hub()
        let old = try await undelivered(hub, .watchmanStart, Hub.target)
        struct Locked: Error {}
        let starter = SessionStarter(
            enqueue: { kind, entity, params in
                try await hub.outbox.enqueue(kind: kind, entityRecordName: entity, params: params)
            },
            remove: { _ in throw Locked() },
            allRows: { try hub.store.pendingActions() }, recordConfirm: { _, _ in })
        await starter.startWatchman(Hub.target, params: Hub.params)
        XCTAssertNil(starter.watchmanSendError)
        XCTAssertNotEqual(starter.watchmanAttempts[Hub.target]?.actionID, old.id)
        XCTAssertEqual(try hub.rows().filter { $0.state == .pending }.count, 1)
    }

    private enum NewStart: CaseIterable { case ordinary, retry, watchman }

    /// The tower's late answer to an old start lands while the new one is being queued: that row is kept now (R), so it
    /// stays, with its goal and its sheet. An old start nobody answered goes all the same, and so does the one Start
    /// with Watchman replaces: it was kept when the owner tapped.
    func testAStartKeptWhileTheNewOneIsQueuedStays() async throws {
        for subject in subjects {
            for new in NewStart.allCases {
                let hub = try await Hub()
                var late: PendingAction?
                let answerLate = { @MainActor in
                    guard let row = late else { return }
                    late = nil
                    try await hub.answer(row, .failed, reason: .outcomeUnknown, message: "The tower restarted")
                }
                let starter = SessionStarter(
                    enqueue: { kind, entity, params in
                        try await answerLate()
                        return try await hub.outbox.enqueue(kind: kind, entityRecordName: entity, params: params)
                    },
                    remove: { try hub.store.dismissAction(id: $0) },
                    allRows: { try hub.store.pendingActions() }, recordConfirm: { _, _ in })
                await starter.startWatchman(subject, params: Hub.params)
                let row = try hub.row()
                let plain = try await silent(hub, .sessionStart, subject)
                let untouched = try await silent(hub, .sessionStart, subject)
                let shown = try await silent(hub, .watchmanStart, subject)
                try await hub.answer(shown, .failed, reason: .outcomeUnknown, message: "The tower restarted")
                try hub.store.markUndelivered(actionIDs: [row.id], reason: .noAnswer, message: "No answer")
                late = try XCTUnwrap(try hub.rows().first { $0.id == row.id })

                switch (new, subject) {
                case let (.ordinary, .target(id)): _ = try await starter.start(targetID: id, params: ordinaryParams())
                case (.ordinary, .untargeted): _ = try await starter.startUntargeted(params: ordinaryParams())
                case (.retry, _):
                    try await starter.retryUndelivered(plain.id) {
                        try await answerLate()
                        return try await hub.outbox.retry(id: plain.id)
                    }
                case (.watchman, _): await starter.startWatchman(subject, params: Hub.params)
                }
                let left = try starts(hub)
                let kept = try XCTUnwrap(left.first { $0.id == row.id }, "\(new) on \(subject): the kept start went")
                XCTAssertTrue(WatchmanKept.isKept(kept))
                XCTAssertEqual(try WatchmanStartParams(wireParams: kept.action.params).goal, Hub.params.goal)
                XCTAssertFalse(left.contains { [plain.id, untouched.id].contains($0.id) }, "\(new): never answered")
                XCTAssertEqual(left.contains { $0.id == shown.id }, new != .watchman, "\(new): kept when the owner tapped")
                XCTAssertEqual(left.filter { $0.state == .pending }.count, 1)
                if new != .watchman {
                    XCTAssertEqual(starter.watchmanAttempts[subject]?.actionID, row.id, "its sheet still shows it")
                }
            }
        }
    }

    /// The tower's late refusal of an old ordinary start lands while the new one is being queued: it ran nothing, so it
    /// goes. Left there, its Retry could run a second session.
    func testAnOrdinaryStartRefusedWhileTheNewOneIsQueuedGoes() async throws {
        for subject in subjects {
            for new in NewStart.allCases {
                let hub = try await Hub()
                var late: PendingAction?
                var refusedNow = false
                let answerLate = { @MainActor in
                    guard let row = late else { return }
                    late = nil
                    try await hub.answer(row, .received)
                    try await hub.answer(row, .failed, reason: .conflict, message: "No")
                    refusedNow = try hub.rows(.sessionStart).contains { $0.id == row.id && $0.state == .failed && $0.hubAnswered }
                }
                let starter = SessionStarter(
                    enqueue: { kind, entity, params in
                        try await answerLate()
                        return try await hub.outbox.enqueue(kind: kind, entityRecordName: entity, params: params)
                    },
                    remove: { try hub.store.dismissAction(id: $0) },
                    allRows: { try hub.store.pendingActions() }, recordConfirm: { _, _ in })
                try await start(starter, .ordinary, subject)
                let old = try hub.row(.sessionStart)
                let undelivered = try await silent(hub, .watchmanStart, subject)
                try hub.store.markUndelivered(actionIDs: [old.id], reason: .noAnswer, message: "No answer")
                late = try XCTUnwrap(try hub.rows(.sessionStart).first { $0.id == old.id })

                if new == .retry {
                    try await starter.retryUndelivered(undelivered.id) {
                        try await answerLate()
                        return try await hub.outbox.retry(id: undelivered.id)
                    }
                } else {
                    try await start(starter, new, subject)
                }
                XCTAssertTrue(refusedNow, "\(new) on \(subject): the refusal landed")
                XCTAssertFalse(try starts(hub).contains { $0.id == old.id }, "\(new) on \(subject): the refused start stayed")
                XCTAssertNotEqual(starter.attempt(subject)?.actionID, old.id, "no sheet follows it")
                XCTAssertEqual(try starts(hub).map(\.state), [.pending])
            }
        }
    }

    /// The rows cannot be read once the new start is queued: what the tower had answered before goes all the same, and
    /// only the start it never answered waits, as it may be kept by now.
    func testWithoutASecondReadOnlyTheUnansweredStartWaits() async throws {
        struct Locked: Error {}
        for subject in subjects {
            // A Watchman start the tower refused before it ran anything is not kept, and goes too.
            let answers = [(NewStart.ordinary, ActionReason.conflict), (.watchman, .outcomeUnknown), (.watchman, .deviceNotAllowed)]
            for (new, reason) in answers {
                let hub = try await Hub()
                var isLocked = false
                let starter = SessionStarter(
                    enqueue: { kind, entity, params in
                        isLocked = true
                        return try await hub.outbox.enqueue(kind: kind, entityRecordName: entity, params: params)
                    },
                    remove: { try hub.store.dismissAction(id: $0) },
                    failedRows: { kind, _ in try hub.rows(kind).filter { $0.state == .failed }.map(\.id) },
                    failedUntargeted: { _ in try hub.rows(.sessionStart).filter { $0.state == .failed }.map(\.id) },
                    allRows: {
                        if isLocked { throw Locked() }
                        return try hub.store.pendingActions()
                    }, recordConfirm: { _, _ in })
                let answered = try await silent(hub, new == .watchman ? .watchmanStart : .sessionStart, subject)
                try await hub.answer(answered, .received)
                try await hub.answer(answered, .failed, reason: reason, message: "No")
                let unanswered = try await silent(hub, .watchmanStart, subject)
                try await start(starter, new, subject)
                XCTAssertTrue(isLocked)
                let left = try starts(hub)
                XCTAssertFalse(left.contains { $0.id == answered.id }, "\(new) on \(subject): \(reason)")
                XCTAssertTrue(left.contains { $0.id == unanswered.id }, "\(new) on \(subject)")
                XCTAssertEqual(left.filter { $0.state == .pending }.count, 1)
            }
        }
    }

    /// The Start button of `new`'s kind.
    private func start(_ starter: SessionStarter, _ new: NewStart, _ subject: StartSubject) async throws {
        switch (new, subject) {
        case (.watchman, _): await starter.startWatchman(subject, params: Hub.params)
        case let (_, .target(id)): _ = try await starter.start(targetID: id, params: ordinaryParams())
        case (_, .untargeted): _ = try await starter.startUntargeted(params: ordinaryParams())
        }
    }

    /// A start sent behind the starter's back that nobody answered.
    private func silent(_ hub: Hub, _ kind: ActionKind, _ subject: StartSubject) async throws -> PendingAction {
        let params = kind == .watchmanStart ? try Hub.params.wireParams() : try ordinaryParams().wireParams()
        let id = try await hub.outbox.enqueue(kind: kind, entityRecordName: subject.entityRecordName, params: params)
        try hub.store.markUndelivered(actionIDs: [id], reason: .noAnswer, message: "No answer")
        return try XCTUnwrap(try hub.rows(kind).first { $0.id == id })
    }

    // MARK: - The sheet after Not delivered

    func testDismissInNotDeliveredBringsTheFormBack() async throws {
        for subject in subjects {
            let watchman = try await Hub()
            let row = try await undelivered(watchman, .watchmanStart, subject)
            XCTAssertNotNil(watchman.starter.watchmanAttempts[subject])
            try watchman.dismiss(row)
            XCTAssertNil(try watchman.progress(subject), "nothing is on its way")

            let plain = try await Hub()
            try plain.dismiss(try await undelivered(plain, .sessionStart, subject))
            XCTAssertNil(plain.starter.attempt(subject))
        }
        // A row the replica read has not caught up with is still "Sent".
        let hub = try await Hub()
        let sent = try await hub.start()
        try hub.store.dismissAction(id: sent.id)
        XCTAssertEqual(try hub.progress()?.phase, .sent)
    }

    func testRetryInNotDeliveredIsFollowed() async throws {
        for subject in subjects {
            let hub = try await Hub()
            let row = try await undelivered(hub, .watchmanStart, subject)
            try await hub.retry(row)
            let next = try hub.row()
            XCTAssertNotEqual(next.id, row.id)
            XCTAssertEqual(hub.starter.watchmanAttempts[subject]?.actionID, next.id)
            XCTAssertEqual(hub.starter.watchmanAttempts[subject]?.params, Hub.params)
            try await hub.answer(next, .held, session: session)
            XCTAssertEqual(try hub.progress(subject)?.phase, .handing(session: session))

            let plain = try await Hub()
            try await plain.retry(try await undelivered(plain, .sessionStart, subject))
            XCTAssertEqual(plain.starter.attempt(subject)?.actionID, try plain.row(.sessionStart).id)
        }
    }

    // MARK: - What settles a start nobody named (R)

    private func unnamed(_ hub: Hub, _ subject: StartSubject) async throws -> PendingAction {
        let row = try await hub.start(subject)
        try await hub.answer(row, .failed, reason: .outcomeUnknown, message: "The tower restarted")
        return try XCTUnwrap(try hub.rows().first { $0.id == row.id })
    }

    func testTheSameGoalInAnotherWorkbenchKeepsTheStart() async throws {
        for subject in subjects {
            let target: Int64 = subject == Hub.target ? Hub.targetID : 0
            let hub = try await Hub()
            try await hub.hydrateBoard(sessions: [.init(target: target, workbench: 2), .init(id: 501, target: target)])
            let kept = try await unnamed(hub, subject)
            try hub.publish(target: target, armed: true)
            XCTAssertEqual(try hub.rows().map(\.id), [kept.id], "another workbench's session")
            try hub.publish(session: 501, target: target, armed: true)
            XCTAssertEqual(try hub.rows(), [])
        }
    }

    /// The owner edits the goal in the sheet the kept start filled: that hand-over settles it all the same.
    func testAnEditedGoalSettlesTheStartThatFilledTheSheet() async throws {
        for subject in subjects {
            let target: Int64 = subject == Hub.target ? Hub.targetID : 0
            let hub = try await Hub()
            let kept = try await unnamed(hub, subject)
            try hub.publish(target: target, armed: false, goal: nil)
            try hub.publish(session: 501, target: target, armed: false, goal: nil)
            try await handOver(hub, target: target, session: 501, goal: "Something else")
            XCTAssertEqual(try hub.rows().map(\.id), [kept.id], "no sheet was filled for that session")

            let model = hub.center.model(sessionID: session)
            hub.starter.openHandOver(model, filledFrom: kept, targetText: "")
            XCTAssertEqual(model.form?.goal, Hub.params.goal)
            try await send(hub, from: model, goal: "The board exports as TSV")
            try await poll({ (try? hub.rows().isEmpty) == true }, "the kept start settled")
        }
    }

    /// The sheet the kept start filled, closed and opened again with the edited text: its hand-over settles that start.
    /// Closing settles nothing.
    func testASheetOpenedAgainStillSettlesTheStartThatFilledIt() async throws {
        for wasRefused in [false, true] {
            let hub = try await Hub()
            let kept = try await unnamed(hub, Hub.target)
            try hub.publish(armed: false, goal: nil)
            let model = hub.center.model(sessionID: session)
            hub.starter.openHandOver(model, filledFrom: kept, targetText: "")
            model.form?.goal = "The board exports as TSV"
            if wasRefused {
                model.submit()
                try await poll({ (try? hub.rows(.watchmanHandOver).count) == 1 }, "the hand-over sent")
                try await hub.answer(try hub.row(.watchmanHandOver), .failed, reason: .conflict, message: "No")
                try await poll({ model.form?.problem != nil }, "the refusal in the sheet")
            }
            model.closeForm()
            XCTAssertEqual(try hub.rows().map(\.id), [kept.id], "closed, refused: \(wasRefused)")

            hub.starter.openHandOver(model, filledFrom: kept, targetText: "")
            XCTAssertEqual(model.form?.goal, "The board exports as TSV")
            try await send(hub, from: model, goal: "The board exports as XLSX")
            try await poll({ model.form == nil }, "the hand-over applied")
            XCTAssertEqual(try hub.rows().map(\.id), [], "refused: \(wasRefused)")
        }
    }

    /// The sheet opened with what the owner typed in it before, not with the kept start: its hand-over is not that one's.
    func testASheetWithItsOwnTextDoesNotSettleTheStart() async throws {
        let hub = try await Hub()
        let kept = try await unnamed(hub, Hub.target)
        try hub.publish(armed: false, goal: nil)
        let model = hub.center.model(sessionID: session)
        hub.starter.openHandOver(model, filledFrom: nil, targetText: "")
        model.form?.goal = "Typed before"
        model.closeForm()
        hub.starter.openHandOver(model, filledFrom: kept, targetText: "")
        XCTAssertEqual(model.form?.goal, "Typed before")
        model.form?.criteria = [.init(text: "Tests pass")]
        try await send(hub, from: model, goal: "Typed before")
        try await poll({ model.form == nil }, "the hand-over applied")
        XCTAssertEqual(try hub.rows().map(\.id), [kept.id], "another goal's hand-over")
    }

    /// The sheet the kept start filled was cancelled: a hand-over of that session from before it, sent again from Not
    /// delivered, is not the sheet's.
    func testACancelledSheetLeavesNoLinkToTheStart() async throws {
        let hub = try await Hub()
        let kept = try await unnamed(hub, Hub.target)
        try hub.publish(armed: false, goal: nil)
        let model = hub.center.model(sessionID: session)
        hub.starter.openHandOver(model, filledFrom: kept, targetText: "")
        XCTAssertEqual(model.form?.goal, Hub.params.goal)
        model.closeForm()
        try await handOver(hub, target: Hub.targetID, session: session, goal: "An older goal")
        XCTAssertEqual(try hub.rows().map(\.id), [kept.id])
        await hub.starter.dismissWatchmanStart(actionID: kept.id)
        XCTAssertEqual(try hub.rows(), [])
    }

    /// The owner sends `model`'s sheet with `goal`, and the tower applies it.
    private func send(_ hub: Hub, from model: WatchmanSessionViewModel, goal: String) async throws {
        let form = try XCTUnwrap(model.form)
        form.goal = goal
        XCTAssertTrue(form.canSubmit)
        model.submit()
        let sent = { try? hub.rows(.watchmanHandOver).last { $0.action.params["goal"] == .string(goal) } }
        try await poll({ sent() != nil }, "the hand-over sent")
        try await hub.answer(try XCTUnwrap(sent()), .applied)
    }

    /// A hand-over of `session` the tower applied.
    private func handOver(_ hub: Hub, target: Int64, session: Int64, goal: String) async throws {
        let sent = WatchmanStartParams(
            workbenchID: DemoSeed.acmeID, brief: nil, goal: goal, criteria: ["Tests pass"], revision: 0, autoMerge: nil, reviews: nil)
        let id = try await hub.outbox.enqueue(
            kind: .watchmanHandOver, entityRecordName: SessionStarter.sessionRecordName(session),
            params: try WatchmanHandOverParams(kept: sent, targetID: target).wireParams())
        let row = try XCTUnwrap(try hub.rows(.watchmanHandOver).first { $0.id == id })
        var echo = row.action
        echo.status = .applied
        try hub.store.dismissAction(id: id)
        hub.starter.receiveApplied(echo)
    }

    // MARK: - What Try again does (§7)

    private func refused(_ hub: Hub, code: String?, reason: ActionReason) async throws -> PendingAction {
        let row = try await hub.start()
        try await hub.answer(row, .held, session: session)
        try await hub.answer(row, .failed, session: session, code: code, reason: reason, message: "No")
        return try XCTUnwrap(try hub.rows().first { $0.id == row.id })
    }

    func testTryAgainPerRefusal() async throws {
        let sheet = ["stale", "merge_unset", "reviews_unset", "reviews_changed"]
        let over = ["finished", "not_found"]
        let same = ["taken_back", "not_permitted", "write_failed"]
        for code in sheet + over + same {
            let hub = try await Hub()
            let row = try await refused(hub, code: code, reason: .conflict)
            let expected: WatchmanStartProgress.Retry = sheet.contains(code) ? .filledSheet(session: session)
                : over.contains(code) ? .newStart : .handOver(row)
            XCTAssertEqual(try hub.progress()?.retry, expected, code)
        }
        for (reason, isOver) in [(ActionReason.notFound, true), (.deviceNotAllowed, false)] {
            let hub = try await Hub()
            let row = try await refused(hub, code: nil, reason: reason)
            XCTAssertEqual(try hub.progress()?.retry, isOver ? .newStart : .handOver(row))
        }
        let restarted = try await Hub()
        let row = try await restarted.start()
        try await restarted.answer(row, .failed, session: session, reason: .outcomeUnknown, message: "The tower restarted")
        XCTAssertEqual(try restarted.progress()?.retry, .filledSheet(session: session))
        let unknown = try await Hub()
        _ = try await unnamed(unknown, Hub.target)
        let progress = try XCTUnwrap(try unknown.progress())
        XCTAssertNil(progress.retry, "a second start may run a second session")
    }

    /// The shield of the session's screen, for each start that is kept.
    func testTheShieldOpensFilledFromEveryKeptStart() async throws {
        for screen in ["L", "Q", "R"] {
            let hub = try await Hub()
            switch screen {
            case "L": _ = try await refused(hub, code: "taken_back", reason: .conflict)
            case "Q":
                try await hub.answer(try await hub.start(), .failed, session: session, reason: .outcomeUnknown, message: "Restarted")
            default: _ = try await unnamed(hub, Hub.target)
            }
            try hub.publish(armed: false, goal: nil)
            let model = hub.center.model(sessionID: session)
            let kept = hub.starter.keptWatchmanStart(forSession: session, target: Hub.targetID, workbench: DemoSeed.acmeID)
            hub.starter.openHandOver(model, filledFrom: kept, targetText: "Another text")
            XCTAssertEqual(model.form?.goal, Hub.params.goal, screen)
            XCTAssertEqual(model.form?.criteria.map(\.text), Hub.params.criteria, screen)
        }
    }

    /// Final review F2: Try again on a start whose answer reopens the filled hand-over records it under the start
    /// sheet's host tab before the form opens, and the sheet's close takes the record with it; another tab's stays.
    func testTryAgainOnAFilledSheetRecordsTheHandOverUnderItsTab() async throws {
        let hub = try await Hub()
        _ = try await refused(hub, code: "stale", reason: .conflict)
        try hub.publish(armed: false, goal: nil)
        let progress = try XCTUnwrap(try hub.progress())
        XCTAssertEqual(progress.retry, .filledSheet(session: session))
        hub.starter.startSheetHandOvers[.inbox] = 501
        let model = hub.center.model(sessionID: session)

        XCTAssertTrue(hub.starter.retryKept(progress, sessions: hub.center, on: .workbench))
        XCTAssertEqual(hub.starter.startSheetHandOvers[.workbench], session)
        XCTAssertEqual(model.form?.goal, Hub.params.goal, "the hand-over opens filled from the kept start")

        hub.closeSheet(on: .workbench)
        XCTAssertNil(hub.starter.startSheetHandOvers[.workbench], "the start sheet's close takes its hand-over")
        XCTAssertEqual(hub.starter.startSheetHandOvers[.inbox], 501, "another host's stays")
    }

    // MARK: - Steps and places

    func testTheSameGoalUnarmedIsNotWorking() async throws {
        let hub = try await Hub()
        try await hub.answer(try await hub.start(), .applied, session: session)
        try await poll({ hub.starter.watchmanAttempts[Hub.target]?.outcome != nil }, "the answer")
        try hub.publish(armed: false)
        XCTAssertEqual(try hub.progress()?.phase, .handedOver(session: session))
        try hub.publish(armed: false, reachedAt: hub.clock.now)
        XCTAssertEqual(try hub.progress()?.phase, .working(session: session), "handed over, and done already")
    }

    /// The board lists no archived target, so its start is dismissed from New session.
    func testAKeptStartOfAnArchivedTargetIsInNewSession() async throws {
        let hub = try await Hub()
        let kept = try await refused(hub, code: "taken_back", reason: .conflict)
        try await hub.hydrateBoard(archived: [Hub.targetID])
        XCTAssertEqual(hub.starter.keptWatchmanStart(for: Hub.untargeted)?.id, kept.id)
        XCTAssertEqual(try hub.progress(Hub.untargeted)?.actionID, kept.id)
        await hub.starter.dismissWatchmanStart(actionID: kept.id)
        XCTAssertNil(try hub.progress(Hub.untargeted))
    }
}
