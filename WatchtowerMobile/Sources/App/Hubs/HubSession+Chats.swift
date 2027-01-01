import Foundation
import os
import WatchtowerHostedRelay
import WatchtowerSync

private let chatsLogger = Logger(subsystem: "WatchtowerMobile", category: "HubSession")

// MARK: - The hub's chats (iPhone chat spec §6)

extension HubSession {
    /// This hub's chats: their sender (the outbox), the upload ledger (sealed files in temp) and the copy (in memory
    /// without one). On the demo, `demo` answers the sends and the uploads (the ledger then goes unused).
    static func makeChats(
        _ outbox: ActionOutbox,
        _ secure: SecureTransport,
        demo: DemoChatHub?,
        hubID: String,
        copyPath: String?,
        device deviceID: String?,
        _ route: HubRoute?,
        _ live: (any LiveTransport)?
    ) -> (ChatsCenter, ChatUploadLedger) {
        var sendNow: (@Sendable () async -> Void)?
        if case .hostedRelay? = route, let live { sendNow = { await live.sendNow() } }
        let ledger = ChatUploadLedger(
            transport: secure, directory: ChatUploadLedger.directory(hubID: hubID), deviceID: deviceID, sendNow: sendNow)
        let (copy, copyUnavailable) = openChatCopy(path: copyPath)
        let uploads = demo?.uploads ?? ChatUploads { payload, file in try await ledger.upload(payload, file: file) }
        let staging = ChatAttachmentPrep.stagingDirectory(hubID: hubID)
        let withdraw: ChatWithdraw = { id in
            do {
                return try await outbox.withdraw(actionID: id)
            } catch {
                chatsLogger.warning("chat action not withdrawn: \(String(describing: type(of: error)), privacy: .public)")
                return .onItsWay
            }
        }
        let center = ChatsCenter(
            sender: demo?.sender(outbox: outbox) ?? .through(outbox), uploads: uploads,
            copy: copy, copyUnavailable: copyUnavailable, withdraw: withdraw, staging: staging
        )
        demo?.center = center
        center.prefetches = demo == nil
        center.taken.deviceID = deviceID
        return (center, ledger)
    }

    /// Gives the chat requester its pull series (session open speed spec, P2), on the hosted relay only: CloudKit has
    /// no `pull(only:)`. Nothing the series holds keeps the session or its transport alive.
    func installChatChase() {
        guard case .hostedRelay? = route, let relay = liveTransport as? HostedRelayTransport else { return }
        // Read at each attempt, so that a wait replaced later is the one used.
        let sleep: (TimeInterval) async -> Void = { [weak requests = chatRequests] seconds in
            guard let wait = requests?.chaseSleep else { return }
            await wait(seconds)
        }
        chatRequests.chase = ChatAnswerChase(
            // Over HTTPS: a socket that is open and answers nothing would hold the read for longer than the series. In
            // a task of its own: stopping the series does not cancel the transport's pull, which others may have
            // joined, and the series' wait lasts until that pull has ended. Only `dropChase()` cancels it.
            pull: { [weak relay, weak requests = chatRequests] in
                // Stopped before it began: no pull that `dropChase()` could no longer reach.
                try Task.checkCancellation()
                let pull: Task<Void, any Error> = Task { [weak relay] in try await relay?.pull(only: [.data], overHTTPS: true) }
                requests?.chasePull = pull
                defer { requests?.chasePull = nil }
                try await pull.value
            },
            socketLive: { [weak relay] in relay?.dataSocketLive ?? false },
            isRefusal: Self.endsChatChase,
            sleep: sleep
        )
        chatRequests.mayChase = { [weak self] in self?.isActive ?? false }
    }

    /// Reports every flush's outcome: whether it stopped on an error to `noteStopped`, and to the chat requester, whose
    /// request may just have left.
    func observeFlushes(_ noteStopped: @escaping @MainActor @Sendable (Bool) -> Void) async {
        await outbox.setFlushReportObserver { [weak self] report in
            Task { @MainActor in
                noteStopped(report.stoppedOn != nil)
                self?.chatRequests.outboxFlushed()
            }
        }
    }

    /// Whether a series pull's error ends the series: the relay's rate or traffic limit, or a held or stopped
    /// transport. Any other failure leaves the series to its next attempt.
    static func endsChatChase(_ error: any Error) -> Bool {
        switch error as? HostedRelayError {
        case .server(let code, _): code == .rateLimited || code == .trafficLimitExceeded
        case .attestation: true
        default: false
        }
    }

    /// On the demo (`demoTransport`, the in-memory transport; nil off the demo): the demo hub's sealing transport, the
    /// demo chat hub over it (#3353), which hydrates with `hydrate` after its answers. Off the demo: neither.
    static func makeDemoChats(
        _ demoTransport: (any CloudSyncTransport & Sendable)?,
        defaults: UserDefaults,
        hubID: String,
        hydrate: @escaping @Sendable () async -> Void
    ) -> (SecureTransport?, DemoChatHub?) {
        guard let demoTransport else { return (nil, nil) }
        let hub = DemoSeed.hub(id: hubID) ?? DemoSeed.primary
        let sealing = DemoSeed.hubTransport(inner: demoTransport, seq: DemoSeed.hubSeq(defaults: defaults, now: Date(), hubID: hub.hubID))
        return (sealing, DemoChatHub(transport: sealing, hydrate: hydrate))
    }

    /// The hub's chat copy at `path`. One that does not open leaves the tab on an in-memory copy, with
    /// `unavailable` set so the tab says chats are not kept offline; no path (the demo) is not unavailable.
    static func openChatCopy(path: String?) -> (copy: ChatOfflineCopy?, unavailable: Bool) {
        guard let path else { return (nil, false) }
        do {
            return (try ChatOfflineCopy(path: path), false)
        } catch {
            chatsLogger.error("chat copy did not open: \(String(describing: type(of: error)), privacy: .public)")
            return (nil, true)
        }
    }

    /// The hub answers chat now: its heartbeat is fresh and offers chat, and on the relay the relay answers.
    func chatsReachable(now: Date) -> Bool {
        guard let beat = workbenchReplica.snapshot.heartbeat, beat.chatOffered,
              MacStatus.isOnline(lastHeartbeat: beat.updatedAt, now: now) else { return false }
        return relayUnansweredSince == nil
    }
}
