import WatchtowerInterface
import XCTest
@testable import WatchtowerDesktop

/// How a new draft meets the rules on the screen (D102), and the lines about
/// a list.
final class InboxSetupRulesTests: XCTestCase {
    func testKeptImportantRuleFollowsTheDraft() {
        let draft = rule("", "Colleague A", senders: ["1:U1"])
        let saved = rule("g1", "Colleague B", origin: "guess", senders: ["1:U2"])
        XCTAssertEqual(InboxSetupRules.merged(draft: [draft], shown: [saved]), [draft, saved])
        XCTAssertEqual(InboxSetupRules.merged(draft: [], shown: [saved]), [saved])
    }

    func testSavedWordsRuleIsReplaced() {
        let draft = rule("", "Colleague A", senders: ["1:U1"])
        let saved = rule("w1", "Reactions in #release", action: "fold", channels: ["1:C1"], kinds: ["reaction"])
        XCTAssertEqual(InboxSetupRules.merged(draft: [draft], shown: [saved]), [draft])
    }

    func testRulesNotSeenYetAllStay() {
        let draft = rule("", "Colleague A", senders: ["1:U1"])
        let saved = rule("w1", "Reactions in #release", action: "fold", channels: ["1:C1"], kinds: ["reaction"])
        let same = rule("w2", "Colleague A", senders: ["1:U1"])
        XCTAssertEqual(InboxSetupRules.merged(draft: [draft], shown: [saved, same], keepingAll: true), [same, saved])
    }

    func testUnreadableRuleStays() {
        let draft = rule("", "Colleague A", senders: ["1:U1"])
        let first = rule("w1", "An old rule", unreadable: true)
        let second = rule("w2", "Another old rule", unreadable: true)
        XCTAssertEqual(InboxSetupRules.merged(draft: [draft], shown: [first, second]), [draft, first, second],
                       "two that name nothing are not one rule")
    }

    func testSameRuleOnceAndTheSavedOneStays() {
        let saved = rule("g1", "Colleague A and Colleague B", origin: "guess", senders: ["1:U1", "1:U2"])
        let kept = rule("g2", "DEMO", origin: "guess", projects: ["DEMO"])
        let same = rule("", "Colleague B and Colleague A", senders: ["1:U2", "1:U1"])
        let other = rule("", "#release", channels: ["1:C1"])

        let merged = InboxSetupRules.merged(draft: [other, same, same], shown: [kept, saved])

        XCTAssertEqual(merged, [other, saved, kept], "in the draft's place, with its key")
        XCTAssertFalse(InboxSetupRules.same(saved, rule("", "", action: "fold", senders: ["1:U1", "1:U2"])))
        XCTAssertFalse(InboxSetupRules.same(saved, rule("", "", senders: ["1:U1", "1:U2"], kinds: ["mention"])))
    }

    func testNeverSavedGuessIsReplaced() {
        let draft = rule("", "Colleague A", senders: ["1:U1"])
        let guess = rule("", "Colleague B", origin: "guess", senders: ["1:U2"])
        XCTAssertEqual(InboxSetupRules.merged(draft: [draft], shown: [guess]), [draft])
    }

    func testRemovedRuleDoesNotComeBack() {
        let draft = rule("", "Colleague A", senders: ["1:U1"])
        let kept = rule("g1", "Colleague B", origin: "guess", senders: ["1:U2"])
        let removed = rule("g2", "DEMO", origin: "guess", projects: ["DEMO"])
        let shown = [kept, removed].filter { $0.key != removed.key }
        XCTAssertEqual(InboxSetupRules.merged(draft: [draft], shown: shown), [draft, kept])
    }

    func testTooManyLine() {
        XCTAssertNil(InboxSetupRules.tooManyLine(0))
        XCTAssertNil(InboxSetupRules.tooManyLine(20))
        XCTAssertEqual(InboxSetupRules.tooManyLine(21), "Up to 20 rules. Remove 1 to go on")
        XCTAssertEqual(InboxSetupRules.tooManyLine(22), "Up to 20 rules. Remove 2 to go on")
    }

    func testSummary() {
        let top = rule("a", "Colleague A", senders: ["1:U1"])
        let fold = rule("b", "#release", action: "fold", channels: ["1:C1"])
        let unreadable = rule("c", "An old rule", unreadable: true)
        XCTAssertEqual(InboxSetupRules.summary([top, fold, top, unreadable]), "2 on top, 1 folded")
        XCTAssertEqual(InboxSetupRules.summary([top]), "1 on top")
        XCTAssertEqual(InboxSetupRules.summary([fold]), "1 folded")
        XCTAssertEqual(InboxSetupRules.summary([]), "No rules")
        XCTAssertEqual(InboxSetupRules.summary([unreadable]), "No rules")
    }

    private func rule(
        _ key: String,
        _ label: String,
        action: String = "top",
        origin: String = "words",
        senders: [String] = [],
        channels: [String] = [],
        projects: [String] = [],
        kinds: [String] = [],
        unreadable: Bool = false
    ) -> InboxRule {
        InboxRule(key: key, action: action, label: label, origin: origin, senders: senders, channels: channels,
                  projects: projects, kinds: kinds, unreadable: unreadable)
    }
}
