#if os(macOS)
import AppKit
import ChatWire
import SwiftUI
import XCTest
@testable import ChatUI

/// Text macOS is still composing (dictation, an input method) in the editors
/// whose binding does not hold it: a redraw from elsewhere keeps the phrase, a
/// text from outside replaces it, a button that submits the text takes it along.
@MainActor
final class ComposedTextRedrawTests: XCTestCase {
    private final class Box {
        var text = "Note "
    }

    private typealias Editor = @MainActor (Binding<String>) -> AnyView

    private static let connector: Editor = { AnyView(ConnectorInputEditor(text: $0, draftKey: "1", approval: nil)) }
    private static let composer: Editor = { text in
        AnyView(ExpandingTextInput(text: text, height: .constant(40)) {})
    }

    func testARedrawKeepsAPhraseComposedInAConnectorsInput() throws { try checkARedrawKeepsThePhrase(Self.connector) }
    func testARedrawKeepsAPhraseComposedInTheComposer() throws { try checkARedrawKeepsThePhrase(Self.composer) }
    func testTextFromOutsideReplacesAPhraseComposedInAConnectorsInput() throws { try checkOutsideTextWins(Self.connector) }
    func testTextFromOutsideReplacesAPhraseComposedInTheComposer() throws { try checkOutsideTextWins(Self.composer) }

    /// AppKit's own rule the editors stand on: a new `string` also ends the composition in the input context, so
    /// macOS has no phrase left to put into the new text.
    func testANewStringDiscardsThePhraseInTheInputContext() {
        final class Context: NSTextInputContext {
            var discards = 0
            override func discardMarkedText() {
                discards += 1
                super.discardMarkedText()
            }
        }
        final class ComposingView: NSTextView {
            lazy var context = Context(client: self)
            override var inputContext: NSTextInputContext? { context }
        }
        let view = ComposingView(frame: NSRect(x: 0, y: 0, width: 100, height: 40))
        view.setMarkedText("milk", selectedRange: NSRange(location: 4, length: 0),
                           replacementRange: NSRange(location: NSNotFound, length: 0))
        XCTAssertEqual(view.context.discards, 0)
        view.string = "Another draft"
        XCTAssertGreaterThan(view.context.discards, 0)
        XCTAssertFalse(view.hasMarkedText())
        XCTAssertEqual(view.string, "Another draft")
    }

    /// A composer with chips takes a text from outside as an undoable edit, not through `string`: macOS must forget
    /// the phrase there too, or it puts it into the emptied field.
    func testASendDuringACompositionLeavesNoPhraseInTheInputContext() throws {
        let box = Box()
        let (window, draw) = host(box) { Self.composerField($0) {} }
        defer { window.close() }
        let view = try composing("milk", in: window)
        let context = try XCTUnwrap(view.inputContext)
        let method = try XCTUnwrap(class_getInstanceMethod(NSTextInputContext.self, #selector(NSTextInputContext.discardMarkedText)))
        let original = method_getImplementation(method)
        typealias Discard = @convention(c) (AnyObject, Selector) -> Void
        let callOriginal = unsafeBitCast(original, to: Discard.self)
        var discards = 0
        let counted: @convention(block) (AnyObject) -> Void = { target in
            if target === context { discards += 1 }
            callOriginal(target, #selector(NSTextInputContext.discardMarkedText))
        }
        method_setImplementation(method, imp_implementationWithBlock(counted))
        defer { method_setImplementation(method, original) }

        box.text = ""
        draw()
        XCTAssertGreaterThan(discards, 0)
        XCTAssertFalse(view.hasMarkedText())
        XCTAssertEqual(view.string, "")
        XCTAssertEqual(box.text, "", "the old phrase does not come back through the delegate")
        view.undoManager?.undo()
        XCTAssertTrue(view.string.hasPrefix("Note "), "the edit stays undoable: \(view.string)")
    }

    // MARK: - A button that submits

    func testSendTakesThePhraseStillComposed() throws {
        let box = Box()
        var sent: [String] = []
        let (window, draw) = host(box) { text in
            Self.composerField(text) {
                sent.append(box.text)
                box.text = ""
            }
        }
        defer { window.close() }
        let view = try composing("milk", in: window)
        try press(ChatComposerModel.sendLabel, in: window)
        draw()
        XCTAssertEqual(sent, ["Note milk"])
        XCTAssertEqual(view.string, "")
        XCTAssertFalse(view.hasMarkedText())
    }

    /// The input is judged with the phrase in it: one that breaks the JSON is not approved.
    func testApproveTakesThePhraseStillComposedInAConnectorsInput() throws {
        let args = #"{"server":"claude.ai Connector A","tool":"send_message","input":{"note":"Note"},"reason":"asked"}"#
        let action = ChatAgentAction(id: 9, tool: ConnectorCallProposal.tool, external: true, argsJSON: args,
                                     argsSHA256: "abc", turnID: "T-1")
        let edited = #"{"note":"Note "}"#
        for (phrase, offset, patch) in [("milk", 14, #"{"input":{"note":"Note milk"}}"#), ("milk", 16, nil)] {
            var sent: [ChatApprovalAnswer] = []
            let window = try card(action, .init(key: AgentActionCard.draftKey(action), connector: edited)) { sent.append($0) }
            defer { window.close() }
            _ = try composing(phrase, at: offset, in: window)
            try press(AgentActionCard.approveLabel, in: window)
            XCTAssertEqual(sent, patch.map { [.approve(patch: $0)] } ?? [])
        }
    }

    func testApproveTakesThePhraseStillComposedInASlackMessage() throws {
        let args = #"{"text":"Hello","target":{"account_id":1,"channel_id":"D1","team":"acme","recipient":"colleague"}}"#
        let action = ChatAgentAction(id: 8, tool: SlackSendProposal.tool, external: true, argsJSON: args, argsSHA256: "abc")
        var sent: [ChatApprovalAnswer] = []
        let window = try card(action, .init(key: AgentActionCard.draftKey(action), slack: "Note ")) { sent.append($0) }
        defer { window.close() }
        _ = try composing("milk", in: window)
        try press("Approve & send", in: window)
        guard case .approve(let patch?)? = sent.first else { return XCTFail("\(sent)") }
        XCTAssertTrue(patch.contains("Note milk"), patch)
    }

    /// The card serves the next proposal too: an equal text under another key does not take the phrase over.
    func testAPhraseDoesNotMoveToAnotherCardsDraft() throws {
        func slack(_ id: Int64) throws -> SlackSendProposal {
            let args = #"{"text":"Note ","target":{"account_id":1,"channel_id":"D1","team":"acme","recipient":"colleague"}}"#
            return try XCTUnwrap(SlackSendProposal(action: ChatAgentAction(
                id: id, tool: SlackSendProposal.tool, external: true, argsJSON: args, argsSHA256: "abc"
            )))
        }
        let proposals = ["a": try slack(1), "b": try slack(2)]
        let editors: [(Binding<String>, String) -> AnyView] = [
            { AnyView(ConnectorInputEditor(text: $0, draftKey: $1, approval: nil)) },
            { text, key in
                proposals[key].map { AnyView(SlackSendEditor(proposal: $0, text: text, draftKey: key, pick: .constant(nil))) }
                    ?? AnyView(EmptyView())
            }
        ]
        for editor in editors {
            var key = "a"
            let box = Box()
            let (window, draw) = host(box) { editor($0, key) }
            defer { window.close() }
            let view = try composing("milk", in: window)
            draw()
            XCTAssertEqual(view.string, "Note milk", "the same draft redrawn")
            XCTAssertTrue(view.hasMarkedText())
            key = "b"
            draw()
            XCTAssertFalse(view.hasMarkedText())
            XCTAssertEqual(view.string, "Note ")
            XCTAssertEqual(box.text, "Note ")
        }
    }

    /// The Slack message's editor is as tall as the `TextEditor` it replaced, both in a feed and with room to grow.
    func testTheSlackEditorKeepsTheSizeOfATextEditor() {
        let text = Binding.constant("Hello")
        func heights(_ editor: some View) -> [CGFloat] {
            let framed = editor.frame(minHeight: 60, maxHeight: 180).frame(width: 300)
            return [NSHostingController(rootView: framed).sizeThatFits(in: CGSize(width: 300, height: 1000)).height,
                    NSHostingController(rootView: framed.fixedSize(horizontal: false, vertical: true))
                        .sizeThatFits(in: CGSize(width: 300, height: 1000)).height]
        }
        let font = NSFont.preferredFont(forTextStyle: .callout)
        XCTAssertEqual(heights(ApprovalTextEditor(text: text, draftKey: "1", font: font, isProse: true)),
                       heights(TextEditor(text: text).font(.callout)))
    }

    private static func composerField(_ text: Binding<String>, onSend: @escaping () -> Void) -> AnyView {
        AnyView(ChatComposerField(text: text, isStreaming: false, config: ChatComposerFieldConfig(placeholder: "Ask"),
                                  onSend: onSend))
    }

    /// The card with the owner's edits in it, in a window that is never put on screen.
    private func card(
        _ action: ChatAgentAction,
        _ drafts: AgentActionCard.CardDrafts,
        _ decide: @escaping (ChatApprovalAnswer) -> Void
    ) throws -> NSWindow {
        var services = ChatApprovalServices(approveEdited: true)
        services.decide = { decide($1) }
        services.sessionHoldsCall = { _ in true }
        return host(Box()) { _ in
            AnyView(AgentActionCard(action: action, services: services, fallbackTitle: nil, drafts: drafts))
        }.0
    }

    /// Presses a button by its label through accessibility: SwiftUI builds that tree only for a screen reader, which
    /// the app-wide switch stands in for.
    private func press(_ label: String, in window: NSWindow) throws {
        func screenReader(_ on: Bool) {
            NSApplication.shared.perform(NSSelectorFromString("accessibilitySetValue:forAttribute:"),
                                         with: on as NSNumber, with: "AXEnhancedUserInterface")
        }
        func find(_ element: AnyObject) -> AnyObject? {
            if element.accessibilityRole?() == .button, element.accessibilityLabel?() == label { return element }
            return (element.accessibilityChildren?() ?? []).lazy.compactMap { find($0 as AnyObject) }.first
        }
        screenReader(true)
        defer { screenReader(false) }
        let content = try XCTUnwrap(window.contentView)
        settle(content)
        XCTAssertEqual(try XCTUnwrap(find(content), label).accessibilityPerformPress?(), true)
        settle(content)
    }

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
        let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 480, height: 300), styleMask: [.titled],
                              backing: .buffered, defer: true)
        window.isReleasedWhenClosed = false
        window.contentView = host
        settle(host)
        return (window, { host.rootView = root(); self.settle(host) })
    }

    /// `offset`: where the phrase goes; at the end without one.
    private func composing(_ phrase: String, at offset: Int? = nil, in window: NSWindow) throws -> NSTextView {
        func find(_ view: NSView) -> NSTextView? {
            (view as? NSTextView) ?? view.subviews.lazy.compactMap(find).first
        }
        let view = try XCTUnwrap(window.contentView.flatMap(find))
        XCTAssertTrue(window.makeFirstResponder(view))
        view.setSelectedRange(NSRange(location: offset ?? view.string.utf16.count, length: 0))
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
#endif
