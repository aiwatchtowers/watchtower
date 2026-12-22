import Foundation
import os

/// The Macs' side of a relay account deletion, over the link flow and its host (`AppRoot`). A relay-only Mac is a
/// registry row on a relay route with no iCloud route to go to (`LinkRecord.otherRoute` nil, or an iCloud route only
/// the owner's Apple ID opens while the phone is on another or on none it can read: `movesToICloud`), in any state: one that unlinked this phone itself needs no word and counts as told. A Mac on the relay that also
/// has an iCloud route is an iCloud Mac: it is not told, stays linked and lapses to iCloud. The links still being
/// finished (`LinkStore.promoted`) are not on the list: the wipe drops them (`dropLinksInProgress`).
@MainActor
final class RelayDeletionLinks: RelayDeletionTowers {
    private weak var linking: LinkingViewModel?
    private let targets: @MainActor () -> [any RelayLapseTarget]
    /// The iCloud account the last `split` read, kept for the wipe's `lapseICloudMacs` (M3): the Macs it moves to
    /// iCloud are the ones that split counted as iCloud Macs, on one read. Taken by the lapse.
    private var splitRead: AccountRead?
    nonisolated private static let logger = Logger(subsystem: "WatchtowerMobile", category: "RelayDeletion")

    init(linking: LinkingViewModel, targets: @escaping @MainActor () -> [any RelayLapseTarget]) {
        self.linking = linking
        self.targets = targets
    }

    private var rows: [HubRow] { linking?.host?.linkedHubs() ?? [] }

    /// The Mac's row on its relay route: the one a farewell goes over.
    private func relayRow(_ mac: RelayDeletionMac) -> HubRow? {
        rows.first { $0.link.route == .hostedRelay(macDeviceID: mac.relayID) }
    }

    /// The Mac's row by its relay id, on whichever route it is now (H3): a link moved back to iCloud keeps the id.
    private func row(_ mac: RelayDeletionMac) -> HubRow? {
        rows.first { $0.link.relayMacDeviceID == mac.relayID }
    }

    func relayOnlyMacs() async -> [RelayDeletionMac] {
        await split().relayOnly
    }

    func split() async -> (relayOnly: [RelayDeletionMac], onICloud: [String]) {
        let account = await accountIfAsked()
        splitRead = AccountRead(account: account)
        var relayOnly: [RelayDeletionMac] = []
        var onICloud: [String] = []
        for row in rows {
            if case .hostedRelay(let mac) = row.link.route, !Self.movesToICloud(row.link, account: account) {
                relayOnly.append(RelayDeletionMac(relayID: mac, name: row.link.macName))
            } else {
                onICloud.append(row.link.macName)
            }
        }
        return (relayOnly, onICloud)
    }

    func macs(relayIDs: [String]) -> [RelayDeletionMac] {
        rows.compactMap { row in
            guard let mac = row.link.relayMacDeviceID, relayIDs.contains(mac) else { return nil }
            return RelayDeletionMac(relayID: mac, name: row.link.macName)
        }
    }

    /// Whether a link on the relay goes to iCloud when its relay ends, the test the follower moves it by
    /// (`TransportFollower.ownerAccountDecides`): it has an iCloud route, and a link made over a Relay pairing slot (no
    /// `userRecordName`, a named owner) has it only on the owner's Apple ID. Another account leaves it with no route:
    /// it is relay-only. An account that cannot be read (`nil`) counts as another one: the follower does not move on
    /// it, and the owner is warned of more Macs going, never fewer (#3349, F1).
    private static func movesToICloud(_ link: LinkRecord, account: String??) -> Bool {
        guard link.otherRoute != nil else { return false }
        guard link.userRecordName.isEmpty, !link.ownerName.isEmpty else { return true }
        guard case .some(.some(let account)) = account else { return false }
        return account == link.ownerName
    }

    /// One read of the phone's iCloud account (`accountIfAsked`).
    private struct AccountRead {
        let account: String??
    }

    /// The phone's iCloud account, read only when a link on the relay depends on it (`movesToICloud`); `.none` when
    /// none does, `.some(nil)` when it cannot be read.
    private func accountIfAsked() async -> String?? {
        let asks = rows.contains { $0.link.otherRoute != nil && $0.link.userRecordName.isEmpty && !$0.link.ownerName.isEmpty }
        guard asks, let linking else { return .none }
        return .some(await linking.currentAccount())
    }

    /// A farewell already kept for the Mac goes again; else one is sealed and kept first, so a kill mid-send leaves it
    /// for `dropFarewell` or the wipe's `dropPending`.
    func sendFarewell(_ mac: RelayDeletionMac) async -> Bool {
        guard let linking, let host = linking.host, let row = relayRow(mac) else { return false }
        guard row.state == .linked else { return true }
        let route = row.link.route
        if let kept = host.pendingFarewells().first(where: { $0.hubID == row.hubID && $0.route == route }) {
            return await host.resendFarewell(kept)
        }
        guard let device = linking.identity.linkedDevice(for: row.link),
              let record = try? linking.deviceRecord(hubID: row.hubID, for: device, linkNonce: nil, unlinked: true),
              let sealed = await host.sealFarewell(hubID: row.hubID, route: route, record: record) else {
            Self.logger.error("relay deletion: a Mac's farewell not sealed")
            return false
        }
        let farewell = PendingFarewell(
            hubID: row.hubID, route: route, userRecordName: row.link.userRecordName, record: sealed,
            since: linking.clock.now()
        )
        guard host.keepFarewell(farewell) else { return false }
        return await host.resendFarewell(farewell)
    }

    func dropFarewell(relayID: String) {
        guard let host = linking?.host else { return }
        for farewell in host.pendingFarewells() where farewell.route == .hostedRelay(macDeviceID: relayID) {
            host.dropFarewell(farewell.hubID)
        }
    }

    func unlink(_ mac: RelayDeletionMac, freeSlot: Bool) async {
        guard let linking else { return }
        if let row = row(mac) {
            _ = await linking.endLink(row, farewell: false, keepRecordings: true)
        }
        if freeSlot {
            _ = await linking.freeToldSlot(mac.relayID)
        }
    }

    /// Each session on the relay is asked in turn, a session that opened meanwhile included; then, with no await
    /// left, the rows with no session move (`moveRowsWithNoSession`), on the account the wipe's `split` read.
    func lapseICloudMacs(reason: String) async -> Bool {
        let read: AccountRead
        if let splitRead {
            read = splitRead
        } else {
            read = AccountRead(account: await accountIfAsked())
        }
        splitRead = nil
        var asked: [any RelayLapseTarget] = []
        while let target = targets().first(where: { target in target.isOnRelay && !asked.contains { $0 === target } }) {
            asked.append(target)
            await target.lapseRelay()
            // The lapse only asks the Mac to move; the saved route moves now (the slot went with the account), so a
            // relaunch before the Mac acts opens iCloud, not a relay route that would need a new account (#3349). The
            // move's own write names `reason`; a move that does not happen leaves the row as it was (F4).
            await target.relaySlotLostByDeletion(by: reason)
        }
        return moveRowsWithNoSession(account: read.account, reason: reason)
    }

    /// A row on the relay with an iCloud route to go to whose session is not running (it never opened, or the Mac is
    /// not on screen yet) has no follower to move it: its saved route moves here, as the follower's move would, so a
    /// relaunch opens iCloud and not a relay route the account no longer serves (#3349). It leaves no relay mailbox
    /// to drain: that went with the account. Its relay actions with no echo are owed the slot loss's listing as Not
    /// delivered (`relayActionsOwed`), done by its next session before anything flushes (C4).
    ///
    /// The writers of such a row: a running session's follower (its own move), this pass, and a session opening (its
    /// open reads the row). This runs on the main actor with no await (C5): the running set is read here, so a session
    /// that opened during the lapses was asked above and its row is its follower's; one that opens after this reads
    /// the row already moved. false when a move was not saved (C6).
    private func moveRowsWithNoSession(account: String??, reason: String) -> Bool {
        guard let linking, let host = linking.host else { return true }
        let running = Set(targets().compactMap(\.relayMacDeviceID))
        var saved = true
        for row in rows {
            guard case .hostedRelay(let mac) = row.link.route, !running.contains(mac),
                  Self.movesToICloud(row.link, account: account) else { continue }
            var moved = row.link
            moved.setCloudKit(left: nil)
            moved.switchedBy = reason
            moved.switchedAt = linking.clock.now()
            moved.transportRequest = nil
            moved.hubOnRelayAt = nil
            moved.relayActionsOwed = true
            if !host.persistRoute(moved) {
                Self.logger.error("relay deletion: a Mac's move to iCloud not saved")
                saved = false
            }
        }
        return saved
    }

    func dropLinksInProgress() async {
        await linking?.dropRelayLinksInProgress()
    }

    func dropPending() {
        guard let host = linking?.host else { return }
        for farewell in host.pendingFarewells() where farewell.route.cloudKitScope == nil {
            host.dropFarewell(farewell.hubID)
        }
        for mac in host.pendingSlotRemovals() {
            host.forgetSlotRemoval(mac)
        }
    }
}
