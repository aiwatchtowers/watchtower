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
        sha: String = ""
    ) throws -> ChatAgentAction {
        let args = try JSONSerialization.data(withJSONObject: ["hosts": hosts, "reason": reason, "instance_key": "chat:7"],
                                              options: [.sortedKeys])
        return ChatAgentAction(id: 5, tool: "browser_grant", argsJSON: try XCTUnwrap(String(bytes: args, encoding: .utf8)), argsStored: stored,
                               argsSHA256: sha, reason: reason, turnID: "T-1", status: status, error: error)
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
        XCTAssertEqual(AgentActionCard.browserHint(for: signin, services: ChatApprovalServices(), hostText: .plain),
                       "Sign in on your Mac")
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
        XCTAssertFalse(AgentActionCard.showsReasonLine(action, presentation: .standard), "said once")
    }

    /// Many hosts and a long reason: clipped behind Show all, so the buttons stay near and every host can be read.
    func testLongTextIsClippedBehindShowAll() throws {
        let hosts = (1...40).map { "host\($0).example.com" }
        let action = try grant(hosts: hosts, reason: String(repeating: "long reason ", count: 60))
        let lines = AgentActionCard.browserLines(for: action, proposal: BrowserCardProposal(action: action))
        XCTAssertEqual(lines.count, 2)
        XCTAssertTrue(lines.allSatisfy { BuiltinCallDetails.clip($0, shownWhole: [])?.lineLimit == 3 })
        XCTAssertTrue(hosts.allSatisfy(lines[0].text.contains))
    }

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
