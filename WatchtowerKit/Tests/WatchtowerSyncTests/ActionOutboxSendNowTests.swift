import WatchtowerE2ETesting
import XCTest
@testable import WatchtowerSync

/// `ActionOutbox.sendNow`: an action that is worth something only now goes out at once or not at all. Nothing is kept
/// for later, on the ordered path and off it.
final class ActionOutboxSendNowTests: XCTestCase {
    private struct Phone {
        let inner: InMemoryCloudTransport
        let recorder: RecordingConditionalTransport
        let secure: SecureTransport
        let store: ReplicaStore
        let outbox: ActionOutbox
    }

    private func makePhone(ordered: Bool, heldUntilListed: Bool = false) async throws -> Phone {
        let keys = try TestE2E.phoneStore()
        let inner = InMemoryCloudTransport()
        let recorder = RecordingConditionalTransport(inner: inner)
        let secure = TestE2E.phoneTransport(try TestE2E.phone(store: keys), inner: recorder)
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener(store: keys))
        let outbox = ActionOutbox(
            transport: secure, store: store, deviceID: TestE2E.deviceID.uuidString, heldUntilListed: heldUntilListed)
        if ordered { try await outbox.enableOrderedActions() }
        await outbox.setHubID(TestE2E.hubID.uuidString)
        return Phone(inner: inner, recorder: recorder, secure: secure, store: store, outbox: outbox)
    }

    private func mailbox(_ phone: Phone) async throws -> [ActionRequestPayload] {
        try await phone.secure.changes(in: .relay, since: nil).changed.map {
            try RelayCoder.makeDecoder().decode(ActionRequestPayload.self, from: $0.payload)
        }
    }

    func testItGoesOutAtOnceAndLeavesNothingBehind() async throws {
        for ordered in [false, true] {
            let phone = try await makePhone(ordered: ordered)
            let seq = try phone.store.nextActionSeq()
            let sent = try await phone.outbox.sendNow(kind: .macLoadRequest, params: ["period": .string("day")])
            XCTAssertTrue(sent)
            let request = try await mailbox(phone).first
            XCTAssertEqual(request?.kind, .macLoadRequest)
            XCTAssertEqual(request?.params, ["period": .string("day")])
            XCTAssertNil(request?.actionSeq, "outside the order: it draws no seq")
            XCTAssertEqual(request?.deviceID, TestE2E.deviceID.uuidString)
            XCTAssertEqual(try phone.store.nextActionSeq(), seq)
            XCTAssertTrue(try phone.store.pendingActions().isEmpty)
        }
    }

    func testARefusedOneIsDropped() async throws {
        for ordered in [false, true] {
            let phone = try await makePhone(ordered: ordered)
            await phone.inner.refuseNext(.unreachable, count: 1)
            let sent = try await phone.outbox.sendNow(kind: .macLoadRequest, params: ["period": .string("day")])
            XCTAssertFalse(sent)
            XCTAssertTrue(try phone.store.pendingActions().isEmpty)
            _ = try await phone.outbox.flush()
            let later = try await mailbox(phone)
            XCTAssertTrue(later.isEmpty, "nothing goes out later")
        }
    }

    func testNothingGoesOutWhileTheOutboxIsHeldOrUnlinked() async throws {
        let held = try await makePhone(ordered: true, heldUntilListed: true)
        let sent = try await held.outbox.sendNow(kind: .macLoadRequest)
        XCTAssertFalse(sent)
        let moved = try await makePhone(ordered: true)
        await moved.outbox.holdFlushes()
        let sentAfterMove = try await moved.outbox.sendNow(kind: .macLoadRequest)
        XCTAssertFalse(sentAfterMove)
        let unlinked = try await makePhone(ordered: true)
        await unlinked.outbox.setDeviceID(nil)
        do {
            _ = try await unlinked.outbox.sendNow(kind: .macLoadRequest)
            XCTFail("sent without a link")
        } catch {
            XCTAssertEqual(error as? ActionOutboxError, .notLinked)
        }
        for phone in [held, moved, unlinked] {
            let calls = await phone.recorder.conditionalSaves
            XCTAssertTrue(calls.isEmpty)
        }
    }

    /// The hub's final echo is taken off the mailbox, as an ordered one is: one a minute must not pile up there.
    func testItsFinalEchoIsHandedBackForDeletion() async throws {
        let phone = try await makePhone(ordered: true)
        _ = try await phone.outbox.sendNow(kind: .macLoadRequest)
        let sent = try await mailbox(phone).first
        var echo = try XCTUnwrap(sent)
        echo.status = .received
        let received = try await phone.outbox.applyEcho(echo)
        XCTAssertFalse(received)
        echo.status = .failed
        let final = try await phone.outbox.applyEcho(echo)
        XCTAssertTrue(final)
        XCTAssertTrue(try phone.store.pendingActions().isEmpty, "a refusal is listed nowhere")
    }
}
