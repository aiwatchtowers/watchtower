import Foundation
import WatchtowerHostedRelay

/// The link flow's side of the relay account and its deletion (#3349): a slot's removal, a told Mac's slot freed on a
/// Refused, and the links still finishing dropped by the wipe.
extension LinkingViewModel {
    /// `remove_slot` for the relay Mac `mac`. On failure the removal is kept for a retry at launch
    /// (`keepOnFailure`). True once the slot is free (`Ok` or `NOT_FOUND`). `ACCOUNT_DELETED` is no failure to retry:
    /// the account and its slots are gone, nothing is kept, and the deletion's wipe runs (`onRelayAccountDeleted`, not
    /// awaited: a slot removal inside the deletion's own run would wait for itself).
    func removeRelaySlot(_ mac: String, keepOnFailure: Bool) async -> Bool {
        do {
            try await relay.removeSlot(mac: mac)
            host?.forgetSlotRemoval(mac)
            return true
        } catch {
            if RelayAccountDeletion.meansDeleted(error) {
                Self.logger.notice("relay slot removal: the account was deleted")
                host?.forgetSlotRemoval(mac)
                if let wipe = onRelayAccountDeleted { Task { await wipe() } }
                return false
            }
            Self.logger.warning("relay slot removal failed: kept for the next launch")
            if keepOnFailure { host?.keepSlotRemoval(mac) }
            return false
        }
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
    /// goes with its keys and session, with no farewell and no slot freed (the account's slots went with it). Nothing
    /// resumes them afterwards, so no foreground makes a new identity for them.
    func dropRelayLinksInProgress() async {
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
