import AppKit
import SwiftUI
@testable import WatchtowerDesktop
import WatchtowerCore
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
    private var models: [QuickCaptureViewModel] = []
    /// Whether macOS accepts a start.
    private var accepts = true
    private let suite = "quick-capture-tests-\(UUID().uuidString)"
    private lazy var defaults = UserDefaults(suiteName: suite) ?? .standard
    private static let noRange = NSRange(location: NSNotFound, length: 0)

    override func tearDown() async throws {
        models = []
        defaults.removePersistentDomain(forName: suite)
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
        vm.closed(vm.opening)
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
            await save(vm, tower)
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

    /// The controller refuses while another window has the keyboard.
    func testARefusedStartStaysDue() {
        preference = 1
        accepts = false
        let vm = makeModel()
        vm.opened()
        vm.editorIsTarget()
        XCTAssertEqual(starts, 0)
        accepts = true
        vm.editorIsTarget()
        vm.editorIsTarget()
        XCTAssertEqual(starts, 1)
    }

    func testNoStartAfterClose() {
        preference = 1
        let vm = makeModel()
        vm.opened()
        vm.closed(vm.opening)
        vm.editorIsTarget()
        XCTAssertEqual(starts, 0)
    }

    // MARK: - The text

    /// Also what the close timer watches: an idea id left behind would close the next opening.
    func testAClosedWindowKeepsNothing() async {
        let vm = makeModel()
        vm.opened()
        vm.text = "Buy milk"
        let tower = FakeScreenTower()
        tower.next(.ideasCreate, .ok(#"{"id":3}"#))
        await save(vm, tower)
        XCTAssertEqual(vm.savedIdeaID, 3)
        vm.closed(vm.opening)
        XCTAssertNil(vm.savedIdeaID)
        XCTAssertEqual(vm.state, .editing)
        XCTAssertEqual(vm.text, "")

        vm.opened()
        XCTAssertNil(vm.startSaving())
        XCTAssertNotNil(vm.error)
        vm.closed(vm.opening)
        XCTAssertNil(vm.error)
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
        await save(vm, tower)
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
        editor.insertText("a", replacementRange: Self.noRange)
        settle(window)
        try pressEscape(in: window)
        XCTAssertEqual(closes, 0)
        XCTAssertEqual(editor.string, "a")
        editor.insertText("", replacementRange: NSRange(location: 0, length: 1))
        settle(window)
        try pressEscape(in: window)
        XCTAssertEqual(closes, 1)
    }

    /// The first phrase is still being composed, so nothing is committed yet.
    func testEscapeDuringTheFirstPhraseKeepsTheWindow() throws {
        let window = makeWindow()
        let editor = try editor(in: window)
        compose("Buy milk", in: editor)
        settle(window)
        try pressEscape(in: window)
        XCTAssertEqual(closes, 0)
    }

    /// The window is drawn again while a phrase is composed: the text changed
    /// just before, and the mic leaves when the app loses the keyboard.
    func testARedrawKeepsComposedText() throws {
        preference = 1
        let window = makeWindow()
        let editor = try editor(in: window)
        becomeKey(window)
        settle(window)
        compose("Buy milk", in: editor)
        settle(window)
        editor.insertText("Buy milk ", replacementRange: Self.noRange)
        compose("and bread", in: editor)
        resignKey(window)
        settle(window)
        XCTAssertNil(controllers[0].target)
        XCTAssertEqual(editor.string, "Buy milk and bread")
        XCTAssertTrue(editor.hasMarkedText())
        XCTAssertEqual(models[0].text, "Buy milk and bread", "the placeholder and Esc go by this text")
        XCTAssertNotNil(editor.textLayoutManager, "still TextKit 2")
    }

    /// Text macOS is still composing is saved too; after a refusal the text
    /// and the focus are back in the editor, and nothing starts again.
    func testSaveCommitsComposedTextAndAFailureGivesTheEditorBack() async throws {
        preference = 1
        let tower = FakeScreenTower()
        tower.next(.ideasCreate, .failed(TowerText.daemonDown))
        let window = makeWindow(tower: tower)
        await settleTurns(window)
        let editor = try editor(in: window)
        becomeKey(window)
        await settleTurns(window)
        editor.insertText("Buy ", replacementRange: Self.noRange)
        await settleTurns(window)
        compose("milk", in: editor)
        try pressSave(in: window)
        await untilObserved { self.models[0].error != nil }
        await settleTurns(window)
        XCTAssertEqual(essences(tower), ["Buy milk"])
        XCTAssertEqual(editor.string, "Buy milk")
        XCTAssertFalse(editor.hasMarkedText())
        XCTAssertTrue(editor.isEditable)
        XCTAssertTrue(window.firstResponder === editor)
        XCTAssertEqual(starts, 1)
    }

    /// macOS may type the last phrase once more when dictation ends.
    func testAPhraseTypedAgainAfterSaveIsNotDoubled() async throws {
        let tower = FakeScreenTower()
        tower.next(.ideasCreate, .failed(TowerText.daemonDown))
        let window = makeWindow(tower: tower)
        await settleTurns(window)
        let editor = try editor(in: window)
        editor.insertText("Buy ", replacementRange: Self.noRange)
        await settleTurns(window)
        compose("milk", in: editor)
        try pressSave(in: window)
        editor.insertText("milk", replacementRange: Self.noRange)
        await untilObserved { self.models[0].error != nil }
        await settleTurns(window)
        XCTAssertEqual(essences(tower), ["Buy milk"])
        XCTAssertEqual(editor.string, "Buy milk")
    }

    /// Save takes the text in the press: ⌘↩ and then ⌘W loses nothing.
    func testClosingRightAfterThePressStillSaves() async throws {
        let sent = expectation(description: "ideas.create")
        let tower = FakeScreenTower()
        tower.onOK = { _, _ in sent.fulfill() }
        let window = makeWindow(tower: tower)
        await settleTurns(window)
        let editor = try editor(in: window)
        editor.insertText("Buy ", replacementRange: Self.noRange)
        compose("milk", in: editor)
        try pressSave(in: window)
        _ = closeWindow(window)
        await fulfillment(of: [sent], timeout: 5)
        XCTAssertEqual(essences(tower), ["Buy milk"])
    }

    func testAnEmptySaveKeepsTheEditorReady() async throws {
        let window = makeWindow()
        await settleTurns(window)
        let editor = try editor(in: window)
        try pressSave(in: window)
        await untilObserved { self.models[0].error != nil }
        await settleTurns(window)
        XCTAssertEqual(models[0].error, "Nothing to save.")
        XCTAssertTrue(window.firstResponder === editor)
        XCTAssertTrue(editor.isEditable)
    }

    func testASaveWithoutADaemonGivesTheEditorBack() async throws {
        let window = makeWindow(tower: nil)
        await settleTurns(window)
        let editor = try editor(in: window)
        editor.insertText("Buy milk", replacementRange: Self.noRange)
        await settleTurns(window)
        try pressSave(in: window)
        await untilObserved { self.models[0].error != nil }
        await settleTurns(window)
        XCTAssertEqual(editor.string, "Buy milk")
        XCTAssertTrue(window.firstResponder === editor)
        XCTAssertTrue(editor.isEditable)
    }

    /// The scene may keep its content between openings: after a save the next
    /// opening is an empty editor with the focus and its own start.
    func testAWindowReopenedAfterASaveStartsAnew() async throws {
        preference = 1
        let tower = FakeScreenTower()
        tower.next(.ideasCreate, .ok(#"{"id":3}"#))
        let window = makeWindow(tower: tower)
        becomeKey(window)
        await settleTurns(window)
        XCTAssertEqual(starts, 1)
        try editor(in: window).insertText("Buy milk", replacementRange: Self.noRange)
        await settleTurns(window)
        try pressSave(in: window)
        await untilObserved { self.models[0].savedIdeaID != nil }
        await settleTurns(window)
        XCTAssertNil(findEditor(in: window), "the saved state is on screen")

        let content = closeWindow(window)
        await settleTurns(window)
        XCTAssertNil(models[0].savedIdeaID, "a saved idea left behind closes the next opening")
        window.contentView = content
        becomeKey(window)
        await settleTurns(window)
        let reopened = try editor(in: window)
        XCTAssertEqual(reopened.string, "")
        XCTAssertTrue(window.firstResponder === reopened)
        XCTAssertEqual(starts, 2)
    }

    /// The same without a save: the scene may even keep the same text view.
    func testAReopenedWindowStartsAgain() async throws {
        preference = 1
        let window = makeWindow()
        becomeKey(window)
        await settleTurns(window)
        try editor(in: window).insertText("Buy milk", replacementRange: Self.noRange)
        await settleTurns(window)
        window.contentView = closeWindow(window)
        becomeKey(window)
        await settleTurns(window)
        let reopened = try editor(in: window)
        XCTAssertEqual(reopened.string, "")
        XCTAssertTrue(window.firstResponder === reopened)
        XCTAssertEqual(starts, 2)
    }

    func testARefusedStartIsTriedAgainWhenTheWindowIsKeyAgain() throws {
        preference = 1
        accepts = false
        let window = makeWindow()
        becomeKey(window)
        settle(window)
        XCTAssertEqual(starts, 0)
        accepts = true
        resignKey(window)
        settle(window)
        XCTAssertEqual(starts, 0)
        becomeKey(window)
        settle(window)
        XCTAssertEqual(starts, 1)
    }

    /// Learn's step: the only phrase is still composed when Save ends dictation.
    func testDictationCommittedOnlyBySaveCountsAsUsed() async throws {
        preference = 1
        let window = makeWindow(tower: nil)
        await settleTurns(window)
        let editor = try editor(in: window)
        becomeKey(window)
        await settleTurns(window)
        XCTAssertEqual(starts, 1)
        XCTAssertFalse(defaults.bool(forKey: LearnInputs.dictationUsedKey))
        compose("Buy milk", in: editor)
        try pressSave(in: window)
        await untilObserved { self.models[0].error != nil }
        XCTAssertTrue(defaults.bool(forKey: LearnInputs.dictationUsedKey))
    }

    /// Save ends dictation even with nothing to save; a phrase that lands then stays.
    func testAnEmptySaveEndsDictationAndKeepsALatePhrase() async throws {
        preference = 1
        let window = makeWindow()
        await settleTurns(window)
        let editor = try editor(in: window)
        becomeKey(window)
        await settleTurns(window)
        XCTAssertEqual(starts, 1)
        try pressSave(in: window)
        XCTAssertFalse(window.firstResponder === editor, "the lost focus ends dictation")
        editor.insertText("Buy milk", replacementRange: Self.noRange)
        await settleTurns(window)
        XCTAssertEqual(editor.string, "Buy milk")
        XCTAssertEqual(models[0].text, "Buy milk")
        XCTAssertTrue(window.firstResponder === editor)
        XCTAssertEqual(starts, 1)
    }

    /// The start was refused, so it was still due when Save was pressed.
    func testAnEmptySaveStartsNoDictation() async throws {
        preference = 1
        accepts = false
        let window = makeWindow()
        becomeKey(window)
        await settleTurns(window)
        accepts = true
        try pressSave(in: window)
        await settleTurns(window)
        XCTAssertTrue(window.firstResponder === (try editor(in: window)))
        XCTAssertEqual(starts, 0)
    }

    /// Both texts are empty, so only the opening tells them apart.
    func testUndoDoesNotReachThePreviousOpening() async throws {
        let window = makeWindow()
        await settleTurns(window)
        let first = try editor(in: window)
        first.insertText("Buy milk", replacementRange: Self.noRange)
        await settleTurns(window)
        first.insertText("", replacementRange: NSRange(location: 0, length: 8))
        await settleTurns(window)
        XCTAssertEqual(first.undoManager?.canUndo, true)
        window.contentView = closeWindow(window)
        await settleTurns(window)
        let reopened = try editor(in: window)
        XCTAssertEqual(reopened.string, "")
        XCTAssertEqual(reopened.undoManager?.canUndo, false)
    }

    func testAFailedSaveOfAClosedWindowIsInTheReopenedEditor() async throws {
        let window = makeWindow(tower: nil)
        await settleTurns(window)
        try editor(in: window).insertText("Buy milk", replacementRange: Self.noRange)
        try pressSave(in: window)
        let content = closeWindow(window)
        await settleTurns(window)
        window.contentView = content
        await settleTurns(window)
        let reopened = try editor(in: window)
        XCTAssertEqual(reopened.string, "Buy milk")
        XCTAssertNotNil(models[0].error)
        XCTAssertTrue(window.firstResponder === reopened)
        XCTAssertTrue(reopened.isEditable)
    }

    /// Nothing says that the scene keeps its content: the text outlives it.
    func testAFailedSaveOfAClosedWindowIsInNewContent() async throws {
        preference = 1
        let closed = makeWindow()
        await settleTurns(closed)
        try editor(in: closed).insertText("Buy milk", replacementRange: Self.noRange)
        try pressSave(in: closed)
        _ = closeWindow(closed)
        await settleTurns(closed)
        let window = host(models[0], controllers[0])
        becomeKey(window)
        await settleTurns(window)
        XCTAssertEqual(try editor(in: window).string, "Buy milk")
        XCTAssertEqual(models[0].error, "Failed to save idea: \(TowerText.daemonDown)")
        XCTAssertNotNil(controllers[0].target)
        XCTAssertEqual(starts, 0)
    }

    /// SwiftUI does not promise that old content disappears before new content appears.
    func testOldContentThatDisappearsLateLeavesTheNewOpeningAlone() async throws {
        preference = 1
        let old = makeWindow()
        await settleTurns(old)
        let window = host(models[0], controllers[0])
        await settleTurns(window)
        let editor = try editor(in: window)
        editor.insertText("Buy milk", replacementRange: Self.noRange)
        await settleTurns(window)
        _ = closeWindow(old)
        await settleTurns(old)
        becomeKey(window)
        await settleTurns(window)
        XCTAssertEqual(editor.string, "Buy milk")
        XCTAssertEqual(models[0].text, "Buy milk")
        XCTAssertEqual(starts, 1, "its start is still due")
    }

    /// Old content that is still there may get macOS's last words late: they belong to no opening any more.
    func testALateChangeInAnOldOpeningsEditorLeavesTheNewTextAlone() async throws {
        let old = makeWindow()
        await settleTurns(old)
        let late = try editor(in: old)
        let window = host(models[0], controllers[0])
        await settleTurns(window)
        try editor(in: window).insertText("Buy milk", replacementRange: Self.noRange)
        await settleTurns(window)
        late.insertText("Old words", replacementRange: Self.noRange)
        await settleTurns(window)
        XCTAssertEqual(models[0].text, "Buy milk")
        XCTAssertEqual(try editor(in: window).string, "Buy milk")
    }

    /// A save of the last opening fails while a phrase is composed in this one: its text comes back above the phrase.
    func testAFailedSavesTextSurvivesAPhraseBeingComposed() async throws {
        let window = makeWindow()
        await settleTurns(window)
        let model = models[0]
        model.text = "Buy bread"
        let draft = try XCTUnwrap(model.startSaving())
        model.closed(model.opening)
        window.contentView = nil
        let next = host(model, controllers[0])
        await settleTurns(next)
        let editor = try editor(in: next)
        compose("milk", in: editor)
        await settleTurns(next)
        XCTAssertTrue(editor.hasMarkedText())
        await model.send(draft, through: nil)
        await settleTurns(next)
        XCTAssertEqual(model.text, "Buy bread\n\nmilk")
        XCTAssertEqual(editor.string, "Buy bread\n\nmilk")
        XCTAssertFalse(editor.hasMarkedText())
    }

    /// Learn's step: the window loses the keyboard while the only phrase is still composed.
    func testAPhraseStillComposedWhenTheWindowLosesTheKeyboardCountsAsUsed() async throws {
        preference = 1
        let window = makeWindow()
        becomeKey(window)
        await settleTurns(window)
        XCTAssertEqual(starts, 1)
        XCTAssertFalse(defaults.bool(forKey: LearnInputs.dictationUsedKey))
        compose("Buy milk", in: try editor(in: window))
        resignKey(window)
        await settleTurns(window)
        XCTAssertTrue(defaults.bool(forKey: LearnInputs.dictationUsedKey))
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
            startDictation: { [weak self] in self?.send() ?? false }
        )
    }

    /// The system's answer to a start; `starts` counts the accepted ones.
    private func send() -> Bool {
        if accepts { starts += 1 }
        return accepts
    }

    private func save(_ vm: QuickCaptureViewModel, _ tower: FakeScreenTower) async {
        if let draft = vm.startSaving() { await vm.send(draft, through: tower) }
    }

    /// The window's real content over a controller that reaches no system.
    private func makeWindow(tower: FakeScreenTower? = nil) -> NSWindow {
        let dictation = MacDictation(
            isAvailable: { true },
            send: { [weak self] in self?.send() ?? false },
            preference: { [weak self] in self?.preference },
            openSettings: { true }
        )
        let controller = DictationMicController(dictation: dictation, defaults: defaults) { [weak self] work in
            self?.turns.append(work)
        }
        controller.start()
        controllers.append(controller)
        let model = QuickCaptureViewModel(mic: controller)
        models.append(model)
        return host(model, controller, tower: tower)
    }

    /// New content in a new window, as the scene may build it at any opening.
    private func host(_ model: QuickCaptureViewModel, _ controller: DictationMicController, tower: FakeScreenTower? = nil) -> NSWindow {
        let window = KeyableWindow.make()
        windows.append(window)
        window.contentView = NSHostingView(rootView: QuickCaptureContent(
            viewModel: model, mic: controller, tower: { tower }, close: { [weak self] in self?.closes += 1 }, openIdea: { _ in }
        ))
        settle(window)
        return window
    }

    private func editor(in window: NSWindow) throws -> NSTextView {
        try XCTUnwrap(findEditor(in: window))
    }

    private func findEditor(in window: NSWindow) -> NSTextView? {
        func find(_ view: NSView) -> NSTextView? {
            (view as? NSTextView) ?? view.subviews.lazy.compactMap(find).first
        }
        return window.contentView.flatMap(find)
    }

    private func becomeKey(_ window: NSWindow) {
        (window as? KeyableWindow)?.isKey = true
        NotificationCenter.default.post(name: NSWindow.didBecomeKeyNotification, object: window)
    }

    private func resignKey(_ window: NSWindow) {
        (window as? KeyableWindow)?.isKey = false
        NotificationCenter.default.post(name: NSWindow.didResignKeyNotification, object: window)
    }

    /// Closes the window. Its content may be put back, as a scene that keeps it would do.
    private func closeWindow(_ window: NSWindow) -> NSView? {
        let content = window.contentView
        window.close()
        window.contentView = nil
        return content
    }

    /// Text macOS is still composing, as dictation or an input method marks it.
    private func compose(_ text: String, in editor: NSTextView) {
        editor.setMarkedText(text, selectedRange: NSRange(location: text.utf16.count, length: 0), replacementRange: Self.noRange)
    }

    private func pressSave(in window: NSWindow) throws {
        XCTAssertTrue(window.performKeyEquivalent(with: try key("\r", code: 36, modifiers: .command, in: window)))
    }

    private func essences(_ tower: FakeScreenTower) -> [String?] {
        tower.calls(.ideasCreate).map { $0.params["essence"] as? String }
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

    /// `settle` in an async test, where a nested run loop leaves the main queue waiting: the queue runs between.
    private func settleTurns(_ window: NSWindow) async {
        for _ in 0..<5 {
            settle(window)
            await withCheckedContinuation { next in DispatchQueue.main.async { next.resume() } }
        }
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
