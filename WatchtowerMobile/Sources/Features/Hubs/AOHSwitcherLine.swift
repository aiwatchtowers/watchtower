import Foundation
import WatchtowerSync

/// The line under the switcher chip naming the workspace's always-on host (AOH Phase 1 UI spec §5.1, Task 31):
/// one state at a time, the first that applies — needs you, away, catching up, keeping things going; nothing with
/// no host, a host that left the workspace, or a host in standby with nothing to say.
struct AOHSwitcherLine: Equatable {
    let title: String
    /// The "needs you" reason ("It needs an API key"); nil for the other states.
    let reason: String?

    /// A heartbeat older than this reads as away (spec §5.1: 5 min).
    static let awayAfter: TimeInterval = 5 * 60

    /// `heartbeat`: the host's last heartbeat (nil before the first). `holds`: the host holds the lease now.
    static func line(heartbeat: HeartbeatPayload?, holds: Bool, now: Date) -> Self? {
        guard let heartbeat else { return nil }
        let away = now.timeIntervalSince(heartbeat.updatedAt) >= awayAfter
        if let reason = needsYouReason(heartbeat), !(away && heartbeat.aohReason == "removed_suspected") {
            return Self(title: TowerText.aohNeedsYou, reason: reason)
        }
        if away, holds || heartbeat.aohReason == "removed_suspected" {
            return Self(title: TowerText.aohAwayLine(lastSeen: heartbeat.updatedAt, now: now), reason: nil)
        }
        if heartbeat.aohReason == "reseeding" { return Self(title: TowerText.aohCatchingUp, reason: nil) }
        return holds ? Self(title: TowerText.aohKeepingLine, reason: nil) : nil
    }

    /// The reason line of a heartbeat the owner must act on: its `aoh_reason`, else its background AI paused (by
    /// the owner; an organization's pause is not the owner's to lift here). A reason this build does not know says
    /// nothing.
    static func needsYouReason(_ heartbeat: HeartbeatPayload) -> String? {
        if let reason = heartbeat.aohReason, let line = TowerText.aohReasonLines[reason] { return line }
        return heartbeat.backgroundAI == .paused ? TowerText.aohBackgroundAIPaused : nil
    }
}
