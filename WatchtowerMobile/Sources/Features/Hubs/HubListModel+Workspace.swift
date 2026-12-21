import Foundation

/// What the hub list needs of the phone's one workspace (AOH Task 31): the pair, whether its host left it, and
/// whether the host holds the lease now. `AppEnvironment.workspaceListing`.
struct AOHWorkspaceListing: Equatable {
    let pair: AOHWorkspacePair
    let removed: Bool
    let aohHolds: Bool
}

extension HubListModel {
    /// The workspace over `items` (`items(rows:…)`, in registry order, which this keeps): the host's row becomes
    /// `.host` and its name goes into the tower's `workspaceLine`; a host that left the workspace becomes
    /// `.removedFromWorkspace` — never online, Forget only (main's remove-hub path, which also frees the phone's
    /// relay registration with it). A hub the Mac removed stays as it is. No listing: `items` unchanged.
    static func workspace(_ items: [HubListItem], _ listing: AOHWorkspaceListing?) -> [HubListItem] {
        guard let listing else { return items }
        let pair = listing.pair
        let hostName = items.first { $0.id == pair.aohHubID }?.name
        return items.map { item in
            var item = item
            guard !item.removedByMac else { return item }
            if item.id == pair.aohHubID {
                if listing.removed {
                    item.workspaceRole = .removedFromWorkspace
                    item.online = false
                    item.canForget = true
                } else {
                    item.workspaceRole = .host
                }
            } else if item.id == pair.primaryHubID, !listing.removed, let hostName {
                item.workspaceLine = TowerText.aohListLine(hostName: hostName, holds: listing.aohHolds)
            }
            return item
        }
    }

    /// The switcher's items (the chip and its list): the workspace's host is a line under its tower, never a hub
    /// of its own (UI spec D4).
    static func switcherItems(_ items: [HubListItem]) -> [HubListItem] {
        items.filter { $0.workspaceRole != .host }
    }
}
