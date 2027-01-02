@testable import ChatUI
import Observation
import QuartzCore
import SwiftUI
import UIKit
import UniformTypeIdentifiers
import XCTest
@testable import WatchtowerMobile

/// The phone's composer field (#2833 §4.7), through the real `ChatComposerField` in a window: a long paste or long
/// link becomes a chip (the binding keeps the expanded text), an image paste is as before, the real caret reaches
/// the picker, Return continues a list, one Backspace removes a chip, and every edit the field makes itself is one
/// undo step (shake to undo). A named pasteboard keeps the tests off the general one.
@MainActor
final class ChatComposerPhoneTests: XCTestCase {
    @Observable
    final class Box {
        var text = ""
        var cursor: (String, Int)?
        var pasted: [String] = []
        /// Another draft's key (a conversation switch); nil: the test's key.
        var key: String?

        func report(_ text: String, _ caret: Int) {
            cursor = (text, caret)
        }
    }

    private struct Host: View {
        @Bindable var box: Box
        let key: String
        let takesFiles: Bool

        var body: some View {
            ChatComposerField(
                text: $box.text, isStreaming: false,
                config: ChatComposerFieldConfig(placeholder: "Message", chipsKey: box.key ?? key),
                onSend: {},
                onPasteData: takesFiles ? { _, name in box.pasted.append(name); return true } : nil,
                onCursorChange: box.report
            )
        }
    }

    private var pasteboard: UIPasteboard!
    private var window: UIWindow?
    private var key = ""

    override func setUp() {
        super.setUp()
        pasteboard = UIPasteboard.withUniqueName()
        key = "test.phone.\(UUID().uuidString)"
    }

    override func tearDown() {
        if let pasteboard { UIPasteboard.remove(withName: pasteboard.name) }
        pasteboard = nil
        window?.isHidden = true
        window?.rootViewController = nil
        window = nil
        ComposerChipsCache.shared.remove(key)
        super.tearDown()
    }

    /// `n` lines of log.
    private func log(_ lines: Int) -> String {
        (1...lines).map { "2026-12-12 10:00:\($0) acme worker: step \($0) done" }.joined(separator: "\n")
    }

    private func host(_ box: Box, takesFiles: Bool = true) throws -> PhoneComposerUITextView {
        let scene = UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first
        let window = scene.map { UIWindow(windowScene: $0) } ?? UIWindow(frame: UIScreen.main.bounds)
        window.frame = CGRect(x: 0, y: 0, width: 390, height: 300)
        window.rootViewController = UIHostingController(rootView: Host(box: box, key: key, takesFiles: takesFiles))
        window.makeKeyAndVisible()
        self.window = window
        var found: PhoneComposerUITextView?
        XCTAssertTrue(pump { found = Self.find(in: window); return found != nil }, "the field's text view shows")
        let view = try XCTUnwrap(found)
        view.pasteboard = pasteboard
        return view
    }

    private static func find(in view: UIView) -> PhoneComposerUITextView? {
        if let view = view as? PhoneComposerUITextView { return view }
        for child in view.subviews {
            if let found = find(in: child) { return found }
        }
        return nil
    }

    /// Turns the main run loop without waiting until `until` holds, at most 20 turns.
    @discardableResult
    private func pump(until: () -> Bool = { false }) -> Bool {
        for _ in 0..<20 {
            if until() { return true }
            CATransaction.flush()
            RunLoop.main.run(mode: .default, before: .distantPast)
        }
        return until()
    }

    private func editor(_ view: PhoneComposerUITextView) throws -> PhoneComposerEditor {
        try XCTUnwrap(view.delegate as? PhoneComposerEditor)
    }

    private func pasteChip(_ view: PhoneComposerUITextView, _ text: String) {
        pasteboard.string = text
        view.paste(nil)
        pump()
    }

    // MARK: - Paste

    func testPhoneLongPasteBecomesChip() throws {
        let box = Box()
        let view = try host(box)
        pasteChip(view, log(20))

        XCTAssertEqual(view.text, "[Pasted text #1 +20 lines]")
        XCTAssertEqual(box.text, log(20), "the binding holds the expanded text")
        let pill = view.textStorage.attribute(.backgroundColor, at: 1, effectiveRange: nil)
        XCTAssertNotNil(pill, "the label is drawn as a pill")
    }

    func testPhoneLinkPasteBecomesChip() throws {
        let box = Box()
        let view = try host(box)
        let url = "https://docs.example.com/acme/runbooks/deploy-and-rollback?tab=steps"
        pasteChip(view, url)

        XCTAssertTrue(view.text.hasPrefix("[Link #1: "), view.text)
        XCTAssertEqual(box.text, url)
    }

    func testPhoneShortPasteStaysText() throws {
        let box = Box()
        let view = try host(box)
        pasteChip(view, "short note")

        XCTAssertEqual(view.text, "short note")
        XCTAssertEqual(box.text, "short note")
    }

    /// An image goes where it always went: `onPasteImages` → `onPasteData` as "Pasted image.png", no chip, no text.
    func testPhoneImagePasteUnchanged() throws {
        let box = Box()
        let view = try host(box)
        let image = UIGraphicsImageRenderer(size: CGSize(width: 4, height: 4)).image { context in
            UIColor.red.setFill()
            context.fill(CGRect(x: 0, y: 0, width: 4, height: 4))
        }
        pasteboard.setData(try XCTUnwrap(image.pngData()), forPasteboardType: UTType.png.identifier)

        view.paste(nil)
        XCTAssertTrue(pump { box.pasted.count == 1 })

        XCTAssertEqual(box.pasted, ["Pasted image.png"])
        XCTAssertEqual(view.text, "")
        XCTAssertEqual(box.text, "")
        XCTAssertNil(ComposerChipsCache.shared.chips(for: key), "an image makes no chip")
    }

    // MARK: - Caret, Return, Backspace

    func testPhoneReportsRealCaret() throws {
        let box = Box()
        let view = try host(box)
        box.text = "ab cd"
        XCTAssertTrue(pump { view.text == "ab cd" })

        view.selectedRange = NSRange(location: 2, length: 0)

        XCTAssertEqual(box.cursor?.0, "ab cd")
        XCTAssertEqual(box.cursor?.1, 2)
    }

    func testPhoneReturnContinuesList() throws {
        let box = Box()
        let view = try host(box)
        view.insertText("1. a")
        pump()

        view.insertText("\n")
        pump()

        XCTAssertEqual(view.text, "1. a\n2. ")
        XCTAssertEqual(box.text, "1. a\n2. ")
        XCTAssertEqual(view.selectedRange, NSRange(location: 8, length: 0))
    }

    /// List items, an outside tail and undo edit the text storage, which posts no change notification: past the six-line
    /// limit they still scroll to the caret (#1508).
    func testStorageEditsPastTheLimitKeepTheCaretInView() throws {
        let box = Box()
        let view = try host(box)
        view.becomeFirstResponder()
        func caretShows() -> Bool {
            guard let end = view.selectedTextRange?.end else { return false }
            let caret = view.caretRect(for: end)
            return view.isScrollEnabled && caret.minY >= view.bounds.minY - 1 && caret.maxY <= view.bounds.maxY + 1
        }
        view.insertText("- a")
        for item in 2...10 {
            view.insertText("\n")
            if item > 6 { XCTAssertTrue(pump(until: caretShows), "Return, line \(item)") } else { pump() }
            view.insertText("a")
            pump()
        }
        box.text += "\nadded\nfrom\noutside"
        XCTAssertTrue(pump { view.text.hasSuffix("outside") && caretShows() }, "an outside tail")
        view.undoManager?.undo()
        XCTAssertTrue(pump { !view.text.hasSuffix("outside") && caretShows() }, "its undo")
    }

    /// The picker opens on the `@` before the caret; Return still continues the list (Send stays on the button).
    func testPhoneReturnContinuesListWithPickerOpen() throws {
        let box = Box()
        let view = try host(box)
        view.insertText("- see @al")
        pump()
        XCTAssertEqual(box.cursor?.0, "- see @al", "the picker reads the query before the caret")

        view.insertText("\n")
        pump()

        XCTAssertEqual(box.text, "- see @al\n- ")
    }

    func testPhoneReturnOffListIsPlainNewline() throws {
        let box = Box()
        let view = try host(box)
        view.insertText("hello")
        view.insertText("\n")
        pump()

        XCTAssertEqual(box.text, "hello\n")
    }

    func testPhoneBackspaceRemovesChipWhole() throws {
        let box = Box()
        let view = try host(box)
        view.insertText("see ")
        pasteChip(view, log(20))
        XCTAssertEqual(view.text, "see [Pasted text #1 +20 lines]")

        view.deleteBackward()
        pump()

        XCTAssertEqual(view.text, "see ")
        XCTAssertEqual(box.text, "see ")
    }

    private struct SmartDeleteIsOff: Error {
        let left: String
    }

    /// UIKit's smart delete (the space before a deleted selection goes too) works only once a text view has had the
    /// keyboard in this process: a test that needs it gives the field the keyboard, whatever ran before it.
    /// Shown on a plain word first: where UIKit leaves its space, the test would pass without the fix, so it stops.
    private func turnOnSmartDelete(_ view: PhoneComposerUITextView) throws {
        view.smartInsertDeleteType = .yes
        XCTAssertTrue(view.becomeFirstResponder())
        view.insertText("see word")
        view.selectedRange = NSRange(location: 4, length: 4)
        view.deleteBackward()
        guard view.text == "see" else { throw SmartDeleteIsOff(left: view.text ?? "") }
        view.selectedRange = NSRange(location: 0, length: 3)
        view.deleteBackward()
        pump()
        XCTAssertEqual(view.text, "")
        view.undoManager?.removeAllActions()
    }

    /// A chip goes alone: smart delete must not take the space before it.
    func testPhoneBackspaceOnAChipKeepsTheSpaceBeforeIt() throws {
        let box = Box()
        let view = try host(box)
        try turnOnSmartDelete(view)
        view.insertText("see ")
        pasteChip(view, log(20))

        view.deleteBackward()
        pump()

        XCTAssertEqual(view.text, "see ")
        XCTAssertEqual(box.text, "see ")
        XCTAssertEqual(view.selectedRange, NSRange(location: 4, length: 0))
        view.undoManager?.undo()
        pump()
        XCTAssertEqual(box.text, "see " + log(20), "one undo brings the chip back")
    }

    func testPhoneCutOfAChipKeepsTheSpaceBeforeIt() throws {
        let box = Box()
        let view = try host(box)
        try turnOnSmartDelete(view)
        view.insertText("see ")
        pasteChip(view, log(20))

        view.selectedRange = NSRange(location: 4, length: (view.text as NSString).length - 4)
        view.cut(nil)
        pump()

        XCTAssertEqual(pasteboard.string, log(20))
        XCTAssertEqual(view.text, "see ")
        XCTAssertEqual(box.text, "see ")
        XCTAssertEqual(view.selectedRange, NSRange(location: 4, length: 0))
        view.undoManager?.undo()
        pump()
        XCTAssertEqual(box.text, "see " + log(20), "one undo brings the chip back")
    }

    /// Codex P2: Copy and Cut of a selection holding a chip put its text on the pasteboard, not the label; Cut
    /// leaves the rest as the draft and undoes in one step.
    func testPhoneCopyAndCutExpandTheChip() throws {
        let box = Box()
        let view = try host(box)
        view.insertText("see ")
        pasteChip(view, log(20))
        let all = NSRange(location: 0, length: ((view.text ?? "") as NSString).length)

        view.selectedRange = all
        pasteboard.string = ""
        view.copy(nil)
        XCTAssertEqual(pasteboard.string, "see " + log(20))
        XCTAssertEqual(view.text, "see [Pasted text #1 +20 lines]", "Copy leaves the field as it is")

        // No chip: the hook declines, so UIKit's own copy runs (not called here: it writes the general pasteboard).
        XCTAssertNil(view.expandedSelection?(NSRange(location: 1, length: 2)), "no chip: UIKit's own copy")

        view.selectedRange = NSRange(location: 4, length: all.length - 4)
        view.cut(nil)
        pump()
        XCTAssertEqual(pasteboard.string, log(20))
        XCTAssertEqual(view.text, "see ")
        XCTAssertEqual(box.text, "see ", "the model gets what is left")
        view.undoManager?.undo()
        pump()
        XCTAssertEqual(box.text, "see " + log(20), "one undo brings the chip back")
    }

    // MARK: - Over the limit

    func testPhoneOverLimitShowsAttachOnlyWithPasteData() throws {
        let big = (1...40).map { _ in String(repeating: "x", count: 1_000) }.joined(separator: "\n")
        var state = ComposerFieldState(bound: "")
        guard case .chip(let label) = state.paste(text: big, inlinePastes: false) else {
            return XCTFail("a long paste is a chip")
        }
        _ = state.edited(display: label)
        XCTAssertEqual(state.overLimitChip, 1)
        let takes: (Data, String) async -> Bool = { _, _ in true }
        func wiring(_ canAttach: Bool, attaching: Bool = false) -> ComposerFieldWiring {
            ComposerFieldWiring(state: .constant(state), bound: .constant(big), outside: .none,
                                inlinePastes: false, canAttach: canAttach, attaching: .constant(attaching))
        }

        XCTAssertTrue(ChatComposerTextInput.canAttach(1, wiring: wiring(true), onPasteData: takes))
        XCTAssertFalse(ChatComposerTextInput.canAttach(1, wiring: wiring(true), onPasteData: nil))
        XCTAssertFalse(ChatComposerTextInput.canAttach(1, wiring: wiring(false), onPasteData: takes))
        XCTAssertFalse(ChatComposerTextInput.canAttach(2, wiring: wiring(true), onPasteData: takes))
        XCTAssertFalse(ChatComposerTextInput.canAttach(1, wiring: wiring(true, attaching: true), onPasteData: takes),
                       "an attach under way hides it")

        let chip = try XCTUnwrap(state.chips.payloads[1])
        XCTAssertEqual(ComposerChipSheet.actions(for: chip, canAttach: true), [.expand, .copy, .remove, .attach])
        XCTAssertEqual(ComposerChipSheet.actions(for: chip, canAttach: false), [.expand, .copy, .remove])
    }

    /// The sheet's Attach follows the host's Send verdict (a quote can push a fitting draft over).
    func testPhoneAttachFollowsTheHostVerdict() {
        let fits = String(repeating: "x", count: 31_990)  // under the 32 000 cap alone
        var state = ComposerFieldState(bound: "")
        guard case .chip(let label) = state.paste(text: fits, inlinePastes: false) else {
            return XCTFail("a long paste is a chip")
        }
        _ = state.edited(display: label)
        let takes: (Data, String) async -> Bool = { _, _ in true }
        func wiring(_ hostOverLimit: Bool) -> ComposerFieldWiring {
            ComposerFieldWiring(state: .constant(state), bound: .constant(fits), outside: .none,
                                inlinePastes: false, canAttach: true, hostOverLimit: hostOverLimit)
        }
        XCTAssertFalse(ChatComposerTextInput.canAttach(1, wiring: wiring(false), onPasteData: takes))
        XCTAssertTrue(ChatComposerTextInput.canAttach(1, wiring: wiring(true), onPasteData: takes))
    }

    func testPhoneLinkSheetOffersOpen() throws {
        var state = ComposerFieldState(bound: "")
        _ = state.paste(text: "https://docs.example.com/acme/runbooks/deploy-and-rollback?tab=steps", inlinePastes: false)
        let chip = try XCTUnwrap(state.chips.payloads[1])
        XCTAssertEqual(ComposerChipSheet.actions(for: chip, canAttach: false), [.open, .expand, .copy, .remove])
    }

    // MARK: - Undo (carry items 1–3)

    /// Attach as file takes the label out as one undo step (carry 1).
    func testPhoneAttachRemovalIsUndoable() async throws {
        let box = Box()
        let view = try host(box)
        let big = (1...40).map { _ in String(repeating: "x", count: 1_000) }.joined(separator: "\n")
        pasteChip(view, big)
        let label = view.text ?? ""

        let editor = try editor(view)
        var guarded = false
        await editor.attach(1) { _, _ in
            guarded = editor.wiring?.attaching.wrappedValue ?? false
            return true
        }
        XCTAssertTrue(guarded, "the field's in-flight guard is set while the sheet's attach runs")
        XCTAssertEqual(editor.wiring?.attaching.wrappedValue, false)
        pump()
        XCTAssertEqual(view.text, "")
        XCTAssertEqual(box.text, "")

        view.undoManager?.undo()
        pump()
        XCTAssertEqual(view.text, label)
        XCTAssertEqual(box.text, big)
    }

    /// After an outside append (a picked mention), the field's own over-limit link taking the chip out is still an
    /// undoable step: the append's marker was used up when the view applied it (fix round 3).
    func testPhoneOverLimitAttachAfterAppendIsUndoable() async throws {
        let box = Box()
        let view = try host(box)
        let big = (1...40).map { _ in String(repeating: "x", count: 1_000) }.joined(separator: "\n")
        pasteChip(view, big)
        let label = view.text ?? ""

        box.text = big + " @Anna "
        XCTAssertTrue(pump { view.text == label + " @Anna " })

        let wiring = try XCTUnwrap(try editor(view).wiring)
        await ChatComposerField.attachOverLimit(state: wiring.state, bound: wiring.bound) { _, _ in true }
        XCTAssertTrue(pump { view.text == " @Anna " }, view.text)
        XCTAssertEqual(box.text, " @Anna ")
        XCTAssertEqual(view.undoManager?.canUndo, true)

        view.undoManager?.undo()
        pump()
        XCTAssertEqual(view.text, label + " @Anna ")
        XCTAssertEqual(box.text, big + " @Anna ")
    }

    /// Undo of the over-limit link's removal puts the caret back where it was before the removal, outside the label,
    /// so typing there keeps the chip live; redo puts back the caret the removal left (fix round 4).
    func testPhoneOverLimitAttachUndoRestoresCaret() async throws {
        let box = Box()
        let view = try host(box)
        let big = (1...40).map { _ in String(repeating: "x", count: 1_000) }.joined(separator: "\n")
        pasteChip(view, big)
        let label = view.text ?? ""
        let length = (label as NSString).length

        box.text = big + " @Anna "
        XCTAssertTrue(pump { view.text == label + " @Anna " })
        let before = view.selectedRange
        XCTAssertEqual(before, NSRange(location: length + 7, length: 0))

        let wiring = try XCTUnwrap(try editor(view).wiring)
        await ChatComposerField.attachOverLimit(state: wiring.state, bound: wiring.bound) { _, _ in true }
        XCTAssertTrue(pump { view.text == " @Anna " }, view.text)
        let removed = view.selectedRange

        view.undoManager?.undo()
        pump()
        XCTAssertEqual(view.text, label + " @Anna ")
        XCTAssertEqual(view.selectedRange, before, "the caret is back where it was, not inside the label")

        view.undoManager?.redo()
        pump()
        XCTAssertEqual(view.text, " @Anna ")
        XCTAssertEqual(view.selectedRange, removed)

        view.undoManager?.undo()
        pump()
        view.insertText("!")
        pump()
        XCTAssertEqual(view.text, label + " @Anna !")
        XCTAssertEqual(box.text, big + " @Anna !", "the label is still a live chip")
    }

    /// An outside write the view had nothing to apply for still uses up its count: a later change of the display
    /// under that count is the field's own write, an undoable step, not that outside write again (fix round 4).
    func testPhoneOutsideWriteWithNoVisibleChangeIsConsumed() throws {
        final class StateBox { var state = ComposerFieldState(bound: "") }
        let box = Box()
        let view = try host(box)
        pasteChip(view, log(20))
        let label = "[Pasted text #1 +20 lines]"
        XCTAssertEqual(view.text, label)

        let editor = try editor(view)
        let real = try XCTUnwrap(editor.wiring)
        let states = StateBox()
        states.state = real.state.wrappedValue
        let state = Binding(get: { states.state }, set: { states.state = $0 })
        let serial = real.outsideSerial &+ 1_000
        // An outside write whose display is what the view shows already (the marker says rewrite).
        editor.wiring = ComposerFieldWiring(state: state, bound: real.bound, outside: .replace(label),
                                            inlinePastes: false, canAttach: true, outsideSerial: serial)
        editor.sync()
        XCTAssertEqual(view.text, label)
        XCTAssertEqual(view.undoManager?.canUndo ?? false, false, "an outside rewrite clears undo even when unseen")

        // The field's own write under the same count: the label leaves.
        states.state.display = ""
        editor.sync()
        XCTAssertEqual(view.text, "")
        view.undoManager?.undo()
        XCTAssertEqual(view.text, label, "the field's own write is undoable, not taken as the stale rewrite")
        XCTAssertEqual(view.undoManager?.canUndo ?? false, false, "nothing from before the rewrite replays")
    }

    /// A caret the owner moved inside the label before the over-limit link took it out comes back at the label's
    /// end on undo, so typing keeps the chip live (fix round 5).
    func testPhoneOverLimitAttachUndoSnapsCaretOutOfLabel() async throws {
        let box = Box()
        let view = try host(box)
        let big = (1...40).map { _ in String(repeating: "x", count: 1_000) }.joined(separator: "\n")
        pasteChip(view, big)
        let label = view.text ?? ""
        let length = (label as NSString).length

        box.text = big + " @Anna "
        XCTAssertTrue(pump { view.text == label + " @Anna " })
        view.selectedRange = NSRange(location: 5, length: 0)
        pump()

        let wiring = try XCTUnwrap(try editor(view).wiring)
        await ChatComposerField.attachOverLimit(state: wiring.state, bound: wiring.bound) { _, _ in true }
        XCTAssertTrue(pump { view.text == " @Anna " }, view.text)

        view.undoManager?.undo()
        pump()
        XCTAssertEqual(view.text, label + " @Anna ")
        XCTAssertEqual(view.selectedRange, NSRange(location: length, length: 0), "the caret is at the label's end")
        view.insertText("!")
        pump()
        XCTAssertEqual(view.text, label + "! @Anna ")
        XCTAssertEqual(box.text, big + "! @Anna ", "the label is still a live chip")
    }

    /// An outside append (dictation) is one undo step that leaves the owner's typing undoable before it (carry 1).
    func testPhoneOutsideAppendIsUndoable() throws {
        let box = Box()
        let view = try host(box)
        view.insertText("hello")
        pump()

        box.text = "hello world"
        XCTAssertTrue(pump { view.text == "hello world" })

        view.undoManager?.undo()
        pump()
        XCTAssertEqual(view.text, "hello")
        XCTAssertEqual(box.text, "hello")
    }

    /// Expand to text, then undo: one step brings the label back as a live chip (carry 2).
    func testPhoneExpandUndoRestoresChip() throws {
        let box = Box()
        let view = try host(box)
        pasteChip(view, log(20))

        try editor(view).expand(1)
        pump()
        XCTAssertEqual(view.text, log(20))
        XCTAssertEqual(box.text, log(20))

        view.undoManager?.undo()
        pump()
        XCTAssertEqual(view.text, "[Pasted text #1 +20 lines]")
        XCTAssertEqual(box.text, log(20))
        view.deleteBackward()
        pump()
        XCTAssertEqual(view.text, "", "the label is a chip again: one Backspace takes it whole")
    }

    /// A send (or a queued message) clears the field from outside: the undo stack goes, since the field cannot tell a
    /// send from a queue (fix round 1); a refused send putting the text back brings the label back as a chip.
    func testPhoneSendClearIsNotUndoableAndRefusalRestoresChip() throws {
        let box = Box()
        let view = try host(box)
        view.insertText("see ")
        pasteChip(view, log(20))

        box.text = ""
        XCTAssertTrue(pump { view.text.isEmpty })
        XCTAssertEqual(view.undoManager?.canUndo ?? false, false, "an outside clear leaves nothing to undo")

        box.text = "see " + log(20)
        XCTAssertTrue(pump { view.text == "see [Pasted text #1 +20 lines]" }, view.text)
        view.deleteBackward()
        pump()
        XCTAssertEqual(view.text, "see ", "the label is a chip again")
    }

    /// Switching to another conversation whose draft is empty arrives as an outside clear: undo brings nothing of
    /// the previous conversation back, with the key unchanged (one key for all chats) or changed.
    func testPhoneSwitchToEmptyDraftUndoRestoresNothing() throws {
        for switchesKey in [false, true] {
            let box = Box()
            let view = try host(box)
            view.insertText("draft for A ")
            pasteChip(view, log(20))

            if switchesKey { box.key = key + ".other" }
            box.text = ""
            XCTAssertTrue(pump { view.text.isEmpty })

            XCTAssertEqual(view.undoManager?.canUndo ?? false, false, "switchesKey \(switchesKey)")
            view.undoManager?.undo()
            pump()
            XCTAssertEqual(view.text, "", "switchesKey \(switchesKey)")
            XCTAssertEqual(box.text, "", "switchesKey \(switchesKey)")
            ComposerChipsCache.shared.remove(key + ".other")
            ComposerChipsCache.shared.remove(key)
            window?.isHidden = true
            window?.rootViewController = nil
            window = nil
        }
    }

    /// Any other outside rewrite clears the whole undo stack, the editor's steps and UIKit's alike (spec §4.2).
    func testPhoneOutsideRewriteClearsUndo() throws {
        let box = Box()
        let view = try host(box)
        view.insertText("1. a")
        view.insertText("\n")
        pump()
        XCTAssertEqual(view.undoManager?.canUndo, true)

        box.text = "other draft"
        XCTAssertTrue(pump { view.text == "other draft" })

        XCTAssertEqual(view.undoManager?.canUndo ?? false, false)
    }

    /// A picked mention extends the query at the end: the caret lands after the inserted text.
    func testPhonePickedMentionMovesCaretToEnd() throws {
        let box = Box()
        let view = try host(box)
        view.insertText("ask @Ann")
        pump()

        box.text = "ask @Anna "
        XCTAssertTrue(pump { view.text == "ask @Anna " })

        XCTAssertEqual(view.selectedRange, NSRange(location: 10, length: 0))
        XCTAssertTrue(pump { box.cursor?.1 == 10 }, "the picker gets the caret after the mention")
    }

    /// Undo and redo of a picked mention put the caret back where each side had it: redo leaves it after the
    /// mention, so the picker stays closed (fix round 2).
    func testPhonePickedMentionRedoKeepsCaretAtEnd() throws {
        let box = Box()
        let view = try host(box)
        view.insertText("ask @Ann")
        pump()

        box.text = "ask @Anna "
        XCTAssertTrue(pump { view.text == "ask @Anna " })

        view.undoManager?.undo()
        pump()
        XCTAssertEqual(view.text, "ask @Ann")
        XCTAssertEqual(view.selectedRange, NSRange(location: 8, length: 0))

        view.undoManager?.redo()
        pump()
        XCTAssertEqual(view.text, "ask @Anna ")
        XCTAssertEqual(view.selectedRange, NSRange(location: 10, length: 0))
        XCTAssertTrue(pump { box.cursor?.0 == "ask @Anna " && box.cursor?.1 == 10 },
                      "the picker sees the caret after the mention's space")
    }

    /// A draft switch that leaves the bound text as it was (only the key changes) still clears the undo stack: no
    /// undo brings the previous draft's chips back (fix round 2, the field-write branch).
    func testPhoneKeySwitchWithSameTextIsNotUndoable() throws {
        let box = Box()
        let view = try host(box)
        pasteChip(view, log(20))
        XCTAssertEqual(view.text, "[Pasted text #1 +20 lines]")

        box.key = key + ".other"
        XCTAssertTrue(pump { view.text == log(20) }, view.text)

        XCTAssertEqual(view.undoManager?.canUndo ?? false, false)
        ComposerChipsCache.shared.remove(key + ".other")
    }

    /// An outside append with the caret mid-text leaves the caret where it was.
    func testPhoneAppendKeepsMidTextCaret() throws {
        let box = Box()
        let view = try host(box)
        view.insertText("hello")
        pump()
        view.selectedRange = NSRange(location: 2, length: 0)

        box.text = "hello world"
        XCTAssertTrue(pump { view.text == "hello world" })

        XCTAssertEqual(view.selectedRange, NSRange(location: 2, length: 0))
    }

    // MARK: - Drops and lifetime (fix round 1)

    /// A dropped item as UIKit hands it to the paste delegate.
    final class DropItem: NSObject, UITextPasteItem {
        let itemProvider: NSItemProvider
        let localObject: Any? = nil
        let defaultAttributes: [NSAttributedString.Key: Any] = [:]
        var result: String?
        var defaulted = false
        /// Fulfilled when the delegate set the result: the test waits on it, not on run-loop turns.
        let done = XCTestExpectation(description: "drop result")

        init(_ text: String) {
            itemProvider = NSItemProvider(object: text as NSString)
        }

        func setResult(string: String) {
            result = string
            done.fulfill()
        }

        func setResult(attributedString: NSAttributedString) { setResult(string: attributedString.string) }
        func setResult(attachment textAttachment: NSTextAttachment) {}
        func setNoResult() {}
        func setDefaultResult() { defaulted = true }
    }

    /// A long text dropped mid-draft from another app arrives as the chip label before UIKit inserts it: the caret
    /// lands right after the label, and one undo takes exactly the chip out (fix round 2). A drop inside the field
    /// keeps UIKit's default.
    func testPhoneOutsideTextDropBecomesChip() throws {
        let box = Box()
        let view = try host(box)
        let editor = try editor(view)
        box.text = "see  now"
        XCTAssertTrue(pump { view.text == "see  now" })
        view.selectedRange = NSRange(location: 4, length: 0)

        let inside = DropItem(log(20))
        editor.textPasteConfigurationSupporting(view, transform: inside)
        XCTAssertTrue(inside.defaulted, "no drop from outside: UIKit inserts it as it is")

        editor.beginOutsideDrop()
        let item = DropItem(log(20))
        editor.textPasteConfigurationSupporting(view, transform: item)
        wait(for: [item.done], timeout: 30) // a hang guard only: the expectation is the sync point
        let label = "[Pasted text #1 +20 lines]"
        XCTAssertEqual(item.result, label)

        view.insertText(label) // what UIKit does with the result
        pump()
        XCTAssertEqual(view.text, "see \(label) now")
        XCTAssertEqual(view.selectedRange, NSRange(location: 4 + (label as NSString).length, length: 0))
        XCTAssertEqual(box.text, "see " + log(20) + " now")

        view.undoManager?.undo()
        pump()
        XCTAssertEqual(view.text, "see  now")
        XCTAssertEqual(box.text, "see  now")
    }

    /// A drop of several items, the first a long text ending in a line break: UIKit joins the results, and the
    /// expanded draft is the items' text exactly — the break the chip's payload drops stays after its label (fix
    /// round 3).
    func testPhoneMultiItemDropKeepsItemsExact() throws {
        let box = Box()
        let view = try host(box)
        let editor = try editor(view)

        editor.beginOutsideDrop(items: 2)
        let first = DropItem(log(20) + "\n")
        let second = DropItem("tail")
        editor.textPasteConfigurationSupporting(view, transform: first)
        editor.textPasteConfigurationSupporting(view, transform: second)
        wait(for: [first.done, second.done], timeout: 30) // a hang guard only
        XCTAssertEqual(first.result, "[Pasted text #1 +20 lines]\n")
        XCTAssertEqual(second.result, "tail")

        view.insertText((first.result ?? "") + (second.result ?? "")) // what UIKit does with the results
        pump()
        XCTAssertEqual(box.text, log(20) + "\ntail")
    }

    /// The editor goes with the field: nothing it holds keeps the SwiftUI view alive in a cycle.
    func testPhoneEditorIsReleasedWithTheField() throws {
        weak var editor: PhoneComposerEditor?
        try autoreleasepool {
            let box = Box()
            let view = try host(box)
            editor = try self.editor(view)
            pasteChip(view, log(20))
            window?.isHidden = true
            window?.rootViewController = nil
            window = nil
        }
        pump()
        XCTAssertNil(editor)
    }

    // MARK: - Wiring (carry 4)

    /// The chips land in the cache under the field's key, and stay after the label goes (D11).
    func testPhoneChipsStoredUnderKey() throws {
        let box = Box()
        let view = try host(box)
        XCTAssertNil(ComposerChipsCache.shared.chips(for: key))

        pasteChip(view, log(20))
        XCTAssertEqual(ComposerChipsCache.shared.chips(for: key)?.payloads.count, 1)

        view.deleteBackward()
        pump()
        XCTAssertEqual(ComposerChipsCache.shared.chips(for: key)?.payloads.count, 1, "payloads are never pruned")
    }

    /// The caret the picker gets is in the binding's text: past a chip it counts the expanded payload.
    func testPhoneCaretPastChipIsInBoundText() throws {
        let box = Box()
        let view = try host(box)
        pasteChip(view, log(20))

        view.insertText(" @al")
        pump()

        XCTAssertEqual(box.cursor?.0, log(20) + " @al")
        XCTAssertEqual(box.cursor?.1, (log(20) + " @al").utf16.count)
    }

    // MARK: - The round button (#3691)

    private struct ButtonCase {
        let name: String
        let text: String
        let streaming: Bool
        let canStop: Bool
        let mode: ComposerButtonMode
    }

    /// The phone's Send and Stop keep their ids, labels and on/off states; only the look is a circle.
    func testRoundButton() throws {
        HostedStack.setAccessibilityAutomation(true)
        defer { HostedStack.setAccessibilityAutomation(false) }
        let cases = [
            ButtonCase(name: "idle, empty", text: "", streaming: false, canStop: true, mode: .sendButton(active: false)),
            ButtonCase(name: "idle, text", text: "Hi", streaming: false, canStop: true, mode: .sendButton(active: true)),
            ButtonCase(name: "running, empty", text: "", streaming: true, canStop: true, mode: .stopButton(active: true)),
            ButtonCase(name: "running, text", text: "Hi", streaming: true, canStop: true, mode: .sendButton(active: true)),
            ButtonCase(name: "running elsewhere", text: "", streaming: true, canStop: false, mode: .stopButton(active: false))
        ]
        for item in cases {
            XCTAssertEqual(ComposerButtonMode.resolve(isStreaming: item.streaming, sendWhileStreaming: true,
                                                      canSend: !item.text.isEmpty, canStop: item.canStop), item.mode, item.name)
            var config = ChatComposerFieldConfig(placeholder: "Message", chipsKey: key)
            config.sendWhileStreaming = true
            let window = show(ChatComposerField(
                text: .constant(item.text), isStreaming: item.streaming, config: config,
                onSend: {}, onStop: item.canStop ? {} : nil
            ).environment(\.chatUIStyle, PhoneChatStyle()))
            let (id, label, active) = switch item.mode {
            case let .sendButton(active): ("chat.composer.send", "Send", active)
            case let .stopButton(active): ("chat.composer.stop", "Stop", active)
            }
            var ids: [String] = []
            XCTAssertTrue(pump {
                ids = HostedStack.accessibilityIdentifiers(in: window)
                return ids.contains(id)
            }, "\(item.name): \(Set(ids))")
            XCTAssertEqual(Set(ids).intersection(["chat.composer.send", "chat.composer.stop"]), [id], item.name)
            XCTAssertTrue(HostedStack.accessibilityLabels(in: window).contains(label), item.name)
            XCTAssertEqual(HostedStack.enabledIdentifiers(in: window).contains(id), active, item.name)
        }
    }

    func testRoundButtonIsACircleOfTouchSize() {
        for streaming in [false, true] {
            for active in [false, true] {
                let button = PhoneChatStyle().sendStopButton(isStreaming: streaming, active: active) {}
                let size = UIHostingController(rootView: button).sizeThatFits(in: CGSize(width: 390, height: 300))
                XCTAssertEqual(size.width, size.height)
                XCTAssertGreaterThanOrEqual(size.width, 44)
            }
        }
    }

    private func show(_ view: some View) -> UIWindow {
        let scene = UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first
        let window = scene.map { UIWindow(windowScene: $0) } ?? UIWindow(frame: UIScreen.main.bounds)
        window.frame = CGRect(x: 0, y: 0, width: 390, height: 300)
        window.rootViewController = UIHostingController(rootView: view)
        window.makeKeyAndVisible()
        self.window?.isHidden = true
        self.window = window
        return window
    }
}
