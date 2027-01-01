import Foundation
import WatchtowerKit

// MARK: - The replica's screen models (mobile Inbox spec §7)

extension HubSession {
    /// The Mac's name on screen: the registry's name, else the heartbeat's, else empty.
    var displayName: String {
        hubName ?? workbenchReplica.snapshot.heartbeat?.macName ?? ""
    }

    /// The calendar, the usage numbers, the chats, the Inbox, the Watchman setups, the notification settings' writes and
    /// the recordings observe the replica for the session's lifetime.
    func startReplicaModels() {
        calendarReplica.start(store: store)
        usageReplica.start(store: store)
        macLoad.start(store: store)
        chats.start(store: store)
        let hubName: @MainActor () -> String = { [weak self] in self?.displayName ?? "" }
        inbox.hubName = hubName
        watchman.start(hubName: hubName, sessionStarts: sessionStarts)
        workbenchReplica.onSnapshot = { [weak sessionStarts] in sessionStarts?.receive(snapshot: $0) }
        notificationSettings.hubName = hubName
        notificationSettings.observe()
        inbox.observe(store: store, outbox: outbox)
        inbox.start()
        phoneRecordings.start(store: store)
    }
}
