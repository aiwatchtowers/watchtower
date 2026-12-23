import SwiftUI
import ViewInspector
import WatchtowerCore
import XCTest
@testable import WatchtowerDesktop

/// The key screen renders its model: text, buttons in order, the refusal
/// line; Start fresh asks before it acts.
@MainActor
final class DatabaseKeyViewTests: XCTestCase {
    private func view(
        _ failure: DatabaseKeyFailure,
        startFreshError: String? = nil,
        onAction: @escaping (DatabaseKeyScreenModel.Action) -> Void = { _ in }
    ) -> DatabaseKeyView {
        DatabaseKeyView(
            model: DatabaseKeyScreenModel(failure: failure), isWorking: false,
            startFreshError: startFreshError, onAction: onAction
        )
    }

    func testKeyLostShowsItsTextAndButtons() throws {
        let inspected = try view(.keyMissing).inspect()
        XCTAssertNoThrow(try inspected.find(text: DatabaseKeyCopy.keyLostTitle))
        XCTAssertNoThrow(try inspected.find(text: DatabaseKeyCopy.noRecoveryFileBody))
        for title in ["Choose recovery file…", "Start fresh", "Check Again", "Quit"] {
            XCTAssertNoThrow(try inspected.find(button: title), title)
        }
        XCTAssertThrowsError(try inspected.find(button: "Try Again"))
    }

    func testKeychainShowsItsStatusLine() throws {
        let inspected = try view(.keychain(status: -25293)).inspect()
        XCTAssertNoThrow(try inspected.find(text: "OSStatus -25293"))
        XCTAssertNoThrow(try inspected.find(button: "Report a Problem…"))
    }

    func testButtonsCallTheirAction() throws {
        var actions: [DatabaseKeyScreenModel.Action] = []
        let lost = view(.keyMissing) { actions.append($0) }
        try lost.inspect().find(button: "Check Again").tap()
        try lost.inspect().find(button: "Quit").tap()
        XCTAssertEqual(actions, [.checkAgain, .quit])
    }

    /// Start fresh only opens its confirm; the action runs from the alert.
    func testStartFreshAsksFirst() throws {
        var actions: [DatabaseKeyScreenModel.Action] = []
        try view(.wrongKey) { actions.append($0) }.inspect().find(button: "Start fresh").tap()
        XCTAssertTrue(actions.isEmpty)
    }

    func testStartFreshRefusalShowsUnderTheButtons() throws {
        let inspected = try view(.keyMissing, startFreshError: "The background sync is running.").inspect()
        XCTAssertNoThrow(try inspected.find(text: "The background sync is running."))
    }
}
