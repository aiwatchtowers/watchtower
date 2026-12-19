import Foundation
import WatchtowerSync

/// The phone's workspace key ring in the Keychain (always-on hub spec §6.5): one item for the workspace link it was
/// read for, so the epochs the keyboxes gave survive a relaunch and a keybox the host already deleted. A secret,
/// so `whenUnlocked`, in the app's private group like every other key. The app's `AOHWorkspaceKeys` is its only
/// user; it reads it once per link and writes it after a zone read changed the ring.
public struct AOHWorkspaceKeyRingStore: Sendable {
    public static let account = "aoh.workspace.ring.v1"

    /// The stored item is not a ring this code wrote: treated as none, the next save replaces it.
    public struct Corrupt: Error, Equatable {}

    private let backend: any KeychainBackend
    private let group: String?

    public init(backend: any KeychainBackend, group: String?) {
        self.backend = backend
        self.group = group
    }

    /// The ring stored for `link`; nil when none is stored or the stored one is another link's. Throws
    /// `KeyStoreError.locked` while the phone is locked (the caller keeps its ring and reads again later) and
    /// `Corrupt` for an item it cannot read.
    public func load(link: String) throws -> AOHWorkspaceKeyRing? {
        guard let data = try backend.read(account: Self.account, group: group) else { return nil }
        guard let stored = try? JSONDecoder().decode(Stored.self, from: data) else { throw Corrupt() }
        guard stored.link == link else { return nil }
        var keys: [AOHWorkspaceKey] = []
        for key in stored.keys {
            guard let id = UUID(uuidString: key.id), let made = AOHWorkspaceKey(id: id, epoch: key.epoch, secret: key.secret)
            else { throw Corrupt() }
            keys.append(made)
        }
        return AOHWorkspaceKeyRing(keys)
    }

    /// Replaces the stored ring with `ring` of `link`.
    public func save(_ ring: AOHWorkspaceKeyRing, link: String) throws {
        let stored = Stored(link: link, keys: ring.keys.map { key in
            Stored.Key(id: key.id.uuidString, epoch: key.epoch, secret: key.secret.withUnsafeBytes { Data($0) })
        })
        try backend.write(
            try JSONEncoder().encode(stored), account: Self.account, access: .whenUnlocked, group: group,
            dataProtection: true
        )
    }

    public func delete() throws {
        try backend.delete(account: Self.account, group: group)
    }

    private struct Stored: Codable {
        struct Key: Codable {
            let id: String
            let epoch: UInt32
            let secret: Data
        }

        let link: String
        let keys: [Key]
    }
}
