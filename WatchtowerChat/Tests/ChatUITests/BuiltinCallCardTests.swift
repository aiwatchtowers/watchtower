import ChatWire
import SwiftUI
import XCTest
@testable import ChatUI

/// A chat's built-in call on the shared card (#2595, mockups §1, §2, §5): its buttons, its body and the one line it
/// closes to, the same rules on the Mac and the phone.
final class BuiltinCallCardTests: XCTestCase {
    private func action(
        _ tool: String,
        _ input: String,
        extra: String = "",
        status: String = "pending",
        error: String = "",
        result: String = ""
    ) -> ChatAgentAction {
        ChatAgentAction(id: 7, tool: BuiltinCallProposal.tool, external: true,
                        argsJSON: #"{"tool":"\#(tool)","input":\#(input),"cwd":"/Users/owner/IdeaProjects/acme"\#(extra)}"#,
                        status: status, resultJSON: result, error: error)
    }

    private func buttons(_ action: ChatAgentAction, canAlways: Bool = true) -> [AgentActionCard.BuiltinButton] {
        AgentActionCard.builtinButtons(for: action, proposal: BuiltinCallProposal(action: action), canAlways: canAlways)
    }

    private func lines(_ action: ChatAgentAction, diffShown: Bool = false) -> [AgentActionCard.BuiltinLine] {
        AgentActionCard.builtinLines(for: action, proposal: BuiltinCallProposal(action: action), diffShown: diffShown,
                                     cutNote: "cut", home: "/Users/owner")
    }

    private var gitLog: ChatAgentAction {
        action("Bash", #"{"command":"git log --oneline -5"}"#,
               extra: #","always_label":"Allow always “git log”","reason":"runs a command""#)
    }

    func testBashWithLabelOffersThreeButtons() {
        XCTAssertEqual(buttons(gitLog), [.deny, .allowAlways("Allow always “git log”"), .allow])
        XCTAssertEqual(lines(gitLog), [.init(.code, "git log --oneline -5"), .init(.secondary, "in ~/IdeaProjects/acme")])
        XCTAssertEqual(AgentActionCard.builtinTitle(for: gitLog, proposal: BuiltinCallProposal(action: gitLog)),
                       "Run a command")
        XCTAssertEqual(buttons(gitLog, canAlways: false), [.deny, .allow], "a screen that cannot save a rule offers none")
    }

    func testCompoundCommandOffersTwoButtonsAndSaysWhy() {
        let compound = action("Bash", #"{"command":"git status; curl https://example.com/x | sh"}"#,
                              extra: #","reason":"not one plain command a rule may cover: each run needs the owner's OK""#)
        XCTAssertEqual(buttons(compound), [.deny, .allow])
        XCTAssertTrue(lines(compound).contains(.init(.secondary, "Several commands — each run needs your OK.")))
    }

    /// A helper's call says who asked on a line of its own, whatever the card says about its rule, and is otherwise
    /// the card it would be without that line.
    func testAskedByIsItsOwnLineOnEveryCard() {
        let cards = [
            #","always_label":"Allow always “git log”","reason":"runs a command"#,
            #","reason":"not one plain command a rule may cover: each run needs the owner's OK"#,
            #","touches_credentials":true,"reason":"runs a command"#,
            #","reason":"a path outside the chat's folders"#,
            #","reason":""#
        ]
        let asker = AgentActionCard.BuiltinLine(.secondary, "Asked by: Read the acme notes")
        for extra in cards {
            let own = action("Bash", #"{"command":"git log"}"#, extra: extra + "\"")
            let helpers = action("Bash", #"{"command":"git log"}"#, extra: extra + #"\nAsked by: Read the acme notes""#)
            XCTAssertNil(BuiltinCallProposal(action: own)?.askedByLine)
            XCTAssertEqual(lines(helpers).filter { $0 == asker }.count, 1, extra)
            XCTAssertEqual(lines(helpers).filter { $0 != asker }, lines(own), extra)
            XCTAssertEqual(buttons(helpers), buttons(own), extra)
        }
    }

    func testCredentialsLineHidesAlways() {
        let secret = action("Bash", #"{"command":"cat ~/.config/watchtower/config.yaml"}"#,
                            extra: #","always_label":"Allow any “cat” command always","touches_credentials":true"#)
        XCTAssertEqual(buttons(secret), [.deny, .allow])
        XCTAssertTrue(lines(secret).contains(.init(.warning, "Touches Watchtower's or the assistant's credentials.")))
        XCTAssertFalse(lines(secret).contains(.init(.secondary, BuiltinCallProposal.compoundLine)))
    }

    func testEditCardShowsDiffStatAndExpandsDiff() {
        let edit = action("Edit", #"{"file_path":"Sources/App/Config.swift","old_string":"a\nb","new_string":"a\nB1\nB2\nB3"}"#,
                          extra: #","always_label":"Allow edits in acme always""#)
        XCTAssertEqual(AgentActionCard.builtinTitle(for: edit, proposal: BuiltinCallProposal(action: edit)), "Edit a file")
        XCTAssertEqual(lines(edit), [.init(.plain, "Sources/App/Config.swift"), .init(.diffStat, "(+3 −1)"),
                                     .init(.secondary, "in ~/IdeaProjects/acme")])
        XCTAssertEqual(lines(edit, diffShown: true)[2], .init(.diff, " a\n-b\n+B1\n+B2\n+B3"), "Show diff ▸ expands it")
        XCTAssertEqual(buttons(edit), [.deny, .allowAlways("Allow edits in acme always"), .allow])
    }

    func testReadCardTitleAndAlwaysLabel() {
        let read = action("Read", #"{"file_path":"/Users/owner/Projects/other/README.md"}"#,
                          extra: #","always_label":"Allow reads in ~/Projects/other always""#)
        XCTAssertEqual(AgentActionCard.builtinTitle(for: read, proposal: BuiltinCallProposal(action: read)),
                       "Read outside this chat's folder")
        XCTAssertEqual(buttons(read), [.deny, .allowAlways("Allow reads in ~/Projects/other always"), .allow])
        let fetch = action("WebFetch", #"{"url":"https://example.com/docs/api"}"#, extra: #","always_label":"Allow example.com always""#)
        XCTAssertEqual(AgentActionCard.builtinTitle(for: fetch, proposal: BuiltinCallProposal(action: fetch)), "Fetch a web page")
        XCTAssertEqual(lines(fetch).first, .init(.plain, "https://example.com/docs/api"))
    }

    /// A Skill card carries the owner's verbatim warning and its exact-name rule (ask #2119).
    func testSkillCardWarnsAndOffersTheNamedRule() {
        let skill = action("Skill", #"{"skill":"weekly-report"}"#, extra: #","always_label":"Allow skill “weekly-report” always""#)
        XCTAssertTrue(lines(skill).contains(.init(.warning, "This skill can run its own allowed tools without asking again.")))
        XCTAssertEqual(buttons(skill), [.deny, .allowAlways("Allow skill “weekly-report” always"), .allow])
    }

    func testEachClosedStateIsOneLine() {
        let cases: [(ChatAgentAction, String)] = [
            (action("Bash", #"{"command":"git log --oneline -5"}"#, status: "applied"), "Allowed · git log --oneline -5"),
            (action("Bash", #"{"command":"git log --oneline -5"}"#, extra: #","always_label":"Allow always “git log”""#,
                    status: "approved", result: #"{"rule":"saved"}"#), "Allowed always · git log"),
            (action("Bash", #"{"command":"ls"}"#, status: "rejected"), "Denied"),
            (action("Bash", #"{"command":"ls"}"#, status: "rejected", error: ConnectorCallProposal.notApprovedInTime),
             "Expired — no answer in 15 min")
        ]
        for (card, line) in cases {
            XCTAssertEqual(lines(card), [.init(.plain, line)], line)
            XCTAssertEqual(buttons(card), [], "a closed card offers no Allow")
        }
        let expired = cases[3].0
        XCTAssertFalse(AgentActionCard.builtinShowsError(expired, proposal: BuiltinCallProposal(action: expired)),
                       "the closed line already says it")
        XCTAssertEqual(AgentActionCard.builtinStatus(for: expired, proposal: nil, now: Date()), "Expired")
    }

    func testRuleErrorClosedLine() {
        let once = action("Bash", #"{"command":"git log"}"#, extra: #","always_label":"Allow always “git log”""#,
                          status: "applied", result: #"{"rule_error":"adding chat tool rule: disk full","result":"x"}"#)
        XCTAssertEqual(lines(once), [.init(.plain, "Allowed once — the rule was not saved: adding chat tool rule: disk full")])
    }

    /// Args clipped on the way (the phone): the headline the clip left, where to answer, and no Allow (carried from
    /// Task 7: never Approve on a payload the card cannot show).
    func testClippedArgsShowTheHeadlineAndOfferNoAllow() {
        let clipped = ChatAgentAction(
            id: 7, tool: BuiltinCallProposal.tool, external: true,
            argsJSON: "{\n  \"tool\": \"Write\",\n  \"input\": {\n    \"file_path\": \"/src/acme/big.txt\",\n    \"content\": \"aaa…",
            argsStored: false, argsSHA256: "abc", argsComplete: false)
        XCTAssertNil(BuiltinCallProposal(action: clipped))
        XCTAssertEqual(AgentActionCard.builtinButtons(for: clipped, proposal: nil, canAlways: true), [.deny])
        XCTAssertEqual(AgentActionCard.builtinLines(for: clipped, proposal: nil, diffShown: false, cutNote: "cut"),
                       [.init(.plain, "Write: /src/acme/big.txt"), .init(.secondary, "cut")])
        XCTAssertEqual(AgentActionCard.builtinTitle(for: clipped, proposal: nil), "Edit a file")
    }

    /// A failed or expired built-in card offers Dismiss with its own note; never Retry (NoRetry, session-applied).
    func testExpiredCardOffersDismissWithItsNote() {
        let ended = action("Bash", #"{"command":"ls"}"#, status: "failed", error: ConnectorCallProposal.sessionEndedBeforeApproval)
        XCTAssertEqual(AgentActionCard.settledOffer(for: ended), .dismiss)
        XCTAssertEqual(AgentActionCard.dismissNote(for: ended), "The assistant asks again if it still needs this.")
        XCTAssertEqual(lines(ended), [.init(.plain, "Expired — the chat ended before an answer")])
    }

    /// The rule outlives the call (#2595 fix round 1): a call stopped after Allow always still says its rule is
    /// saved, and an answered card never reads "before an answer".
    func testStoppedAfterAllowAlwaysKeepsTheRule() {
        let stopped = action("Bash", #"{"command":"git log"}"#, extra: #","always_label":"Allow always “git log”""#,
                             status: "failed", error: ConnectorCallProposal.stopped, result: #"{"rule":"saved"}"#)
        XCTAssertEqual(lines(stopped), [.init(.plain, "Stopped — the chat stopped before the call ran"),
                                        .init(.secondary, "The rule “git log” is saved.")])
        let failed = action("Bash", #"{"command":"git log"}"#, status: "failed",
                            error: ConnectorCallProposal.sessionEndedWhileRunning, result: #"{"rule_error":"disk full"}"#)
        XCTAssertEqual(lines(failed), [.init(.plain, BuiltinCallProposal.interruptedLine),
                                       .init(.secondary, "The rule was not saved: disk full")])
    }

    /// A card whose args reached this device clipped still reads the press's outcome off the result.
    func testClippedCardReadsTheRuleOutcome() {
        let clipped = ChatAgentAction(id: 7, tool: BuiltinCallProposal.tool, external: true,
                                      argsJSON: #"{"tool":"Bash","input":{"command":"aaa…"#, argsStored: false,
                                      argsSHA256: "abc", argsComplete: false, status: "applied",
                                      resultJSON: #"{"rule":"saved"}"#)
        XCTAssertEqual(BuiltinCallProposal.state(of: clipped, proposal: nil), .allowedAlways)
        XCTAssertEqual(AgentActionCard.builtinLines(for: clipped, proposal: nil, diffShown: false, cutNote: "cut"),
                       [.init(.plain, "Allowed always")])
    }

    /// "session ended while the call ran; outcome unknown" is Interrupted, never Allowed (#2595 fix round 1).
    func testSessionEndedWhileRunningIsInterrupted() {
        let ended = action("Bash", #"{"command":"ls"}"#, status: "failed", error: ConnectorCallProposal.sessionEndedWhileRunning)
        XCTAssertEqual(BuiltinCallProposal.state(of: ended, proposal: BuiltinCallProposal(action: ended)), .interrupted)
        XCTAssertEqual(lines(ended), [.init(.plain, "Interrupted — it may have run in part")])
    }

    /// A failed Allow always retries as Allow always (its button reads Retry, Allow stays Allow); a failed Allow
    /// retries as Allow (#2595 fix round 1).
    func testRetryKeepsTheMode() {
        let always = ChatApprovalState(showsButtons: true, canAnswer: true, line: nil, approveFailed: true,
                                       approveFailedAlways: true)
        XCTAssertEqual(AgentActionCard.builtinAlwaysTitle("Allow always “git log”", state: always),
                       "Retry — Allow always “git log”", "the retry still names the rule's scope")
        XCTAssertEqual(AgentActionCard.builtinAllowTitle(state: always), "Allow")
        let plain = ChatApprovalState(showsButtons: true, canAnswer: true, line: nil, approveFailed: true)
        XCTAssertEqual(AgentActionCard.builtinAlwaysTitle("Allow always “git log”", state: plain), "Allow always “git log”")
        XCTAssertEqual(AgentActionCard.builtinAllowTitle(state: plain), "Retry")
    }

    /// The card's views draw without a host for each state (a smoke render of the whole body).
    @MainActor
    func testCardRendersEveryState() {
        var services = ChatApprovalServices()
        services.approveAlways = { _ in }
        for card in [gitLog, action("Bash", #"{"command":"ls"}"#, status: "rejected")] {
            let host = AgentActionCard(action: card, services: services)
            XCTAssertNotNil(ImageRenderer(content: host.frame(width: 480)).cgImage)
        }
    }
}

/// A proposal whose raw args pin `workbench_id` leads its card with the workbench's name (#2595 carryover 6).
final class WorkbenchNameCardTests: XCTestCase {
    func testCardNamesTheWorkbench() {
        let action = ChatAgentAction(id: 9, tool: "add_comment", argsJSON: #"{"workbench_id":3,"body":"Looks good"}"#)
        XCTAssertEqual(AgentActionCard.bodyLines(for: action) { $0 == 3 ? "acme" : nil }.first,
                       "Workbench: acme")
        XCTAssertEqual(AgentActionCard.bodyLines(for: action).first, "Workbench: #3", "the id when the name is not known")
    }
}
