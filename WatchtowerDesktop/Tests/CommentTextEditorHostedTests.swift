import AppKit
@testable import ChatUI
import SwiftUI
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore

/// `CommentTextEditor` hosted in a window, through AppKit's own chain:
/// undo across text set from outside, and focus reaching `onFocus`.
@MainActor
final class CommentTextEditorHostedTests: XCTestCase {
    private final class Box {
        var text = ""
    }

    private func host(_ box: Box, onFocus: (() -> Void)? = nil) -> (NSWindow, NSHostingView<AnyView>) {
        host(Self.editor(box, onFocus: onFocus))
    }

    private func host(_ root: AnyView) -> (NSWindow, NSHostingView<AnyView>) {
        let host = NSHostingView(rootView: root)
        host.frame = NSRect(x: 0, y: 0, width: 300, height: 120)
        let window = NSWindow(contentRect: host.frame, styleMask: [.titled], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.contentView = host
        host.layoutSubtreeIfNeeded()
        spin()
        return (window, host)
    }

    private static func editor(_ box: Box, onFocus: (() -> Void)?) -> AnyView {
        AnyView(CommentTextEditor(text: Binding(get: { box.text }, set: { box.text = $0 }), onFocus: onFocus))
    }

    private func spin() {
        RunLoop.main.run(until: Date().addingTimeInterval(0.05))
    }

    private struct LayoutNotSettled: Error, CustomStringConvertible {
        let description: String
    }

    /// The field measures its text only after its first layout: the window
    /// shrinks to its least height, then both grow to the text. On a loaded
    /// Mac one `spin()` can end before that, so what depends on the field's
    /// size or place waits here: until it has the height its text needs and
    /// has kept its place for a turn of the run loop. Throws at the limit.
    private func waitForFinalLayout(of host: NSView) throws {
        let text = try XCTUnwrap(textView(in: host))
        let scroll = try XCTUnwrap(text.enclosingScrollView)
        let layout = try XCTUnwrap(text.layoutManager)
        let container = try XCTUnwrap(text.textContainer)
        let limits = CommentTextEditor(text: .constant(""))
        let deadline = Date().addingTimeInterval(10)
        var last: NSRect?
        while true {
            layout.ensureLayout(for: container)
            let content = ceil(layout.usedRect(for: container).height + text.textContainerInset.height * 2)
            let height = min(max(content, limits.minHeight), limits.maxHeight)
            let frame = scroll.convert(scroll.bounds, to: nil)
            if abs(frame.height - height) <= 0.5, frame == last { return }
            guard Date() < deadline else {
                throw LayoutNotSettled(description: "the field's layout did not settle in 10 s: frame \(frame), "
                    + "a turn before \(last ?? frame), its text needs a height of \(height)")
            }
            last = frame
            RunLoop.main.run(mode: .default, before: Date().addingTimeInterval(0.01))
        }
    }

    private func textView(in view: NSView) -> NSTextView? {
        if let text = view as? NSTextView { return text }
        return view.subviews.lazy.compactMap { self.textView(in: $0) }.first
    }

    private func commandReturn(_ window: NSWindow, shift: Bool = false, repeat isARepeat: Bool = false) throws -> NSEvent {
        try XCTUnwrap(NSEvent.keyEvent(with: .keyDown, location: .zero, modifierFlags: shift ? [.command, .shift] : .command,
                                       timestamp: ProcessInfo.processInfo.systemUptime, windowNumber: window.windowNumber,
                                       context: nil, characters: "\r", charactersIgnoringModifiers: "\r", isARepeat: isARepeat,
                                       keyCode: CommentEditorKeys.returnKeyCode))
    }

    /// A keystroke as the keyboard sends it, so it goes through the text
    /// view's own typing (and its undo coalescing).
    private func typed(_ window: NSWindow, _ character: String) throws -> NSEvent {
        try XCTUnwrap(NSEvent.keyEvent(with: .keyDown, location: .zero, modifierFlags: [],
                                       timestamp: ProcessInfo.processInfo.systemUptime, windowNumber: window.windowNumber,
                                       context: nil, characters: character, charactersIgnoringModifiers: character,
                                       isARepeat: false, keyCode: 0))
    }

    /// ⌘↩ takes the text, so macOS stops listening first; the microphone is never on here.
    func testCommandReturnEndsDictation() throws {
        let session = DictationSession.shared
        let saved = session.sendStop
        var stops = 0
        session.sendStop = {
            stops += 1
            return true
        }
        defer {
            NotificationCenter.default.post(name: DictationSession.didEnd, object: nil)
            session.sendStop = saved
        }
        var stopsAtSubmit: Int?
        let (window, hosting) = host(AnyView(CommentTextEditor(text: .constant("Hello")) { stopsAtSubmit = stops }))
        defer { window.close() }
        let text = try XCTUnwrap(textView(in: hosting))
        window.makeFirstResponder(text)
        NotificationCenter.default.post(name: DictationSession.didStart, object: nil)
        XCTAssertTrue(text.performKeyEquivalent(with: try commandReturn(window)))
        XCTAssertEqual(stopsAtSubmit, 1)
        XCTAssertFalse(session.isListening)
    }

    /// The strip on the right, kept for the dictation mic, looks like part
    /// of the field: a click there puts the caret at the end of its line.
    func testAClickInTheMicsStripPutsTheCaretInTheText() throws {
        try WindowServerTestGate.skipIfAbsent()
        func click(_ window: NSWindow, _ host: NSView, onStrip: Bool = false) throws -> NSTextView {
            try waitForFinalLayout(of: host)
            let text = try XCTUnwrap(textView(in: host))
            let scroll = try XCTUnwrap(text.enclosingScrollView)
            let firstLine = NSPoint(x: scroll.bounds.maxX + 16, y: scroll.isFlipped ? 12 : scroll.bounds.maxY - 12)
            let point = scroll.convert(firstLine, to: nil)
            func event(_ type: NSEvent.EventType) throws -> NSEvent {
                try XCTUnwrap(NSEvent.mouseEvent(with: type, location: point, modifierFlags: [],
                                                 timestamp: ProcessInfo.processInfo.systemUptime, windowNumber: window.windowNumber,
                                                 context: nil, eventNumber: 0, clickCount: 1, pressure: 1))
            }
            let hit = try XCTUnwrap(onStrip ? strip(in: host) : host.hitTest(host.superview?.convert(point, from: nil) ?? point))
            let up = try event(.leftMouseUp)
            // The text view's tracking loop ends on this mouse-up.
            NSApp.postEvent(up, atStart: false)
            hit.mouseDown(with: try event(.leftMouseDown))
            while NSApp.nextEvent(matching: .leftMouseUp, until: nil, inMode: .eventTracking, dequeue: true) != nil {}
            return text
        }
        let box = Box()
        box.text = "first\nsecond"
        let (window, hosting) = host(box)
        defer { window.close() }
        let text = try click(window, hosting)
        XCTAssertTrue(window.firstResponder === text)
        XCTAssertEqual(text.selectedRange(), NSRange(location: 5, length: 0))

        let (lockedWindow, lockedHost) = host(AnyView(Self.editor(box, onFocus: nil).disabled(true)))
        defer { lockedWindow.close() }
        let locked = try click(lockedWindow, lockedHost)
        XCTAssertFalse(locked.isEditable)
        XCTAssertFalse(lockedWindow.firstResponder === locked)
        // SwiftUI keeps the click from a disabled strip; the strip refuses it too.
        _ = try click(lockedWindow, lockedHost, onStrip: true)
        XCTAssertFalse(lockedWindow.firstResponder === locked)
    }

    /// The strip shows the text's pointer, and only while the text takes a click.
    func testTheMicsStripShowsTheTextPointer() throws {
        try WindowServerTestGate.skipIfAbsent()
        let before = NSCursor.current
        defer { before.set() }
        for isLocked in [false, true] {
            let (window, hosting) = host(AnyView(Self.editor(Box(), onFocus: nil).disabled(isLocked)))
            defer { window.close() }
            let strip = try XCTUnwrap(strip(in: hosting))
            strip.updateTrackingAreas()
            strip.updateTrackingAreas()
            let areas = strip.trackingAreas.filter { $0.options.contains(.cursorUpdate) }
            XCTAssertEqual(areas.count, 1)
            let event = try XCTUnwrap(NSEvent.enterExitEvent(
                with: .cursorUpdate, location: strip.convert(NSPoint(x: 16, y: 10), to: nil), modifierFlags: [], timestamp: 0,
                windowNumber: window.windowNumber, context: nil, eventNumber: 0, trackingNumber: 0, userData: nil
            ))
            NSCursor.arrow.set()
            strip.cursorUpdate(with: event)
            XCTAssertEqual(NSCursor.current == .iBeam, !isLocked)
        }
    }

    func testTheWheelOverTheMicsStripScrollsTheText() throws {
        try WindowServerTestGate.skipIfAbsent()
        func wheel() throws -> NSEvent {
            let event = CGEvent(scrollWheelEvent2Source: nil, units: .pixel, wheelCount: 1, wheel1: -40, wheel2: 0, wheel3: 0)
            return try XCTUnwrap(NSEvent(cgEvent: XCTUnwrap(event)))
        }
        let box = Box()
        box.text = String(repeating: "line\n", count: 40)
        let (window, hosting) = host(box)
        defer { window.close() }
        let scroll = try XCTUnwrap(textView(in: hosting)?.enclosingScrollView)
        try waitForFinalLayout(of: hosting)
        try XCTUnwrap(strip(in: hosting)).scrollWheel(with: wheel())
        spin()
        XCTAssertEqual(scroll.contentView.bounds.minY, 40)

        // A text with nothing to scroll treats the wheel as it does over the text.
        box.text = "short"
        let (shortWindow, shortHost) = host(box)
        defer { shortWindow.close() }
        try waitForFinalLayout(of: shortHost)
        let short = try XCTUnwrap(textView(in: shortHost)?.enclosingScrollView)
        let page = WheelRecorder()
        short.superview?.nextResponder = page
        try XCTUnwrap(short.documentView).scrollWheel(with: wheel())
        spin()
        let (wheels, top) = (page.wheels, short.contentView.bounds.minY)
        page.wheels = 0
        try XCTUnwrap(strip(in: shortHost)).scrollWheel(with: wheel())
        spin()
        XCTAssertEqual(page.wheels, wheels)
        XCTAssertEqual(short.contentView.bounds.minY, top)
    }

    private final class WheelRecorder: NSResponder {
        var wheels = 0
        override func scrollWheel(with event: NSEvent) { wheels += 1 }
    }

    /// The strip kept for the mic: the view right of the scrolled text.
    private func strip(in host: NSView) -> NSView? {
        guard let scroll = textView(in: host)?.enclosingScrollView else { return nil }
        return scroll.superview?.subviews.first { $0.frame.minX >= scroll.frame.maxX }
    }

    /// ⌘⇧↩ goes to `onShiftSubmit` when it is set (an ask's Request
    /// changes), ⌘↩ to `onSubmit`; without it ⌘⇧↩ is ⌘↩.
    func testCommandShiftReturnRunsOnShiftSubmit() throws {
        var sent: [String] = []
        let (window, hosting) = host(AnyView(CommentTextEditor(text: .constant(""), onSubmit: { sent.append("submit") },
                                                               onShiftSubmit: { sent.append("shift") })))
        defer { window.close() }
        let field = try XCTUnwrap(textView(in: hosting))
        XCTAssertTrue(window.makeFirstResponder(field))
        XCTAssertTrue(field.performKeyEquivalent(with: try commandReturn(window)))
        XCTAssertTrue(field.performKeyEquivalent(with: try commandReturn(window, shift: true)))
        XCTAssertEqual(sent, ["submit", "shift"])

        // Labelled: a trailing closure would be `onFocus`.
        // swiftlint:disable:next trailing_closure
        let (plainWindow, plainHost) = host(AnyView(CommentTextEditor(text: .constant(""), onSubmit: { sent.append("plain") })))
        defer { plainWindow.close() }
        let plain = try XCTUnwrap(textView(in: plainHost))
        XCTAssertTrue(plainWindow.makeFirstResponder(plain))
        XCTAssertTrue(plain.performKeyEquivalent(with: try commandReturn(plainWindow, shift: true)))
        XCTAssertEqual(sent.last, "plain")
    }

    /// A held ⌘↩/⌘⇧↩ sends once: its auto-repeat is taken and dropped,
    /// never sent again nor typed as a new line.
    func testAHeldKeysRepeatSendsNothing() throws {
        var sent: [String] = []
        let (window, hosting) = host(AnyView(CommentTextEditor(text: .constant(""), onSubmit: { sent.append("submit") },
                                                               onShiftSubmit: { sent.append("shift") })))
        defer { window.close() }
        let field = try XCTUnwrap(textView(in: hosting))
        XCTAssertTrue(window.makeFirstResponder(field))
        XCTAssertTrue(field.performKeyEquivalent(with: try commandReturn(window, repeat: true)))
        XCTAssertTrue(field.performKeyEquivalent(with: try commandReturn(window, shift: true, repeat: true)))
        field.keyDown(with: try commandReturn(window, repeat: true))
        XCTAssertEqual(sent, [])
        XCTAssertEqual(field.string, "")
        XCTAssertTrue(field.performKeyEquivalent(with: try commandReturn(window)))
        XCTAssertEqual(sent, ["submit"])
    }

    /// A field whose text is kept as typed (a margin comment): ⌘↩ leaves
    /// it, in its own window — not merely the key one.
    func testCommandReturnLeavesAFieldKeptAsTyped() throws {
        let box = Box()
        let (window, host) = host(AnyView(CommentTextEditor(text: Binding(get: { box.text }, set: { box.text = $0 }),
                                                            leavesOnSubmit: true)))
        defer { window.close() }
        let textView = try XCTUnwrap(textView(in: host))
        XCTAssertTrue(window.makeFirstResponder(textView))
        textView.insertText("kept", replacementRange: textView.selectedRange())

        XCTAssertTrue(textView.performKeyEquivalent(with: try commandReturn(window)))

        XCTAssertFalse(window.firstResponder === textView, "the field is left")
        XCTAssertEqual(box.text, "kept")
        XCTAssertEqual(textView.string, "kept", "no new line typed")
    }

    /// Paging to another ask swaps the draft under the same field: ⌘Z
    /// must not bring the previous ask's text back.
    func testTextSetFromOutsideIsNotUndoable() throws {
        let box = Box()
        let (window, host) = host(box)
        defer { window.close() }
        let textView = try XCTUnwrap(textView(in: host))
        XCTAssertTrue(window.makeFirstResponder(textView))
        textView.insertText("ask A's note", replacementRange: textView.selectedRange())
        XCTAssertEqual(box.text, "ask A's note")
        XCTAssertEqual(textView.undoManager?.canUndo, true, "typing is undoable")

        box.text = "ask B's note"
        host.rootView = Self.editor(box, onFocus: nil)
        host.layoutSubtreeIfNeeded()
        spin()
        XCTAssertEqual(textView.string, "ask B's note")
        XCTAssertEqual(textView.undoManager?.canUndo, false, "nothing of ask A is left to undo")
    }

    /// Typing after text set from outside is undoable again, and ⌘Z goes
    /// back to that text — not to an older draft.
    func testTypingAfterTextSetFromOutsideIsUndoable() throws {
        let box = Box()
        let (window, host) = host(box)
        defer { window.close() }
        let textView = try XCTUnwrap(textView(in: host))
        XCTAssertTrue(window.makeFirstResponder(textView))
        for character in "note A" { textView.keyDown(with: try typed(window, String(character))) }
        XCTAssertEqual(box.text, "note A")

        box.text = "ask B's note"
        host.rootView = Self.editor(box, onFocus: nil)
        host.layoutSubtreeIfNeeded()
        spin()
        textView.keyDown(with: try typed(window, "!"))
        XCTAssertEqual(textView.string, "ask B's note!")
        let undo = try XCTUnwrap(textView.undoManager)
        XCTAssertTrue(undo.canUndo, "the keystroke after the swap is its own undo step")

        undo.undo()
        XCTAssertEqual(textView.string, "ask B's note")
        XCTAssertEqual(box.text, "ask B's note")
    }

    func testTakingTheKeyboardRunsOnFocus() throws {
        var focused = 0
        let (window, host) = host(Box()) { focused += 1 }
        defer { window.close() }
        XCTAssertTrue(window.makeFirstResponder(try XCTUnwrap(textView(in: host))))
        spin()
        XCTAssertEqual(focused, 1)
    }

    /// A click into the field that already has the keyboard (its card made
    /// inactive by a click elsewhere that took no focus) runs it again.
    func testAClickWhileFocusedRunsOnFocus() throws {
        var focused = 0
        let (window, host) = host(Box()) { focused += 1 }
        defer { window.close() }
        let textView = try XCTUnwrap(textView(in: host))
        XCTAssertTrue(window.makeFirstResponder(textView))
        spin()
        let point = textView.convert(NSPoint(x: 10, y: 10), to: nil)
        func click(_ type: NSEvent.EventType) -> NSEvent? {
            NSEvent.mouseEvent(with: type, location: point, modifierFlags: [], timestamp: ProcessInfo.processInfo.systemUptime,
                               windowNumber: window.windowNumber, context: nil, eventNumber: 0, clickCount: 1, pressure: 1)
        }
        let down = try XCTUnwrap(click(.leftMouseDown))
        // The text view's tracking loop ends on this mouse-up.
        NSApp.postEvent(try XCTUnwrap(click(.leftMouseUp)), atStart: false)
        textView.mouseDown(with: down)
        spin()
        XCTAssertEqual(focused, 2, "taking the keyboard, then the click")
    }
}
