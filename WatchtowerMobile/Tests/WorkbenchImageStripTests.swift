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
}
