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

    /// `hovered`: the pointer opened it (a link chip), and the pointer leaving it closes it.
    func showPopover(for hit: ComposerChipHit, hovered: Bool = false) {
        var content = popoverContent(for: hit)
        if hovered {
            content.pointerLeft = { [weak self] in
                guard let self, let window, let hovered = hoveredLink else { return }
                let point = convert(window.mouseLocationOutsideOfEventStream, from: nil)
                if chipHit(at: point)?.number != hovered { closeChipPopover() }
            }
        }
        // Anchored to the pill's visible part: AppKit shows no popover for a rect out of view.
        let visible = visibleRect
        guard let rect = pillRects(for: hit.range).lazy.map({ $0.intersection(visible) })
            .first(where: { !$0.isEmpty }) else { return }
        hoveredLink = nil
        let shown: Bool
        if let presentChipPopover {
            shown = presentChipPopover(content, rect)
        } else {
            chipPopover.onClose = { [weak self] in
                self?.hoveredLink = nil
                self?.popoverFromClick = false
            }
            chipPopover.show(content, at: rect, of: self, style: chipStyle)
            shown = chipPopover.isShown
        }
        // Only a popover that is up holds hover off: one that never showed sends no close to clear the flag.
        popoverFromClick = !hovered && shown
    }

    /// Closes the chip popover, however it opened; a hovered link opens again when the pointer comes back.
    func closeChipPopover() {
        if let dismissChipPopover {
            dismissChipPopover()
        } else {
            chipPopover.close()
        }
        hoveredLink = nil
        popoverFromClick = false
    }

    func popoverContent(for hit: ComposerChipHit) -> ComposerChipPopoverContent {
        let number = hit.number
        let draft = draftGeneration
        let inField = hit.inField
        let payload = hit.chip.payload
        var content = ComposerChipPopoverContent(
            kind: hit.isLink ? .link : .text,
            number: number,
            payload: payload,
            expand: { [weak self] in self?.chipAction(in: draft) { $0.expandChip(number, inField: inField) } },
            remove: { [weak self] in self?.chipAction(in: draft) { $0.removeChip(number, inField: inField) } }
        )
        content.canExpand = inField || !expandDoublesALabel(hit)
        if hit.isLink {
            content.open = { [weak self] in
                self?.chipAction(in: draft) { view in
                    if let url = URL(string: payload) { view.openURL?(url) }
                }
            }
        } else {
            content.copy = { [weak self] in
                self?.chipAction(in: draft) { view in
                    view.pasteboard.clearContents()
                    view.pasteboard.setString(payload, forType: .string)
                }
            }
        }
        if inField, !hit.isLink, let onAttachChip, shownFieldState?.overLimitChip(hostOverLimit: hostOverLimit) != nil {
            content.attach = { [weak self] in self?.chipAction(in: draft) { _ in onAttachChip(number) } }
        }
        return content
    }

    /// Runs a popover's action, closing it first. An action of a draft the field no longer shows does nothing, not
    /// even close: the popover up now is the current draft's.
    private func chipAction(in draft: Int, _ action: (PastingTextView) -> Void) {
        guard draft == draftGeneration else { return }
        closeChipPopover()
        action(self)
    }

    /// Another draft took the field: an open chip popover closes, and the actions it handed out go dead.
    func leaveDraft() {
        draftGeneration += 1
        closeChipPopover()
    }

    /// Remove: the label leaves the text as the user's own delete would (⌘Z brings the chip back; a field chip's
    /// payload stays, a Workchat token's comes back through `onRestorePaste`).
    func removeChip(_ number: Int, inField: Bool) {
        guard let hit = currentHit(number, inField: inField) else { return }
        guard inField else { return replaceToken(hit, with: "", actionName: "Remove") }
        breakUndoCoalescing()
        replaceUndoably(hit.range, with: "", actionName: "Remove")
    }

    /// A Workchat token's Remove or Expand: a typed edit whose ⌘Z also hands the token's text back to the model
    /// (`onRestorePaste`), which pruned it when the label left the draft. The restore is registered before the edit,
    /// so the ⌘Z puts the label back first and then the payload behind it.
    private func replaceToken(_ hit: ComposerChipHit, with replacement: String, actionName: String) {
        guard isEditable else { return }
        breakUndoCoalescing()
        if onRestorePaste != nil { registerPasteRestore(hit.number, text: hit.chip.payload) }
        replaceUndoably(hit.range, with: replacement, actionName: actionName)
    }

    private func registerPasteRestore(_ number: Int, text: String) {
        undoManager?.registerUndo(withTarget: self) { view in
            view.onRestorePaste?(number, text)
            view.undoManager?.registerUndo(withTarget: view) { again in again.registerPasteRestore(number, text: text) }
        }
    }

    /// Expand to text. A Workchat token's label is replaced by its text as a typed edit. A field chip expands through
    /// the field's state (D2/D11) as one undo step that also restores the chips the expansion forgot; its redo
    /// expands again.
    func expandChip(_ number: Int, inField: Bool) {
        guard let hit = currentHit(number, inField: inField) else { return }
        guard inField, let fieldState, var state = shownFieldState else {
            guard !expandDoublesALabel(hit) else { return }
            return replaceToken(hit, with: hit.chip.payload, actionName: "Expand to Text")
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

    /// A Workchat text whose own text holds the label of a token that has a payload (another one's, or its own):
    /// expanded, that label would be in the draft twice (neither a token any more, its payload dropped) or a token
    /// again, so the message sent would change.
    private func expandDoublesALabel(_ hit: ComposerChipHit) -> Bool {
        !PasteTokens.heldNumbers(in: hit.chip.payload, kinds: livePastes).isEmpty
    }

    // MARK: - Copy

    /// The selection with each whole chip and Workchat text token in it as its text; nil when it holds none.
    func expandedSelection() -> String? {
        expandedSelectionPieces()?.joined()
    }

    /// Each range of the selection, in order, with every whole chip and Workchat text token in it as its text; nil
    /// when no range holds one (AppKit's own copy then).
    func expandedSelectionPieces() -> [String]? {
        expandedSelectionDocument().map { document in
            document.ranges.map { (document.text as NSString).substring(with: $0) }
        }
    }

    /// The field's text from its first selected range to its last, with every whole chip and Workchat text token in
    /// a selected range as its text and the gaps between ranges as they are, plus where each range sits in it. A
    /// multi-range copy selects those ranges in a plain text view and lets AppKit write them its own way. nil when no
    /// range holds a whole chip.
    func expandedSelectionDocument() -> (text: String, ranges: [NSRange])? {
        let ranges = selectedRanges.map(\.rangeValue).filter { $0.length > 0 }.sorted { $0.location < $1.location }
        guard let first = ranges.first else { return nil }
        let source = string as NSString
        let hits = chipHits()
        var found = false
        let text = NSMutableString()
        var mapped: [NSRange] = []
        var cursor = first.location
        for selection in ranges {
            text.append(source.substring(with: NSRange(location: cursor, length: max(selection.location - cursor, 0))))
            let inside = hits.filter { NSIntersectionRange($0.range, selection).length == $0.range.length }
            found = found || !inside.isEmpty
            let piece = NSMutableString(string: source.substring(with: selection))
            for hit in inside.sorted(by: { $0.range.location > $1.range.location }) {
                let local = NSRange(location: hit.range.location - selection.location, length: hit.range.length)
                piece.replaceCharacters(in: local, with: hit.chip.payload)
            }
            mapped.append(NSRange(location: text.length, length: piece.length))
            text.append(piece as String)
            cursor = max(cursor, NSMaxRange(selection))
        }
        return found ? (text as String, mapped) : nil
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

    /// Drops every undo step of this field: its own (chips, outside edits) and AppKit's typing.
    func clearUndoStack() {
        guard let undoManager else { return }
        undoManager.removeAllActions(withTarget: self)
        if let textStorage { undoManager.removeAllActions(withTarget: textStorage) }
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
    /// what `new` has there. Both ends sit on composed-character boundaries of both texts, so the replacement never
    /// splits a surrogate pair or an emoji sequence.
    static func change(from old: String, to new: String) -> (range: NSRange, replacement: String) {
        let lhs = old as NSString
        let rhs = new as NSString
        let shortest = min(lhs.length, rhs.length)
        var prefix = 0
        while prefix < shortest, lhs.character(at: prefix) == rhs.character(at: prefix) { prefix += 1 }
        // Back to the start of the composed character holding the cut, in both texts (a jump per character, not a
        // step per UTF-16 unit: a long run of combining marks stays linear).
        while true {
            let start = min(cluster(at: prefix, in: lhs).location, cluster(at: prefix, in: rhs).location)
            if start == prefix { break }
            prefix = start
        }
        var suffix = 0
        while suffix < shortest - prefix,
              lhs.character(at: lhs.length - 1 - suffix) == rhs.character(at: rhs.length - 1 - suffix) {
            suffix += 1
        }
        // On to the end of the composed character holding the cut, in both texts.
        while suffix > 0 {
            let left = overshoot(lhs.length - suffix, in: lhs)
            let right = overshoot(rhs.length - suffix, in: rhs)
            if left == 0, right == 0 { break }
            suffix -= max(left, right)
        }
        let replacement = rhs.substring(with: NSRange(location: prefix, length: rhs.length - prefix - suffix))
        return (NSRange(location: prefix, length: lhs.length - prefix - suffix), replacement)
    }

    /// The composed character of `text` holding UTF-16 offset `offset`; an empty range at `offset` past the end.
    private static func cluster(at offset: Int, in text: NSString) -> NSRange {
        composedLookups += 1
        guard offset < text.length else { return NSRange(location: offset, length: 0) }
        return text.rangeOfComposedCharacterSequence(at: offset)
    }

    /// How far `offset` is inside a composed character of `text`, measured to that character's end; 0 at a boundary.
    private static func overshoot(_ offset: Int, in text: NSString) -> Int {
        let range = cluster(at: offset, in: text)
        return range.location == offset ? 0 : NSMaxRange(range) - offset
    }

    /// How many composed-character lookups `change(from:to:)` made (tests check it stays flat on long mark runs).
    static var composedLookups = 0
}
#endif
