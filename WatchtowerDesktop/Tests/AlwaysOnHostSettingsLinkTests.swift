import XCTest
import WatchtowerCore
@testable import WatchtowerDesktop
import WatchtowerChatText

/// The `connection_unavailable` card's "Sign In on the Always-on Host" link
/// (AOH UI spec §4, Task 21): an Inbox card may open Settings → Mobile at the
/// Always-on host section; a chat answer or Markdown may not.
@MainActor
final class AlwaysOnHostSettingsLinkTests: XCTestCase {
    private static let link = "watchtower-nav://settings/mobile#always-on-host"

    private func link() throws -> URL { try XCTUnwrap(URL(string: Self.link)) }

    /// The press sets the tab and the anchor and opens Settings; it leaves
    /// the main window where it was.
    func testCardPressOpensMobileSettingsAtTheSection() async throws {
        let state = AppState.isolated()
        state.selectedDestination = .home
        state.settingsTab = .profile
        var opened = 0
        state.openSettingsWindow = { opened += 1 }
        await state.perform(.openLink(try link()))
        XCTAssertEqual(state.settingsTab, .mobile)
        XCTAssertEqual(state.settingsAnchor, .alwaysOnHost)
        XCTAssertEqual(opened, 1)
        XCTAssertEqual(state.selectedDestination, .home)
    }

    /// Another Settings path is refused: nothing moves.
    func testCardPressOfAnotherSettingsLinkDoesNothing() async throws {
        let state = AppState.isolated()
        state.settingsTab = .general
        var opened = 0
        state.openSettingsWindow = { opened += 1 }
        await state.perform(.openLink(try XCTUnwrap(URL(string: "watchtower-nav://settings/profile#instructions"))))
        XCTAssertEqual(state.settingsTab, .general)
        XCTAssertNil(state.settingsAnchor)
        XCTAssertEqual(opened, 0)
    }

    /// Chat and Markdown keep their screen set: a Settings link there does nothing.
    func testChatScreenSetHasNoSettings() throws {
        let state = AppState.isolated()
        state.selectedDestination = .home
        state.settingsTab = .general
        var opened = 0
        state.openSettingsWindow = { opened += 1 }
        XCTAssertFalse(state.visibleHelpScreenIDs.contains("settings"))
        state.openNavLink(try link())
        XCTAssertEqual(state.selectedDestination, .home)
        XCTAssertEqual(state.settingsTab, .general)
        XCTAssertNil(state.settingsAnchor)
        XCTAssertEqual(opened, 0)
    }

    /// Inbox cards' screen set is the chat's plus Settings.
    func testInboxCardScreenSetAddsSettings() {
        let state = AppState.isolated()
        XCTAssertTrue(state.inboxCardScreenIDs.contains("settings"))
        XCTAssertEqual(state.inboxCardScreenIDs.subtracting(["settings"]), state.visibleHelpScreenIDs)
    }
}
