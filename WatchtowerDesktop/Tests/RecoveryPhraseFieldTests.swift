import AppKit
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
        XCTAssertNil(field.contentType)
        if #available(macOS 15.2, *) { XCTAssertFalse(field.allowsWritingTools) }
        XCTAssertTrue(field.font?.fontDescriptor.symbolicTraits.contains(.monoSpace) ?? false, "monospace")
    }

    func testTheFieldEditorIsQuiet() {
        let editor = NSTextView()
        editor.isContinuousSpellCheckingEnabled = true
        editor.isAutomaticSpellingCorrectionEnabled = true
        editor.isAutomaticTextReplacementEnabled = true
        editor.allowsUndo = true
        RecoveryPhraseTextField.quiet(editor)
        assertQuiet(editor)
    }

    /// Editing in a window (never shown): the window's own field editor is
    /// the one configured.
    func testEditingQuietsTheWindowsFieldEditor() throws {
        let window = NSWindow(
            contentRect: NSRect(x: 0, y: 0, width: 320, height: 60), styleMask: [.titled], backing: .buffered, defer: true
        )
        window.isReleasedWhenClosed = false
        defer { window.close() }
        let field = RecoveryPhraseTextField(frame: NSRect(x: 10, y: 10, width: 300, height: 24))
        window.contentView?.addSubview(field)
        XCTAssertTrue(window.makeFirstResponder(field))
        let editor = try XCTUnwrap(field.currentEditor() as? NSTextView)
        assertQuiet(editor)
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
