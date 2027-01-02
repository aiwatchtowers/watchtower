import ChatWire
import Foundation
import WatchtowerCore

/// **Open the panel** of a `browser_signin` card: the panel of the chat whose agent asked.
enum BrowserCardPanel {
    /// The chat a card's browser belongs to; nil for a session's, whose card is not in a chat.
    static func chatID(of action: AgentAction) -> Int64? {
        struct Args: Decodable {
            let key: String?
            enum CodingKeys: String, CodingKey { case key = "instance_key" }
        }
        if let key = try? JSONDecoder().decode(Args.self, from: Data(action.argsJSON.utf8)).key, !key.isEmpty {
            guard key.hasPrefix("chat:") else { return nil }
            return Int64(key.dropFirst("chat:".count))
        }
        return action.conversationID > 0 ? action.conversationID : nil
    }
}

extension ChatViewModel {
    /// Opens the panel beside the chat on screen; from help, in Chats.
    func openBrowserPanel(for action: AgentAction) {
        if let onOpenInChats {
            onOpenInChats(.browser(action))
            return
        }
        guard let id = BrowserCardPanel.chatID(of: action) else { return }
        browserPanels.model(for: .chat(id))?.open()
    }

    /// Done or Cancel in the panel answers the card the agent waits with, as the card's own
    /// buttons do: approve with the answer, or reject. Nil when the card is settled, also by
    /// somebody who was first. Else why it is still open. `ref` comes from the agent: only a
    /// sign-in card of this chat is answered.
    func answerSignin(_ ref: String, _ end: BrowserSignin.State, chat: Int64) async -> String? {
        guard ref.hasPrefix("action:"), let id = Int64(ref.dropFirst("action:".count)) else {
            return "it is not a card of this chat"
        }
        do {
            guard let card = try await pendingCard(id) else { return nil }
            guard card.tool == BrowserCardProposal.signinTool, BrowserCardPanel.chatID(of: card) == chat else {
                return "it does not ask about this sign-in"
            }
            // The card's own button was first.
            guard !actionFeed.inFlight.contains(id) else { return nil }
            if end == .done {
                await actionFeed.approve(id, shownArgs: card.argsJSON, patch: BrowserCardAnswer.signinDone.patch)
            } else {
                await actionFeed.reject(id)
            }
            guard try await pendingCard(id) != nil else { return nil }
            return actionFeed.rowErrors[id]?.message ?? "the answer was not written"
        } catch {
            return error.localizedDescription
        }
    }

    private func pendingCard(_ id: Int64) async throws -> AgentAction? {
        let card = try await dbPool.read { try AgentActionQueries.fetch($0, id: id) }
        return card?.status == "pending" ? card : nil
    }
}

extension AppState {
    /// From the Inbox: the chat itself, with its panel open.
    func openBrowserPanel(for action: AgentAction) {
        guard let id = BrowserCardPanel.chatID(of: action) else { return }
        openChatConversation(id)
        chatViewModel?.openBrowserPanel(for: action)
    }
}
