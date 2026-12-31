import Foundation
import os
import WatchtowerSync

// MARK: - Confirm samples outside the overlay book (session speed metrics, #4099)

extension HubSession {
    /// Writes one tap → shown timing to the replica's `latency_confirm`, on the same transport rule and with the
    /// same log line as the overlay book's echo timings (`makeWriters`). A negative time writes and logs nothing.
    static func confirmWriter(store: ReplicaStore, route: HubRoute?) -> (ActionKind, Int) -> Void {
        let transport = transportKind(of: route ?? .cloudKit(.private))
        return { kind, ms in
            store.recordConfirm(kind: kind, ms: ms, transport: transport, at: Date())
            guard ms >= 0 else { return }  // a clock moved: no row either
            let what = "\(kind.rawValue), \(transport.rawValue)"
            logger.info("confirm: applied echo in \(ms, privacy: .public) ms (\(what, privacy: .public))")
        }
    }

    /// The writer over this session's own replica and route.
    var recordConfirm: (ActionKind, Int) -> Void { Self.confirmWriter(store: store, route: route) }
}
