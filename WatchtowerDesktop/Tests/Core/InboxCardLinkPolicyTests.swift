import XCTest
@testable import WatchtowerCore
import WatchtowerChatText

/// A card link (`link`, an action's `open`) is checked again at press time:
/// http(s), or `watchtower-nav://` to a visible screen, nothing else.
final class InboxCardLinkPolicyTests: XCTestCase {
    private func url(_ text: String) throws -> URL {
        try XCTUnwrap(URL(string: text))
    }

    func testAllowsHttpAndHttps() throws {
        XCTAssertTrue(InboxCardLinkPolicy.permits(try url("https://example.com/a"), navScreens: []))
        XCTAssertTrue(InboxCardLinkPolicy.permits(try url("http://example.com"), navScreens: []))
    }

    func testSchemeIsCaseInsensitive() throws {
        XCTAssertTrue(InboxCardLinkPolicy.permits(try url("HTTPS://example.com/a"), navScreens: []))
        XCTAssertTrue(InboxCardLinkPolicy.permits(try url("WATCHTOWER-NAV://home"), navScreens: ["home"]))
    }

    func testNavOnlyToVisibleScreens() throws {
        XCTAssertTrue(InboxCardLinkPolicy.permits(try url("watchtower-nav://home"), navScreens: ["home"]))
        XCTAssertFalse(InboxCardLinkPolicy.permits(try url("watchtower-nav://home"), navScreens: []))
        XCTAssertFalse(InboxCardLinkPolicy.permits(try url("watchtower-nav://settings"), navScreens: ["home"]))
    }

    /// What a press opens: a screen link rebuilt with the lowercase scheme
    /// `NavLink.destination` compares, a web link as written, nothing refused.
    func testRouteNormalisesScreenLinks() throws {
        XCTAssertEqual(InboxCardLinkPolicy.route(try url("WATCHTOWER-NAV://home"), navScreens: ["home"]),
                       .screen(try url("watchtower-nav://home")))
        XCTAssertEqual(InboxCardLinkPolicy.route(try url("HTTPS://example.com/a"), navScreens: []),
                       .web(try url("HTTPS://example.com/a")))
        XCTAssertNil(InboxCardLinkPolicy.route(try url("watchtower-nav://hidden"), navScreens: ["home"]))
        XCTAssertNil(InboxCardLinkPolicy.route(try url("file:///etc/hosts"), navScreens: ["home"]))
    }

    /// The Always-on host card link (AOH UI spec §4) opens Settings → Mobile
    /// at the section, when the card's screen set has `settings`.
    func testKnownSettingsLinkRoutesToTheMobileTab() throws {
        let link = try url("watchtower-nav://settings/mobile#always-on-host")
        XCTAssertEqual(InboxCardLinkPolicy.route(link, navScreens: ["home", "settings"]),
                       .settings(tab: .mobile, anchor: .alwaysOnHost))
        XCTAssertEqual(InboxCardLinkPolicy.route(try url("WATCHTOWER-NAV://settings/mobile#always-on-host"),
                                                 navScreens: ["settings"]),
                       .settings(tab: .mobile, anchor: .alwaysOnHost))
        XCTAssertTrue(InboxCardLinkPolicy.permits(link, navScreens: ["settings"]))
        // Chat and Markdown's screen set has no `settings`: refused there.
        XCTAssertNil(InboxCardLinkPolicy.route(link, navScreens: ["home"]))
    }

    /// Any other Settings link is refused like an unknown screen: no button.
    func testOtherSettingsLinksAreRefused() throws {
        for text in ["watchtower-nav://settings", "watchtower-nav://settings/mobile",
                     "watchtower-nav://settings/mobile#phones", "watchtower-nav://settings/profile#always-on-host",
                     "watchtower-nav://settings/profile#instructions", "watchtower-nav://settings/mobile/x#always-on-host",
                     "watchtower-nav://settings/Mobile#always-on-host"] {
            XCTAssertNil(InboxCardLinkPolicy.route(try url(text), navScreens: ["settings"]), text)
            XCTAssertFalse(InboxCardLinkPolicy.permits(try url(text), navScreens: ["settings"]), text)
        }
    }

    func testRefusesOtherSchemes() throws {
        for text in ["file:///etc/hosts", "smb://example.com/share", "javascript:alert(1)",
                     "mailto:a@example.com", "slack://channel?id=C1", "notes/today.md", "https://"] {
            XCTAssertFalse(InboxCardLinkPolicy.permits(try url(text), navScreens: ["home"]), text)
        }
    }
}
