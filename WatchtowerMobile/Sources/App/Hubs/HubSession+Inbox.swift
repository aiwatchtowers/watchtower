import Foundation
import WatchtowerKit

// MARK: - The replica's screen models (mobile Inbox spec §7)

extension HubSession {
    /// The calendar, the usage numbers, the chats, the Inbox, the Watchman setups and the recordings observe the replica for the
    /// session's lifetime.
    func startReplicaModels() {
        calendarReplica.start(store: store)
        usageReplica.start(store: store)
        chats.start(store: store)
        let hubName: @MainActor () -> String = { [weak self] in
            self?.hubName ?? self?.workbenchReplica.snapshot.heartbeat?.macName ?? ""
        }
        inbox.hubName = hubName
        watchman.start(hubName: hubName)
        inbox.observe(store: store, outbox: outbox)
        inbox.start()
        phoneRecordings.start(store: store)
    }
}
