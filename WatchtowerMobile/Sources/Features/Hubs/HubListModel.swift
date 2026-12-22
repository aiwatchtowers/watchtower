import Foundation
import WatchtowerSync

/// One linked Mac in the switcher (multi-hub spec §5.6).
struct HubListItem: Identifiable, Equatable {
    let id: String
    /// The Mac's name, with a short hub id suffix when two share it.
    let name: String
    /// The Mac's flavor; nil for `default` or before a heartbeat.
    let flavor: String?
    var online: Bool
    /// Whole days since the last heartbeat (or the link, when none came)
    /// while offline; nil online.
    let offlineDays: Int?
    let openAsks: Int
    let isActive: Bool
    /// The Mac removed this phone: the hub is frozen until Forget.
    let removedByMac: Bool
    /// The hub has no session on this phone: its data could not be opened
    /// at launch (`AppEnvironment.live`). Never put on screen; Forget only.
    let unopened: Bool
    /// Removed by the Mac, unopened, or offline
    /// `HubListModel.forgetAfterDays` or more.
    var canForget: Bool
    /// Why the hub cannot be opened, or why its last fetch failed (§6.3);
    /// nil after a good one.
    let problem: String?
    /// "iCloud", "Relay · switched by this iPhone, Today 10:42", "Switching…": only while the relay is available
    /// (`HubListModel.items(showsTransport:)`); nil otherwise, as the row was before Relay.
    var transportLine: String?
    /// The term's line of a relay-only link the relay refuses (relay client Phase 5, Task 17, S61,
    /// `RelayBannerModel.termLine(surface: .macs)`), in the secondary tone; nil for every other Mac.
    var termLine: String?
    /// The newer of the session's and the row's last heartbeat; nil before
    /// the first one (the switcher's "asleep · 40 min ago").
    var lastHeartbeat: Date?
    /// The hub's place in the phone's one workspace (AOH Task 31, `HubListModel.workspace`).
    var workspaceRole: WorkspaceRole = .none
    /// The workspace's tower's line naming its always-on host: "Always-on host: Pi · keeping things going".
    var workspaceLine: String?

    enum WorkspaceRole: Equatable {
        /// No workspace, or the workspace's tower.
        case none
        /// The always-on host of a workspace this phone reads: never a hub of its own in the switcher (D4), only
        /// the tower's `workspaceLine`; Settings → Towers keeps its row, with its Unlink.
        case host
        /// The host left the workspace (a `removed/` record, its zone gone): no dot, never online, Forget only.
        case removedFromWorkspace
    }

    /// The online dot is drawn: not for a hub that removed this phone or left the workspace.
    var showsDot: Bool { !removedByMac && workspaceRole != .removedFromWorkspace }

    /// Its asks can still be answered from here: the Mac has not removed this
    /// phone and its data opened. The chip's count and the list's line agree
    /// on it (#1782).
    var asksCount: Bool { !removedByMac && !unopened && workspaceRole != .removedFromWorkspace }

    /// The online dot: green only while online (`MacStatusRow`'s rule).
    var dotTone: PhoneTone { online ? .green : .secondary }

    /// The row's state beside (or, removed, in place of) the online dot.
    var statusText: String {
        if removedByMac { return "Removed this phone" }
        if workspaceRole == .removedFromWorkspace { return TowerText.aohRemoved }
        if online { return "Online" }
        switch offlineDays ?? 0 {
        case 0: return "Offline"
        case 1: return "Offline 1 day"
        case let days: return "Offline \(days) days"
        }
    }
}

/// The switcher's rows from the registry and the sessions.
@MainActor
enum HubListModel {
    /// Days offline after which a linked Mac may be forgotten (the plan's
    /// long-offline rule).
    static let forgetAfterDays = 7

    /// The problem line of a hub whose session could not be built.
    static let unopenedProblem = "Couldn't open this tower's data on this iPhone"
    /// The name and problem line of a registry row that cannot be read (a
    /// newer build's link, a damaged value): its Mac's name is in it.
    static let unreadableName = "Unknown tower"
    static let unreadableProblem = "Couldn't read this tower's link on this iPhone"

    /// The items in registry order. A hub's last heartbeat is the newer of
    /// its session's (fresh after every fetch) and its row's (kept across
    /// launches); online follows the phone's rule (`MacStatus.isOnline`).
    /// A hub the Mac removed is never online. A hub in `unopened` (its
    /// data could not be opened at launch, `AppEnvironment.unopenedHubIDs`)
    /// says so and can be forgotten. The hub ids of rows that cannot be
    /// read (`unreadable`, `HubRegistry.unreadableHubIDs`, in order) are
    /// each unopened and forgettable (#222), and take their own places in
    /// the registry's order: the places the readable rows' `sortOrder`
    /// leaves free (the registry numbers its rows 0…n−1). So a list index
    /// is the registry index a move writes (`MacsModel.registryMove`).
    static func items(
        rows: [HubRow],
        unreadable: [String] = [],
        sessions: [String: HubSession],
        unopened unopenedHubIDs: Set<String> = [],
        showsTransport: Bool = false,
        subscriptionEnded: Bool = false,
        accountDeletedAt: Date? = nil,
        accountReset: Bool = false,
        termHold: RelayTermHold = .none,
        activeHubID: String?,
        now: Date
    ) -> [HubListItem] {
        let names = HubDisplayName.names(for: rows)
        let readable = rows.map { row in
            let session = sessions[row.hubID]
            let heartbeat = [session?.heartbeat?.updatedAt, row.lastHeartbeatAt].compactMap(\.self).max()
            let removed = row.state == .unlinkedByMac
            let unopened = unopenedHubIDs.contains(row.hubID)
            let online = !removed && heartbeat.map { MacStatus.isOnline(lastHeartbeat: $0, now: now) } == true
            let offlineDays = online ? nil : max(0, Int(now.timeIntervalSince(heartbeat ?? row.linkedOn) / 86_400))
            let flavor = session?.heartbeat?.flavor.rawValue ?? row.flavor
            return HubListItem(
                id: row.hubID,
                name: names[row.hubID] ?? row.link.macName,
                flavor: flavor == "default" ? nil : flavor,
                online: online,
                offlineDays: offlineDays,
                openAsks: session?.workbenchReplica.snapshot.openAskCount ?? 0,
                isActive: row.hubID == activeHubID,
                removedByMac: removed,
                unopened: unopened,
                canForget: removed || unopened || (offlineDays ?? 0) >= forgetAfterDays,
                problem: unopened ? unopenedProblem : session?.lastFetchError,
                transportLine: showsTransport ? MacsModel.transportLine(
                    row.link, ownDeviceID: row.link.deviceID, inFlight: isSwitching(row.link),
                    subscriptionEnded: subscriptionEnded, accountDeletedAt: accountDeletedAt,
                    accountReset: accountReset, now: now
                ) : nil,
                termLine: showsTransport && !removed
                    ? RelayBannerModel.termLine(for: row.link, surface: .macs, now: now, heldPurchase: termHold) : nil,
                lastHeartbeat: heartbeat
            )
        }
        let taken = Set(rows.map(\.sortOrder))
        let free = (0..<(rows.count + unreadable.count)).filter { !taken.contains($0) }
        let unknown = unreadable.enumerated().map { index, hubID in
            (
                order: index < free.count ? free[index] : Int.max,
                item: HubListItem(
                    id: hubID, name: unreadableName, flavor: nil, online: false, offlineDays: nil, openAsks: 0,
                    isActive: false, removedByMac: false, unopened: true, canForget: true, problem: unreadableProblem
                )
            )
        }
        let known = zip(rows, readable).map { (order: $0.sortOrder, item: $1) }
        // Stable: equal places keep the readable row first.
        return (known + unknown).enumerated()
            .sorted { ($0.element.order, $0.offset) < ($1.element.order, $1.offset) }
            .map(\.element.item)
    }

    /// An upgrade to the relay is under way (not refused, not done) or this phone's request is open.
    static func isSwitching(_ link: LinkRecord) -> Bool {
        if let upgrade = link.relayUpgrade, upgrade.step != .switched, upgrade.refusal == nil { return true }
        return link.transportRequest?.isOpen == true
    }

    /// Add Mac is off at `HubRegistry.limit` linked Macs, those whose row
    /// cannot be read (`unreadable`) included.
    static func canAddMac(rows: [HubRow], unreadable: [String] = []) -> Bool {
        rows.count + unreadable.count < HubRegistry.limit
    }
}
