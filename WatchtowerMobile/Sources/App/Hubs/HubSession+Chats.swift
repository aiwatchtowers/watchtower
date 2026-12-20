import Foundation
import os
import WatchtowerSync

private let chatsLogger = Logger(subsystem: "WatchtowerMobile", category: "HubSession")

// MARK: - The hub's chats (iPhone chat spec §6)

extension HubSession {
    /// This hub's chats: `sender` (the outbox, or the demo chat hub over it), the upload ledger (sealed files in temp) and the copy (in memory without one).
    static func makeChats(
        _ outbox: ActionOutbox,
        _ secure: SecureTransport,
        sender: ChatSender,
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
        let uploads = ChatUploads { payload, file in try await ledger.upload(payload, file: file) }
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
            sender: sender, uploads: uploads, copy: copy, copyUnavailable: copyUnavailable, withdraw: withdraw, staging: staging
        )
        return (center, ledger)
    }

    /// On the demo (`demoTransport`, the in-memory transport; nil off the demo): the demo hub's sealing transport, the
    /// demo chat hub over it and the chats' sender through that hub (#3353). Off the demo: the plain outbox sender.
    static func makeDemoChats(
        _ demoTransport: (any CloudSyncTransport & Sendable)?,
        defaults: UserDefaults,
        hubID: String,
        outbox: ActionOutbox,
        hydrate: @escaping @Sendable () async -> Void
    ) -> (SecureTransport?, DemoChatHub?, ChatSender) {
        guard let demoTransport else { return (nil, nil, .through(outbox)) }
        let hub = DemoSeed.hub(id: hubID) ?? DemoSeed.primary
        let sealing = DemoSeed.hubTransport(inner: demoTransport, seq: DemoSeed.hubSeq(defaults: defaults, now: Date(), hubID: hub.hubID))
        let chats = DemoChatHub(transport: sealing)
        return (sealing, chats, chats.sender(outbox: outbox, hydrate: hydrate))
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
