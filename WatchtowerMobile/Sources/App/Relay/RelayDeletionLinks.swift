import Foundation
import os

/// The Macs' side of a relay account deletion, over the link flow and its host (`AppRoot`). A relay-only Mac is a
/// registry row on a relay route, in any state: one that unlinked this phone itself needs no word and counts as told.
/// The links still being finished (`LinkStore.promoted`) are not on the list.
@MainActor
final class RelayDeletionLinks: RelayDeletionTowers {
    private weak var linking: LinkingViewModel?
    private let targets: @MainActor () -> [any RelayLapseTarget]
    nonisolated private static let logger = Logger(subsystem: "WatchtowerMobile", category: "RelayDeletion")

    init(linking: LinkingViewModel, targets: @escaping @MainActor () -> [any RelayLapseTarget]) {
        self.linking = linking
        self.targets = targets
    }

    private var rows: [HubRow] { linking?.host?.linkedHubs() ?? [] }

    private func row(_ mac: RelayDeletionMac) -> HubRow? {
        rows.first { $0.link.route == .hostedRelay(macDeviceID: mac.relayID) }
    }

    func relayOnlyMacs() -> [RelayDeletionMac] {
        rows.compactMap { row in
            guard case .hostedRelay(let mac) = row.link.route else { return nil }
            return RelayDeletionMac(relayID: mac, name: row.link.macName)
        }
    }

    /// An iCloud Mac's `relayID` is its hub id: the relay knows it by no id of its own.
    func iCloudMacs() -> [RelayDeletionMac] {
        rows.compactMap { row in
            row.link.route.cloudKitScope == nil ? nil : RelayDeletionMac(relayID: row.hubID, name: row.link.macName)
        }
    }

    /// A farewell already kept for the Mac goes again; else one is sealed and kept first, so a kill mid-send leaves it
    /// for `dropFarewell` or the wipe's `dropPending`.
    func sendFarewell(_ mac: RelayDeletionMac) async -> Bool {
        guard let linking, let host = linking.host, let row = row(mac) else { return false }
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

    func dropFarewell(_ mac: RelayDeletionMac) {
        guard let host = linking?.host else { return }
        for farewell in host.pendingFarewells() where farewell.route == .hostedRelay(macDeviceID: mac.relayID) {
            host.dropFarewell(farewell.hubID)
        }
    }

    func unlink(_ mac: RelayDeletionMac, freeSlot: Bool) async {
        guard let linking else { return }
        if let row = row(mac) {
            _ = await linking.endLink(row, farewell: false, keepRecordings: true)
        }
        if freeSlot {
            _ = await linking.removeRelaySlot(mac.relayID, keepOnFailure: true)
        }
    }

    func lapseICloudMacs() async {
        for target in targets() where target.isOnRelay {
            await target.lapseRelay()
        }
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
