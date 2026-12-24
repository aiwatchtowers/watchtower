import AppKit
import ChatWire
import SwiftUI
import XCTest
@testable import ChatUI
@testable import WatchtowerDesktop
import WatchtowerChatText
import WatchtowerCore
import WatchtowerTestSupport

/// `ChatComposerField` hosted in a window that is never put on screen (#2833): outside writes to the binding land
/// on the text view's undo stack, the chips reach the cache and come back on a rebuild, and the picker sees the
/// expanded text through the real text view.
@MainActor
final class ComposerChipHostedTests: XCTestCase {
    private final class Box {
        var text = ""
        var picked: [(ComposerPickerKey, String, Int)] = []
        var pastedFiles: [(Data, String)] = []
        /// Set: the over-limit attach waits here until the test resumes it.
        var held: CheckedContinuation<Void, Never>?
        var holds = false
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
        ComposerChipsCache.shared.remove(key + ".b")
        super.tearDown()
    }

    private func field(_ box: Box, key: String? = nil, picker: Bool = false, files: Bool = false) -> AnyView {
        AnyView(ChatComposerField(
            text: Binding(get: { box.text }, set: { box.text = $0 }),
            isStreaming: false,
            config: ChatComposerFieldConfig(placeholder: "Message", chipsKey: key ?? self.key),
            onSend: {},
            onPasteData: files ? { data, name in
                box.pastedFiles.append((data, name))
                if box.holds { await withCheckedContinuation { box.held = $0 } }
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

    private func embeddedEngine() -> EmbeddedChatEngine {
        let spec = ChatSurfaceSpec(
            key: EmbeddedChatKey(contextType: "test", contextID: UUID().uuidString, conversationID: nil),
            persistence: .memory, toolAccess: .draftOnly, ownerInstructions: false, systemPrompt: { "S" },
            emptyHint: "Ask", starterPrompts: [])
        return EmbeddedChatEngine(spec: spec, store: MemoryEmbeddedChatStore(), aiService: ScriptedAIService(),
                                  gate: EmbeddedStreamGate(limit: 1))
    }

    /// Fix round 1 item 7: the real `EmbeddedChatComposer` with no chips key (Inbox Tune,
    /// the project console) keeps its chips under the engine's own key across a rebuild; another engine starts clean.
    func testEmbeddedComposerKeepsChipsAcrossRebuild() throws {
        let engine = embeddedEngine()
        let fallback = "embedded.\(ObjectIdentifier(engine))"
        addTeardownBlock { ComposerChipsCache.shared.remove(fallback) }
        let (window, host) = host(AnyView(EmbeddedChatComposer(engine: engine, placeholder: "Ask")))
        let textView = try XCTUnwrap(textView(in: host))
        pasteLong(into: textView)
        XCTAssertEqual(engine.draft, Self.longText)
        XCTAssertNotNil(ComposerChipsCache.shared.chips(for: fallback), "cached under the engine's own key")
        window.close()

        let (again, rebuilt) = self.host(AnyView(EmbeddedChatComposer(engine: engine, placeholder: "Ask")))
        defer { again.close() }
        XCTAssertEqual(try XCTUnwrap(self.textView(in: rebuilt)).string, Self.longLabel,
                       "a rebuilt composer over the same engine shows the chip again")

        let other = embeddedEngine()
        other.draft = Self.longText
        refresh(rebuilt, AnyView(EmbeddedChatComposer(engine: other, placeholder: "Ask")))
        XCTAssertEqual(try XCTUnwrap(self.textView(in: rebuilt)).string, Self.longText,
                       "another engine has no chip of this one's")
    }

    /// Fix round 1 item 1: another draft taking the field (its key changes, its text is empty) leaves nothing for
    /// ⌘Z to bring back from the last one.
    func testSwitchingToAnEmptyDraftLeavesNothingToUndo() throws {
        let box = Box()
        let (window, host) = host(field(box))
        defer { window.close() }
        let textView = try XCTUnwrap(textView(in: host))
        textView.insertText("hi ", replacementRange: textView.selectedRange())
        spin()
        pasteLong(into: textView)
        let undo = try XCTUnwrap(textView.undoManager)
        XCTAssertTrue(undo.canUndo)
        box.text = ""
        refresh(host, field(box, key: key + ".b"))
        XCTAssertEqual(textView.string, "")
        XCTAssertFalse(undo.canUndo, "the last draft's steps are gone")
        XCTAssertEqual(box.text, "")
        XCTAssertNotNil(ComposerChipsCache.shared.chips(for: key), "the last draft keeps its chips under its key")
    }

    /// #2833 I1: the main chat's one composer over two saved chats. Switching to a chat with an empty draft is a
    /// draft switch, not a send: ⌘Z there brings nothing of the last chat's text, and that chat keeps its chip.
    func testMainChatSwitchToAnEmptyDraftLeavesNothingToUndo() throws {
        let (pool, path) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: path) }
        let chatVM = ChatViewModel(client: RecordingChatClient(), dbPool: pool, provider: .claude)
        defer { chatVM.conversation.stop() }
        addTeardownBlock {
            for draft in ["4", "5"] { ComposerChipsCache.shared.remove("chat.workspace.\(draft)") }
        }
        chatVM.select(conversationID: 4)
        let root = { AnyView(MainChatComposer(chatVM: chatVM, maxHeight: 120)) }
        let (window, host) = host(root())
        defer { window.close() }
        let textView = try XCTUnwrap(textView(in: host))
        textView.insertText("hi ", replacementRange: textView.selectedRange())
        spin()
        pasteLong(into: textView)
        XCTAssertEqual(chatVM.composer.draft, "hi " + Self.longText)

        chatVM.select(conversationID: 5)
        refresh(host, root())
        XCTAssertEqual(textView.string, "")
        let undo = try XCTUnwrap(textView.undoManager)
        XCTAssertFalse(undo.canUndo, "chat 4's steps are not chat 5's")
        undo.undo()
        spin()
        XCTAssertEqual(textView.string, "")
        XCTAssertEqual(chatVM.composer.draft, "", "chat 5's message never carries chat 4's draft")

        chatVM.select(conversationID: 4)
        refresh(host, root())
        XCTAssertEqual(textView.string, "hi " + Self.longLabel, "chat 4 shows its chip again")
        XCTAssertEqual(chatVM.composer.draft, "hi " + Self.longText)
        XCTAssertFalse(undo.canUndo, "nor are chat 5's steps chat 4's")
    }

    /// Re-review P2: a chip popover open over chat 4's chip closes when the main chat switches to chat 5, and its
    /// Remove, pressed after the switch, leaves chat 5's same-numbered chip and draft as they are.
    func testMainChatSwitchClosesThePopoverAndRefusesItsActions() throws {
        let (pool, path) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: path) }
        let chatVM = ChatViewModel(client: RecordingChatClient(), dbPool: pool, provider: .claude)
        defer { chatVM.conversation.stop() }
        addTeardownBlock {
            for draft in ["4", "5"] { ComposerChipsCache.shared.remove("chat.workspace.\(draft)") }
        }
        chatVM.select(conversationID: 4)
        let root = { AnyView(MainChatComposer(chatVM: chatVM, maxHeight: 120)) }
        let (window, host) = host(root())
        defer { window.close() }
        let textView = try XCTUnwrap(textView(in: host))
        pasteLong(into: textView)
        var shown: [ComposerChipPopoverContent] = []
        var dismissed = 0
        textView.presentChipPopover = { content, _ in shown.append(content); return true }
        textView.dismissChipPopover = { dismissed += 1 }
        textView.showPopover(for: try XCTUnwrap(textView.chipHits().first))
        let remove = try XCTUnwrap(shown.first?.remove)

        chatVM.select(conversationID: 5)
        refresh(host, root())
        XCTAssertEqual(dismissed, 1, "the switch closes chat 4's popover")
        textView.insertText("see ", replacementRange: textView.selectedRange())
        spin()
        pasteLong(into: textView)
        XCTAssertEqual(textView.string, "see " + Self.longLabel, "chat 5 has a chip #1 of its own")

        textView.showPopover(for: try XCTUnwrap(textView.chipHits().first))
        XCTAssertEqual(shown.count, 2, "chat 5's own popover is up")
        remove()
        spin()
        XCTAssertEqual(dismissed, 1, "chat 4's Remove leaves chat 5's popover open")
        XCTAssertEqual(textView.string, "see " + Self.longLabel, "chat 4's Remove does nothing to chat 5")
        XCTAssertEqual(chatVM.composer.draft, "see " + Self.longText)
    }

    /// Fix round 1 item 2: a chip removed before the send comes back live through the send's ⌘Z and then its own.
    func testUndoAfterSendThenUndoRemovalRestoresALiveChip() throws {
        let box = Box()
        let (window, host) = host(field(box))
        defer { window.close() }
        let textView = try XCTUnwrap(textView(in: host))
        textView.insertText("hi ", replacementRange: textView.selectedRange())
        spin()
        pasteLong(into: textView)
        var popovers: [ComposerChipPopoverContent] = []
        textView.presentChipPopover = { content, _ in popovers.append(content); return true }
        textView.showPopover(for: try XCTUnwrap(textView.chipHits().first))
        try XCTUnwrap(popovers.first).remove()
        spin()
        XCTAssertEqual(box.text, "hi ")
        box.text = ""
        refresh(host, field(box))
        let undo = try XCTUnwrap(textView.undoManager)
        undo.undo()
        spin()
        XCTAssertEqual(box.text, "hi ")
        undo.undo()
        spin()
        XCTAssertEqual(textView.string, "hi " + Self.longLabel)
        XCTAssertEqual(box.text, "hi " + Self.longText, "the label is a live chip, its payload awake")
    }

    /// Fix round 1 item 8: a send (the binding cleared) keeps the draft's cache entry with every chip dormant (T2's
    /// `sleep`: payloads are kept, so `save` does not remove it); its ⌘Z wakes them and the entry follows.
    func testSendSleepsTheCacheEntryAndUndoWakesIt() throws {
        let box = Box()
        let (window, host) = host(field(box))
        defer { window.close() }
        let textView = try XCTUnwrap(textView(in: host))
        pasteLong(into: textView)
        XCTAssertEqual(ComposerChipsCache.shared.chips(for: key)?.dormant, [])
        box.text = ""
        refresh(host, field(box))
        let slept = try XCTUnwrap(ComposerChipsCache.shared.chips(for: key))
        XCTAssertEqual(slept.dormant, [1], "kept, asleep")
        XCTAssertEqual(slept.payloads[1], .text(Self.longText))
        try XCTUnwrap(textView.undoManager).undo()
        spin()
        XCTAssertEqual(ComposerChipsCache.shared.chips(for: key)?.dormant, [], "the ⌘Z wrote the woken chip back")
    }

    /// Fix round 1 item 4: while one over-limit attach is in flight a second does nothing, and the popover offers
    /// no Attach.
    func testOverLimitAttachRunsOneAtATime() async throws {
        let box = Box()
        box.holds = true
        let (window, host) = host(field(box, files: true))
        defer { window.close() }
        let textView = try XCTUnwrap(textView(in: host))
        textView.pasteboard = pasteboard
        pasteboard.clearContents()
        pasteboard.setString(String(repeating: "x", count: ChatLimits.maxTextScalars + 10), forType: .string)
        textView.paste(nil)
        spin()
        var popovers: [ComposerChipPopoverContent] = []
        textView.presentChipPopover = { content, _ in popovers.append(content); return true }
        textView.showPopover(for: try XCTUnwrap(textView.chipHits().first))
        let attach = try XCTUnwrap(popovers.first?.attach)
        attach()
        let waiting = await eventually {
            self.spin()
            return box.held != nil
        }
        XCTAssertTrue(waiting)
        attach()
        spin()
        XCTAssertEqual(box.pastedFiles.count, 1, "the second attach is refused while the first runs")
        textView.showPopover(for: try XCTUnwrap(textView.chipHits().first))
        XCTAssertNil(popovers.last?.attach, "no Attach while one is in flight")
        box.held?.resume()
        let done = await eventually {
            self.spin()
            return textView.string.isEmpty
        }
        XCTAssertTrue(done)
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
        textView.presentChipPopover = { content, _ in popovers.append(content); return true }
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
