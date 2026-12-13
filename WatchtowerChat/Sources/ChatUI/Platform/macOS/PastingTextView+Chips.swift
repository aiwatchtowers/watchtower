#if os(macOS)
import AppKit
import SwiftUI
import WatchtowerChatText

/// A chip under the mouse or acted on: a field chip (`ComposerFieldState`) or a Workchat text token with its text.
struct ComposerChipHit: Equatable {
    let number: Int
    let range: NSRange
    let chip: ComposerChip
    /// false: a Workchat token (its payload lives in the Workchat's model).
    let inField: Bool

    var isLink: Bool {
        if case .link = chip { return true }
        return false
    }
}

// MARK: - Chips in the text view (#2833 §4.5)

extension PastingTextView {
    /// The field's state with `display` set to what the view shows now.
    var shownFieldState: ComposerFieldState? {
        guard var state = fieldState?.wrappedValue else { return nil }
        state.display = string
        return state
    }

    var fieldChipRanges: [NSRange] {
        fieldState?.wrappedValue.chips.liveRanges(in: string) ?? []
    }

    /// Every chip shown: the field's, then the Workchat's text tokens that have a text.
    func chipHits() -> [ComposerChipHit] {
        var hits: [ComposerChipHit] = []
        if let state = shownFieldState {
            for number in state.chips.liveNumbers(in: string) {
                guard let range = state.liveRange(of: number), let chip = state.chips.payloads[number] else { continue }
                hits.append(ComposerChipHit(number: number, range: range, chip: chip, inField: true))
            }
        }
        if onInlinePaste != nil {
            let text = string as NSString
            for range in PasteTokens.liveRanges(in: string, kinds: livePastes) {
                guard let number = PasteTokens.numbers(in: text.substring(with: range)).first,
                      livePastes[number] == .text, let payload = livePasteTexts[number] else { continue }
                hits.append(ComposerChipHit(number: number, range: range, chip: .text(payload), inField: false))
            }
        }
        return hits
    }

    func chipHit(at point: NSPoint) -> ComposerChipHit? {
        chipHits().first { hit in pillRects(for: hit.range).contains { $0.contains(point) } }
    }

    /// The chip `number` as shown now (the text may have changed since its popover opened).
    private func currentHit(_ number: Int, inField: Bool) -> ComposerChipHit? {
        chipHits().first { $0.number == number && $0.inField == inField }
    }

    func showPopover(for hit: ComposerChipHit) {
        let content = popoverContent(for: hit)
        let rect = pillRects(for: hit.range).first ?? .zero
        if let presentChipPopover {
            presentChipPopover(content, rect)
        } else {
            chipPopover.show(content, at: rect, of: self, style: chipStyle)
        }
    }

    func popoverContent(for hit: ComposerChipHit) -> ComposerChipPopoverContent {
        let number = hit.number
        let inField = hit.inField
        let payload = hit.chip.payload
        var content = ComposerChipPopoverContent(
            kind: hit.isLink ? .link : .text,
            number: number,
            payload: payload,
            expand: { [weak self] in self?.chipAction { $0.expandChip(number, inField: inField) } },
            remove: { [weak self] in self?.chipAction { $0.removeChip(number, inField: inField) } }
        )
        if hit.isLink {
            content.open = { [weak self] in
                self?.chipAction { view in
                    if let url = URL(string: payload) { view.openURL?(url) }
                }
            }
        } else {
            content.copy = { [weak self] in
                self?.chipAction { view in
                    view.pasteboard.clearContents()
                    view.pasteboard.setString(payload, forType: .string)
                }
            }
        }
        if inField, !hit.isLink, let onAttachChip, shownFieldState?.overLimitChip != nil {
            content.attach = { [weak self] in self?.chipAction { _ in onAttachChip(number) } }
        }
        return content
    }

    private func chipAction(_ action: (PastingTextView) -> Void) {
        chipPopover.close()
        hoveredLink = nil
        action(self)
    }

    /// Remove: the label leaves the text as the user's own delete would (⌘Z brings the chip back; the payload stays).
    func removeChip(_ number: Int, inField: Bool) {
        guard let hit = currentHit(number, inField: inField) else { return }
        breakUndoCoalescing()
        replaceUndoably(hit.range, with: "", actionName: "Remove")
    }

    /// Expand to text. A Workchat token's label is replaced by its text as a typed edit. A field chip expands through
    /// the field's state (D2/D11) as one undo step that also restores the chips the expansion forgot; its redo
    /// expands again.
    func expandChip(_ number: Int, inField: Bool) {
        guard let hit = currentHit(number, inField: inField) else { return }
        guard inField, let fieldState, var state = shownFieldState else {
            breakUndoCoalescing()
            replaceUndoably(hit.range, with: hit.chip.payload, actionName: "Expand to Text")
            return
        }
        let before = string
        guard let forgotten = state.expandChip(number) else { return }
        fieldState.wrappedValue = state
        setTextUnrecorded(state.display)
        breakUndoCoalescing()
        undoManager?.registerUndo(withTarget: self) { view in
            view.fieldState?.wrappedValue.undoExpand(display: before, forgotten: forgotten)
            view.setTextUnrecorded(before)
            view.undoManager?.registerUndo(withTarget: view) { again in again.expandChip(number, inField: true) }
        }
        undoManager?.setActionName("Expand to Text")
    }

    // MARK: - Copy

    /// The selection with each whole chip and Workchat text token in it as its text; nil when it holds none.
    func expandedSelection() -> String? {
        let selection = selectedRange()
        guard selection.length > 0 else { return nil }
        let inside = chipHits().filter { NSIntersectionRange($0.range, selection).length == $0.range.length }
        guard !inside.isEmpty else { return nil }
        let result = NSMutableString(string: (string as NSString).substring(with: selection))
        for hit in inside.sorted(by: { $0.range.location > $1.range.location }) {
            let local = NSRange(location: hit.range.location - selection.location, length: hit.range.length)
            result.replaceCharacters(in: local, with: hit.chip.payload)
        }
        return result as String
    }

    // MARK: - Edits

    /// Replaces `range` as the user's own edit would: on the undo stack, the delegate told (the binding follows),
    /// the caret after the replacement.
    @discardableResult
    func replaceUndoably(_ range: NSRange, with replacement: String, actionName: String? = nil) -> Bool {
        guard let textStorage, shouldChangeText(in: range, replacementString: replacement) else { return false }
        textStorage.replaceCharacters(in: range, with: replacement)
        didChangeText()
        setSelectedRange(NSRange(location: range.location + (replacement as NSString).length, length: 0))
        if let actionName { undoManager?.setActionName(actionName) }
        return true
    }

    /// Sets the whole text to `text` as one undoable edit of the part that differs; `selection` then, if given.
    @discardableResult
    func applyUndoably(_ text: String, selection: NSRange? = nil, actionName: String? = nil) -> Bool {
        let (range, replacement) = Self.change(from: string, to: text)
        guard replaceUndoably(range, with: replacement, actionName: actionName) else { return false }
        if let selection { setSelectedRange(selection) }
        return true
    }

    /// An edit made outside the text view (a dictated tail, a send's clear, the over-limit attach) applied so ⌘Z
    /// undoes it. `wake`: chips a send made dormant, restored when that ⌘Z brings their labels back (and made dormant
    /// again by its redo).
    func applyOutside(_ text: String, wake: [ComposerChipEntry]) {
        breakUndoCoalescing()
        applyUndoably(text, selection: NSRange(location: (text as NSString).length, length: 0))
        if !wake.isEmpty { registerWake(wake) }
        breakUndoCoalescing()
    }

    private func registerWake(_ wake: [ComposerChipEntry]) {
        undoManager?.registerUndo(withTarget: self) { view in
            view.fieldState?.wrappedValue.chips.restore(wake)
            view.restyleTokens()
            view.undoManager?.registerUndo(withTarget: view) { again in
                again.fieldState?.wrappedValue.chips.sleep()
                again.registerWake(wake)
                again.restyleTokens()
            }
        }
    }

    /// A text change no undo records (its own undo step records it); the delegate is told.
    private func setTextUnrecorded(_ text: String) {
        undoManager?.disableUndoRegistration()
        defer { undoManager?.enableUndoRegistration() }
        let (range, replacement) = Self.change(from: string, to: text)
        guard let textStorage, shouldChangeText(in: range, replacementString: replacement) else { return }
        textStorage.replaceCharacters(in: range, with: replacement)
        didChangeText()
        setSelectedRange(NSRange(location: range.location + (replacement as NSString).length, length: 0))
    }

    /// The range of `old` (UTF-16) that differs from `new` (everything between their common prefix and suffix) and
    /// what `new` has there.
    static func change(from old: String, to new: String) -> (range: NSRange, replacement: String) {
        let lhs = old as NSString
        let rhs = new as NSString
        let shortest = min(lhs.length, rhs.length)
        var prefix = 0
        while prefix < shortest, lhs.character(at: prefix) == rhs.character(at: prefix) { prefix += 1 }
        var suffix = 0
        while suffix < shortest - prefix,
              lhs.character(at: lhs.length - 1 - suffix) == rhs.character(at: rhs.length - 1 - suffix) {
            suffix += 1
        }
        let replacement = rhs.substring(with: NSRange(location: prefix, length: rhs.length - prefix - suffix))
        return (NSRange(location: prefix, length: lhs.length - prefix - suffix), replacement)
    }
}
#endif
