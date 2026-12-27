#if os(macOS)
import AppKit
import SwiftUI
import WatchtowerChatText

/// What a feed offers for a selection in an answer: "Ask about this", which
/// hands the selected passage to the composer's quote batch. Only the main
/// chat has a batch; an embedded chat passes none and keeps plain
/// selection + ⌘C.
public struct ChatFeedSelectionQuote {
    let onQuote: (String) -> Void

    public init(onQuote: @escaping (String) -> Void) {
        self.onQuote = onQuote
    }
}

/// How the tracker listens: the notification center, the local event
/// monitor and the hop past the event's handling, injectable so a test can
/// see that `detach` stops both and drive the monitor itself.
struct ChatSelectionQuoteListening {
    var center: NotificationCenter = .default
    var addEventMonitor: (@escaping (NSEvent) -> NSEvent?) -> Any? = { handler in
        NSEvent.addLocalMonitorForEvents(matching: [.leftMouseDown, .leftMouseUp, .keyUp], handler: handler)
    }
    var removeMonitor: (Any) -> Void = { NSEvent.removeMonitor($0) }
    var afterEvent: (@escaping () -> Void) -> Void = { DispatchQueue.main.async(execute: $0) }
}

/// Finds the passage the owner selected in an answer, and where it is.
///
/// A finished answer's prose is native text: one read-only
/// `MarkdownRunTextView` per run (spec 2026-10-24 §5b), so a selection may
/// span the run's paragraphs, and one `MarkdownTableTextView` (a run view)
/// per table (§5c), so a selection may span its cells and rows and reads
/// as tab-separated cells. Its other blocks and every other row are
/// SwiftUI `Text` + `.textSelection(.enabled)` (a code block, say). Up to
/// macOS 26 such a `Text` is a selectable `NSTextField`, and selecting in it
/// puts the window's field editor (an `NSTextView`) in it; the selection is
/// read from that text view through public AppKit: its text,
/// `selectedRange()` and `firstRect(forCharacterRange:)`. From macOS 27
/// SwiftUI backs it with its own text-interaction view instead: no text
/// view, no selection notification, no character boxes. That view becomes
/// the first responder and reports its selection through the public
/// accessibility API, so once a mouse or key goes up the tracker reads the
/// first responder's `accessibilitySelectedText()`, and the chip sits by
/// the point the mouse went up (`ChatSelectionQuoteTrackerTests` pins both
/// paths).
///
/// Only a selection inside a finished answer's body counts: each such body
/// carries an invisible region view (`ChatAnswerRegionMarker`), and the
/// selection's box must lie inside one of them — never the owner's bubbles,
/// steps, error or action cards, sources, or the streaming reply.
@MainActor
@Observable
public final class ChatSelectionQuoteTracker {
    struct Selection: Equatable {
        let text: String
        /// The selection's box in the anchor's coordinates (the feed's
        /// visible area, top-left origin).
        let rect: CGRect
        /// Where the "Ask about this" chip sits, same coordinates; nil when
        /// it has no room on screen (`SelectionCommentPlacement`).
        let button: CGRect?
    }

    static let buttonSize = CGSize(width: 118, height: 24)

    private(set) var selection: Selection?

    @ObservationIgnored var quote: ChatFeedSelectionQuote?
    @ObservationIgnored private let listening: ChatSelectionQuoteListening
    @ObservationIgnored private weak var anchor: NSView?
    @ObservationIgnored private weak var editor: NSTextView?
    /// The macOS 27 path: the selectable `Text`'s own view, and the
    /// selection's box in its coordinates.
    @ObservationIgnored private weak var interaction: NSView?
    @ObservationIgnored private var interactionBox: CGRect = .zero
    /// The selection `interactionBox` was measured for: its text and range
    /// (the same word twice in one `Text` is two selections).
    @ObservationIgnored private var interactionMark: InteractionMark?
    /// The macOS 27 passage "Ask about this" just took, still selected in
    /// its `Text`: no chip for it again until the selection changes.
    @ObservationIgnored private weak var quotedView: NSView?
    @ObservationIgnored private var quotedMark: InteractionMark?

    private struct InteractionMark: Equatable {
        let text: String
        let range: NSRange
    }
    /// The answer region the current selection lies in.
    @ObservationIgnored private weak var region: NSView?
    @ObservationIgnored private let regions = NSHashTable<NSView>.weakObjects()
    @ObservationIgnored private var observers: [NSObjectProtocol] = []
    /// Geometry of the current selection: the feed's scroll view and the
    /// region's frame.
    @ObservationIgnored private var geometryObservers: [NSObjectProtocol] = []
    @ObservationIgnored private var mouseMonitor: Any?

    public convenience init() {
        self.init(listening: .init())
    }

    init(listening: ChatSelectionQuoteListening) {
        self.listening = listening
    }

    /// Starts listening; the anchor is the view covering the feed's visible
    /// area, the coordinates `selection.rect` is in.
    func attach(to anchor: NSView) {
        self.anchor = anchor
        guard observers.isEmpty else { return }
        let center = listening.center
        anchor.postsFrameChangedNotifications = true
        observers = [
            center.addObserver(forName: NSTextView.didChangeSelectionNotification, object: nil, queue: nil) { [weak self] note in
                let textView = note.object as? NSTextView
                MainActor.assumeIsolated { self?.selectionChanged(in: textView) }
            },
            center.addObserver(forName: NSText.didEndEditingNotification, object: nil, queue: nil) { [weak self] note in
                let textView = note.object as? NSTextView
                MainActor.assumeIsolated { if let textView, textView === self?.editor { self?.clear() } }
            },
            // The side panel, the sidebar, a window resize.
            center.addObserver(forName: NSView.frameDidChangeNotification, object: anchor, queue: nil) { [weak self] _ in
                MainActor.assumeIsolated { self?.refresh() }
            }
        ]
        let afterEvent = listening.afterEvent
        mouseMonitor = listening.addEventMonitor { [weak self] event in
            let window = event.window
            guard MainActor.assumeIsolated({ window != nil && window === self?.anchor?.window }) else { return event }
            let location = event.type == .keyUp ? nil : event.locationInWindow
            guard event.type == .leftMouseDown else {
                // After the window handled it: a click that clears the
                // selection clears it on its way up.
                afterEvent { MainActor.assumeIsolated { self?.selectionEnded(in: window, at: location) } }
                return event
            }
            let taken = MainActor.assumeIsolated { self?.handleMouseDown(in: window, at: location ?? .zero) ?? false }
            return taken ? nil : event
        }
    }

    /// Stops listening once `anchor` leaves the screen — unless a newer
    /// anchor took over meanwhile.
    func detach(from anchor: NSView) {
        guard anchor === self.anchor else { return }
        observers.forEach(listening.center.removeObserver)
        observers = []
        if let mouseMonitor { listening.removeMonitor(mouseMonitor) }
        mouseMonitor = nil
        clear()
        self.anchor = nil
    }

    /// A finished answer's body on screen (`ChatAnswerRegionMarker`).
    func addRegion(_ view: NSView) { regions.add(view) }

    /// The answer regions marked now (tests).
    var regionCount: Int { regions.allObjects.count }

    func removeRegion(_ view: NSView) {
        regions.remove(view)
        if view === region { clear() }
    }

    /// "Ask about this": the passage joins the batch and the selection goes.
    func askAboutSelection() {
        guard let text = selection?.text else { return }
        if let interaction { (quotedView, quotedMark) = (interaction, interactionMark) }
        clear()
        quote?.onQuote(text)
    }

    func selectionChanged(in textView: NSTextView?) {
        // Only a read-only text view in the feed's own window — a run of an
        // answer's prose or its table, or the field editor of a selectable SwiftUI
        // `Text`: the composer and every field the owner types in are
        // editable, and a selection in another window never touches the
        // feed's.
        guard let textView, let window = anchor?.window, textView.window === window else { return }
        // The owner moved to a field they type in (the composer, a search
        // field): the answer's selection is gone.
        guard textView.isFieldEditor || textView is MarkdownRunTextView, !textView.isEditable else {
            clear()
            return
        }
        editor = textView
        interaction = nil
        locateRegion()
    }

    /// A mouse or key went up in `window` (`locationInWindow` nil for a
    /// key): a selection in a selectable SwiftUI `Text` that no text view
    /// backs (macOS 27) is read from the first responder. A text view's
    /// selection comes through its notification instead.
    func selectionEnded(in window: NSWindow?, at locationInWindow: CGPoint?) {
        guard let window, window === anchor?.window, !(window.firstResponder is NSTextView) else { return }
        guard let view = window.firstResponder as? NSView, view.accessibilityRole() == .staticText,
              let text = view.accessibilitySelectedText(), !text.isEmpty else {
            quotedView = nil
            if interaction != nil { clear() }
            return
        }
        let mark = InteractionMark(text: text, range: view.accessibilitySelectedTextRange())
        if view === quotedView, mark == quotedMark { return }
        quotedView = nil
        // The same selection (a ⌘C, a click on the scroller or blank
        // space): the chip stays by the point it was measured at.
        if view === interaction, mark == interactionMark {
            refresh()
            return
        }
        editor = nil
        interaction = view
        interactionMark = mark
        interactionBox = Self.interactionBox(in: view, at: locationInWindow.map { view.convert($0, from: nil) })
        locateRegion()
    }

    private func locateRegion() {
        region = nil
        stopObservingGeometry()
        guard let rect = currentRect(), let found = regionContaining(rect) else {
            setSelection(nil)
            return
        }
        region = found
        observeGeometry(of: found)
        refresh()
    }

    /// Re-measures the selection inside its region (scroll, reflow, resize).
    private func refresh() {
        guard let anchor, let region, region.window === anchor.window,
              let rect = currentRect(), Self.box(of: region, in: anchor).insetBy(dx: -2, dy: -2).contains(rect),
              rect.intersects(anchor.bounds),
              let text = currentText() else {
            setSelection(nil)
            return
        }
        let origin = SelectionCommentPlacement.origin(selection: rect, container: anchor.bounds.size, button: Self.buttonSize)
        setSelection(Selection(text: text, rect: rect, button: origin.map { CGRect(origin: $0, size: Self.buttonSize) }))
    }

    private func currentText() -> String? {
        if let editor {
            return ChatQuoteReply.selectedText((editor as? MarkdownRunTextView)?.plainText ?? editor.string,
                                               selection: editor.selectedRange())
        }
        guard let interaction, let window = interaction.window, window.firstResponder === interaction,
              let text = interaction.accessibilitySelectedText() else { return nil }
        return ChatQuoteReply.selectedText(text, selection: NSRange(location: 0, length: (text as NSString).length))
    }

    private func currentRect() -> CGRect? {
        guard let anchor else { return nil }
        if let editor { return Self.selectionRect(of: editor, in: anchor) }
        guard let interaction, interaction.window === anchor.window else { return nil }
        // A wide code block scrolled sideways may have moved the selection
        // out of its own viewport.
        let box = interactionBox.intersection(interaction.visibleRect.intersection(interaction.bounds))
        guard !box.isEmpty else { return nil }
        return anchor.convert(box, from: interaction)
    }

    /// Height of the box around the point the mouse went up: about a line.
    static let pointBoxHeight: CGFloat = 16

    /// The macOS 27 view reports no character boxes: the selection's box is
    /// a line-high sliver at the point the mouse went up, kept inside the
    /// view's visible part, or that whole part for a key.
    static func interactionBox(in view: NSView, at point: CGPoint?) -> CGRect {
        let visible = view.visibleRect.intersection(view.bounds)
        guard let point, !visible.isEmpty else { return visible.isEmpty ? view.bounds : visible }
        let height = min(pointBoxHeight, visible.height)
        let x = min(max(point.x, visible.minX), visible.maxX - 1)
        let y = min(max(point.y - height / 2, visible.minY), visible.maxY - height)
        return CGRect(x: x, y: y, width: 1, height: height)
    }

    private func regionContaining(_ rect: CGRect) -> NSView? {
        guard let anchor else { return nil }
        return regions.allObjects.first { view in
            view.window === anchor.window && Self.box(of: view, in: anchor).insetBy(dx: -2, dy: -2).contains(rect)
        }
    }

    private static func box(of view: NSView, in anchor: NSView) -> CGRect {
        anchor.convert(view.bounds, from: view)
    }

    private func clear() {
        editor = nil
        interaction = nil
        interactionMark = nil
        region = nil
        stopObservingGeometry()
        setSelection(nil)
    }

    /// Sets only a change, so an unchanged refresh re-renders nothing.
    private func setSelection(_ new: Selection?) {
        if selection != new { selection = new }
    }

    /// Scrolling the feed (the region's own scroll view), a reflow of the
    /// thread and, on the macOS 27 path, scrolling the code block the
    /// selection is in move the selection on screen.
    private func observeGeometry(of region: NSView) {
        let center = listening.center
        region.postsFrameChangedNotifications = true
        var observers = [
            center.addObserver(forName: NSView.frameDidChangeNotification, object: region, queue: nil) { [weak self] _ in
                MainActor.assumeIsolated { self?.refresh() }
            }
        ]
        var clips = [region.enclosingScrollView?.contentView].compactMap { $0 }
        if let inner = interaction?.enclosingScrollView?.contentView, !clips.contains(where: { $0 === inner }) {
            clips.append(inner)
        }
        for clip in clips {
            clip.postsBoundsChangedNotifications = true
            observers.append(center.addObserver(forName: NSView.boundsDidChangeNotification, object: clip, queue: nil) { [weak self] _ in
                MainActor.assumeIsolated { self?.refresh() }
            })
        }
        geometryObservers = observers
    }

    private func stopObservingGeometry() {
        geometryObservers.forEach(listening.center.removeObserver)
        geometryObservers = []
    }

    /// The selection's box in `anchor`'s coordinates: the union of every
    /// line it covers. `firstRect` works on either text system, so SwiftUI's
    /// field editor is never switched to TextKit 1 by reading it.
    static func selectionRect(of editor: NSTextView, in anchor: NSView) -> CGRect? {
        let range = editor.selectedRange()
        guard range.length > 0, let window = anchor.window, editor.window === window else { return nil }
        var onScreen = CGRect.null
        var location = range.location
        while location < NSMaxRange(range) {
            var line = NSRange(location: 0, length: 0)
            let rect = editor.firstRect(forCharacterRange: NSRange(location: location, length: NSMaxRange(range) - location),
                                        actualRange: &line)
            if !rect.isEmpty { onScreen = onScreen.union(rect) }
            guard line.length > 0, NSMaxRange(line) > location else { break }
            location = NSMaxRange(line)
        }
        guard !onScreen.isNull, !onScreen.isEmpty else { return nil }
        return anchor.convert(window.convertFromScreen(onScreen), from: nil)
    }

    /// The chip takes its click here, before the window sees it: a click
    /// the window handled would end the text field's editing first, and the
    /// chip would vanish under the pointer before its button fired. The
    /// geometry is measured again first, so a stale box never takes a
    /// click; a click in another window, or off the chip, is left alone.
    func handleMouseDown(in window: NSWindow?, at locationInWindow: CGPoint) -> Bool {
        guard selection != nil, let anchor, let window, window === anchor.window else { return false }
        refresh()
        guard let button = selection?.button, button.contains(anchor.convert(locationInWindow, from: nil)) else {
            return false
        }
        askAboutSelection()
        return true
    }
}

/// The feed's selection overlay: an invisible anchor over the visible area
/// and the floating "Ask about this" chip next to the selection. Reads the
/// tracker alone, so a selection change re-renders no row.
public struct ChatSelectionQuoteOverlay: View {
    let tracker: ChatSelectionQuoteTracker
    let quote: ChatFeedSelectionQuote

    public init(tracker: ChatSelectionQuoteTracker, quote: ChatFeedSelectionQuote) {
        self.tracker = tracker
        self.quote = quote
    }

    public var body: some View {
        ZStack(alignment: .topLeading) {
            ChatSelectionAnchor(tracker: tracker, quote: quote).allowsHitTesting(false)
            if let button = tracker.selection?.button {
                // A mouse click reaches the tracker first
                // (`handleMouseDown`); the button's own action is a fallback.
                Button { tracker.askAboutSelection() } label: {
                    Label(ChatMessageMenuItem.askLabel, systemImage: "text.quote")
                        .font(.callout)
                        .lineLimit(1)
                        .frame(width: button.width, height: button.height)
                }
                .buttonStyle(FloatingCommentButtonStyle())
                .help("Quote the selection in your reply")
                .padding(.leading, button.minX)
                .padding(.top, button.minY)
            }
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
    }
}

/// A flipped, invisible view over the feed's visible area: the coordinates
/// the tracker measures the selection in, and its window. The tracker
/// listens while it is on screen.
private struct ChatSelectionAnchor: NSViewRepresentable {
    let tracker: ChatSelectionQuoteTracker
    let quote: ChatFeedSelectionQuote

    final class AnchorView: NSView {
        override var isFlipped: Bool { true }
        override func hitTest(_ point: NSPoint) -> NSView? { nil }
    }

    func makeCoordinator() -> ChatSelectionQuoteTracker { tracker }

    func makeNSView(context: Context) -> AnchorView {
        let view = AnchorView()
        tracker.quote = quote
        tracker.attach(to: view)
        return view
    }

    func updateNSView(_ view: AnchorView, context: Context) {
        tracker.quote = quote
    }

    static func dismantleNSView(_ view: AnchorView, coordinator: ChatSelectionQuoteTracker) {
        coordinator.detach(from: view)
    }
}

/// An invisible view behind a finished answer's body: the region a
/// selection must lie in to be quotable. No layout, no drawing, no hits.
public struct ChatAnswerRegionMarker: NSViewRepresentable {
    let tracker: ChatSelectionQuoteTracker

    public init(tracker: ChatSelectionQuoteTracker) {
        self.tracker = tracker
    }

    public final class RegionView: NSView {
        override public func hitTest(_ point: NSPoint) -> NSView? { nil }
    }

    public func makeCoordinator() -> ChatSelectionQuoteTracker { tracker }

    public func makeNSView(context: Context) -> RegionView {
        let view = RegionView()
        tracker.addRegion(view)
        return view
    }

    public func updateNSView(_ view: RegionView, context: Context) {}

    public static func dismantleNSView(_ view: RegionView, coordinator: ChatSelectionQuoteTracker) {
        coordinator.removeRegion(view)
    }
}

private struct ChatAnswerRegionsKey: EnvironmentKey {
    static let defaultValue: ChatSelectionQuoteTracker? = nil
}

extension EnvironmentValues {
    /// The feed's selection tracker, for finished answers to mark their
    /// body; nil in a feed without "Ask about this" (embedded chats).
    public var chatAnswerRegions: ChatSelectionQuoteTracker? {
        get { self[ChatAnswerRegionsKey.self] }
        set { self[ChatAnswerRegionsKey.self] = newValue }
    }
}
#endif
