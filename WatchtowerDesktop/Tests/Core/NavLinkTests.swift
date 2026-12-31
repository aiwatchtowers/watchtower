import Foundation
import Testing
@testable import WatchtowerCore
import WatchtowerChatText

@Suite("NavLink")
struct NavLinkTests {
    @Test("hidden, unknown and foreign links are rejected")
    func testNavLinkRejectsHiddenAndUnknown() {
        let allowed: Set<String> = ["calendar"]
        #expect(NavLink.destination(from: NavLink.url("calendar"), allowed: allowed) == "calendar")
        #expect(NavLink.destination(from: NavLink.url("projects"), allowed: allowed) == nil)
        #expect(NavLink.destination(from: NavLink.url("nope"), allowed: allowed) == nil)
        #expect(NavLink.destination(from: URL(string: "https://example.com/calendar")!, allowed: allowed) == nil)
    }

    @Test("an Inbox card, which carries other people's text, refuses the Set Up Inbox link")
    func testACardRefusesTheSetupLink() {
        let link = NavLink.url("inbox-setup?words=finance")
        #expect(NavLink.inboxSetupWords(from: link) == "finance")
        #expect(!InboxCardLinkPolicy.permits(link, navScreens: ["inbox", "settings"]))
    }

    /// The target chat's prompt is built in Swift, the main chat's in Go.
    @Test("both chats teach the Set Up Inbox link in the same words")
    func testTheLinkRuleIsGosOwn() throws {
        let golden = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // Core
            .deletingLastPathComponent() // Tests
            .deletingLastPathComponent() // WatchtowerDesktop
            .deletingLastPathComponent() // repo root
            .appendingPathComponent("internal/chat/testdata/system_prompt_main.golden")
        let lines = try String(contentsOf: golden, encoding: .utf8).components(separatedBy: "\n")
        #expect(lines.contains(ChatPromptRules.inboxSetupLinkRule))
    }
}
