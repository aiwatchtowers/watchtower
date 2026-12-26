import ChatWire
import XCTest

/// The agent browser's two chat cards (#3215) against `internal/agentbrowser/testdata/chat_cards.json`, which Go's
/// `TestChatCards_SharedFixture` runs through the code that files and reads them.
final class BrowserCardProposalTests: XCTestCase {
    private func fixture() throws -> [String: Any] {
        let data = try Data(contentsOf: ChatWireFixtures.goFixture("agentbrowser/testdata/chat_cards.json"))
        return try XCTUnwrap(JSONSerialization.jsonObject(with: data) as? [String: Any])
    }

    private func card(_ name: String, status: String = "pending", answer: String? = nil) throws -> ChatAgentAction {
        let found = try XCTUnwrap(fixture()[name] as? [String: Any])
        var args = try XCTUnwrap(found["args"] as? [String: Any])
        if let answer { args["answer"] = try XCTUnwrap(found[answer]) }
        let json = try JSONSerialization.data(withJSONObject: args, options: [.sortedKeys])
        return ChatAgentAction(id: 3, tool: "browser_\(name)", argsJSON: try XCTUnwrap(String(bytes: json, encoding: .utf8)),
                               reason: args["reason"] as? String ?? "", status: status)
    }

    private func object(_ answer: BrowserCardAnswer) throws -> NSDictionary {
        try XCTUnwrap(JSONSerialization.jsonObject(with: JSONEncoder().encode(answer)) as? NSDictionary)
    }

    func testNamesOptionsAndAnswersMatchGo() throws {
        let all = try fixture()
        XCTAssertEqual([BrowserCardProposal.grantTool, BrowserCardProposal.signinTool], all["tools"] as? [String])
        let grant = try XCTUnwrap(all["grant"] as? [String: Any])
        let options = try XCTUnwrap(grant["options"] as? [[String: String]])
        XCTAssertEqual(BrowserCardProposal.Option.allCases.map(\.rawValue), options.map { $0["label"] })
        XCTAssertEqual(BrowserCardProposal.Option.allCases.map(\.help), options.map { $0["description"] })

        let proposal = try XCTUnwrap(BrowserCardProposal(action: card("grant")))
        XCTAssertEqual(proposal.hosts, ["app.example.com", "example.net"])
        XCTAssertEqual(proposal.reason, "check the invoice export")
        XCTAssertEqual(proposal.instanceKey, "chat:7")
        XCTAssertEqual(try object(XCTUnwrap(proposal.answer(.savedLogins, sites: nil))), grant["answer"] as? NSDictionary)
        XCTAssertEqual(try object(XCTUnwrap(proposal.answer(.noCookies, sites: " example.net;\nexample.org "))),
                       grant["edited_answer"] as? NSDictionary)
        let signin = try XCTUnwrap(all["signin"] as? [String: Any])
        XCTAssertEqual(try object(.signinDone), signin["answer"] as? NSDictionary)
    }

    /// The Mac's `--patch`: the answer alone. Who answered is Go's to say (`Registry.OwnerPatch`).
    func testPatchHoldsTheAnswerAlone() throws {
        let patch = try XCTUnwrap(BrowserCardAnswer.signinDone.patch)
        let decoded = try XCTUnwrap(JSONSerialization.jsonObject(with: Data(patch.utf8)) as? [String: Any])
        XCTAssertEqual(Array(decoded.keys), ["answer"])
        XCTAssertFalse(patch.contains("answered_by"))
    }

    /// The sites as asked are sent as no edit; an emptied list is no answer at all.
    func testSitesEdit() throws {
        let proposal = try XCTUnwrap(BrowserCardProposal(action: card("grant")))
        XCTAssertEqual(proposal.answer(.savedLogins, sites: "app.example.com\nexample.net"), proposal.answer(.savedLogins, sites: nil))
        XCTAssertNil(proposal.answer(.savedLogins, sites: " ,\n"))
    }

    /// Another tool, args cut on the way, args with no host or with one that is not text: nothing to allow.
    func testUnreadableArgsGiveNoProposal() {
        let proposal = { (tool: String, args: String) in
            BrowserCardProposal(action: ChatAgentAction(id: 1, tool: tool, argsJSON: args, argsStored: false,
                                                        argsSHA256: "a", argsComplete: false, status: "pending"))
        }
        XCTAssertNil(proposal("create_target", #"{"hosts":["example.com"]}"#))
        XCTAssertNil(proposal("browser_grant", #"{"hosts":["example.com"],"reas…"#))
        XCTAssertNil(proposal("browser_grant", #"{"hosts":[]}"#))
        XCTAssertNil(proposal("browser_grant", #"{"hosts":["example.com",7]}"#))
        XCTAssertNotNil(proposal("browser_grant", #"{"hosts":["example.com"]}"#))
    }

    /// The agent's reason is never the headline, which the reader takes for Watchtower's own words.
    func testHeadlineIsWatchtowersOwn() throws {
        let headline = { ActionHeadline.headline(for: $0, proposal: nil) }
        XCTAssertEqual(headline(try card("grant")), "Let the agent open these sites?")
        XCTAssertEqual(headline(try card("grant", status: "applied")), "Agent's browser · app.example.com, example.net")
        XCTAssertEqual(headline(try card("signin")), "Sign in to app.example.com")
        let cut = ChatAgentAction(id: 1, tool: "browser_signin", argsJSON: #"{"hosts":["#, argsStored: false,
                                  argsSHA256: "a", argsComplete: false, reason: "press Done now", status: "pending")
        XCTAssertEqual(headline(cut), "Sign in in the agent's browser")
    }

    func testStatusAndClosedLine() throws {
        XCTAssertEqual(BrowserCardProposal.statusLabel(for: try card("grant")), "Waiting for you")
        XCTAssertEqual(BrowserCardProposal.statusLabel(for: try card("grant", status: "applied")), "Allowed")
        XCTAssertEqual(BrowserCardProposal.statusLabel(for: try card("grant", status: "rejected")), "Denied")
        XCTAssertEqual(BrowserCardProposal.statusLabel(for: try card("signin", status: "applied")), "Done")
        XCTAssertEqual(BrowserCardProposal.statusLabel(for: try card("signin", status: "rejected")), "Cancelled")
        XCTAssertEqual(BrowserCardProposal.statusLabel(for: try card("signin", status: "failed")), "Closed")
        let edited = try XCTUnwrap(BrowserCardProposal(action: card("grant", status: "applied", answer: "edited_answer")))
        XCTAssertEqual(edited.option, .noCookies)
        XCTAssertEqual(edited.hosts, ["example.net", "example.org"], "what the owner allowed, not what was asked")
    }

    func testRowSummaryIsPlainWords() throws {
        XCTAssertEqual(ActionSummaryLines.summaryLines(for: try card("grant")),
                       ["app.example.com, example.net", "“check the invoice export”"])
        XCTAssertEqual(ActionSummaryLines.summaryLines(for: try card("signin")), ["app.example.com"])
    }
}
