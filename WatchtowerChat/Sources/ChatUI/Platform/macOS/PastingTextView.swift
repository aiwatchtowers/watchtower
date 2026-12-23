#if os(macOS)
import AppKit
import SwiftUI
import WatchtowerDesign
import WatchtowerChatText

/// Routes a user-initiated ⌘V (board #534): Finder files, images and PDF
/// data become attachments; text inserts as always. With
/// `onInlinePaste` (the Workchat, #2065 §6) an image and a long text go in as
/// the token it returns instead, and one Backspace removes a live token whole.
/// With `fieldState` (#2833) a long pasted or dropped text and a long link go in
/// as a chip label: drawn as a pill, removed whole by Backspace, copied
/// expanded, and opened into a popover by a click (a link also by hover).
public final class PastingTextView: NSTextView, DictationMicRoom {
    /// `ChatComposerTextInput` keeps this much free on the right of the scroll view.
    public var dictationMicRoom: CGFloat { DictationMicMetrics.room }
    var onPasteData: ((Data, String) async -> Bool)?
    var onAttachFiles: (([URL]) -> Void)?
    /// False while the field is disabled (the chat under an open helper): it takes no keyboard and lets go of it.
    var takesKeyboard = true {
        didSet { if !takesKeyboard, oldValue { letGoOfKeyboard() } }
    }
    override public var acceptsFirstResponder: Bool { takesKeyboard && super.acceptsFirstResponder }
    /// `makeFirstResponder` asks this, not `acceptsFirstResponder`.
    override public func becomeFirstResponder() -> Bool { takesKeyboard && super.becomeFirstResponder() }

    /// Next run-loop turn: the change comes in a view update.
    private func letGoOfKeyboard() {
        DispatchQueue.main.async { [weak self] in
            guard let self, !self.takesKeyboard, self.window?.firstResponder === self else { return }
            self.window?.makeFirstResponder(nil)
        }
    }
    /// Keeps a pasted image or long text and returns its token; nil → no inline tokens.
    /// Set on every SwiftUI update: only turning inline pastes on or off restyles.
    var onInlinePaste: ((InlinePaste) async -> String?)? {
        didSet { if (onInlinePaste == nil) != (oldValue == nil) { restyleTokens() } }
    }
    /// A token `onInlinePaste` returned that never went in (the field refused the edit or was gone by then): the
    /// owner lets go of its payload, which would otherwise wait for the token forever.
    var onInlinePasteDropped: ((String) -> Void)?
    /// The kind of each token number with a payload (the owner's model): only a token of that number and kind is
    /// deleted whole.
    var livePastes: [Int: PasteKind] = [:] {
        didSet { if livePastes != oldValue { restyleTokens() } }
    }
    /// A live token's tone: the info chip's blue (`Tone.artifact(.info)`), not the accent, which is grey for an
    /// owner on the Graphite accent and would leave the token as grey-on-grey as plain text.
    static let tokenTone = NSColor(Tone.artifact(.info))
    /// The live tokens' ranges as last drawn: each one a pill (`restyleTokens`).
    private(set) var tokenRanges: [NSRange] = []
    private var inlinePastes: Bool { onInlinePaste != nil }
    /// ⌥↓ goes here first (the Workchat steps list): true = handled; false or nil = the stock key.
    var onOptionArrowDown: (() -> Bool)?
    /// Always `.general` in the app; tests pass a private named pasteboard.
    var pasteboard: NSPasteboard = .general
    /// The field's chips over its text (`ChatComposerField`'s state): nil keeps none.
    var fieldState: Binding<ComposerFieldState>? {
        didSet { restyleTokens() }
    }
    /// The Workchat's own text tokens' texts, so a click opens the same popover as a field chip (#2833 §4.6).
    var livePasteTexts: [Int: String] = [:] {
        didSet { if livePasteTexts != oldValue { restyleTokens() } }
    }
    /// Over the limit, a text chip's popover offers to attach it as a file through this (the field's attach).
    var onAttachChip: ((Int) -> Void)?
    /// The host's over-limit verdict (`ChatComposerFieldConfig.overLimit`); false: the field's text decides.
    var hostOverLimit = false
    /// The Workchat only: ⌘Z of a token's Remove or Expand hands its number and text back to the model.
    var onRestorePaste: ((Int, String) -> Void)?
    /// The chat's style and URL opener, from the SwiftUI environment: the popover's look and a link chip's Open.
    var chipStyle: any ChatUIStyle = PlainChatUIStyle()
    var openURL: OpenURLAction?
    /// Shows a chip's popover at a rect of this view and tells whether it is up; nil: `chipPopover`. Tests record
    /// here (no popover window).
    var presentChipPopover: ((ComposerChipPopoverContent, NSRect) -> Bool)?
    /// Closes the chip popover; nil: `chipPopover`. Tests record here.
    var dismissChipPopover: (() -> Void)?
    /// Whether a screen point is on the chip popover; nil: `chipPopover`'s window. Tests answer here.
    var pointerInChipPopover: ((NSPoint) -> Bool)?
    let chipPopover = ComposerChipPopoverHost()
    /// The link chip the mouse is over, whose popover is up: moving within it does not reopen it.
    var hoveredLink: Int?
    /// The popover up was opened by a click (or an action), not the pointer: hover neither replaces nor closes it.
    var popoverFromClick = false
    /// Counts the drafts this field has shown: a popover's actions belong to the draft it opened over (#2833).
    var draftGeneration = 0
    private var chipTracking: NSTrackingArea?

    override public func keyDown(with event: NSEvent) {
        if let onOptionArrowDown, !hasMarkedText(), Self.isOptionArrowDown(event), onOptionArrowDown() {
            return
        }
        super.keyDown(with: event)
    }

    /// ↓ with ⌥ and no other modifier (the arrow keys carry `.numericPad` and `.function` themselves).
    static func isOptionArrowDown(_ event: NSEvent) -> Bool {
        let modifiers = event.modifierFlags.intersection(.deviceIndependentFlagsMask).subtracting([.numericPad, .function])
        return event.keyCode == 125 && modifiers == .option
    }

    /// What a ⌘V here takes beyond the plain-text view's own types (#2201 §4): images, Finder files and PDF data.
    /// AppKit enables Edit ▸ Paste — hence ⌘V — only for a pasteboard holding a readable type, and a plain-text
    /// view lists no image: without these a screenshot never reached `paste(_:)`.
    static let attachableTypes: [NSPasteboard.PasteboardType] = [
        .png, .tiff, NSPasteboard.PasteboardType("public.jpeg"), NSPasteboard.PasteboardType("public.heic"),
        .fileURL, .pdf
    ]

    override public var readablePasteboardTypes: [NSPasteboard.PasteboardType] {
        let stock = super.readablePasteboardTypes
        guard onPasteData != nil else { return stock }
        return stock + Self.attachableTypes.filter { !stock.contains($0) }
    }

    /// Paste is enabled for an editable field whose `pasteboard` holds a readable type — the stock rule, read
    /// from the field's own pasteboard (a test's private one) — or, when it takes attachments, any image type
    /// `PasteClassifier.isImageType` accepts (GIF, WebP, BMP… beyond `attachableTypes`). Types only: the content
    /// is read by `paste(_:)`.
    override public func validateUserInterfaceItem(_ item: any NSValidatedUserInterfaceItem) -> Bool {
        guard item.action == #selector(paste(_:)), onPasteData != nil || pasteboard !== NSPasteboard.general else {
            return super.validateUserInterfaceItem(item)
        }
        guard isEditable else { return false }
        if pasteboard.availableType(from: readablePasteboardTypes) != nil { return true }
        return onPasteData != nil && (pasteboard.types ?? []).contains { PasteClassifier.isImageType($0.rawValue) }
    }

    override public func paste(_ sender: Any?) {
        if let onPasteData {
            switch PastedContent.action(from: pasteboard) {
            case .attachFiles(let urls):
                if let onAttachFiles {
                    onAttachFiles(urls)
                    return
                }
            case .attachImage:
                if let image = PastedContent.imageAttachment(from: pasteboard) {
                    if let onInlinePaste,
                       ComposerPasteRoute.route(isImage: true, text: nil, inlinePastes: inlinePastes) == .token {
                        insertToken(for: .image(image.data, name: image.name), using: onInlinePaste)
                        return
                    }
                    Task { _ = await onPasteData(image.data, image.name) }
                    return
                }
            case .attachPDF:
                if let pdf = PastedContent.pdfData(from: pasteboard) {
                    Task { _ = await onPasteData(pdf, PastedContent.pdfName) }
                    return
                }
            case .insertText:
                break
            }
        }
        if let text = pasteboard.string(forType: .string), pasteText(text) { return }
        insertFromPasteboard(sender)
    }

    /// A pasted or dropped text: the Workchat's long text becomes its token; with `fieldState` a long text or a long
    /// link goes in as a chip label over the selection (one undo step; an IME composition is committed first).
    /// false: the caller inserts it as it is.
    func pasteText(_ text: String) -> Bool {
        if let onInlinePaste, ComposerPasteRoute.route(isImage: false, text: text, inlinePastes: true) == .token {
            insertToken(for: .text(text), using: onInlinePaste)
            return true
        }
        guard let fieldState else { return false }
        if hasMarkedText() { unmarkText() }
        var state = fieldState.wrappedValue
        state.display = string
        guard case .chip(let insertion) = state.paste(text: text, inlinePastes: inlinePastes) else { return false }
        fieldState.wrappedValue = state
        breakUndoCoalescing()
        return replaceUndoably(selectedRange(), with: insertion, actionName: "Paste")
    }

    /// A text dropped from elsewhere takes the paste's route at the drop point; a move inside the field moves the
    /// selection as shown (its chips stay labels). A drop point inside a pill moves to the pill's end, so no drop
    /// splits a chip. Files and anything else stay the stock drop.
    override public func performDragOperation(_ sender: any NSDraggingInfo) -> Bool {
        let board = sender.draggingPasteboard
        guard isEditable, board.availableType(from: [.fileURL]) == nil, let text = board.string(forType: .string) else {
            return super.performDragOperation(sender)
        }
        let dropped = characterIndexForInsertion(at: convert(sender.draggingLocation, from: nil))
        let index = indexOutsidePills(dropped)
        let inside = (sender.draggingSource as? NSView) === self
        let mask = sender.draggingSourceOperationMask
        if inside, mask.contains(.move) || mask.contains(.generic) {  // ⌥ leaves only .copy: a copy, expanded
            // AppKit's move of several ranges drops at the raw point (inside a pill too): refused in a draft with
            // pills (`draggingUpdated` shows no drop for it), AppKit's own drop without.
            guard selectedRanges.count == 1 else { return tokenRanges.isEmpty && super.performDragOperation(sender) }
            return moveSelection(to: index) || super.performDragOperation(sender)
        }
        let saved = selectedRange()
        setSelectedRange(NSRange(location: index, length: 0))
        if pasteText(text) { return true }
        if index != dropped {
            breakUndoCoalescing()
            return replaceUndoably(NSRange(location: index, length: 0), with: text, actionName: "Drop")
        }
        setSelectedRange(saved)
        return super.performDragOperation(sender)
    }

    /// No drop for the move `performDragOperation` refuses: several ranges moved inside a draft with pills.
    override public func draggingUpdated(_ sender: any NSDraggingInfo) -> NSDragOperation {
        let mask = sender.draggingSourceOperationMask
        let refused = isEditable && selectedRanges.count > 1 && !tokenRanges.isEmpty
            && (sender.draggingSource as? NSView) === self && (mask.contains(.move) || mask.contains(.generic))
            && sender.draggingPasteboard.availableType(from: [.fileURL]) == nil
            && sender.draggingPasteboard.string(forType: .string) != nil
        return refused ? [] : super.draggingUpdated(sender)
    }

    /// `index`, or the end of the pill it falls inside.
    func indexOutsidePills(_ index: Int) -> Int {
        guard let pill = tokenRanges.first(where: { index > $0.location && index < NSMaxRange($0) }) else { return index }
        return NSMaxRange(pill)
    }

    /// Moves the selection, as shown, to `index` as one undoable edit; false when there is nothing to move (no
    /// selection, or a drop inside it) or the selection has several ranges (`performDragOperation` refuses those).
    func moveSelection(to index: Int) -> Bool {
        guard selectedRanges.count == 1 else { return false }
        let source = selectedRange()
        guard source.length > 0, index < source.location || index > NSMaxRange(source) else { return false }
        let moved = (string as NSString).substring(with: source)
        let result = NSMutableString(string: string)
        result.deleteCharacters(in: source)
        let target = index > source.location ? index - source.length : index
        result.insert(moved, at: target)
        breakUndoCoalescing()
        return applyUndoably(result as String, selection: NSRange(location: target, length: source.length),
                             actionName: "Move")
    }

    /// ⌘C, ⌘X and a drag out of the field of a selection holding whole chips or Workchat text tokens put their full
    /// text on the pasteboard (a move inside the field moves the labels, `performDragOperation`). Several ranges are
    /// written by AppKit itself, from a plain text view holding the expanded text with the same ranges selected: how
    /// it joins them differs between macOS versions, so the composer never picks a separator of its own. A range
    /// that expands to nothing (a chip whose text is empty) is left out. When AppKit would move a range there (a chip
    /// text starting with a combining mark widens it to the grapheme, pulling in a character that was not selected),
    /// the ranges go as written here instead: joined by a line break, each range's line count alongside.
    override public func writeSelection(to pboard: NSPasteboard, types: [NSPasteboard.PasteboardType]) -> Bool {
        guard let document = expandedSelectionDocument() else { return super.writeSelection(to: pboard, types: types) }
        let text = document.text as NSString
        let ranges = document.ranges.filter { $0.length > 0 }
        guard ranges.count > 1 else {
            pboard.clearContents()
            return pboard.setString(ranges.first.map(text.substring(with:)) ?? "", forType: .string)
        }
        let scratch = NSTextView(frame: .zero)
        scratch.isRichText = false
        scratch.string = document.text
        scratch.selectedRanges = ranges.map { NSValue(range: $0) }
        guard scratch.selectedRanges.map(\.rangeValue) == ranges else {
            let pieces = ranges.map(text.substring(with:))
            pboard.clearContents()
            guard pboard.setString(pieces.joined(separator: "\n"), forType: .string) else { return false }
            return pboard.setPropertyList(pieces.map { max(PasteTokens.lineCount($0), 1) },
                                          forType: Self.multipleTextSelection)
        }
        return scratch.writeSelection(to: pboard, types: types.filter(scratch.writablePasteboardTypes.contains))
    }

    /// AppKit's multi-range selection type: one line count per range of the joined string.
    static let multipleTextSelection = NSPasteboard.PasteboardType("com.apple.cocoa.pasteboard.multiple-text-selection")

    /// Hands the paste to the owner and puts the token it returns where the paste was made: over the selection
    /// then, when the field has not changed meanwhile, otherwise at the caret, on a line of its own when it would
    /// touch another token (`PasteTokens.insertion`); the caret lands after the label. nil → nothing is inserted. A
    /// token that cannot go in (the edit refused, the field gone) is reported through `onInlinePasteDropped`.
    private func insertToken(for item: InlinePaste, using onInlinePaste: @escaping (InlinePaste) async -> String?) {
        let target = selectedRange()
        let before = string
        let dropped = onInlinePasteDropped
        Task { @MainActor [weak self] in
            guard let label = await onInlinePaste(item) else { return }
            guard let self else {
                dropped?(label)
                return
            }
            let range = self.string == before ? target : self.selectedRange()
            let insertion = PasteTokens.insertion(label, at: range, in: self.string)
            guard self.shouldChangeText(in: range, replacementString: insertion) else {
                dropped?(label)
                return
            }
            self.textStorage?.replaceCharacters(in: range, with: insertion)
            self.didChangeText()
            self.undoManager?.setActionName("Paste")
            let labelEnd = (insertion.hasPrefix("\n") ? 1 : 0) + (label as NSString).length
            self.setSelectedRange(NSRange(location: range.location + labelEnd, length: 0))
        }
    }

    // MARK: - Token pills

    /// A programmatic set (the binding, a picker edit) restyles too; typing, paste and undo come through `didChangeText`.
    override public var string: String {
        didSet { restyleTokens(textChanged: true) }
    }

    override public func didChangeText() {
        super.didChangeText()
        restyleTokens(textChanged: true)
    }

    /// Draws each live token (`PasteTokens.liveRanges`) as a pill: a `tokenTone` foreground as a layout manager's
    /// temporary attribute and a tinted rounded fill in `draw(_:)`. Display only: the text storage, hence the
    /// draft string, the binding and the undo stack, never carries either. Nothing is redone when the ranges are
    /// the ones drawn, unless the text changed around a pill (a character typed next to it must not take its tone).
    func restyleTokens(textChanged: Bool = false) {
        let tokens = inlinePastes ? PasteTokens.liveRanges(in: string, kinds: livePastes) : []
        let ranges = (tokens + fieldChipRanges).sorted { $0.location < $1.location }
        guard ranges != tokenRanges || (textChanged && !ranges.isEmpty) else { return }
        guard let layoutManager else { return }
        tokenRanges = ranges
        let whole = NSRange(location: 0, length: (string as NSString).length)
        layoutManager.removeTemporaryAttribute(.foregroundColor, forCharacterRange: whole)
        for range in ranges where NSMaxRange(range) <= whole.length {
            layoutManager.addTemporaryAttribute(.foregroundColor, value: Self.tokenTone, forCharacterRange: range)
        }
        needsDisplay = true
    }

    /// The pills' rects in the view's coordinates: one per line a token spans.
    func tokenPillRects() -> [NSRect] {
        tokenRanges.flatMap(pillRects(for:))
    }

    /// One range's pill rects (one per line it spans), in the view's coordinates.
    func pillRects(for range: NSRange) -> [NSRect] {
        guard let layoutManager, let textContainer, NSMaxRange(range) <= (string as NSString).length else { return [] }
        let origin = textContainerOrigin
        var rects: [NSRect] = []
        let glyphs = layoutManager.glyphRange(forCharacterRange: range, actualCharacterRange: nil)
        layoutManager.enumerateEnclosingRects(
            forGlyphRange: glyphs,
            withinSelectedGlyphRange: NSRange(location: NSNotFound, length: 0),
            in: textContainer
        ) { rect, _ in
            rects.append(rect.offsetBy(dx: origin.x, dy: origin.y).insetBy(dx: -Spacing.tight / 2, dy: 0))
        }
        return rects
    }

    override public func draw(_ dirtyRect: NSRect) {
        let rects = tokenPillRects().filter { $0.intersects(dirtyRect) }
        if !rects.isEmpty {
            let fill = Self.tokenTone.withAlphaComponent(ChipTint.fillOpacity)
            let stroke = Self.tokenTone.withAlphaComponent(ChipTint.strokeOpacity)
            for rect in rects {
                let inset = ChipTint.strokeWidth / 2
                let path = NSBezierPath(roundedRect: rect.insetBy(dx: inset, dy: inset), xRadius: Radius.mark, yRadius: Radius.mark)
                fill.setFill()
                path.fill()
                stroke.setStroke()
                path.lineWidth = ChipTint.strokeWidth
                path.stroke()
            }
        }
        super.draw(dirtyRect)
    }

    /// One Backspace right after a live paste token or field chip removes it whole (#2065 §6, #2833); anything else
    /// is the stock Backspace, a hand-typed bracket text included.
    override public func deleteBackward(_ sender: Any?) {
        let caret = selectedRange()
        if caret.length == 0, !hasMarkedText(), let range = chipDeletionRange(backwardFrom: caret.location),
           shouldChangeText(in: range, replacementString: "") {
            textStorage?.replaceCharacters(in: range, with: "")
            didChangeText()
            setSelectedRange(NSRange(location: range.location, length: 0))
            return
        }
        super.deleteBackward(sender)
    }

    private func chipDeletionRange(backwardFrom offset: Int) -> NSRange? {
        if inlinePastes, let range = PasteTokens.deletionRange(backwardFrom: offset, in: string, kinds: livePastes) {
            return range
        }
        return fieldState?.wrappedValue.chips.deletionRange(backwardFrom: offset, in: string)
    }

    // MARK: - Chip popover

    /// A click on a chip or a Workchat text token opens its popover instead of placing the caret.
    override public func mouseDown(with event: NSEvent) {
        if event.clickCount == 1, let hit = chipHit(at: convert(event.locationInWindow, from: nil)) {
            showPopover(for: hit)
            return
        }
        super.mouseDown(with: event)
    }

    /// Hovering a link chip shows its popover with the full address; the pointer leaving the chip (a few points
    /// of slack toward the popover) or the popover closes it, so coming back opens it again.
    override public func mouseMoved(with event: NSEvent) {
        super.mouseMoved(with: event)
        guard !popoverFromClick else { return }
        let point = convert(event.locationInWindow, from: nil)
        guard let hit = chipHit(at: point), hit.isLink else {
            if let hovered = hoveredLink, !isNearChip(hovered, point) { closeChipPopover() }
            return
        }
        guard hoveredLink != hit.number else { return }
        showPopover(for: hit, hovered: true)
        hoveredLink = hit.number
    }

    /// The pointer left the field: a hover-opened link popover closes, unless the pointer went into it (its own
    /// hover closes it on the way out). A clicked one stays.
    override public func mouseExited(with event: NSEvent) {
        super.mouseExited(with: event)
        guard hoveredLink != nil, !popoverFromClick else { return }
        let screen = window?.convertPoint(toScreen: event.locationInWindow) ?? event.locationInWindow
        if pointerInChipPopover?(screen) ?? chipPopover.contains(screenPoint: screen) { return }
        closeChipPopover()
    }

    /// Whether `point` is on field chip `number`'s pill or within a few points of it.
    private func isNearChip(_ number: Int, _ point: NSPoint) -> Bool {
        guard let hit = chipHits().first(where: { $0.number == number && $0.isLink }) else { return false }
        return pillRects(for: hit.range).contains { $0.insetBy(dx: -4, dy: -4).contains(point) }
    }

    override public func updateTrackingAreas() {
        super.updateTrackingAreas()
        if let chipTracking { removeTrackingArea(chipTracking) }
        let options: NSTrackingArea.Options = [.mouseMoved, .mouseEnteredAndExited, .activeInKeyWindow, .inVisibleRect]
        let area = NSTrackingArea(rect: .zero, options: options, owner: self)
        addTrackingArea(area)
        chipTracking = area
    }

    /// The stock text paste. In the app this is literally `super.paste`;
    /// a test's private pasteboard goes through `readSelection(from:)`, the
    /// call `paste(_:)` makes on the general pasteboard.
    private func insertFromPasteboard(_ sender: Any?) {
        if pasteboard === NSPasteboard.general {
            super.paste(sender)
        } else {
            readSelection(from: pasteboard)
        }
    }
}

#endif
