import ChatUI
import ChatWire
import Foundation
import Observation
import WatchtowerChatText
import WatchtowerKit
import WatchtowerSync

/// What an open Tune sheet shows: the chat, or why it cannot (this phone not allowed chat, or chat off on the hub —
/// the Chats tab's own titles and lines).
enum InboxTuneContent: Equatable {
    case chat
    case blocked(title: String, line: String)
}

/// One open Tune sheet, made when its button is pressed and kept for the sheet's life: its folder (captured then, so
/// a feed that changes under it never blanks the sheet), the client over the Tune kinds, and the conversation and
/// composer on it. It follows the hub's gate (`follow`): reachability, Send held while the Mac is away, the chat
/// asked for once the hub answers, and the content replaced (messages dropped) when this phone may no longer see it.
@MainActor
@Observable
final class InboxTuneSession: Identifiable {
    let id = UUID()
    let folderID: Int64
    let client: TuneChatClient
    let conversation: ChatConversationModel
    let composer: ChatComposerModel
    private(set) var content = InboxTuneContent.chat
    /// The artifact the viewer shows (a reply's artifact button).
    var artifact: ChatArtifactContent?
    @ObservationIgnored private weak var center: ChatsCenter?
    @ObservationIgnored private var visible = false
    @ObservationIgnored private var starting = false

    init(center: ChatsCenter, folderID: Int64, client: TuneChatClient, conversation: ChatConversationModel) {
        self.center = center
        self.folderID = folderID
        self.client = client
        self.conversation = conversation
        composer = ChatComposerModel(conversation: conversation)
        conversation.onConversationCreated = { [weak self] id in self?.adopted(id) }
    }

    /// The chat's id is known: a send a relaunch gave back (`chat_outgoing`, refused or never applied) comes back
    /// into the composer, with its reason as `notice`.
    private func adopted(_ id: Int64) {
        guard let draft = center?.drafts.draft(id), composer.draft.isEmpty else { return }
        composer.draft = draft.text
    }

    /// Why the last send came back after a relaunch; cleared by the next edit.
    var notice: String? {
        conversation.conversationID.flatMap { center?.drafts.draft($0).notice }
    }

    /// The composer's text, kept with the chat (the next edit clears a relaunch's notice).
    func keepDraft() {
        guard let id = conversation.conversationID else { return }
        center?.keepDraft(id, text: composer.draft, quotes: [])
    }

    /// The sheet is on screen (or left it): the conversation's subscriptions follow.
    func setVisible(_ visible: Bool) {
        self.visible = visible
        if visible, content == .chat { conversation.start() } else { conversation.stop() }
    }

    static func content(_ inputs: ChatsGateInputs) -> InboxTuneContent {
        guard InboxTune.contentAllowed(grant: inputs.grant) else {
            return .blocked(title: ChatsGateModel.notAllowedTitle,
                            line: ChatsGateModel.notAllowedLine(inputs.host, refusal: inputs.refusal))
        }
        let gate = ChatsGateModel(inputs)
        switch gate.state {
        case .needsUpdate, .turnedOff, .needsRelay, .notAllowed, .unavailable:
            return .blocked(title: gate.title ?? ChatsGateModel.unavailableTitle, line: gate.line ?? "")
        default:
            guard inputs.heartbeat == nil || inputs.heartbeat?.capabilities?.inboxTuneOn == true else {
                return .blocked(title: ChatsGateModel.unavailableTitle, line: ChatText.unavailableLine(inputs.host))
            }
            return .chat
        }
    }

    /// The hub's gate moved.
    func follow(_ inputs: ChatsGateInputs) {
        let gate = ChatsGateModel(inputs)
        let next = Self.content(inputs)
        if next != content {
            content = next
            if next == .chat {
                if visible { conversation.start() }
            } else {
                // Chat went off or this phone lost it: nothing of the chat stays on screen.
                conversation.stop()
                conversation.store = ChatFeedStore()
            }
        }
        client.setGate(gate, host: inputs.host)
        composer.hold = gate.online ? nil : ChatText.waitingForHub(inputs.host)
        guard content == .chat, gate.online, conversation.conversationID == nil, !starting else { return }
        starting = true
        Task {
            await composer.prepareConversation()
            starting = false
        }
    }

    /// The feed's context: copy, links, artifacts and fixed answers — no regenerate, edit, quote, retry, continue,
    /// sources or branches.
    func feedContext(openURL: @escaping (URL) -> Void, copy: @escaping (String) -> Void) -> ChatFeedContext {
        let composer = composer
        var actions = ChatPartActions(
            sendFixedText: { text in Task { await composer.sendFixed(text) } },
            openURL: openURL,
            copy: copy
        )
        actions.openArtifact = { [weak self] in self?.artifact = $0 }
        actions.canRetry = { _ in false }
        actions.offersContinue = false
        actions.showsSources = false
        var rows = ChatRowActions()
        rows.copy = copy
        rows.allowsEdit = false
        rows.allowsRegenerate = false
        return ChatFeedContext(
            isTurnRunning: conversation.isTurnRunning, partActions: actions, rowActions: rows,
            runningTurnID: conversation.runningTurnID
        )
    }

    /// The composer's field: the placeholder, and Stop only on this phone's own turn (never a dead one).
    static let fieldConfig: ChatComposerFieldConfig = {
        var config = ChatComposerFieldConfig(placeholder: TuneText.placeholder)
        config.stopOnlyWhenActive = true
        return config
    }()
}
