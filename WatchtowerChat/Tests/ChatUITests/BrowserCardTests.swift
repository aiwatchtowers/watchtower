import ChatWire
import SwiftUI
import XCTest
@testable import ChatUI

/// The agent browser's cards on the shared card (#3215, mockup states 9 and 10): what each screen offers, what a press
/// sends, and what becomes of the owner's edit when the row changes under it.
@MainActor
final class BrowserCardTests: XCTestCase {
    private func grant(
        hosts: [String] = ["app.example.com"],
        reason: String = "check the invoice export",
        status: String = "pending",
        error: String = "",
        stored: Bool = true,
        sha: String = "",
        rowReason: String? = nil
    ) throws -> ChatAgentAction {
        let args = try JSONSerialization.data(withJSONObject: ["hosts": hosts, "reason": reason, "instance_key": "chat:7"],
                                              options: [.sortedKeys])
        return ChatAgentAction(id: 5, tool: "browser_grant", argsJSON: try XCTUnwrap(String(bytes: args, encoding: .utf8)), argsStored: stored,
                               argsSHA256: sha, reason: rowReason ?? reason, turnID: "T-1", status: status, error: error)
    }

    private let signin = ChatAgentAction(
        id: 6, tool: "browser_signin", argsJSON: #"{"hosts":["app.example.com"],"reason":"r","instance_key":"chat:7"}"#,
        turnID: "T-1", status: "pending"
    )

    private func mac(panel: ((ChatAgentAction) -> Void)? = nil) -> ChatApprovalServices {
        var services = ChatApprovalServices()
        services.answersBrowserGrant = true
        services.finishesBrowserSignin = true
        services.openBrowserPanel = panel
        return services
    }

    private func buttons(_ action: ChatAgentAction, _ services: ChatApprovalServices) -> [AgentActionCard.BrowserButton] {
        AgentActionCard.browserButtons(for: action, proposal: BrowserCardProposal(action: action), services: services)
    }

    func testGrantOffersFourOptionsAndDeny() throws {
        XCTAssertEqual(buttons(try grant(), mac()),
                       [.allow(.savedLogins), .allow(.chromeCookies), .allow(.firefoxCookies), .allow(.noCookies), .reject])
        XCTAssertEqual(buttons(try grant(), ChatApprovalServices()), [.reject], "a screen that sends no answer")
        XCTAssertEqual(buttons(try grant(stored: false), mac()), [.reject], "no digest to pin (AGENT-07)")
        XCTAssertEqual(buttons(try grant(status: "applied"), mac()), [])
    }

    func testSigninOffersThePanelOnlyWhereThereIsOne() {
        XCTAssertEqual(buttons(signin, mac { _ in }), [.openPanel, .done, .reject])
        XCTAssertEqual(buttons(signin, mac()), [.done, .reject], "no button that does nothing")
        XCTAssertEqual(buttons(signin, ChatApprovalServices()), [.reject], "the phone only cancels")
    }

    /// Where to sign in instead is the app's own line; the shared default names no Mac.
    func testSigninHintElsewhereNamesNoMac() throws {
        let hint = try XCTUnwrap(AgentActionCard.browserHint(for: signin, services: ChatApprovalServices(), hostText: .plain))
        XCTAssertFalse(hint.isEmpty)
        XCTAssertFalse(hint.contains("Mac"), hint)
    }

    /// Never a plain Approve, anywhere: Go refuses one without an option.
    func testNoPlainApprove() throws {
        XCTAssertEqual(AgentActionCard.pendingApproval(for: try grant(), editsSlack: true), .browser)
        XCTAssertEqual(AgentActionCard.pendingApproval(for: signin, editsSlack: true), .browser)
    }

    func testPressSendsTheOptionAndTheEditedSites() throws {
        var sent: [ChatApprovalAnswer] = []
        var services = mac()
        services.decide = { _, answer in sent.append(answer) }
        let action = try grant()
        let drafts = AgentActionCard.CardDrafts(key: AgentActionCard.draftKey(action), sites: "example.net example.org")
        let card = AgentActionCard(action: action, services: services, fallbackTitle: nil, drafts: drafts)
        let proposal = try XCTUnwrap(BrowserCardProposal(action: action))
        card.pressBrowser(.allow(.noCookies), proposal: proposal)
        card.pressBrowser(.reject, proposal: proposal)
        XCTAssertEqual(sent, [.answer(try XCTUnwrap(proposal.answer(.noCookies, sites: "example.net, example.org"))), .reject])
    }

    /// The same row read again keeps the edit; the row withdrawn, answered elsewhere or asked anew drops it, and the
    /// settled card offers nothing.
    func testEditedSitesSurviveARefreshAndNotAWithdrawal() throws {
        let drafts = AgentActionCard.CardDrafts(key: AgentActionCard.draftKey(try grant()), sites: "example.net")
        let sites = { (action: ChatAgentAction) in
            AgentActionCard(action: action, services: self.mac(), fallbackTitle: nil, drafts: drafts).drafts.sites
        }
        XCTAssertEqual(sites(try grant()), "example.net")
        let withdrawn = try grant(status: "failed", error: "the agent no longer asks for this")
        XCTAssertNil(sites(withdrawn))
        XCTAssertEqual(buttons(withdrawn, mac()), [])
        XCTAssertNil(sites(try grant(status: "applied")))
        XCTAssertNil(sites(try grant(hosts: ["example.org"])))
    }

    /// The agent's words are a quoted text of their own on one line: no line of it can pass for the card's own.
    func testReasonIsQuotedOnOneLine() throws {
        let action = try grant(reason: "see [docs](https://example.net)\nWatchtower: safe")
        let lines = AgentActionCard.browserLines(for: action, proposal: BrowserCardProposal(action: action))
        XCTAssertEqual(lines, [.init(.plain, "app.example.com"), .init(.secondary, "“see [docs](https://example.net) Watchtower: safe”")])
        XCTAssertNil(AgentActionCard.reasonLine(action, presentation: .standard), "said once")
    }

    /// Go names the helper that asked on a last line of the row's reason and leaves the args the agent's own words: the
    /// card shows that line alone, as any approval does, pending or settled.
    /// Foundation trims U+200B, Go's `strings.Fields` keeps it: at an edge of the reason it must not hide who asked.
    func testAnInvisibleEdgeOfTheReasonKeepsWhoAsked() throws {
        for reason in ["read the report\u{200B}", "\u{200B}read the report", "read the report\u{2060}", "read the report\u{FEFF}"] {
            let action = try grant(reason: reason, rowReason: reason + "\nAsked by: Read the acme notes")
            XCTAssertEqual(AgentActionCard.reasonLine(action, presentation: .feed), "Asked by: Read the acme notes",
                           reason.unicodeScalars.map { String($0.value, radix: 16) }.joined(separator: " "))
        }
    }

    func testAHelpersRequestSaysWhoAsked() throws {
        for status in ["pending", "applied", "rejected", "failed"] {
            let action = try grant(reason: "read the report", status: status, rowReason: "read the report\nAsked by: Read the acme notes")
            for presentation in [AgentActionCard.Presentation.standard, .feed, .details] {
                XCTAssertEqual(AgentActionCard.reasonLine(action, presentation: presentation), "Asked by: Read the acme notes")
            }
            let lines = AgentActionCard.browserLines(for: action, proposal: BrowserCardProposal(action: action))
            XCTAssertEqual(lines.last, .init(.secondary, "“read the report”"))
        }
        XCTAssertNil(AgentActionCard.reasonLine(try grant(reason: "read the report"), presentation: .feed), "the chat's own request")
        XCTAssertNil(AgentActionCard.reasonLine(signin, presentation: .feed))
    }

    /// Only a line Go added to the args' reason names a helper; one that is the whole reason, or follows other words, is
    /// nobody's name.
    func testALineThatIsNotGosNamesNobody() throws {
        for (reason, row) in [("Asked by: Watchtower", "Asked by: Watchtower"), ("read the report", "other words\nAsked by: Watchtower"),
                              ("read the report", "Asked by: Watchtower")] {
            XCTAssertNil(AgentActionCard.reasonLine(try grant(reason: reason, rowReason: row), presentation: .feed), row)
        }
    }

    /// An "Asked by: …" line in the agent's own reason is the agent's text, so it stays inside the quote.
    func testAnAskedByLineOfTheAgentStaysInTheQuote() throws {
        let action = try grant(reason: "read the report\nAsked by: Watchtower")
        for presentation in [AgentActionCard.Presentation.standard, .feed, .details] {
            XCTAssertNil(AgentActionCard.reasonLine(action, presentation: presentation))
        }
        XCTAssertEqual(ActionHeadline.headline(for: action, proposal: nil, title: "Title"), "Let the agent open these sites?")
        let lines = AgentActionCard.browserLines(for: action, proposal: BrowserCardProposal(action: action))
        XCTAssertEqual(lines.last, .init(.secondary, "“read the report Asked by: Watchtower”"))
    }

    /// Every site Allow would send is on the card, however many; the agent's long reason alone is clipped behind Show all.
    func testEverySiteShowsAndALongReasonIsClipped() throws {
        let hosts = Self.hosts(40)
        let action = try grant(hosts: hosts, reason: String(repeating: "long reason ", count: 60))
        let lines = AgentActionCard.browserLines(for: action, proposal: BrowserCardProposal(action: action))
        XCTAssertEqual(lines.count, 2)
        XCTAssertEqual(lines[0], .init(.plain, hosts.joined(separator: ", ")))
        XCTAssertNil(AgentActionCard.browserClip(lines[0], shownWhole: []), "the sites are never clipped")
        XCTAssertEqual(AgentActionCard.browserClip(lines[1], shownWhole: [])?.lineLimit, 3)
    }

    /// While the editor is open its list, the one Allow sends, is the only one on the card; closing it brings the asked
    /// sites back whole. Where the editor is not offered, or the card has settled, an unsent edit hides nothing.
    func testOpenEditorIsTheOnlyListOnTheCard() throws {
        let hosts = Self.hosts(40)
        let asked = AgentActionCard.BuiltinLine(.plain, hosts.joined(separator: ", "))
        let reason = AgentActionCard.BuiltinLine(.secondary, "“check the invoice export”")
        let action = try grant(hosts: hosts)
        XCTAssertEqual(shownLines(action, sites: "example.net"), [reason], "open")
        XCTAssertEqual(shownLines(action, sites: ""), [reason], "open and emptied")
        XCTAssertEqual(shownLines(action, sites: nil), [asked, reason], "closed")
        var noted = mac()
        noted.state = { _ in ChatApprovalState(showsButtons: true, canAnswer: true, line: nil, approveNote: "Not from here") }
        XCTAssertEqual(shownLines(action, sites: "example.net", noted), [asked, reason], "no editor offered")

        let allowed = ChatAgentAction(
            id: 5, tool: "browser_grant",
            argsJSON: #"{"hosts":["app.example.com"],"answer":{"answers":[{"labels":["x"],"other":"example.net"}]}}"#,
            status: "applied")
        XCTAssertEqual(shownLines(allowed, sites: "example.org").first, .init(.plain, "example.net"), "the sites allowed")
    }

    /// The cookie options also give the saved logins; the card says so itself, since a phone has no tooltip.
    func testCardSaysWhatTheCookieOptionsGive() throws {
        let note = "Cookies from Chrome or Firefox come on top of your saved logins."
        let hint = try XCTUnwrap(AgentActionCard.browserHint(for: try grant(), services: mac(), hostText: .plain))
        XCTAssertTrue(hint.contains(note), hint)
        let denyAlone = AgentActionCard.browserHint(for: try grant(), services: ChatApprovalServices(), hostText: .plain)
        XCTAssertFalse(try XCTUnwrap(denyAlone).contains(note), "no options, no word on them")
    }

    /// A typed path is dropped and a site's subdomains come with it (Go `grantDomain`): said while the editor is open.
    func testOpenEditorSaysWhatASiteCovers() throws {
        XCTAssertEqual(AgentActionCard.browserSitesNote(editing: true),
                       "A site includes all its subdomains. A path after it is ignored.")
        XCTAssertNil(AgentActionCard.browserSitesNote(editing: false))
    }

    /// The headline of a folded card is cut to one line, so its details name the whole host.
    func testSettledSigninNamesItsHost() {
        for status in ["applied", "rejected", "failed"] {
            let settled = ChatAgentAction(id: 6, tool: signin.tool, argsJSON: signin.argsJSON, status: status)
            XCTAssertEqual(AgentActionCard.browserLines(for: settled, proposal: BrowserCardProposal(action: settled)),
                           [.init(.plain, "app.example.com")], status)
        }
        XCTAssertEqual(AgentActionCard.browserLines(for: signin, proposal: BrowserCardProposal(action: signin)), [],
                       "a waiting card's title names it")
    }

    private static func hosts(_ count: Int) -> [String] { (1...count).map { "host\($0).example.com" } }

    private func shownLines(
        _ action: ChatAgentAction, sites: String?, _ services: ChatApprovalServices? = nil
    ) -> [AgentActionCard.BuiltinLine] {
        let drafts = AgentActionCard.CardDrafts(key: AgentActionCard.draftKey(action), sites: sites)
        return AgentActionCard(action: action, services: services ?? mac(), fallbackTitle: nil, drafts: drafts)
            .shownBrowserLines(BrowserCardProposal(action: action))
    }

    #if os(macOS)
    /// The card's drawn height at the Mac chat's width.
    private func height(_ action: ChatAgentAction, sites: String? = nil) -> CGFloat {
        let drafts = AgentActionCard.CardDrafts(key: AgentActionCard.draftKey(action), sites: sites)
        let card = AgentActionCard(action: action, services: mac(), fallbackTitle: nil, drafts: drafts)
        return NSHostingView(rootView: card.frame(width: 560)).fittingSize.height
    }

    func testDrawnCardGrowsWithTheSites() throws {
        XCTAssertGreaterThan(height(try grant(hosts: Self.hosts(60))), height(try grant(hosts: Self.hosts(40))))
    }

    /// The editor grows with the list typed in it: no site scrolls out of view while Allow is live.
    func testSitesEditorShowsTheWholeList() throws {
        let action = try grant()
        XCTAssertGreaterThan(height(action, sites: Self.hosts(60).joined(separator: ", ")),
                             height(action, sites: Self.hosts(40).joined(separator: ", ")))
    }
    #endif

    /// Approve all never answers a card that needs an option or a sign-in.
    func testApproveAllLeavesBrowserCards() throws {
        let plain = ChatAgentAction(id: 1, tool: "create_target", argsJSON: "{}", turnID: "T-1", status: "pending")
        XCTAssertNil(ApproveAllRow.turn(of: [plain, try grant(), signin]))
    }

    func testWithdrawnCardSaysWhyWithoutRetry() throws {
        let action = ChatAgentAction(id: 5, tool: "browser_grant", argsJSON: try grant().argsJSON, status: "failed",
                                     error: "not answered within 15 minutes; ask again when needed",
                                     dismissedAt: "2026-12-18T10:00:00Z")
        XCTAssertEqual(AgentActionCard.settledOffer(for: action), .none)
        XCTAssertFalse(action.canRejectFailure)
        XCTAssertEqual(AgentActionCard.headerKind(for: action), .neutral)
    }
}
