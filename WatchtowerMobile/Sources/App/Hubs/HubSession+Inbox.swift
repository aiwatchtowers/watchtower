import Foundation

// MARK: - The replica's screen models (mobile Inbox spec §7)

extension HubSession {
    /// The calendar, the chats, the Inbox, the Watchman setups and the recordings observe the replica for the session's lifetime.
    func startReplicaModels() {
        calendarReplica.start(store: store)
        chats.start(store: store)
        let hubName: @MainActor () -> String = { [weak self] in
            self?.hubName ?? self?.workbenchReplica.snapshot.heartbeat?.macName ?? ""
        }
        inbox.hubName = hubName
        watchmanSettings.hubName = hubName
        watchmanSettings.observe()
        watchmanSessions.hubName = hubName
        watchmanSessions.observe()
        inbox.observe(store: store, outbox: outbox)
        inbox.start()
        phoneRecordings.start(store: store)
    }
}
