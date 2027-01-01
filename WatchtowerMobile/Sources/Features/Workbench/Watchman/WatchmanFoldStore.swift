import Foundation
import Observation

/// Which goals the owner opened in the With Watchman block: a goal's other sessions are folded under its umbrella until
/// then. Kept by the goal's target, so the choice stays when another session becomes the umbrella. One UserDefaults
/// entry per hub (`key(hubID:)`), removed with the hub's other choices (`DeviceSettings.removeChoices`); an unreadable
/// entry reads as nothing opened.
@MainActor
@Observable
final class WatchmanFoldStore {
    private var byHub: [String: Set<Int64>] = [:]
    @ObservationIgnored private let defaults: UserDefaults

    init(defaults: UserDefaults) {
        self.defaults = defaults
    }

    nonisolated static func key(hubID: String?) -> String {
        "watchman.folds.\(hubID ?? "none")"
    }

    func isOpen(goalTarget: Int64, hubID: String?) -> Bool {
        load(hubID).contains(goalTarget)
    }

    func toggle(goalTarget: Int64, hubID: String?) {
        var open = load(hubID)
        if open.remove(goalTarget) == nil { open.insert(goalTarget) }
        byHub[hubID ?? ""] = open
        defaults.set(open.sorted(), forKey: Self.key(hubID: hubID))
    }

    /// Drops a forgotten hub's folds from memory and from the defaults: a link made again starts with all folded.
    func forget(hubID: String) {
        byHub[hubID] = nil
        defaults.removeObject(forKey: Self.key(hubID: hubID))
    }

    private func load(_ hubID: String?) -> Set<Int64> {
        byHub[hubID ?? ""] ?? Set(defaults.array(forKey: Self.key(hubID: hubID)) as? [Int64] ?? [])
    }
}
