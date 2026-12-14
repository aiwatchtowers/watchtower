import Foundation
import SwiftUI
import WatchtowerSync

/// Settings' one "Your Mac" row (design pass spec §3 bug 10): the Mac's
/// name, else "Mac", on the left; "Online", "Offline · seen 3 min. ago" or
/// "Not connected" with a dot in the tone on the right. Green only while
/// online, otherwise secondary; never orange.
struct MacStatusRow: Equatable {
    let label: String
    let value: String
    let tone: PhoneTone

    init(status: MacStatus, now: Date, locale: Locale = .current) {
        let name = status.macName ?? ""
        label = TowerText.label(name)
        switch status {
        case .notConnected:
            value = "Not connected"
            tone = .secondary
        case .online:
            value = "Online"
            tone = .green
        case let .offline(_, lastSeen):
            let formatter = RelativeDateTimeFormatter()
            formatter.unitsStyle = .short
            formatter.dateTimeStyle = .named
            formatter.locale = locale
            value = "Offline · seen \(formatter.localizedString(for: lastSeen, relativeTo: now))"
            tone = .secondary
        }
    }

    var toneUse: ToneUse {
        ToneUse(element: "settings mac status", tone: tone, role: .mac)
    }
}

/// The This Mac row (mockup 16): the Mac's name with the status dot in its
/// tone, the state trailing, on one `SettingsRow`.
struct MacStatusRowView: View {
    let row: MacStatusRow

    var body: some View {
        SettingsRow(title: row.label, leadingDot: row.tone) {
            Text(row.value)
        }
        .accessibilityValue(row.value)
    }
}

/// Settings' Last sync value (design pass SET2): "3 min. ago", "Just now"
/// under a minute, or "Never".
/// Relative to the moment it is drawn; the row's 30 s TimelineView redraws
/// it.
enum LastSyncText {
    static func string(_ last: Date?, now: Date = Date(), locale: Locale = .current) -> String {
        guard let last else { return "Never" }
        if now.timeIntervalSince(last) < 60 { return "Just now" }
        // RelativeFormatStyle measures against the real clock (no anchor
        // before iOS 18), so shift `last` by how far `now` is from it.
        let shifted = last.addingTimeInterval(Date().timeIntervalSince(now))
        return shifted.formatted(Date.RelativeFormatStyle(presentation: .named, unitsStyle: .abbreviated, locale: locale))
    }
}

/// Where the Mac is, for the screens that act on it (spec §5.6): online
/// while its heartbeat is under 2100 s old (`MacStatus.isOnline`, the rule
/// Settings' row reads; one stamped ahead of the phone's clock is online),
/// asleep with an older heartbeat from a still-linked Mac, offline with no
/// heartbeat or no link. Asleep carries two dates: `lastSeen`, the Mac alive
/// by either of its stamps, and `dataAt`, the age of the data on screen (the
/// mailbox's copy can be hours newer, #2771).
enum MacReachability: Equatable {
    case online
    case asleep(lastSeen: Date, dataAt: Date)
    case offline

    static func of(heartbeat: HeartbeatPayload?, linked: Bool, now: Date) -> Self {
        guard linked, let heartbeat else { return .offline }
        return MacStatus.isOnline(lastHeartbeat: heartbeat.updatedAt, now: now)
            ? .online : .asleep(lastSeen: heartbeat.updatedAt, dataAt: heartbeat.dataUpdatedAt)
    }

    var isOnline: Bool { self == .online }

    /// When an online Mac turns asleep if no newer heartbeat comes: the heartbeat's time plus
    /// `RelayFeed.heartbeatStaleAfter`, the same rule as `MacStatus.isOnline`. nil when it is not online at `now`,
    /// so nothing waits for a flip. A view keys a `TimelineView(.explicit(...))` to it to re-read reachability
    /// without a tick.
    static func awayAt(heartbeat: HeartbeatPayload?, linked: Bool, now: Date) -> Date? {
        guard of(heartbeat: heartbeat, linked: linked, now: now).isOnline, let heartbeat else { return nil }
        return heartbeat.updatedAt.addingTimeInterval(TimeInterval(RelayFeed.heartbeatStaleAfter.components.seconds))
    }

    /// The data's own time a live state is "as of" while the Mac is asleep.
    var asOf: Date? {
        if case let .asleep(_, dataAt) = self { return dataAt }
        return nil
    }

    /// The Mac status chip's state; an unlinked phone has no Mac to name.
    func chipState(linked: Bool) -> MacChipState {
        switch self {
        case .online: .online
        case let .asleep(lastSeen, _): .asleep(lastSeen: lastSeen)
        case .offline: linked ? .offline(lastSeen: nil) : .notLinked
        }
    }
}

/// The workchat's banner while the hub is not online (mockup 8): "**Acme
/// Mac is asleep** · last seen 12 min ago. New lines go when it wakes."; "Your
/// tower" when it has no name (#1783).
struct MacAwayBanner: Equatable {
    let title: String
    let detail: String

    init?(_ mac: MacReachability, name: String, now: Date) {
        switch mac {
        case .online:
            return nil
        case let .asleep(lastSeen, _):
            title = "\(TowerText.sentenceName(name)) is asleep"
            detail = " · last seen \(LastSeen.phrase(lastSeen, now: now)). New lines go when it wakes."
        case .offline:
            title = "\(TowerText.sentenceName(name)) is offline"
            detail = ". New lines go when it is back."
        }
    }

    var text: String { title + detail }
}

extension AppEnvironment {
    /// The active Mac's reachability at `now`, from its heartbeat and link.
    func macReachability(now: Date) -> MacReachability {
        .of(heartbeat: workbenchReplica.snapshot.heartbeat, linked: linkedDevice != nil, now: now)
    }

    /// When the active Mac turns asleep without a newer heartbeat; nil when it is not online now.
    func macAwayAt(now: Date) -> Date? {
        MacReachability.awayAt(heartbeat: workbenchReplica.snapshot.heartbeat, linked: linkedDevice != nil, now: now)
    }
}
