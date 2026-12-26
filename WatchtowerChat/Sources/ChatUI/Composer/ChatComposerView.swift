import ChatWire
import SwiftUI
import WatchtowerChatText
import WatchtowerDesign

/// The shell's own files that go with the next send (the phone's staged files, uploaded by its client): the field's
/// chips show them with their upload state, Retry on a refused one.
public struct ChatComposerShellFiles {
    public let attachments: [ChatComposerAttachment]
    public let progress: AttachmentProgress
    public let onRemove: (Int64) -> Void
    public let onRetry: (Int64) -> Void

    public init(
        attachments: [ChatComposerAttachment],
        progress: AttachmentProgress,
        onRemove: @escaping (Int64) -> Void,
        onRetry: @escaping (Int64) -> Void
    ) {
        self.attachments = attachments
        self.progress = progress
        self.onRemove = onRemove
        self.onRetry = onRetry
    }
}

/// The main chat's composer on the Mac and the phone (unified chat spec §6.1, ask #1409): the state line when the
/// chat cannot be reached, the `@`/`/` picker over the field, the quote batch, the mention and skill chips, the
/// routing accessory slot, and the shared field (Enter sends, Esc stops, ↑ in an empty field edits the last message,
/// attachments, Send or Stop). The text stays until the engine applies the send (CHAT-01). While the assistant answers
/// the round button is Send whenever the field holds something (the message queues, shown right above the field) and
/// Stop only with an empty field.
public struct ChatComposerView: View {
    @Bindable var model: ChatComposerModel
    let field: ChatComposerFieldConfig
    /// The shell's attach button left of the field (the phone's + menu); nil: none.
    var attachButton: AnyView?
    /// The routing pill and its lines (`ChatRoutingAccessory`): under the field on the Mac, over it on the phone, with
    /// the phone's project menu beside the pill. With `ChatUIStyle.routingInTitle` only the lines, when something is
    /// off. Nil: no routing accessory.
    var routing: ChatRoutingModel?
    /// Files from the paperclip's open panel, a drop or a pasted Finder file (the Mac); nil: no paperclip, no drop.
    var onAttachFiles: (([URL]) -> Void)?
    /// A paste that becomes a file (an image, a PDF, a long text); true once attached. nil: ⌘V inserts text.
    var onPasteData: ((Data, String) async -> Bool)?
    /// The shell's own files (the phone); nil shows the model's attachments.
    var shellFiles: ChatComposerShellFiles?
    /// The shell's send (the Mac's landing and ⌘/ panel); nil sends the model.
    var onSend: (() -> Void)?
    /// The shell's own attachment error (the Mac's staging of a paste).
    var attachmentError: String?
    /// The shell's own use of Esc, asked first: true when it closed something (the Mac's live steps), so Esc does not
    /// stop the answer.
    var onEscape: (() -> Bool)?
    /// The caret at the last edit (UTF-16 offset): a mouse pick resolves the active `@`/`/` trigger at it.
    @State private var lastCursor = 0
    @Environment(\.chatUIStyle) private var style

    public init(
        model: ChatComposerModel,
        field: ChatComposerFieldConfig,
        attachButton: AnyView? = nil,
        routing: ChatRoutingModel? = nil,
        onAttachFiles: (([URL]) -> Void)? = nil,
        onPasteData: ((Data, String) async -> Bool)? = nil,
        shellFiles: ChatComposerShellFiles? = nil,
        onSend: (() -> Void)? = nil,
        onEscape: (() -> Bool)? = nil,
        attachmentError: String? = nil
    ) {
        self.model = model
        self.field = field
        self.attachButton = attachButton
        self.routing = routing
        self.onAttachFiles = onAttachFiles
        self.onPasteData = onPasteData
        self.shellFiles = shellFiles
        self.onSend = onSend
        self.attachmentError = attachmentError
        self.onEscape = onEscape
    }

    private var conversation: ChatConversationModel { model.conversation }
    private var picker: ComposerPickerModel { model.picker }

    public var body: some View {
        VStack(alignment: .leading, spacing: ComposerMetrics.stack) {
            if let content = model.stateLine {
                ChatStateLineView(content: content) { conversation.performStateAction() }
                    .padding(.horizontal, ComposerMetrics.inset)
            }
            if picker.isOpen {
                ComposerPickerList(items: picker.items, selectedIndex: picker.selectedIndex) { index in
                    if let edit = picker.accept(index: index, text: model.draft, cursor: lastCursor) {
                        model.typedDraft = edit.text
                        lastCursor = edit.cursor
                    }
                }
            }
            // The phone's routing pill and project menu come first, as its chips did before the shared composer.
            if style.routingInTitle {
                // In the stack only with a line: an empty child would still take its spacing.
                if let routing, case let lines = routing.phoneLines, !lines.isEmpty { ChatRoutingLines(model: routing, lines: lines) }
            } else if ComposerMetrics.accessoryAboveField {
                accessorySlot
            }
            if !model.quotes.isEmpty {
                QuoteBatchView(
                    quotes: model.quotes,
                    onEditComment: { id, comment in
                        if let index = model.quotes.firstIndex(where: { $0.id == id }) { model.quotes[index].comment = comment }
                    },
                    onRemove: { id in model.quotes.removeAll { $0.id == id } }
                )
            }
            ComposerChipsRow(
                mentions: picker.mentions,
                skill: picker.skill,
                onRemoveMention: { picker.removeMention($0) },
                onRemoveSkill: { picker.clearSkill() }
            )
            if !model.visibleQueued.isEmpty {
                QueuedMessagesView(messages: model.visibleQueued, caption: model.queueCaption, onEdit: { model.editQueued($0) },
                                   onRemove: { model.removeQueued($0) })
            }
            ChatComposerBar(status: status, input: input) {
                if !ComposerMetrics.accessoryAboveField, !style.routingInTitle { accessorySlot }
            }
            if !ComposerMetrics.noticeAsStatus, let line = model.line {
                Text(line).font(.caption).foregroundStyle(.secondary)
            }
        }
        .padding(ComposerMetrics.padding)
        .background {
            // The refresh runs with no line on screen too.
            if style.routingInTitle, let routing { Color.clear.routingRefresh(routing, isBusy: routing.isBusy) }
        }
        .accessibilityIdentifier("chat.composer")
    }

    /// The Mac shows the composer's notice (or why Send is off over the length cap) as the status line's error over
    /// the field; the phone shows its line under.
    private var status: ChatComposerStatus? {
        guard ComposerMetrics.noticeAsStatus else { return nil }
        return model.statusNotice.map(ChatComposerStatus.error)
    }

    /// The surface's config with what the composer model adds: its quotes (and an edit that keeps its message's files,
    /// sendable blank) as pending content, its Send verdict,
    /// its queue, and whether the message Send would carry (quotes and all) is over the limit.
    static func fieldConfig(_ field: ChatComposerFieldConfig, model: ChatComposerModel) -> ChatComposerFieldConfig {
        var config = field
        config.hasPendingContent = config.hasPendingContent || !model.quotes.isEmpty
            || (model.editing != nil && model.editKeepsFiles)
        config.sendBlocked = config.sendBlocked || !model.canSend
        config.filesNeedText = config.filesNeedText || model.filesNeedText
        // The AI chat queues a message sent while the assistant answers (`ChatComposerModel.queued`).
        config.sendWhileStreaming = true
        config.overLimit = !model.fits
        return config
    }

    private var input: ChatComposerField {
        let config = Self.fieldConfig(field, model: model)
        let canStop = conversation.canStop
        return ChatComposerField(
            text: $model.typedDraft,
            isStreaming: conversation.isTurnRunning || model.isSending,
            config: config,
            onSend: send,
            onStop: canStop ? { Task { await conversation.cancelTurn() } } : nil,
            onEscape: {
                if onEscape?() == true { return }
                Task { await conversation.cancelTurn() }
            },
            onArrowUpWhenEmpty: { model.beginEditingLast() },
            attachments: shellFiles?.attachments ?? model.attachments,
            attachmentProgress: shellFiles?.progress ?? AttachmentProgress(
                importing: model.importing, removing: model.removing, sendWaits: model.isWaitingForAttachments
            ),
            attachmentError: attachmentError,
            onAttachFiles: onAttachFiles,
            onPasteData: onPasteData,
            onRemoveAttachment: shellFiles?.onRemove ?? { id in Task { await model.removeAttachment(id) } },
            onRetryAttachment: shellFiles?.onRetry,
            onCursorChange: { text, cursor in
                lastCursor = cursor
                picker.update(text: text, cursor: cursor)
            },
            onPickerKey: { key, text, cursor in picker.handle(key, text: text, cursor: cursor) }
        )
        .attachButton(attachButton)
    }

    private func send() {
        if let onSend {
            onSend()
        } else {
            Task { await model.send() }
        }
    }

    /// The routing accessory slot: the shared pill and its lines, with the phone's project menu on a new chat.
    @ViewBuilder private var accessorySlot: some View {
        if let routing {
            ChatRoutingAccessory(model: routing, isBusy: conversation.isTurnRunning || model.isSending,
                                 reachable: conversation.reachability == .connected,
                                 projects: model.newChatChoices, projectID: $model.projectID)
        }
    }
}
