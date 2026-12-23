import AppKit
import XCTest
import SwiftUI
import ViewInspector
@testable import ChatUI
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerDesign
import WatchtowerTestSupport

@MainActor
final class ChatComposerFieldViewTests: XCTestCase {

    // MARK: - Helpers

    private func makeView(
        text: String = "",
        isStreaming: Bool = false,
        onSend: @escaping () -> Void = {},
        onStop: (() -> Void)? = nil,
        placeholder: String = "Ask about your workspace..."
    ) -> some View {
        var stored = text
        return ChatComposerField(
            text: Binding(get: { stored }, set: { stored = $0 }),
            isStreaming: isStreaming,
            config: ChatComposerFieldConfig(placeholder: placeholder),
            onSend: onSend,
            onStop: onStop
        )
        .macComposerStyle()
    }

    // MARK: - Tests

    /// Пустой text → виден placeholder.
    func testPlaceholderShownWhenEmpty() throws {
        let view = makeView(text: "", placeholder: "Type here…")
        XCTAssertNoThrow(try view.inspect().find(text: "Type here…"))
    }

    /// Непустой text → placeholder в дерево не вставляется.
    func testPlaceholderHiddenWhenTextPresent() throws {
        let view = makeView(text: "hello", placeholder: "Type here…")
        XCTAssertThrowsError(try view.inspect().find(text: "Type here…"))
    }

    /// Не streaming + пустой text → кнопка отключена.
    func testSendButtonDisabledWhenTextEmpty() throws {
        let view = makeView(text: "", isStreaming: false)
        let button = try view.inspect().find(ViewType.Button.self)
        XCTAssertTrue(try button.isDisabled())
    }

    /// Не streaming + непустой text → кнопка активна, тап вызывает onSend.
    func testSendButtonInvokesOnSendWhenTextPresent() throws {
        var sent = 0
        let view = makeView(text: "hi", isStreaming: false) { sent += 1 }

        let button = try view.inspect().find(ViewType.Button.self)
        XCTAssertFalse(try button.isDisabled())
        try button.tap()

        XCTAssertEqual(sent, 1)
    }

    /// Streaming + onStop=nil → кнопка отключена, onSend не вызывается.
    func testStreamingWithoutOnStopDisablesButton() throws {
        var sent = 0
        let view = makeView(text: "x", isStreaming: true, onSend: { sent += 1 }, onStop: nil)

        let button = try view.inspect().find(ViewType.Button.self)
        XCTAssertTrue(try button.isDisabled())
        XCTAssertEqual(sent, 0)
    }

    /// Streaming + onStop задан → тап вызывает onStop, не onSend.
    func testStreamingWithOnStopInvokesOnStop() throws {
        var sent = 0
        var stopped = 0
        let view = makeView(
            text: "anything",
            isStreaming: true,
            onSend: { sent += 1 },
            onStop: { stopped += 1 }
        )

        try view.inspect().find(ViewType.Button.self).tap()

        XCTAssertEqual(stopped, 1)
        XCTAssertEqual(sent, 0)
    }

    /// A pending quote batch is sendable content even with an empty field.
    func testPendingContentEnablesSendWithEmptyText() throws {
        var sent = 0
        var stored = ""
        let view = ChatComposerField(text: Binding(get: { stored }, set: { stored = $0 }), isStreaming: false,
                                     config: ChatComposerFieldConfig(placeholder: "", hasPendingContent: true)) { sent += 1 }
            .macComposerStyle()
        let button = try view.inspect().find(ViewType.Button.self)
        XCTAssertFalse(try button.isDisabled())
        try button.tap()
        XCTAssertEqual(sent, 1)
    }
}

extension ChatComposerFieldViewTests {
    /// U1: with a provider that reads no images or PDFs the paperclip stays
    /// enabled (text files still attach), its help naming the reason; the
    /// test keeps its old name from the plan.
    func testAttachDisabledWithReasonWhenNoImages() throws {
        let reason = try XCTUnwrap(ProviderCapabilities.none.attachUnavailableReason)
        XCTAssertEqual(reason, "Images and PDFs need a provider that reads them.")
        var stored = ""
        let off = ChatComposerField(text: Binding(get: { stored }, set: { stored = $0 }), isStreaming: false,
                                    config: ChatComposerFieldConfig(placeholder: "Ask", attachUnavailableReason: reason),
                                    onSend: {}, onAttachFiles: { _ in })
            .macComposerStyle()
        let clip = try off.inspect().find(ViewType.Button.self) { try $0.accessibilityLabel().string() == "Attach files" }
        XCTAssertFalse(try clip.isDisabled(), "text files still attach")
        XCTAssertEqual(try clip.help().string(), "Attach text files. " + reason)

        let on = ChatComposerField(text: Binding(get: { stored }, set: { stored = $0 }), isStreaming: false,
                                   config: ChatComposerFieldConfig(placeholder: "Ask"), onSend: {}, onAttachFiles: { _ in })
            .macComposerStyle()
        let enabled = try on.inspect().find(ViewType.Button.self) { try $0.accessibilityLabel().string() == "Attach files" }
        XCTAssertFalse(try enabled.isDisabled())
        XCTAssertTrue(ComposerAttachmentRules.isBinary(URL(fileURLWithPath: "/tmp/a.png")))
        XCTAssertTrue(ComposerAttachmentRules.isBinary(URL(fileURLWithPath: "/tmp/a.pdf")))
        XCTAssertFalse(ComposerAttachmentRules.isBinary(URL(fileURLWithPath: "/tmp/a.csv")))
    }

    /// F8: an images-only provider (Codex) refuses a PDF at drop, paste and
    /// pick, with its own reason; images still attach. A provider with no
    /// binary attachments refuses both with U1's reason.
    func testImagesOnlyProviderRefusesPDFs() throws {
        let codex = AIModelCatalog(providers: ProviderCatalogFixture.providers()).capabilities(for: "codex")
        let pdfReason = try XCTUnwrap(codex.pdfUnavailableReason)
        let pdf = ComposerAttachmentRules.kind(URL(fileURLWithPath: "/tmp/a.pdf"))
        let png = ComposerAttachmentRules.kind(URL(fileURLWithPath: "/tmp/a.png"))
        XCTAssertEqual(pdf, .pdf)
        XCTAssertEqual(png, .image)
        XCTAssertEqual(ComposerAttachmentRules.refusal(of: pdf, attach: nil, pdf: pdfReason), pdfReason)
        XCTAssertNil(ComposerAttachmentRules.refusal(of: png, attach: nil, pdf: pdfReason))
        XCTAssertNil(ComposerAttachmentRules.refusal(of: nil, attach: "no", pdf: pdfReason), "text files attach")
        XCTAssertEqual(ComposerAttachmentRules.refusal(of: png, attach: "U1", pdf: nil), "U1")
        XCTAssertEqual(ComposerAttachmentRules.refusal(of: pdf, attach: "U1", pdf: nil), "U1")

        var stored = ""
        let field = ChatComposerField(text: Binding(get: { stored }, set: { stored = $0 }), isStreaming: false,
                                      config: ChatComposerFieldConfig(placeholder: "Ask", pdfUnavailableReason: pdfReason),
                                      onSend: {}, onAttachFiles: { _ in })
            .macComposerStyle()
        let clip = try field.inspect().find(ViewType.Button.self) { try $0.accessibilityLabel().string() == "Attach files" }
        XCTAssertEqual(try clip.help().string(), "Attach images or text files. " + pdfReason)
    }
}

/// The field hosted in a window that is never put on screen: the app's one mic at it, and the chips of its drafts.
extension ChatComposerFieldViewTests {
    private func hosted(_ view: some View) -> (NSWindow, NSHostingView<AnyView>) {
        let host = NSHostingView(rootView: AnyView(view))
        host.frame = NSRect(x: 0, y: 0, width: 480, height: 200)
        let window = NSWindow(contentRect: host.frame, styleMask: [.titled], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.contentView = host
        settle(host)
        return (window, host)
    }

    private func settle(_ view: NSView) {
        for _ in 0..<5 {
            view.layoutSubtreeIfNeeded()
            RunLoop.main.run(until: Date())
        }
    }

    private func textView(in view: NSView) -> PastingTextView? {
        if let text = view as? PastingTextView { return text }
        return view.subviews.lazy.compactMap { self.textView(in: $0) }.first
    }

    /// 16 pt right of the scrolled text, level with its first line: inside the room kept for the mic.
    private func stripPoint(of text: NSTextView) throws -> NSPoint {
        let scroll = try XCTUnwrap(text.enclosingScrollView)
        let firstLine = NSPoint(x: scroll.bounds.maxX + 16, y: scroll.isFlipped ? 8 : scroll.bounds.maxY - 8)
        return scroll.convert(firstLine, to: nil)
    }

    private func hit(_ window: NSWindow, inTheStripOf text: NSTextView) throws -> NSView? {
        let content = try XCTUnwrap(window.contentView)
        let point = try stripPoint(of: text)
        return content.hitTest(content.superview?.convert(point, from: nil) ?? point)
    }

    private func click(inTheStripOf text: NSTextView, _ window: NSWindow, on view: NSView? = nil) throws {
        let point = try stripPoint(of: text)
        func event(_ type: NSEvent.EventType) throws -> NSEvent {
            try XCTUnwrap(NSEvent.mouseEvent(with: type, location: point, modifierFlags: [],
                                             timestamp: ProcessInfo.processInfo.systemUptime, windowNumber: window.windowNumber,
                                             context: nil, eventNumber: 0, clickCount: 1, pressure: 1))
        }
        let target = try XCTUnwrap(view ?? hit(window, inTheStripOf: text))
        // The text view's tracking loop ends on this mouse-up.
        NSApp.postEvent(try event(.leftMouseUp), atStart: false)
        target.mouseDown(with: try event(.leftMouseDown))
        while NSApp.nextEvent(matching: .leftMouseUp, until: nil, inMode: .eventTracking, dequeue: true) != nil {}
    }

    private func strip(in view: NSView) -> NSView? {
        if String(describing: type(of: view)) == "DictationMicStrip" { return view }
        return view.subviews.lazy.compactMap { self.strip(in: $0) }.first
    }

    private func composer(_ text: String, chipsKey: String) -> some View {
        ChatComposerField(
            text: .constant(text),
            isStreaming: false,
            config: ChatComposerFieldConfig(placeholder: "Ask", chipsKey: chipsKey)
        ) {}
        .macComposerStyle()
    }

    func testTheMicNeverCoversTheText() throws {
        try assertTheMicIsClear(of: String(repeating: "full line of text ", count: 10), fills: true)
    }

    func testTheMicStaysInsideAOneLineField() throws {
        try assertTheMicIsClear(of: "short", fills: false)
    }

    private func assertTheMicIsClear(of words: String, fills: Bool) throws {
        var turns: [@MainActor () -> Void] = []
        let schedule: (@escaping @MainActor () -> Void) -> Void = { turns.append($0) }
        func runTurns() {
            while !turns.isEmpty { turns.removeFirst()() }
        }
        let suite = "ChatComposerFieldViewTests-\(UUID().uuidString)"
        let defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        let dictation = MacDictation(isAvailable: { true }, send: { true }, preference: { nil }, openSettings: { true })
        let controller = DictationMicController(dictation: dictation, defaults: defaults, schedule: schedule)
        let screen = CGRect(x: -2000, y: -2000, width: 6000, height: 6000)
        let presenter = DictationMicPresenter(
            controller: controller,
            displays: { .init(all: [.init(frame: screen, usable: screen)], haveSeparateSpaces: true) },
            schedule: schedule
        )
        presenter.start()
        let (window, host) = hosted(composer(words, chipsKey: "test.\(UUID().uuidString)"))
        defer {
            controller.stop()
            window.close()
            defaults.removePersistentDomain(forName: suite)
        }
        let text = try XCTUnwrap(textView(in: host))
        let scroll = try XCTUnwrap(text.enclosingScrollView)

        NotificationCenter.default.post(name: NSWindow.didBecomeKeyNotification, object: window)
        XCTAssertTrue(window.makeFirstResponder(text))
        runTurns()
        settle(host)
        runTurns()

        guard case .panel(let panel) = try XCTUnwrap(presenter.host) else { return XCTFail("the mic is not in its panel") }
        let mic = panel.frame
        let anchor = window.convertToScreen(scroll.convert(scroll.bounds, to: nil))
        let visible = window.convertToScreen(text.convert(text.visibleRect, to: nil))
        let glyphs: [CGRect] = (0..<text.string.utf16.count).compactMap { index in
            let rect = text.firstRect(forCharacterRange: NSRange(location: index, length: 1), actualRange: nil)
                .intersection(visible)
            return rect.isEmpty ? nil : rect
        }
        XCTAssertFalse(glyphs.isEmpty)
        if fills { XCTAssertGreaterThan(glyphs.map(\.maxX).max() ?? 0, anchor.maxX - 60, "the lines are full") }
        XCTAssertFalse(glyphs.contains { $0.intersects(mic) })
        // Inside the field, in the room it keeps: not outside it, and not on Send.
        XCTAssertGreaterThanOrEqual(mic.minX, anchor.maxX)
        XCTAssertEqual(mic.maxX, anchor.maxX + DictationMicMetrics.room - DictationMicMetrics.inset)
        let send = NSHostingView(rootView: DesignKitChatStyle().sendStopButton(isStreaming: false, active: true) {})
        let fieldEdge = window.convertToScreen(host.convert(host.bounds, to: nil)).maxX
            - ComposerMetrics.rowInset - send.fittingSize.width - ComposerMetrics.rowSpacing
        XCTAssertEqual(anchor.maxX + DictationMicMetrics.room + Spacing.regular, fieldEdge, accuracy: 1,
                       "the room is inside the field's background")
        XCTAssertEqual(mic.maxX, fieldEdge - Spacing.regular - DictationMicMetrics.inset, accuracy: 1)
        XCTAssertLessThan(mic.maxX, fieldEdge + ComposerMetrics.rowSpacing, "left of Send")
        XCTAssertGreaterThanOrEqual(mic.minY, anchor.minY)
        XCTAssertLessThanOrEqual(mic.maxY, anchor.maxY)
    }

    /// The room kept for the mic looks like part of the field: a click there puts the caret at the end of its line,
    /// and a disabled composer takes none.
    func testAClickInTheMicsStripPutsTheCaretInTheText() throws {
        try WindowServerTestGate.skipIfAbsent()
        let (window, host) = hosted(composer("first\nsecond", chipsKey: "test.\(UUID().uuidString)"))
        defer { window.close() }
        let text = try XCTUnwrap(textView(in: host))
        text.setSelectedRange(NSRange(location: 0, length: 0))
        try click(inTheStripOf: text, window)
        XCTAssertTrue(window.firstResponder === text)
        XCTAssertEqual(text.selectedRange(), NSRange(location: 5, length: 0))

        let (lockedWindow, lockedHost) = hosted(composer("first", chipsKey: "test.\(UUID().uuidString)").disabled(true))
        defer { lockedWindow.close() }
        let locked = try XCTUnwrap(textView(in: lockedHost))
        try click(inTheStripOf: locked, lockedWindow)
        XCTAssertFalse(lockedWindow.firstResponder === locked)
        // SwiftUI keeps the click from a disabled strip; the strip refuses it too.
        try click(inTheStripOf: locked, lockedWindow, on: try XCTUnwrap(strip(in: lockedHost)))
        XCTAssertFalse(lockedWindow.firstResponder === locked)
    }

    func testTheWheelOverTheMicsStripScrollsTheText() throws {
        try WindowServerTestGate.skipIfAbsent()
        let (window, host) = hosted(composer(String(repeating: "line\n", count: 40), chipsKey: "test.\(UUID().uuidString)"))
        defer { window.close() }
        let text = try XCTUnwrap(textView(in: host))
        let scroll = try XCTUnwrap(text.enclosingScrollView)
        scroll.contentView.scroll(to: .zero)
        scroll.reflectScrolledClipView(scroll.contentView)
        let event = CGEvent(scrollWheelEvent2Source: nil, units: .pixel, wheelCount: 1, wheel1: -40, wheel2: 0, wheel3: 0)
        let wheel = try XCTUnwrap(NSEvent(cgEvent: XCTUnwrap(event)))
        try XCTUnwrap(hit(window, inTheStripOf: text)).scrollWheel(with: wheel)
        settle(host)
        XCTAssertEqual(scroll.contentView.bounds.minY, 40)
    }

    func testAChipsKeyKeepsTheDraftsChips() throws {
        let first = "test.a.\(UUID().uuidString)"
        let second = "test.b.\(UUID().uuidString)"
        addTeardownBlock {
            ComposerChipsCache.shared.remove(first)
            ComposerChipsCache.shared.remove(second)
        }
        let long = (1...20).map { "line \($0)" }.joined(separator: "\n")
        let label = "[Pasted text #1 +20 lines]"
        var drafts = [first: "", second: ""]
        func field(_ key: String) -> AnyView {
            AnyView(ChatComposerField(
                text: Binding(get: { drafts[key] ?? "" }, set: { drafts[key] = $0 }),
                isStreaming: false,
                config: ChatComposerFieldConfig(placeholder: "Ask", chipsKey: key)
            ) {}.macComposerStyle())
        }
        let (window, host) = hosted(field(first))
        defer { window.close() }
        let text = try XCTUnwrap(textView(in: host))
        let pasteboard = NSPasteboard(name: NSPasteboard.Name("wt-test-\(UUID().uuidString)"))
        defer { pasteboard.releaseGlobally() }
        pasteboard.clearContents()
        pasteboard.setString(long, forType: .string)
        text.pasteboard = pasteboard
        text.paste(nil)
        settle(host)
        XCTAssertEqual(text.string, label)

        host.rootView = field(second)
        settle(host)
        XCTAssertEqual(text.string, "", "another draft's field has none of its chips")

        host.rootView = field(first)
        settle(host)
        XCTAssertEqual(text.string, label)
        XCTAssertEqual(drafts[first], long)
        XCTAssertFalse(text.tokenPillRects().isEmpty, "a live chip, not the label as text")
    }

    /// The key a host gives the whole embedded chat reaches its composer: the draft's chips live under it.
    func testTheEmbeddedChatKeepsItsChipsUnderItsKey() throws {
        let key = "test.embedded.\(UUID().uuidString)"
        addTeardownBlock { ComposerChipsCache.shared.remove(key) }
        let spec = ChatSurfaceSpec(
            key: EmbeddedChatKey(contextType: "test", contextID: UUID().uuidString, conversationID: nil),
            persistence: .memory, toolAccess: .draftOnly, ownerInstructions: false, systemPrompt: { "S" },
            emptyHint: "Ask", starterPrompts: [])
        let engine = EmbeddedChatEngine(spec: spec, store: MemoryEmbeddedChatStore(), aiService: ScriptedAIService(),
                                        gate: EmbeddedStreamGate(limit: 1))
        let (window, host) = hosted(EmbeddedChatView(engine: engine, placeholder: "Ask", chipsKey: key))
        defer { window.close() }
        let text = try XCTUnwrap(textView(in: host))
        let pasteboard = NSPasteboard(name: NSPasteboard.Name("wt-test-\(UUID().uuidString)"))
        defer { pasteboard.releaseGlobally() }
        pasteboard.clearContents()
        pasteboard.setString((1...20).map { "line \($0)" }.joined(separator: "\n"), forType: .string)
        text.pasteboard = pasteboard
        text.paste(nil)
        settle(host)
        XCTAssertNotNil(ComposerChipsCache.shared.chips(for: key))
    }
}
