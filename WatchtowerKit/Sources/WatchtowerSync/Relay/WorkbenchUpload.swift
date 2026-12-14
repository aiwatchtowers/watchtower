import Foundation

/// Lifecycle of one workbench image travelling to the hub: `pending` as the phone writes it, `applied` or `failed`
/// (with `reason` and `error_message`) as the hub rewrites the same record.
public typealias WorkbenchUploadStatus = ChatAttachmentUploadStatus

/// The descriptor of one image the phone attaches to a workbench action (workchat line, session start, new
/// target; phone image paste spec §3), the payload of the `workbench_upload` relay record `wbupload-<upload_id>`.
/// The image rides next to it as the record's sealed asset. The Go hub's
/// `internal/hub/actions/workbench_upload.go` reads it; the `workbench_upload` section of
/// `link/hub_contract_cases.json` pins both. The action that uses the image names `upload_id` once the echo is
/// `applied`.
public struct WorkbenchUploadPayload: Codable, Equatable, Sendable {
    /// The plain name prefix; the hub answers under the same name.
    public static let recordNamePrefix = "wbupload-"

    /// Client-generated upload id (a UUID string on the phone), stored lowercased: the hub takes lowercase ids only,
    /// so two ids never name one file on a case-insensitive volume.
    public let uploadID: String
    public let workbenchID: Int64
    public let name: String
    public let mime: String
    /// The image's size in bytes.
    public let size: Int64
    /// The linked phone that uploads; an action naming the upload must come from the same phone.
    public let deviceID: String?
    /// The hub the phone addressed; nil is not checked.
    public let hubID: String?
    public var status: WorkbenchUploadStatus
    /// Closed code the hub writes on `failed`; one this build does not know decodes as nil.
    public var reason: ActionReason?
    /// What the hub says on `failed`, shown as it is.
    public var errorMessage: String?

    public var recordName: String { Self.recordNamePrefix + uploadID }

    enum CodingKeys: String, CodingKey {
        case uploadID = "uploadId"
        case workbenchID = "workbenchId"
        case name, mime, size
        case deviceID = "deviceId"
        case hubID = "hubId"
        case status
        case reason
        case errorMessage
    }

    public init(
        uploadID: String,
        workbenchID: Int64,
        name: String,
        mime: String,
        size: Int64,
        deviceID: String? = nil,
        hubID: String? = nil
    ) {
        self.uploadID = uploadID.lowercased()
        self.workbenchID = workbenchID
        self.name = name
        self.mime = mime
        self.size = size
        self.deviceID = deviceID
        self.hubID = hubID
        self.status = .pending
        self.reason = nil
        self.errorMessage = nil
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        uploadID = try c.decode(String.self, forKey: .uploadID)
        workbenchID = try c.decode(Int64.self, forKey: .workbenchID)
        name = try c.decode(String.self, forKey: .name)
        mime = try c.decode(String.self, forKey: .mime)
        size = try c.decode(Int64.self, forKey: .size)
        deviceID = try c.decodeIfPresent(String.self, forKey: .deviceID)
        hubID = try c.decodeIfPresent(String.self, forKey: .hubID)
        status = try c.decode(WorkbenchUploadStatus.self, forKey: .status)
        reason = try c.decodeIfPresent(String.self, forKey: .reason).flatMap(ActionReason.init(rawValue:))
        errorMessage = try c.decodeIfPresent(String.self, forKey: .errorMessage)
    }
}

/// The seam through which `RelayFeed` hands `workbench_upload` echoes (`applied` or `failed`) onward, with the
/// `ChatAttachmentAcking` delivery contract: called for every decodable non-pending echo before the relay token is
/// stored, so it must be idempotent per record.
public protocol WorkbenchUploadAcking: Sendable {
    func applyEcho(_ upload: WorkbenchUploadPayload) async throws
}

/// Seals and sends one workbench image, as `ChatAttachmentUploader` does a chat file: the image is encrypted to
/// `sealedFile` under a fresh asset key and the descriptor record is sealed with it. The caller keeps the returned
/// `Sealed` until the echo and sends the same one again on a retry of a lost send; the hub answers an upload it
/// already stored with the same echo, so a resend never stores an image twice.
public enum WorkbenchUploader {
    public struct Sealed: Sendable {
        /// The wire record (kind `wt`, the envelope, the sealed asset attached).
        public let record: CloudRecord
        public let sealedFile: URL
    }

    /// Encrypts `file` to `sealedFile` and seals the descriptor with its asset descriptor. A locked keychain throws
    /// `SecureTransportError.keysUnavailable` before the file is encrypted; a failure leaves no sealed file.
    public static func seal(
        _ payload: WorkbenchUploadPayload,
        file: URL,
        sealedFile: URL,
        transport: SecureTransport,
        modifiedAt: Date = Date()
    ) async throws -> Sealed {
        let plain = try CloudRecordFactory.record(for: payload, modifiedAt: modifiedAt, assetFileURL: nil)
        // The opaque name needs `K_meta`: fail before a large file is encrypted for nothing.
        _ = try transport.wireName(for: plain)
        let descriptor = try ChunkedAssetCipher.encryptFile(at: file, to: sealedFile)
        do {
            let wire = try await transport.seal(CloudRecord(
                recordName: plain.recordName, zone: plain.zone, kind: plain.kind, modifiedAt: plain.modifiedAt,
                payload: plain.payload, assetFileURL: sealedFile, asset: descriptor))
            return Sealed(record: wire, sealedFile: sealedFile)
        } catch {
            // The asset key dies with this call, so a sealed file without its envelope is useless.
            try? FileManager.default.removeItem(at: sealedFile)
            throw error
        }
    }

    public static func send(_ sealed: Sealed, transport: SecureTransport) async throws {
        try await transport.saveSealed([sealed.record])
    }
}
