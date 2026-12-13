import AppKit
import ChatWire
import SwiftUI
import XCTest
@testable import ChatUI
@testable import WatchtowerDesktop
import WatchtowerChatText

/// `ChatComposerField` hosted in a window that is never put on screen (#2833): outside writes to the binding land
/// on the text view's undo stack, the chips reach the cache and come back on a rebuild, and the picker sees the
/// expanded text through the real text view.
@MainActor
final class ComposerChipHostedTests: XCTestCase {
    private final class Box {
        var text = ""
        var picked: [(ComposerPickerKey, String, Int)] = []
        var pastedFiles: [(Data, String)] = []
    }

    static let longText = (1...20).map { "line \($0)" }.joined(separator: "\n")
    static let longLabel = "[Pasted text #1 +20 lines]"

    private var pasteboard: NSPasteboard!
    private var key = ""

    override func setUp() {
        super.setUp()
        pasteboard = NSPasteboard(name: NSPasteboard.Name("wt-test-\(UUID().uuidString)"))
        pasteboard.clearContents()
        key = "test.\(UUID().uuidString)"
    }

    override func tearDown() {
        pasteboard.releaseGlobally()
        ComposerChipsCache.shared.remove(key)
        super.tearDown()
    }

    private func field(_ box: Box, picker: Bool = false, files: Bool = false) -> AnyView {
        AnyView(ChatComposerField(
            text: Binding(get: { box.text }, set: { box.text = $0 }),
            isStreaming: false,
            config: ChatComposerFieldConfig(placeholder: "Message", chipsKey: key),
            onSend: {},
            onPasteData: files ? { data, name in
                box.pastedFiles.append((data, name))
                return true
            } : nil,
            onPickerKey: picker ? { key, text, cursor in
                box.picked.append((key, text, cursor))
                return ComposerKeyResult(consumed: true, edit: ComposerEdit(text: text + "lice ", cursor: cursor + 5))
            } : nil
        ).macComposerStyle())
    }

    private func host(_ root: AnyView) -> (NSWindow, NSHostingView<AnyView>) {
        let host = NSHostingView(rootView: root)
        host.frame = NSRect(x: 0, y: 0, width: 480, height: 160)
        let window = NSWindow(contentRect: host.frame, styleMask: [.titled], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.contentView = host
        host.layoutSubtreeIfNeeded()
        spin()
        return (window, host)
    }

    private func spin() {
        RunLoop.main.run(until: Date().addingTimeInterval(0.05))
    }

    private func refresh(_ host: NSHostingView<AnyView>, _ root: AnyView) {
        host.rootView = root
        host.layoutSubtreeIfNeeded()
        spin()
    }

    private func textView(in view: NSView) -> PastingTextView? {
        if let text = view as? PastingTextView { return text }
        return view.subviews.lazy.compactMap { self.textView(in: $0) }.first
    }

    private func pasteLong(into textView: PastingTextView) {
        textView.pasteboard = pasteboard
        pasteboard.clearContents()
        pasteboard.setString(Self.longText, forType: .string)
        textView.paste(nil)
        spin()
    }

    func testPasteWritesTheExpandedTextAndCachesTheChip() throws {
        let box = Box()
        let (window, host) = host(field(box))
        defer { window.close() }
        let textView = try XCTUnwrap(textView(in: host))
        pasteLong(into: textView)
        XCTAssertEqual(textView.string, Self.longLabel)
        XCTAssertEqual(box.text, Self.longText, "the binding holds the expanded text")
        XCTAssertEqual(ComposerChipsCache.shared.chips(for: key)?.payloads[1], .text(Self.longText))
    }

    func testEmbeddedComposerKeepsChipsAcrossRebuild() throws {
        let box = Box()
        let (window, host) = host(field(box))
        let textView = try XCTUnwrap(textView(in: host))
        pasteLong(into: textView)
        window.close()

        let (again, rebuilt) = self.host(field(box))
        defer { again.close() }
        XCTAssertEqual(try XCTUnwrap(self.textView(in: rebuilt)).string, Self.longLabel,
                       "a rebuilt field over the same draft shows the chip again")
    }

    func testDictationAppendKeepsChipUndo() throws {
        let box = Box()
        let (window, host) = host(field(box))
        defer { window.close() }
        let textView = try XCTUnwrap(textView(in: host))
        pasteLong(into: textView)
        box.text += " and more"
        refresh(host, field(box))
        XCTAssertEqual(textView.string, Self.longLabel + " and more", "the chip stays")
        let undo = try XCTUnwrap(textView.undoManager)
        XCTAssertTrue(undo.canUndo)
        undo.undo()
        spin()
        XCTAssertEqual(textView.string, Self.longLabel)
        XCTAssertEqual(box.text, Self.longText)
    }

    /// Carry 3: ⌘Z after a send brings the label back as a chip, not as typed text.
    func testUndoAfterSendWakesTheChip() throws {
        let box = Box()
        let (window, host) = host(field(box))
        defer { window.close() }
        let textView = try XCTUnwrap(textView(in: host))
        pasteLong(into: textView)
        box.text = ""
        refresh(host, field(box))
        XCTAssertEqual(textView.string, "")
        let undo = try XCTUnwrap(textView.undoManager)
        undo.undo()
        spin()
        XCTAssertEqual(textView.string, Self.longLabel)
        XCTAssertEqual(box.text, Self.longText, "the label is a live chip again")
    }

    /// Carry 1: the over-limit attach removes the label as an undoable edit.
    func testOverLimitAttachRemovalIsUndoable() async throws {
        let box = Box()
        let (window, host) = host(field(box, files: true))
        defer { window.close() }
        let textView = try XCTUnwrap(textView(in: host))
        let huge = String(repeating: "x", count: ChatLimits.maxTextScalars + 10)
        textView.pasteboard = pasteboard
        pasteboard.clearContents()
        pasteboard.setString(huge, forType: .string)
        textView.paste(nil)
        spin()
        var popovers: [ComposerChipPopoverContent] = []
        textView.presentChipPopover = { content, _ in popovers.append(content) }
        textView.showPopover(for: try XCTUnwrap(textView.chipHits().first))
        try XCTUnwrap(popovers.first?.attach)()
        let removed = await eventually {
            self.spin()
            return textView.string.isEmpty
        }
        XCTAssertTrue(removed)
        XCTAssertEqual(box.pastedFiles.map(\.1), [PasteClassifier.pastedTextName])
        XCTAssertEqual(box.text, "")
        let undo = try XCTUnwrap(textView.undoManager)
        undo.undo()
        spin()
        XCTAssertEqual(textView.string, "[Pasted text #1 +1 lines]")
        XCTAssertEqual(box.text, huge)
    }

    /// Carry 4: the picker gets the expanded text and bound caret; its edit comes back in display coordinates.
    func testPickerSeesExpandedTextThroughTheTextView() throws {
        let box = Box()
        let (window, host) = host(field(box, picker: true))
        defer { window.close() }
        let textView = try XCTUnwrap(textView(in: host))
        pasteLong(into: textView)
        textView.insertText(" @a", replacementRange: textView.selectedRange())
        spin()
        let coordinator = try XCTUnwrap(textView.delegate as? ExpandingTextInput.Coordinator)
        XCTAssertTrue(coordinator.textView(textView, doCommandBy: #selector(NSResponder.insertNewline(_:))))
        spin()
        let picked = try XCTUnwrap(box.picked.last)
        XCTAssertEqual(picked.1, Self.longText + " @a")
        XCTAssertEqual(picked.2, (Self.longText + " @a").utf16.count)
        XCTAssertEqual(box.text, Self.longText + " @alice ")
        XCTAssertEqual(textView.string, Self.longLabel + " @alice ")
        XCTAssertEqual(textView.selectedRange().location, (Self.longLabel + " @alice ").utf16.count)
    }
}
