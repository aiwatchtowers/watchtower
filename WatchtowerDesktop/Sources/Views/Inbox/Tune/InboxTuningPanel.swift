import ChatUI
import ChatWire
import SwiftUI
import WatchtowerCore

/// The Inbox's Tune panel (Inbox redesign spec §4, mockup `final.html` §4):
/// the Analytics tuning panel's pieces — its title row, empty state with
/// the figures and starters, the quiet tool lines and the composer — over
/// an `InboxTuningChat`, with the conversation's proposals as cards under
/// the reply that filed them.
///
/// Every decision is the Inbox's own (STRIP-03): Accept on a route is
/// `ActionStripViewModel.approve` pinned to the args the card drew, Decline
/// is `reject`, a failed row's Retry is `retry` where the tool may run again
/// and Dismiss is `dismiss` for a NoRetry route. A pending `save_automation`
/// is never approved here (STRIP-01/03): Accept and Edit… do what the
/// Inbox's Open Draft does (`AppState.openSaveProposalDraft`), the recipe is
/// read and saved in the automation editor. The same rows wait in Needs
/// approval.
struct InboxTuningPanel: View {
    let chat: InboxTuningChat
    let vm: ActionStripViewModel
    let onClose: () -> Void
    /// A save proposal's **Accept** and **Edit…**: the Inbox's Open Draft
    /// (`AppState.openSaveProposalDraft`).
    var onOpenSaveDraft: (SaveAutomationCardModel) -> Void = { _ in }
    var onOpenSettings: () -> Void = {}
    var catalog: AIModelCatalog = .shared
    /// The artifact a reply's card opened, in the embedded chats' sheet.
    @State private var artifact: ChatArtifactContent?

    private var engine: EmbeddedChatEngine { chat.engine }
    private var toolsState: TuningToolsState { .of(toolsAvailable: chat.toolsAvailable, catalog: catalog) }
    private var isEmpty: Bool { engine.messages.isEmpty && !engine.isQueued }

    /// Whether Accept on a proposal of `tool` opens its draft instead of
    /// approving: a save is read and saved in the automation editor.
    static func acceptOpensDraft(_ tool: String) -> Bool { tool == SaveAutomationCardModel.tool }

    var body: some View {
        VStack(spacing: 0) {
            TuningTitleRow(title: InboxTuningTexts.title, newChatTitle: InboxTuningTexts.newChat, recent: chat.recent,
                           conversationID: chat.conversationID, onSwitch: { chat.switchTo($0) },
                           onNew: { Task { await chat.startNew() } }, onClose: onClose, leading: listToggle)
            Divider()
            ChatUI.ChatFeedView(messages: feed.messages, context: feedContext)
            if !isEmpty, toolsState == .off { noToolsCard.padding(.horizontal, Spacing.medium) }
            if let error = chat.loadError {
                Label(error, systemImage: "exclamationmark.triangle")
                    .font(.caption)
                    .foregroundStyle(Tone.warning)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .padding(.horizontal, Spacing.medium)
                    .padding(.bottom, Spacing.compact)
            }
            EmbeddedChatComposer(engine: engine, placeholder: InboxTuningTexts.placeholder, density: .compact,
                                 onEscape: onClose)
        }
        .embeddedArtifactSheet($artifact)
        .macChatStyle(hooks: .app, look: .embedded)
        .task(id: ObjectIdentifier(chat)) { await chat.refreshCards() }
    }

    /// The list panel's toggle, where the card pane's header has it.
    private var listToggle: some View {
        Button { vm.listPanelHidden.toggle() } label: { Image(systemName: "sidebar.leading") }
            .buttonStyle(.kitIcon(isOn: false))
            .help(vm.listPanelHidden ? "Show List Panel (⌥⌘S)" : "Hide List Panel (⌥⌘S)")
            .accessibilityLabel(vm.listPanelHidden ? "Show List Panel" : "Hide List Panel")
    }

    private var noToolsCard: TuningNoToolsCard {
        TuningNoToolsCard(headline: TuningChatSurface.unavailableHelp(catalog: catalog),
                          detail: InboxTuningTexts.noToolsDetail, onOpenSettings: onOpenSettings)
    }

    // MARK: - Feed

    /// The chat's rows through ChatUI's feed, each reply followed by the
    /// proposals its turn filed.
    private var feed: EmbeddedChatFeed<AnyView> {
        let byTurn = chat.byTurn
        var feed = EmbeddedChatFeed(engine: engine, density: .compact, accessory: { item in
            AnyView(cards(item.message.isAssistant && !item.message.turnID.isEmpty
                              ? byTurn[item.message.turnID] ?? [] : []))
        }, openArtifact: { artifact = $0 })
        feed.showsEmptyState = false
        return feed
    }

    private var feedContext: ChatFeedContext {
        var context = feed.context(follows: true)
        context.header = AnyView(header)
        let rows = context.footer
        context.footer = AnyView(VStack(alignment: .leading, spacing: Spacing.cozy) {
            rows
            // A turn that stored no reply still shows what it proposed.
            cards(orphans)
            ForEach(chat.gone) { action in
                InboxTuningProposalCard(card: .gone(action), inFlight: false, error: nil) { _ in }
            }
        })
        return context
    }

    /// Before the rows: the figures and the starters of a new conversation.
    @ViewBuilder private var header: some View {
        if isEmpty {
            TuningEmptyState(figures: chat.figures.map(InboxTuningTexts.figures),
                             starters: toolsState == .on ? chat.figures.map(InboxTuningTexts.starters) ?? [] : [],
                             loading: false) { chat.send(starter: $0) }
            if toolsState == .off { noToolsCard }
        }
    }

    /// Proposals of turns with no assistant row on show, oldest first.
    private var orphans: [AgentAction] {
        let turns = Set(engine.messages.filter(\.message.isAssistant).map(\.message.turnID))
        return chat.actions.filter { !turns.contains($0.turnID) }
    }

    @ViewBuilder private func cards(_ actions: [AgentAction]) -> some View {
        ForEach(actions) { action in
            InboxTuningProposalCard(card: InboxTuningCard(action), inFlight: vm.actionFeed.inFlight.contains(action.id),
                                    error: vm.actionFeed.rowErrors[action.id]?.message) { press(action, $0) }
        }
    }

    private func press(_ action: AgentAction, _ press: InboxTuningCard.Press) {
        switch press {
        case .accept where Self.acceptOpensDraft(action.tool), .edit:
            onOpenSaveDraft(SaveAutomationCardModel(action: action))
        case .accept:
            decide { await vm.approve(action.id, shownArgs: action.argsJSON) }
        case .decline:
            decide { await vm.reject(action.id) }
        case .retry:
            decide { await vm.retry(action.id) }
        case .dismiss:
            decide { await vm.dismiss(action.id) }
        }
    }

    /// A decision through the Inbox, then this chat's cards read again.
    private func decide(_ run: @escaping @MainActor () async -> Void) {
        Task {
            await run()
            await chat.refreshCards()
        }
    }
}

// MARK: - Host

/// Builds the panel's `InboxTuningChat` (`InboxTuningPanelHost`'s state):
/// the chat, or why it could not be made, and the attempt Retry bumps.
@MainActor
@Observable
final class InboxTuningPanelLoader {
    typealias MakeChat = @MainActor (Int64) async throws -> InboxTuningChat?

    private(set) var chat: InboxTuningChat?
    private(set) var error: String?
    /// Bumped by Retry: the host's task builds the chat again.
    private(set) var attempt = 0

    func retry() { attempt += 1 }

    /// Builds the chat for `folderID`: a throw says why (`openFailed`), nil
    /// says the database is not open yet (`notReady`). A chat made after the
    /// task was cancelled (the panel went) is closed at once.
    func load(folderID: Int64, makeChat: MakeChat) async {
        close()
        error = nil
        let made: InboxTuningChat?
        do {
            made = try await makeChat(folderID)
        } catch is CancellationError {
            return
        } catch {
            if !Task.isCancelled { self.error = InboxTuningTexts.openFailed(error.localizedDescription) }
            return
        }
        guard !Task.isCancelled else {
            made?.close()
            return
        }
        guard let made else {
            error = InboxTuningTexts.notReady
            return
        }
        chat = made
    }

    func close() {
        chat?.close()
        chat = nil
    }
}

/// The panel once its chat is built (`InboxTuningPanelLoader`); a chat that
/// could not be made says why, with Retry and Close.
struct InboxTuningPanelHost: View {
    typealias MakeChat = InboxTuningPanelLoader.MakeChat

    /// The folder open when the panel opened.
    let folderID: Int64
    let makeChat: MakeChat
    let vm: ActionStripViewModel
    let onClose: () -> Void
    var onOpenSaveDraft: (SaveAutomationCardModel) -> Void = { _ in }
    var onOpenSettings: () -> Void = {}
    @State var loader = InboxTuningPanelLoader()

    var body: some View {
        Group {
            if let chat = loader.chat {
                InboxTuningPanel(chat: chat, vm: vm, onClose: onClose, onOpenSaveDraft: onOpenSaveDraft,
                                 onOpenSettings: onOpenSettings)
            } else if let error = loader.error {
                VStack(alignment: .leading, spacing: Spacing.regular) {
                    Label(error, systemImage: "exclamationmark.triangle")
                        .font(.caption)
                        .foregroundStyle(Tone.warning)
                    HStack(spacing: Spacing.regular) {
                        Button(TuningChatTexts.retry) { loader.retry() }
                            .buttonStyle(.kitSecondary)
                        Button("Close", action: onClose)
                            .buttonStyle(.kitQuiet)
                    }
                    .controlSize(.small)
                }
                .padding(Spacing.medium)
                .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
            } else {
                ProgressView().controlSize(.small)
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
            }
        }
        .task(id: loader.attempt) { await loader.load(folderID: folderID, makeChat: makeChat) }
        .onDisappear { loader.close() }
        .onExitCommand(perform: onClose)
    }
}
