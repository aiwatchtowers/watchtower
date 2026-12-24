import AppKit
import SwiftUI
@testable import WatchtowerDesktop
import XCTest

/// Which first responder macOS dictation can type into, and where its mic
/// stands. The views are real and sit in a window that is never ordered in.
@MainActor
final class DictationTargetTests: XCTestCase {
    private var window: NSWindow?

    override func tearDown() async throws {
        window?.contentView = nil
        window?.close()
        window = nil
        try await super.tearDown()
    }

    func testTextFieldResolvesToItsFieldNotTheFieldEditor() throws {
        let field = try focus(NSTextField.self, in: TextField("Title", text: .constant("milk")))
        let target = try XCTUnwrap(resolveFocused())
        XCTAssertTrue(target.anchor === field, "the anchor is the field")
        XCTAssertTrue(target.view === field.currentEditor(), "the view is its field editor")
        XCTAssertEqual(target.length(), 4)
    }

    func testVerticalTextFieldResolves() throws {
        let hosted = host(TextField("Title", text: .constant("milk"), axis: .vertical))
        let responder = try XCTUnwrap(
            Self.first(NSTextField.self, in: hosted) ?? Self.first(NSTextView.self, in: hosted)
        )
        XCTAssertTrue(try XCTUnwrap(window).makeFirstResponder(responder))
        XCTAssertNotNil(resolveFocused())
    }

    func testTextEditorResolvesToItsScrollView() throws {
        let editor = try focus(NSTextView.self, in: TextEditor(text: .constant("a 👍")))
        let target = try XCTUnwrap(resolveFocused())
        XCTAssertTrue(target.view === editor)
        XCTAssertTrue(target.anchor is NSScrollView)
        XCTAssertTrue(target.anchor === editor.enclosingScrollView)
        XCTAssertEqual(target.length(), 4, "UTF-16 units")
    }

    func testSecureFieldNeverResolves() throws {
        let field = try focus(NSSecureTextField.self, in: SecureField("Token", text: .constant("secret")))
        XCTAssertNotNil(field.currentEditor(), "the field is being edited")
        XCTAssertNil(resolveFocused())
    }

    func testTheRecoveryPhraseFieldNeverResolves() throws {
        let field = RecoveryPhraseTextField(frame: NSRect(x: 0, y: 0, width: 300, height: 24))
        try focus(field)
        XCTAssertTrue(window?.firstResponder === field.phraseEditor, "it edits with its own editor")
        XCTAssertNil(resolveFocused())
    }

    func testReadOnlyTextNeverResolves() throws {
        let text = NSTextView(frame: NSRect(x: 0, y: 0, width: 300, height: 60))
        text.isEditable = false
        text.isSelectable = true
        try focus(text)
        XCTAssertTrue(window?.firstResponder === text)
        XCTAssertNil(resolveFocused())
    }

    func testSearchFieldResolves() throws {
        let field = NSSearchField(frame: NSRect(x: 0, y: 0, width: 300, height: 24))
        try focus(field)
        let target = try XCTUnwrap(resolveFocused())
        XCTAssertTrue(target.anchor is NSSearchField)
        XCTAssertTrue(target.anchor === field)
    }

    func testAButtonNeverResolves() {
        XCTAssertNil(DictationTarget.resolve(NSButton(title: "Save", target: nil, action: nil)))
        XCTAssertNil(DictationTarget.resolve(nil))
    }

    /// Two fields of one window share its field editor: the same view, another target.
    func testTwoFieldsOfAWindowAreNotTheSameTarget() throws {
        let first = NSTextField(frame: NSRect(x: 0, y: 0, width: 300, height: 24))
        let second = NSTextField(frame: NSRect(x: 0, y: 30, width: 300, height: 24))
        let content = NSView(frame: NSRect(x: 0, y: 0, width: 320, height: 90))
        content.addSubview(first)
        content.addSubview(second)
        let window = makeWindow(content)
        XCTAssertTrue(window.makeFirstResponder(first))
        let one = try XCTUnwrap(resolveFocused())
        XCTAssertTrue(one.isSame(as: resolveFocused()))
        XCTAssertTrue(window.makeFirstResponder(second))
        let two = try XCTUnwrap(resolveFocused())
        XCTAssertTrue(one.view === two.view, "the shared field editor")
        XCTAssertFalse(one.isSame(as: two))
        XCTAssertFalse(one.isSame(as: nil))
    }

    // MARK: - Hosting

    private func resolveFocused() -> DictationTarget? {
        DictationTarget.resolve(window?.firstResponder)
    }

    @discardableResult
    private func makeWindow(_ content: NSView) -> NSWindow {
        let window = NSWindow(
            contentRect: NSRect(x: 0, y: 0, width: 320, height: 90), styleMask: [.titled], backing: .buffered, defer: true
        )
        window.isReleasedWhenClosed = false
        window.contentView = content
        content.layoutSubtreeIfNeeded()
        self.window = window
        return window
    }

    private func host(_ view: some View) -> NSView {
        let hosted = NSHostingView(rootView: view.frame(width: 300, height: 60))
        makeWindow(hosted)
        return hosted
    }

    private func focus(_ view: NSView) throws {
        let content = NSView(frame: NSRect(x: 0, y: 0, width: 320, height: 90))
        content.addSubview(view)
        XCTAssertTrue(makeWindow(content).makeFirstResponder(view))
    }

    private func focus<V: NSView>(_ type: V.Type, in view: some View) throws -> V {
        let found = try XCTUnwrap(Self.first(type, in: host(view)))
        XCTAssertTrue(try XCTUnwrap(window).makeFirstResponder(found))
        return found
    }

    private static func first<V: NSView>(_ type: V.Type, in view: NSView) -> V? {
        if let match = view as? V { return match }
        return view.subviews.lazy.compactMap { first(type, in: $0) }.first
    }
}
