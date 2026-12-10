import UIKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The images staged for a workbench action (phone images spec §2, plan Task 2): at most four, each uploaded on its
/// own, Send held until every one is on the hub, the draft kept until the action is applied.
@MainActor
final class WorkbenchImageStripTests: XCTestCase {
    /// Answers each upload at once: applied, or refused while `refuses` is set.
    @MainActor
    private final class FakeUploads: WorkbenchUploading {
        var refuses = false
        private(set) var sent: [WorkbenchUploadPayload] = []

        func upload(_ payload: WorkbenchUploadPayload, file: URL) async -> WorkbenchUploadPayload? {
            sent.append(payload)
            var echo = payload
            echo.status = refuses ? .failed : .applied
            if refuses { echo.errorMessage = "The Mac could not store that image." }
            return echo
        }
    }

    private var staging: URL!
    private var deviceID: String? = "device-1"
    private var uploads: FakeUploads!

    override func setUp() {
        super.setUp()
        staging = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString, isDirectory: true)
        uploads = FakeUploads()
    }

    override func tearDown() {
        try? FileManager.default.removeItem(at: staging)
        super.tearDown()
    }

    private func staged() -> StagedImages {
        StagedImages(workbenchID: 7, hubID: "hub-1", deviceID: { [weak self] in self?.deviceID }, uploader: uploads, staging: staging)
    }

    private func png() throws -> Data {
        let image = UIGraphicsImageRenderer(size: CGSize(width: 4, height: 4)).image { context in
            UIColor.red.setFill()
            context.fill(CGRect(x: 0, y: 0, width: 4, height: 4))
        }
        return try XCTUnwrap(image.pngData())
    }

    func testFifthImageIsRefusedWithUpToFour() async throws {
        let images = staged()
        for _ in 0..<4 { images.add(.camera(try png())) }
        XCTAssertNil(images.refusal)
        images.add(.camera(try png()))
        await images.settled()

        XCTAssertEqual(images.images.count, 4)
        XCTAssertEqual(images.limitMessage, "Up to 4 images")
        XCTAssertEqual(images.limitMessage, ComposerAttachment.imageLimitNotice)
        XCTAssertEqual(uploads.sent.count, 4, "the refused fifth never uploads")
    }

    func testFailedPillBlocksSend() async throws {
        let images = staged()
        uploads.refuses = true
        images.add(.camera(try png()))
        images.add(.camera(try png()))
        await images.settled()
        XCTAssertFalse(images.canSend)

        uploads.refuses = false
        images.retry(id: images.images[0].id)
        await images.settled()
        XCTAssertFalse(images.canSend, "the other pill still failed")

        images.remove(id: images.images[1].id)
        XCTAssertTrue(images.canSend)
        XCTAssertEqual(images.uploadIDs.count, 1)
    }

    func testRetryReuploads() async throws {
        let images = staged()
        uploads.refuses = true
        images.add(.camera(try png()))
        await images.settled()
        let failed = images.images[0]
        guard case let .failed(message) = failed.state else { return XCTFail("expected a failed pill, got \(failed.state)") }
        XCTAssertEqual(message, "The Mac could not store that image.")

        uploads.refuses = false
        images.retry(id: failed.id)
        await images.settled()

        XCTAssertEqual(uploads.sent.count, 2)
        let retried = images.images[0]
        XCTAssertNotEqual(retried.id, failed.id, "a refused upload is finished on the hub: the retry takes a fresh id")
        XCTAssertEqual(retried.state, .uploaded(retried.id))
        XCTAssertEqual(retried.id, retried.id.lowercased(), "the hub takes lowercase upload ids only")
        XCTAssertEqual(uploads.sent.map(\.workbenchID), [7, 7])
        XCTAssertTrue(images.canSend)
    }

    func testUploadIDsStableUntilClear() async throws {
        let images = staged()
        images.add(.pasted([try png(), try png()]))
        await images.settled()
        let ids = images.uploadIDs
        XCTAssertEqual(ids.count, 2)

        // The action came back `failed` or `outcome_unknown`: the caller does not clear, the resend names the same ids.
        XCTAssertEqual(images.uploadIDs, ids)
        XCTAssertTrue(images.canSend)
        XCTAssertEqual(uploads.sent.count, 2, "a resend does not upload again")

        images.clear()
        XCTAssertTrue(images.images.isEmpty)
        XCTAssertTrue(images.uploadIDs.isEmpty)
        XCTAssertEqual(images.remaining, 4)
    }

    func testUploadCarriesTheLinkedDeviceAndHub() async throws {
        let images = staged()
        images.add(.camera(try png()))
        await images.settled()
        deviceID = "device-2"
        images.add(.camera(try png()))
        await images.settled()

        XCTAssertEqual(uploads.sent.map(\.deviceID), ["device-1", "device-2"], "the device is read at each upload")
        XCTAssertEqual(uploads.sent.map(\.hubID), ["hub-1", "hub-1"])
    }

    func testPhotosThatDidNotLoadAreNamed() async throws {
        let images = staged()
        images.add(.library([], failed: 1))
        XCTAssertEqual(images.refusal, "Some photos didn't load. Add them again.")

        images.add(.library([try png()], failed: 2))
        await images.settled()
        XCTAssertEqual(images.images.count, 1, "the loaded one is staged")
        XCTAssertEqual(images.refusal, ImagePick.photosNotLoaded)

        images.add(.camera(try png()))
        XCTAssertNil(images.refusal)
        await images.settled()
    }

    /// A kill between the staging and the hub's answer leaves files no draft owns.
    func testALaunchRemovesTheImagesOfAKilledApp() throws {
        let folders = [StagedImages.stagingDirectory(hubID: "killed"), WorkbenchUploadLedger.directory(hubID: "killed")]
        for folder in folders {
            try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
            try png().write(to: folder.appendingPathComponent("left"))
        }
        StagedImages.clearLeftovers()
        for folder in folders {
            XCTAssertFalse(FileManager.default.fileExists(atPath: folder.path))
        }
    }

    func testAttachDisabledAtFour() async throws {
        let images = staged()
        images.add(.library([try png(), try png(), try png(), try png()]))
        await images.settled()

        XCTAssertEqual(images.remaining, 0)
        XCTAssertTrue(ImageAddMenu(remaining: images.remaining, allowsFiles: false) { _ in }.isDisabled)
        XCTAssertEqual(images.limitMessage, "Up to 4 images")

        images.remove(id: images.images[0].id)
        XCTAssertEqual(images.remaining, 1)
        XCTAssertNil(images.limitMessage)
    }

    func testPasteOfFiveTakesFour() async throws {
        let images = staged()
        images.add(.pasted(try (0..<5).map { _ in try png() }))
        await images.settled()

        XCTAssertEqual(images.images.count, 4)
        XCTAssertEqual(images.limitMessage, "Up to 4 images")
        XCTAssertEqual(Set(images.uploadIDs).count, 4)
        XCTAssertTrue(images.images.allSatisfy { $0.thumbnail != nil })
    }

    /// A library photo can finish loading after an unlink deleted the hub's files: none comes back in plaintext.
    func testAStoppedSessionTakesNoLatePhoto() throws {
        let session = try HubSession(
            transport: InMemoryCloudTransport(), replicaPath: try makeReplicaPath(), hubID: TestHub.acme, defaults: try makeDefaults(),
            recordingsDirectory: try makeRecordingsDirectory(), remoteFetch: { _ in }, sleep: { _ in try await sleepUntilCancelled() }
        )
        XCTAssertNil(session.chats.attach(data: try png(), fileName: "Photo 1.png", conversation: 0))
        session.stop()
        XCTAssertNotNil(session.chats.attach(data: try png(), fileName: "Photo 2.png", conversation: 0))
        let held = session.chats.drafts.draft(0).attachments
        XCTAssertEqual(held.count, 1)
        held.forEach { session.chats.removeAttachment($0.id, conversation: 0) }
    }

    /// Our relay's transport only queues a save and nothing follows an upload to flush it, so the upload itself pushes
    /// the queue, after its record is in it. iCloud sends a save by itself.
    func testAnUploadOverTheRelayPushesTheSendQueue() async throws {
        let file = staging.appendingPathComponent("shot.png")
        try FileManager.default.createDirectory(at: staging, withIntermediateDirectories: true)
        try png().write(to: file)
        let cases: [(HubRoute, QueueOnlyTransport.Step, [Int])] = [(.hostedRelay(macDeviceID: "mac-1"), .push, [1]), (.cloudKit(.private), .save, [])]
        for (route, step, pushes) in cases {
            let live = QueueOnlyTransport()
            let session = try HubSession(
                transport: live, replicaPath: try makeReplicaPath(), backend: .live, hubID: TestHub.acme,
                keys: try TestHub.keys(TestHub.acme), defaults: try makeDefaults(),
                recordingsDirectory: try makeRecordingsDirectory(), route: route,
                remoteFetch: { _ in }, sleep: { _ in try await sleepUntilCancelled() }
            )
            // The session's own traffic is over: what follows is the upload's.
            await session.shutDown()
            await live.forget()
            let ledger = session.workbenchUploads
            let payload = WorkbenchUploadPayload(uploadID: UUID().uuidString, workbenchID: 7, name: "shot.png", mime: "image/png", size: 1)
            let reached = expectation(description: "the record went out")
            await live.onReach(step) { reached.fulfill() }

            let upload = Task { await ledger.upload(payload, file: file) }
            await fulfillment(of: [reached], timeout: 5)
            var echo = payload
            echo.status = .applied
            try await ledger.applyEcho(echo)
            let answer = await upload.value
            XCTAssertEqual(answer?.status, .applied)
            let queued = await live.queuedAtPush
            XCTAssertEqual(queued, pushes, "\(route)")
        }
    }
}

extension WorkbenchImageStripTests {
    private var phone: LinkedDevice {
        LinkedDevice(deviceID: TestPhone.deviceID(), name: "Acme iPhone", model: "iPhone", appVersion: "1.0", scope: .private,
                     userRecordName: "_owner-acme")
    }

    private func chatPhoto() throws -> URL {
        let file = staging.appendingPathComponent("chat.png")
        try FileManager.default.createDirectory(at: staging, withIntermediateDirectories: true)
        try png().write(to: file)
        return file
    }

    private func chatPayload() -> ChatAttachmentUploadPayload {
        ChatAttachmentUploadPayload(uploadID: UUID().uuidString, conversationID: 7, name: "chat.png", mime: "image/png", size: 1)
    }

    /// The hub fails a chat upload naming no linked phone (`device_not_linked`): the session's link reaches the chat
    /// uploads as it reaches the outbox, and a frozen hub (the Mac removed this phone) sends none, as its outbox.
    func testAChatUploadNamesTheLinkedPhoneAndAFrozenHubSendsNone() async throws {
        let inner = InMemoryCloudTransport()
        let session = try HubSession(
            transport: inner, replicaPath: try makeReplicaPath(), hubID: TestHub.acme, keys: try TestHub.keys(TestHub.acme),
            defaults: try makeDefaults(), recordingsDirectory: try makeRecordingsDirectory(), remoteFetch: { _ in },
            sleep: { _ in try await sleepUntilCancelled() }
        )
        defer { session.stop() }
        let file = try chatPhoto()
        await session.setLinkedDevice(phone)
        let payload = chatPayload()
        try await session.chatUploads.upload(payload, file: file)

        let batch = try await TestHub.hub(over: inner, TestHub.acme).changes(in: .relay, since: nil)
        let opened = try XCTUnwrap(batch.changed.first { $0.recordName == "chatupload-" + payload.uploadID })
        let sent = try RelayCoder.makeDecoder().decode(ChatAttachmentUploadPayload.self, from: opened.payload)
        XCTAssertEqual(sent.deviceID, phone.deviceID)

        await session.setLinkedDevice(phone, writesAllowed: false)
        let frozen = chatPayload()
        do {
            try await session.chatUploads.upload(frozen, file: file)
            XCTFail("a frozen hub sent a chat upload")
        } catch is ChatUploadNotLinked {}
        let after = try await TestHub.hub(over: inner, TestHub.acme).changes(in: .relay, since: nil)
        XCTAssertFalse(after.changed.contains { $0.recordName == "chatupload-" + frozen.uploadID })
    }

    /// A relaunch hands the stored link to the session's init, with no `setLinkedDevice` after it: the chat uploads
    /// still name the phone.
    func testAChatUploadAfterARelaunchNamesTheStoredPhone() async throws {
        let inner = InMemoryCloudTransport()
        let session = try HubSession(
            transport: inner, replicaPath: try makeReplicaPath(), backend: .live, hubID: TestHub.acme, linkedDevice: phone,
            keys: try TestHub.keys(TestHub.acme), defaults: try makeDefaults(), recordingsDirectory: try makeRecordingsDirectory(),
            remoteFetch: { _ in }, sleep: { _ in try await sleepUntilCancelled() }
        )
        defer { session.stop() }
        let payload = chatPayload()
        try await session.chatUploads.upload(payload, file: try chatPhoto())

        let batch = try await TestHub.hub(over: inner, TestHub.acme).changes(in: .relay, since: nil)
        let opened = try XCTUnwrap(batch.changed.first { $0.recordName == "chatupload-" + payload.uploadID })
        let sent = try RelayCoder.makeDecoder().decode(ChatAttachmentUploadPayload.self, from: opened.payload)
        XCTAssertEqual(sent.deviceID, phone.deviceID)
    }

    /// Over our relay a chat upload pushes the send queue after its record is in it, as a workbench upload does.
    func testAChatUploadOverTheRelayPushesTheSendQueue() async throws {
        let file = try chatPhoto()
        let cases: [(HubRoute, QueueOnlyTransport.Step, [Int])] = [(.hostedRelay(macDeviceID: "mac-1"), .push, [1]), (.cloudKit(.private), .save, [])]
        for (route, step, pushes) in cases {
            let live = QueueOnlyTransport()
            let session = try HubSession(
                transport: live, replicaPath: try makeReplicaPath(), backend: .live, hubID: TestHub.acme,
                keys: try TestHub.keys(TestHub.acme), defaults: try makeDefaults(),
                recordingsDirectory: try makeRecordingsDirectory(), route: route,
                remoteFetch: { _ in }, sleep: { _ in try await sleepUntilCancelled() }
            )
            await session.setLinkedDevice(phone)
            await session.shutDown()
            await live.forget()
            let reached = expectation(description: "the record went out")
            await live.onReach(step) { reached.fulfill() }

            try await session.chatUploads.upload(chatPayload(), file: file)
            await fulfillment(of: [reached], timeout: 5)
            let queued = await live.queuedAtPush
            XCTAssertEqual(queued, pushes, "\(route)")
        }
    }
}

/// A transport that keeps what is saved until `sendNow`, as our relay's does; notes the queue's length at each push.
private actor QueueOnlyTransport: LiveTransport {
    enum Step { case save, push }

    private var queue: [CloudRecord] = []
    private(set) var queuedAtPush: [Int] = []
    private var step: Step?
    private var reached: (@Sendable () -> Void)?

    func onReach(_ step: Step, _ reached: @escaping @Sendable () -> Void) {
        (self.step, self.reached) = (step, reached)
    }

    func forget() { (queue, queuedAtPush) = ([], []) }

    func save(_ records: [CloudRecord]) async throws {
        queue += records
        if step == .save { reached?() }
    }

    func sendNow() async {
        queuedAtPush.append(queue.count)
        if step == .push { reached?() }
    }

    func delete(recordNames: [String], in zone: CloudZoneID) async throws {}
    func changes(in zone: CloudZoneID, since token: CloudChangeToken?) async throws -> CloudChangeBatch {
        try await InMemoryCloudTransport().changes(in: zone, since: token)
    }
    func start() async {}
    func stop() async {}
    func pull() async throws {}
    func fetchForPush(since: Date, grace: TimeInterval, pollOnFallback: Bool) async throws {}
    func availability() async -> CloudAvailability { .available }
    func setEventHandler(_ handler: (@Sendable (TransportEvent) -> Void)?) async {}
    func setAccountResetHandler(_ handler: (@Sendable () -> Void)?) async {}
    func setEngineFetchedHandler(_ handler: (@Sendable () -> Void)?) async {}
}
