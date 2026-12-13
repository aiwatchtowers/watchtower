import AppKit
import SwiftUI
@testable import WatchtowerCore
@testable import WatchtowerDesktop
import XCTest

/// The recovery phrase field keeps every system text service away from the
/// phrase: no completion, prediction, spelling, substitution, detection,
/// Writing Tools, AutoFill content type or undo. Its window is never ordered
/// in.
@MainActor
final class RecoveryPhraseFieldTests: XCTestCase {
    func testTheFieldTurnsItsServicesOff() {
        let field = RecoveryPhraseTextField(frame: NSRect(x: 0, y: 0, width: 300, height: 24))
        XCTAssertFalse(field.isAutomaticTextCompletionEnabled)
        // The kit well draws the chrome, not AppKit (style guide: no stock rounded field).
        XCTAssertFalse(field.isBezeled)
        XCTAssertFalse(field.isBordered)
        XCTAssertFalse(field.drawsBackground)
        XCTAssertEqual(field.focusRingType, .none)
        if #available(macOS 15.2, *) { XCTAssertFalse(field.allowsWritingTools) }
        XCTAssertTrue(field.font?.fontDescriptor.symbolicTraits.contains(.monoSpace) ?? false, "monospace")
    }

    func testTheFieldEditorIsQuiet() {
        let editor = NSTextView()
        dirty(editor)
        RecoveryPhraseTextField.quiet(editor)
        assertQuiet(editor)
    }

    /// Editing in a window (never shown): the window's own field editor,
    /// with every service switched on beforehand, is quieted when the field
    /// takes focus, and again on the next focus.
    func testEditingQuietsTheWindowsFieldEditor() throws {
        let window = NSWindow(
            contentRect: NSRect(x: 0, y: 0, width: 320, height: 90), styleMask: [.titled], backing: .buffered, defer: true
        )
        window.isReleasedWhenClosed = false
        defer { window.close() }
        let field = RecoveryPhraseTextField(frame: NSRect(x: 10, y: 10, width: 300, height: 24))
        let other = NSTextField(frame: NSRect(x: 10, y: 50, width: 300, height: 24))
        window.contentView?.addSubview(field)
        window.contentView?.addSubview(other)
        let shared = try XCTUnwrap(window.fieldEditor(true, for: field) as? NSTextView)

        for round in 1...2 {
            XCTAssertTrue(window.makeFirstResponder(other), "round \(round)")
            dirty(shared)
            XCTAssertTrue(window.makeFirstResponder(field), "round \(round)")
            let editor = try XCTUnwrap(field.currentEditor() as? NSTextView)
            XCTAssertTrue(editor === shared, "the window's shared field editor")
            assertQuiet(editor)
        }
    }

    /// Every service the field turns off, switched on.
    private func dirty(_ editor: NSTextView) {
        editor.isContinuousSpellCheckingEnabled = true
        editor.isGrammarCheckingEnabled = true
        editor.isAutomaticSpellingCorrectionEnabled = true
        editor.isAutomaticQuoteSubstitutionEnabled = true
        editor.isAutomaticDashSubstitutionEnabled = true
        editor.isAutomaticTextReplacementEnabled = true
        editor.isAutomaticDataDetectionEnabled = true
        editor.isAutomaticLinkDetectionEnabled = true
        editor.isAutomaticTextCompletionEnabled = true
        editor.inlinePredictionType = .yes
        editor.allowsUndo = true
        if #available(macOS 15.0, *) { editor.writingToolsBehavior = .complete }
    }

    /// Only Return submits: Tab away with a valid phrase, or the field
    /// losing focus, never starts Unlock.
    func testOnlyReturnSubmits() throws {
        var submits = 0
        let (window, field) = focusedField()
        defer { window.close() }
        let parent = RecoveryPhraseField(text: .constant("AUHV-H5QP-4E3D-6A3Q-SFMN-KP7N"), isEnabled: true) {
            submits += 1
        }
        let coordinator = RecoveryPhraseField.Coordinator(parent: parent)
        field.delegate = coordinator
        field.stringValue = "AUHV-H5QP-4E3D-6A3Q-SFMN-KP7N"
        let editor = try XCTUnwrap(field.currentEditor() as? NSTextView)

        editor.doCommand(by: #selector(NSResponder.insertTab(_:)))
        XCTAssertEqual(submits, 0, "Tab")
        _ = window.makeFirstResponder(nil)
        XCTAssertEqual(submits, 0, "end editing")
        XCTAssertNil(field.action)

        XCTAssertTrue(window.makeFirstResponder(field))
        let again = try XCTUnwrap(field.currentEditor() as? NSTextView)
        again.doCommand(by: #selector(NSResponder.insertNewline(_:)))
        XCTAssertEqual(submits, 1, "Return")
    }

    /// Dismantling the view empties the field and the window's field editor.
    func testDismantleWipesTheFieldAndItsEditor() throws {
        let (window, field) = focusedField()
        defer { window.close() }
        let editor = try XCTUnwrap(field.currentEditor() as? NSTextView)
        editor.string = "AUHV-H5QP-4E3D-6A3Q-SFMN-KP7N"
        field.stringValue = "AUHV-H5QP-4E3D-6A3Q-SFMN-KP7N"
        let coordinator = RecoveryPhraseField.Coordinator(
            parent: RecoveryPhraseField(text: .constant(""), isEnabled: true) {}
        )

        RecoveryPhraseField.dismantleNSView(field, coordinator: coordinator)

        XCTAssertEqual(field.stringValue, "")
        XCTAssertEqual(editor.string, "")
    }

    /// A letter typed mid-phrase regroups the text and leaves the caret just
    /// after that letter, not at the end.
    func testAMidPhraseEditKeepsTheCaret() throws {
        let (window, field) = focusedField()
        defer { window.close() }
        let box = TextBox("AUHV-H5QP-4E3D")
        let text = Binding(get: { box.text }, set: { box.text = RecoveryPhrase.grouped($0) })
        let coordinator = RecoveryPhraseField.Coordinator(
            parent: RecoveryPhraseField(text: text, isEnabled: true) {}
        )
        field.delegate = coordinator
        let editor = try XCTUnwrap(field.currentEditor() as? NSTextView)
        editor.string = box.text
        editor.setSelectedRange(NSRange(location: 7, length: 0))   // after "AUHV-H5"

        editor.insertText("X", replacementRange: editor.selectedRange())

        XCTAssertEqual(box.text, "AUHV-H5XQ-P4E3-D")
        XCTAssertEqual(field.stringValue, "AUHV-H5XQ-P4E3-D")
        XCTAssertEqual(editor.selectedRange(), NSRange(location: 8, length: 0), "just after the X")
    }

    /// A window that is never ordered in, with the field focused in it.
    private func focusedField() -> (NSWindow, RecoveryPhraseTextField) {
        let window = NSWindow(
            contentRect: NSRect(x: 0, y: 0, width: 320, height: 60), styleMask: [.titled], backing: .buffered, defer: true
        )
        window.isReleasedWhenClosed = false
        let field = RecoveryPhraseTextField(frame: NSRect(x: 10, y: 10, width: 300, height: 24))
        window.contentView?.addSubview(field)
        XCTAssertTrue(window.makeFirstResponder(field))
        return (window, field)
    }

    private func assertQuiet(_ editor: NSTextView, file: StaticString = #filePath, line: UInt = #line) {
        XCTAssertFalse(editor.isContinuousSpellCheckingEnabled, file: file, line: line)
        XCTAssertFalse(editor.isGrammarCheckingEnabled, file: file, line: line)
        XCTAssertFalse(editor.isAutomaticSpellingCorrectionEnabled, file: file, line: line)
        XCTAssertFalse(editor.isAutomaticQuoteSubstitutionEnabled, file: file, line: line)
        XCTAssertFalse(editor.isAutomaticDashSubstitutionEnabled, file: file, line: line)
        XCTAssertFalse(editor.isAutomaticTextReplacementEnabled, file: file, line: line)
        XCTAssertFalse(editor.isAutomaticDataDetectionEnabled, file: file, line: line)
        XCTAssertFalse(editor.isAutomaticLinkDetectionEnabled, file: file, line: line)
        XCTAssertFalse(editor.isAutomaticTextCompletionEnabled, file: file, line: line)
        XCTAssertEqual(editor.inlinePredictionType, .no, file: file, line: line)
        XCTAssertFalse(editor.allowsUndo, file: file, line: line)
        if #available(macOS 15.0, *) {
            XCTAssertEqual(editor.writingToolsBehavior, .none, file: file, line: line)
        }
    }
}

/// The binding's storage in the caret test.
@MainActor
private final class TextBox {
    var text: String
    init(_ text: String) { self.text = text }
}
