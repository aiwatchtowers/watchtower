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
    /// Opens the panel beside the chat on screen.
    func openBrowserPanel(for action: AgentAction) {
        guard let id = BrowserCardPanel.chatID(of: action) else { return }
        browserPanels.model(for: .chat(id))?.open()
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
