import UIKit
import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// U5 (plan 2026-11-05 Task G7, S4): a line the Mac refused shows the Mac's
/// own message in its failed row, whatever the reason, so a phone that does
/// not know a newer reason (`not_supported` on an older build) still says
/// what to do.
@MainActor
final class SessionInputSenderTests: XCTestCase {
    private let now = Date()
    private static let hubMessage = "Codex sessions can't take messages from the phone yet. Type it on the tower."

    private func failedRow(
        reasonOnTheWire reason: String, status: String = "failed", message: String? = hubMessage
    ) async throws -> SessionInputModel.LineRow.State? {
        let store = try TestPhone.replica()
        let outbox = ActionOutbox(transport: try TestPhone.transport(), store: store, deviceID: DemoSeed.device.deviceID)
        let inputs = SessionInputSender.sending(through: outbox, store: store)
        try await inputs.send(sessionID: 11, text: "also check the migration")

        // The echo as the wire carries it, decoded by this build.
        let sent = try XCTUnwrap(store.pendingActions().first).action
        var wire = try XCTUnwrap(
            JSONSerialization.jsonObject(with: RelayCoder.makeEncoder().encode(sent)) as? [String: Any]
        )
        wire["status"] = status
        wire["reason"] = reason
        wire["error_message"] = message
        let echo = try RelayCoder.makeDecoder().decode(
            ActionRequestPayload.self, from: JSONSerialization.data(withJSONObject: wire)
        )
        try await outbox.applyEcho(echo)

        var snapshot = try demoSnapshot(now: now)
        snapshot.pending = try store.pendingActions()
        let session = try mirror(TerminalSessionState.self, DemoSeed.JSON.session(11, workbench: DemoSeed.acmeID))
        let grant = DeviceGrant(
            deviceID: DemoSeed.device.deviceID, hubID: "hub", name: "Demo iPhone", scope: .private, linked: true,
            typingAllowed: true, startSessionsAllowed: true
        )
        let input = SessionInputModel(
            session: session, snapshot: snapshot, grant: grant, typingRequested: true, delivered: nil, now: now
        )
        return input.lines.first?.state
    }

    func testFailedRowShowsHubMessageForUnknownReason() async throws {
        let unknown = try await failedRow(reasonOnTheWire: "a_reason_from_a_newer_mac")
        XCTAssertEqual(unknown, .failed(Self.hubMessage))

        let known = try await failedRow(reasonOnTheWire: "not_supported")
        XCTAssertEqual(known, .failed(Self.hubMessage))
    }

    /// #2570: an echo without a message reads as its reason, never as the outbox's "(no message)" placeholder.
    func testFailedRowWithoutAMessageShowsItsReason() async throws {
        let expired = try await failedRow(reasonOnTheWire: "expired", status: "expired", message: nil)
        XCTAssertEqual(expired, .failed("Your tower did not get this in time — send it again"))

        let other = try await failedRow(reasonOnTheWire: "not_found", message: nil)
        XCTAssertEqual(other, .failed(SessionInputModel.lineFailed))
    }
}

/// Images in a workchat line (phone images spec §4, #2764): Send waits for every upload, the line names the upload ids,
/// and its draft leaves the composer only when the Mac applied or held it.
@MainActor
final class WorkchatDraftSenderTests: XCTestCase {
    /// Applies each upload; while `holds` is set it waits for `release()`.
    @MainActor
    private final class FakeUploads: WorkbenchUploading {
        var holds = false
        private var held: [CheckedContinuation<Void, Never>] = []

        var waiting: Int { held.count }

        func upload(_ payload: WorkbenchUploadPayload, file: URL) async -> WorkbenchUploadPayload? {
            if holds { await withCheckedContinuation { held.append($0) } }
            var echo = payload
            echo.status = .applied
            return echo
        }

        func release() {
            holds = false
            held.forEach { $0.resume() }
            held = []
        }
    }

    private var staging: URL!
    private var uploads: FakeUploads!
    private var store: ReplicaStore!
    private var outbox: ActionOutbox!
    private var inputs: SessionInputSender!

    override func setUp() async throws {
        try await super.setUp()
        staging = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString, isDirectory: true)
        uploads = FakeUploads()
        store = try TestPhone.replica()
        outbox = ActionOutbox(transport: try TestPhone.transport(), store: store, deviceID: DemoSeed.device.deviceID)
        inputs = SessionInputSender.sending(through: outbox, store: store)
        await outbox.setAppliedObserver(HubSession.appliedObserver(
            askAnswerer: AskAnswerer.sending(through: outbox, store: store, drafts: AskDraftStore()),
            sessionStarts: SessionStarter.sending(through: outbox, store: store) { _, _ in }, sessionInputs: inputs
        ))
    }

    override func tearDown() async throws {
        try? FileManager.default.removeItem(at: staging)
        try await super.tearDown()
    }

    private func png() throws -> Data {
        let image = UIGraphicsImageRenderer(size: CGSize(width: 4, height: 4)).image { context in
            UIColor.red.setFill()
            context.fill(CGRect(x: 0, y: 0, width: 4, height: 4))
        }
        return try XCTUnwrap(image.pngData())
    }

    private func staged() -> StagedImages {
        StagedImages(workbenchID: DemoSeed.acmeID, hubID: "hub", deviceID: { "device-1" }, uploader: uploads, staging: staging)
    }

    /// A draft with `count` uploaded images.
    private func draft(_ text: String, images count: Int) async throws -> (WorkchatDraft, StagedImages) {
        let draft = WorkchatDraft()
        let images = staged()
        draft.attach(images)
        draft.text = text
        for _ in 0..<count { images.add(.camera(try png())) }
        await images.settled()
        return (draft, images)
    }

    private func lines() throws -> [SessionInputModel.LineRow] {
        var snapshot = try demoSnapshot(now: Date())
        snapshot.pending = try store.pendingActions()
        let session = try mirror(TerminalSessionState.self, DemoSeed.JSON.session(11, workbench: DemoSeed.acmeID))
        return SessionInputModel(
            session: session, snapshot: snapshot, grant: nil, typingRequested: true, delivered: nil, now: Date()
        ).lines
    }

    private func settle(_ draft: WorkchatDraft) throws {
        draft.settle(lines: try lines(), deliveries: inputs.lineDeliveries)
    }

    private func echo(_ id: String, _ status: ActionStatus, _ reason: ActionReason? = nil) async throws {
        var echo = try XCTUnwrap(store.pendingActions().first { $0.id == id }).action
        echo.status = status
        echo.reason = reason
        if status == .applied { echo.result = ["delivery": .string("submitted")] }
        try await outbox.applyEcho(echo)
    }

    private func bar(_ draft: WorkchatDraft) -> ComposerBarModel {
        ComposerBarModel(
            text: draft.text, mode: .message, isSending: draft.isWaiting,
            hasImages: draft.images?.images.isEmpty == false, imagesReady: !draft.loadingPhotos && draft.images?.canSend ?? true
        )
    }

    func testSendWaitsForEveryUpload() async throws {
        uploads.holds = true
        let draft = WorkchatDraft()
        let images = staged()
        draft.attach(images)
        draft.text = "Look at this"
        images.add(.library([try png(), try png()]))
        try await poll({ uploads.waiting == 2 }, "both uploads started")

        XCTAssertFalse(bar(draft).canSend)
        try await draft.send(sessionID: 11, through: inputs)
        XCTAssertTrue(try store.pendingActions().isEmpty, "nothing goes while an image uploads")

        uploads.release()
        await images.settled()
        XCTAssertTrue(bar(draft).canSend)
        try await draft.send(sessionID: 11, through: inputs)
        let sent = try SessionInputParams(wireParams: XCTUnwrap(store.pendingActions().first).action.params)
        XCTAssertEqual(sent.text, "Look at this")
        XCTAssertEqual(sent.uploadIDs, images.uploadIDs)
        XCTAssertEqual(sent.uploadIDs?.count, 2)
    }

    func testSendWaitsForLoadingPhotos() async throws {
        let (draft, _) = try await draft("Look at this", images: 0)
        draft.loadingPhotos = true
        XCTAssertFalse(bar(draft).canSend)
        try await draft.send(sessionID: 11, through: inputs)
        XCTAssertTrue(try store.pendingActions().isEmpty, "the text does not go without its photos")
        XCTAssertEqual(draft.text, "Look at this")

        draft.loadingPhotos = false
        XCTAssertTrue(bar(draft).canSend)
        try await draft.send(sessionID: 11, through: inputs)
        XCTAssertEqual(try store.pendingActions().count, 1)
    }

    func testImagesOnlySendIsAllowed() async throws {
        let (draft, images) = try await draft("  ", images: 2)
        XCTAssertTrue(bar(draft).canSend)
        try await draft.send(sessionID: 11, through: inputs)

        let sent = try SessionInputParams(wireParams: XCTUnwrap(store.pendingActions().first).action.params)
        XCTAssertEqual(sent.text, "")
        XCTAssertEqual(sent.uploadIDs, images.uploadIDs)
        let row = try XCTUnwrap(lines().first)
        XCTAssertEqual(row.text, "2 images", "the bubble is never empty")
        XCTAssertEqual(SessionChatViewModel.Outgoing(row)?.imagesOnly, true)

        let (empty, _) = try await self.draft("", images: 0)
        XCTAssertFalse(bar(empty).canSend)
        let (long, _) = try await self.draft(String(repeating: "a", count: 4001), images: 1)
        try await long.send(sessionID: 11, through: inputs)
        XCTAssertEqual(try store.pendingActions().count, 1, "images do not lift the text's own limit")
    }

    func testUploadPendingKeepsDraftForResend() async throws {
        let refusals: [(ActionStatus, ActionReason?)] = [
            (.failed, .uploadPending), (.failed, .outcomeUnknown), (.expired, nil), (.cancelled, nil)
        ]
        for (status, reason) in refusals {
            let (draft, images) = try await draft("Look at this", images: 1)
            let ids = images.uploadIDs
            try await draft.send(sessionID: 11, through: inputs)
            let first = try XCTUnwrap(draft.sentID)
            try settle(draft)
            XCTAssertFalse(bar(draft).canSend, "the same draft does not go twice")
            try await draft.send(sessionID: 11, through: inputs)
            XCTAssertEqual(draft.sentID, first)

            try await echo(first, status, reason)
            try settle(draft)
            XCTAssertEqual(draft.text, "Look at this")
            XCTAssertEqual(images.uploadIDs, ids)
            XCTAssertTrue(bar(draft).canSend)

            try await draft.send(sessionID: 11, through: inputs)
            let second = try XCTUnwrap(draft.sentID)
            XCTAssertNotEqual(second, first, "a resend is a new action")
            let resent = try XCTUnwrap(store.pendingActions().first { $0.id == second }).action
            XCTAssertEqual(try SessionInputParams(wireParams: resent.params).uploadIDs, ids)
        }
    }

    func testAppliedLineLeavesTheComposer() async throws {
        let (draft, images) = try await draft("Look at this", images: 1)
        try await draft.send(sessionID: 11, through: inputs)
        let id = try XCTUnwrap(draft.sentID)
        try settle(draft)
        XCTAssertEqual(images.images.count, 1, "kept until the Mac applied it")

        try await echo(id, .applied)
        try await poll({ inputs.lineDeliveries[id] != nil }, "the applied echo arrived")
        try settle(draft)
        XCTAssertEqual(draft.text, "")
        XCTAssertTrue(images.images.isEmpty)
    }

    /// A held line is the Mac's: it leaves the composer, and its later expiry does not bring it back.
    func testHeldLineLeavesTheComposer() async throws {
        let (draft, images) = try await draft("Look at this", images: 1)
        try await draft.send(sessionID: 11, through: inputs)
        let id = try XCTUnwrap(draft.sentID)

        try await echo(id, .held, .agentBusy)
        try settle(draft)
        XCTAssertEqual(draft.text, "")
        XCTAssertTrue(images.images.isEmpty)
        XCTAssertFalse(draft.isWaiting)
        XCTAssertEqual(draft.sentImages[id]?.count, 1, "its bubble keeps the thumbnail")

        draft.text = "Next"
        try await echo(id, .expired)
        try settle(draft)
        XCTAssertEqual(draft.text, "Next")
        XCTAssertTrue(images.images.isEmpty)
    }

    /// What the owner changed while the line was on its way is the next line: it waits for the Mac's answer, so the
    /// sent images cannot go twice, and stays when the line is accepted.
    func testAnEditSinceTheSendStaysInTheComposer() async throws {
        let (draft, images) = try await draft("Look at this", images: 1)
        try await draft.send(sessionID: 11, through: inputs)
        let id = try XCTUnwrap(draft.sentID)
        draft.text = "And this one"
        images.add(.camera(try png()))
        await images.settled()
        let added = images.images[1].id
        try settle(draft)
        XCTAssertFalse(bar(draft).canSend, "an edit does not turn Send back on")
        try await draft.send(sessionID: 11, through: inputs)
        XCTAssertEqual(try store.pendingActions().count, 1)

        try await echo(id, .applied)
        try await poll({ inputs.lineDeliveries[id] != nil }, "the applied echo arrived")
        try settle(draft)
        XCTAssertEqual(draft.text, "And this one")
        XCTAssertEqual(images.uploadIDs, [added])
        XCTAssertTrue(bar(draft).canSend)
    }

    func testTextAloneLeavesTheComposerAtOnce() async throws {
        let (draft, _) = try await draft("Go on", images: 0)
        try await draft.send(sessionID: 11, through: inputs)
        XCTAssertEqual(draft.text, "")
        XCTAssertNil(draft.sentID)
        XCTAssertEqual(try store.pendingActions().first?.action.params, ["text": .string("Go on")], "the same wire as before images")
    }

    func testPendingBubbleShowsSentThumbnails() async throws {
        let (draft, images) = try await draft("Look at this", images: 3)
        let ids = images.uploadIDs
        try await draft.send(sessionID: 11, through: inputs)
        let row = try XCTUnwrap(lines().first)
        XCTAssertEqual(draft.sentImages[row.id]?.map(\.id), ids)
        XCTAssertEqual(draft.sentImages[row.id]?.compactMap(\.thumbnail).count, 3)

        images.clear()
        XCTAssertEqual(draft.sentImages[row.id]?.count, 3, "the sent bubble keeps them after the composer lets go")

        draft.keepSentImages(of: [])
        XCTAssertEqual(draft.sentImages[row.id]?.count, 3, "its bubble may not be there yet")
        try await echo(row.id, .applied)
        try await poll({ inputs.lineDeliveries[row.id] != nil }, "the applied echo arrived")
        try settle(draft)
        draft.keepSentImages(of: [row.id])
        XCTAssertEqual(draft.sentImages[row.id]?.count, 3)
        draft.keepSentImages(of: [])
        XCTAssertTrue(draft.sentImages.isEmpty, "they go with the bubble")
    }

    func testAGoneComposerDropsItsStagedImages() async throws {
        let images = staged()
        var draft: WorkchatDraft? = WorkchatDraft()
        draft?.attach(images)
        images.add(.camera(try png()))
        await images.settled()
        XCTAssertEqual(images.images.count, 1)

        draft = nil
        try await poll({ images.images.isEmpty }, "the images went with the composer")

        // A library photo that finished loading after that.
        images.add(.library([try png()]))
        XCTAssertTrue(images.images.isEmpty, "a gone composer takes no image")
    }

    /// The feed shows an image line as its text and file paths, or with image markers for them.
    func testAnImageLineIsShownOnceTheFeedHasItsPaths() {
        let sentAt = Date()
        func shown(_ line: SessionChatViewModel.SentLine, _ text: String) -> Bool {
            let entry = SessionChat.Entry(id: "x", kind: .owner, at: sentAt.addingTimeInterval(1), text: text)
            return line.isShown(in: SessionChat(sessionID: 11, live: true, entries: [entry]))
        }
        let paths = "/ws/phone_uploads/u1.png /ws/phone_uploads/u2.png"
        let look = SessionChatViewModel.SentLine(id: "a1", text: "Look", sentAt: sentAt, uploadIDs: ["u1", "u2"])
        XCTAssertTrue(shown(look, "Look \(paths)"))
        XCTAssertTrue(shown(look, "Look '/ws/phone_uploads/u1.png' \"/ws/phone_uploads/u2.png\""))
        XCTAssertTrue(shown(look, "Look [Image #1] [Image #2]"))
        XCTAssertTrue(shown(look, "Look \(paths)\n[image]"))
        XCTAssertFalse(shown(look, "Look /ws/phone_uploads/u1.png"))
        XCTAssertFalse(shown(look, "Look"))
        XCTAssertFalse(shown(look, "Compare \(paths)"), "the same images under another caption")
        XCTAssertFalse(shown(look, "Compare [Image #1] [Image #2]"))
        XCTAssertFalse(shown(look, paths))

        let only = SessionChatViewModel.SentLine(id: "a2", text: "2 images", sentAt: sentAt, uploadIDs: ["u1", "u2"], imagesOnly: true)
        XCTAssertTrue(shown(only, paths))
        XCTAssertTrue(shown(only, "[Image #1] [Image #2]"))
        XCTAssertTrue(shown(only, "\n[image]"))
        XCTAssertFalse(shown(only, "Look \(paths)"))
        XCTAssertFalse(shown(only, ""))
    }
}
