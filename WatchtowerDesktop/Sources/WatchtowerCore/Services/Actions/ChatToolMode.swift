import Foundation

/// The chat-mode binding a chat VM hands to `watchtower ai query`: which
/// surface is speaking, which conversation, and the turn id proposals made
/// during this turn attach to. Only the main AI Chat and the target chat
/// ever build one (AGENT-04); every other surface passes nil.
package struct ChatToolMode: Equatable, Sendable {
    package let surface: String
    package let conversationID: Int64
    package let turnID: String
    package let contextType: String?
    package let contextID: String?
    /// The workbench a chat with no context works on (`--chat-workbench`):
    /// set only by the New automation chat made for a workbench. Go reads a
    /// workbench from every other chat's context itself.
    package let workbenchID: Int64?

    package init(
        surface: String,
        conversationID: Int64,
        turnID: String,
        contextType: String? = nil,
        contextID: String? = nil,
        workbenchID: Int64? = nil
    ) {
        self.surface = surface
        self.conversationID = conversationID
        self.turnID = turnID
        self.contextType = contextType
        self.contextID = contextID
        self.workbenchID = workbenchID
    }

    package var cliArgs: [String] {
        var args = ["--tools", "chat", "--surface", surface, "--conversation", String(conversationID), "--turn", turnID]
        if let contextType, let contextID {
            args += ["--context-type", contextType, "--context-id", contextID]
        }
        if let workbenchID {
            args += ["--chat-workbench", String(workbenchID)]
        }
        return args
    }
}
