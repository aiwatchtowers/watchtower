import AppKit
import ChatUI
import ChatWire
import SwiftUI
import WatchtowerCore

/// The main chat, and over it the feed of the helper the owner opened (spec 2026-12-19-chat-finish §6). The chat stays
/// mounted under it, out of sight and out of reach, so closing the helper finds the feed where the owner left it.
struct ChatHelperCover<Chat: View>: View {
    let chatVM: ChatViewModel
    @ViewBuilder let chat: () -> Chat

    var body: some View {
        let opened = chatVM.openedHelper
        ZStack {
            VStack(spacing: 0) { chat() }
                .opacity(opened == nil ? 1 : 0)
                .allowsHitTesting(opened == nil)
                .disabled(opened != nil)
                .accessibilityHidden(opened != nil)
            if let opened {
                ChatHelperFeedView(chatVM: chatVM, opened: opened).id(opened.helper.id)
            }
        }
        // Esc from wherever the keyboard is in the chat; without a helper or open steps it is the host's own.
        .onExitCommand(perform: opened != nil || chatVM.showsLiveSteps || chatVM.showsSourcesOverFeed ? { chatVM.closeTopmost() } : nil)
    }
}

/// One helper's work, read only: the task, its texts and its steps in order. No composer, and no Stop: the answer's own
/// Stop ends its helpers.
struct ChatHelperFeedView: View {
    let chatVM: ChatViewModel
    let opened: ChatViewModel.OpenedHelper
    /// A fixed clock for the visual fixtures and the tests.
    var referenceDate: Date?
    @Environment(AppState.self) private var appState
    @State private var artifact: ChatArtifactContent?
    @FocusState private var focused: Bool

    static let readOnlyLine = "This helper works for the chat. Write in the chat itself."
    static let waitingLine = "Waiting for your approval in the chat"
    static let readError = "Couldn’t read this helper’s work."

    private var helper: ChatFeed.Helper { opened.helper }
    private var feed: ChatHelperFeedModel { opened.feed }

    var body: some View {
        VStack(spacing: 0) {
            TimelineView(.periodic(from: .now, by: 1)) { context in
                AgentFeedHeader(backTitle: chatVM.title ?? "Chat", title: ChatLiveWork.title(helper),
                                status: ChatLiveWork.status(helper, now: referenceDate ?? context.date)) {
                    chatVM.closeHelperOrSteps()
                }
            }
            Divider()
            content
                .frame(maxWidth: .infinity, maxHeight: .infinity)
            liveLine
                .frame(maxWidth: Self.columnWidth)
            AgentFeedFooter(text: Self.readOnlyLine)
                .overlay(RoundedRectangle(cornerRadius: Radius.container).strokeBorder(Stroke.hairlineColor, lineWidth: Stroke.hairline))
                .padding(Spacing.medium)
                .frame(maxWidth: Self.columnWidth)
        }
        // Esc works without another click.
        .focusable()
        .focusEffectDisabled()
        .focused($focused)
        .onKeyPress(.escape) {
            chatVM.closeHelperOrSteps()
            return .handled
        }
        .onAppear { focused = true }
        .accessibilityElement(children: .contain)
        .accessibilityLabel(ChatLiveWork.title(helper))
    }

    /// The chat's own column.
    private static let columnWidth: CGFloat = 760

    @ViewBuilder private var content: some View {
        if let page = feed.page {
            ChatUI.ChatFeedView(messages: ChatHelperTranscript.messages(page, startedAt: helper.startedAt), context: context(page),
                                reader: .none)
                .embeddedArtifactSheet($artifact)
        } else if feed.loadFailed {
            retryLine
        } else {
            ProgressView().controlSize(.small)
        }
    }

    private func context(_ page: ChatHelperPage) -> ChatFeedContext {
        var actions = ChatPartActions(openURL: appState.openChatLink, copy: Self.copy)
        actions.openArtifact = { artifact = $0 }
        actions.showsSources = false
        actions.showsStepsInFull = true
        var rows = ChatRowActions(copy: Self.copy)
        rows.allowsEdit = false
        rows.allowsRegenerate = false
        var context = ChatFeedContext(isTurnRunning: page.status == "running", partActions: actions, rowActions: rows)
        // Read only: a question in the helper's text takes no answer here, also once the helper ended.
        context.holdsTurns = true
        context.follow = ChatFeedFollow(conversationID: helper.id)
        context.columnMaxWidth = Self.columnWidth
        context.footer = footer(page)
        return context
    }

    private static func copy(_ text: String) {
        NSPasteboard.general.clearContents()
        NSPasteboard.general.setString(text, forType: .string)
    }

    /// After the last event: what the feed leaves out, why the helper failed, what it waits for, a failed read.
    private func footer(_ page: ChatHelperPage) -> AnyView? {
        let failure = page.status == "failed" ? ChatLiveWork.failure(page.error) : nil
        guard feed.droppedLine != nil || failure != nil || feed.isWaitingForApproval || feed.loadFailed else { return nil }
        return AnyView(VStack(alignment: .leading, spacing: Spacing.regular) {
            if let dropped = feed.droppedLine { Text(dropped).foregroundStyle(.secondary) }
            if let failure { Text(failure).foregroundStyle(Tone.error).textSelection(.enabled) }
            if feed.isWaitingForApproval {
                HStack(spacing: Spacing.regular) {
                    Text(Self.waitingLine).foregroundStyle(Tone.warning)
                    Button("Show") { chatVM.showHelperApproval() }.buttonStyle(.kitSecondary).controlSize(.small)
                }
            }
            if feed.loadFailed { retryLine }
        }
        .font(.callout)
        .frame(maxWidth: .infinity, alignment: .leading))
    }

    private var retryLine: some View {
        HStack(spacing: Spacing.regular) {
            Text(Self.readError).foregroundStyle(Tone.warning)
            Button("Retry") { Task { await feed.retry() } }.buttonStyle(.kitSecondary).controlSize(.small)
        }
        .font(.callout)
    }

    /// What the helper does now; gone once it ended.
    @ViewBuilder private var liveLine: some View {
        if let page = feed.page, page.status == "running" {
            TimelineView(.periodic(from: .now, by: 1)) { context in
                let now = referenceDate ?? context.date
                LiveWorkLine(
                    snapshot: ChatLiveWork.snapshot(of: page, startedAt: helper.startedAt, now: now), error: nil, loaded: true,
                    working: true, stateAt: nil, finished: ChatLiveWork.finished([]), paneKey: "helper-\(helper.id)",
                    memory: chatVM.livePanes, onRetry: {}, onOpenAgent: { _ in }, referenceDate: now
                )
            }
        }
    }
}
