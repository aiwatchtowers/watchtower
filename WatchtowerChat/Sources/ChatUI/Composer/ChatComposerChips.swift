import ChatWire
import Foundation

/// The projects a new chat may be started in (the list's `projects`). A shell that sets
/// `ChatComposerModel.newChatChoices` can offer them (the phone, in the menu on the chat's title: `ChatTitleMenu`).
public struct ChatNewChatChoices: Equatable, Sendable {
    public let projects: [ChatList.Project]

    public init(projects: [ChatList.Project]) {
        self.projects = projects
    }
}

/// A choice of a new chat: editable at first, locked once the first message went.
public struct ChatComposerChip: Equatable, Sendable {
    public let label: String
    public let editable: Bool

    public init(label: String, editable: Bool) {
        self.label = label
        self.editable = editable
    }
}

/// The project's name (iPhone chat spec §6.2): on a new chat the picked project, editable; on a saved chat its
/// project, locked. The model is `ChatRoutingModel`'s.
extension ChatComposerModel {
    public static let noProject = "No project"

    public var projectChip: ChatComposerChip? {
        guard let choices = newChatChoices else { return nil }
        guard let saved = conversation.feed?.conversation, conversation.conversationID != nil else {
            let name = projectID.flatMap { id in choices.projects.first { $0.id == id }?.name }
            return ChatComposerChip(label: name ?? Self.noProject, editable: conversation.conversationID == nil)
        }
        return ChatComposerChip(label: saved.project?.name ?? Self.noProject, editable: false)
    }
}
