#if os(iOS)
import SwiftUI
import UIKit
import WatchtowerChatText

/// The phone's text view in the shared composer field (#2833 §4.7): it grows from one to six lines, then scrolls,
/// and reports the real caret (the `@`/`/` picker reads the query before it). A pasted long text or long link
/// becomes a chip (`ComposerFieldState.paste`), drawn as a pill over its label; a tap on one opens
/// `ComposerChipSheet`; one Backspace at its end removes it whole. Return continues a list (`ComposerLists`), the
/// picker open or not; Send stays on the button. A pasted image goes to `onPasteData` as "Pasted image.<ext>", as
/// before.
struct ChatComposerTextInput: View {
    @Binding var text: String
    @Binding var height: CGFloat
    let placeholder: String
    var maxHeight: CGFloat
    var onEscape: (() -> Void)?
    var onArrowUpWhenEmpty: (() -> Void)?
    var onPasteData: ((Data, String) async -> Bool)?
    var onAttachFiles: (([URL]) -> Void)?
    /// The Mac's inline paste tokens (#2065 §6); the phone has none.
    var onInlinePaste: ((InlinePaste) async -> String?)?
    var onInlinePasteDropped: ((String) -> Void)?
    var livePastes: [Int: PasteKind] = [:]
    var onCursorChange: ((String, Int) -> Void)?
    /// The Mac's picker keys; the phone's picker is tap-only.
    var onPickerKey: ((ComposerPickerKey, String, Int) -> ComposerKeyResult)?
    /// The Mac's ⌥↓; the phone has no arrow keys.
    var onOptionArrowDown: (() -> Bool)?
    var autoFocus: Bool
    var focusRequest: UUID?
    /// The Mac's paperclip "Paste …" item; the phone has none.
    var pasteRequest: UUID?
    var wiring: ComposerFieldWiring?
    let onSubmit: () -> Void

    /// The text view's editor, kept across updates so the chip sheet reaches it.
    @State private var editor = PhoneComposerEditor()
    @State private var sheetChip: SheetChip?

    var body: some View {
        // The tap handler holds only the sheet's binding, never this view (which owns the editor that keeps it).
        let sheet = $sheetChip
        return PhoneComposerTextView(text: $text, placeholder: placeholder, wiring: wiring, editor: editor,
                                     onPasteImages: pasteImages, onCursorChange: onCursorChange, autoFocus: autoFocus,
                                     focusRequest: focusRequest) { sheet.wrappedValue = SheetChip(id: $0) }
            .accessibilityIdentifier("chat.composer.field")
            .sheet(item: $sheetChip) { item in
                if let chip = wiring?.state.wrappedValue.chips.payloads[item.id] {
                    ComposerChipSheet(number: item.id, chip: chip,
                                      canAttach: Self.canAttach(item.id, wiring: wiring, onPasteData: onPasteData)) {
                        perform($0, on: item.id)
                    }
                }
            }
    }

    private struct SheetChip: Identifiable {
        let id: Int
    }

    /// Attach as file on chip `number`'s sheet: it is the over-limit chip (G4) and the surface takes files (D13).
    static func canAttach(_ number: Int, wiring: ComposerFieldWiring?, onPasteData: ((Data, String) async -> Bool)?)
        -> Bool {
        guard let wiring, onPasteData != nil, wiring.canAttach, !wiring.attaching.wrappedValue else { return false }
        return wiring.state.wrappedValue.overLimitChip(hostOverLimit: wiring.hostOverLimit) == number
    }

    private func perform(_ action: ComposerChipSheet.Action, on number: Int) {
        switch action {
        case .expand: editor.expand(number)
        case .remove: editor.remove(number)
        case .attach:
            guard let onPasteData else { return }
            Task { await editor.attach(number, using: onPasteData) }
        case .open, .copy: break
        }
    }

    /// Each pasted image through the composer's paste hook, one after another; nil without the hook (text only).
    private var pasteImages: (([Data]) -> Void)? {
        guard let onPasteData else { return nil }
        return { images in
            Task {
                for data in images {
                    _ = await onPasteData(data, PastedImageName.for(data))
                }
            }
        }
    }
}

/// The composer's `UITextView`: the image paste of `PastingUITextView`, plus the chip and list keys (#2833 §4.7).
final class PhoneComposerUITextView: PastingUITextView {
    /// The text a pasted text inserts: a chip's label for a long text or link, else the text itself.
    var routePaste: ((String) -> String)?
    /// The range one Backspace at the caret removes: a live chip's whole label ending there; nil: one character.
    var chipDeletion: ((Int) -> NSRange?)?
    /// An edit the field makes itself, applied as one undoable step: Return on a list line (`ComposerLists.newline`),
    /// a chip that goes. The new text and selection.
    var onEdit: ((String, NSRange) -> Void)?
    /// A selection with each whole live chip as its payload; nil when it holds none (UIKit's own copy then).
    var expandedSelection: ((NSRange) -> String?)?

    /// Copy puts a chip's text on the pasteboard, not its label (the Mac's `writeSelection`).
    override func copy(_ sender: Any?) {
        guard let expanded = expandedSelection?(selectedRange) else { return super.copy(sender) }
        pasteboard.string = expanded
    }

    /// Cut: the expanded copy, then exactly the selection goes (one undo step).
    override func cut(_ sender: Any?) {
        guard isEditable, let expanded = expandedSelection?(selectedRange) else { return super.cut(sender) }
        pasteboard.string = expanded
        deleteExactly(selectedRange)
    }

    override func insertPastedText(_ text: String) {
        super.insertText(routePaste?(text) ?? text)
    }

    override func insertText(_ text: String) {
        guard text == "\n", markedTextRange == nil, let onEdit,
              let edit = ComposerLists.newline(text: self.text ?? "", selection: selectedRange) else {
            return super.insertText(text)
        }
        onEdit(edit.text, edit.selection)
    }

    override func deleteBackward() {
        if selectedRange.length == 0, markedTextRange == nil, let range = chipDeletion?(selectedRange.location) {
            return deleteExactly(range)
        }
        super.deleteBackward()
    }

    /// Takes out `range` and nothing else. UIKit's Backspace over a selection also takes the space before it (its
    /// smart delete) once the keyboard has shown.
    private func deleteExactly(_ range: NSRange) {
        let rest = ((text ?? "") as NSString).replacingCharacters(in: range, with: "")
        onEdit?(rest, NSRange(location: range.location, length: 0))
    }
}

/// Edits the composer's text view on the field's behalf (#2833 §4.7): chip pastes and pills, the sheet's actions,
/// and the outside writes the field took in. Every edit it makes is one step on the view's undo stack (shake to
/// undo), except an outside rewrite, which clears it as setting the text always did (D12).
@MainActor
final class PhoneComposerEditor: NSObject, UITextViewDelegate, UITextDropDelegate, UITextPasteDelegate,
    UIGestureRecognizerDelegate {
    weak var view: PhoneComposerUITextView?
    var text: Binding<String>?
    var wiring: ComposerFieldWiring?
    var onCursorChange: ((String, Int) -> Void)?
    var onChipTap: ((Int) -> Void)?
    /// Set while the editor writes the view itself: the view's change is not the owner's edit.
    private var isApplying = false
    /// A text drop from outside the field is being performed: its text goes the paste's way (a long one is a chip).
    /// A move inside the field stays as UIKit does it.
    private(set) var droppingFromOutside = false
    /// The draft key the view last showed: a change of it between two syncs is a switch, never undoable.
    private var syncedKey: String??
    /// The `outsideSerial` whose outside write the view already took: the same count again is no outside write.
    private var appliedSerial: Int?
    /// How many items the drop under way carries (several: each one's text is kept byte-exact).
    private var dropItemCount = 1

    private var state: ComposerFieldState? {
        get { wiring?.state.wrappedValue }
        set { if let newValue { wiring?.state.wrappedValue = newValue } }
    }

    func attach(_ view: PhoneComposerUITextView) {
        self.view = view
        view.delegate = self
        view.textDropDelegate = self
        view.pasteDelegate = self
        view.routePaste = { [weak self] in self?.routePaste($0) ?? $0 }
        view.chipDeletion = { [weak self] offset in
            guard let self, let view = self.view, let chips = state?.chips else { return nil }
            return chips.deletionRange(backwardFrom: offset, in: view.text ?? "")
        }
        view.expandedSelection = { [weak self] range in
            guard let self, let view = self.view, let state, state.display == view.text else { return nil }
            return state.expandedText(of: range)
        }
        view.onEdit = { [weak self] text, selection in
            self?.replace(with: text, selection: selection, report: true)
        }
        let tap = UITapGestureRecognizer(target: self, action: #selector(tapped(_:)))
        tap.cancelsTouchesInView = false
        tap.delegate = self
        view.addGestureRecognizer(tap)
    }

    // MARK: - The owner's edits

    /// Clears every hook the view and the editor hold into the SwiftUI side (the view went away).
    func detach() {
        view?.routePaste = nil
        view?.textDropDelegate = nil
        view?.pasteDelegate = nil
        view?.chipDeletion = nil
        view?.onEdit = nil
        view?.expandedSelection = nil
        view = nil
        text = nil
        wiring = nil
        onCursorChange = nil
        onChipTap = nil
    }

    func textViewDidChange(_ textView: UITextView) {
        guard !isApplying else { return }
        report(textView)
    }

    func textViewDidChangeSelection(_ textView: UITextView) {
        guard !isApplying else { return }
        onCursorChange?(textView.text ?? "", textView.selectedRange.location)
    }

    /// The view's text as the owner's edit: into the field (the binding gets the expanded text), the pills redrawn.
    private func report(_ textView: UITextView) {
        text?.wrappedValue = textView.text ?? ""
        restyle()
        onCursorChange?(textView.text ?? "", textView.selectedRange.location)
    }

    // MARK: - Drops

    func textDroppableView(_ textDroppableView: UIView & UITextDroppable, willPerformDrop drop: UITextDropRequest) {
        droppingFromOutside = !drop.isSameView
        dropItemCount = drop.dropSession.items.count
    }

    func textDroppableView(_ textDroppableView: UIView & UITextDroppable, dropSessionDidEnd session: UIDropSession) {
        droppingFromOutside = false
    }

    /// A dropped item from outside: its text goes the paste's way before UIKit inserts it, so a long one arrives as
    /// the chip label and UIKit's own insert sets the caret and the undo step for the label (one consistent step).
    /// A move inside the field and a non-text item keep UIKit's default.
    func textPasteConfigurationSupporting(
        _ textPasteConfigurationSupporting: UITextPasteConfigurationSupporting,
        transform item: UITextPasteItem
    ) {
        let provider = item.itemProvider
        guard droppingFromOutside, provider.canLoadObject(ofClass: NSString.self) else { return item.setDefaultResult() }
        let items = dropItemCount
        _ = provider.loadObject(ofClass: NSString.self) { [weak self] object, _ in
            let text = (object as? NSString).map { String($0) }
            DispatchQueue.main.async {
                guard let self, let text else { return item.setDefaultResult() }
                item.setResult(string: self.routeDropped(text, items: items))
            }
        }
    }

    /// A dropped item's text the paste's way. With several items UIKit joins the results, so a text chip keeps the
    /// line breaks its payload drops (`ComposerChips.add` trims them) after its label: the expanded draft is the
    /// items' text exactly. A single drop reads like a paste.
    private func routeDropped(_ text: String, items: Int) -> String {
        let routed = routePaste(text)
        guard items > 1, routed != text else { return routed }
        let breaks = String(text.reversed().prefix { $0.isNewline }.reversed())
        return routed.hasSuffix(breaks) ? routed : routed + breaks
    }

    /// Marks a drop from outside of `items` items as under way (what `willPerformDrop` does), for tests.
    func beginOutsideDrop(items: Int = 1) {
        droppingFromOutside = true
        dropItemCount = items
    }

    private func routePaste(_ pasted: String) -> String {
        guard var current = state else { return pasted }
        let result = current.paste(text: pasted, inlinePastes: wiring?.inlinePastes ?? false)
        guard case .chip(let label) = result else { return pasted }
        state = current
        return label
    }

    // MARK: - The sheet's actions

    /// Expand to text: the payload in place of the label, one undo step that also restores the chips the expand
    /// forgot (T2's contract); redo expands again.
    func expand(_ number: Int) {
        guard let view, var current = state else { return }
        let before = view.text ?? ""
        let caret = view.selectedRange
        guard let label = current.liveRange(of: number), let forgotten = current.expandChip(number) else { return }
        let after = current.display
        state?.chips = current.chips
        let end = NSMaxRange(label) + (after as NSString).length - (before as NSString).length
        apply(after, selection: NSRange(location: end, length: 0), report: true) { editor in
            editor.state?.chips.restore(forgotten)
            editor.apply(before, selection: caret, report: true) { $0.expand(number) }
        }
    }

    /// Remove: the label leaves the text as one Backspace would (the payload stays stored, D11).
    func remove(_ number: Int) {
        guard let view, let range = state?.liveRange(of: number) else { return }
        let display = ((view.text ?? "") as NSString).replacingCharacters(in: range, with: "")
        replace(with: display, selection: NSRange(location: range.location, length: 0), report: true)
    }

    /// Attach as file (G4): the payload goes to `onPasteData`; once it was taken, the label leaves as an undoable
    /// edit, but only while it is still live with the same text.
    func attach(_ number: Int, using onPasteData: (Data, String) async -> Bool) async {
        guard let attaching = wiring?.attaching, !attaching.wrappedValue,
              let payload = state?.chipText(number) else { return }
        attaching.wrappedValue = true
        defer { attaching.wrappedValue = false }
        guard await onPasteData(Data(payload.utf8), PasteClassifier.pastedTextName),
              state?.chipText(number) == payload else { return }
        remove(number)
    }

    // MARK: - Outside writes

    /// Brings the view to the field's display after an update. Within one draft, an outside append (dictation, a
    /// picked mention) and the field's own write (the over-limit link) are undoable steps; any other write (a send,
    /// a queue, a switch, a rewrite) sets the text and clears the stack, as before (D12).
    func sync() {
        guard let view, let wiring else { return }
        let display = wiring.state.wrappedValue.display
        let shown = view.text ?? ""
        let key = wiring.state.wrappedValue.key
        let sameDraft = syncedKey == .some(key)
        syncedKey = .some(key)
        // An outside write is taken once, even when it changes nothing the view shows: a later display change under
        // the same count is the field's own write (the over-limit link), whatever the marker still says.
        let outside = appliedSerial == wiring.outsideSerial ? .none : wiring.outside
        appliedSerial = wiring.outsideSerial
        guard shown != display else {
            // An outside rewrite clears the undo stack even when the view already shows its text (D12).
            if case .replace = outside { view.undoManager?.removeAllActions() }
            return
        }
        let before = view.selectedRange
        switch outside {
        case .append(let tail) where display == shown + tail && sameDraft:
            // A caret at the end follows the appended text (a picked mention, dictation); one elsewhere stays.
            let length = (shown as NSString).length
            let after = before.location >= length ? NSRange(location: (display as NSString).length, length: 0) : before
            apply(display, selection: after, report: false) {
                $0.undoOutside(to: shown, selection: before, from: display, selection: after)
            }
        case .none where sameDraft:
            // The field's own write (the over-limit link taking a label out): undo puts back the text the view
            // showed just before — the latest synced text, so never one from before an outside write — and the
            // caret it had, moved to a label's end when it sat inside one (typing there would break the chip).
            let end = NSRange(location: (display as NSString).length, length: 0)
            let label = wiring.state.wrappedValue.chips.liveRanges(in: shown).first {
                $0.location < before.location && before.location < NSMaxRange($0)
            }
            let caret = label.map { NSRange(location: NSMaxRange($0), length: 0) } ?? before
            apply(display, selection: end, report: false) {
                $0.undoOutside(to: shown, selection: caret, from: display, selection: end)
            }
        default:
            // Any other write (a send, a queued message, a refusal putting text back, a draft switch, an outside
            // rewrite) sets the text and clears the undo stack, as before (D12): the field cannot tell a send from
            // a queue or a switch, and an undo that brought a queued message or another draft back would be wrong.
            isApplying = true
            let caret = PastingTextField.setText(display, in: view)
            view.undoManager?.removeAllActions()
            isApplying = false
            restyle()
            reportCaretLater(display, caret)
        }
    }

    /// Undo of a write `sync` applied: the text and the caret from before it; redo brings both from after it back.
    private func undoOutside(to shown: String, selection before: NSRange, from display: String, selection after: NSRange) {
        apply(shown, selection: before, report: true) { $0.replace(with: display, selection: after, report: true) }
    }

    // MARK: - Undoable edits

    /// Sets the view's text to `new` as one undo step whose undo puts the current text and selection back.
    func replace(with new: String, selection: NSRange, report: Bool) {
        guard let view else { return }
        let old = view.text ?? ""
        let oldSelection = view.selectedRange
        apply(new, selection: selection, report: report) { $0.replace(with: old, selection: oldSelection, report: true) }
    }

    /// Changes the view's text to `new` (only the part that differs, so UIKit's own undo steps around it stay
    /// valid) and registers `undo` as the step that reverses it. `report`: the change is the owner's edit and goes
    /// into the field; otherwise the field already holds it.
    private func apply(_ new: String, selection: NSRange, report: Bool, undo: @escaping (PhoneComposerEditor) -> Void) {
        guard let view else { return }
        let old = (view.text ?? "") as NSString
        let target = new as NSString
        var prefix = 0
        let shorter = min(old.length, target.length)
        while prefix < shorter, old.character(at: prefix) == target.character(at: prefix) { prefix += 1 }
        var suffix = 0
        while suffix < shorter - prefix,
              old.character(at: old.length - 1 - suffix) == target.character(at: target.length - 1 - suffix) {
            suffix += 1
        }
        let range = NSRange(location: prefix, length: old.length - prefix - suffix)
        let insert = target.substring(with: NSRange(location: prefix, length: target.length - prefix - suffix))
        view.undoManager?.registerUndo(withTarget: self) { undo($0) }
        isApplying = true
        let replacement = NSAttributedString(string: insert, attributes: view.typingAttributes)
        view.textStorage.replaceCharacters(in: range, with: replacement)
        let location = min(selection.location, target.length)
        view.selectedRange = NSRange(location: location, length: min(selection.length, target.length - location))
        view.placeholderChanged()
        isApplying = false
        if report {
            self.report(view)
        } else {
            restyle()
            reportCaretLater(new, view.selectedRange.location)
        }
    }

    /// The caret after an outside write, reported after the view update that applied it (the picker's model may
    /// change state there).
    private func reportCaretLater(_ text: String, _ caret: Int) {
        let onCursorChange = onCursorChange
        Task { @MainActor in onCursorChange?(text, caret) }
    }

    // MARK: - Pills and taps

    /// Draws each live chip as a pill: display-only attributes over the plain text.
    func restyle() {
        guard let view, view.markedTextRange == nil, let state else { return }
        let storage = view.textStorage
        let full = NSRange(location: 0, length: storage.length)
        let selection = view.selectedRange
        let base: [NSAttributedString.Key: Any] = [
            .font: view.font ?? UIFont.preferredFont(forTextStyle: .body), .foregroundColor: UIColor.label
        ]
        storage.beginEditing()
        storage.setAttributes(base, range: full)
        for range in state.chips.liveRanges(in: storage.string) where NSMaxRange(range) <= storage.length {
            storage.addAttributes(Self.pill, range: range)
        }
        storage.endEditing()
        let wasApplying = isApplying
        isApplying = true
        view.selectedRange = selection
        isApplying = wasApplying
        view.typingAttributes = base
    }

    /// The pill's look (mockup `.pill`): the tint for the text over a faint tint.
    static let pill: [NSAttributedString.Key: Any] = [
        .foregroundColor: UIColor.tintColor, .backgroundColor: UIColor.tintColor.withAlphaComponent(0.12)
    ]

    /// The live chip whose label holds UTF-16 `offset` in the view's text.
    func chip(at offset: Int) -> Int? {
        guard let state else { return nil }
        return state.chips.labels.keys.sorted().first { number in
            state.liveRange(of: number).map { $0.location <= offset && offset < NSMaxRange($0) } ?? false
        }
    }

    @objc private func tapped(_ gesture: UITapGestureRecognizer) {
        guard let view, let range = view.characterRange(at: gesture.location(in: view)) else { return }
        let offset = view.offset(from: view.beginningOfDocument, to: range.start)
        if let number = chip(at: offset) { onChipTap?(number) }
    }

    func gestureRecognizer(_ gestureRecognizer: UIGestureRecognizer,
                           shouldRecognizeSimultaneouslyWith other: UIGestureRecognizer) -> Bool {
        true
    }
}

/// The composer's text view in SwiftUI: one to six lines, then it scrolls.
struct PhoneComposerTextView: UIViewRepresentable {
    @Binding var text: String
    let placeholder: String
    var wiring: ComposerFieldWiring?
    let editor: PhoneComposerEditor
    var onPasteImages: (([Data]) -> Void)?
    var onCursorChange: ((String, Int) -> Void)?
    var autoFocus = false
    var focusRequest: UUID?
    var onChipTap: ((Int) -> Void)?

    private static let lines = 1...6

    func makeCoordinator() -> Coordinator { Coordinator() }

    func makeUIView(context: Context) -> PhoneComposerUITextView {
        let view = PhoneComposerUITextView()
        view.setContentCompressionResistancePriority(.defaultLow, for: .horizontal)
        editor.attach(view)
        configure(view, context: context)
        view.text = wiring?.state.wrappedValue.display ?? text
        editor.restyle()
        context.coordinator.focusRequest = focusRequest
        if autoFocus { Task { @MainActor in view.becomeFirstResponder() } }
        return view
    }

    func updateUIView(_ view: PhoneComposerUITextView, context: Context) {
        configure(view, context: context)
        if wiring != nil {
            editor.sync()
        } else if view.text != text {
            _ = PastingTextField.setText(text, in: view)
        }
        if focusRequest != context.coordinator.focusRequest {
            context.coordinator.focusRequest = focusRequest
            view.becomeFirstResponder()
            view.selectedRange = NSRange(location: (view.text as NSString).length, length: 0)
        }
    }

    private func configure(_ view: PhoneComposerUITextView, context: Context) {
        editor.text = $text
        editor.wiring = wiring
        editor.onCursorChange = onCursorChange
        editor.onChipTap = onChipTap
        view.placeholder = placeholder
        view.onPasteImages = onPasteImages
        if view.isEditable != context.environment.isEnabled { view.isEditable = context.environment.isEnabled }
    }

    static func dismantleUIView(_ view: PhoneComposerUITextView, coordinator: Coordinator) {
        (view.delegate as? PhoneComposerEditor)?.detach()
    }

    func sizeThatFits(_ proposal: ProposedViewSize, uiView view: PhoneComposerUITextView, context: Context) -> CGSize? {
        PastingTextField.fittingSize(proposal, view: view, lines: Self.lines, minHeight: 0)
    }

    final class Coordinator {
        var focusRequest: UUID?
    }
}
#endif
