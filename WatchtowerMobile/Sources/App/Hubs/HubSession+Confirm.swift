import Foundation
import os
import WatchtowerSync

// MARK: - Confirm samples outside the overlay book (session speed metrics, #4099)

extension HubSession {
    /// Writes one tap → shown timing to the replica's `latency_confirm` and logs it. The transport rule is the
    /// overlay book's writer's (`makeWriters`, HubSession+Overlays.swift): the route's transport, and no route
    /// is the private CloudKit one. A negative time writes and logs nothing.
    static func confirmWriter(store: ReplicaStore, route: HubRoute?) -> (ActionKind, Int) -> Void {
        let transport = transportKind(of: route ?? .cloudKit(.private))
        return { kind, ms in
            store.recordConfirm(kind: kind, ms: ms, transport: transport, at: Date())
            guard ms >= 0 else { return }  // a clock moved: no row either
            let what = "\(kind.rawValue), \(transport.rawValue)"
            logger.info("confirm: \(what, privacy: .public) in \(ms, privacy: .public) ms")
        }
    }

    /// The writer over this session's own replica and route.
    var recordConfirm: (ActionKind, Int) -> Void { Self.confirmWriter(store: store, route: route) }
}
