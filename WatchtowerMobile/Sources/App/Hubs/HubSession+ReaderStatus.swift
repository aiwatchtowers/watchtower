import Foundation
import os
import WatchtowerSync

// The relay reader status of a session (relay client Phase 5): the link's term, a lost slot, and the `hub_on_relay`
// sighting `runsOnRelay()` reads.

private let readerStatusLogger = Logger(subsystem: "WatchtowerMobile", category: "HubSession")

extension HubSession {
    /// Opens the hub's transport marker read straight from the relay's data zone; nil when it does not open or is no
    /// marker (logged by error type only). The hub writes one there at every switch, while iCloud's data zone keeps the
    /// marker of the hub's earlier move to the relay for good (#4056).
    ///
    /// Checked: the hub's signature, the hub id, and the AEAD under an epoch key this phone holds. Not checked, unlike
    /// the replica's own records: the (epoch, seq) rollback guard, as this read has no stored row to compare with. The
    /// relay can therefore replay an older marker the hub signed; toward iCloud it releases the upgrade only when its
    /// epoch is above the stored iCloud marker's (`runsOnRelay(relayMarker:)`) and not below `keybox`'s.
    ///
    /// `keybox` is this phone's keybox of the same read. Sealed in an epoch above the marker's, it was written after the
    /// hub went back to the relay, whose own marker did not land there yet: the marker is out of date, so nil.
    func openRelayMarker(_ record: CloudRecord, leftBehind keybox: Data) -> TransportMarker? {
        guard let keyStore, let device = linkedDevice.flatMap({ UUID(uuidString: $0.deviceID) }) else { return nil }
        do {
            let opener = EnvelopeReplicaOpener(hubID: hubID, deviceID: device, keys: keyStore)
            let frame = try opener.open(wireName: record.recordName, envelope: record.payload)
            guard frame.kind == TransportMarker.kind, frame.id == TransportMarker.recordName else { return nil }
            let marker = try TransportMarker.decode(frame.payload)
            let written = try opener.verify(wireName: Keybox.recordName(deviceID: device.uuidString), envelope: keybox)
            guard written.epoch <= marker.epoch else {
                readerStatusLogger.notice("relay transport marker is older than the keybox there; it does not count")
                return nil
            }
            return marker
        } catch {
            readerStatusLogger.warning("relay transport marker does not open: \(String(describing: type(of: error)), privacy: .public)")
            return nil
        }
    }

    /// The link's term in the foreground (relay client Phase 5, Task 17, S60): once due (`RelayTerm.isDue`) and with no
    /// recording held by this hub's recorder, `check` reads the account for this Mac (`RelayAccountCenter.termCheck`).
    /// A refusal that stands is written as the term's first read and ends nothing; a later one at least
    /// `RelayTerm.secondReadAfter` after it answers true: the caller ends the link. Anything else waits for a later
    /// foreground; the first read stays on the row across launches.
    func runTerm(
        now: @MainActor () -> Date,
        check: (_ mac: String, _ purchaseHolds: @escaping @MainActor () -> Bool) async -> RelayAccountCenter.TermAnswer
    ) async -> Bool {
        guard let link = linkOnRow?(), RelayTerm.isDue(link, now: now()), let mac = link.relayMacDeviceID else { return false }
        guard !recorder.holdsMicrophoneOrScreen else { return false }
        // Asked after the read, on the row as the read left it (review I1).
        let holds: @MainActor () -> Bool = { [weak self] in self?.linkOnRow?().map(RelayTerm.purchaseHolds) ?? false }
        guard await check(mac, holds) == .refusalStands else { return false }
        // Read again after the account call: the read may have cleared the mark or changed its cause.
        guard var fresh = linkOnRow?(), var refused = fresh.relayRefused else { return false }
        guard let first = refused.termReadAt else {
            refused.termReadAt = now()
            fresh.relayRefused = refused
            if writeLinkOnRow?(fresh) != true { readerStatusLogger.error("the term's first read was not saved") }
            return false
        }
        return now().timeIntervalSince(first) >= RelayTerm.secondReadAfter
    }

    /// The relay account answered with this hub's Mac in none of this phone's slots while it is on the relay (relay
    /// client Phase 5, `RelayAccountCenter`): `TransportFollowerPolicy.decide(.slotLost)` withdraws its unechoed
    /// actions and, with an iCloud route, moves there.
    func relaySlotLost() async {
        await transportRequester?.slotLost()
    }

    func relaySlotLostByDeletion(by reason: String) async {
        await transportRequester?.slotLost(by: reason)
    }

    /// The relay account deletion moved this hub's row to iCloud while no session ran (`LinkRecord.relayActionsOwed`,
    /// #3349, C4): its relay actions with no echo are listed as Not delivered, as the slot loss lists them for a running
    /// session; then the mark goes. The relay account and its mailboxes are gone, so none of them is ever written there
    /// again, and none may go out over iCloud unasked. The outbox started held (`heldUntilListed`, F4) and stays so
    /// until the listing and the mark's removal both succeeded: an action queued meanwhile waits, and only the ones
    /// below the cutoff (`LinkRecord.relayActionsBelow`, saved before the listing) are listed, now or at a later open
    /// that retries. A cutoff, a listing or a clear that fails keeps the mark and the hold for this session; the next
    /// transport start lists again (rows already listed stay so).
    func listRelayActionsOwed() async {
        var link: LinkRecord
        switch rowRead() {
        case .failed:
            // The registry could not be read: whether anything is owed is unknown, so the hold this session opened on
            // stays (the next transport start reads again).
            readerStatusLogger.error("relay deletion: the row not readable, flushes stay held")
            return
        case .row(let read):
            guard let read, read.relayActionsOwed else {
                // Nothing is owed (or the mark this session opened on has gone since): no hold of this kind stays.
                await outbox.releaseListedHold()
                return
            }
            link = read
        }
        let below: UInt64
        if let kept = link.relayActionsBelow ?? relayActionsCutoff {
            below = kept
        } else {
            // The mark came after this session opened (its link owed none), or its seq was not read then: hold, and the
            // cutoff is the outbox's now.
            await outbox.holdUntilListed()
            guard let read = try? store.nextActionSeq() else {
                readerStatusLogger.error("relay deletion: no cutoff read, flushes held")
                return
            }
            // The row may have changed while the hold was awaited: the cutoff is written on it as it is now, and a
            // cutoff another writer saved first wins (M4).
            switch rowRead() {
            case .failed:
                readerStatusLogger.error("relay deletion: the row not readable, flushes held")
                return
            case .row(let fresh):
                guard let fresh, fresh.relayActionsOwed else {
                    await outbox.releaseListedHold()
                    return
                }
                link = fresh
                below = fresh.relayActionsBelow ?? read
            }
        }
        if link.relayActionsBelow == nil {
            link.relayActionsBelow = below
            guard writeLinkOnRow?(link) == true else {
                readerStatusLogger.error("relay deletion: the cutoff not saved, flushes held")
                return
            }
        }
        do {
            let listed = try await outbox.listUnechoedAsUndelivered(reason: .refused, below: below)
            readerStatusLogger.notice("relay deletion: \(listed, privacy: .public) relay actions listed as not delivered")
        } catch {
            readerStatusLogger.error("relay deletion: relay actions not listed, flushes held")
            return
        }
        link.relayActionsOwed = false
        link.relayActionsBelow = nil
        guard writeLinkOnRow?(link) == true else {
            readerStatusLogger.error("relay deletion: the listed mark not cleared, flushes held")
            return
        }
        await outbox.releaseListedHold()
    }

    private enum RowRead {
        case row(LinkRecord?)
        case failed
    }

    /// The hub's row now, a failed read told from a hub with no link.
    private func rowRead() -> RowRead {
        if let readLinkOnRow {
            do { return .row(try readLinkOnRow()) } catch { return .failed }
        }
        return .row(linkOnRow?())
    }

    /// The Mac's relay device id while this session runs over the relay; nil on iCloud.
    var relayMacDeviceID: String? {
        if case .hostedRelay(let mac) = route { return mac }
        return nil
    }
}

/// Whether a `hub_on_relay` control was read, set from the relay feed's actor.
final class HubOnRelaySighting: @unchecked Sendable {
    private let lock = NSLock()
    private var value = false

    var seen: Bool { lock.withLock { value } }

    func note() {
        lock.withLock { value = true }
    }

    /// The hub moved on since: the sighting no longer holds (`HubSession.forgetHubOnRelay`).
    func forget() {
        lock.withLock { value = false }
    }
}

extension HubSession {
    /// The relay feed: echoes, controls, and a `hub_on_relay` noted in `sighting`.
    static func makeFeed(
        _ secure: SecureTransport,
        _ store: ReplicaStore,
        _ outbox: ActionOutbox,
        _ uploader: RecordingUploader,
        _ chatUploads: ChatUploadLedger,
        _ workbenchUploads: WorkbenchUploadLedger,
        _ hydrate: @escaping @Sendable () async -> Void,
        _ sighting: HubOnRelaySighting
    ) -> RelayFeed {
        RelayFeed(
            transport: secure, store: store, outbox: outbox, uploads: uploader, chatUploads: chatUploads, workbenchUploads: workbenchUploads,
            onActionApplied: hydrate,
            onHubOnRelay: sighting.note
        )
    }
}
