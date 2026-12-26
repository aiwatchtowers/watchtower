import GRDB
import os
import WatchtowerE2ETesting
import XCTest
@testable import WatchtowerSync

/// The ordered path of `ActionOutbox` (relay client Phase 1, Task 6): gapless seqs, the single-flight flush (sim
/// rules 1, 3, 7a), `resend_from` and `skip_to` (rules 5–6), the 24 h withdrawal (Ruling 5), Retry and Dismiss All.
/// The phone's `SecureTransport` runs over a recording wrapper of one `InMemoryCloudTransport`; the test hub writes
/// its echoes into the same zone.
final class ActionOutboxOrderedTests: XCTestCase {

    private let base = Date(timeIntervalSince1970: 1_700_000_000)
    private let day: TimeInterval = 86_400
    private var device: String { TestE2E.deviceID.uuidString }
    private var hubID: String { TestE2E.hubID.uuidString }

    private struct Phone {
        let inner: InMemoryCloudTransport
        let recorder: RecordingConditionalTransport
        let secure: SecureTransport
        let hub: SecureTransport
        let store: ReplicaStore
        let outbox: ActionOutbox
        let clock: OSAllocatedUnfairLock<Date>
        let keys: InMemoryPhoneKeyStore

        func advance(by seconds: TimeInterval) {
            clock.withLock { $0 = $0.addingTimeInterval(seconds) }
        }
    }

    private func makePhone(
        ordered: Bool = true, route: HubRoute = .cloudKit(.private), heldUntilListed: Bool = false
    ) async throws -> Phone {
        let keys = try TestE2E.phoneStore()
        let inner = InMemoryCloudTransport()
        let recorder = RecordingConditionalTransport(inner: inner)
        let secure = TestE2E.phoneTransport(try TestE2E.phone(store: keys), inner: recorder)
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener(store: keys))
        let clock = OSAllocatedUnfairLock(initialState: base)
        let outbox = ActionOutbox(
            transport: secure, store: store, deviceID: device, route: route, heldUntilListed: heldUntilListed
        ) {
            clock.withLock { $0 }
        }
        if ordered { try await outbox.enableOrderedActions() }
        await outbox.setHubID(hubID)
        return Phone(
            inner: inner, recorder: recorder, secure: secure, hub: TestE2E.hubTransport(inner: inner), store: store,
            outbox: outbox, clock: clock, keys: keys)
    }

    // MARK: - Helpers

    private func wire(_ phone: Phone, _ seq: UInt64) throws -> String {
        try phone.secure.wireName(
            plain: ActionRequestPayload.orderedRecordName(deviceID: TestE2E.deviceID, actionSeq: seq), zone: .relay)
    }

    /// Inserts the next ordered row straight into the replica (no flush), sealed as the outbox seals it.
    @discardableResult
    private func insert(
        _ phone: Phone, kind: ActionKind = .targetDone, params: [String: JSONValue] = [:], createdAt: Date? = nil
    ) async throws -> (id: String, seq: UInt64) {
        let seq = try phone.store.nextActionSeq()
        let action = ActionRequestPayload(
            id: UUID().uuidString, kind: kind, entityID: "42", params: params, createdAt: createdAt ?? base,
            deviceID: device, hubID: hubID)
        let sealed = try await phone.secure.seal(try CloudRecordFactory.orderedRecord(
            for: action, actionSeq: seq, deviceID: TestE2E.deviceID, modifiedAt: action.createdAt))
        XCTAssertTrue(try phone.store.insertOrderedAction(
            action, entityRecordName: "target-42", sealed: sealed, epoch: try Envelope.parse(sealed.payload).header.epoch,
            seq: seq))
        return (action.id, seq)
    }

    private func echo(
        _ id: String, seq: UInt64, status: ActionStatus, reason: ActionReason? = nil, message: String? = nil
    ) -> ActionRequestPayload {
        var echo = ActionRequestPayload(
            id: id, kind: .targetDone, entityID: "42", createdAt: base, deviceID: device, hubID: hubID)
        echo.actionSeq = seq
        echo.status = status
        echo.reason = reason
        echo.errorMessage = message
        return echo
    }

    /// The hub writes its echo over the action's record (an unconditional save, a new version).
    private func hubWrites(_ phone: Phone, _ echo: ActionRequestPayload) async throws {
        let seq = try XCTUnwrap(echo.actionSeq)
        try await phone.hub.save([CloudRecordFactory.orderedRecord(
            for: echo, actionSeq: seq, deviceID: TestE2E.deviceID, modifiedAt: base)])
    }

    private func current(_ phone: Phone, _ wireName: String) async throws -> CloudRecord? {
        try await phone.inner.changes(in: .relay, since: nil).changed.first { $0.recordName == wireName }
    }

    private func row(_ phone: Phone, _ id: String) throws -> OutboxRow? {
        try phone.store.outboxRows([.queued, .sent, .settled, .undelivered]).first { $0.actionID == id }
    }

    private func pending(_ phone: Phone, _ id: String) throws -> PendingAction? {
        try phone.store.pendingActions().first { $0.id == id }
    }

    private func saves(_ phone: Phone) async -> [RecordingConditionalTransport.Save] {
        await phone.recorder.conditionalSaves
    }

    /// The controls the phone wrote, opened with its own key.
    private func writtenControls(_ phone: Phone) async throws -> [ControlPayload] {
        try await phone.secure.changes(in: .relay, since: nil).changed
            .filter { $0.kind == RelayRecordKind.control.rawValue }
            .map { try RelayCoder.makeDecoder().decode(ControlPayload.self, from: $0.payload) }
    }

    /// Hops onto the outbox actor a few times so a task started just before has entered it.
    private func settle(_ phone: Phone) async throws {
        for _ in 0..<5 {
            await Task.yield()
            _ = try await phone.outbox.orderedActions()
        }
    }

    // MARK: - Legacy and enqueue

    /// Live link R5: a caller that shows the action before it is queued chooses its id; both paths keep it.
    func testEnqueueKeepsACallersID() async throws {
        for ordered in [true, false] {
            let phone = try await makePhone(ordered: ordered)
            let id = try await phone.outbox.enqueue(kind: .boardTargetStatus, entityRecordName: "target-42", id: "tap-1")
            XCTAssertEqual(id, "tap-1")
            XCTAssertEqual(try phone.store.pendingActions().map(\.id), ["tap-1"], "ordered: \(ordered)")
        }
    }

    /// Board #3119: `alongside` commits with the local row or not at all, on both paths. The phone forgets the chat
    /// open numbers a request carries this way, only while the kept copy still holds them; a throw rolls the row
    /// back. The relay send is not covered: on the legacy path `saveSealed` sent the action before the transaction,
    /// so the rolled-back request below may still reach the hub (the outbox's known orphan); this test checks only
    /// the local writes.
    func testAlongsideCommitsWithTheRowOrNotAtAll() async throws {
        struct Refused: Error {}
        for ordered in [true, false] {
            let phone = try await makePhone(ordered: ordered)
            try phone.store.setLastChatOpen("sent")
            _ = try await phone.outbox.enqueue(kind: .targetDone, entityRecordName: "target-1") { db in
                try ReplicaStore.forgetLastChatOpen(db, ifStill: "sent")
            }
            XCTAssertNil(try phone.store.lastChatOpen(), "ordered: \(ordered)")
            XCTAssertEqual(try phone.store.pendingActions().count, 1)

            // A newer copy stored since is kept.
            try phone.store.setLastChatOpen("newer")
            _ = try await phone.outbox.enqueue(kind: .targetDone, entityRecordName: "target-2") { db in
                try ReplicaStore.forgetLastChatOpen(db, ifStill: "sent")
            }
            XCTAssertEqual(try phone.store.lastChatOpen(), "newer", "ordered: \(ordered)")

            do {
                _ = try await phone.outbox.enqueue(kind: .targetDone, entityRecordName: "target-3") { db in
                    try ReplicaStore.forgetLastChatOpen(db, ifStill: "newer")
                    throw Refused()
                }
                XCTFail("the throw must reach the caller")
            } catch is Refused {}
            XCTAssertEqual(try phone.store.lastChatOpen(), "newer", "rolled back with the row, ordered: \(ordered)")
            XCTAssertEqual(try phone.store.pendingActions().count, 2, "no row, ordered: \(ordered)")
            if ordered { XCTAssertEqual(try phone.store.nextActionSeq(), 3, "the seq was not drawn") }
        }
    }

    func testALegacyHubKeepsTodaysPath() async throws {
        let phone = try await makePhone(ordered: false)
        let id = try await phone.outbox.enqueue(kind: .targetDone, entityRecordName: "target-42")
        _ = try await phone.outbox.flush()

        let calls = await phone.recorder.calls
        XCTAssertEqual(calls, [.plainSave([try phone.secure.wireName(plain: "action-\(id)", zone: .relay)])])
        let opened = try await phone.secure.changes(in: .relay, since: nil).changed
        let action = try RelayCoder.makeDecoder().decode(ActionRequestPayload.self, from: try XCTUnwrap(opened.first).payload)
        XCTAssertNil(action.actionSeq)
        XCTAssertNil(action.hubID, "the legacy payload is unchanged")
        XCTAssertEqual(action.deviceID, device)
        XCTAssertTrue(try phone.store.queuedControls().isEmpty)
        let row = try XCTUnwrap(pending(phone, id))
        XCTAssertNil(row.actionSeq)
        XCTAssertNil(row.delivery)
    }

    func testOrderedEnqueueWritesAGaplessSeriesInOrder() async throws {
        let phone = try await makePhone()
        var ids: [String] = []
        for _ in 0..<3 {
            ids.append(try await phone.outbox.enqueue(kind: .targetDone, entityRecordName: "target-42"))
        }
        _ = try await phone.outbox.flush()

        let saves = await saves(phone)
        XCTAssertEqual(saves.map(\.names), [[try wire(phone, 1)], [try wire(phone, 2)], [try wire(phone, 3)]])
        XCTAssertEqual(saves.map(\.expects), Array(repeating: [.absent], count: 3))
        let rows = try phone.store.outboxRows([.queued, .sent, .settled, .undelivered])
        XCTAssertEqual(rows.map(\.actionID), ids)
        XCTAssertEqual(rows.map(\.actionSeq), [1, 2, 3])
        XCTAssertEqual(rows.map(\.delivery), [.sent, .sent, .sent])
        XCTAssertEqual(rows.map(\.epoch), [1, 1, 1])
        XCTAssertTrue(rows.allSatisfy { $0.recordSeq != nil })

        let opened = try await phone.secure.changes(in: .relay, since: nil).changed
        let payloads = try opened.map { try RelayCoder.makeDecoder().decode(ActionRequestPayload.self, from: $0.payload) }
        XCTAssertEqual(payloads.map(\.actionSeq), [1, 2, 3])
        XCTAssertEqual(Set(payloads.map(\.hubID)), [hubID])
        XCTAssertEqual(Set(payloads.map(\.status)), [.pending])
    }

    func testTwoConcurrentEnqueuesGetConsecutiveSeqs() async throws {
        let phone = try await makePhone()
        async let first = phone.outbox.enqueue(kind: .targetDone, entityRecordName: "target-1")
        async let second = phone.outbox.enqueue(kind: .targetDone, entityRecordName: "target-2")
        let ids = try await [first, second]
        _ = try await phone.outbox.flush()

        let rows = try phone.store.outboxRows([.queued, .sent, .settled, .undelivered])
        XCTAssertEqual(Set(rows.map(\.actionID)), Set(ids))
        XCTAssertEqual(rows.map(\.actionSeq), [1, 2])
        XCTAssertEqual(try phone.store.nextActionSeq(), 3)
        XCTAssertEqual(rows.map(\.delivery), [.sent, .sent])
    }

    // MARK: - The flush

    func testATransientRefusalStopsTheFlushAndTheNextPassResumes() async throws {
        let phone = try await makePhone()
        let one = try await insert(phone)
        let two = try await insert(phone)
        let three = try await insert(phone)
        let inner = phone.inner
        await phone.recorder.beforeSave(1) { await inner.refuseNext(.unreachable, count: 1) }

        let report = try await phone.outbox.flush()

        XCTAssertEqual(report, OutboxFlushReport(written: 1, stoppedOn: .unreachable, undelivered: 0))
        XCTAssertEqual(try row(phone, one.id)?.delivery, .sent)
        XCTAssertEqual(try row(phone, two.id)?.delivery, .queued)
        XCTAssertEqual(try row(phone, three.id)?.delivery, .queued)
        let firstPass = await saves(phone)
        XCTAssertEqual(firstPass.map(\.names), [[try wire(phone, 1)], [try wire(phone, 2)]], "3 never attempted")

        let next = try await phone.outbox.flush()
        XCTAssertEqual(next, OutboxFlushReport(written: 2, stoppedOn: nil, undelivered: 0))
        let all = await saves(phone)
        XCTAssertEqual(all.dropFirst(2).map(\.names), [[try wire(phone, 2)], [try wire(phone, 3)]])
        XCTAssertEqual(try row(phone, three.id)?.delivery, .sent)
    }

    func testAPermanentRefusalListsTheActionAsNotDelivered() async throws {
        let phone = try await makePhone()
        try await insert(phone)
        let two = try await insert(phone)
        let three = try await insert(phone)
        let inner = phone.inner
        await phone.recorder.beforeSave(1) { await inner.refuseNext(.permanent(code: "zoneNotFound"), count: 1) }

        let report = try await phone.outbox.flush()

        XCTAssertEqual(report, OutboxFlushReport(written: 2, stoppedOn: nil, undelivered: 1))
        let listed = try XCTUnwrap(pending(phone, two.id))
        XCTAssertEqual(listed.delivery, .undelivered)
        XCTAssertEqual(listed.undeliveredReason, .refused)
        XCTAssertEqual(listed.state, .failed)
        XCTAssertEqual(listed.errorMessage, "Not delivered to your Mac.")
        XCTAssertEqual(try row(phone, three.id)?.delivery, .sent, "the pass goes on")
    }

    /// The conflict's current record does not open (garbage here): the phone cannot tell what is there, so the row
    /// stays queued, nothing is overwritten, and the next pass tries again.
    func testAConflictThatCannotBeReadLeavesTheRowForTheNextPass() async throws {
        let phone = try await makePhone()
        let one = try await insert(phone)
        let two = try await insert(phone)
        try await phone.inner.save([CloudRecord(
            recordName: try wire(phone, 1), zone: .relay, kind: WireKind.envelope, modifiedAt: base,
            payload: Data([1, 2, 3]))])

        let report = try await phone.outbox.flush()

        XCTAssertEqual(report, OutboxFlushReport(written: 1, stoppedOn: nil, undelivered: 0))
        XCTAssertEqual(try row(phone, one.id)?.delivery, .queued)
        XCTAssertEqual(try row(phone, two.id)?.delivery, .sent)
        let left = try await current(phone, try wire(phone, 1))
        XCTAssertEqual(left?.payload, Data([1, 2, 3]), "not overwritten")

        _ = try await phone.outbox.flush()
        let all = await saves(phone)
        XCTAssertEqual(all.map(\.names), [[try wire(phone, 1)], [try wire(phone, 2)], [try wire(phone, 1)]])
    }

    func testAConflictWithIdenticalBytesCountsAsSent() async throws {
        let phone = try await makePhone()
        let one = try await insert(phone)
        let stored = try XCTUnwrap(row(phone, one.id))
        try await phone.inner.save([CloudRecord(
            recordName: stored.wireName, zone: .relay, kind: WireKind.envelope, modifiedAt: base,
            payload: stored.envelope)])
        let version = try await current(phone, stored.wireName)?.recordSeq

        let report = try await phone.outbox.flush()

        XCTAssertEqual(report.written, 1)
        let saves = await saves(phone)
        XCTAssertEqual(saves.count, 1, "no overwrite")
        XCTAssertEqual(try row(phone, one.id)?.delivery, .sent)
        XCTAssertEqual(try row(phone, one.id)?.recordSeq, version)
    }

    func testAConflictWithTheHubsEchoSettlesTheRow() async throws {
        let phone = try await makePhone()
        let one = try await insert(phone)
        try await hubWrites(phone, echo(one.id, seq: 1, status: .failed, reason: .notFound, message: "gone on the Mac"))

        _ = try await phone.outbox.flush()

        let saves = await saves(phone)
        XCTAssertEqual(saves.count, 1, "the hub's echo is never overwritten")
        let settled = try XCTUnwrap(pending(phone, one.id))
        XCTAssertEqual(settled.delivery, .settled)
        XCTAssertEqual(settled.state, .failed)
        XCTAssertEqual(settled.errorMessage, "gone on the Mac")
        XCTAssertEqual(settled.reason, .notFound)
    }

    func testAConflictWithAnythingElseIsOverwrittenUnderItsSeq() async throws {
        let phone = try await makePhone()
        let one = try await insert(phone)
        let stored = try XCTUnwrap(row(phone, one.id))
        // An earlier copy of the same action, sealed again: other bytes under the same name.
        let action = try XCTUnwrap(pending(phone, one.id)).action
        let copy = try await phone.secure.seal(try CloudRecordFactory.orderedRecord(
            for: action, actionSeq: 1, deviceID: TestE2E.deviceID, modifiedAt: base))
        XCTAssertNotEqual(copy.payload, stored.envelope)
        try await phone.inner.save([copy])
        let earlier = try await current(phone, stored.wireName)
        let version = try XCTUnwrap(earlier?.recordSeq)

        _ = try await phone.outbox.flush()

        let saves = await saves(phone)
        XCTAssertEqual(saves.map(\.expects), [[.absent], [.seq(version)]])
        let now = try await current(phone, stored.wireName)
        XCTAssertEqual(now?.payload, stored.envelope)
        XCTAssertEqual(try row(phone, one.id)?.delivery, .sent)
        XCTAssertEqual(try row(phone, one.id)?.recordSeq, now?.recordSeq)
    }

    func testTwoFlushRequestsNeverOverlap() async throws {
        let phone = try await makePhone()
        let one = try await insert(phone)
        let gate = await phone.inner.suspendNextSave()
        let outbox = phone.outbox
        let first = Task { try await outbox.flush() }
        await gate.waitUntilReached()
        let two = try await insert(phone)
        let second = Task { try await outbox.flush() }
        try await settle(phone)

        let during = await phone.recorder.events
        XCTAssertEqual(during, ["save"], "the second flush waits for the first")
        gate.open()
        _ = try await first.value
        _ = try await second.value

        let events = await phone.recorder.events
        XCTAssertEqual(events, ["save", "saved", "save", "saved"])
        XCTAssertEqual(try row(phone, one.id)?.delivery, .sent)
        XCTAssertEqual(try row(phone, two.id)?.delivery, .sent)
    }

    /// `drain()` returns once every operation on the chain has ended: the running flush and the one queued after it.
    func testDrainWaitsForTheWholeChain() async throws {
        let phone = try await makePhone()
        try await insert(phone)
        let gate = await phone.inner.suspendNextSave()
        let outbox = phone.outbox
        let first = Task { try await outbox.flush() }
        await gate.waitUntilReached()
        try await insert(phone)
        let second = Task { try await outbox.flush() }
        try await settle(phone)
        let drained = OSAllocatedUnfairLock(initialState: false)
        let draining = Task {
            await outbox.drain()
            drained.withLock { $0 = true }
        }
        try await settle(phone)
        XCTAssertFalse(drained.withLock { $0 }, "a flush is still running")

        gate.open()
        await draining.value

        let events = await phone.recorder.events
        XCTAssertEqual(events, ["save", "saved", "save", "saved"], "both passes ended before drain returned")
        _ = try await first.value
        _ = try await second.value
    }

    /// Every flush pass reaches the report observer: the ones an enqueue or `resend_from` starts as well as an
    /// explicit `flush()`, so the phone's "last flush stopped" line never misses one.
    func testEveryFlushReachesTheReportObserver() async throws {
        let phone = try await makePhone()
        let reports = OSAllocatedUnfairLock(initialState: [OutboxFlushReport]())
        await phone.outbox.setFlushReportObserver { report in reports.withLock { $0.append(report) } }
        await phone.inner.refuseNext(.unreachable, count: 1)

        _ = try await phone.outbox.enqueue(kind: .targetDone, entityRecordName: "target-42")
        _ = try await phone.outbox.sweepSilentPending()
        XCTAssertEqual(reports.withLock { $0 }, [OutboxFlushReport(stoppedOn: .unreachable)], "the enqueue's own flush")

        _ = try await phone.outbox.flush()
        try await phone.outbox.resendFrom(1)
        XCTAssertEqual(reports.withLock { $0 }.count, 3)
        XCTAssertEqual(reports.withLock { $0 }.dropFirst().map(\.stoppedOn), [nil, nil])
    }

    // MARK: - Echoes

    func testAGapHoldLeavesTheOverlayAlone() async throws {
        let phone = try await makePhone()
        let one = try await insert(phone)
        _ = try await phone.outbox.flush()

        let final = try await phone.outbox.applyEcho(echo(one.id, seq: 1, status: .held))

        XCTAssertFalse(final)
        let row = try XCTUnwrap(pending(phone, one.id))
        XCTAssertNil(row.echoStatus)
        XCTAssertNil(row.reason)
        XCTAssertEqual(row.state, .pending)
        XCTAssertEqual(row.delivery, .sent)

        // A held line (with its reason) is recorded as today.
        try await phone.outbox.applyEcho(echo(one.id, seq: 1, status: .held, reason: .agentBusy))
        XCTAssertEqual(try pending(phone, one.id)?.echoStatus, .held)
        XCTAssertEqual(try pending(phone, one.id)?.reason, .agentBusy)
    }

    /// #2583: a reason-less `held` (work past the hub's deadline, #2572) records no `echoStatus`, yet the row reads
    /// answered: the hub has it. A later echo keeps the first answer's time.
    func testAHeldOrReceivedEchoMarksTheRowAnswered() async throws {
        let phone = try await makePhone()
        let one = try await insert(phone)
        _ = try await phone.outbox.flush()
        XCTAssertFalse(try XCTUnwrap(pending(phone, one.id)).hubAnswered, "sent, no answer yet")

        try await phone.outbox.applyEcho(echo(one.id, seq: 1, status: .held))
        let held = try XCTUnwrap(pending(phone, one.id))
        XCTAssertNil(held.echoStatus)
        XCTAssertTrue(held.hubAnswered)
        XCTAssertEqual(held.answeredAt, base)

        phone.advance(by: 60)
        try await phone.outbox.applyEcho(echo(one.id, seq: 1, status: .received))
        XCTAssertEqual(try pending(phone, one.id)?.answeredAt, base)

        let two = try await insert(phone)
        try await phone.outbox.applyEcho(echo(two.id, seq: 2, status: .received))
        XCTAssertTrue(try XCTUnwrap(pending(phone, two.id)).hubAnswered)
    }

    /// #3675: a `held` echo's result stays on the pending row, so the phone has the started session before the final
    /// answer. A held without one leaves the row as it was, also after one with it.
    func testHeldResultIsStored() async throws {
        let phone = try await makePhone()
        let one = try await insert(phone)
        let two = try await insert(phone)
        _ = try await phone.outbox.flush()

        var held = echo(one.id, seq: 1, status: .held)
        held.result = ["session_id": .integer(12)]
        try await phone.outbox.applyEcho(held)
        try await phone.outbox.applyEcho(held)
        let row = try XCTUnwrap(pending(phone, one.id))
        XCTAssertEqual(row.result, ["session_id": .integer(12)])
        XCTAssertEqual(row.state, .pending)
        XCTAssertEqual(row.delivery, .sent)
        XCTAssertNil(row.echoStatus, "a held without a reason still records no status")
        XCTAssertEqual(row.answeredAt, base)

        try await phone.outbox.applyEcho(echo(one.id, seq: 1, status: .held))
        try await phone.outbox.applyEcho(echo(one.id, seq: 1, status: .received))
        XCTAssertEqual(try pending(phone, one.id)?.result, ["session_id": .integer(12)], "the id is not forgotten")
        held.result = ["session_id": .integer(14)]
        try await phone.outbox.applyEcho(held)
        XCTAssertEqual(try pending(phone, one.id)?.result, ["session_id": .integer(14)], "the last one wins")

        try await phone.outbox.applyEcho(echo(two.id, seq: 2, status: .held))
        XCTAssertNil(try XCTUnwrap(pending(phone, two.id)).result)
    }

    /// The final answer wins over a `held` that comes after it, whether it failed or applied.
    func testALateHeldResultNeverReplacesTheFinalAnswer() async throws {
        let phone = try await makePhone()
        let one = try await insert(phone)
        let two = try await insert(phone)
        _ = try await phone.outbox.flush()
        var first = echo(one.id, seq: 1, status: .held)
        first.result = ["session_id": .integer(12)]
        try await phone.outbox.applyEcho(first)
        XCTAssertEqual(try pending(phone, one.id)?.result, first.result, "a held result is stored while the row waits")
        var failed = echo(one.id, seq: 1, status: .failed, reason: .conflict, message: "The goal changed")
        failed.result = ["session_id": .integer(12), "code": .string("stale")]
        try await phone.outbox.applyEcho(failed)
        try await phone.outbox.applyEcho(echo(two.id, seq: 2, status: .applied))

        for (id, seq) in [(one.id, UInt64(1)), (two.id, 2)] {
            var held = echo(id, seq: seq, status: .held)
            held.result = ["session_id": .integer(99)]
            try await phone.outbox.applyEcho(held)
        }

        let row = try XCTUnwrap(pending(phone, one.id))
        XCTAssertEqual(row.result, failed.result)
        XCTAssertEqual(row.reason, .conflict)
        XCTAssertEqual(row.errorMessage, "The goal changed")
        XCTAssertEqual(row.delivery, .settled)
        XCTAssertNil(try pending(phone, two.id), "an applied row does not come back")
    }

    /// A held row withdrawn after 24 h keeps the session it named, and one named only after it was listed is kept too.
    func testAWithdrawnRowKeepsTheHeldResult() async throws {
        let phone = try await makePhone()
        let one = try await insert(phone)
        let two = try await insert(phone)
        _ = try await phone.outbox.flush()
        var held = echo(one.id, seq: 1, status: .held)
        held.result = ["session_id": .integer(12)]
        try await phone.outbox.applyEcho(held)
        try phone.store.markUndelivered(actionIDs: [one.id, two.id], reason: .noAnswer, message: "Not delivered")
        XCTAssertEqual(try pending(phone, one.id)?.result, ["session_id": .integer(12)])

        var late = echo(two.id, seq: 2, status: .held)
        late.result = ["session_id": .integer(13)]
        try await phone.outbox.applyEcho(late)
        let row = try XCTUnwrap(pending(phone, two.id))
        XCTAssertEqual(row.result, ["session_id": .integer(13)])
        XCTAssertEqual(row.delivery, .undelivered)
        XCTAssertEqual(row.state, .failed)
        XCTAssertTrue(row.hubAnswered)
    }

    func testAnyEchoOfAQueuedRowMakesItSent() async throws {
        let phone = try await makePhone()
        let one = try await insert(phone)

        try await phone.outbox.applyEcho(echo(one.id, seq: 1, status: .received))

        XCTAssertEqual(try pending(phone, one.id)?.delivery, .sent)
        XCTAssertEqual(try pending(phone, one.id)?.echoStatus, .received)
    }

    /// #2570: `hubMessage` is the hub's own sentence only; `failureText` falls back to the reason, then the screen's.
    func testHubMessageIsTheHubsOwnSentenceOnly() {
        func row(_ message: String?, _ reason: ActionReason? = nil) -> PendingAction {
            let action = ActionRequestPayload(
                id: "a", kind: .sessionInput, entityID: nil, params: [:], createdAt: Date(timeIntervalSince1970: 0), deviceID: "phone"
            )
            return PendingAction(
                id: "a", action: action, entityRecordName: nil, createdAt: action.createdAt, state: .failed,
                errorMessage: message, reason: reason, result: nil, echoStatus: nil,
                actionSeq: nil, epoch: nil, delivery: nil, undeliveredReason: nil
            )
        }
        XCTAssertNil(row(nil).hubMessage)
        XCTAssertNil(row("").hubMessage)
        XCTAssertNil(row(ActionOutbox.noMessageFallback).hubMessage)
        XCTAssertEqual(row("The ask was closed").hubMessage, "The ask was closed")

        XCTAssertEqual(row("The ask was closed", .expired).failureText(fallback: "x"), "The ask was closed")
        XCTAssertEqual(
            row(ActionOutbox.noMessageFallback, .expired).failureText(fallback: "x"), "Your tower did not get this in time — send it again"
        )
        XCTAssertEqual(row("", .outcomeUnknown).failureText(fallback: "x"), "Your tower may have done this — check it there")
        XCTAssertEqual(row(nil, .notFound).failureText(fallback: "x"), "x")
        // The go hub's actions.FallbackMessage words the same reasons (TestFallbackMessagesMatchThePhone).
        XCTAssertEqual(row(nil, .notSupported).failureText(fallback: "x"), "Your tower can't do this from the phone")
        XCTAssertEqual(row(nil, .unsupportedInPOC).failureText(fallback: "x"), "Your tower's Watchtower can't do this yet — update it")
        XCTAssertEqual(row(nil, .writeFailed).failureText(fallback: "x"), "Your tower could not save this")
    }

    /// A final echo settles a sent row (never through `dismissAction`, which refuses a row on its way): `applied`
    /// removes it and tells the observer, a failure settles it. Only an ordered final echo reads as final.
    func testAFinalEchoSettlesASentRow() async throws {
        let phone = try await makePhone()
        let seen = OSAllocatedUnfairLock<[String]>(initialState: [])
        await phone.outbox.setAppliedObserver { action in seen.withLock { $0.append(action.id) } }
        let one = try await insert(phone)
        let two = try await insert(phone)
        _ = try await phone.outbox.flush()

        let applied = try await phone.outbox.applyEcho(echo(one.id, seq: 1, status: .applied))
        let failed = try await phone.outbox.applyEcho(echo(two.id, seq: 2, status: .expired, reason: .expired))

        XCTAssertTrue(applied)
        XCTAssertTrue(failed)
        XCTAssertNil(try pending(phone, one.id))
        XCTAssertEqual(seen.withLock { $0 }, [one.id])
        let settled = try XCTUnwrap(pending(phone, two.id))
        XCTAssertEqual(settled.delivery, .settled)
        XCTAssertEqual(settled.state, .failed)
        XCTAssertEqual(settled.errorMessage, ActionOutbox.noMessageFallback)
        XCTAssertNil(settled.hubMessage, "the fallback is no sentence of the hub's (#2570)")

        var legacy = echo("legacy", seq: 1, status: .applied)
        legacy.actionSeq = nil
        let legacyFinal = try await phone.outbox.applyEcho(legacy)
        XCTAssertFalse(legacyFinal, "a legacy echo is never deleted by the feed")
    }

    func testAnEchoOfAnUndeliveredRowLeavesTheList() async throws {
        let phone = try await makePhone()
        let one = try await insert(phone)
        let two = try await insert(phone)
        await phone.inner.refuseNext(.permanent(code: "zoneNotFound"), count: 2)
        _ = try await phone.outbox.flush()
        XCTAssertEqual(try phone.store.outboxRows([.undelivered]).count, 2)

        try await phone.outbox.applyEcho(echo(one.id, seq: 1, status: .applied))
        try await phone.outbox.applyEcho(echo(two.id, seq: 2, status: .failed, message: "refused on the Mac"))

        XCTAssertNil(try pending(phone, one.id))
        let settled = try XCTUnwrap(pending(phone, two.id))
        XCTAssertEqual(settled.delivery, .settled)
        XCTAssertEqual(settled.errorMessage, "refused on the Mac")
        XCTAssertNil(settled.undeliveredReason)
        XCTAssertTrue(try phone.store.outboxRows([.undelivered]).isEmpty)
    }

    // MARK: - resend_from

    func testAResendFromDuringAFlushIsAppliedAfterIt() async throws {
        let phone = try await makePhone()
        let one = try await insert(phone)
        let gate = await phone.inner.suspendNextSave()
        let outbox = phone.outbox
        let flush = Task { try await outbox.flush() }
        await gate.waitUntilReached()
        let resend = Task { try await outbox.resendFrom(1) }
        try await settle(phone)
        XCTAssertEqual(try row(phone, one.id)?.delivery, .queued, "the flush still holds row 1")

        gate.open()
        _ = try await flush.value
        try await resend.value

        let saves = await saves(phone)
        XCTAssertEqual(saves.map(\.names), [[try wire(phone, 1)], [try wire(phone, 1)]], "written twice")
        let first = try XCTUnwrap(saves.first?.expects.first)
        XCTAssertEqual(first, .absent)
        guard case .seq = try XCTUnwrap(saves.last?.expects.first) else {
            return XCTFail("the resend writes a new version")
        }
        XCTAssertEqual(try row(phone, one.id)?.delivery, .sent)
    }

    func testResendFromRequeuesFromTheGap() async throws {
        let phone = try await makePhone()
        try await insert(phone)
        try await insert(phone)
        try await insert(phone)
        _ = try await phone.outbox.flush()
        let versions = try phone.store.outboxRows([.sent]).map { try XCTUnwrap($0.recordSeq) }

        try await phone.outbox.resendFrom(2)

        let saves = await saves(phone)
        XCTAssertEqual(saves.dropFirst(3).map(\.names), [[try wire(phone, 2)], [try wire(phone, 3)]])
        XCTAssertEqual(saves.dropFirst(3).map(\.expects), [[.seq(versions[1])], [.seq(versions[2])]])
        XCTAssertTrue(try phone.store.queuedControls().isEmpty, "nothing to skip")
        let controls = try await writtenControls(phone)
        XCTAssertTrue(controls.isEmpty)
        XCTAssertEqual(try phone.store.outboxRows([.sent]).count, 3)
    }

    func testAResendWritesANewVersionOfARecordThatStillExists() async throws {
        let phone = try await makePhone()
        let one = try await insert(phone)
        _ = try await phone.outbox.flush()
        let written = try XCTUnwrap(row(phone, one.id))
        let version = try XCTUnwrap(written.recordSeq)
        let token = try await phone.inner.changes(in: .relay, since: nil).newToken

        try await phone.outbox.resendFrom(1)

        let after = try XCTUnwrap(row(phone, one.id))
        XCTAssertGreaterThan(try XCTUnwrap(after.recordSeq), version)
        XCTAssertEqual(after.delivery, .sent)
        let changed = try await phone.inner.changes(in: .relay, since: token).changed
        let again = try XCTUnwrap(changed.first { $0.recordName == written.wireName }, "listed in changes again")
        XCTAssertEqual(again.payload, written.envelope, "the same envelope bytes")
    }

    func testAResendThatMeetsTheHubsEchoAppliesIt() async throws {
        let phone = try await makePhone()
        let one = try await insert(phone)
        _ = try await phone.outbox.flush()
        try await hubWrites(phone, echo(one.id, seq: 1, status: .applied))
        let echoBytes = try await current(phone, try wire(phone, 1))?.payload

        try await phone.outbox.resendFrom(1)

        XCTAssertNil(try pending(phone, one.id), "applied: settled and gone")
        let saves = await saves(phone)
        XCTAssertEqual(saves.count, 2, "one resend write, no rewrite")
        let after = try await current(phone, try wire(phone, 1))
        XCTAssertEqual(after?.payload, echoBytes)
    }

    func testAResendThatMeetsAHeldEchoRewritesTheAction() async throws {
        let phone = try await makePhone()
        let one = try await insert(phone)
        _ = try await phone.outbox.flush()
        let stored = try XCTUnwrap(row(phone, one.id))
        try await hubWrites(phone, echo(one.id, seq: 1, status: .held))
        let echoRecord = try await current(phone, stored.wireName)
        let held = try XCTUnwrap(echoRecord?.recordSeq)

        try await phone.outbox.resendFrom(1)

        let saves = await saves(phone)
        XCTAssertEqual(saves.dropFirst().map(\.expects), [[.seq(try XCTUnwrap(stored.recordSeq))], [.seq(held)]])
        let now = try await current(phone, stored.wireName)
        XCTAssertEqual(now?.payload, stored.envelope, "the action's original bytes")
        let after = try XCTUnwrap(pending(phone, one.id))
        XCTAssertEqual(after.delivery, .sent)
        XCTAssertNil(after.echoStatus, "a gap hold changes no overlay")
        XCTAssertEqual(try row(phone, one.id)?.recordSeq, now?.recordSeq)
    }

    private struct CloudKitPhone {
        let outbox: ActionOutbox
        let replica: ReplicaStore
        let database: FakeConditionalDatabase
        let written: OutboxRow
        let clock: OSAllocatedUnfairLock<Date>

        func row() throws -> OutboxRow? {
            try replica.outboxRows([.queued, .sent, .settled, .undelivered]).first { $0.actionID == written.actionID }
        }
    }

    /// An ordered phone over `CloudKitTransport` whose one action was written (stored version 1), then the hub's
    /// held echo fetched over it (stored version 2), applied by the feed and compacted out of the buffer: the
    /// local buffer holds no current copy of the record.
    private func cloudKitPhoneWithACompactedHeldEcho() async throws -> CloudKitPhone {
        let transportStore = try TransportStore.inMemory()
        let database = FakeConditionalDatabase()
        let cloudKit = CloudKitTransport.conditionalTesting(store: transportStore, database: database)
        let zones = HubZones(scope: .shared(ownerName: "_owner-acme"), hubID: HubZones.testHubID)
        let keys = try TestE2E.phoneStore()
        let secure = TestE2E.phoneTransport(try TestE2E.phone(store: keys), inner: cloudKit)
        let replica = try ReplicaStore.inMemory(opener: TestE2E.opener(store: keys))
        let clock = OSAllocatedUnfairLock(initialState: base)
        let outbox = ActionOutbox(transport: secure, store: replica, deviceID: device) { clock.withLock { $0 } }
        try await outbox.enableOrderedActions()
        await outbox.setHubID(hubID)

        let id = try await outbox.enqueue(kind: .targetDone, entityRecordName: "target-42")
        _ = try await outbox.flush()
        let written = try XCTUnwrap(replica.outboxRows([.sent]).first { $0.actionID == id })
        XCTAssertEqual(written.recordSeq, 1)

        // The hub's held echo over the action's record, fetched into the buffer as the engine would.
        let hubInner = InMemoryCloudTransport()
        let held = echo(id, seq: 1, status: .held)
        try await TestE2E.hubTransport(inner: hubInner).save([CloudRecordFactory.orderedRecord(
            for: held, actionSeq: 1, deviceID: TestE2E.deviceID, modifiedAt: base)])
        let hubChanges = try await hubInner.changes(in: .relay, since: nil)
        let sealedEcho = try XCTUnwrap(hubChanges.changed.first)
        XCTAssertEqual(sealedEcho.recordName, written.wireName)
        let echoRecord = database.seed(CloudKitTransport.ckRecord(
            from: sealedEcho, in: zones.zoneID(for: .relay), systemFields: nil))
        try transportStore.bufferFetched(
            changed: [try XCTUnwrap(CloudKitTransport.cloudRecord(from: echoRecord, zone: .relay))],
            systemFields: [(name: written.wireName, zone: .relay, data: CloudKitTransport.archivedSystemFields(of: echoRecord))],
            deleted: [:])
        // The feed applied it, then compacted the buffer.
        try await outbox.applyOrderedEcho(held)
        try transportStore.compactEvents(in: .relay, keepSince: try transportStore.changes(in: .relay, since: nil).newToken)
        return CloudKitPhone(outbox: outbox, replica: replica, database: database, written: written, clock: clock)
    }

    /// On CloudKit, after the held echo was compacted: the resend reads the echo from the server and rewrites it;
    /// the row is never listed as Not delivered (a Retry would apply it twice).
    func testAResendOnCloudKitAfterTheHeldEchoWasCompactedRewritesIt() async throws {
        let phone = try await cloudKitPhoneWithACompactedHeldEcho()

        try await phone.outbox.resendFrom(1)

        XCTAssertEqual(try phone.row()?.delivery, .sent, "never listed as Not delivered")
        XCTAssertEqual(phone.database.record(named: phone.written.wireName)?.encryptedValues["payload"] as? Data,
                       phone.written.envelope, "the held echo is rewritten with the action")
    }

    /// On CloudKit, after the held echo was compacted, the record is gone on the server (hub hygiene): the 24 h
    /// withdrawal counts it as deleted and lists the row once, instead of retrying at every sweep.
    func testAWithdrawalOnCloudKitOfARecordGoneOnTheServerListsTheRow() async throws {
        let phone = try await cloudKitPhoneWithACompactedHeldEcho()
        let id = try XCTUnwrap(phone.database.record(named: phone.written.wireName)?.recordID)
        _ = try await phone.database.modify(saving: [], deleting: [id])
        phone.clock.withLock { $0 = $0.addingTimeInterval(25 * 3600) }

        let swept = try await phone.outbox.sweepSilentPending()

        XCTAssertEqual(swept, [phone.written.actionID])
        let after = try XCTUnwrap(try phone.row())
        XCTAssertEqual(after.delivery, .undelivered)
        XCTAssertEqual(try phone.replica.pendingActions().first?.undeliveredReason, .noAnswer)
    }

    func testAResendOverwriteThatMeetsAFinalEchoSettlesTheRow() async throws {
        let phone = try await makePhone()
        let one = try await insert(phone)
        _ = try await phone.outbox.flush()
        try await hubWrites(phone, echo(one.id, seq: 1, status: .held))
        let final = echo(one.id, seq: 1, status: .failed, message: "too late")
        let hub = phone.hub
        // The hub answers between the resend's write and its overwrite of the held echo.
        await phone.recorder.beforeSave(2) {
            try await hub.save([CloudRecordFactory.orderedRecord(
                for: final, actionSeq: 1, deviceID: TestE2E.deviceID, modifiedAt: self.base)])
        }

        try await phone.outbox.resendFrom(1)

        let saves = await saves(phone)
        XCTAssertEqual(saves.count, 3, "no third write")
        let settled = try XCTUnwrap(pending(phone, one.id))
        XCTAssertEqual(settled.delivery, .settled)
        XCTAssertEqual(settled.errorMessage, "too late")
    }

    func testAResendOfAGoneRecordWritesItAgainAsNew() async throws {
        let phone = try await makePhone()
        let one = try await insert(phone)
        _ = try await phone.outbox.flush()
        let stored = try XCTUnwrap(row(phone, one.id))
        try await phone.inner.delete(recordNames: [stored.wireName], in: .relay)

        try await phone.outbox.resendFrom(1)

        let saves = await saves(phone)
        XCTAssertEqual(saves.dropFirst().map(\.expects), [[.seq(try XCTUnwrap(stored.recordSeq))], [.absent]])
        let again = try await current(phone, stored.wireName)
        XCTAssertEqual(again?.payload, stored.envelope)
        XCTAssertEqual(try row(phone, one.id)?.delivery, .sent)
    }

    /// A row marked sent without a version (a conflict's record carried none) is rewritten by the first-write rules.
    func testASentRowWithoutAVersionIsRewrittenAsNew() async throws {
        let phone = try await makePhone()
        let one = try await insert(phone)
        try phone.store.markSent(actionID: one.id, recordSeq: nil, at: base)
        XCTAssertNil(try row(phone, one.id)?.recordSeq)

        try await phone.outbox.resendFrom(1)

        let saves = await saves(phone)
        XCTAssertEqual(saves.map(\.expects), [[.absent]])
        XCTAssertEqual(try row(phone, one.id)?.delivery, .sent)
        XCTAssertNotNil(try row(phone, one.id)?.recordSeq)
    }

    /// A first write that meets the hub's held echo keeps the echo's version, so the next resend rewrites it.
    func testAFirstWriteThatMeetsAHeldEchoKeepsItsVersionForTheResend() async throws {
        let phone = try await makePhone()
        let one = try await insert(phone)
        let stored = try XCTUnwrap(row(phone, one.id))
        try await hubWrites(phone, echo(one.id, seq: 1, status: .held, reason: .agentBusy))
        let echoRecord = try await current(phone, stored.wireName)
        let held = try XCTUnwrap(echoRecord?.recordSeq)

        _ = try await phone.outbox.flush()
        XCTAssertEqual(try row(phone, one.id)?.recordSeq, held)
        XCTAssertEqual(try pending(phone, one.id)?.echoStatus, .held)

        try await phone.outbox.resendFrom(1)

        let saves = await saves(phone)
        XCTAssertEqual(saves.map(\.expects), [[.absent], [.seq(held)]])
        let now = try await current(phone, stored.wireName)
        XCTAssertEqual(now?.payload, stored.envelope, "the held echo is rewritten with the action")
        XCTAssertEqual(try row(phone, one.id)?.recordSeq, now?.recordSeq)
    }

    /// A requeued row with no known version: our own bytes found at another version are written again as a new one.
    func testARequeuedRowWithoutAVersionRewritesItsOwnBytes() async throws {
        let phone = try await makePhone()
        let one = try await insert(phone)
        let stored = try XCTUnwrap(row(phone, one.id))
        try await phone.inner.save([CloudRecord(
            recordName: stored.wireName, zone: .relay, kind: WireKind.envelope, modifiedAt: base,
            payload: stored.envelope)])
        let earlier = try await current(phone, stored.wireName)
        let version = try XCTUnwrap(earlier?.recordSeq)
        try phone.store.markSent(actionID: one.id, recordSeq: nil, at: base)

        try await phone.outbox.resendFrom(1)

        let saves = await saves(phone)
        XCTAssertEqual(saves.map(\.expects), [[.absent], [.seq(version)]])
        let now = try await current(phone, stored.wireName)
        XCTAssertEqual(now?.payload, stored.envelope)
        XCTAssertGreaterThan(try XCTUnwrap(now?.recordSeq), version, "a new version the hub lists again")
        XCTAssertEqual(try row(phone, one.id)?.recordSeq, now?.recordSeq)
        XCTAssertEqual(try row(phone, one.id)?.delivery, .sent)
    }

    /// A requeued row with no known version that meets a held echo rewrites it once.
    func testARequeuedRowWithoutAVersionRewritesAHeldEcho() async throws {
        let phone = try await makePhone()
        let one = try await insert(phone)
        let stored = try XCTUnwrap(row(phone, one.id))
        try phone.store.markSent(actionID: one.id, recordSeq: nil, at: base)
        try await hubWrites(phone, echo(one.id, seq: 1, status: .held))
        let echoRecord = try await current(phone, stored.wireName)
        let held = try XCTUnwrap(echoRecord?.recordSeq)

        try await phone.outbox.resendFrom(1)

        let saves = await saves(phone)
        XCTAssertEqual(saves.map(\.expects), [[.absent], [.seq(held)]])
        let now = try await current(phone, stored.wireName)
        XCTAssertEqual(now?.payload, stored.envelope)
        XCTAssertEqual(try row(phone, one.id)?.delivery, .sent)
        XCTAssertEqual(try row(phone, one.id)?.recordSeq, now?.recordSeq)
    }

    func testResendFromSkipsWhatItCannotSendAndListsNothingNew() async throws {
        let phone = try await makePhone()
        let one = try await insert(phone)
        let two = try await insert(phone)
        let three = try await insert(phone)
        await phone.inner.refuseNext(.permanent(code: "zoneNotFound"), count: 1)
        _ = try await phone.outbox.flush()
        try await phone.outbox.applyEcho(echo(two.id, seq: 2, status: .failed, message: "no"))

        try await phone.outbox.resendFrom(1)

        let controls = try await writtenControls(phone)
        XCTAssertEqual(controls.count, 1)
        let skip = try XCTUnwrap(controls.first)
        XCTAssertEqual(skip.kind, .skipTo)
        XCTAssertEqual(skip.seq, 3)
        XCTAssertEqual(skip.deviceID, device)
        XCTAssertEqual(skip.deviceID, skip.deviceID?.uppercased())
        XCTAssertEqual(skip.hubID, hubID)
        XCTAssertTrue(try phone.store.queuedControls().isEmpty, "written")
        XCTAssertEqual(try pending(phone, one.id)?.undeliveredReason, .refused)
        XCTAssertEqual(try pending(phone, two.id)?.delivery, .settled)
        XCTAssertEqual(try phone.store.outboxRows([.undelivered]).map(\.actionID), [one.id], "nothing new listed")
        XCTAssertEqual(try row(phone, three.id)?.delivery, .sent)
        let saves = await saves(phone)
        let controlWire = try phone.secure.wireName(plain: skip.recordName, zone: .relay)
        XCTAssertEqual(
            saves.suffix(2).map(\.names), [[controlWire], [try wire(phone, 3)]], "the control first, then row 3")
    }

    func testResendFromWithNoRowsWritesOnlySkipTo() async throws {
        let phone = try await makePhone()
        let one = try await insert(phone)
        let two = try await insert(phone)
        try await phone.outbox.applyEcho(echo(one.id, seq: 1, status: .applied))
        try await phone.outbox.applyEcho(echo(two.id, seq: 2, status: .applied))

        try await phone.outbox.resendFrom(1)

        let saves = await saves(phone)
        XCTAssertEqual(saves.count, 1, "the control alone")
        let controls = try await writtenControls(phone)
        XCTAssertEqual(controls.map(\.seq), [3])
    }

    // MARK: - Controls

    /// Rows 1–2 left through `applied` echoes, row 3 waits: `resendFrom(1)` queues `skip_to(3)` ahead of it.
    private func phoneWithASkipToAhead(
        route: HubRoute = .cloudKit(.private), refusal: TransportRefusal
    ) async throws -> (phone: Phone, row: String) {
        let phone = try await makePhone(route: route)
        let one = try await insert(phone)
        let two = try await insert(phone)
        try await phone.outbox.applyEcho(echo(one.id, seq: 1, status: .applied))
        try await phone.outbox.applyEcho(echo(two.id, seq: 2, status: .applied))
        let three = try await insert(phone)
        await phone.inner.refuseNext(refusal, count: 1)
        try await phone.outbox.resendFrom(1)
        return (phone, three.id)
    }

    func testARefusedControlIsKeptAndRetried() async throws {
        let (phone, row3) = try await phoneWithASkipToAhead(refusal: .unreachable)

        let control = try XCTUnwrap(try phone.store.queuedControls().first)
        XCTAssertEqual(control.kind, .skipTo)
        let firstPass = await saves(phone)
        XCTAssertEqual(firstPass.map(\.names), [[control.wireName]], "no action written in that pass")
        XCTAssertEqual(try row(phone, row3)?.delivery, .queued)

        let report = try await phone.outbox.flush()

        XCTAssertEqual(report, OutboxFlushReport(written: 2, stoppedOn: nil, undelivered: 0))
        XCTAssertTrue(try phone.store.queuedControls().isEmpty)
        XCTAssertEqual(try row(phone, row3)?.delivery, .sent)
        let controls = try await writtenControls(phone)
        XCTAssertEqual(controls.map(\.seq), [3])
    }

    func testAPermanentlyRefusedControlDoesNotBlockLaterActions() async throws {
        let (phone, row3) = try await phoneWithASkipToAhead(refusal: .permanent(code: "zoneNotFound"))

        let control = try XCTUnwrap(try phone.store.queuedControls().first)
        let firstPass = await saves(phone)
        XCTAssertEqual(firstPass.map(\.names), [[control.wireName], [try wire(phone, 3)]])
        XCTAssertEqual(try row(phone, row3)?.delivery, .sent, "attempted in the same pass")

        _ = try await phone.outbox.flush()

        XCTAssertTrue(try phone.store.queuedControls().isEmpty, "tried again and written on the next pass")
        let controls = try await writtenControls(phone)
        XCTAssertEqual(controls.map(\.seq), [3])
    }

    func testAControlIsNeverDroppedOnCloudKit() async throws {
        let (phone, _) = try await phoneWithASkipToAhead(route: .cloudKit(.private), refusal: .unreachable)

        phone.advance(by: 30 * day)
        await phone.inner.refuseNext(.unreachable, count: 1)
        _ = try await phone.outbox.flush()
        XCTAssertEqual(try phone.store.queuedControls().count, 1, "still queued after 30 days")

        _ = try await phone.outbox.flush()
        XCTAssertTrue(try phone.store.queuedControls().isEmpty)
        let controls = try await writtenControls(phone)
        XCTAssertEqual(controls.map(\.seq), [3])
    }

    func testAControlUnwrittenFor14DaysIsDroppedOnTheHostedRelay() async throws {
        let (phone, row3) = try await phoneWithASkipToAhead(
            route: .hostedRelay(macDeviceID: "mac-acme"), refusal: .unreachable)
        let control = try XCTUnwrap(try phone.store.queuedControls().first)

        phone.advance(by: 13 * day)
        await phone.inner.refuseNext(.unreachable, count: 1)
        _ = try await phone.outbox.flush()
        XCTAssertEqual(try phone.store.queuedControls().count, 1, "kept inside the relay's TTL")

        phone.advance(by: day + 1)
        _ = try await phone.outbox.flush()

        XCTAssertTrue(try phone.store.queuedControls().isEmpty, "dropped")
        let saves = await saves(phone)
        XCTAssertEqual(saves.filter { $0.names == [control.wireName] }.count, 2, "never written after the TTL")
        let controls = try await writtenControls(phone)
        XCTAssertTrue(controls.isEmpty)
        XCTAssertEqual(try row(phone, row3)?.delivery, .sent)
    }

    // MARK: - 24 h without an answer

    func testAQueuedRowOlderThan24HoursIsNotDelivered() async throws {
        let phone = try await makePhone()
        let old = try await insert(phone)
        let young = try await insert(phone, createdAt: base.addingTimeInterval(2 * 3600))
        phone.advance(by: day + 1)

        let swept = try await phone.outbox.sweepSilentPending()

        XCTAssertEqual(swept, [old.id])
        let listed = try XCTUnwrap(pending(phone, old.id))
        XCTAssertEqual(listed.delivery, .undelivered)
        XCTAssertEqual(listed.undeliveredReason, .noAnswer)
        XCTAssertEqual(listed.errorMessage, "No answer from your Mac for 24 hours.")
        XCTAssertEqual(try row(phone, young.id)?.delivery, .queued)
        let calls = await phone.recorder.calls
        XCTAssertTrue(calls.isEmpty, "a never-written row has nothing to withdraw")
    }

    func testASentRowOlderThan24HoursIsWithdrawnThenListed() async throws {
        let phone = try await makePhone()
        let one = try await insert(phone)
        _ = try await phone.outbox.flush()
        let stored = try XCTUnwrap(row(phone, one.id))
        phone.advance(by: day + 1)

        let swept = try await phone.outbox.sweepSilentPending()

        XCTAssertEqual(swept, [one.id])
        let deletes = await phone.recorder.conditionalDeletes
        XCTAssertEqual(deletes.map(\.names), [[stored.wireName]])
        XCTAssertEqual(deletes.map(\.expects), [[.seq(try XCTUnwrap(stored.recordSeq))]])
        let left = try await current(phone, stored.wireName)
        XCTAssertNil(left, "withdrawn")
        XCTAssertEqual(try pending(phone, one.id)?.undeliveredReason, .noAnswer)
    }

    /// A chat send's give-up (iPhone chat spec §6.3): a row never written goes at once; a written one goes while its
    /// record is still the phone's; one the hub answered stays to be settled by its echo.
    func testWithdrawingOneActionTakesItBackOnlyWhileTheHubCannotHaveIt() async throws {
        let phone = try await makePhone()
        let queued = try await insert(phone)
        let unwritten = try await phone.outbox.withdraw(actionID: queued.id)
        XCTAssertEqual(unwritten, .withdrawn)
        XCTAssertNil(try pending(phone, queued.id), "the overlay row goes with it")

        let sent = try await insert(phone)
        _ = try await phone.outbox.flush()
        let wireName = try XCTUnwrap(row(phone, sent.id)).wireName
        let written = try await phone.outbox.withdraw(actionID: sent.id)
        XCTAssertEqual(written, .withdrawn)
        let stored = try await current(phone, wireName)
        XCTAssertNil(stored, "its record is deleted")

        let answered = try await insert(phone)
        _ = try await phone.outbox.flush()
        try await hubWrites(phone, echo(answered.id, seq: answered.seq, status: .received))
        let late = try await phone.outbox.withdraw(actionID: answered.id)
        XCTAssertEqual(late, .onItsWay, "the hub took it: its echo settles it")
        XCTAssertNotNil(try pending(phone, answered.id))
        let gone = try await phone.outbox.withdraw(actionID: "unknown")
        XCTAssertEqual(gone, .notWaiting)
    }

    func testAWithdrawalThatMeetsAnEchoSettlesInstead() async throws {
        let phone = try await makePhone()
        let one = try await insert(phone)
        _ = try await phone.outbox.flush()
        try await hubWrites(phone, echo(one.id, seq: 1, status: .failed, message: "late"))
        phone.advance(by: day + 1)

        let swept = try await phone.outbox.sweepSilentPending()

        XCTAssertTrue(swept.isEmpty)
        let settled = try XCTUnwrap(pending(phone, one.id))
        XCTAssertEqual(settled.delivery, .settled)
        XCTAssertEqual(settled.errorMessage, "late")
        let left = try await current(phone, try wire(phone, 1))
        XCTAssertNotNil(left, "the hub's echo stays")
    }

    func testUndeliveredRowsCarryWhyTheyWereListed() async throws {
        let phone = try await makePhone()
        let one = try await insert(phone)
        let two = try await insert(phone)
        await phone.inner.refuseNext(.permanent(code: "zoneNotFound"), count: 1)
        _ = try await phone.outbox.flush()
        phone.advance(by: day + 1)
        _ = try await phone.outbox.sweepSilentPending()
        let three = try await insert(phone, createdAt: phone.clock.withLock { $0 })
        _ = try await phone.outbox.flush()
        XCTAssertEqual(try pending(phone, one.id)?.undeliveredReason, .refused)
        XCTAssertEqual(try pending(phone, two.id)?.undeliveredReason, .noAnswer)

        try await phone.outbox.resendFrom(1)

        XCTAssertEqual(try pending(phone, one.id)?.undeliveredReason, .refused, "keeps its first reason")
        XCTAssertEqual(try pending(phone, two.id)?.undeliveredReason, .noAnswer, "keeps its first reason")
        XCTAssertEqual(try pending(phone, three.id)?.delivery, .sent, "resent, never listed")
        XCTAssertNil(try pending(phone, three.id)?.undeliveredReason)
        let controls = try await writtenControls(phone)
        XCTAssertEqual(controls.map(\.seq), [3])
    }

    func testAWithdrawalNeverOverlapsAFlush() async throws {
        let phone = try await makePhone()
        let one = try await insert(phone)
        _ = try await phone.outbox.flush()
        phone.advance(by: day + 1)
        let two = try await insert(phone, createdAt: phone.clock.withLock { $0 })
        let gate = await phone.inner.suspendNextSave()
        let outbox = phone.outbox
        let flush = Task { try await outbox.flush() }
        await gate.waitUntilReached()
        let sweep = Task { try await outbox.sweepSilentPending() }
        try await settle(phone)

        let during = await phone.recorder.events
        XCTAssertEqual(during, ["save", "saved", "save"], "no withdrawal while the flush runs")
        gate.open()
        _ = try await flush.value
        let swept = try await sweep.value

        XCTAssertEqual(swept, [one.id])
        let events = await phone.recorder.events
        XCTAssertEqual(events, ["save", "saved", "save", "saved", "delete"])
        XCTAssertEqual(try row(phone, two.id)?.delivery, .sent)
    }

    /// One `kind` action a day after the hub answered it with `answer` and nothing more, swept.
    private func sweptAfterAnswer(
        _ kind: ActionKind, _ status: ActionStatus, result: [String: JSONValue]? = nil
    ) async throws -> (phone: Phone, id: String, swept: [String]) {
        let phone = try await makePhone()
        let one = try await insert(phone, kind: kind)
        _ = try await phone.outbox.flush()
        var answer = echo(one.id, seq: 1, status: status)
        answer.result = result
        try await hubWrites(phone, answer)
        phone.advance(by: day + 1)
        let swept = try await phone.outbox.sweepSilentPending()
        let record = try await current(phone, try wire(phone, 1))
        XCTAssertNotNil(record, "the hub's echo stays")
        return (phone, one.id, swept)
    }

    /// #3675: a start the hub answered and never finished is listed after 24 h, with the session it named. Any other
    /// kind waits for its final echo.
    func testAnAnsweredWatchmanStartWithoutAFinalEchoIsListedAfter24Hours() async throws {
        for (status, result) in [(ActionStatus.held, ["session_id": JSONValue.integer(12)]), (.received, nil)] {
            let start = try await sweptAfterAnswer(.watchmanStart, status, result: result)
            XCTAssertEqual(start.swept, [start.id])
            let listed = try XCTUnwrap(pending(start.phone, start.id))
            XCTAssertEqual(listed.delivery, .undelivered)
            XCTAssertEqual(listed.undeliveredReason, .noAnswer)
            XCTAssertEqual(listed.result, result)
            XCTAssertTrue(listed.hubAnswered)
            let again = try await start.phone.outbox.sweepSilentPending()
            XCTAssertTrue(again.isEmpty, "listed once")

            let other = try await sweptAfterAnswer(.sessionStart, status, result: result)
            XCTAssertTrue(other.swept.isEmpty)
            XCTAssertEqual(try pending(other.phone, other.id)?.state, .pending)
            XCTAssertEqual(try pending(other.phone, other.id)?.delivery, .sent)
        }
    }

    /// The final echo wins over the listing: `applied` takes the row away, `failed` gives it the hub's answer.
    func testALateFinalEchoWinsOverAListedWatchmanStart() async throws {
        let applied = try await sweptAfterAnswer(.watchmanStart, .held, result: ["session_id": .integer(12)])
        try await applied.phone.outbox.applyEcho(echo(applied.id, seq: 1, status: .applied))
        XCTAssertNil(try pending(applied.phone, applied.id))

        let failed = try await sweptAfterAnswer(.watchmanStart, .held, result: ["session_id": .integer(12)])
        var final = echo(failed.id, seq: 1, status: .failed, reason: .conflict, message: "The goal changed")
        final.result = ["session_id": .integer(12), "code": .string("stale")]
        try await failed.phone.outbox.applyEcho(final)
        let row = try XCTUnwrap(pending(failed.phone, failed.id))
        XCTAssertEqual(row.delivery, .settled)
        XCTAssertNil(row.undeliveredReason)
        XCTAssertEqual(row.errorMessage, "The goal changed")
        XCTAssertEqual(row.result, final.result)
    }

    /// The sent row may carry the echo's own version (the first save's reply was lost): the sweep sends no delete for a
    /// start the hub answered, or it would take the hub's echo away.
    func testTheSweepSendsNoDeleteForAnAnsweredWatchmanStart() async throws {
        let phone = try await makePhone()
        let one = try await insert(phone, kind: .watchmanStart)
        _ = try await phone.outbox.flush()
        let received = echo(one.id, seq: 1, status: .received)
        try await hubWrites(phone, received)
        try await phone.outbox.applyEcho(received)
        let written = try await current(phone, try wire(phone, 1))
        try phone.store.markRewritten(actionID: one.id, recordSeq: XCTUnwrap(written?.recordSeq), at: base)
        phone.advance(by: day + 1)

        let swept = try await phone.outbox.sweepSilentPending()

        XCTAssertEqual(swept, [one.id])
        let deletes = await phone.recorder.conditionalDeletes
        XCTAssertTrue(deletes.isEmpty)
        let kept = try await current(phone, try wire(phone, 1))
        XCTAssertNotNil(kept, "the hub's echo stays")
    }

    /// The phone may be locked when the sweep runs: it opens no row, whatever its kind.
    func testTheSweepListsUnderALockedKeychain() async throws {
        let phone = try await makePhone()
        let start = try await insert(phone, kind: .watchmanStart)
        _ = try await phone.outbox.flush()
        try await phone.outbox.applyEcho(echo(start.id, seq: 1, status: .received))
        let neverWritten = try await insert(phone)
        phone.advance(by: day + 1)
        phone.keys.isLocked = true

        let swept = try await phone.outbox.sweepSilentPending()

        XCTAssertEqual(swept, [start.id, neverWritten.id])
        phone.keys.isLocked = false
        XCTAssertEqual(try pending(phone, neverWritten.id)?.undeliveredReason, .noAnswer)
    }

    /// A start nobody answered whose delete is refused may still be read by the hub: it waits for the next sweep.
    func testAnUnansweredWatchmanStartIsNotListedOnARefusedDelete() async throws {
        let phone = try await makePhone()
        let one = try await insert(phone, kind: .watchmanStart)
        _ = try await phone.outbox.flush()
        phone.advance(by: day + 1)
        await phone.inner.refuseNext(.transient(code: "busy"), count: 1)

        let refused = try await phone.outbox.sweepSilentPending()

        XCTAssertTrue(refused.isEmpty)
        XCTAssertEqual(try pending(phone, one.id)?.delivery, .sent)
        let next = try await phone.outbox.sweepSilentPending()
        XCTAssertEqual(next, [one.id])
    }

    // MARK: - Retry and Dismiss

    /// #3675: Retry never starts a second session: refused while one runs or may run.
    func testRetryOfAWatchmanStartIsRefusedOnceTheHubHadIt() async throws {
        func assertRefused(_ phone: Phone, _ id: String, line: UInt = #line) async throws {
            do {
                _ = try await phone.outbox.retry(id: id)
                XCTFail("a session may run", line: line)
            } catch ActionOutboxError.notRetryable {
                // expected
            }
            XCTAssertEqual(try phone.store.pendingActions().map(\.id), [id], "nothing queued", line: line)
        }
        let answers: [(ActionStatus, ActionReason?, [String: JSONValue]?)] = [
            (.held, nil, ["session_id": .integer(12)]), (.received, nil, nil),
            (.failed, .conflict, ["session_id": .integer(12)]), (.failed, .outcomeUnknown, nil)
        ]
        for (status, reason, result) in answers {
            let phone = try await makePhone()
            let one = try await insert(phone, kind: .watchmanStart)
            _ = try await phone.outbox.flush()
            phone.advance(by: day + 1)
            _ = try await phone.outbox.sweepSilentPending()
            XCTAssertEqual(try pending(phone, one.id)?.delivery, .undelivered)
            var late = echo(one.id, seq: 1, status: status, reason: reason)
            late.result = result
            try await phone.outbox.applyEcho(late)
            try await assertRefused(phone, one.id)
        }
        let listed = try await sweptAfterAnswer(.watchmanStart, .received)
        XCTAssertEqual(listed.swept, [listed.id])
        try await assertRefused(listed.phone, listed.id)
    }

    /// The hub took the start and then refused it before the launch: nothing runs, so Retry starts it.
    func testRetryOfAWatchmanStartTheHubRefusedQueuesItAgain() async throws {
        let phone = try await makePhone()
        let one = try await insert(phone, kind: .watchmanStart, params: ["goal": .string("G")])
        _ = try await phone.outbox.flush()
        try await phone.outbox.applyEcho(echo(one.id, seq: 1, status: .received))
        try await phone.outbox.applyEcho(echo(one.id, seq: 1, status: .failed, reason: .conflict, message: "No Claude"))
        XCTAssertEqual(try pending(phone, one.id)?.hubAnswered, true)

        let retried = try await phone.outbox.retry(id: one.id)

        XCTAssertNil(try pending(phone, one.id))
        XCTAssertEqual(try pending(phone, try XCTUnwrap(retried))?.action.params, ["goal": .string("G")])
    }

    /// The hub's answer lands while Retry seals the new start: nothing goes in, and the old row stays with the answer.
    /// The outbox's clock is read between Retry's check and the insert, so the answer lands there.
    func testAnAnswerWhileAWatchmanStartIsRetriedStopsTheRetry() async throws {
        let answers: [@Sendable (ReplicaStore, String, Date) throws -> Void] = [
            { try $0.markAnswered(actionID: $1, status: .held, reason: nil, result: ["session_id": .integer(12)], at: $2) },
            { store, id, _ in try store.dismissAction(id: id) }
        ]
        for (index, answer) in answers.enumerated() {
            let phone = try await makePhone()
            let one = try await insert(phone, kind: .watchmanStart)
            _ = try await phone.outbox.flush()
            phone.advance(by: day + 1)
            _ = try await phone.outbox.sweepSilentPending()
            let (store, date) = (phone.store, base)
            let landed = OSAllocatedUnfairLock(initialState: false)
            let outbox = ActionOutbox(transport: phone.secure, store: store, deviceID: device, route: .cloudKit(.private)) {
                let isFirst = landed.withLock { done in
                    defer { done = true }
                    return !done
                }
                if isFirst {
                    do { try answer(store, one.id, date) } catch { XCTFail("\(error)") }
                }
                return date
            }
            await outbox.setHubID(hubID)
            do {
                _ = try await outbox.retry(id: one.id)
                XCTFail("a session may run")
            } catch ActionOutboxError.notRetryable {
                // expected
            }
            XCTAssertTrue(landed.withLock { $0 })
            // An applied echo takes the old row away; it must not bring a second start.
            XCTAssertEqual(try store.pendingActions().map(\.id), index == 0 ? [one.id] : [])
            XCTAssertEqual(try store.nextActionSeq(), 2, "the seq was not drawn")
        }
    }

    /// The legacy path sends before it inserts: whatever lands during the save, a start that went out has its row.
    func testALegacyRetryOfAWatchmanStartKeepsTheRowOfWhatItSent() async throws {
        let phone = try await makePhone(ordered: false)
        let id = try await phone.outbox.enqueue(kind: .watchmanStart, entityRecordName: "target-42")
        phone.advance(by: day + 1)
        let swept = try await phone.outbox.sweepSilentPending()
        XCTAssertEqual(swept, [id])
        var late = echo(id, seq: 1, status: .applied)
        late.actionSeq = nil
        let (outbox, applied) = (phone.outbox, late)
        await phone.recorder.beforePlainSave { try await outbox.applyEcho(applied) }

        let retried = try await phone.outbox.retry(id: id)

        XCTAssertEqual(try phone.store.pendingActions().map(\.id), [try XCTUnwrap(retried)])
    }

    func testRetryOfAWatchmanStartNobodyAnsweredQueuesItAgain() async throws {
        let phone = try await makePhone()
        let one = try await insert(phone, kind: .watchmanStart, params: ["goal": .string("G")])
        _ = try await phone.outbox.flush()
        phone.advance(by: day + 1)
        _ = try await phone.outbox.sweepSilentPending()

        let retried = try await phone.outbox.retry(id: one.id)

        XCTAssertNil(try pending(phone, one.id))
        let fresh = try XCTUnwrap(pending(phone, try XCTUnwrap(retried)))
        XCTAssertEqual(fresh.action.kind, .watchmanStart)
        XCTAssertEqual(fresh.action.params, ["goal": .string("G")])
    }

    func testRetryGoesToTheEndOfTheQueue() async throws {
        let phone = try await makePhone()
        let one = try await insert(phone, params: ["note": .string("hi")])
        let two = try await insert(phone)
        await phone.inner.refuseNext(.permanent(code: "zoneNotFound"), count: 1)
        _ = try await phone.outbox.flush()

        do {
            _ = try await phone.outbox.retry(id: two.id)
            XCTFail("a row on its way cannot be retried")
        } catch ActionOutboxError.notRetryable {
            // expected
        }
        let retriedID = try await phone.outbox.retry(id: one.id)
        let retried = try XCTUnwrap(retriedID)
        _ = try await phone.outbox.flush()

        XCTAssertNotEqual(retried, one.id)
        XCTAssertNil(try pending(phone, one.id), "the old row goes")
        let fresh = try XCTUnwrap(pending(phone, retried))
        XCTAssertEqual(fresh.actionSeq, 3)
        XCTAssertEqual(fresh.action.kind, .targetDone)
        XCTAssertEqual(fresh.entityRecordName, "target-42")
        XCTAssertEqual(fresh.action.params, ["note": .string("hi")])
        XCTAssertEqual(fresh.delivery, .sent)
        let saves = await saves(phone)
        XCTAssertEqual(saves.last?.names, [try wire(phone, 3)])
    }

    /// Retry pressed on one row from two screens at once: one new action, the second press does nothing.
    func testTwoRetriesOfOneRowEnqueueOnce() async throws {
        let phone = try await makePhone()
        let one = try await insert(phone)
        await phone.inner.refuseNext(.permanent(code: "zoneNotFound"), count: 1)
        _ = try await phone.outbox.flush()

        // The first Retry is held right after it claims the row, so the second one runs while it is in progress.
        let gate = SaveGate()
        await phone.outbox.setRetryClaimedHook { await gate.arrive() }
        let outbox = phone.outbox
        let first = Task { try await outbox.retry(id: one.id) }
        await gate.waitUntilReached()
        await phone.outbox.setRetryClaimedHook(nil)
        let second = try await phone.outbox.retry(id: one.id)
        gate.open()
        let retried = try await [first.value, second].compactMap { $0 }

        XCTAssertEqual(retried.count, 1, "the second Retry is a no-op")
        XCTAssertNil(try pending(phone, one.id))
        XCTAssertEqual(try phone.store.pendingActions().map(\.id), retried)
    }

    func testDismissAllNeverResends() async throws {
        let phone = try await makePhone()
        try await insert(phone)
        try await insert(phone)
        await phone.inner.refuseNext(.permanent(code: "zoneNotFound"), count: 2)
        _ = try await phone.outbox.flush()

        let dismissed = try await phone.outbox.dismissAllUndelivered()
        XCTAssertEqual(dismissed, 2)
        try await phone.outbox.resendFrom(1)

        let saves = await saves(phone)
        XCTAssertEqual(saves.count, 3, "two refused writes, then the control alone")
        let controls = try await writtenControls(phone)
        XCTAssertEqual(controls.map(\.seq), [3])
    }

    // MARK: - Epoch keys (relay client Phase 3, Task 6)

    /// The phone's keybox moves to `epoch` (its keys join the stored ones, as the link flow's merge does).
    private func raiseEpoch(_ phone: Phone, to epoch: UInt32) throws {
        var link = try XCTUnwrap(try phone.keys.hubLink(hubID))
        link.epochs.append(EpochKeys(
            epoch: epoch, dataKey: Data(repeating: UInt8(epoch), count: 32), alertKey: Data(repeating: UInt8(epoch), count: 32)))
        try phone.keys.saveHubLink(link)
        XCTAssertEqual(try phone.secure.currentEpoch(), epoch)
    }

    private func epochAcks(_ phone: Phone) async throws -> [UInt32?] {
        try await writtenControls(phone).filter { $0.kind == .epochAck }.map(\.epoch)
    }

    private func envelopeHeader(_ data: Data) throws -> EnvelopeHeader {
        try Envelope.parse(data).header
    }

    func testEpochAckIsQueuedOncePerRaise() async throws {
        let phone = try await makePhone()
        try raiseEpoch(phone, to: 2)

        let first = try await phone.outbox.enqueueEpochAck(epoch: 2, nextKX: nil)
        let second = try await phone.outbox.enqueueEpochAck(epoch: 2, nextKX: nil)
        _ = try await phone.outbox.flush()

        XCTAssertTrue(first)
        XCTAssertFalse(second, "the same raise is acknowledged once")
        let acks = try await epochAcks(phone)
        XCTAssertEqual(acks, [2])
        let controls = try await writtenControls(phone)
        let control = try XCTUnwrap(controls.first)
        XCTAssertEqual(control.deviceID, device)
        XCTAssertEqual(control.hubID, hubID)
        XCTAssertTrue(try phone.store.queuedControls().isEmpty)

        try raiseEpoch(phone, to: 3)
        let third = try await phone.outbox.enqueueEpochAck(epoch: 3, nextKX: nil)
        _ = try await phone.outbox.flush()
        XCTAssertTrue(third)
        let both = try await epochAcks(phone)
        XCTAssertEqual(both.sorted { ($0 ?? 0) < ($1 ?? 0) }, [2, 3])
    }

    func testEpochAckNeverGoesDown() async throws {
        let phone = try await makePhone()
        try raiseEpoch(phone, to: 3)
        _ = try await phone.outbox.enqueueEpochAck(epoch: 3, nextKX: nil)
        _ = try await phone.outbox.flush()
        let lower = try await phone.outbox.enqueueEpochAck(epoch: 2, nextKX: nil)
        XCTAssertFalse(lower)
        XCTAssertTrue(try phone.store.queuedControls().isEmpty, "a lower epoch is never queued")

        // An unsent ack for a lower epoch is replaced by the newer one.
        await phone.inner.refuseNext(.unreachable, count: 1)
        try raiseEpoch(phone, to: 4)
        _ = try await phone.outbox.enqueueEpochAck(epoch: 4, nextKX: nil)
        await phone.outbox.drain()
        XCTAssertEqual(try phone.store.queuedControls().map(\.kind), [.epochAck], "the ack for 4 waits, refused")
        try raiseEpoch(phone, to: 5)
        _ = try await phone.outbox.enqueueEpochAck(epoch: 5, nextKX: nil)
        await phone.outbox.drain()
        _ = try await phone.outbox.flush()
        let acks = try await epochAcks(phone)
        XCTAssertEqual(acks.sorted { ($0 ?? 0) < ($1 ?? 0) }, [3, 5])
    }

    func testNoEpochAckToALegacyHub() async throws {
        let phone = try await makePhone(ordered: false)
        try raiseEpoch(phone, to: 2)
        let queued = try await phone.outbox.enqueueEpochAck(epoch: 2, nextKX: nil)
        _ = try await phone.outbox.flush()
        XCTAssertFalse(queued)
        XCTAssertTrue(try phone.store.queuedControls().isEmpty)
        let calls = await phone.recorder.calls
        XCTAssertTrue(calls.isEmpty)
    }

    /// Sim rule 14: `resend_from(1)` after the phone moved to epoch 2 reseals rows 1–2 (epoch 1) under epoch 2 and
    /// overwrites their records; row 3, already in epoch 2, is resent byte for byte.
    func testResendFromResealsOnlyOlderEpochRows() async throws {
        let phone = try await makePhone()
        let one = try await insert(phone)
        let two = try await insert(phone)
        _ = try await phone.outbox.flush()
        let oldOne = try XCTUnwrap(try row(phone, one.id))
        let oldTwo = try XCTUnwrap(try row(phone, two.id))
        try raiseEpoch(phone, to: 2)
        let three = try await insert(phone)
        _ = try await phone.outbox.flush()
        let oldThree = try XCTUnwrap(try row(phone, three.id))
        XCTAssertEqual([oldOne.epoch, oldTwo.epoch, oldThree.epoch], [1, 1, 2])

        try await phone.outbox.resendFrom(1)

        for (old, id) in [(oldOne, one.id), (oldTwo, two.id)] {
            let resealed = try XCTUnwrap(try row(phone, id))
            XCTAssertEqual(resealed.epoch, 2)
            XCTAssertNotEqual(resealed.envelope, old.envelope)
            XCTAssertEqual(try envelopeHeader(resealed.envelope).epoch, 2)
            XCTAssertEqual(resealed.wireName, old.wireName)
            XCTAssertEqual(resealed.delivery, .sent)
            let onWire = try await current(phone, old.wireName)
            XCTAssertEqual(onWire?.payload, resealed.envelope, "the record is overwritten")
        }
        let resent = try XCTUnwrap(try row(phone, three.id))
        XCTAssertEqual(resent.envelope, oldThree.envelope, "the current epoch's row keeps its bytes")
        let saves = await saves(phone)
        XCTAssertEqual(saves.dropFirst(3).map(\.names), [[oldOne.wireName], [oldTwo.wireName], [oldThree.wireName]])
        XCTAssertEqual(
            saves.dropFirst(3).map(\.expects),
            [[.seq(try XCTUnwrap(oldOne.recordSeq))], [.seq(try XCTUnwrap(oldTwo.recordSeq))],
             [.seq(try XCTUnwrap(oldThree.recordSeq))]],
            "each overwrite goes under the version of its last write")
    }

    func testAResealKeepsTheActionSeq() async throws {
        let phone = try await makePhone()
        let one = try await insert(phone)
        _ = try await phone.outbox.flush()
        let old = try XCTUnwrap(try row(phone, one.id))
        try raiseEpoch(phone, to: 2)

        try await phone.outbox.resendFrom(1)

        let resealed = try XCTUnwrap(try row(phone, one.id))
        XCTAssertEqual(resealed.actionSeq, old.actionSeq)
        XCTAssertGreaterThan(try envelopeHeader(resealed.envelope).seq, try envelopeHeader(old.envelope).seq, "a fresh envelope seq")
        let opened = try await phone.secure.changes(in: .relay, since: nil).changed
            .first { $0.kind == RelayRecordKind.action.rawValue }
        let action = try RelayCoder.makeDecoder().decode(ActionRequestPayload.self, from: try XCTUnwrap(opened).payload)
        XCTAssertEqual(action.id, one.id)
        XCTAssertEqual(action.actionSeq, one.seq)
        XCTAssertEqual(opened?.sealed?.epoch, 2)
    }

    /// A row of an older epoch whose stored envelope does not open cannot be resealed: listed as Not delivered.
    func testAnUnopenableOldRowIsNotDelivered() async throws {
        let phone = try await makePhone()
        let seq = try phone.store.nextActionSeq()
        let action = ActionRequestPayload(
            id: UUID().uuidString, kind: .targetDone, entityID: "42", createdAt: base, deviceID: device, hubID: hubID)
        let sealed = try await phone.secure.seal(try CloudRecordFactory.orderedRecord(
            for: action, actionSeq: seq, deviceID: TestE2E.deviceID, modifiedAt: base))
        var corrupt = sealed.payload
        corrupt[corrupt.count - 1] ^= 0xFF
        let broken = CloudRecord(
            recordName: sealed.recordName, zone: .relay, kind: sealed.kind, modifiedAt: base, payload: corrupt)
        XCTAssertTrue(try phone.store.insertOrderedAction(
            action, entityRecordName: "target-42", sealed: broken, epoch: 1, seq: seq))
        let good = try await insert(phone)
        try raiseEpoch(phone, to: 2)

        try await phone.outbox.resendFrom(1)

        // The overlay cannot open its envelope either, so the row is read from the outbox and the table.
        XCTAssertEqual(try row(phone, action.id)?.delivery, .undelivered)
        let reason = try await phone.store.reader.read { db in
            try String.fetchOne(
                db, sql: "SELECT undelivered_reason FROM pending_actions WHERE action_id = ?", arguments: [action.id])
        }
        XCTAssertEqual(reason, UndeliveredReason.refused.rawValue)
        let resealed = try XCTUnwrap(try row(phone, good.id))
        XCTAssertEqual(resealed.epoch, 2)
        XCTAssertEqual(resealed.delivery, .sent, "the rows after it go on")
        let skips = try await writtenControls(phone).filter { $0.kind == .skipTo }.map(\.seq)
        XCTAssertEqual(skips, [2], "the order skips the row listed as Not delivered")
    }

    // MARK: - The offer on epoch_ack and keys past retention (relay client Phase 5, Task 8)

    private func ackOffers(_ phone: Phone) async throws -> [String?] {
        try await writtenControls(phone).filter { $0.kind == .epochAck }.map(\.nextKX)
    }

    private func offer(_ byte: UInt8) -> Data {
        Data(repeating: byte, count: 32)
    }

    func testTheSameEpochWithANewOfferIsDue() async throws {
        let phone = try await makePhone()
        try raiseEpoch(phone, to: 2)
        let queued1 = try await phone.outbox.enqueueEpochAck(epoch: 2, nextKX: nil)
        XCTAssertTrue(queued1)
        XCTAssertTrue(try phone.store.epochAckDue(2, nextKX: offer(1)), "an offer this epoch's ack has not carried")

        let queued2 = try await phone.outbox.enqueueEpochAck(epoch: 2, nextKX: offer(1))
        XCTAssertTrue(queued2)
        XCTAssertTrue(try phone.store.epochAckDue(2, nextKX: offer(2)))
        let queued3 = try await phone.outbox.enqueueEpochAck(epoch: 2, nextKX: offer(2))
        XCTAssertTrue(queued3)
        await phone.outbox.drain()
        _ = try await phone.outbox.flush()

        let acks = try await writtenControls(phone).filter { $0.kind == .epochAck }
        XCTAssertEqual(acks.map(\.epoch), [2, 2, 2])
        XCTAssertEqual(
            Set(acks.map(\.nextKX)), [nil, WireBytes.base64URL(offer(1)), WireBytes.base64URL(offer(2))],
            "one ack per offer inside the same epoch")
    }

    func testTheSameEpochSameOfferIsNotDue() async throws {
        let phone = try await makePhone()
        try raiseEpoch(phone, to: 2)
        let queued4 = try await phone.outbox.enqueueEpochAck(epoch: 2, nextKX: offer(1))
        XCTAssertTrue(queued4)

        XCTAssertFalse(try phone.store.epochAckDue(2, nextKX: offer(1)))
        XCTAssertFalse(try phone.store.epochAckDue(2, nextKX: nil), "no offer adds nothing to the same epoch")
        let queued5 = try await phone.outbox.enqueueEpochAck(epoch: 2, nextKX: offer(1))
        XCTAssertFalse(queued5)

        // A keybox dropped the stored pair: the same offer goes once more.
        try await phone.outbox.offerAgain()
        XCTAssertTrue(try phone.store.epochAckDue(2, nextKX: offer(1)))
        let queued6 = try await phone.outbox.enqueueEpochAck(epoch: 2, nextKX: offer(1))
        XCTAssertTrue(queued6)
        let queued7 = try await phone.outbox.enqueueEpochAck(epoch: 2, nextKX: offer(1))
        XCTAssertFalse(queued7, "once")
    }

    func testALowerEpochIsNeverDue() async throws {
        let phone = try await makePhone()
        try raiseEpoch(phone, to: 3)
        let queued8 = try await phone.outbox.enqueueEpochAck(epoch: 3, nextKX: offer(1))
        XCTAssertTrue(queued8)

        XCTAssertFalse(try phone.store.epochAckDue(2, nextKX: offer(2)))
        XCTAssertFalse(try phone.store.epochAckDue(2, nextKX: nil))
        try await phone.outbox.offerAgain()
        let queued9 = try await phone.outbox.enqueueEpochAck(epoch: 2, nextKX: offer(1))
        XCTAssertFalse(queued9)
        XCTAssertTrue(try phone.store.queuedControls().isEmpty)
        let acked = try await epochAcks(phone)
        XCTAssertEqual(acked, [3], "only the ack for 3")
    }

    func testAnUnsentAckIsReplacedKeepingTheNewestOffer() async throws {
        let phone = try await makePhone()
        await phone.inner.refuseNext(.unreachable, count: 1)
        try raiseEpoch(phone, to: 2)
        _ = try await phone.outbox.enqueueEpochAck(epoch: 2, nextKX: offer(1))
        await phone.outbox.drain()
        XCTAssertEqual(try phone.store.queuedControls().map(\.kind), [.epochAck], "the ack for 2 waits, refused")

        try raiseEpoch(phone, to: 3)
        _ = try await phone.outbox.enqueueEpochAck(epoch: 3, nextKX: offer(2))
        await phone.outbox.drain()
        _ = try await phone.outbox.flush()

        let acks = try await writtenControls(phone).filter { $0.kind == .epochAck }
        XCTAssertEqual(acks.map(\.epoch), [3])
        XCTAssertEqual(acks.map(\.nextKX), [WireBytes.base64URL(offer(2))])
        XCTAssertTrue(try phone.store.queuedControls().isEmpty)
    }

    /// F8: the ack carrying the offer is lost (purged, never read). The hub keeps sealing to the old offer, and the
    /// next raise's ack carries the same offer again, with no new record.
    func testALostAckResendsTheOfferAtTheNextRaise() async throws {
        let phone = try await makePhone()
        let offered = try EphemeralLink.make(phone.keys, epochs: [2])
        _ = try await phone.outbox.enqueueEpochAck(epoch: 2, nextKX: offered.publicKey)
        _ = try await phone.outbox.flush()
        // The relay's TTL purges it unread.
        let written = try await phone.inner.changes(in: .relay, since: nil).changed.map(\.recordName)
        try await phone.inner.delete(recordNames: written, in: .relay)

        try EphemeralLink.add(phone.keys, epoch: 3)
        let queued10 = try await phone.outbox.enqueueEpochAck(epoch: 3, nextKX: offered.publicKey)
        XCTAssertTrue(queued10)
        _ = try await phone.outbox.flush()

        let acks = try await writtenControls(phone).filter { $0.kind == .epochAck }
        XCTAssertEqual(acks.map(\.epoch), [3])
        XCTAssertEqual(acks.map(\.nextKX), [WireBytes.base64URL(offered.publicKey)], "the same offer, carried again")
        XCTAssertEqual(try phone.keys.hubLink(hubID)?.offeredKX, offered, "the offer is still held")
    }

    /// A hub that never consumes the offer (it predates the hub half, or never rotates with it) sends static
    /// keyboxes: the phone keeps its offer, holds no pair and reads every epoch's echoes under the static keys.
    func testAHubThatNeverConsumesStaysStatic() async throws {
        let phone = try await makePhone()
        let offered = try EphemeralLink.make(phone.keys, epochs: [1])
        for epoch: UInt32 in [2, 3] {
            let keys = KeyboxKeys(
                epoch: epoch, dataKey: WireBytes.base64URL(Data(repeating: 1, count: 32)),
                alertKey: WireBytes.base64URL(Data(repeating: 2, count: 32)),
                metaKey: WireBytes.base64URL(TestE2E.metaKey.withUnsafeBytes { Data($0) }))
            _ = try phone.keys.updateHubLink(hubID) { link in
                try link.merging(
                    // Real time: the store keeps epochs superseded within the last 7 days of the clock.
                    keys, identity: TestE2E.deviceIdentity, hubID: TestE2E.hubID, deviceID: TestE2E.deviceID, now: Date()
                ).keys
            }
            let queued11 = try await phone.outbox.enqueueEpochAck(epoch: epoch, nextKX: offered.publicKey)
            XCTAssertTrue(queued11)
            _ = try await phone.outbox.flush()
            let id = try await insert(phone)
            _ = try await phone.outbox.flush()
            let hub = TestE2E.hub(epoch: epoch)
            try await TestE2E.hubTransport(hub, inner: phone.inner).save([CloudRecordFactory.orderedRecord(
                for: echo(id.id, seq: id.seq, status: .applied), actionSeq: id.seq, deviceID: TestE2E.deviceID, modifiedAt: base)])
            let opened = try await phone.secure.changes(in: .relay, since: nil).changed
            let applied = opened.first { $0.sealed?.envelopeClass == .relayToPhone && $0.recordName.hasSuffix("-\(id.seq)") }
            XCTAssertEqual(applied?.sealed?.epoch, epoch, "the static echo of epoch \(epoch) opens")
        }
        let link = try XCTUnwrap(phone.keys.hubLink(hubID))
        XCTAssertEqual(link.offeredKX, offered)
        XCTAssertNil(link.currentKX)
        XCTAssertTrue(link.epochs.allSatisfy { $0.relayKeys == nil })
        let ackedOffers = try await ackOffers(phone)
        XCTAssertEqual(ackedOffers, Array(repeating: WireBytes.base64URL(offered.publicKey), count: 2))
    }

    /// F7: a row sealed in an epoch whose keys the phone no longer holds cannot be resealed (`reseal` is nil): Not
    /// delivered, and the order skips it.
    func testAnOutboxRowPastItsKeyIsNotDelivered() async throws {
        let phone = try await makePhone()
        let old = try await insert(phone)
        _ = try await phone.outbox.flush()
        let stored = try XCTUnwrap(try row(phone, old.id))
        try EphemeralLink.make(phone.keys, epochs: [3, 4])

        let resealed = try await phone.secure.reseal(ownEnvelope: stored.envelope, wireName: stored.wireName, modifiedAt: base)
        XCTAssertNil(resealed, "epoch 1's keys are gone")
        let fresh = try await insert(phone)
        try await phone.outbox.resendFrom(1)

        XCTAssertEqual(try row(phone, old.id)?.delivery, .undelivered)
        XCTAssertEqual(try row(phone, fresh.id)?.delivery, .sent)
        let skips = try await writtenControls(phone).filter { $0.kind == .skipTo }.map(\.seq)
        XCTAssertEqual(skips, [2])
    }

    // MARK: - A switch request's reason (relay client Phase 4 Task 5)

    func testASwitchRequestWithoutAReasonHasNoReasonKey() async throws {
        let phone = try await makePhone(route: .hostedRelay(macDeviceID: "mac"))
        let id = try await phone.outbox.enqueueSwitchRequest(target: .cloudKit, id: "REQ-1")
        _ = try await phone.outbox.flush()

        XCTAssertEqual(id, "REQ-1")
        let written = try await writtenControls(phone)
        let control = try XCTUnwrap(written.first { $0.kind == .transportSwitch })
        XCTAssertNil(control.reason)
        let json = try XCTUnwrap(String(bytes: RelayCoder.makeEncoder().encode(control), encoding: .utf8))
        XCTAssertFalse(json.contains("reason"), "absent on the wire, not null")
    }

    func testASwitchRequestCarriesItsReason() async throws {
        let phone = try await makePhone(route: .hostedRelay(macDeviceID: "mac"))
        _ = try await phone.outbox.enqueueSwitchRequest(target: .cloudKit, id: "REQ-2", reason: "entitlement_expired")
        _ = try await phone.outbox.flush()

        let written = try await writtenControls(phone)
        let control = try XCTUnwrap(written.first { $0.kind == .transportSwitch })
        XCTAssertEqual(control.reason, "entitlement_expired")
        XCTAssertEqual(control.target, "cloudkit")
        XCTAssertEqual(control.id, "REQ-2")
    }

    /// An outbox that starts held until its owed actions are listed (#3349) writes nothing; a transport move's hold and
    /// release do not lift it; `releaseListedHold()` does.
    func testAnOutboxHeldUntilListedFlushesNothingUntilReleased() async throws {
        let phone = try await makePhone(heldUntilListed: true)
        _ = try await phone.outbox.enqueue(kind: .targetDone, entityRecordName: "target-1")
        _ = try await phone.outbox.flush()
        await phone.outbox.holdFlushes()
        await phone.outbox.releaseFlushes()
        _ = try await phone.outbox.flush()
        let held = await saves(phone)
        XCTAssertTrue(held.isEmpty, "nothing written while held")

        await phone.outbox.releaseListedHold()
        _ = try await phone.outbox.flush()
        let released = await saves(phone)
        XCTAssertEqual(released.count, 1)
    }

    /// `below` lists only the actions queued before the cutoff (#3349): a later one stays queued.
    func testListingBelowACutoffLeavesLaterActions() async throws {
        let phone = try await makePhone(heldUntilListed: true)
        let early = try await phone.outbox.enqueue(kind: .targetDone, entityRecordName: "target-1")
        let cutoff = try phone.store.nextActionSeq()
        let late = try await phone.outbox.enqueue(kind: .targetDone, entityRecordName: "target-2")

        let listed = try await phone.outbox.listUnechoedAsUndelivered(reason: .refused, below: cutoff)

        XCTAssertEqual(listed, 1)
        XCTAssertEqual(try row(phone, early)?.delivery, .undelivered)
        XCTAssertEqual(try row(phone, late)?.delivery, .queued)
    }

    func testAQueuedSwitchRequestCanBeWithdrawn() async throws {
        let phone = try await makePhone(route: .hostedRelay(macDeviceID: "mac"))
        await phone.outbox.holdFlushes()
        _ = try await phone.outbox.enqueueSwitchRequest(target: .cloudKit, id: "REQ-3")
        XCTAssertEqual(try phone.store.queuedControls().map(\.id), ["REQ-3"])

        try await phone.outbox.withdrawControl(id: "REQ-3")
        XCTAssertTrue(try phone.store.queuedControls().isEmpty)
    }

}

/// Records every call the phone's `SecureTransport` makes, then forwards it to the in-memory transport. `events`
/// marks a conditional save's start ("save") and return ("saved") and each conditional delete ("delete"), so a test
/// can see whether two operations overlapped.
actor RecordingConditionalTransport: ConditionalTransport {
    enum Call: Equatable {
        case plainSave([String])
        case plainDelete([String])
        case save(names: [String], expects: [WriteExpectation])
        case delete(names: [String], expects: [WriteExpectation])
    }

    struct Save: Equatable {
        let names: [String]
        let expects: [WriteExpectation]
    }

    let inner: InMemoryCloudTransport
    private(set) var calls: [Call] = []
    private(set) var events: [String] = []
    private var hooks: [Int: @Sendable () async throws -> Void] = [:]
    private var plainSaveHook: (@Sendable () async throws -> Void)?
    private var saveCount = 0

    init(inner: InMemoryCloudTransport) {
        self.inner = inner
    }

    var conditionalSaves: [Save] {
        calls.compactMap { call in
            if case let .save(names, expects) = call { return Save(names: names, expects: expects) }
            return nil
        }
    }

    var conditionalDeletes: [Save] {
        calls.compactMap { call in
            if case let .delete(names, expects) = call { return Save(names: names, expects: expects) }
            return nil
        }
    }

    /// Runs `hook` just before the conditional save with this zero-based index reaches the in-memory transport.
    func beforeSave(_ index: Int, _ hook: @escaping @Sendable () async throws -> Void) {
        hooks[index] = hook
    }

    /// Runs `hook` once, just before the next plain (legacy) save reaches the in-memory transport.
    func beforePlainSave(_ hook: @escaping @Sendable () async throws -> Void) {
        plainSaveHook = hook
    }

    func save(_ records: [CloudRecord]) async throws {
        calls.append(.plainSave(records.map(\.recordName)))
        if let hook = plainSaveHook {
            plainSaveHook = nil
            try await hook()
        }
        try await inner.save(records)
    }

    func delete(recordNames: [String], in zone: CloudZoneID) async throws {
        calls.append(.plainDelete(recordNames))
        try await inner.delete(recordNames: recordNames, in: zone)
    }

    func changes(in zone: CloudZoneID, since token: CloudChangeToken?) async throws -> CloudChangeBatch {
        try await inner.changes(in: zone, since: token)
    }

    func save(_ items: [ConditionalSave]) async throws -> [SaveOutcome] {
        let index = saveCount
        saveCount += 1
        calls.append(.save(names: items.map(\.record.recordName), expects: items.map(\.expect)))
        events.append("save")
        if let hook = hooks.removeValue(forKey: index) { try await hook() }
        let outcomes = try await inner.save(items)
        events.append("saved")
        return outcomes
    }

    func delete(_ items: [ConditionalDelete]) async throws -> [DeleteOutcome] {
        calls.append(.delete(names: items.map(\.recordName), expects: items.map(\.expect)))
        events.append("delete")
        return try await inner.delete(items)
    }
}

// MARK: - Withdrawn at once when the relay refuses this phone (relay client Phase 5, Task 13)

extension ActionOutboxOrderedTests {
    func testSlotLostWithdrawsThenLists() async throws {
        let phone = try await makePhone()
        let sent = try await insert(phone)
        _ = try await phone.outbox.flush()
        let stored = try XCTUnwrap(row(phone, sent.id))
        let queued = try await insert(phone)

        let listed = try await phone.outbox.withdrawUnechoed()

        XCTAssertEqual(Set(listed), [sent.id, queued.id], "every unechoed row, at once: no 24 h wait")
        let deletes = await phone.recorder.conditionalDeletes
        XCTAssertEqual(deletes.map(\.names), [[stored.wireName]], "only the written one had a record to delete")
        let left = try await current(phone, stored.wireName)
        XCTAssertNil(left, "withdrawn: the hub can never apply it")
        XCTAssertEqual(try pending(phone, sent.id)?.undeliveredReason, .refused)
        XCTAssertEqual(try pending(phone, queued.id)?.undeliveredReason, .refused)
    }

    func testARefusedDeleteKeepsTheRowSent() async throws {
        let phone = try await makePhone()
        let one = try await insert(phone)
        _ = try await phone.outbox.flush()
        await phone.inner.refuseNext(.permanent(code: "forbidden"), count: 1)

        let listed = try await phone.outbox.withdrawUnechoed()

        XCTAssertTrue(listed.isEmpty)
        XCTAssertEqual(try row(phone, one.id)?.delivery, .sent, "left for the next event or the 24 h sweep")
        let again = try await phone.outbox.withdrawUnechoed()
        XCTAssertEqual(again, [one.id], "the next event withdraws it")
    }

    /// F39b: the hub read the action just before: its echo is met on the way, applied, and the row is not listed.
    func testAnEchoMetOnWithdrawalIsAppliedNotListed() async throws {
        let phone = try await makePhone()
        let one = try await insert(phone)
        _ = try await phone.outbox.flush()
        try await hubWrites(phone, echo(one.id, seq: 1, status: .applied, message: nil))

        let listed = try await phone.outbox.withdrawUnechoed()

        XCTAssertTrue(listed.isEmpty, "not listed, so no Retry can run it twice")
        XCTAssertNotEqual(try pending(phone, one.id)?.delivery, .undelivered, "the echo was taken")
        XCTAssertNil(try pending(phone, one.id)?.undeliveredReason)
    }
}
