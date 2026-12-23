import AppKit
@testable import WatchtowerCore
@testable import WatchtowerDesktop
import XCTest

/// The controller follows the key window's focus. Key changes are posted as
/// AppKit posts them, because a test window is never ordered in; focus
/// changes are real. The next main-loop turn is a queue the test runs.
@MainActor
final class DictationMicControllerTests: XCTestCase {
    private var turns: [@MainActor () -> Void] = []
    private var sends = 0
    private var accepts = true
    private var controllers: [DictationMicController] = []
    private var windows: [NSWindow] = []
    private var defaults = UserDefaults.standard
    private var suite = ""

    override func setUp() async throws {
        try await super.setUp()
        suite = "DictationMicControllerTests-\(UUID().uuidString)"
        defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
    }

    override func tearDown() async throws {
        controllers.forEach { $0.stop() }
        controllers = []
        turns = []
        windows.forEach { $0.close() }
        windows = []
        defaults.removePersistentDomain(forName: suite)
        try await super.tearDown()
    }

    // MARK: - The target

    func testFocusChangeSetsTheTargetOnTheNextTurn() {
        let controller = makeController()
        let (window, first, _) = makeKeyWindow()
        runTurns()
        window.makeFirstResponder(first)
        XCTAssertNil(controller.target, "a field editor is not in its field yet")
        runTurns()
        XCTAssertTrue(controller.target?.anchor === first)
    }

    func testAResolveForAnOlderFocusIsDropped() {
        let controller = makeController()
        let (window, first, second) = makeKeyWindow()
        runTurns()
        window.makeFirstResponder(first)
        let older = turns
        XCTAssertFalse(older.isEmpty)
        turns = []
        window.makeFirstResponder(second)
        older.forEach { $0() }
        XCTAssertNil(controller.target, "the older focus publishes nothing")
        runTurns()
        XCTAssertTrue(controller.target?.anchor === second)
    }

    func testClosingTheWindowClearsTheTargetAndLeavesNoReference() {
        let controller = makeController()
        weak var closed: NSWindow?
        autoreleasepool {
            let (window, first, _) = makeKeyWindow()
            closed = window
            window.makeFirstResponder(first)
            runTurns()
            XCTAssertNotNil(controller.target)
            XCTAssertTrue(controller.startInTarget(), "a watched start must not keep the window either")
            window.close()
            XCTAssertNil(controller.target)
            windows = []
        }
        XCTAssertNil(closed)
    }

    func testLosingKeyClearsTheTarget() {
        let controller = makeController()
        let (window, first, second) = makeKeyWindow()
        window.makeFirstResponder(first)
        runTurns()
        XCTAssertNotNil(controller.target)
        resignKey(window)
        runTurns()
        XCTAssertNil(controller.target)
        window.makeFirstResponder(second)
        XCTAssertTrue(turns.isEmpty, "a window that is not key is not observed")
        becomeKey(window)
        runTurns()
        XCTAssertTrue(controller.target?.anchor === second)
    }

    /// The controller's half of the mic's own popover: AppKit resigns the
    /// field's window first, then makes the popover key.
    func testTheTargetStaysWhileAnOwnedWindowIsKey() {
        let controller = makeController()
        let (window, first, _) = makeKeyWindow()
        window.makeFirstResponder(first)
        runTurns()
        let popover = makeWindow()
        controller.ownsWindow = { $0 === popover }
        resignKey(window)
        becomeKey(popover)
        runTurns()
        XCTAssertTrue(controller.target?.anchor === first)
        resignKey(popover)
        runTurns()
        XCTAssertNil(controller.target, "the app lost the keyboard from the popover")
    }

    /// It closes without a resign, and nothing else takes the keyboard.
    func testClosingAnOwnedKeyWindowClearsTheTarget() {
        let (controller, window, first, _) = focusedController()
        let popover = makeWindow()
        controller.ownsWindow = { $0 === popover }
        resignKey(window)
        becomeKey(popover)
        runTurns()
        XCTAssertTrue(controller.target?.anchor === first)
        popover.close()
        runTurns()
        XCTAssertNil(controller.target)
    }

    /// An editor is locked and unlocked in place, with the focus in it.
    func testLockingAFocusedTextClearsTheTargetUntilItIsUnlocked() {
        let controller = makeController()
        let (window, text) = makeKeyWindowWithText()
        window.makeFirstResponder(text)
        runTurns()
        XCTAssertTrue(controller.target?.view === text)
        text.isEditable = false
        runTurns()
        XCTAssertNil(controller.target)
        XCTAssertTrue(window.firstResponder === text, "the focus did not move")
        text.isEditable = true
        runTurns()
        XCTAssertTrue(controller.target?.view === text)
    }

    func testATextWithoutTheFocusIsNotWatchedForLocking() {
        let controller = makeController()
        let (window, text) = makeKeyWindowWithText()
        for leave in [{ _ = window.makeFirstResponder(nil) }, { controller.stop() }, { window.close() }] {
            controller.start()
            becomeKey(window)
            window.makeFirstResponder(text)
            runTurns()
            XCTAssertNotNil(controller.target)
            leave()
            runTurns()
            text.isEditable = false
            XCTAssertTrue(turns.isEmpty)
            text.isEditable = true
            turns = []
        }
    }

    func testAMissingSelectorObservesNothing() {
        let controller = makeController(available: false)
        let (window, first, _) = makeKeyWindow()
        window.makeFirstResponder(first)
        XCTAssertTrue(turns.isEmpty)
        XCTAssertNil(controller.target)
        XCTAssertFalse(controller.startInTarget())
        XCTAssertFalse(controller.dictation.start())
        XCTAssertEqual(sends, 0)
    }

    func testStopRemovesTheObservers() {
        let controller = makeController()
        let (window, first, second) = makeKeyWindow()
        window.makeFirstResponder(first)
        runTurns()
        controller.stop()
        XCTAssertNil(controller.target)
        window.makeFirstResponder(second)
        becomeKey(window)
        XCTAssertTrue(turns.isEmpty)
    }

    // MARK: - Starting

    func testStartInTargetSendsOnce() {
        let (controller, _, _, _) = focusedController()
        XCTAssertTrue(controller.startInTarget())
        XCTAssertEqual(sends, 1)
    }

    func testStartWithoutATargetSendsNothing() {
        let controller = makeController()
        XCTAssertFalse(controller.startInTarget())
        XCTAssertEqual(sends, 0)
    }

    /// The action goes to the key window, which is the popover then.
    func testStartWhileAnOwnedWindowIsKeySendsNothing() {
        let (controller, window, first, _) = focusedController()
        let popover = makeWindow()
        controller.ownsWindow = { $0 === popover }
        resignKey(window)
        becomeKey(popover)
        runTurns()
        XCTAssertTrue(controller.target?.anchor === first)
        XCTAssertFalse(controller.startInTarget())
        XCTAssertEqual(sends, 0)
        resignKey(popover)
        becomeKey(window)
        runTurns()
        XCTAssertTrue(controller.startInTarget())
        XCTAssertEqual(sends, 1)
    }

    /// The action goes to the first responder, so a target whose focus has
    /// already moved on (to a password, say) starts nothing.
    func testStartAfterTheFocusMovedOnSendsNothing() {
        let (controller, window, first, _) = focusedController()
        let secret = NSSecureTextField(frame: NSRect(x: 10, y: 80, width: 300, height: 24))
        window.contentView?.addSubview(secret)
        window.makeFirstResponder(secret)
        XCTAssertTrue(controller.target?.anchor === first, "the next turn has not come")
        XCTAssertFalse(controller.startInTarget())
        XCTAssertEqual(sends, 0)
    }

    // MARK: - Learn

    func testGrowthAfterAnAcceptedStartSetsLearn() throws {
        let (controller, _, _, _) = focusedController()
        controller.startInTarget()
        XCTAssertFalse(learned)
        try type("hello", in: controller)
        XCTAssertTrue(learned)
    }

    func testNoGrowthLeavesLearnUnset() {
        let (controller, window, _, _) = focusedController()
        controller.startInTarget()
        window.makeFirstResponder(nil)
        runTurns()
        XCTAssertNil(controller.target)
        XCTAssertFalse(learned)
    }

    func testARefusedStartNeverCounts() throws {
        let (controller, _, _, _) = focusedController()
        accepts = false
        XCTAssertFalse(controller.startInTarget())
        XCTAssertEqual(sends, 1)
        try type("hello", in: controller)
        XCTAssertFalse(learned)
    }

    func testGrowthCountsEvenWhenTheFieldIsClearedAfterwards() throws {
        let (controller, window, _, _) = focusedController()
        controller.startInTarget()
        try type("hello", in: controller)
        try XCTUnwrap(controller.target?.view as? NSTextView).string = ""
        window.makeFirstResponder(nil)
        runTurns()
        XCTAssertTrue(learned)
    }

    func testGrowthInAnotherFieldDoesNotCount() throws {
        let (controller, window, _, second) = focusedController()
        controller.startInTarget()
        window.makeFirstResponder(second)
        // Both fields edit with the window's one field editor. Typed before
        // the next turn, then after it.
        try XCTUnwrap(second.currentEditor() as? NSTextView)
            .insertText("hello", replacementRange: NSRange(location: NSNotFound, length: 0))
        XCTAssertFalse(learned)
        runTurns()
        try type(" again", in: controller)
        XCTAssertFalse(learned)
    }

    // MARK: - Helpers

    private var learned: Bool { defaults.bool(forKey: LearnInputs.dictationUsedKey) }

    private func makeController(available: Bool = true) -> DictationMicController {
        let dictation = MacDictation(
            isAvailable: { available },
            send: { [weak self] in
                guard let self else { return false }
                sends += 1
                return accepts
            },
            preference: { nil },
            openSettings: { true }
        )
        let controller = DictationMicController(dictation: dictation, defaults: defaults) { [weak self] work in
            self?.turns.append(work)
        }
        controller.start()
        controllers.append(controller)
        return controller
    }

    /// A started controller whose target is the first of two fields.
    private func focusedController() -> (DictationMicController, NSWindow, NSTextField, NSTextField) {
        let controller = makeController()
        let (window, first, second) = makeKeyWindow()
        window.makeFirstResponder(first)
        runTurns()
        XCTAssertTrue(controller.target?.anchor === first)
        return (controller, window, first, second)
    }

    private func makeWindow() -> NSWindow {
        let window = NSWindow(
            contentRect: NSRect(x: 0, y: 0, width: 320, height: 120), styleMask: [.titled], backing: .buffered, defer: true
        )
        window.isReleasedWhenClosed = false
        windows.append(window)
        return window
    }

    private func makeKeyWindow() -> (NSWindow, NSTextField, NSTextField) {
        let window = makeWindow()
        let first = NSTextField(frame: NSRect(x: 10, y: 10, width: 300, height: 24))
        let second = NSTextField(frame: NSRect(x: 10, y: 40, width: 300, height: 24))
        window.contentView?.addSubview(first)
        window.contentView?.addSubview(second)
        becomeKey(window)
        return (window, first, second)
    }

    private func makeKeyWindowWithText() -> (NSWindow, NSTextView) {
        let window = makeWindow()
        let text = NSTextView(frame: NSRect(x: 10, y: 10, width: 300, height: 60))
        window.contentView?.addSubview(text)
        becomeKey(window)
        return (window, text)
    }

    private func becomeKey(_ window: NSWindow) {
        NotificationCenter.default.post(name: NSWindow.didBecomeKeyNotification, object: window)
    }

    private func resignKey(_ window: NSWindow) {
        NotificationCenter.default.post(name: NSWindow.didResignKeyNotification, object: window)
    }

    private func runTurns() {
        while !turns.isEmpty { turns.removeFirst()() }
    }

    private func type(_ text: String, in controller: DictationMicController) throws {
        try XCTUnwrap(controller.target?.view as? NSTextView)
            .insertText(text, replacementRange: NSRange(location: NSNotFound, length: 0))
    }
}
