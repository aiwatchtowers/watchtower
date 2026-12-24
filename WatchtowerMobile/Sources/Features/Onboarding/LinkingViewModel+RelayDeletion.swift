import Foundation
import WatchtowerHostedRelay

/// The link flow's side of the relay account and its deletion (#3349): a slot's removal, a told Mac's slot freed on a
/// Refused, and the links still finishing dropped by the wipe.
extension LinkingViewModel {
    /// `remove_slot` for the relay Mac `mac`. On failure the removal is kept for a retry at launch
    /// (`keepOnFailure`). True once the slot is free (`Ok` or `NOT_FOUND`). `ACCOUNT_DELETED` is no failure to retry:
    /// the account and its slots are gone, nothing is kept, and the deletion's wipe runs (`wipeDeletedAccount`).
    func removeRelaySlot(_ mac: String, keepOnFailure: Bool) async -> Bool {
        let wipes = relayWipes
        do {
            try await relay.removeSlot(mac: mac)
            host?.forgetSlotRemoval(mac)
            return true
        } catch {
            if RelayAccountDeletion.meansDeleted(error) {
                Self.logger.notice("relay slot removal: the account was deleted")
                host?.forgetSlotRemoval(mac)
                wipeDeletedAccount(askedAt: wipes)
                return false
            }
            Self.logger.warning("relay slot removal failed: kept for the next launch")
            if keepOnFailure { host?.keepSlotRemoval(mac) }
            return false
        }
    }

    /// The relay answered `ACCOUNT_DELETED` to a call sent at `wipes`: the deletion's wipe runs (`onRelayAccountDeleted`,
    /// not awaited: a slot removal inside the deletion's own run would wait for itself). An answer that comes after a
    /// wipe is of the deleted account, not of one bought or restored since: it wipes nothing.
    func wipeDeletedAccount(askedAt wipes: Int) {
        guard wipes == relayWipes, let wipe = onRelayAccountDeleted else { return }
        Task { await wipe() }
    }

    /// A local link record names the relay Mac `mac`: a registry row, a promoted link in any state, or the pending one.
    func localLinkNames(_ mac: String) -> Bool {
        (host?.linkedHubs() ?? []).contains { $0.link.names(relayMac: mac) }
            || store.promoted.values.contains { $0.macDeviceID == mac }
            || store.pending?.link.names(relayMac: mac) == true
    }

    /// Whether a Remove confirmed for a row of `kind` still does what it said. A link to `mac` made or named since (an
    /// upgrade that took the slot while the alert was open) is not ended on it: the row drops its failure and asks again.
    /// A link that went since leaves only its slot to free, which was confirmed too.
    func stillConfirmed(_ kind: RelaySlotsModel.Kind, for mac: String) -> Bool {
        let now = RelaySlotsModel.kind(of: mac, links: links, promoted: promotedLinks)
        guard now != .unknown, now != kind else { return true }
        relaySlots.pinned[mac] = nil
        if relaySlots.failed == mac { relaySlots.failed = nil }
        return false
    }

    /// A Mac the deletion told, unlinked on a Refused: its slot freed the way an unlink frees it, after the farewell's
    /// read pause with the removal kept first (a kill there frees it at the next launch). A Mac linked again meanwhile
    /// keeps its slot. True once the slot is free.
    func freeToldSlot(_ mac: String) async -> Bool {
        await pauseForTheFarewell(beforeFreeing: mac)
        if localLinkNames(mac) {
            host?.forgetSlotRemoval(mac)
            return true
        }
        return await removeRelaySlot(mac, keepOnFailure: true)
    }

    /// The account's wipe: each confirmed Relay link still finishing stops (an attempt on the wire lands first) and
    /// goes with its keys and session, with no farewell and no slot freed (the account's slots went with it). A pending
    /// link through a Relay pairing slot goes too (its keys may have arrived: the launch would confirm it). Nothing
    /// resumes them afterwards, so no foreground makes a new identity for them.
    ///
    /// The slots screen open from the Relay card empties: its towers were the deleted account's.
    /// One open for a finishing link (Manage Macs) closes: the link went.
    func dropRelayLinksInProgress() async {
        relayWipes += 1
        if relaySlots.managing {
            relaySlots = RelaySlotsState(managing: true)
        } else if relaySlots.finishing != nil {
            relaySlots = RelaySlotsState()
        }
        if let pending = store.pending, pending.relaySlot != nil, store.promoted[pending.link.hubID] == nil {
            let hubID = pending.link.hubID
            store.pending = nil
            if host?.linkedHubs().contains(where: { $0.hubID == hubID }) == false {
                _ = await host?.removeHub(hubID, keepRecordings: true, farewell: nil)
                removeKeys(hubID)
            }
        }
        for hubID in store.promoted.keys.sorted() {
            await resumer.stop(hubID)
            store.removePromoted(hubID)
            resumer.forget(hubID)
            _ = await host?.removeHub(hubID, keepRecordings: true, farewell: nil)
            removeKeys(hubID)
        }
        refreshLinks()
    }
}
