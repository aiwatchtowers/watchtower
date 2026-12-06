import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// Optimistic overlays (live link R5): a board write or an ask answer shows its expected effect at tap time, marked
/// pending, until the replica shows it; the echo alone never clears one. One test per failure-table row R5 owns.
@MainActor
final class PendingOverlayTests: XCTestCase {
    private let t0 = Date(timeIntervalSince1970: 1_800_000_000)

    // MARK: - Fixtures

    private func book(_ hubID: String = "hub-a", confirm: @escaping (ActionKind, Int, Date) -> Void = { _, _, _ in }) -> OverlayBook {
        OverlayBook(hubID: hubID, recordConfirm: confirm)
    }

    /// The demo board with a fresh heartbeat (or one `heartbeatAge` old) and `pending` as the outbox overlay.
    private func replica(
        targets change: (inout [WorkbenchTarget]) throws -> Void = { _ in },
        comments: [WorkbenchComment] = [],
        pending: [PendingAction] = [],
        heartbeatAge: TimeInterval = 10,
        at now: Date? = nil
    ) throws -> WorkbenchReplicaSnapshot {
        var snapshot = try demoSnapshot(now: t0)
        try change(&snapshot.targets)
        snapshot.comments += comments
        snapshot.pending = pending
        let at = (now ?? t0).addingTimeInterval(-heartbeatAge)
        snapshot.heartbeat = HeartbeatPayload(
            updatedAt: at, appVersion: "1.0", hubID: "hub", macName: "Acme Mac", flavor: .default,
            lastPublishAt: at, lastRelayAt: at, relayBacklog: 0, accounts: [],
            enabledAt: at, ownerUser: "_user", sharing: .none
        )
        return snapshot
    }

    private func set(_ id: Int64, status: WorkbenchTargetStatus) -> (inout [WorkbenchTarget]) -> Void {
        { targets in
            targets = targets.map { $0.id == id ? $0.overlaid(status: status) : $0 }
        }
    }

    private func newTarget(_ id: Int64, title: String, parent: Int64? = nil) throws -> WorkbenchTarget {
        var overrides: [String: Any] = ["text": title]
        if let parent { overrides["parent_id"] = parent }
        return try mirror(WorkbenchTarget.self, DemoSeed.JSON.target(id, workbench: DemoSeed.acmeID, overrides))
    }

    private func echo(
        _ id: String, _ kind: ActionKind, entity: Int64?, _ status: ActionStatus = .applied, result: [String: JSONValue]? = nil
    ) -> ActionRequestPayload {
        var echo = ActionRequestPayload(
            id: id, kind: kind, entityID: entity.map(String.init), createdAt: t0, deviceID: DemoSeed.device.deviceID)
        echo.status = status
        echo.result = result
        return echo
    }

    private func status(_ book: OverlayBook, _ id: String = "a1", on target: Int64 = 415, _ value: WorkbenchTargetStatus = .inReview) {
        book.add(book.overlay(actionID: id, entityID: target, expected: .status(value), createdAt: t0))
    }

    private func create(_ book: OverlayBook, _ id: String = "c1", title: String = "Fix login timeout") {
        book.add(book.overlay(
            actionID: id, entityID: nil,
            expected: .create(workbenchID: DemoSeed.acmeID, parentID: nil, title: title, priority: .medium), createdAt: t0))
    }

    /// The replica as the model publishes it: the book's live overlays and its matched-but-unconfirmed writes.
    private func shown(_ snapshot: WorkbenchReplicaSnapshot, _ book: OverlayBook, at now: Date) -> WorkbenchReplicaSnapshot {
        snapshot.applying(book.reconcile(with: snapshot, now: now), matched: book.matched)
    }

    private func writer(_ book: OverlayBook) throws -> (BoardWriter, ReplicaStore) {
        let store = try TestPhone.replica()
        let outbox = ActionOutbox(transport: try TestPhone.transport(), store: store, deviceID: DemoSeed.device.deviceID)
        return (BoardWriter.sending(through: outbox, store: store, overlays: book) { self.t0 }, store)
    }

    private func lane(of title: String, in board: BoardModel) -> BoardLane? {
        board.lanes.first { $0.nodes.contains { $0.card.title == title } }
    }

    /// The node anywhere in the board's trees.
    private func node(_ id: Int64, in board: BoardModel) -> BoardNode? {
        func all(_ nodes: [BoardNode]) -> [BoardNode] { nodes.flatMap { [$0] + all($0.children) } }
        return all(board.lanes.flatMap(\.nodes)).first { $0.id == id }
    }

    // MARK: - Change of an existing entity

    func testStatusOverlayClearsWhenReplicaShowsIt_sliceBeforeEcho() throws {
        var confirms: [Int] = []
        let book = book { _, ms, _ in confirms.append(ms) }
        status(book)
        let before = try replica()
        XCTAssertEqual(book.reconcile(with: before, now: t0).map(\.actionID), ["a1"])

        // The applied snapshot moves the card at tap time.
        let shown = before.applying(book.reconcile(with: before, now: t0))
        let board = BoardModel(workbenchID: DemoSeed.acmeID, snapshot: shown, filter: .all, now: t0)
        XCTAssertEqual(node(415, in: board)?.status, .inReview)
        XCTAssertEqual(node(415, in: board)?.caption?.state, .sending(BoardWriteText.sending))

        // The slice comes first: dropped at once, no 30 s wait.
        let slice = try replica(targets: set(415, status: .inReview))
        XCTAssertTrue(book.reconcile(with: slice, now: t0.addingTimeInterval(0.4)).isEmpty)
        XCTAssertTrue(book.overlays.isEmpty)

        // The late echo still times the tap.
        book.receiveEcho(echo("a1", .boardTargetStatus, entity: 415), now: t0.addingTimeInterval(0.6))
        XCTAssertEqual(confirms, [600])
    }

    func testStatusOverlayClearsWhenReplicaShowsIt_echoBeforeSlice() throws {
        let book = book()
        status(book)
        let before = try replica()
        _ = book.reconcile(with: before, now: t0)
        book.receiveEcho(echo("a1", .boardTargetStatus, entity: 415), now: t0.addingTimeInterval(0.2))

        // The echo alone never clears it: no flicker back.
        let live = book.reconcile(with: before, now: t0.addingTimeInterval(0.3))
        XCTAssertEqual(live.map(\.actionID), ["a1"])
        XCTAssertEqual(live.first?.caption(macOnline: true), .sending(BoardWriteText.sending))
        let board = BoardModel(workbenchID: DemoSeed.acmeID, snapshot: before.applying(live), filter: .all, now: t0)
        XCTAssertEqual(node(415, in: board)?.status, .inReview)

        XCTAssertTrue(book.reconcile(with: try replica(targets: set(415, status: .inReview)), now: t0.addingTimeInterval(0.9)).isEmpty)
    }

    /// #2576: the tower applied the change, so the card keeps it while the slice is late (a phone that went offline
    /// right after the echo); only `appliedWait` after the echo with no record at all does it go.
    func testAppliedWithoutVisibleEffectWaitsForTheSlice() throws {
        let book = book()
        status(book)
        let before = try replica()
        _ = book.reconcile(with: before, now: t0)
        book.receiveEcho(echo("a1", .boardTargetStatus, entity: 415), now: t0.addingTimeInterval(1))
        XCTAssertEqual(book.reconcile(with: before, now: t0.addingTimeInterval(31)).count, 1, "a late slice keeps the change")
        XCTAssertEqual(book.nextDeadline, t0.addingTimeInterval(1 + PendingOverlay.appliedWait))
        XCTAssertEqual(book.reconcile(with: before, now: t0.addingTimeInterval(0.9 + PendingOverlay.appliedWait)).count, 1)
        XCTAssertTrue(book.reconcile(with: before, now: t0.addingTimeInterval(1 + PendingOverlay.appliedWait)).isEmpty)
    }

    func testOvertakenEffectDropsAtNextRecord() throws {
        let book = book()
        status(book)
        _ = book.reconcile(with: try replica(), now: t0)
        book.receiveEcho(echo("a1", .boardTargetStatus, entity: 415), now: t0.addingTimeInterval(1))
        // Someone moved it again right after: the next record of that entity wins, not the 30 s wait.
        let overtaken = try replica(targets: set(415, status: .blocked))
        XCTAssertTrue(book.reconcile(with: overtaken, now: t0.addingTimeInterval(2)).isEmpty)
    }

    /// Review #2576: the overtaking record arrives before the echo (the hub publishes the slice first). It is not
    /// the echo's baseline: the record the write was first judged against is, so the echo clears the overlay.
    func testOvertakenBeforeTheEchoDropsAtTheEcho() throws {
        let book = book()
        status(book)
        _ = book.reconcile(with: try replica(), now: t0)
        let overtaken = try replica(targets: set(415, status: .blocked))
        XCTAssertEqual(book.reconcile(with: overtaken, now: t0.addingTimeInterval(1)).count, 1, "not applied yet: still ours")
        book.receiveEcho(echo("a1", .boardTargetStatus, entity: 415), now: t0.addingTimeInterval(2))
        XCTAssertTrue(book.reconcile(with: overtaken, now: t0.addingTimeInterval(2)).isEmpty)
    }

    /// Verify round 2 (#2576): only the written field counts. A comment-count change of the card before the echo
    /// is not an overtake: the overlay stays through the echo until the slice shows the status.
    func testAnUnrelatedChangeBeforeTheEchoKeepsTheOverlay() throws {
        let book = book()
        status(book)
        _ = book.reconcile(with: try replica(), now: t0)
        let commented = try replica { targets in
            let json = DemoSeed.JSON.target(415, workbench: DemoSeed.acmeID, [
                "parent_id": 400, "text": "Archive Closed Targets Now", "status": "in_progress", "priority": "high",
                "open_comments": 7
            ])
            let changed = try mirror(WorkbenchTarget.self, json)
            targets = targets.map { $0.id == 415 ? changed : $0 }
        }
        XCTAssertEqual(book.reconcile(with: commented, now: t0.addingTimeInterval(1)).count, 1)
        book.receiveEcho(echo("a1", .boardTargetStatus, entity: 415), now: t0.addingTimeInterval(2))
        XCTAssertEqual(book.reconcile(with: commented, now: t0.addingTimeInterval(3)).count, 1, "not overtaken: same status")
        XCTAssertTrue(book.reconcile(with: try replica(targets: set(415, status: .inReview)), now: t0.addingTimeInterval(4)).isEmpty)
    }

    /// A tower-side move away and back (A→B→A) after the phone's write: the status is the one at the tap, but its
    /// newer `last_status_at` reads as overtaken at the echo.
    func testAStatusMovedAwayAndBackIsOvertaken() throws {
        let book = book()
        status(book)
        _ = book.reconcile(with: try replica(), now: t0)
        let movedBack = try replica { targets in
            let json = DemoSeed.JSON.target(415, workbench: DemoSeed.acmeID, [
                "parent_id": 400, "text": "Archive Closed Targets Now", "status": "in_progress", "priority": "high",
                "last_status_at": DemoSeed.JSON.stamp(self.t0.addingTimeInterval(1)), "last_status_actor": "agent"
            ])
            let changed = try mirror(WorkbenchTarget.self, json)
            targets = targets.map { $0.id == 415 ? changed : $0 }
        }
        XCTAssertEqual(book.reconcile(with: movedBack, now: t0.addingTimeInterval(1)).count, 1, "not applied yet")
        book.receiveEcho(echo("a1", .boardTargetStatus, entity: 415), now: t0.addingTimeInterval(2))
        XCTAssertTrue(book.reconcile(with: movedBack, now: t0.addingTimeInterval(3)).isEmpty)
    }

    /// Status, then priority on one card: the status record is not an overtake of the priority write.
    func testAPriorityWriteSurvivesTheStatusRecordBeforeItsEcho() throws {
        let book = book()
        status(book)
        book.add(book.overlay(actionID: "p1", entityID: 415, expected: .priority(.low), createdAt: t0))
        _ = book.reconcile(with: try replica(), now: t0)
        let statusShown = try replica(targets: set(415, status: .inReview))
        XCTAssertEqual(book.reconcile(with: statusShown, now: t0.addingTimeInterval(1)).map(\.actionID), ["p1"])
        book.receiveEcho(echo("p1", .boardTargetPriority, entity: 415), now: t0.addingTimeInterval(2))
        XCTAssertEqual(book.reconcile(with: statusShown, now: t0.addingTimeInterval(3)).map(\.actionID), ["p1"])
        let both = try replica { targets in
            targets = targets.map { $0.id == 415 ? $0.overlaid(status: .inReview, priority: .low) : $0 }
        }
        XCTAssertTrue(book.reconcile(with: both, now: t0.addingTimeInterval(4)).isEmpty)
    }

    // MARK: - Create and comment

    func testCreateMatchedByEchoTargetID() throws {
        let book = book()
        create(book)
        let before = try replica()
        XCTAssertEqual(book.reconcile(with: before, now: t0).count, 1)

        // The new card is in To Do at tap time.
        let board = BoardModel(workbenchID: DemoSeed.acmeID, snapshot: before.applying(book.reconcile(with: before, now: t0)), filter: .all, now: t0)
        let card = try XCTUnwrap(board.lanes.flatMap(\.nodes).first { $0.card.title == "Fix login timeout" })
        XCTAssertEqual(lane(of: "Fix login timeout", in: board)?.title, "Todo")
        XCTAssertFalse(card.opensDetail, "an overlay has no target to open")
        XCTAssertEqual(card.caption?.state, .sending(BoardWriteText.sending))

        book.receiveEcho(echo("c1", .boardTargetCreate, entity: nil, result: ["target_id": .integer(900)]), now: t0.addingTimeInterval(0.2))
        XCTAssertEqual(book.reconcile(with: before, now: t0.addingTimeInterval(0.3)).count, 1, "kept until the record arrives")
        let arrived = try replica { $0.append(try self.newTarget(900, title: "Fix login timeout")) }
        XCTAssertTrue(book.reconcile(with: arrived, now: t0.addingTimeInterval(0.9)).isEmpty)
        XCTAssertTrue(book.overlays.isEmpty)
    }

    func testCreateMatchedByTitleAndParentBeforeEcho_noDuplicate() throws {
        let book = book()
        create(book)
        // A target with the same title that predates the tap hides nothing.
        let before = try replica { $0.append(try self.newTarget(899, title: "Fix login timeout")) }
        XCTAssertEqual(book.reconcile(with: before, now: t0).count, 1)

        // The slice comes first: the new card replaces the overlay.
        let arrived = try replica {
            $0.append(try self.newTarget(899, title: "Fix login timeout"))
            $0.append(try self.newTarget(900, title: "Fix login timeout"))
        }
        let live = book.reconcile(with: arrived, now: t0.addingTimeInterval(0.4))
        XCTAssertTrue(live.isEmpty)
        let board = BoardModel(workbenchID: DemoSeed.acmeID, snapshot: arrived.applying(live), filter: .all, now: t0)
        XCTAssertEqual(board.lanes.flatMap(\.nodes).filter { $0.card.title == "Fix login timeout" }.map(\.id), [899, 900])
        XCTAssertEqual(book.overlays.count, 1, "hidden until the echo confirms the match")

        book.receiveEcho(echo("c1", .boardTargetCreate, entity: nil, result: ["target_id": .integer(900)]), now: t0.addingTimeInterval(0.6))
        XCTAssertTrue(book.reconcile(with: arrived, now: t0.addingTimeInterval(0.7)).isEmpty)
        XCTAssertTrue(book.overlays.isEmpty)
    }

    func testCommentMatchedByEchoCommentID() throws {
        let book = book()
        book.add(book.overlay(actionID: "m1", entityID: 415, expected: .comment(body: "Looks good", isReply: false), createdAt: t0))
        let before = try replica()
        XCTAssertEqual(book.reconcile(with: before, now: t0).count, 1)
        book.receiveEcho(echo("m1", .boardCommentAdd, entity: 415, result: ["comment_id": .integer(77)]), now: t0.addingTimeInterval(0.2))
        XCTAssertEqual(book.reconcile(with: before, now: t0.addingTimeInterval(0.3)).count, 1)

        let comment = try mirror(WorkbenchComment.self, DemoSeed.JSON.comment(
            77, workbench: DemoSeed.acmeID, target: 415, ["author": "owner", "body": "Looks good"]))
        XCTAssertTrue(book.reconcile(with: try replica(comments: [comment]), now: t0.addingTimeInterval(0.9)).isEmpty)
        XCTAssertEqual(PendingOverlay.Kind.comment, book.overlay(
            actionID: "x", entityID: 1, expected: .comment(body: "b", isReply: true), createdAt: t0).kind)
    }

    /// Review fix 1: the replica's record beats the echo; the create's pending row goes with the overlay, so the
    /// new target shows once.
    func testCreateMatchedBeforeEchoHidesItsPendingRowToo() async throws {
        let book = book()
        let (writer, store) = try writer(book)
        var draft = NewBoardTargetDraft(workbenchID: DemoSeed.acmeID)
        draft.title = "Fix login timeout"
        try await writer.create(draft)
        let pending = try store.pendingActions()
        _ = book.reconcile(with: try replica(pending: pending), now: t0)

        let arrived = try replica(targets: { $0.append(try self.newTarget(900, title: "Fix login timeout")) }, pending: pending)
        let board = BoardModel(workbenchID: DemoSeed.acmeID, snapshot: shown(arrived, book, at: t0.addingTimeInterval(0.4)), filter: .all, now: t0)
        XCTAssertTrue(board.pendingCreates.isEmpty, "no second row under New targets")
        XCTAssertEqual(board.lanes.flatMap(\.nodes).filter { $0.card.title == "Fix login timeout" }.map(\.id), [900])
    }

    /// Review fix 4: the newest write to a field wins. In Progress was applied (its slice not in yet), then Todo
    /// again: the board shows Todo, not the older overlay's In Progress.
    func testTheNewestWriteToAFieldWins() async throws {
        let book = book()
        let (writer, store) = try writer(book)
        let todo = try XCTUnwrap(try replica().targets.first { $0.id == 416 })
        XCTAssertEqual(todo.status, .todo)
        try await writer.setStatus(.inProgress, on: todo)
        let first = try XCTUnwrap(book.overlays.first).actionID
        book.receiveEcho(echo(first, .boardTargetStatus, entity: 416), now: t0.addingTimeInterval(0.2))
        try store.dismissAction(id: first)
        let moved = shown(try replica(pending: try store.pendingActions()), book, at: t0.addingTimeInterval(0.3))
        try await writer.setStatus(.todo, on: try XCTUnwrap(moved.targets.first { $0.id == 416 }))

        XCTAssertEqual(book.overlays.last?.expected, .status(.todo), "the newest write is the one shown")
        let back = shown(try replica(pending: try store.pendingActions()), book, at: t0.addingTimeInterval(0.5))
        XCTAssertEqual(back.targets.first { $0.id == 416 }?.status, .todo)
    }

    /// CI fix, round 5: the demo targets' dates follow `now`, not the real clock. A record that differs between
    /// two reads of the same replica reads as "overtaken" and drops an echoed overlay.
    func testTheDemoTargetsFollowTheGivenClock() throws {
        let targets = try demoSnapshot(now: t0).targets
        XCTAssertFalse(targets.isEmpty)
        XCTAssertEqual(Set(targets.map(\.createdAt)), [t0.addingTimeInterval(-172_800)])
        XCTAssertEqual(Set(targets.map(\.updatedAt)), [t0.addingTimeInterval(-3_600)])
    }

    /// Fix round 2, 1: a newer write whose save throws leaves the older, acked write showing.
    func testAFailedNewerSaveLeavesTheOlderWriteShowing() async throws {
        let book = book()
        let (writer, store) = try writer(book)
        let todo = try XCTUnwrap(try replica().targets.first { $0.id == 416 })
        try await writer.setStatus(.inProgress, on: todo)
        let first = try XCTUnwrap(book.overlays.first).actionID
        book.receiveEcho(echo(first, .boardTargetStatus, entity: 416), now: t0.addingTimeInterval(0.2))
        try store.dismissAction(id: first)
        let moved = shown(try replica(), book, at: t0.addingTimeInterval(0.3))

        struct SaveFailed: Error {}
        let clock = { self.t0 }
        let failing = BoardWriter(enqueue: { _, _, _, _ in throw SaveFailed() }, remove: { _ in }, overlays: book, now: clock)
        do {
            try await failing.setStatus(.blocked, on: try XCTUnwrap(moved.targets.first { $0.id == 416 }))
            XCTFail("the save threw")
        } catch is SaveFailed {}
        XCTAssertEqual(book.overlays.map(\.actionID), [first])
        XCTAssertEqual(shown(try replica(), book, at: t0.addingTimeInterval(0.4)).targets.first { $0.id == 416 }?.status, .inProgress)
    }

    /// Fix round 3: a reversal tap (In progress acked, back to Todo, which the replica still shows) shows Todo at
    /// the tap and while the save runs; a save that throws brings In progress back; a queued one deletes it.
    func testAReversalShowsAtTheTapAndRollsBack() async throws {
        let book = book()
        let (writer, store) = try writer(book)
        let todo = try XCTUnwrap(try replica().targets.first { $0.id == 416 })
        try await writer.setStatus(.inProgress, on: todo)
        let first = try XCTUnwrap(book.overlays.first).actionID
        book.receiveEcho(echo(first, .boardTargetStatus, entity: 416), now: t0.addingTimeInterval(0.2))
        try store.dismissAction(id: first)
        func status() throws -> WorkbenchTargetStatus? {
            shown(try replica(), book, at: t0.addingTimeInterval(0.3)).targets.first { $0.id == 416 }?.status
        }
        let moved = try XCTUnwrap(shown(try replica(), book, at: t0.addingTimeInterval(0.3)).targets.first { $0.id == 416 })
        XCTAssertEqual(moved.status, .inProgress)

        // The save is suspended: Todo shows at once.
        let gate = OverlayGate()
        let clock = { self.t0 }
        let held = BoardWriter(enqueue: { _, _, _, id in await gate.wait(); return id }, remove: { _ in }, overlays: book, now: clock)
        let saving = Task { try await held.setStatus(.todo, on: moved) }
        try await poll { book.overlays.count == 2 }
        XCTAssertEqual(try status(), .todo, "at the tap")
        XCTAssertEqual(try status(), .todo, "and on the next pass, while the save runs")
        await gate.release()
        try await saving.value
        XCTAssertEqual(try status(), .todo, "queued: still Todo, the older write waits unseen for its slice")

        // Again, with a save that throws: In progress comes back.
        try await writer.setStatus(.inProgress, on: try XCTUnwrap(try replica().targets.first { $0.id == 416 }))
        let second = try XCTUnwrap(book.overlays.last).actionID
        book.receiveEcho(echo(second, .boardTargetStatus, entity: 416), now: t0.addingTimeInterval(0.4))
        struct SaveFailed: Error {}
        let failing = BoardWriter(enqueue: { _, _, _, _ in throw SaveFailed() }, remove: { _ in }, overlays: book, now: clock)
        do {
            let shownNow = shown(try replica(), book, at: t0.addingTimeInterval(0.5))
            try await failing.setStatus(.todo, on: try XCTUnwrap(shownNow.targets.first { $0.id == 416 }))
            XCTFail("the save threw")
        } catch is SaveFailed {}
        XCTAssertEqual(try status(), .inProgress)
    }

    // MARK: - Several writes to one field (fix round 4)

    /// Target 416 (Todo in the replica) as the board shows it.
    private func shownStatus(_ book: OverlayBook, _ snapshot: WorkbenchReplicaSnapshot, after seconds: TimeInterval) -> WorkbenchTargetStatus? {
        shown(snapshot, book, at: t0.addingTimeInterval(seconds)).targets.first { $0.id == 416 }?.status
    }

    /// In progress (a), then back to Todo (b), both queued.
    private func reversal() -> OverlayBook {
        let book = book()
        status(book, "a", on: 416, .inProgress)
        status(book, "b", on: 416, .todo)
        return book
    }

    /// The replica still shows Todo, the reversal's own value: that never clears it while In progress is on its
    /// way, so the card does not flicker when that slice comes.
    func testAReversalHoldsUntilTheOlderWriteIsSettled_sliceFirst() throws {
        let book = reversal()
        XCTAssertEqual(shownStatus(book, try replica(), after: 0.1), .todo)
        XCTAssertEqual(book.reconcile(with: try replica(), now: t0.addingTimeInterval(0.1)).map(\.actionID), ["b"], "only the newest shows")

        // The older write's slice: the reversal still covers it.
        let first = try replica(targets: set(416, status: .inProgress))
        XCTAssertEqual(shownStatus(book, first, after: 0.4), .todo)
        XCTAssertEqual(book.overlays.map(\.actionID), ["b"])
        XCTAssertEqual(shownStatus(book, first, after: 0.5), .todo)

        // Its own slice: done.
        XCTAssertEqual(shownStatus(book, try replica(), after: 0.9), .todo)
        XCTAssertTrue(book.overlays.isEmpty)
    }

    /// The same when the older write's echo comes after the reversal is queued, before or after its slice, and
    /// when both echoes beat both slices.
    func testAReversalHoldsUntilTheOlderWriteIsSettled_echoes() throws {
        let inProgress = try replica(targets: set(416, status: .inProgress))

        let echoFirst = reversal()
        XCTAssertEqual(shownStatus(echoFirst, try replica(), after: 0.1), .todo)
        echoFirst.receiveEcho(echo("a", .boardTargetStatus, entity: 416), now: t0.addingTimeInterval(0.2))
        XCTAssertEqual(shownStatus(echoFirst, try replica(), after: 0.3), .todo)
        XCTAssertEqual(echoFirst.overlays.map(\.actionID), ["a", "b"], "the echo alone settles nothing")
        XCTAssertEqual(shownStatus(echoFirst, inProgress, after: 0.4), .todo)
        XCTAssertEqual(shownStatus(echoFirst, try replica(), after: 0.9), .todo)
        XCTAssertTrue(echoFirst.overlays.isEmpty)

        let sliceFirst = reversal()
        XCTAssertEqual(shownStatus(sliceFirst, inProgress, after: 0.2), .todo)
        sliceFirst.receiveEcho(echo("a", .boardTargetStatus, entity: 416), now: t0.addingTimeInterval(0.3))
        XCTAssertEqual(shownStatus(sliceFirst, inProgress, after: 0.4), .todo)
        XCTAssertEqual(shownStatus(sliceFirst, try replica(), after: 0.9), .todo)
        XCTAssertTrue(sliceFirst.overlays.isEmpty)

        let bothEchoes = reversal()
        XCTAssertEqual(shownStatus(bothEchoes, try replica(), after: 0.1), .todo)
        bothEchoes.receiveEcho(echo("a", .boardTargetStatus, entity: 416), now: t0.addingTimeInterval(0.2))
        bothEchoes.receiveEcho(echo("b", .boardTargetStatus, entity: 416), now: t0.addingTimeInterval(0.3))
        XCTAssertEqual(shownStatus(bothEchoes, try replica(), after: 0.35), .todo)
        XCTAssertEqual(bothEchoes.overlays.map(\.actionID), ["a", "b"])
        XCTAssertEqual(shownStatus(bothEchoes, inProgress, after: 0.4), .todo)
        XCTAssertEqual(shownStatus(bothEchoes, try replica(), after: 0.9), .todo)
        XCTAssertTrue(bothEchoes.overlays.isEmpty)
    }

    /// The newer save throws while the older write is on its way: In progress shows again. Another writer then
    /// moves the card to Done; once In progress is applied, that Done record (not the one In progress was judged
    /// against, review #2576) overtakes it, and nothing of it is left over the replica.
    func testARolledBackReversalNeverLeavesAStaleValue() throws {
        let book = reversal()
        XCTAssertEqual(shownStatus(book, try replica(), after: 0.1), .todo)
        book.remove(actionID: "b")
        XCTAssertEqual(shownStatus(book, try replica(), after: 0.2), .inProgress)

        let done = try replica(targets: set(416, status: .done))
        XCTAssertEqual(shownStatus(book, done, after: 0.3), .inProgress, "not applied yet: still on its way")
        book.receiveEcho(echo("a", .boardTargetStatus, entity: 416), now: t0.addingTimeInterval(0.4))
        XCTAssertEqual(shownStatus(book, done, after: 0.5), .done)
        XCTAssertTrue(book.overlays.isEmpty)
    }

    /// The older write is settled while a newer one covers it (its slice came during the newer save): a rollback
    /// brings nothing back over what the replica shows by then.
    func testAWriteSettledWhileCoveredIsNotRestoredByARollback() throws {
        let book = reversal()
        XCTAssertEqual(shownStatus(book, try replica(targets: set(416, status: .inProgress)), after: 0.2), .todo)
        let done = try replica(targets: set(416, status: .done))
        XCTAssertEqual(shownStatus(book, done, after: 0.3), .todo)
        book.remove(actionID: "b")
        XCTAssertEqual(shownStatus(book, done, after: 0.4), .done)
        XCTAssertTrue(book.overlays.isEmpty)
    }

    /// The newest write is refused while an older one is on its way: the older one shows again.
    func testARefusedNewestWriteShowsTheOlderOne() throws {
        let book = reversal()
        XCTAssertEqual(shownStatus(book, try replica(), after: 0.1), .todo)
        book.receiveEcho(echo("b", .boardTargetStatus, entity: 416, .failed), now: t0.addingTimeInterval(0.2))
        XCTAssertEqual(shownStatus(book, try replica(), after: 0.3), .inProgress)
        XCTAssertEqual(book.overlays.map(\.actionID), ["a"])
        XCTAssertEqual(shownStatus(book, try replica(targets: set(416, status: .inProgress)), after: 0.5), .inProgress)
        XCTAssertTrue(book.overlays.isEmpty)
    }

    /// Three taps; the middle save throws, then the last: each time the newest write left shows.
    func testOfThreeWritesTheNewestLeftShows() throws {
        let book = reversal()
        status(book, "c", on: 416, .done)
        XCTAssertEqual(shownStatus(book, try replica(), after: 0.1), .done)
        book.remove(actionID: "b")
        XCTAssertEqual(shownStatus(book, try replica(), after: 0.2), .done)
        book.remove(actionID: "c")
        XCTAssertEqual(shownStatus(book, try replica(), after: 0.3), .inProgress)
    }

    /// The tower applies a field's writes in order: the newer write's `applied` echo covers an older write whose
    /// own echo never came, so when the newer one runs out of time the older one is not shown in its place.
    func testAnAppliedNewerWriteTakesTheOlderOnesWithIt() throws {
        let book = reversal()
        status(book, "c", on: 416, .done)
        book.receiveEcho(echo("c", .boardTargetStatus, entity: 416), now: t0.addingTimeInterval(0.2))
        XCTAssertEqual(shownStatus(book, try replica(), after: PendingOverlay.appliedWait - 1), .done)
        XCTAssertEqual(shownStatus(book, try replica(), after: PendingOverlay.appliedWait + 1), .todo)
        XCTAssertTrue(book.overlays.isEmpty)
    }

    /// Fix round 2, 2: the first of two identical comments is confirmed and done; its record stays its own, so the
    /// second still waits.
    func testAConfirmedRecordIsNeverTakenByItsTwin() async throws {
        let book = book()
        let (writer, store) = try writer(book)
        let target = try XCTUnwrap(try replica().targets.first { $0.id == 415 })
        _ = try await writer.addComment("Looks good.", on: target)
        _ = try await writer.addComment("Looks good.", on: target)
        let pending = try store.pendingActions()
        _ = book.reconcile(with: try replica(pending: pending), now: t0)
        book.receiveEcho(echo(pending[0].id, .boardCommentAdd, entity: 415, result: ["comment_id": .integer(900)]), now: t0.addingTimeInterval(0.2))
        try store.dismissAction(id: pending[0].id)

        let record = try mirror(WorkbenchComment.self, DemoSeed.JSON.comment(
            900, workbench: DemoSeed.acmeID, target: 415, ["author": "owner", "body": "Looks good."]))
        let rows = try store.pendingActions()
        _ = book.reconcile(with: try replica(comments: [record], pending: rows), now: t0.addingTimeInterval(0.4))
        let again = shown(try replica(comments: [record], pending: rows), book, at: t0.addingTimeInterval(0.5))
        XCTAssertEqual(book.overlays.map(\.actionID), [pending[1].id])
        XCTAssertTrue(book.matched.isEmpty, "900 is the first comment's, not its twin's")
        let thread = try XCTUnwrap(BoardTargetDetailModel(targetID: 415, snapshot: again, now: t0)).thread
        XCTAssertEqual(thread.filter { $0.id.hasPrefix("action-") }.map(\.id), ["action-\(pending[1].id)"])
    }

    /// Fix round 2, 3: a create whose record beat its echo but which the filter hides keeps its pending row.
    func testAMatchedCreateHiddenByTheFilterKeepsItsPendingRow() async throws {
        let book = book()
        let (writer, store) = try writer(book)
        var draft = NewBoardTargetDraft(workbenchID: DemoSeed.acmeID)
        draft.title = "Fix login timeout"
        try await writer.create(draft)
        let pending = try store.pendingActions()
        _ = book.reconcile(with: try replica(pending: pending), now: t0)
        let arrived = shown(
            try replica(targets: { $0.append(try self.newTarget(900, title: "Fix login timeout")) }, pending: pending),
            book, at: t0.addingTimeInterval(0.4))
        XCTAssertEqual(BoardModel(workbenchID: DemoSeed.acmeID, snapshot: arrived, filter: .high, now: t0).pendingCreates.count, 1)
        XCTAssertTrue(BoardModel(workbenchID: DemoSeed.acmeID, snapshot: arrived, filter: .all, now: t0).pendingCreates.isEmpty)
    }

    /// Fix round 2, 4: a resend after a refused answer shows the new answer at the tap, not the old refusal.
    func testANewerAnswerBeatsTheOldRefusal() async throws {
        let book = book()
        let store = try TestPhone.replica()
        let outbox = ActionOutbox(transport: try TestPhone.transport(), store: store, deviceID: DemoSeed.device.deviceID)
        _ = try await outbox.enqueue(kind: .askAnswer, entityRecordName: AskAnswerer.recordName(110), id: "old")
        try await outbox.applyEcho(echo("old", .askAnswer, entity: 110, .failed))
        let refusedAt = try XCTUnwrap(store.pendingActions().first).action.createdAt
        let tap = refusedAt.addingTimeInterval(5)
        book.add(book.overlay(actionID: "new", entityID: 110, expected: .askAnswer(label: "Approved"), createdAt: tap))
        let snapshot = try replica(pending: try store.pendingActions(), at: tap)
        let shown = shown(snapshot, book, at: tap)
        let ask = try XCTUnwrap(snapshot.asks.first { $0.id == 110 })
        XCTAssertEqual(AskFormModel.status(ask, snapshot: shown, now: tap, applied: nil), .sending("Sending… · Approved"))
        XCTAssertEqual(NowModel(snapshot: shown, linked: true, now: tap).waitingForYou.first { $0.id == .ask(110) }?.answer,
                       .sending("Sending answer… · Approved"))
    }

    /// Review fix 5: a new card shows only under a filter that would show it; otherwise its pending row stays.
    func testANewCardFollowsTheBoardFilter() throws {
        let book = book()
        create(book)
        let snapshot = try replica()
        let shown = shown(snapshot, book, at: t0)
        let high = BoardModel(workbenchID: DemoSeed.acmeID, snapshot: shown, filter: .high, now: t0)
        XCTAssertNil(lane(of: "Fix login timeout", in: high), "a medium target is not High")
        let blocked = BoardModel(workbenchID: DemoSeed.acmeID, snapshot: shown, filter: .blocked, now: t0)
        XCTAssertNil(lane(of: "Fix login timeout", in: blocked))
        let all = BoardModel(workbenchID: DemoSeed.acmeID, snapshot: shown, filter: .all, now: t0)
        let card = try XCTUnwrap(all.lanes.flatMap(\.nodes).first { $0.card.title == "Fix login timeout" })
        // Review fix 7: the meta line names the workbench and the priority (mockup 1).
        XCTAssertEqual(card.card.numberText, "Acme · Medium")
    }

    /// Review fix 5, the other half: under a filter that hides the card, today's pending row shows instead.
    func testAFilteredOutNewCardKeepsItsPendingRow() async throws {
        let book = book()
        let (writer, store) = try writer(book)
        var draft = NewBoardTargetDraft(workbenchID: DemoSeed.acmeID)
        draft.title = "Fix login timeout"
        try await writer.create(draft)
        let shown = shown(try replica(pending: try store.pendingActions()), book, at: t0)
        XCTAssertEqual(BoardModel(workbenchID: DemoSeed.acmeID, snapshot: shown, filter: .high, now: t0).pendingCreates.count, 1)
        XCTAssertTrue(BoardModel(workbenchID: DemoSeed.acmeID, snapshot: shown, filter: .all, now: t0).pendingCreates.isEmpty)
    }

    /// Review fix 6: a comment's record that beats its echo replaces the phone's row in the thread; two comments
    /// with the same body are two, and one record claims only one of them.
    func testACommentRecordBeforeTheEchoShowsOnceAndTwinsStayTwo() async throws {
        let book = book()
        let (writer, store) = try writer(book)
        let target = try XCTUnwrap(try replica().targets.first { $0.id == 415 })
        _ = try await writer.addComment("Looks good.", on: target)
        _ = try await writer.addComment("Looks good.", on: target)
        let pending = try store.pendingActions()
        XCTAssertEqual(pending.count, 2)
        _ = book.reconcile(with: try replica(pending: pending), now: t0)

        let record = try mirror(WorkbenchComment.self, DemoSeed.JSON.comment(
            900, workbench: DemoSeed.acmeID, target: 415, ["author": "owner", "body": "Looks good."]))
        let arrived = shown(try replica(comments: [record], pending: pending), book, at: t0.addingTimeInterval(0.4))
        let thread = try XCTUnwrap(BoardTargetDetailModel(targetID: 415, snapshot: arrived, now: t0)).thread
        XCTAssertEqual(thread.filter { $0.id == "comment-900" }.count, 1)
        XCTAssertEqual(thread.filter { $0.id.hasPrefix("action-") }.map(\.id), ["action-\(pending[1].id)"],
                       "the first comment is the record; its twin still waits")
    }

    /// Review fix 3: the overlay shows at the tap, while the outbox is still saving; a save that throws takes it
    /// away again.
    func testTheOverlayShowsBeforeTheSaveAndGoesWhenItFails() async throws {
        let book = book()
        let gate = OverlayGate()
        let clock = { self.t0 }
        let writer = BoardWriter(
            enqueue: { _, _, _, id in
                await gate.wait()
                return id
            },
            remove: { _ in }, overlays: book, now: clock
        )
        let target = try XCTUnwrap(try replica().targets.first { $0.id == 415 })
        let saving = Task { try await writer.setStatus(.inReview, on: target) }
        try await poll { !book.overlays.isEmpty }
        XCTAssertEqual(book.overlays.map(\.kind), [.status], "shown while the save runs")
        await gate.release()
        try await saving.value
        XCTAssertEqual(book.overlays.count, 1)

        struct SaveFailed: Error {}
        let failing = BoardWriter(enqueue: { _, _, _, _ in throw SaveFailed() }, remove: { _ in }, overlays: book, now: clock)
        do {
            try await failing.setPriority(.low, on: target)
            XCTFail("the save threw")
        } catch is SaveFailed {}
        XCTAssertEqual(book.overlays.map(\.kind), [.status], "the failed write's overlay went")
    }

    /// Review fix 2: an answered ask shows the chosen answer after today's caption (mockup 6).
    func testAnAnsweredAskShowsItsAnswer() throws {
        let book = book()
        book.add(book.overlay(actionID: "q1", entityID: 110, expected: .askAnswer(label: "Approved"), createdAt: t0))
        let snapshot = try replica()
        let shown = shown(snapshot, book, at: t0)
        XCTAssertEqual(NowModel(snapshot: shown, linked: true, now: t0).waitingForYou.first { $0.id == .ask(110) }?.answer,
                       .sending("Sending answer… · Approved"))
        let ask = try XCTUnwrap(snapshot.asks.first { $0.id == 110 })
        XCTAssertEqual(AskFormModel.status(ask, snapshot: shown, now: t0, applied: nil), .sending("Sending… · Approved"))
        XCTAssertEqual(AskAnswerer.answerLabel(OwnerAskAnswer(verdict: .approved)), "Approved")
        XCTAssertEqual(AskAnswerer.answerLabel(OwnerAskAnswer(answers: [.init(id: "a", labels: ["Yes"]), .init(id: "b", other: "Later")])),
                       "Yes, Other: Later")
        XCTAssertNil(AskAnswerer.answerLabel(OwnerAskAnswer(note: "All good")))
    }

    // MARK: - Refusal, a slow tower, expiry

    func testRefusedEchoDropsOverlayAndShowsRefusal() async throws {
        var confirms: [Int] = []
        let book = book { _, ms, _ in confirms.append(ms) }
        let store = try TestPhone.replica()
        let outbox = ActionOutbox(transport: try TestPhone.transport(), store: store, deviceID: DemoSeed.device.deviceID)
        let writer = BoardWriter.sending(through: outbox, store: store, overlays: book) { self.t0 }
        let target = try XCTUnwrap(try replica().targets.first { $0.id == 415 })
        try await writer.setStatus(.done, on: target)
        XCTAssertEqual(book.overlays.map(\.kind), [.status])

        var refusal = try XCTUnwrap(store.pendingActions().first).action
        refusal.status = .failed
        refusal.errorMessage = "Target is archived"
        try await outbox.applyEcho(refusal)
        book.receiveEcho(refusal, now: t0.addingTimeInterval(0.2))

        let snapshot = try replica(pending: try store.pendingActions())
        let live = book.reconcile(with: snapshot, now: t0.addingTimeInterval(0.2))
        XCTAssertTrue(live.isEmpty)
        XCTAssertTrue(book.overlays.isEmpty)
        // The card is back in its lane with the refusal line and Dismiss.
        let board = BoardModel(workbenchID: DemoSeed.acmeID, snapshot: snapshot.applying(live), filter: .all, now: t0)
        let card = try XCTUnwrap(node(415, in: board))
        XCTAssertEqual(card.status, .inProgress)
        XCTAssertEqual(card.caption?.state, .failed("Target is archived"))
        XCTAssertNotNil(card.caption?.row, "Dismiss needs the row")
        XCTAssertTrue(confirms.isEmpty, "a refusal times nothing")
    }

    func testNoEchoStaleHeartbeatCaptionIsWaiting() throws {
        let book = book()
        status(book)
        let stale = try replica(heartbeatAge: 3_600)
        let live = book.reconcile(with: stale, now: t0)
        XCTAssertEqual(live.first?.caption(macOnline: false), .sending(BoardWriteText.waitingForMac))
        let board = BoardModel(workbenchID: DemoSeed.acmeID, snapshot: stale.applying(live), filter: .all, now: t0)
        XCTAssertEqual(node(415, in: board)?.caption?.state, .sending("Waiting for your tower"))

        // Once the tower answered, it is only the slice that is late.
        book.receiveEcho(echo("a1", .boardTargetStatus, entity: 415), now: t0.addingTimeInterval(1))
        XCTAssertEqual(book.reconcile(with: stale, now: t0.addingTimeInterval(1)).first?.caption(macOnline: false), .sending("Sending…"))
    }

    /// #2576: a write still queued in the outbox (the tower asleep) keeps its overlay past `expiry`: the card keeps
    /// the requested value and "Waiting for your tower", a new card stays in its lane, and no timer is due for them.
    func testAQueuedWriteKeepsItsOverlayPastExpiry() async throws {
        let book = book()
        let (writer, store) = try writer(book)
        var draft = NewBoardTargetDraft(workbenchID: DemoSeed.acmeID)
        draft.title = "Fix login timeout"
        try await writer.create(draft)
        try await writer.setStatus(.inReview, on: try XCTUnwrap(try replica().targets.first { $0.id == 415 }))

        let later = t0.addingTimeInterval(PendingOverlay.expiry + 1)
        let snapshot = try replica(pending: try store.pendingActions(), heartbeatAge: 3_600, at: later)
        let live = book.reconcile(with: snapshot, now: later)
        XCTAssertEqual(live.map(\.kind), [.create, .status])
        XCTAssertNil(book.nextDeadline, "a queued write waits for its echo, not a timer")
        let board = BoardModel(workbenchID: DemoSeed.acmeID, snapshot: snapshot.applying(live), filter: .all, now: later)
        let card = try XCTUnwrap(node(415, in: board))
        XCTAssertEqual(card.status, .inReview)
        XCTAssertEqual(card.caption?.state, .sending("Waiting for your tower"))
        XCTAssertNotNil(lane(of: "Fix login timeout", in: board))
        XCTAssertTrue(board.pendingCreates.isEmpty, "the card is in its lane, no separate pending row")
    }

    /// Review #2576: the outbox drops the applied row before the echo reaches the book (a separate main-actor
    /// task). A pass in between, past `expiry`, keeps the overlay for `echoGrace`; the echo then keeps it until the
    /// slice shows the change.
    func testAQueuedWriteWhoseRowGoesBeforeItsEchoWaitsForTheEcho() async throws {
        let book = book()
        let (writer, store) = try writer(book)
        try await writer.setStatus(.inReview, on: try XCTUnwrap(try replica().targets.first { $0.id == 415 }))
        let queued = try replica(pending: try store.pendingActions(), heartbeatAge: 3_600, at: t0.addingTimeInterval(3_000))
        XCTAssertEqual(book.reconcile(with: queued, now: t0.addingTimeInterval(PendingOverlay.expiry + 1)).count, 1)

        // The tower wakes at t0 + 3600: the row goes first, the echo comes a moment later.
        let woke = t0.addingTimeInterval(3_600)
        let rowGone = try replica(at: woke)
        XCTAssertEqual(book.reconcile(with: rowGone, now: woke).count, 1, "the row's end without an echo is not expiry")
        XCTAssertEqual(book.nextDeadline, woke.addingTimeInterval(PendingOverlay.echoGrace))
        book.receiveEcho(echo(try XCTUnwrap(book.overlays.first).actionID, .boardTargetStatus, entity: 415), now: woke.addingTimeInterval(1))
        XCTAssertEqual(book.reconcile(with: rowGone, now: woke.addingTimeInterval(PendingOverlay.echoGrace + 1)).count, 1,
                       "applied: kept until the slice shows it")
        XCTAssertTrue(book.reconcile(with: try replica(targets: set(415, status: .inReview), at: woke), now: woke.addingTimeInterval(40)).isEmpty)
    }

    /// With no echo after its row went, the overlay goes `echoGrace` later.
    func testARowGoneWithoutAnEchoDropsAfterTheGrace() async throws {
        let book = book()
        let (writer, store) = try writer(book)
        try await writer.setStatus(.inReview, on: try XCTUnwrap(try replica().targets.first { $0.id == 415 }))
        _ = book.reconcile(with: try replica(pending: try store.pendingActions()), now: t0.addingTimeInterval(700))
        let gone = t0.addingTimeInterval(800)
        XCTAssertEqual(book.reconcile(with: try replica(), now: gone).count, 1)
        XCTAssertTrue(book.reconcile(with: try replica(), now: gone.addingTimeInterval(PendingOverlay.echoGrace)).isEmpty)
    }

    /// An overlay with neither its outbox row (withdrawn, or never saved) nor an echo goes at `expiry`.
    func testAnOverlayWithoutItsRowDropsAfter10Minutes() throws {
        let book = book()
        status(book)
        let stale = try replica(heartbeatAge: 3_600, at: t0.addingTimeInterval(PendingOverlay.expiry))
        XCTAssertEqual(book.reconcile(with: stale, now: t0.addingTimeInterval(PendingOverlay.expiry - 1)).count, 1)
        XCTAssertEqual(book.nextDeadline, t0.addingTimeInterval(PendingOverlay.expiry))
        XCTAssertTrue(book.reconcile(with: stale, now: t0.addingTimeInterval(PendingOverlay.expiry)).isEmpty)
    }

    /// #2576: with no overlay (a relaunch emptied the book) a queued status write still marks its card, naming the
    /// change, also 10 min after the tap.
    func testAQueuedStatusRowWithoutAnOverlayMarksItsCard() async throws {
        let (writer, store) = try writer(book())
        try await writer.setStatus(.done, on: try XCTUnwrap(try replica().targets.first { $0.id == 415 }))
        let later = t0.addingTimeInterval(PendingOverlay.expiry + 1)
        let snapshot = try replica(pending: try store.pendingActions(), heartbeatAge: 3_600, at: later)
        let shown = snapshot.applying(book().reconcile(with: snapshot, now: later))
        let card = try XCTUnwrap(node(415, in: BoardModel(workbenchID: DemoSeed.acmeID, snapshot: shown, filter: .all, now: later)))
        XCTAssertEqual(card.status, .inProgress, "the replica's value: the book has nothing to show")
        XCTAssertEqual(card.caption?.state, .sending("Waiting for your tower · Status → Done"))
        XCTAssertNil(card.caption?.row, "nothing to dismiss while it is queued")
    }

    // MARK: - Towers and relaunch

    func testOverlaysArePerTower() async throws {
        let towerA = book("hub-a")
        let towerB = book("hub-b")
        let store = try TestPhone.replica()
        let outbox = ActionOutbox(transport: try TestPhone.transport(), store: store, deviceID: DemoSeed.device.deviceID)
        let writer = BoardWriter.sending(through: outbox, store: store, overlays: towerA) { self.t0 }
        try await writer.setStatus(.done, on: try XCTUnwrap(try replica().targets.first { $0.id == 415 }))

        XCTAssertEqual(towerA.overlays.map(\.hubID), ["hub-a"])
        XCTAssertTrue(towerB.overlays.isEmpty)
        towerB.add(try XCTUnwrap(towerA.overlays.first))
        XCTAssertTrue(towerB.overlays.isEmpty, "another tower's overlay never enters this book")
        let snapshot = try replica(pending: try store.pendingActions())
        XCTAssertTrue(snapshot.applying(towerB.reconcile(with: snapshot, now: t0)).overlays.isEmpty)
        XCTAssertEqual(snapshot.applying(towerA.reconcile(with: snapshot, now: t0)).overlays.count, 1)
    }

    func testRelaunchShowsPendingRowsWithoutOverlays() async throws {
        let store = try TestPhone.replica()
        let outbox = ActionOutbox(transport: try TestPhone.transport(), store: store, deviceID: DemoSeed.device.deviceID)
        let writer = BoardWriter.sending(through: outbox, store: store, overlays: book()) { self.t0 }
        var draft = NewBoardTargetDraft(workbenchID: DemoSeed.acmeID)
        draft.title = "Fix login timeout"
        try await writer.create(draft)
        try await writer.setStatus(.inReview, on: try XCTUnwrap(try replica().targets.first { $0.id == 415 }))

        // A relaunch starts with an empty book: today's pending rows show, nothing moves.
        let relaunched = book()
        let snapshot = try replica(pending: try store.pendingActions())
        let shown = snapshot.applying(relaunched.reconcile(with: snapshot, now: t0))
        XCTAssertTrue(shown.overlays.isEmpty)
        let board = BoardModel(workbenchID: DemoSeed.acmeID, snapshot: shown, filter: .all, now: t0)
        XCTAssertEqual(board.pendingCreates.map(\.title), ["Fix login timeout"])
        XCTAssertEqual(node(415, in: board)?.status, .inProgress)
        XCTAssertEqual(node(415, in: board)?.caption?.state, .sending("Sending… · Status → In review"))
        XCTAssertEqual(try XCTUnwrap(BoardTargetDetailModel(targetID: 415, snapshot: shown, now: t0)).status.selection, .inReview)
    }

    /// The replica model shows the book's overlays over every read, at once when the book changes.
    func testTheReplicaModelShowsTheBooksOverlaysAtOnce() throws {
        let model = WorkbenchReplicaModel()
        let book = book()
        model.start(store: try TestPhone.replica(), overlays: book)
        create(book)
        XCTAssertEqual(model.snapshot.overlays.map(\.actionID), ["c1"])
        book.receiveEcho(echo("c1", .boardTargetCreate, entity: nil, .failed), now: t0)
        XCTAssertTrue(model.snapshot.overlays.isEmpty)
    }

    // MARK: - Captions and timing

    func testCaptionsAreExistingStrings() {
        let book = book()
        let overlay = book.overlay(actionID: "a1", entityID: 415, expected: .status(.done), createdAt: t0)
        XCTAssertEqual(overlay.caption(macOnline: true), .sending("Sending…"))
        XCTAssertEqual(overlay.caption(macOnline: false), .sending("Waiting for your tower"))
        XCTAssertEqual(BoardWriteText.sending, "Sending…")
        XCTAssertEqual(BoardWriteText.waitingForMac, "Waiting for your tower")
        XCTAssertEqual(BoardWriteText.genericFailure, "Your tower could not make this change")
    }

    func testConfirmSampleIsTapToAppliedEcho() throws {
        let store = try TestPhone.replica()
        let book = OverlayBook(hubID: "hub-a") { kind, ms, at in
            store.recordConfirm(kind: kind, ms: ms, transport: .relay, at: at)
        }
        status(book)
        status(book, "a2", on: 416)
        let before = try replica()
        _ = book.reconcile(with: before, now: t0)

        book.receiveEcho(echo("a1", .boardTargetStatus, entity: 415), now: t0.addingTimeInterval(0.18))
        book.receiveEcho(echo("a2", .boardTargetStatus, entity: 416, .failed), now: t0.addingTimeInterval(0.2))
        _ = book.reconcile(with: try replica(targets: set(415, status: .inReview)), now: t0.addingTimeInterval(0.9))

        let rows = try store.confirmSamples(since: .distantPast)
        XCTAssertEqual(rows.map(\.confirmMs), [180], "one row: the tap → the applied echo, not → the slice")
        XCTAssertEqual(rows.map(\.kind), ["board_target_status"])
        XCTAssertEqual(try XCTUnwrap(rows.first).at.timeIntervalSince(t0), 0.18, accuracy: 0.001, "stamped when the echo came")
    }
}

private actor OverlayGate {
    private var released = false
    private var waiters: [CheckedContinuation<Void, Never>] = []

    func wait() async {
        if released { return }
        await withCheckedContinuation { waiters.append($0) }
    }

    func release() {
        released = true
        waiters.forEach { $0.resume() }
        waiters = []
    }
}
