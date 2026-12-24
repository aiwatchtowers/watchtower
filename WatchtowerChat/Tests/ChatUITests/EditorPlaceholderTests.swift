#if os(macOS)
import AppKit
import SwiftUI
import XCTest
@testable import ChatUI

/// The placeholder over an editor whose binding does not hold text macOS is still composing (dictation, an input
/// method): it hides with the phrase's first word, not with the binding. The windows are never put on screen.
@MainActor
final class EditorPlaceholderTests: XCTestCase {
    private final class Box {
        var text = ""
    }

    private typealias Editor = @MainActor (Binding<String>) -> AnyView

    private static let editors: [(String, Editor)] = [
        ("TextEditor", { AnyView(withPlaceholder(TextEditor(text: $0), $0.wrappedValue)) }),
        ("TextField", { AnyView(withPlaceholder(TextField("", text: $0), $0.wrappedValue)) }),
        ("composer", { text in
            AnyView(withPlaceholder(ExpandingTextInput(text: text, height: .constant(40)) {}, text.wrappedValue))
        })
    ]

    func testAComposedPhraseHidesThePlaceholderAndItsCancelBringsItBack() throws {
        for (name, editor) in Self.editors {
            let box = Box()
            let (window, _) = host(box, editor)
            defer { window.close() }
            XCTAssertTrue(try showsPlaceholder(window), name)
            let view = try focusedEditor(in: window)

            mark("milk", in: view, window)
            XCTAssertEqual(box.text, "", "\(name): the binding does not hold the phrase")
            XCTAssertFalse(try showsPlaceholder(window), "\(name): the phrase is in the field")

            mark("", in: view, window)
            XCTAssertEqual(view.string, "")
            XCTAssertTrue(try showsPlaceholder(window), "\(name): the phrase was cancelled")
        }
    }

    func testTheFocusAloneKeepsThePlaceholder() throws {
        let (window, _) = host(Box(), Self.editors[0].1)
        defer { window.close() }
        _ = try focusedEditor(in: window)
        settle(window)
        XCTAssertTrue(try showsPlaceholder(window))
    }

    /// The composer serves several drafts, and a send empties it.
    func testAnEmptyTextFromOutsideBringsThePlaceholderBack() throws {
        let box = Box()
        let (window, draw) = host(box, Self.editors[2].1)
        defer { window.close() }
        let view = try focusedEditor(in: window)
        mark("milk", in: view, window)
        view.insertText("milk", replacementRange: NSRange(location: NSNotFound, length: 0))
        draw()
        XCTAssertEqual(box.text, "milk")
        XCTAssertFalse(try showsPlaceholder(window))
        box.text = ""
        draw()
        XCTAssertEqual(view.string, "")
        XCTAssertTrue(try showsPlaceholder(window))
    }

    func testAPhraseInAnotherFieldKeepsThePlaceholder() throws {
        let box = Box()
        let (window, _) = host(box) { text in
            AnyView(VStack(spacing: 20) {
                TextEditor(text: .constant("")).frame(height: 60)
                Self.withPlaceholder(TextEditor(text: text), text.wrappedValue).frame(height: 60)
            })
        }
        defer { window.close() }
        // The first editor from the top has no placeholder.
        let top = try XCTUnwrap(textViews(in: window).max { $0.convert($0.bounds, to: nil).midY < $1.convert($1.bounds, to: nil).midY })
        mark("milk", in: top, window)
        XCTAssertEqual(top.string, "milk")
        XCTAssertTrue(try showsPlaceholder(window))
    }

    // MARK: - Helpers

    /// A red bar stands for the placeholder's text, so a picture tells whether it shows.
    private static func withPlaceholder(_ editor: some View, _ text: String) -> some View {
        editor.overlay(alignment: .topLeading) {
            EditorPlaceholder(isEmpty: text.isEmpty) { Color(red: 1, green: 0, blue: 0).frame(width: 60, height: 12) }
        }
    }

    private func host(_ box: Box, _ editor: @escaping Editor) -> (NSWindow, () -> Void) {
        let root = {
            let text = Binding(get: { box.text }, set: { box.text = $0 })
            return editor(text)
        }
        let host = NSHostingView(rootView: root())
        let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 300, height: 200), styleMask: [.titled],
                              backing: .buffered, defer: true)
        window.isReleasedWhenClosed = false
        window.contentView = host
        settle(window)
        return (window, { host.rootView = root(); self.settle(window) })
    }

    private func textViews(in window: NSWindow) -> [NSTextView] {
        func all(_ view: NSView) -> [NSTextView] { ((view as? NSTextView).map { [$0] } ?? []) + view.subviews.flatMap(all) }
        return window.contentView.map(all) ?? []
    }

    /// The text view that takes the keys: a `TextField`'s is the window's field editor, there only with the focus.
    private func focusedEditor(in window: NSWindow) throws -> NSTextView {
        func field(_ view: NSView) -> NSTextField? {
            (view as? NSTextField).flatMap { $0.isEditable ? $0 : nil } ?? view.subviews.lazy.compactMap(field).first
        }
        let view: NSView = try XCTUnwrap(textViews(in: window).first ?? window.contentView.flatMap(field))
        XCTAssertTrue(window.makeFirstResponder(view))
        settle(window)
        return try XCTUnwrap(window.firstResponder as? NSTextView)
    }

    private func mark(_ phrase: String, in view: NSTextView, _ window: NSWindow) {
        if window.firstResponder !== view { XCTAssertTrue(window.makeFirstResponder(view)) }
        view.setMarkedText(phrase, selectedRange: NSRange(location: phrase.utf16.count, length: 0),
                           replacementRange: NSRange(location: NSNotFound, length: 0))
        settle(window)
    }

    private func showsPlaceholder(_ window: NSWindow) throws -> Bool {
        let view = try XCTUnwrap(window.contentView)
        let image = try XCTUnwrap(view.bitmapImageRepForCachingDisplay(in: view.bounds))
        view.cacheDisplay(in: view.bounds, to: image)
        for x in stride(from: 0, to: image.pixelsWide, by: 4) {
            for y in stride(from: 0, to: image.pixelsHigh, by: 4) {
                guard let color = image.colorAt(x: x, y: y)?.usingColorSpace(.sRGB) else { continue }
                if color.redComponent > 0.8, color.greenComponent < 0.3, color.blueComponent < 0.3 { return true }
            }
        }
        return false
    }

    /// Runs what is already due; waits for no real time.
    private func settle(_ window: NSWindow) {
        for _ in 0..<5 {
            window.contentView?.layoutSubtreeIfNeeded()
            RunLoop.main.run(mode: .default, before: Date())
        }
    }
}
#endif
