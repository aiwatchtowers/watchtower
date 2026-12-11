import Foundation
import WatchtowerKit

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
        // The orchestrator's setup record feeds the Watchman setup card and Project setup (orchestrator spec §5).
        watchmanSettings.reading = OrchestratorSetupReader(store: store)
        watchmanSettings.observe()
        watchmanChat.observe(store: store)
        inbox.observe(store: store, outbox: outbox)
        inbox.start()
        phoneRecordings.start(store: store)
    }
}
