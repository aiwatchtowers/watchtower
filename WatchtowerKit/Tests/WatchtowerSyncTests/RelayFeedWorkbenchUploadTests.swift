import WatchtowerE2ETesting
import XCTest
@testable import WatchtowerSync

/// RelayFeed routing for `workbench_upload` records: a hub verdict reaches the `WorkbenchUploadAcking` seam only,
/// the phone's own pending save is skipped, and the chat attachment seam never sees one.
final class RelayFeedWorkbenchUploadTests: XCTestCase {
    private let base = Date(timeIntervalSince1970: 1_700_000_000)

    private actor WorkbenchSeam: WorkbenchUploadAcking {
        private(set) var echoes: [WorkbenchUploadPayload] = []
        func applyEcho(_ upload: WorkbenchUploadPayload) async throws { echoes.append(upload) }
    }

    private actor ChatSeam: ChatAttachmentAcking {
        private(set) var echoes: [ChatAttachmentUploadPayload] = []
        func applyEcho(_ upload: ChatAttachmentUploadPayload) async throws { echoes.append(upload) }
    }

    private struct Stack {
        let phone: SecureTransport
        let hub: SecureTransport
        let feed: RelayFeed
    }

    private func makeStack(workbench: WorkbenchSeam, chat: ChatSeam) throws -> Stack {
        let inner = InMemoryCloudTransport()
        let keys = try TestE2E.phoneStore()
        let phone = TestE2E.phoneTransport(try TestE2E.phone(store: keys), inner: inner)
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener(store: keys))
        let feed = RelayFeed(
            transport: phone,
            store: store,
            outbox: ActionOutbox(transport: phone, store: store, deviceID: TestE2E.deviceID.uuidString),
            chatUploads: chat,
            workbenchUploads: workbench
        )
        return Stack(phone: phone, hub: TestE2E.hubTransport(inner: inner), feed: feed)
    }

    private func record(_ status: WorkbenchUploadStatus) throws -> CloudRecord {
        var payload = WorkbenchUploadPayload(
            uploadID: "u1", workbenchID: 7, name: "shot.png", mime: "image/png", size: 20,
            deviceID: TestE2E.deviceID.uuidString)
        payload.status = status
        return try CloudRecordFactory.record(for: payload, modifiedAt: base, assetFileURL: nil)
    }

    func testAnAppliedEchoReachesTheWorkbenchSeamOnly() async throws {
        let workbench = WorkbenchSeam()
        let chat = ChatSeam()
        let stack = try makeStack(workbench: workbench, chat: chat)
        try await stack.hub.save([try record(.applied)])
        let polled = try await stack.feed.pollOnce()
        XCTAssertEqual(polled, 1)
        let routed = await workbench.echoes
        XCTAssertEqual(routed.map(\.status), [.applied])
        XCTAssertEqual(routed.first?.uploadID, "u1")
        let chatRouted = await chat.echoes
        XCTAssertTrue(chatRouted.isEmpty)
    }

    func testOwnPendingSaveIsSkipped() async throws {
        let workbench = WorkbenchSeam()
        let chat = ChatSeam()
        let stack = try makeStack(workbench: workbench, chat: chat)
        try await stack.phone.save([try record(.pending)])
        let polled = try await stack.feed.pollOnce()
        XCTAssertEqual(polled, 0)
        let routed = await workbench.echoes
        XCTAssertTrue(routed.isEmpty)
        let chatRouted = await chat.echoes
        XCTAssertTrue(chatRouted.isEmpty)
    }
}
