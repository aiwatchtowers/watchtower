import ChatWire
import SwiftUI
import WatchtowerDesign

/// What the menu on a chat's title offers now (#3691): the model choices, then the project.
struct ChatTitleMenuContent: Equatable {
    enum Project: Equatable {
        /// A new chat: its project can still be picked (nil: none).
        case choose([ChatList.Project], current: Int64?)
        /// The project of a saved chat, or of a first question on its way.
        case fixed(String)
    }

    /// `ChatRoutingModel.titleMenu`; none without a model list.
    var models: [ChatRoutingMenuSection]
    /// Off while a turn runs or a question is on its way.
    var modelsEnabled: Bool
    /// nil: no Project section.
    var project: Project?

    /// Nothing to choose, so the title stays plain text: a fixed project alone is not a choice.
    var isEmpty: Bool {
        if case .choose = project { return false }
        return models.isEmpty
    }

    /// `listed`: the saved chat's row in the list, which names its project before the feed comes.
    @MainActor
    static func make(
        routing: ChatRoutingModel?, composer: ChatComposerModel, offersProject: Bool, listed: ChatList.Conversation? = nil
    ) -> Self {
        Self(models: routing?.titleMenu ?? [], modelsEnabled: routing.map { $0.showsPill && !$0.isBusy } ?? false,
             project: offersProject ? project(of: composer, listed: listed) : nil)
    }

    @MainActor
    private static func project(of composer: ChatComposerModel, listed: ChatList.Conversation?) -> Project? {
        guard let choices = composer.newChatChoices, let chip = composer.projectChip else { return nil }
        if composer.canPickProject { return .choose(choices.projects, current: composer.projectID) }
        if composer.conversation.conversationID == nil || composer.conversation.feed != nil { return .fixed(chip.label) }
        if let listed { return .fixed(listed.project?.name ?? ChatComposerModel.noProject) }
        // A chat just made by its first question: the project picked for it. Else nobody has said yet.
        return choices.projects.first { $0.id == composer.projectID }.map { .fixed($0.name) }
    }
}

/// The menu on the title of a phone chat. It is toolbar content and not a modifier around the screen: the model list
/// often comes late, and a changed wrapper would build the chat again, without its place and its text. With nothing to
/// choose there is no menu. The Mac does not use it.
public struct ChatTitleMenu: ToolbarContent {
    private let routing: ChatRoutingModel?
    private let composer: ChatComposerModel
    private let offersProject: Bool
    private let listed: ChatList.Conversation?

    /// `listed`: the saved chat's row in the chat list, when there is one.
    public init(
        routing: ChatRoutingModel?, composer: ChatComposerModel, offersProject: Bool, listed: ChatList.Conversation? = nil
    ) {
        self.routing = routing
        self.composer = composer
        self.offersProject = offersProject
        self.listed = listed
    }

    public var body: some ToolbarContent {
        let content = ChatTitleMenuContent.make(routing: routing, composer: composer, offersProject: offersProject, listed: listed)
        if !content.isEmpty {
            ToolbarTitleMenu { ChatTitleMenuItems(content: content, routing: routing, composer: composer) }
        }
    }
}

/// The same menu on a title that the screen draws itself (the phone's Watchman chat): the bar gives a principal item no
/// title menu. With nothing to choose it is the plain title.
public struct ChatTitleMenuButton<Title: View>: View {
    private let routing: ChatRoutingModel?
    private let composer: ChatComposerModel
    private let offersProject: Bool
    private let title: Title

    public init(
        routing: ChatRoutingModel?, composer: ChatComposerModel, offersProject: Bool, @ViewBuilder title: () -> Title
    ) {
        self.routing = routing
        self.composer = composer
        self.offersProject = offersProject
        self.title = title()
    }

    public var body: some View {
        let content = ChatTitleMenuContent.make(routing: routing, composer: composer, offersProject: offersProject)
        if content.isEmpty {
            title
        } else {
            Menu {
                ChatTitleMenuItems(content: content, routing: routing, composer: composer)
            } label: {
                HStack(spacing: Spacing.small) {
                    title.foregroundStyle(.primary)
                    Image(systemName: "chevron.down")
                        .font(.caption.weight(.semibold))
                        .foregroundStyle(.secondary)
                        .accessibilityHidden(true)
                }
            }
        }
    }
}

/// The menu's lines: the models, then the project.
private struct ChatTitleMenuItems: View {
    let content: ChatTitleMenuContent
    let routing: ChatRoutingModel?
    let composer: ChatComposerModel

    var body: some View {
        if let routing { models(content, routing: routing) }
        if let project = content.project { projectSection(project) }
    }

    private func models(_ content: ChatTitleMenuContent, routing: ChatRoutingModel) -> some View {
        ForEach(content.models) { section in
            if let title = section.title {
                Section(title) { choices(section, routing: routing) }
            } else {
                Section { choices(section, routing: routing) }
            }
        }
        .disabled(!content.modelsEnabled)
        .accessibilityIdentifier("chat.composer.model")
    }

    private func choices(_ section: ChatRoutingMenuSection, routing: ChatRoutingModel) -> some View {
        ForEach(section.items) { item in
            choice(item.label, isCurrent: routing.isCurrent(item)) { _ = routing.pickIfOffered(item) }
        }
    }

    private func projectSection(_ project: ChatTitleMenuContent.Project) -> some View {
        Section("Project") {
            switch project {
            case let .choose(projects, current):
                choice(ChatComposerModel.noProject, isCurrent: current == nil) { _ = composer.pickProjectIfOffered(nil) }
                ForEach(projects) { project in
                    choice(project.name, isCurrent: project.id == current) { _ = composer.pickProjectIfOffered(project.id) }
                }
            case let .fixed(name):
                Text(name)
            }
        }
        .accessibilityIdentifier("chat.composer.project")
    }

    /// One line of the menu; the present choice has the checkmark.
    private func choice(_ label: String, isCurrent: Bool, onPick: @escaping () -> Void) -> some View {
        Toggle(label, isOn: Binding(get: { isCurrent }, set: { _ in onPick() }))
    }
}

extension ChatComposerModel {
    /// A new chat whose first question has not gone: a send on its way took the project already.
    var canPickProject: Bool { projectChip?.editable == true && !isSending }

    /// Picks the project of a new chat (nil: none). False when the choice came too late: the chat is made, its first
    /// question is on its way, or the project is not in the list.
    func pickProjectIfOffered(_ id: Int64?) -> Bool {
        guard canPickProject else { return false }
        if let id, newChatChoices?.projects.contains(where: { $0.id == id }) != true { return false }
        projectID = id
        return true
    }
}
