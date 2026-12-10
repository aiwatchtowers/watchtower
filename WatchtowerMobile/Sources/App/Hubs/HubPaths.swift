import Foundation
import WatchtowerSync

/// Where one hub's files live (multi-hub spec §5.1): the replica under the
/// app group (the extensions may read it), the transport store and the
/// registry under the app's own Application Support (CKSyncEngine and the
/// heartbeat write them at any moment, and a lock on an app-group file at
/// suspension kills the app: 0xdead10cc, #232), the audio under
/// `phone-recordings`. The hold stays shared across hubs.
struct HubPaths {
    /// `AppEnvironment.appGroupDirectory()` (or a test directory).
    let groupDirectory: URL
    /// `AppEnvironment.applicationSupportDirectory()` (or a test directory).
    let localDirectory: URL
    /// `PhoneRecorderController.defaultDirectory()`: `phone-recordings`.
    let recordingsBase: URL

    var registryPath: String { localDirectory.appendingPathComponent("hubs.sqlite").path }

    /// A hub id is a path component of every hub file (and a removal
    /// deletes those directories recursively): it must be a plain name —
    /// not empty, no `/`, `\` or NUL, not starting with `.` (so never `.`
    /// or `..`). The link flow refuses a code with any other.
    static func isValidHubID(_ hubID: String) -> Bool {
        !hubID.isEmpty
            && !hubID.hasPrefix(".")
            && !hubID.contains { $0 == "/" || $0 == "\\" || $0 == "\u{0}" }
    }

    var holdDirectory: URL { recordingsBase.appendingPathComponent(".held", isDirectory: true) }

    func hubDirectory(_ hubID: String) -> URL {
        groupDirectory.appendingPathComponent("hubs", isDirectory: true).appendingPathComponent(hubID, isDirectory: true)
    }

    func localHubDirectory(_ hubID: String) -> URL {
        localDirectory.appendingPathComponent("hubs", isDirectory: true).appendingPathComponent(hubID, isDirectory: true)
    }

    func replicaPath(_ hubID: String) -> String { hubDirectory(hubID).appendingPathComponent("replica.sqlite").path }

    /// The CloudKit transport store (today's file).
    func transportStorePath(_ hubID: String) -> String {
        transportStorePath(hubID, route: .cloudKit(.private))
    }

    /// Each route has its own transport store (R12): a store is bound to one route, so a hub that moves between
    /// CloudKit and the relay keeps both files, each with its own tokens and queue.
    func transportStorePath(_ hubID: String, route: HubRoute) -> String {
        let name = switch route {
        case .cloudKit: AppEnvironment.transportStoreFileName
        case .hostedRelay: AppEnvironment.relayTransportStoreFileName
        }
        return localHubDirectory(hubID).appendingPathComponent(name).path
    }

    /// The phone's offline copy of this hub's chats (iPhone chat spec §6.4): in the local hub folder, so it goes
    /// with the link (`removeHubFiles`).
    func chatCopyPath(_ hubID: String) -> String {
        localHubDirectory(hubID).appendingPathComponent(ChatOfflineCopy.fileName).path
    }

    /// The chat and workbench images a hub keeps under the temporary folder: plaintext waiting to upload, sealed
    /// uploads waiting for their echo. Removed with the link.
    static func chatTempDirectories(_ hubID: String) -> [URL] {
        [
            ChatAttachmentPrep.stagingDirectory(hubID: hubID), ChatUploadLedger.directory(hubID: hubID),
            StagedImages.stagingDirectory(hubID: hubID), WorkbenchUploadLedger.directory(hubID: hubID)
        ]
    }

    func recordingsDirectory(_ hubID: String) -> URL {
        recordingsBase.appendingPathComponent("hubs", isDirectory: true).appendingPathComponent(hubID, isDirectory: true)
    }

    /// Creates the hub's three directories, each class C (mobile E2E D8):
    /// the replica, the transport store and sealed recordings hold
    /// ciphertext that background work reaches after the first unlock, and
    /// every file created in them inherits the class.
    func prepare(_ hubID: String) throws {
        precondition(Self.isValidHubID(hubID), "not a hub id: \(hubID.debugDescription)")
        for directory in [hubDirectory(hubID), localHubDirectory(hubID), recordingsDirectory(hubID)] {
            try FileProtection.protectDirectory(directory)
        }
    }

    /// Deletes the hub's directories. Call only after its recordings were
    /// handed to the hold and its session shut down.
    func removeHubFiles(_ hubID: String) throws {
        precondition(Self.isValidHubID(hubID), "not a hub id: \(hubID.debugDescription)")
        for directory in [hubDirectory(hubID), localHubDirectory(hubID), recordingsDirectory(hubID)] + Self.chatTempDirectories(hubID)
        where FileManager.default.fileExists(atPath: directory.path) {
            try FileManager.default.removeItem(at: directory)
        }
    }

    /// Hub directories present on disk, in the group or the local tree
    /// (orphans are those without a row); hidden names and any other that
    /// is not a hub id are left alone.
    func hubIDsOnDisk() throws -> [String] {
        var ids = Set<String>()
        for base in [groupDirectory, localDirectory] {
            let hubs = base.appendingPathComponent("hubs", isDirectory: true)
            guard FileManager.default.fileExists(atPath: hubs.path) else { continue }
            ids.formUnion(try FileManager.default.contentsOfDirectory(atPath: hubs.path).filter(Self.isValidHubID))
        }
        return ids.sorted()
    }
}
