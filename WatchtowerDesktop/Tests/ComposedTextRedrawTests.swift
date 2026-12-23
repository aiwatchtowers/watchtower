import AppKit
import SwiftUI
@testable import WatchtowerDesktop
import XCTest

/// Text macOS is still composing (dictation, an input method) in the editors
/// whose binding does not hold it: a redraw from elsewhere keeps the phrase, a
/// text from outside replaces it. Quick Capture's own are in `QuickCaptureViewModelTests`.
@MainActor
final class ComposedTextRedrawTests: XCTestCase {
    private final class Box {
        var text = "Note "
    }

    private typealias Editor = @MainActor (Binding<String>) -> AnyView

    private static let comment: Editor = { AnyView(CommentTextEditor(text: $0)) }
    private static let target: Editor = { text in
        AnyView(ComposerTextInput(text: text, onSubmit: {}, onSilentSubmit: {}))
    }

    func testARedrawKeepsAPhraseComposedInAComment() throws { try checkARedrawKeepsThePhrase(Self.comment) }
    func testARedrawKeepsAPhraseComposedInANewTarget() throws { try checkARedrawKeepsThePhrase(Self.target) }
    func testTextFromOutsideReplacesAPhraseComposedInAComment() throws { try checkOutsideTextWins(Self.comment) }
    func testTextFromOutsideReplacesAPhraseComposedInANewTarget() throws { try checkOutsideTextWins(Self.target) }

    private func checkARedrawKeepsThePhrase(_ editor: @escaping Editor) throws {
        let box = Box()
        let (window, draw) = host(box, editor)
        defer { window.close() }
        let view = try composing("milk", in: window)
        XCTAssertEqual(box.text, "Note ", "the binding does not hold composed text")

        draw()
        draw()
        XCTAssertEqual(view.string, "Note milk")
        XCTAssertTrue(view.hasMarkedText())

        view.insertText("milk.", replacementRange: NSRange(location: NSNotFound, length: 0))
        XCTAssertEqual(box.text, "Note milk.")
        // The next phrase begins before the redraw of that commit.
        _ = try composing(" Bread", in: window)
        draw()
        XCTAssertEqual(view.string, "Note milk. Bread")
        XCTAssertTrue(view.hasMarkedText())
    }

    /// Both what the field held before the last edit and an empty text win.
    private func checkOutsideTextWins(_ editor: @escaping Editor) throws {
        let box = Box()
        let (window, draw) = host(box, editor)
        defer { window.close() }
        for outside in ["", "Another draft"] {
            let view = try composing("milk", in: window)
            draw()
            XCTAssertTrue(view.hasMarkedText())
            box.text = outside
            draw()
            XCTAssertEqual(view.string, outside)
            XCTAssertFalse(view.hasMarkedText())
            XCTAssertEqual(box.text, outside, "the old phrase does not come back through the delegate")
        }
    }

    /// The editor in a window that is never put on screen, and a redraw that brings no new text of its own.
    private func host(_ box: Box, _ editor: @escaping Editor) -> (NSWindow, () -> Void) {
        let root = { editor(Binding(get: { box.text }, set: { box.text = $0 })) }
        let host = NSHostingView(rootView: root())
        let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 300, height: 120), styleMask: [.titled],
                              backing: .buffered, defer: true)
        window.isReleasedWhenClosed = false
        window.contentView = host
        settle(host)
        return (window, { host.rootView = root(); self.settle(host) })
    }

    private func composing(_ phrase: String, in window: NSWindow) throws -> NSTextView {
        func find(_ view: NSView) -> NSTextView? {
            (view as? NSTextView) ?? view.subviews.lazy.compactMap(find).first
        }
        let view = try XCTUnwrap(window.contentView.flatMap(find))
        XCTAssertTrue(window.makeFirstResponder(view))
        view.setSelectedRange(NSRange(location: view.string.utf16.count, length: 0))
        view.setMarkedText(phrase, selectedRange: NSRange(location: phrase.utf16.count, length: 0),
                           replacementRange: NSRange(location: NSNotFound, length: 0))
        XCTAssertTrue(view.hasMarkedText())
        return view
    }

    /// Runs what is already due; waits for no real time.
    private func settle(_ view: NSView) {
        for _ in 0..<5 {
            view.layoutSubtreeIfNeeded()
            RunLoop.main.run(mode: .default, before: Date())
        }
    }
}
