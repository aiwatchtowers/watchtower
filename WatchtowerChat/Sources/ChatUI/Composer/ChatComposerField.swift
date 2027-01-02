import SwiftUI
import WatchtowerChatText
import WatchtowerDesign

/// How one surface sets up the composer field.
public struct ChatComposerFieldConfig {
    public var placeholder: String
    /// The field grows to this height, then scrolls (the main chat about 40 % of the window, Discuss 120).
    public var maxHeight: CGFloat = 120
    /// Why this provider takes no images or PDFs (U1): the paperclip picks text files only, with this help; a
    /// dropped or pasted image or PDF is not added and the reason shows. nil: it takes them.
    public var attachUnavailableReason: String?
    /// Why this provider takes images but no PDFs. nil: it takes them.
    public var pdfUnavailableReason: String?
    /// Content outside the text that is also sent (the quote batch, the Workchat's files): Send is on with an
    /// empty field.
    public var hasPendingContent = false
    /// Files alone never make a message: Send needs text (the Watchman chat, whose turn is the owner's words; the
    /// main chat sends a message of files only).
    public var filesNeedText = false
    /// The field takes the keyboard as it is made (the ⌘/ panel).
    public var autoFocus = false
    /// Each new value puts the keyboard in the field, caret at the end.
    public var focusRequest: UUID?
    /// Send is off whatever the field holds (the chat cannot be reached, or it is gone); the text stays.
    public var sendBlocked = false
    /// Send is off for a moment (a file attaches): with something to send the button stays Send, not Stop.
    public var sendPaused = false
    /// The round button is Send whenever there is something to send, even while the agent works (Stop only with
    /// nothing to send): the Workchat, whose agent takes a line mid-turn, and the AI chat and the Mac's embedded chats,
    /// which queue the message behind the running turn. false: Stop while streaming.
    public var sendWhileStreaming = false
    /// A pasted image or long text goes into the field as a token (`[Image #1]`, `[Pasted text #2 +42 lines]`,
    /// `ComposerPasteRoute`) through `onInlinePaste`: the Workchat. false: an image is an attachment chip and a long
    /// text a field chip (the AI chat). A dropped or picked file is an attachment chip either way.
    public var inlinePastes = false
    /// The kind of each token number that has a payload (`inlinePastes`): one Backspace removes such a token of that
    /// kind whole.
    public var livePastes: [Int: PasteKind] = [:]
    /// The Mac's paperclip opens a menu — "Paste …", titled by what the clipboard holds, and "Attach files…" —
    /// instead of the open panel (the Workchat, #2201 §4).
    public var pasteMenu = false
    /// The round button is Stop only while this client may stop the running reply; otherwise Send, off while it runs
    /// (the phone's Tune sheet: each device stops only its own turn).
    public var stopOnlyWhenActive = false
    /// The draft's name: where the field keeps its chips across a rebuild (`ComposerChipsCache`, #2833 D8); nil: it
    /// keeps none. No two live fields may share one.
    public var chipsKey: String?
    /// The Workchat only: the text behind each of its own live `[Pasted text #N …]` tokens, so they open the same
    /// popover as a field chip (#2833 §4.6).
    public var livePasteTexts: [Int: String] = [:]
    /// The Workchat only: ⌘Z of a Remove or Expand on one of its text tokens hands back the token's number and text,
    /// which the model dropped when the label left its draft (#2833 §4.6).
    public var restorePaste: ((Int, String) -> Void)?
    /// The host's verdict on the message Send would carry (the AI chat's quotes count): whether it is past the
    /// limit, which then also offers the over-limit attach (G4). false: the field's own text decides alone (the
    /// message holds that text, so a host's "fits" never hides a field that is over).
    public var overLimit = false

    public init(
        placeholder: String,
        maxHeight: CGFloat = 120,
        attachUnavailableReason: String? = nil,
        pdfUnavailableReason: String? = nil,
        hasPendingContent: Bool = false,
        filesNeedText: Bool = false,
        autoFocus: Bool = false,
        focusRequest: UUID? = nil,
        sendBlocked: Bool = false,
        sendPaused: Bool = false,
        sendWhileStreaming: Bool = false,
        inlinePastes: Bool = false,
        livePastes: [Int: PasteKind] = [:],
        pasteMenu: Bool = false,
        chipsKey: String? = nil,
        livePasteTexts: [Int: String] = [:],
        restorePaste: ((Int, String) -> Void)? = nil,
        overLimit: Bool = false
    ) {
        self.placeholder = placeholder
        self.maxHeight = maxHeight
        self.attachUnavailableReason = attachUnavailableReason
        self.pdfUnavailableReason = pdfUnavailableReason
        self.hasPendingContent = hasPendingContent
        self.filesNeedText = filesNeedText
        self.autoFocus = autoFocus
        self.focusRequest = focusRequest
        self.sendBlocked = sendBlocked
        self.sendPaused = sendPaused
        self.sendWhileStreaming = sendWhileStreaming
        self.inlinePastes = inlinePastes
        self.livePastes = livePastes
        self.pasteMenu = pasteMenu
        self.chipsKey = chipsKey
        self.livePasteTexts = livePasteTexts
        self.restorePaste = restorePaste
        self.overLimit = overLimit
    }
}

/// What the phone's text view needs of the field's chips (#2833 §4.2; the Mac's takes `ComposerChipWiring`): the
/// state, the surface's binding, the last outside write the field took in (an `.append` keeps the undo stack, D12),
/// whether pastes go to the model (`inlinePastes`) and the surface takes files (the over-limit attach, D13), and the
/// over-limit attach's in-flight guard, shared with the link above the field so one payload is never staged twice.
struct ComposerFieldWiring {
    let state: Binding<ComposerFieldState>
    let bound: Binding<String>
    let outside: ComposerFieldState.ExternalResult
    let inlinePastes: Bool
    let canAttach: Bool
    var attaching: Binding<Bool> = .constant(false)
    /// `ChatComposerFieldConfig.overLimit`.
    var hostOverLimit = false
    /// Counts the binding changes `outside` came from: a text view applies one write once (a later change of the
    /// display under the same count is the field's own write, not that outside write again).
    var outsideSerial = 0
}

/// The one input row every chat uses, on the Mac and the phone: the attachment notices and chips, the paperclip,
/// the field (the platform's text view) and the round Send/Stop. It holds no
/// model: it edits its binding and calls its closures.
public struct ChatComposerField: View {
    @Binding var text: String
    let isStreaming: Bool
    let config: ChatComposerFieldConfig
    let onSend: () -> Void
    var onStop: (() -> Void)?
    var onEscape: (() -> Void)?
    var onArrowUpWhenEmpty: (() -> Void)?
    var attachments: [ChatComposerAttachment]
    var attachmentProgress: AttachmentProgress
    var attachmentError: String?
    var onAttachFiles: (([URL]) -> Void)?
    var onPasteData: ((Data, String) async -> Bool)?
    /// `inlinePastes`: keeps a pasted image or long text and returns the token to insert at the paste; nil inserts
    /// nothing (the paste was not taken, and the owner's model says why).
    var onInlinePaste: ((InlinePaste) async -> String?)?
    /// A token `onInlinePaste` returned that the field could not insert: the owner lets its payload go.
    var onInlinePasteDropped: ((String) -> Void)?
    var onRemoveAttachment: ((Int64) -> Void)?
    var onRetryAttachment: ((Int64) -> Void)?
    var onCursorChange: ((String, Int) -> Void)?
    var onPickerKey: ((ComposerPickerKey, String, Int) -> ComposerKeyResult)?
    /// ⌥↓ in the Mac's field (the Workchat steps list), asked when the key goes down: true = handled; false or
    /// nil = the key does what it always did.
    var onOptionArrowDown: (() -> Bool)?
    /// The phone's + left of the field: the shell's own menu (the files come back through the shell, not
    /// `onAttachFiles`).
    var attachButton: AnyView?

    @Environment(\.chatUIStyle) private var style
    @State private var inputHeight: CGFloat = 22
    /// The field's chips over `text` (#2833 §4.2): the text view shows its `display`, the binding gets the
    /// expanded text.
    @State private var fieldState: ComposerFieldState
    /// The last outside write the field took in (`external`): the phone's text view appends an `.append` undoably
    /// and clears its undo stack on any other outside write (D12).
    @State private var outsideWrite: ComposerFieldState.ExternalResult = .none
    @State private var outsideSerial = 0
    /// The over-limit attach is on its way: its link hides, so a second click sends no second file.
    @State private var attachingOverLimit = false
    /// The U1 reason after a refused drop or paste; cleared on the next accepted one.
    @State private var refusedNotice: String?
    /// Set by the paperclip's "Paste …" item: the field pastes the clipboard.
    @State private var pasteRequest: UUID?
    /// The paperclip's view, where its menu opens.
    @State private var attachAnchor = ComposerMenuAnchor()
    /// The last change to the text made outside the text view that its ⌘Z undoes (the Mac's, #2833 D12).
    @State private var outsideEdit: ComposerOutsideEdit?

    public init(
        text: Binding<String>,
        isStreaming: Bool,
        config: ChatComposerFieldConfig,
        onSend: @escaping () -> Void,
        onStop: (() -> Void)? = nil,
        onEscape: (() -> Void)? = nil,
        onArrowUpWhenEmpty: (() -> Void)? = nil,
        attachments: [ChatComposerAttachment] = [],
        attachmentProgress: AttachmentProgress = .init(),
        attachmentError: String? = nil,
        onAttachFiles: (([URL]) -> Void)? = nil,
        onPasteData: ((Data, String) async -> Bool)? = nil,
        onRemoveAttachment: ((Int64) -> Void)? = nil,
        onRetryAttachment: ((Int64) -> Void)? = nil,
        onCursorChange: ((String, Int) -> Void)? = nil,
        onPickerKey: ((ComposerPickerKey, String, Int) -> ComposerKeyResult)? = nil,
        onInlinePaste: ((InlinePaste) async -> String?)? = nil,
        onInlinePasteDropped: ((String) -> Void)? = nil,
        onOptionArrowDown: (() -> Bool)? = nil
    ) {
        _text = text
        self.isStreaming = isStreaming
        self.config = config
        self.onSend = onSend
        self.onStop = onStop
        self.onEscape = onEscape
        self.onArrowUpWhenEmpty = onArrowUpWhenEmpty
        self.attachments = attachments
        self.attachmentProgress = attachmentProgress
        self.attachmentError = attachmentError
        self.onAttachFiles = onAttachFiles
        self.onPasteData = onPasteData
        self.onRemoveAttachment = onRemoveAttachment
        self.onRetryAttachment = onRetryAttachment
        self.onCursorChange = onCursorChange
        self.onPickerKey = onPickerKey
        self.onInlinePaste = onInlinePaste
        self.onInlinePasteDropped = onInlinePasteDropped
        self.onOptionArrowDown = onOptionArrowDown
        // Read here, not on appear: the first frame already shows the cached chips (no raw-text flash).
        _fieldState = State(initialValue: .initial(bound: text.wrappedValue, key: config.chipsKey,
                                                   cache: .shared))
    }

    /// The same field with the shell's own attach button left of it (the phone's +).
    func attachButton(_ button: AnyView?) -> Self {
        var copy = self
        copy.attachButton = button
        return copy
    }

    public var body: some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            if let refusedNotice {
                Text(refusedNotice)
                    .font(.caption)
                    .foregroundStyle(.secondary)
                    .padding(.horizontal, ComposerMetrics.inset)
            }
            if let attachmentError {
                Text(attachmentError)
                    .font(.caption)
                    .foregroundStyle(.red)
                    .padding(.horizontal, ComposerMetrics.inset)
            }
            if attachmentProgress.sendWaits {
                Text("Sending once the files are attached…")
                    .font(.caption)
                    .foregroundStyle(.secondary)
                    .padding(.horizontal, ComposerMetrics.inset)
            }
            if !attachments.isEmpty || !attachmentProgress.isEmpty {
                AttachmentChipsView(attachments: attachments, onRemove: onRemoveAttachment, onRetry: onRetryAttachment,
                                    progress: attachmentProgress)
                    .padding(.horizontal, ComposerMetrics.chipsInset)
            }
            if let chip = fieldState.overLimitChip(hostOverLimit: config.overLimit), let pastableData,
               !attachingOverLimit {
                Button("Attach Pasted text #\(chip) as a file") {
                    attachOverLimit(chip, using: pastableData)
                }
                .buttonStyle(.borderless)
                .font(.caption)
                .padding(.horizontal, ComposerMetrics.inset)
            }
            row
        }
        .onChange(of: text) { _, bound in
            // Another draft (its key changed with the text): its own chips, and no ⌘Z back into the last one. This is
            // the one key-change path; `.onChange(of: chipsKey)` below runs the same `switchDraft`, and
            // whichever fires second finds the key already followed and does nothing.
            guard config.chipsKey == fieldState.key else { return switchDraft(to: config.chipsKey) }
            let before = fieldState
            let result = fieldState.external(bound: bound)
            // The phone's view reads `outsideWrite` to apply it: only this change (an owner edit or the field's own
            // write resets it to `.none`), once per `outsideSerial`.
            outsideWrite = result
            outsideSerial &+= 1
            // The Mac's view takes `outsideEdit` as one undoable step.
            switch result {
            case .append:
                outsideEdit = ComposerOutsideEdit(wake: [])
            case .replace("") where !before.display.isEmpty:
                // A send: ⌘Z brings the text back and every chip it held awake, so a chip removed before the send
                // comes back live with its own later ⌘Z.
                outsideEdit = ComposerOutsideEdit(wake: before.chips.awakeEntries)
            case .replace, .none:
                break
            }
        }
        .onChange(of: config.chipsKey) { _, key in switchDraft(to: key) }
        .onChange(of: fieldState.cacheEntry) { _, entry in
            // One snapshot of key and chips: a draft's chips never land under another draft's key.
            ComposerChipsCache.shared.save(entry)
        }
        .composerFileDrop(enabled: onAttachFiles != nil, accept: acceptDropped)
    }

    private var row: some View {
        HStack(alignment: .bottom, spacing: ComposerMetrics.rowSpacing) {
            if let onAttachFiles {
                ComposerAttachButton(help: attachHelp, anchor: config.pasteMenu ? attachAnchor : nil) {
                    let pick = {
                        ComposerFilePanel.pick(attach: config.attachUnavailableReason,
                                               pdf: config.pdfUnavailableReason, onAttachFiles)
                    }
                    if config.pasteMenu {
                        ComposerAttachMenu.show(anchor: attachAnchor, paste: { pasteRequest = UUID() }, attach: pick)
                    } else {
                        pick()
                    }
                }
            } else if let attachButton {
                attachButton
            }
            style.composerFieldBackground(AnyView(input))
            switch buttonMode {
            case .sendButton(let active):
                style.sendStopButton(isStreaming: false, active: active) {
                    #if os(macOS)
                    ComposedText.commit()
                    #endif
                    onSend()
                }
            case .stopButton(let active):
                style.sendStopButton(isStreaming: true, active: active) { onStop?() }
            }
        }
        .padding(.horizontal, ComposerMetrics.rowInset)
        .padding(.vertical, ComposerMetrics.rowVertical)
    }

    private var input: some View {
        var input = ChatComposerTextInput(
            text: displayText,
            height: $inputHeight,
            placeholder: config.placeholder,
            maxHeight: config.maxHeight,
            onEscape: onEscape,
            onArrowUpWhenEmpty: onArrowUpWhenEmpty,
            onPasteData: pastableData,
            onAttachFiles: attachableFiles,
            onInlinePaste: config.inlinePastes ? onInlinePaste : nil,
            onInlinePasteDropped: onInlinePasteDropped,
            livePastes: config.livePastes,
            onCursorChange: boundCursorChange,
            onPickerKey: boundPickerKey,
            onOptionArrowDown: onOptionArrowDown,
            autoFocus: config.autoFocus,
            focusRequest: config.focusRequest,
            pasteRequest: pasteRequest,
            onSubmit: submit
        )
        #if os(macOS)
        input.chips = ComposerChipWiring(
            state: $fieldState,
            livePasteTexts: config.livePasteTexts,
            onAttachChip: attachingOverLimit ? nil : pastableData.map { attach in
                { chip in attachOverLimit(chip, using: attach) }
            },
            onRestorePaste: config.restorePaste,
            outsideEdit: outsideEdit,
            hostOverLimit: config.overLimit
        )
        #else
        input.wiring = ComposerFieldWiring(state: $fieldState, bound: $text, outside: outsideWrite,
                                           inlinePastes: config.inlinePastes, canAttach: pastableData != nil,
                                           attaching: $attachingOverLimit, hostOverLimit: config.overLimit,
                                           outsideSerial: outsideSerial)
        #endif
        return input
    }

    /// The field shows draft `key` now: its cached chips, the bound text as it is, and an undo stack of its own (a
    /// ⌘Z never brings the last draft's text into this one).
    private func switchDraft(to key: String?) {
        guard key != fieldState.key else { return }
        fieldState.follow(key: key, bound: text, cache: .shared)
        outsideEdit = ComposerOutsideEdit(wake: [], reset: true)
    }

    /// The over-limit attach of text chip `chip` (the link or its popover's Attach as file); one at a time.
    private func attachOverLimit(_ chip: Int, using attach: @escaping (Data, String) async -> Bool) {
        guard !attachingOverLimit else { return }
        attachingOverLimit = true
        Task {
            await Self.attachOverLimit(state: $fieldState, bound: $text, number: chip, using: attach) {
                outsideEdit = ComposerOutsideEdit(wake: [])
            }
            attachingOverLimit = false
        }
    }

    /// The text view's text: the display; an edit writes the expanded text into the binding.
    private var displayText: Binding<String> {
        Binding(get: { fieldState.display }, set: { text = fieldState.edited(display: $0) })
    }

    /// `onCursorChange` with the expanded text (chip payloads masked, so no picker trigger opens inside one) and
    /// the bound caret: no surface sees a chip label.
    private var boundCursorChange: ((String, Int) -> Void)? {
        guard let onCursorChange else { return nil }
        return { display, offset in
            var probe = fieldState
            probe.display = display
            let cursor = probe.boundOffset(forDisplay: offset)
            onCursorChange(probe.pickerText(cursor: cursor), cursor)
        }
    }

    /// `onPickerKey` in bound coordinates: its edit is written into the binding, the display re-derived from it,
    /// and handed to the text view in display coordinates.
    private var boundPickerKey: ((ComposerPickerKey, String, Int) -> ComposerKeyResult)? {
        guard let onPickerKey else { return nil }
        return { key, display, offset in
            var probe = fieldState
            probe.display = display
            let cursor = probe.boundOffset(forDisplay: offset)
            guard !probe.pickerBlocked(cursor: cursor) else { return ComposerKeyResult(consumed: false, edit: nil) }
            let result = onPickerKey(key, probe.expandedText(), cursor)
            guard let edit = result.edit else { return result }
            text = edit.text
            _ = fieldState.external(bound: edit.text)
            let mapped = ComposerEdit(text: fieldState.display, cursor: fieldState.displayOffset(forBound: edit.cursor))
            return ComposerKeyResult(consumed: result.consumed, edit: mapped)
        }
    }

    /// G4's attach link: the over-limit chip's text (or chip `number`'s) goes to `onPasteData` as a file; its label
    /// leaves the field through the field's own write only once the file was taken and the label is still live with
    /// the same text; `onRemoved` then lets the text view put that removal on its undo stack.
    /// After the await the state first takes in whatever the binding got meanwhile, so an outside write survives and
    /// an edit that removed the label wins; when the field moved to another draft's key meanwhile, the field is left
    /// alone (the file is attached, the text stays). The payload stays stored, so ⌘Z brings the chip back (D11).
    static func attachOverLimit(
        state: Binding<ComposerFieldState>,
        bound: Binding<String>,
        number chip: Int? = nil,
        hostOverLimit: Bool = false,
        using onPasteData: (Data, String) async -> Bool,
        onRemoved: (() -> Void)? = nil
    ) async {
        guard let number = chip ?? state.wrappedValue.overLimitChip(hostOverLimit: hostOverLimit),
              let payload = state.wrappedValue.chipText(number) else { return }
        let key = state.wrappedValue.key
        guard await onPasteData(Data(payload.utf8), PasteClassifier.pastedTextName),
              state.wrappedValue.key == key else { return }
        var current = state.wrappedValue
        _ = current.external(bound: bound.wrappedValue)
        guard current.chipText(number) == payload, let range = current.liveRange(of: number) else {
            state.wrappedValue = current
            return
        }
        let display = (current.display as NSString).replacingCharacters(in: range, with: "")
        bound.wrappedValue = current.edited(display: display)
        state.wrappedValue = current
        onRemoved?()
    }

    /// Enter: sends only what Send would.
    private func submit() {
        guard canSend else { return }
        #if os(macOS)
        DictationSession.shared.stop()
        #endif
        onSend()
    }

    private var attachHelp: String {
        ComposerAttachmentRules.attachHelp(attach: config.attachUnavailableReason, pdf: config.pdfUnavailableReason)
    }

    private var refusesSome: Bool { config.attachUnavailableReason != nil || config.pdfUnavailableReason != nil }

    private func refusal(_ url: URL) -> String? {
        ComposerAttachmentRules.refusal(of: ComposerAttachmentRules.kind(url), attach: config.attachUnavailableReason,
                                        pdf: config.pdfUnavailableReason)
    }

    /// A drop: file URLs only, without the kinds the provider refuses (their reason shows).
    private func acceptDropped(_ urls: [URL]) -> Bool {
        guard let onAttachFiles else { return false }
        let dropped = urls.filter(\.isFileURL)
        let files = dropped.filter { refusal($0) == nil }
        refusedNotice = dropped.lazy.compactMap(refusal).first
        guard !files.isEmpty else { return false }
        onAttachFiles(files)
        return true
    }

    /// onAttachFiles without the files the provider refuses (U1: images and PDFs; a PDF from an images-only
    /// provider): a pasted Finder file of those kinds is not added, and the reason shows.
    private var attachableFiles: (([URL]) -> Void)? {
        guard let onAttachFiles, refusesSome else { return onAttachFiles }
        return { urls in
            let files = urls.filter { refusal($0) == nil }
            refusedNotice = urls.lazy.compactMap(refusal).first
            if !files.isEmpty { onAttachFiles(files) }
        }
    }

    /// onPasteData refusing the pasted bytes the provider refuses, with the reason.
    private var pastableData: ((Data, String) async -> Bool)? {
        guard let onPasteData, refusesSome else { return onPasteData }
        let attach = config.attachUnavailableReason
        let pdf = config.pdfUnavailableReason
        return { data, name in
            let kind = ComposerAttachmentRules.kind(of: data, name: name, isImage: ComposerPlatform.isImage)
            if let reason = ComposerAttachmentRules.refusal(of: kind, attach: attach, pdf: pdf) {
                refusedNotice = reason
                return false
            }
            refusedNotice = nil
            return await onPasteData(data, name)
        }
    }

    /// A message may carry only attachments (unless the surface's files need text), or only pending content.
    private var canSend: Bool {
        Self.canSend(text: text, hasAttachments: !attachments.isEmpty, config: config)
    }

    /// Send's and Return's verdict (`canSend`), apart from the view.
    static func canSend(text: String, hasAttachments: Bool, config: ChatComposerFieldConfig) -> Bool {
        !config.sendBlocked && !config.sendPaused && hasContent(text: text, hasAttachments: hasAttachments, config: config)
    }

    private static func hasContent(text: String, hasAttachments: Bool, config: ChatComposerFieldConfig) -> Bool {
        !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
            || (hasAttachments && !config.filesNeedText) || config.hasPendingContent
    }

    /// The round button is Stop now.
    var showsStop: Bool {
        if case .stopButton = buttonMode { true } else { false }
    }

    /// The round button as the field draws it.
    var buttonMode: ComposerButtonMode {
        let paused = config.sendPaused && !config.sendBlocked
            && Self.hasContent(text: text, hasAttachments: !attachments.isEmpty, config: config)
        return ComposerButtonMode.resolve(
            isStreaming: isStreaming, sendWhileStreaming: config.sendWhileStreaming, canSend: canSend,
            canStop: onStop != nil, stopOnlyWhenActive: config.stopOnlyWhenActive, sendPaused: paused
        )
    }
}

/// A change to the field's text made outside its text view (an added tail, a send's clear, the over-limit attach):
/// a new `id` asks the Mac text view to apply it undoably; `wake` are the chips a clear made dormant, restored by its
/// ⌘Z (#2833 D11/D12). `reset`: another draft took the field (its key changed): the text is set as it is and the
/// field's undo stack is cleared instead.
struct ComposerOutsideEdit: Equatable {
    let id = UUID()
    var wake: [ComposerChipEntry]
    var reset = false
}
