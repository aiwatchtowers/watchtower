import AppKit
import SwiftUI
@testable import WatchtowerDesktop
import WatchtowerInterface
import WatchtowerTestSupport
import XCTest

/// Quick Capture's own rules: when macOS dictation starts by itself, what
/// Esc may do, and how a title is made. The write is `QuickCaptureTowerTests`.
@MainActor
final class QuickCaptureViewModelTests: XCTestCase {
    private var preference: Int?
    private var starts = 0
    private var closes = 0
    private var turns: [@MainActor () -> Void] = []
    private var controllers: [DictationMicController] = []
    private var windows: [NSWindow] = []

    override func tearDown() async throws {
        controllers.forEach { $0.stop() }
        controllers = []
        turns = []
        for window in windows {
            window.contentView = nil
            window.close()
        }
        windows = []
        try await super.tearDown()
    }

    // MARK: - The start

    func testOneStartPerOpening() {
        preference = 1
        let vm = makeModel()
        vm.opened()
        XCTAssertEqual(starts, 0, "the editor has no focus yet")
        vm.editorIsTarget()
        vm.editorIsTarget()
        XCTAssertEqual(starts, 1)
    }

    func testAnotherOpeningStartsAgainAndReadsThePreferenceAgain() {
        preference = 0
        let vm = makeModel()
        vm.opened()
        vm.editorIsTarget()
        XCTAssertEqual(starts, 0)
        vm.closed()
        preference = 1
        vm.opened()
        vm.editorIsTarget()
        XCTAssertEqual(starts, 1)
    }

    func testNoStartWhenThePreferenceReadsZeroOrIsMissing() async {
        for value in [0, nil] {
            preference = value
            let vm = makeModel()
            vm.opened()
            vm.editorIsTarget()
            XCTAssertEqual(starts, 0)
            vm.text = "typed by hand"
            let tower = FakeScreenTower()
            tower.next(.ideasCreate, .ok(#"{"id":3}"#))
            await vm.save(tower: tower, endEditing: {}, nextTurn: {})
            XCTAssertEqual(vm.savedIdeaID, 3)
        }
    }

    func testAPreferenceThatTurnsOnLaterDoesNotStartInTheSameOpening() {
        preference = 0
        let vm = makeModel()
        vm.opened()
        vm.editorIsTarget()
        preference = 1
        vm.editorIsTarget()
        XCTAssertEqual(starts, 0)
    }

    func testNoStartAfterClose() {
        preference = 1
        let vm = makeModel()
        vm.opened()
        vm.closed()
        vm.editorIsTarget()
        XCTAssertEqual(starts, 0)
    }

    // MARK: - The text

    func testAnOpeningStartsEmpty() async {
        let vm = makeModel()
        vm.opened()
        vm.text = "  "
        await vm.save(tower: nil, endEditing: {}, nextTurn: {})
        XCTAssertNotNil(vm.error)
        vm.closed()
        XCTAssertEqual(vm.text, "", "a closed window keeps no text")
        vm.opened()
        XCTAssertNil(vm.error)
        XCTAssertNil(vm.savedIdeaID)
        XCTAssertEqual(vm.state, .editing)
    }

    func testTitleIsTheFirstNonEmptyLineCutTo80() {
        XCTAssertEqual(QuickCaptureViewModel.title(of: "\n  Buy milk \nmore"), "Buy milk")
        XCTAssertEqual(QuickCaptureViewModel.title(of: String(repeating: "a", count: 100)), String(repeating: "a", count: 80))
        XCTAssertNil(QuickCaptureViewModel.title(of: " \n\t\n"))
    }

    func testEscapeNeverDropsText() async {
        let vm = makeModel()
        vm.opened()
        XCTAssertTrue(vm.closesOnEscape)
        vm.text = " \n"
        XCTAssertTrue(vm.closesOnEscape)
        vm.text = "a"
        XCTAssertFalse(vm.closesOnEscape)
        let tower = FakeScreenTower()
        tower.next(.ideasCreate, .ok(#"{"id":3}"#))
        await vm.save(tower: tower, endEditing: {}, nextTurn: {})
        vm.text = ""
        XCTAssertFalse(vm.closesOnEscape, "only while editing")
    }

    // MARK: - The window

    func testTheWindowStartsDictationOnceItsEditorHasTheFocus() throws {
        preference = 1
        let window = makeWindow()
        let editor = try editor(in: window)
        XCTAssertTrue(window.firstResponder === editor, "the editor takes the focus by itself")
        XCTAssertEqual(starts, 0, "the window is not key yet")
        becomeKey(window)
        settle(window)
        XCTAssertEqual(starts, 1)
        window.makeFirstResponder(nil)
        settle(window)
        window.makeFirstResponder(editor)
        settle(window)
        XCTAssertEqual(starts, 1)
    }

    func testAFocusedFieldInAnotherWindowStartsNothing() throws {
        preference = 1
        _ = makeWindow()
        let other = KeyableWindow.make()
        windows.append(other)
        let field = NSTextField(frame: NSRect(x: 0, y: 0, width: 300, height: 24))
        other.contentView?.addSubview(field)
        becomeKey(other)
        other.makeFirstResponder(field)
        settle(windows[0])
        XCTAssertNotNil(controllers[0].target)
        XCTAssertEqual(starts, 0)
    }

    func testEscapeClosesOnlyTheEmptyWindow() throws {
        let window = makeWindow()
        let editor = try editor(in: window)
        editor.insertText("a", replacementRange: NSRange(location: NSNotFound, length: 0))
        settle(window)
        try pressEscape(in: window)
        XCTAssertEqual(closes, 0)
        XCTAssertEqual(editor.string, "a")
        editor.insertText("", replacementRange: NSRange(location: 0, length: 1))
        settle(window)
        try pressEscape(in: window)
        XCTAssertEqual(closes, 1)
    }

    /// Text macOS is still composing is committed by Save; after a refusal
    /// the text and the focus are back in the editor, and nothing starts again.
    func testSaveCommitsComposedTextAndAFailureGivesTheEditorBack() async throws {
        preference = 1
        let tower = FakeScreenTower()
        tower.next(.ideasCreate, .failed(TowerText.daemonDown))
        let window = makeWindow(tower: tower)
        let editor = try editor(in: window)
        becomeKey(window)
        settle(window)
        editor.insertText("Buy ", replacementRange: NSRange(location: NSNotFound, length: 0))
        settle(window)
        editor.setMarkedText("milk", selectedRange: NSRange(location: 4, length: 0),
                             replacementRange: NSRange(location: NSNotFound, length: 0))
        let save = try key("\r", code: 36, modifiers: .command, in: window)
        XCTAssertTrue(window.performKeyEquivalent(with: save))
        for _ in 0..<200 where tower.calls.isEmpty || window.firstResponder !== editor {
            await withCheckedContinuation { next in DispatchQueue.main.async { next.resume() } }
        }
        settle(window)
        XCTAssertEqual(tower.calls(.ideasCreate).map { $0.params["essence"] as? String }, ["Buy milk"])
        XCTAssertEqual(editor.string, "Buy milk")
        XCTAssertFalse(editor.hasMarkedText())
        XCTAssertTrue(editor.isEditable)
        XCTAssertTrue(window.firstResponder === editor)
        XCTAssertEqual(starts, 1)
    }

    func testAClosedWindowIsReleased() {
        weak var closed: NSWindow?
        autoreleasepool {
            let window = makeWindow()
            closed = window
            becomeKey(window)
            settle(window)
            window.close()
            window.contentView = nil
            windows = []
        }
        RunLoop.main.run(mode: .default, before: Date())
        XCTAssertNil(closed)
    }

    // MARK: - Helpers

    private func makeModel() -> QuickCaptureViewModel {
        QuickCaptureViewModel(
            preference: { [weak self] in self?.preference },
            startDictation: { [weak self] in
                self?.starts += 1
                return true
            }
        )
    }

    /// The window's real content over a controller that reaches no system.
    private func makeWindow(tower: FakeScreenTower? = nil) -> NSWindow {
        let dictation = MacDictation(
            isAvailable: { true },
            send: { [weak self] in
                self?.starts += 1
                return true
            },
            preference: { [weak self] in self?.preference },
            openSettings: {}
        )
        let controller = DictationMicController(dictation: dictation) { [weak self] work in self?.turns.append(work) }
        controller.start()
        controllers.append(controller)
        let window = KeyableWindow.make()
        windows.append(window)
        window.contentView = NSHostingView(rootView: QuickCaptureContent(
            mic: controller, tower: { tower }, close: { [weak self] in self?.closes += 1 }, openIdea: { _ in }
        ))
        settle(window)
        return window
    }

    private func editor(in window: NSWindow) throws -> NSTextView {
        func find(_ view: NSView) -> NSTextView? {
            (view as? NSTextView) ?? view.subviews.lazy.compactMap(find).first
        }
        return try XCTUnwrap(window.contentView.flatMap(find))
    }

    private func becomeKey(_ window: NSWindow) {
        (window as? KeyableWindow)?.isKey = true
        NotificationCenter.default.post(name: NSWindow.didBecomeKeyNotification, object: window)
    }

    private func pressEscape(in window: NSWindow) throws {
        let event = try key("\u{1B}", code: 53, in: window)
        window.firstResponder?.keyDown(with: event)
        settle(window)
    }

    private func key(
        _ characters: String, code: UInt16, modifiers: NSEvent.ModifierFlags = [], in window: NSWindow
    ) throws -> NSEvent {
        try XCTUnwrap(NSEvent.keyEvent(
            with: .keyDown, location: .zero, modifierFlags: modifiers, timestamp: 0, windowNumber: window.windowNumber,
            context: nil, characters: characters, charactersIgnoringModifiers: characters, isARepeat: false, keyCode: code
        ))
    }

    /// Runs what is already due: SwiftUI's updates and the controller's turns.
    private func settle(_ window: NSWindow) {
        for _ in 0..<5 {
            window.contentView?.layoutSubtreeIfNeeded()
            RunLoop.main.run(mode: .default, before: Date())
            while !turns.isEmpty { turns.removeFirst()() }
        }
    }
}

/// Says it is key when the test does: a test window is never ordered in.
private final class KeyableWindow: NSWindow {
    var isKey = false
    override var isKeyWindow: Bool { isKey }

    static func make() -> KeyableWindow {
        let window = KeyableWindow(
            contentRect: NSRect(x: 0, y: 0, width: 360, height: 260), styleMask: [.titled], backing: .buffered, defer: true
        )
        window.isReleasedWhenClosed = false
        return window
    }
}
