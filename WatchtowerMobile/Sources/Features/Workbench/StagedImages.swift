import ChatUI
import Foundation
import Observation
import os
import UIKit
import WatchtowerSync

/// How one staged image reaches the hub (`workbench_upload`): sent, then its echo awaited. The echo (`applied` or
/// `failed`), or nil when the upload could not be sent or no echo came in time. The app's is
/// `WorkbenchUploadLedger`; tests use a fake.
protocol WorkbenchUploading: Sendable {
    func upload(_ payload: WorkbenchUploadPayload, file: URL) async -> WorkbenchUploadPayload?
}

/// One image waiting to go with a workbench action (phone images mockup 4's thumbnail). The id is the upload id.
struct StagedImage: Identifiable, Equatable {
    enum State: Equatable {
        case uploading
        case uploaded(String)
        case failed(String)
    }

    var id: String
    let name: String
    let mime: String
    let size: Int64
    /// The prepared plaintext (HEIC → JPEG, ≤ 5 MB), kept for a Retry until the clear.
    let file: URL
    let thumbnail: UIImage?
    var state: State = .uploading
}

/// The images staged for one workbench action — a workchat line, a session start or a new target (phone images spec
/// §2): up to four, each uploaded as soon as it is added, Send held until every one is on the hub. The caller sends
/// `uploadIDs` with the action and calls `clear()` on its `applied` echo or when the draft is dismissed; a `failed`
/// or `outcome_unknown` keeps the images, so the resend names the same upload ids.
@MainActor
@Observable
final class StagedImages {
    static let limit = ComposerAttachment.imageLimit
    static let couldNotUpload = "Couldn't upload this image."
    static let notAnImage = "Only images can be added here."
    /// The thumbnail's longer side: the strip's 64 pt square at 3×.
    static let thumbnailPixels = 192

    private(set) var images: [StagedImage] = []
    /// Why the last add left an image out (not an image, or too big), until the next add.
    private(set) var refusal: String?

    let workbenchID: Int64
    /// The hub the uploads address and this phone's linked device, read at each upload (the hub refuses an upload
    /// without the device that later names it).
    @ObservationIgnored private let hubID: String?
    @ObservationIgnored private let deviceID: @MainActor () -> String?
    @ObservationIgnored private let uploader: any WorkbenchUploading
    /// Where the prepared plaintext waits (one folder per image).
    @ObservationIgnored private let staging: URL
    @ObservationIgnored private var uploads: [String: Task<Void, Never>] = [:]
    @ObservationIgnored private var closed = false
    @ObservationIgnored private static let logger = Logger(subsystem: "WatchtowerMobile", category: "StagedImages")

    init(
        workbenchID: Int64,
        hubID: String?,
        deviceID: @escaping @MainActor () -> String?,
        uploader: any WorkbenchUploading,
        staging: URL
    ) {
        self.workbenchID = workbenchID
        self.hubID = hubID
        self.deviceID = deviceID
        self.uploader = uploader
        self.staging = staging
    }

    /// Room left; feeds `ImageAddMenu(remaining:)`, which is off at 0.
    var remaining: Int { max(0, Self.limit - images.count) }

    /// "Up to 4 images" while the strip is full (a pick past the fourth is dropped).
    var limitMessage: String? { remaining == 0 ? ComposerAttachment.imageLimitNotice : nil }

    /// Every image is on the hub (none uploading or failed).
    var canSend: Bool {
        images.allSatisfy { if case .uploaded = $0.state { true } else { false } }
    }

    var uploadIDs: [String] {
        images.compactMap { if case let .uploaded(id) = $0.state { id } else { nil } }
    }

    func add(_ pick: ImagePick) {
        guard !closed else { return }
        refusal = nil
        let datas: [Data]
        switch pick {
        case let .camera(data): datas = [data]
        case let .library(items, failed):
            datas = items
            if failed > 0 { refusal = ImagePick.photosNotLoaded }
        case let .pasted(items): datas = items
        case let .files(urls):
            datas = urls.compactMap(Self.read)
            if datas.count < urls.count { refusal = Self.couldNotUpload }
        }
        for data in datas.prefix(remaining) { stage(data) }
    }

    func retry(id: String) {
        guard let index = images.firstIndex(where: { $0.id == id }), case .failed = images[index].state else { return }
        // A refused upload is a finished record on the hub: the retry goes under a fresh id.
        images[index].id = Self.newID()
        images[index].state = .uploading
        start(images[index])
    }

    func remove(id: String) {
        guard let index = images.firstIndex(where: { $0.id == id }) else { return }
        uploads.removeValue(forKey: id)?.cancel()
        ChatAttachmentPrep.discard(images.remove(at: index).file)
    }

    /// The action was applied, or its draft was dismissed (sheet cancelled, composer gone): uploads in flight stop and
    /// every image's plaintext goes. Callers call it on both; an applied upload left on the hub goes with its sweep.
    func clear() {
        uploads.values.forEach { $0.cancel() }
        uploads = [:]
        images.forEach { ChatAttachmentPrep.discard($0.file) }
        images = []
        refusal = nil
    }

    /// The draft is gone for good: a library photo that finishes loading after this is not staged.
    func close() {
        closed = true
        clear()
    }

    /// Waits for every upload in flight (tests).
    func settled() async {
        while let task = uploads.values.first {
            await task.value
        }
    }

    private func stage(_ data: Data) {
        guard ChatAttachmentPrep.isImage(data) else {
            refusal = Self.notAnImage
            return
        }
        switch ChatAttachmentPrep.prepare(data: data, fileName: PastedImageName.for(data)) {
        case let .failure(rejection):
            refusal = rejection.message
        case let .success(prepared):
            do {
                let staged = try ChatAttachmentPrep.stage(prepared, in: staging)
                let thumbnail = ChatAttachmentPrep.jpeg(from: prepared.data, maxPixel: Self.thumbnailPixels).flatMap(UIImage.init(data:))
                let image = StagedImage(
                    id: Self.newID(), name: prepared.name, mime: prepared.mime, size: staged.size, file: staged.file, thumbnail: thumbnail
                )
                images.append(image)
                start(image)
            } catch {
                Self.logger.warning("image not staged: \(String(describing: type(of: error)), privacy: .public)")
                refusal = Self.couldNotUpload
            }
        }
    }

    private func start(_ image: StagedImage) {
        let payload = WorkbenchUploadPayload(
            uploadID: image.id, workbenchID: workbenchID, name: image.name, mime: image.mime, size: image.size,
            deviceID: deviceID(), hubID: hubID
        )
        uploads[image.id] = Task { [weak self, uploader] in
            let echo = await uploader.upload(payload, file: image.file)
            self?.finish(image.id, echo: echo)
        }
    }

    private func finish(_ id: String, echo: WorkbenchUploadPayload?) {
        uploads[id] = nil
        guard let index = images.firstIndex(where: { $0.id == id }) else { return }
        if echo?.status == .applied {
            images[index].state = .uploaded(id)
            // The hub holds it; a resend names the id, so the plaintext is not needed again.
            ChatAttachmentPrep.discard(images[index].file)
        } else {
            images[index].state = .failed(echo?.errorMessage ?? Self.couldNotUpload)
        }
    }

    private static func newID() -> String { UUID().uuidString.lowercased() }

    private static func read(_ url: URL) -> Data? {
        let scoped = url.startAccessingSecurityScopedResource()
        defer { if scoped { url.stopAccessingSecurityScopedResource() } }
        return try? Data(contentsOf: url)
    }
}

extension StagedImages {
    /// Where a hub's workbench images wait in plaintext before their upload (removed with the link).
    nonisolated static func stagingDirectory(hubID: String) -> URL {
        FileManager.default.temporaryDirectory.appendingPathComponent("workbench-images", isDirectory: true)
            .appendingPathComponent(hubID, isDirectory: true)
    }

    /// The images of drafts a kill cut short, plain and sealed: no draft outlives the app, so a launch removes them all.
    nonisolated static func clearLeftovers() {
        for directory in [stagingDirectory(hubID: "any"), WorkbenchUploadLedger.directory(hubID: "any")] {
            try? FileManager.default.removeItem(at: directory.deletingLastPathComponent())
        }
    }
}

extension HubSession {
    /// The workbench images' uploads; on our relay each one pushes the send queue.
    static func makeWorkbenchUploads(
        _ secure: SecureTransport,
        hubID: String,
        route: HubRoute?,
        live: (any LiveTransport)?
    ) -> WorkbenchUploadLedger {
        var sendNow: (@Sendable () async -> Void)?
        if case .hostedRelay? = route, let live { sendNow = { await live.sendNow() } }
        return WorkbenchUploadLedger(transport: secure, directory: WorkbenchUploadLedger.directory(hubID: hubID), sendNow: sendNow)
    }

    /// A fresh set of staged images for one workbench action on this hub, uploading through its relay feed.
    func stagedImages(workbenchID: Int64) -> StagedImages {
        StagedImages(
            workbenchID: workbenchID, hubID: hubID, deviceID: { [weak self] in self?.linkedDevice?.deviceID },
            uploader: workbenchUploads, staging: StagedImages.stagingDirectory(hubID: hubID)
        )
    }
}

/// The app's `WorkbenchUploading` (phone images spec §2): each image is sealed once (`WorkbenchUploader`) and sent,
/// then its echo awaited from the relay feed (`WorkbenchUploadAcking`), as the chat's uploads are. No echo within
/// `patience` answers nil, and the sealed record goes (a Retry takes a fresh upload id).
actor WorkbenchUploadLedger: WorkbenchUploading, WorkbenchUploadAcking {
    static let patience: Duration = .seconds(120)

    private let transport: SecureTransport
    private let directory: URL
    /// Pushes the send queue after a save: our relay's transport only queues one, and no action follows an upload to
    /// flush it (Send waits for the echo). Nil where a save sends itself (iCloud).
    private let sendNow: (@Sendable () async -> Void)?
    private var sealed: [String: WorkbenchUploader.Sealed] = [:]
    private var waiters: [String: CheckedContinuation<WorkbenchUploadPayload?, Never>] = [:]
    /// Echoes that came before their sender started waiting.
    private var early: [String: WorkbenchUploadPayload] = [:]
    private static let logger = Logger(subsystem: "WatchtowerMobile", category: "WorkbenchUploadLedger")

    /// Where a hub's sealed workbench images wait for their echo.
    static func directory(hubID: String) -> URL {
        FileManager.default.temporaryDirectory.appendingPathComponent("workbench-uploads", isDirectory: true)
            .appendingPathComponent(hubID, isDirectory: true)
    }

    init(transport: SecureTransport, directory: URL, sendNow: (@Sendable () async -> Void)? = nil) {
        self.transport = transport
        self.directory = directory
        self.sendNow = sendNow
    }

    func upload(_ payload: WorkbenchUploadPayload, file: URL) async -> WorkbenchUploadPayload? {
        let id = payload.uploadID
        do {
            let record: WorkbenchUploader.Sealed
            if let held = sealed[id] {
                record = held
            } else {
                try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
                let target = directory.appendingPathComponent(id + ".sealed")
                record = try await WorkbenchUploader.seal(payload, file: file, sealedFile: target, transport: transport)
                sealed[id] = record
            }
            // Removed (✕) while it was sealing: it does not go out.
            try Task.checkCancellation()
            try await WorkbenchUploader.send(record, transport: transport)
            // Not awaited: the patience below runs from here, however slow the network is.
            if let sendNow { Task { await sendNow() } }
        } catch {
            Self.logger.warning("workbench upload not sent: \(String(describing: type(of: error)), privacy: .public)")
            drop(id)
            early[id] = nil
            return nil
        }
        if let echo = early.removeValue(forKey: id) { return echo }
        let timer = Task { [weak self] in
            do { try await Task.sleep(for: Self.patience) } catch { return }
            await self?.giveUp(id)
        }
        let echo = await withCheckedContinuation { waiters[id] = $0 }
        timer.cancel()
        return echo
    }

    func applyEcho(_ upload: WorkbenchUploadPayload) async throws {
        guard upload.status != .pending, sealed[upload.uploadID] != nil else { return }
        drop(upload.uploadID)
        if let waiter = waiters.removeValue(forKey: upload.uploadID) {
            waiter.resume(returning: upload)
        } else {
            early[upload.uploadID] = upload
        }
    }

    private func giveUp(_ id: String) {
        drop(id)
        waiters.removeValue(forKey: id)?.resume(returning: nil)
    }

    private func drop(_ id: String) {
        if let held = sealed.removeValue(forKey: id) { try? FileManager.default.removeItem(at: held.sealedFile) }
    }
}
