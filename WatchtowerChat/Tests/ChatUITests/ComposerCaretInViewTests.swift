#if os(macOS)
import AppKit
import SwiftUI
import WatchtowerChatText
import XCTest
@testable import ChatUI

/// A text the owner did not type (a kept draft, an added tail) shows its caret, as typing does (#1508).
@MainActor
final class ComposerCaretInViewTests: XCTestCase {
    private final class Draft: ObservableObject {
        @Published var text = ""
        @Published var maxHeight: CGFloat = 120
        @Published var placeholder = "Message"
        @Published var focus: UUID?
        @Published var width: CGFloat = 500
        /// What the picker puts in on Tab; nil: it is closed.
        var pick: String?
    }

    private struct Host: View {
        @ObservedObject var draft: Draft

        var body: some View {
            VStack(spacing: 0) {
                Color.clear
                ChatComposerField(text: $draft.text, isStreaming: false,
                                  config: ChatComposerFieldConfig(placeholder: draft.placeholder, maxHeight: draft.maxHeight,
                                                                  focusRequest: draft.focus, inlinePastes: true),
                                  onSend: {},
                                  onPickerKey: { key, _, _ in
                                      guard key == .accept, let pick = draft.pick else { return ComposerKeyResult(consumed: false, edit: nil) }
                                      return ComposerKeyResult(consumed: true,
                                                               edit: ComposerEdit(text: pick, cursor: pick.utf16.count))
                                  },
                                  onInlinePaste: { _ in "[Image #1]" })
            }
            .frame(width: draft.width, height: 500)
        }
    }

    private static let long = (1...12).map { "line \($0)" }.joined(separator: "\n")

    private func host(_ draft: Draft) throws -> (window: NSWindow, view: PastingTextView) {
        let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 500, height: 500), styleMask: [.titled],
                              backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        let hosting = NSHostingView(rootView: Host(draft: draft))
        window.contentView = hosting
        settle(hosting)
        return (window, try XCTUnwrap(Self.textView(in: hosting)))
    }

    private static func textView(in view: NSView) -> PastingTextView? {
        (view as? PastingTextView) ?? view.subviews.lazy.compactMap(textView(in:)).first
    }

    private func settle(_ view: NSView) {
        for _ in 0..<5 {
            view.layoutSubtreeIfNeeded()
            RunLoop.main.run(until: Date().addingTimeInterval(0.03))
        }
    }

    /// The last line's bottom is inside what the field shows.
    private func endIsVisible(_ view: PastingTextView) throws -> Bool {
        let clip = try XCTUnwrap(view.enclosingScrollView?.contentView)
        let layout = try XCTUnwrap(view.layoutManager)
        let last = layout.lineFragmentRect(forGlyphAt: layout.numberOfGlyphs - 1, effectiveRange: nil)
        let shown = view.convert(clip.bounds, from: clip)
        return last.maxY + view.textContainerOrigin.y <= shown.maxY + 1
    }

    func testADraftPutBackShowsItsCaret() throws {
        let draft = Draft()
        let (window, view) = try host(draft)
        defer { window.close() }
        draft.text = Self.long
        settle(try XCTUnwrap(window.contentView))
        XCTAssertEqual(view.enclosingScrollView?.frame.height, 120, "the field stops at its limit")
        XCTAssertTrue(try endIsVisible(view))
    }

    func testAFieldMadeOverALongDraftShowsItsCaret() throws {
        let draft = Draft()
        draft.text = Self.long
        let (window, view) = try host(draft)
        defer { window.close() }
        XCTAssertTrue(try endIsVisible(view))
    }

    func testARedrawLeavesTheOwnersScroll() throws {
        let draft = Draft()
        let (window, view) = try host(draft)
        defer { window.close() }
        draft.text = Self.long
        settle(try XCTUnwrap(window.contentView))
        XCTAssertTrue(try endIsVisible(view))
        view.scrollToBeginningOfDocument(nil)
        draft.placeholder = "Another"
        settle(try XCTUnwrap(window.contentView))
        XCTAssertFalse(try endIsVisible(view), "a redraw does not pull the reader back to the caret")

        draft.focus = UUID()
        settle(try XCTUnwrap(window.contentView))
        XCTAssertTrue(try endIsVisible(view), "taking the keyboard puts the caret at the end, in view")
    }

    /// The Workchat's limit follows its pane, so it changes with no edit.
    func testANewHeightLimitFitsTheFieldAgain() throws {
        let draft = Draft()
        let (window, view) = try host(draft)
        defer { window.close() }
        draft.text = Self.long + "\n" + Self.long
        settle(try XCTUnwrap(window.contentView))
        for limit: CGFloat in [300, 120] {
            draft.maxHeight = limit
            settle(try XCTUnwrap(window.contentView))
            XCTAssertEqual(try XCTUnwrap(view.enclosingScrollView).frame.height, limit, accuracy: 1)
            XCTAssertTrue(try endIsVisible(view), "limit \(limit)")
        }
        view.scrollToBeginningOfDocument(nil)
        draft.maxHeight = 160
        settle(try XCTUnwrap(window.contentView))
        XCTAssertFalse(try endIsVisible(view), "a resize leaves the owner's scroll")
    }

    /// ⇧Return on a list line, a paste's token and undo edit the text storage: AppKit scrolls for none of them.
    func testStorageEditsPastTheLimitShowTheCaret() throws {
        let draft = Draft()
        let (window, view) = try host(draft)
        defer { window.close() }
        let content = try XCTUnwrap(window.contentView)
        let coordinator = try XCTUnwrap(view.delegate as? ExpandingTextInput.Coordinator)
        coordinator.shiftDown = { true }
        view.insertText("- a", replacementRange: view.selectedRange())
        for item in 2...12 {
            XCTAssertTrue(coordinator.textView(view, doCommandBy: #selector(NSResponder.insertNewline(_:))))
            settle(content)
            XCTAssertTrue(try endIsVisible(view), "list line \(item)")
            view.insertText("a", replacementRange: view.selectedRange())
        }
        XCTAssertEqual(view.string.components(separatedBy: "\n- a").count, 12)

        let pasteboard = NSPasteboard(name: NSPasteboard.Name("wt-test-\(UUID().uuidString)"))
        defer { pasteboard.releaseGlobally() }
        pasteboard.clearContents()
        pasteboard.setString((1...20).map { "log \($0)" }.joined(separator: "\n"), forType: .string)
        view.pasteboard = pasteboard
        view.insertText("\n", replacementRange: view.selectedRange())
        XCTAssertTrue(view.pasteText(try XCTUnwrap(pasteboard.string(forType: .string))))
        settle(content)
        XCTAssertTrue(view.string.hasSuffix("[Image #1]"), view.string)
        XCTAssertTrue(try endIsVisible(view), "a paste's token")

        view.undoManager?.undo()
        view.scrollToBeginningOfDocument(nil)
        XCTAssertFalse(try endIsVisible(view))
        view.undoManager?.redo()
        settle(content)
        XCTAssertTrue(try endIsVisible(view), "a redone edit at the end")
    }

    /// A name picked from the `@` list by key sets the whole text at once.
    func testAPickedNameShowsTheCaret() throws {
        let draft = Draft()
        draft.pick = Self.long + "\n" + Self.long + "\n@Colleague A "
        let (window, view) = try host(draft)
        defer { window.close() }
        let content = try XCTUnwrap(window.contentView)
        draft.text = Self.long + "\n" + Self.long
        settle(content)
        view.scrollToBeginningOfDocument(nil)
        let coordinator = try XCTUnwrap(view.delegate as? ExpandingTextInput.Coordinator)
        XCTAssertTrue(coordinator.textView(view, doCommandBy: #selector(NSResponder.insertTab(_:))))
        settle(content)
        XCTAssertTrue(view.string.hasSuffix("@Colleague A "), view.string)
        XCTAssertTrue(try endIsVisible(view))
    }

    /// A narrower pane wraps the text into more lines under the same limit.
    func testANarrowerPaneKeepsTheCaretInView() throws {
        let draft = Draft()
        let (window, view) = try host(draft)
        defer { window.close() }
        let content = try XCTUnwrap(window.contentView)
        draft.text = (1...90).map { "word\($0)" }.joined(separator: " ")
        settle(content)
        XCTAssertTrue(try endIsVisible(view))
        draft.width = 300
        settle(content)
        XCTAssertTrue(try endIsVisible(view), "narrower")
        view.scrollToBeginningOfDocument(nil)
        draft.width = 260
        settle(content)
        XCTAssertFalse(try endIsVisible(view), "a resize leaves the owner's scroll")
    }
}
#endif
