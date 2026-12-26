import Foundation
import os
import WatchtowerKit
import WatchtowerSync

/// The phone's workspace key ring (AOH Task 34 on the phone, spec §6.5): each whole read of `peer/<link>` opens this
/// phone's keyboxes `kb/<device id>/<epoch>` with its device agreement key, trusting the two hubs of the pair, and
/// adds the epochs it lacks; the ring is kept in the Keychain (`AOHWorkspaceKeyRingStore`) so a relaunch, or a
/// keybox the host deleted since, loses nothing. An epoch leaves only by `AOHKeyboxReader.retire` (older than every
/// box of this phone the read opened, and with no box of its own still in the zone: the hosts dropped it; a box that
/// does not open moves nothing and keeps its epoch) or by a Forget of the workspace.
///
/// Writer: the ring and its Keychain item are written only here, by `take` (from `refreshWorkspace`, after a read
/// whose pair is still the one on the phone) and `forget` (from `forgetWorkspace`), both on the main actor, so two
/// zone reads never interleave their writes; the later read's ring wins, and a read is whole, so it holds every box
/// the earlier one did. The hosts write the boxes; the phone never does.
///
/// Failure paths: a keybox that does not open (tampered, another hub's, renamed) or holds another key of a held
/// epoch is logged by its error class and skipped, the other boxes still open. The phone locked: the identity or
/// the stored ring cannot be read, nothing is taken this read, and the next one reads again. A Keychain write that
/// fails is logged, and the ring in memory still opens records this run; the next read writes it again. A
/// relaunch mid-read loses at most the keys of that read, which the next whole read takes again (adding a held key
/// is a no-op).
@MainActor
final class AOHWorkspaceKeys {
    private static let logger = Logger(subsystem: "WatchtowerMobile", category: "AOHWorkspaceKeys")

    private let keys: (any PhoneKeyStore)?
    private let store: AOHWorkspaceKeyRingStore?
    /// The link `ring` is of; nil before the first use and after a Forget.
    private var link: String?
    private var ring = AOHWorkspaceKeyRing()
    /// The stored ring of `link` was read (or none was stored, or it was unreadable): a save may replace it. false
    /// while the phone is locked, so a save never writes over keys it could not read.
    private var loaded = false
    /// The ring holds keys the Keychain item lacks (a save failed, or waited for `loaded`).
    private var unsaved = false

    /// `keys` nil (the demo, tests that do not read keyboxes) takes nothing; `store` nil keeps the ring in memory.
    init(keys: (any PhoneKeyStore)?, store: AOHWorkspaceKeyRingStore?) {
        self.keys = keys
        self.store = store
    }

    /// The ring for `link` (the stored one merged in once the phone can read it).
    func ring(link: String) -> AOHWorkspaceKeyRing {
        select(link)
        return ring
    }

    /// Takes this phone's keyboxes from a whole read of the pair's zone into the ring and keeps it.
    func take(_ records: [AOHPeerZoneRecord], pair: AOHWorkspacePair) {
        select(pair.workspaceLinkID)
        guard let keys else { return }
        let identity: DeviceIdentityKeys
        do {
            guard let held = try keys.existingIdentity() else {
                Self.logger.info("no device identity: the workspace keyboxes are not read")
                return
            }
            identity = held
        } catch {
            Self.logger.info("the device identity is not readable now (\(Self.kind(error), privacy: .public)); keyboxes wait")
            return
        }
        let writers = [pair.primaryHubID, pair.aohHubID].compactMap { hubID -> AOHKeyboxWriter? in
            guard let key = try? keys.hubSigningKey(hubID) else { return nil }
            return AOHKeyboxWriter(hubID: KeyDerivation.deviceID(signingPublicKey: key), signingKey: key)
        }
        let boxes = records.map { (name: $0.name, sealed: $0.sealed) }
        var next = ring
        let read = AOHKeyboxReader.read(
            boxes, member: identity.deviceID, recipients: [identity.agreement], writers: writers, into: &next
        ) { _, error in
            Self.logger.error("a workspace keybox was skipped: \(String(describing: error), privacy: .public)")
        }
        let added = read.added
        let retired = AOHKeyboxReader.retire(opened: read.opened, named: read.named, ring: &next)
        if !added.isEmpty || !retired.isEmpty {
            ring = next
            unsaved = true
            Self.logger.info("workspace keys: \(added.count) added, \(retired.count) retired")
        }
        if unsaved { save() }
    }

    /// The workspace ended on this phone (a Forget): its keys go, in memory and in the Keychain.
    func forget() {
        link = nil
        ring = AOHWorkspaceKeyRing()
        loaded = false
        unsaved = false
        do {
            try store?.delete()
        } catch {
            Self.logger.error("the workspace keys were not deleted (\(Self.kind(error), privacy: .public))")
        }
    }

    private func select(_ link: String) {
        if self.link != link {
            self.link = link
            ring = AOHWorkspaceKeyRing()
            loaded = false
            unsaved = false
        }
        guard !loaded, let store else { return }
        do {
            for key in try store.load(link: link)?.keys ?? [] where ring.key(epoch: key.epoch) == nil {
                ring.add(key)
            }
            loaded = true
        } catch KeyStoreError.locked {
            // Read again on the next use; the ring in memory serves meanwhile.
        } catch {
            Self.logger.error("the stored workspace keys are unreadable (\(Self.kind(error), privacy: .public)); replaced on the next change")
            loaded = true
        }
    }

    private func save() {
        guard let store, let link else { return }
        guard loaded else {
            Self.logger.info("the stored workspace keys are not readable now; the new keys stay in memory")
            return
        }
        do {
            try store.save(ring, link: link)
            unsaved = false
        } catch {
            Self.logger.error("the workspace keys were not kept (\(Self.kind(error), privacy: .public)); in memory, saved again next read")
        }
    }

    /// The error's type, never its content.
    private static func kind(_ error: any Error) -> String {
        if let error = error as? KeyStoreError { return String(describing: error) }
        return String(describing: type(of: error))
    }
}
