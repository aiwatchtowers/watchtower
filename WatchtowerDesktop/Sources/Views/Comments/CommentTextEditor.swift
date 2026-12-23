import AppKit
import ChatUI
import SwiftUI
import WatchtowerCore

/// The multi-line field every comment is written in (#178): text inset from
/// the border, Return for a new line, ⌘↩ or ⌃↩ to send (`CommentEditorKeys`,
/// only while this field has focus), and — with `focusOnAppear` — the caret
/// already blinking in it when it opens. Grows with its text from
/// `minHeight` to `maxHeight`, then scrolls. A nil `onSubmit` (a draft that
/// is sent with its batch) leaves ⌘↩/⌃↩ to the text view; with
/// `leavesOnSubmit` they leave the field instead (its text is already kept
/// as typed: a margin comment). `onShiftSubmit`, when set, takes ⌘⇧↩/⌃⇧↩
/// from `onSubmit` (an ask's Request changes). `onFocus` runs
/// when the field takes the keyboard or is clicked while it has it (a
/// margin comment's card turning active). An `onCancel` takes Esc in this
/// field (it never reaches the pane's Esc handling); an `onEndEditing`
/// hears the field losing focus. Each new `focusRequest` puts the keyboard
/// in the field (an ask drawer's Return on a stop, board #412); the one it
/// was created with does not. Text set through the binding from outside
/// is not undoable (`updateNSView`). `draftKey` names the draft the text
/// belongs to where one field serves several (the next ask, another
/// target): a phrase macOS is still composing ends with its own draft. The well keeps room on its right for
/// the macOS dictation mic, so no text is ever under it.
struct CommentTextEditor: View {
    @Binding var text: String
    var draftKey: AnyHashable?
    var placeholder = ""
    var focusOnAppear = false
    var minHeight: CGFloat = 30
    var maxHeight: CGFloat = 120
    var cornerRadius: CGFloat = 6
    var leavesOnSubmit = false
    var onSubmit: (() -> Void)?
    var onShiftSubmit: (() -> Void)?
    var onFocus: (() -> Void)?
    var onCancel: (() -> Void)?
    var onEndEditing: (() -> Void)?
    var focusRequest: UUID?
    @State private var contentHeight: CGFloat = 0
    @Environment(\.onPopoverSurface) private var onPopoverSurface

    /// A form field's heights (an ask's note, a check item's note, an
    /// "Other…" answer; #394): about three lines from the start, so it
    /// reads as room to write.
    static let formMinHeight: CGFloat = 60
    static let formMaxHeight: CGFloat = 180

    var body: some View {
        CommentNSTextEditor(text: $text, draftKey: draftKey, contentHeight: $contentHeight, focusOnAppear: focusOnAppear,
                            leavesOnSubmit: leavesOnSubmit, onSubmit: onSubmit, onShiftSubmit: onShiftSubmit,
                            onFocus: onFocus, onCancel: onCancel, onEndEditing: onEndEditing, focusRequest: focusRequest)
            .frame(height: min(max(contentHeight, minHeight), maxHeight))
            .overlay(alignment: .topLeading) {
                if text.isEmpty, !placeholder.isEmpty {
                    Text(placeholder)
                        .foregroundStyle(.tertiary)
                        .padding(.leading, CommentNSTextEditor.inset.width + CommentNSTextEditor.linePadding)
                        .padding(.top, CommentNSTextEditor.inset.height)
                        .padding(.trailing, DictationMicMetrics.room)
                        .allowsHitTesting(false)
                }
            }
            .background(RoundedRectangle(cornerRadius: cornerRadius).fill(wellColor))
            .overlay(
                RoundedRectangle(cornerRadius: cornerRadius)
                    .strokeBorder(Color(nsColor: .separatorColor), lineWidth: 0.5)
            )
    }

    /// Opaque in a pane; on a popover a translucent well over the material
    /// (#363), still lighter (dark: darker) than it so the text reads.
    private var wellColor: Color {
        Color(nsColor: .textBackgroundColor).opacity(onPopoverSurface ? 0.5 : 1)
    }
}

private struct CommentNSTextEditor: NSViewRepresentable {
    static let inset = NSSize(width: 6, height: 6)
    static let linePadding: CGFloat = 5

    @Binding var text: String
    let draftKey: AnyHashable?
    @Binding var contentHeight: CGFloat
    let focusOnAppear: Bool
    let leavesOnSubmit: Bool
    let onSubmit: (() -> Void)?
    let onShiftSubmit: (() -> Void)?
    let onFocus: (() -> Void)?
    let onCancel: (() -> Void)?
    let onEndEditing: (() -> Void)?
    let focusRequest: UUID?

    func makeCoordinator() -> Coordinator { Coordinator(parent: self) }

    func makeNSView(context: Context) -> CommentFieldView {
        let textView = SubmittingTextView(frame: .zero)
        textView.minSize = .zero
        textView.maxSize = NSSize(width: CGFloat.greatestFiniteMagnitude, height: CGFloat.greatestFiniteMagnitude)
        textView.isVerticallyResizable = true
        textView.isHorizontallyResizable = false
        textView.autoresizingMask = [.width]
        textView.textContainer?.widthTracksTextView = true
        textView.textContainer?.containerSize = NSSize(width: 0, height: CGFloat.greatestFiniteMagnitude)
        textView.textContainer?.lineFragmentPadding = Self.linePadding
        textView.textContainerInset = Self.inset
        textView.font = .systemFont(ofSize: NSFont.systemFontSize)
        textView.isRichText = false
        textView.allowsUndo = true
        textView.drawsBackground = false
        textView.string = text
        textView.delegate = context.coordinator
        textView.focusOnAppear = focusOnAppear
        textView.leavesOnSubmit = leavesOnSubmit
        textView.onSubmit = onSubmit
        textView.onShiftSubmit = onShiftSubmit
        textView.onFocus = onFocus
        textView.onCancel = onCancel
        context.coordinator.focusRequest = focusRequest

        // A new width re-wraps the text: measure again.
        textView.postsFrameChangedNotifications = true
        NotificationCenter.default.addObserver(context.coordinator, selector: #selector(Coordinator.frameDidChange(_:)),
                                               name: NSView.frameDidChangeNotification, object: textView)

        let scroll = NSScrollView()
        scroll.documentView = textView
        scroll.hasVerticalScroller = true
        scroll.autohidesScrollers = true
        scroll.drawsBackground = false
        scroll.borderType = .noBorder
        DispatchQueue.main.async { context.coordinator.measure(textView) }
        return CommentFieldView(scroll: scroll)
    }

    func updateNSView(_ field: CommentFieldView, context: Context) {
        context.coordinator.parent = self
        guard let textView = field.scroll.documentView as? SubmittingTextView else { return }
        textView.leavesOnSubmit = leavesOnSubmit
        textView.onSubmit = onSubmit
        textView.onShiftSubmit = onShiftSubmit
        textView.onFocus = onFocus
        textView.onCancel = onCancel
        textView.isEditable = context.environment.isEnabled
        if focusRequest != context.coordinator.focusRequest {
            context.coordinator.focusRequest = focusRequest
            // Not inside the SwiftUI update: the responder change runs callbacks that write state.
            if focusRequest != nil { DispatchQueue.main.async { textView.window?.makeFirstResponder(textView) } }
        }
        if context.coordinator.sync.replaces(textView, with: text, draft: draftKey) {
            // Text from outside (another ask's draft under the same field,
            // a sent comment cleared) is not an edit: it is not undoable,
            // and the typing undo steps of the text it replaces go with it,
            // so ⌘Z never brings one draft's text into another. The typing
            // run in progress ends with them: the next keystroke opens its
            // own undo step instead of extending the one just removed.
            textView.string = text
            context.coordinator.undoManager.removeAllActions()
            textView.breakUndoCoalescing()
            DispatchQueue.main.async { context.coordinator.measure(textView) }
        }
    }

    static func dismantleNSView(_ field: CommentFieldView, coordinator: Coordinator) {
        NotificationCenter.default.removeObserver(coordinator)
    }

    final class Coordinator: NSObject, NSTextViewDelegate {
        var parent: CommentNSTextEditor
        var sync = BoundTextSync()
        /// The field's own undo history (not the window's), so text set
        /// from outside can clear it without touching another field's.
        let undoManager = UndoManager()
        /// The last `focusRequest` seen: only a new one moves the keyboard.
        var focusRequest: UUID?
        private var measuredWidth: CGFloat?

        init(parent: CommentNSTextEditor) {
            self.parent = parent
        }

        func undoManager(for view: NSTextView) -> UndoManager? {
            undoManager
        }

        func textDidChange(_ notification: Notification) {
            guard let textView = notification.object as? NSTextView else { return }
            sync.wrote(textView.string)
            parent.text = textView.string
            measure(textView)
        }

        /// Posted inside AppKit's responder change, which may itself run
        /// inside a SwiftUI update (a view removed, the panel switching):
        /// the handler, which writes state, runs on the next turn.
        func textDidEndEditing(_ notification: Notification) {
            guard let onEndEditing = parent.onEndEditing else { return }
            DispatchQueue.main.async { onEndEditing() }
        }

        /// A new width re-wraps the text. It arrives mid-layout, so the
        /// height is written on the next turn; height-only changes (typing)
        /// are already measured by `textDidChange`.
        @objc func frameDidChange(_ notification: Notification) {
            guard let textView = notification.object as? NSTextView, textView.frame.width != measuredWidth else { return }
            measuredWidth = textView.frame.width
            DispatchQueue.main.async { [weak self] in self?.measure(textView) }
        }

        func measure(_ textView: NSTextView) {
            guard let layout = textView.layoutManager, let container = textView.textContainer else { return }
            layout.ensureLayout(for: container)
            let height = ceil(layout.usedRect(for: container).height + textView.textContainerInset.height * 2)
            if abs(parent.contentHeight - height) > 0.5 { parent.contentHeight = height }
        }
    }
}

/// The scrolled text, and on its right the strip kept for the dictation mic.
private final class CommentFieldView: NSView {
    let scroll: NSScrollView
    private let strip: DictationMicStrip

    init(scroll: NSScrollView) {
        self.scroll = scroll
        strip = DictationMicStrip(scroll: scroll)
        super.init(frame: .zero)
        addSubview(scroll)
        addSubview(strip)
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) is not supported")
    }

    override func setFrameSize(_ newSize: NSSize) {
        super.setFrameSize(newSize)
        let room = DictationMicMetrics.room
        scroll.frame = NSRect(x: 0, y: 0, width: max(0, newSize.width - room), height: newSize.height)
        strip.frame = NSRect(x: scroll.frame.maxX, y: 0, width: room, height: newSize.height)
    }
}

/// Looks like part of the field, so it acts as the text: a click puts the
/// caret at the end of that line, and the wheel scrolls.
private final class DictationMicStrip: NSView {
    private let scroll: NSScrollView
    private var text: NSTextView? { scroll.documentView as? NSTextView }

    init(scroll: NSScrollView) {
        self.scroll = scroll
        super.init(frame: .zero)
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) is not supported")
    }

    override func mouseDown(with event: NSEvent) {
        guard let text, text.isEditable, let window, window.makeFirstResponder(text) else { return }
        text.mouseDown(with: event)
    }

    /// The scroll view's next responder is not this view, so nothing comes back.
    override func scrollWheel(with event: NSEvent) {
        scroll.scrollWheel(with: event)
    }

    override func updateTrackingAreas() {
        super.updateTrackingAreas()
        trackingAreas.filter { $0.owner === self }.forEach(removeTrackingArea)
        addTrackingArea(NSTrackingArea(rect: bounds, options: [.cursorUpdate, .activeInKeyWindow], owner: self))
    }

    override func cursorUpdate(with event: NSEvent) {
        guard text?.isEditable == true else { return super.cursorUpdate(with: event) }
        NSCursor.iBeam.set()
    }
}

/// Sends on ⌘↩/⌃↩ while it is the first responder (or, with
/// `leavesOnSubmit`, resigns it in its own window); everything else —
/// Return included — is ordinary editing. Decided on the key event, not in
/// `doCommandBy` like the chat composer: ⌘↩ arrives as a key equivalent
/// and never as `insertNewline:`, and ⌃↩ arrives as `insertLineBreak:`.
private final class SubmittingTextView: NSTextView, DictationMicRoom {
    var dictationMicRoom: CGFloat { DictationMicMetrics.room }
    var onSubmit: (() -> Void)?
    var onShiftSubmit: (() -> Void)?
    var onFocus: (() -> Void)?
    var onCancel: (() -> Void)?
    var focusOnAppear = false
    var leavesOnSubmit = false

    override func becomeFirstResponder() -> Bool {
        let took = super.becomeFirstResponder()
        // Not inside AppKit's responder change: the callback writes SwiftUI state.
        if took, let onFocus { DispatchQueue.main.async(execute: onFocus) }
        return took
    }

    /// A click into the field while it already has the keyboard (its card
    /// made inactive by a click elsewhere that took no focus) makes it
    /// active again; `becomeFirstResponder` covers the other clicks.
    override func mouseDown(with event: NSEvent) {
        if window?.firstResponder === self, let onFocus { DispatchQueue.main.async(execute: onFocus) }
        super.mouseDown(with: event)
    }

    override func viewDidMoveToWindow() {
        super.viewDidMoveToWindow()
        guard focusOnAppear, let window else { return }
        focusOnAppear = false
        // Once the popover or sheet has finished presenting.
        DispatchQueue.main.async { [weak self] in
            guard let self else { return }
            window.makeFirstResponder(self)
        }
    }

    override func keyDown(with event: NSEvent) {
        if submits(event) { submit(event); return }
        if let onCancel, cancels(event) { onCancel(); return }
        super.keyDown(with: event)
    }

    /// A bare Esc, never mid-IME-composition (it cancels the composition).
    private func cancels(_ event: NSEvent) -> Bool {
        let flags = event.modifierFlags.intersection([.command, .control, .option, .shift])
        return event.keyCode == 53 && flags.isEmpty && !hasMarkedText()
    }

    /// ⌘-combinations reach the window as key equivalents before `keyDown`.
    override func performKeyEquivalent(with event: NSEvent) -> Bool {
        if window?.firstResponder === self, submits(event) {
            submit(event)
            return true
        }
        return super.performKeyEquivalent(with: event)
    }

    /// A held key's auto-repeat is taken and dropped: one press sends once.
    private func submit(_ event: NSEvent) {
        guard !event.isARepeat else { return }
        let shift = event.modifierFlags.intersection(.deviceIndependentFlagsMask).contains(.shift)
        if shift, let onShiftSubmit { onShiftSubmit() } else { onSubmit?() }
        if leavesOnSubmit { window?.makeFirstResponder(nil) }
    }

    private func submits(_ event: NSEvent) -> Bool {
        // Never mid-IME-composition: the Return belongs to the input method.
        guard onSubmit != nil || leavesOnSubmit, event.type == .keyDown, !hasMarkedText() else { return false }
        let flags = event.modifierFlags.intersection(.deviceIndependentFlagsMask)
        return CommentEditorKeys.submits(keyCode: event.keyCode, command: flags.contains(.command),
                                         control: flags.contains(.control))
    }
}
