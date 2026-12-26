import Foundation
import WatchtowerKit
import WatchtowerSync

// MARK: - Watchman (watchman-mode spec)

/// One hub's Watchman: the workbench setups, each session's Watchman mode and the merge cards' taps (orchestrator
/// spec §5), made, observed and told of applied echoes together.
@MainActor
final class HubWatchman {
    let settings: WatchmanSettingsCenter
    let sessions: WatchmanSessionCenter
    let chat: WatchmanChatClient // the merge cards' taps on Sessions
    /// The open start forms (#3675): their draft requests and answers.
    let startForms: WatchmanStartForms
    private let store: ReplicaStore

    init(
        store: ReplicaStore,
        outbox: ActionOutbox,
        now: @escaping @Sendable () -> Date,
        sleep: @escaping @Sendable (Duration) async throws -> Void
    ) {
        settings = WatchmanSettingsCenter(store: store, outbox: outbox, now: now, sleep: sleep)
        sessions = WatchmanSessionCenter(store: store, outbox: outbox, now: now, sleep: sleep)
        chat = WatchmanChatClient(store: store, outbox: outbox)
        startForms = WatchmanStartForms(store: store, outbox: outbox, sleep: sleep)
        self.store = store
    }

    /// All three observe the replica and the outbox for the session's lifetime. `sessionStarts` learns which sessions
    /// Watchman has: that settles a start from the phone the tower did not confirm.
    func start(hubName: @escaping @MainActor () -> String, sessionStarts: SessionStarter? = nil) {
        sessions.onRecords = { [weak sessionStarts] in sessionStarts?.receive(watchmanSessions: $0) }
        settings.hubName = hubName
        // The orchestrator's setup record feeds Project setup (orchestrator spec §5).
        settings.reading = OrchestratorSetupReader(store: store)
        startForms.reading = settings.reading
        settings.observe()
        sessions.hubName = hubName
        sessions.observe()
        chat.observe(store: store)
    }

    func receiveApplied(_ action: ActionRequestPayload) {
        settings.receiveApplied(action)
        sessions.receiveApplied(action)
        chat.receiveApplied(action)
        startForms.receiveApplied(action)
    }
}

extension HubSession {
    var watchmanSettings: WatchmanSettingsCenter { watchman.settings }
    var watchmanSessions: WatchmanSessionCenter { watchman.sessions }
    var watchmanChat: WatchmanChatClient { watchman.chat }
    var watchmanStartForms: WatchmanStartForms { watchman.startForms }
}
