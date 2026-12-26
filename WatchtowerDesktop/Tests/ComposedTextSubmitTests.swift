import AppKit
import ChatUI
import SwiftUI
import WatchtowerCore
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerDesktop

/// A phrase still being composed (dictation, an input method) in a plain
/// `TextEditor` goes with the submit pressed in the middle of it. Hosted in a
/// window that is never ordered in.
@MainActor
final class ComposedTextSubmitTests: XCTestCase {
    func testASheetsCreateTakesThePhraseOnce() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let tower = manager.fakeTower
        let vm = IdeasViewModel(dbManager: manager, tower: tower)
        let window = host(IdeaCreateSheet(vm: vm))
        defer { window.close() }
        let content = try XCTUnwrap(window.contentView)
        let title: NSTextField = try XCTUnwrap(first(in: content) { $0.isEditable })
        XCTAssertTrue(window.makeFirstResponder(title))
        (title.currentEditor() as? NSTextView)?.insertText("One", replacementRange: NSRange(location: NSNotFound, length: 0))
        settle(content)

        try compose("the phrase", in: window)
        try press("Create", in: window, times: 2)

        let sent = await settles { !tower.calls(.ideasCreate).isEmpty && !vm.presses.isBusy(IdeasViewModel.createRow) }
        XCTAssertTrue(sent)
        XCTAssertEqual(tower.calls(.ideasCreate).map { $0.params["essence"] as? String }, ["the phrase"])
    }

    func testAnInlineCommentsSaveTakesThePhrase() async throws {
        let harness = try ReviewModelHarness()
        defer { TestDatabase.cleanup(path: harness.path) }
        harness.baseScript()
        harness.cli.script(["file": fileJSON(old: "one\n", new: "one\ntwo\n")])
        await harness.model.open()
        await harness.model.select("a.go")
        try await harness.model.addComment(path: "a.go", side: "new", startLine: 2, endLine: 2, body: "why")
        let window = host(ReviewCommentListView(model: harness.model, path: "a.go"))
        defer { window.close() }
        let content = try XCTUnwrap(window.contentView)
        // Save is there once the text differs from the stored one.
        try editor(in: window).insertText(" not", replacementRange: NSRange(location: 3, length: 0))
        settle(content)

        try compose(" two?", in: window)
        try press("Save", in: window)

        let saved = await settles { harness.model.comments.first?.body != "why" }
        XCTAssertTrue(saved)
        XCTAssertEqual(harness.model.comments.first?.body, "why not two?")

        // Two presses before the next loop turn submit once, with no busy flag in the view.
        try compose(" three", in: window)
        var submits = 0
        ComposedText.commit { submits += 1 }
        ComposedText.commit { submits += 1 }
        // An async test runs as a main-queue block, so only a suspension lets the queue go on.
        let submitted = await settles { submits > 0 }
        XCTAssertTrue(submitted)
        let submittedTwice = await settles(turns: 20) { submits > 1 }
        XCTAssertFalse(submittedTwice)
        ComposedText.commit { submits += 1 }
        XCTAssertEqual(submits, 2, "with nothing composed a press works at once again")
    }

    /// Marked text in the focused field, and only while it is marked: ordinary text there is in the binding already.
    func testIsComposingFollowsMarkedText() throws {
        let window = host(PlainEditor())
        defer { window.close() }
        XCTAssertFalse(ComposedText.isComposing)
        try compose("the phrase", in: window)
        XCTAssertTrue(ComposedText.isComposing)
        ComposedText.commit()
        XCTAssertFalse(ComposedText.isComposing)
        XCTAssertEqual(try editor(in: window).string, "the phrase", "the text stays, and it is no longer composed")
    }

    private struct PlainEditor: View {
        @State private var text = ""
        var body: some View { TextEditor(text: $text) }
    }

    // MARK: - Harness

    private func host(_ view: some View) -> NSWindow {
        let hosting = NSHostingView(rootView: view)
        hosting.frame = NSRect(x: 0, y: 0, width: 480, height: 440)
        let window = NSWindow(contentRect: hosting.frame, styleMask: [.titled], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.contentView = hosting
        settle(hosting)
        return window
    }

    private func settle(_ view: NSView) {
        view.layoutSubtreeIfNeeded()
        RunLoop.main.run(until: Date().addingTimeInterval(0.05))
        view.layoutSubtreeIfNeeded()
    }

    private func first<V: NSView>(in view: NSView, where matches: @escaping (V) -> Bool) -> V? {
        if let found = view as? V, matches(found) { return found }
        return view.subviews.lazy.compactMap { self.first(in: $0, where: matches) }.first
    }

    private func editor(in window: NSWindow) throws -> NSTextView {
        try XCTUnwrap(first(in: XCTUnwrap(window.contentView)) { $0.isEditable && !$0.isFieldEditor })
    }

    private func compose(_ phrase: String, in window: NSWindow) throws {
        let editor = try editor(in: window)
        XCTAssertTrue(window.makeFirstResponder(editor))
        editor.setSelectedRange(NSRange(location: editor.string.utf16.count, length: 0))
        editor.setMarkedText(phrase, selectedRange: NSRange(location: phrase.utf16.count, length: 0),
                             replacementRange: NSRange(location: NSNotFound, length: 0))
        XCTAssertTrue(editor.hasMarkedText())
    }

    /// Presses the hosted button itself, through accessibility: a
    /// `ViewInspector` tap does not hold the field's changes back as a real
    /// button's action does. Several presses come before the next loop turn.
    private func press(_ label: String, in window: NSWindow, times: Int = 1) throws {
        func assistiveClient(_ isOn: Bool) {
            (NSApplication.shared as AnyObject).accessibilitySetValue?(
                isOn, forAttribute: NSAccessibility.Attribute(rawValue: "AXEnhancedUserInterface"))
        }
        func find(_ element: AnyObject) -> AnyObject? {
            if element.accessibilityRole?() == .button, element.accessibilityLabel?() == label { return element }
            return (element.accessibilityChildren?() ?? []).lazy.compactMap { find($0 as AnyObject) }.first
        }
        assistiveClient(true)
        defer { assistiveClient(false) }
        let content = try XCTUnwrap(window.contentView)
        settle(content)
        let button = try XCTUnwrap(find(content), label)
        for _ in 0..<times { XCTAssertEqual(button.accessibilityPerformPress?(), true) }
        settle(content)
    }
}
