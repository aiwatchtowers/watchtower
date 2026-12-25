import GRDB
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore

/// On This Mac Only (`ai.local_only`): what Discuss in Chat and Hand to
/// Agent… carry of a card whose source is ticked.
final class InboxCardLocalOnlyTests: XCTestCase {
    private let slackNotice = LocalOnlySettings.notice([.slack])

    private func message(trigger: String, snippet: String, place: String) -> InboxCardSubject {
        let item = InboxItem(row: Row(["id": 9, "trigger_type": trigger, "snippet": snippet, "why_matters": "Blocks the launch",
                                       "thread_digest": "They wait for a date", "permalink": "https://example.com/m/9"]
            as [String: (any DatabaseValueConvertible)?]))
        return InboxCardSubject(message: HomeFeedInboxRow(item: item, stamp: Date(), who: "Ann", whereText: place))
    }

    private func texts(_ subject: InboxCardSubject, _ localOnly: LocalOnlySettings) -> [String] {
        [InboxCardTexts.attachmentMarkdown(subject, localOnly: localOnly),
         InboxCardTexts.handToAgentTask(subject, localOnly: localOnly)]
    }

    func testAMessageLosesItsSnippetAndKeepsTheRest() {
        let subject = message(trigger: "mention", snippet: "raw words", place: "#eng")
        for text in texts(subject, .init(ticked: [.slack])) {
            XCTAssertFalse(text.contains("raw words"), text)
            for kept in ["Ann in #eng", "Why it matters: Blocks the launch", "Thread: They wait for a date",
                         "https://example.com/m/9", slackNotice] {
                XCTAssertTrue(text.contains(kept), "\(kept) in \(text)")
            }
        }
        for localOnly in [LocalOnlySettings.off, .init(ticked: [.email, .meetings])] {
            for text in texts(subject, localOnly) {
                XCTAssertTrue(text.contains("Ann in #eng\n\n") && text.contains("raw words\n\nWhy it matters: Blocks"), text)
                XCTAssertFalse(text.contains("kept on this Mac"), text)
            }
        }
    }

    /// A mail's place is its subject, cut from the snippet: raw text too.
    func testAMailLosesItsSubjectAndSnippet() {
        let subject = message(trigger: "email_received", snippet: "Raw subject — raw words", place: "Raw subject")
        let email = LocalOnlySettings(ticked: [.email])
        for text in texts(subject, email) + [InboxCardTexts.discussMessage(subject, localOnly: email)] {
            XCTAssertFalse(text.lowercased().contains("raw subject"), text)
            XCTAssertFalse(text.contains("raw words"), text)
            XCTAssertTrue(text.contains("Ann"), text)
        }
        XCTAssertEqual(InboxCardTexts.discussMessage(subject, localOnly: .init(ticked: [.slack])),
                       "Let's discuss the Inbox card \"Ann in Raw subject\".")
    }

    func testAnIdeaLosesTheQuotesOfTickedSources() {
        let idea = Idea(row: Row(["id": 4, "kind": "decision", "title": "Move to weekly", "essence": "Weekly cadence"]
            as [String: (any DatabaseValueConvertible)?]))
        let mentions = [("slack", "slack words"), ("jira", "jira words"), ("meeting", "spoken words")].map { source, quote in
            IdeaMention(row: Row(["id": 1, "idea_id": 4, "source": source, "quote": quote, "author": "Bo"]
                as [String: (any DatabaseValueConvertible)?]))
        }
        let subject = InboxCardSubject(idea: idea, mentions: mentions)
        XCTAssertEqual(subject.body(under: .init(ticked: [.slack])), """
        Weekly cadence

        Mentions
        - Bo (Slack)
        - Bo (Jira): jira words
        - Bo (Meeting): spoken words

        \(slackNotice)
        """)
        XCTAssertEqual(subject.body(under: .off), subject.body)
        XCTAssertTrue(subject.body.hasSuffix("- Bo (Slack): slack words\n- Bo (Jira): jira words\n- Bo (Meeting): spoken words"))
    }

    /// An automation's output and a proposal may quote any source, their titles too.
    func testAutomationOutputLosesItsTitleAndBodyWhileAnythingIsTicked() {
        let card = AutomationOutputCard(id: 5, automationID: 1, automationName: "Mail summary", runID: 42,
                                        title: "Two threads need you", body: "raw words", priority: "medium",
                                        createdAt: Date(), link: "https://example.com/t/1")
        let proposal = InboxCardSubject(selection: .proposal(3), title: "Reply to Ann", provenance: "p", body: "raw words")
        let ticked = LocalOnlySettings(ticked: [.meetings])
        for text in texts(proposal, ticked) + texts(InboxCardSubject(card), ticked) + [
            InboxCardTexts.attachmentMarkdown(card, localOnly: ticked),
            InboxCardTexts.handToAgentTask(card, localOnly: ticked),
            InboxCardTexts.agentActionTask(card, task: "Fix it", localOnly: ticked)
        ] {
            XCTAssertFalse(text.contains("raw words"), text)
            XCTAssertFalse(text.contains("Two threads") || text.contains("Reply to Ann"), text)
            XCTAssertTrue(text.contains("Inbox card #5") || text.contains("Inbox proposal #3"), text)
            XCTAssertTrue(text.contains(LocalOnlySettings.notice([.meetings])), text)
        }
        XCTAssertTrue(InboxCardTexts.handToAgentTask(card, localOnly: ticked).hasPrefix("Inbox card #5\n"), "the target's title")
        XCTAssertEqual(InboxCardTexts.discussMessage(card, localOnly: ticked),
                       "Let's discuss the Inbox card \"Inbox card #5\" from Mail summary.")
        XCTAssertEqual(InboxCardTexts.discussMessage(proposal, localOnly: ticked), "Let's discuss the Inbox card \"Inbox proposal #3\".")
        XCTAssertTrue(InboxCardTexts.handToAgentTask(card, localOnly: .off).hasPrefix("Two threads need you\n"))
        XCTAssertTrue(InboxCardTexts.attachmentMarkdown(card, localOnly: .off).hasSuffix("\n\nraw words"))
        XCTAssertTrue(InboxCardTexts.agentActionTask(card, task: "Fix it", localOnly: .off).contains("raw words"))
    }

    /// While anything is ticked an Agent button only makes the task, and its help says so.
    func testAnAgentButtonsHelpSaysWhoStarts() {
        let ticked = LocalOnlySettings(ticked: [.email])
        XCTAssertEqual(InboxCardTexts.agentActionHelp("Fix it", workbench: "acme", localOnly: ticked),
                       "Creates a task in acme; you start it. Task:\nFix it")
        XCTAssertEqual(InboxCardTexts.agentActionHelp("", workbench: nil, localOnly: ticked),
                       "Creates a task in the workbench you pick; you start it")
        XCTAssertEqual(InboxCardTexts.agentActionHelp("Fix it", workbench: "acme", localOnly: .off),
                       "Hands this card to an agent in acme. Task:\nFix it")
        XCTAssertEqual(InboxCardTexts.agentActionHelp("", workbench: nil, localOnly: .off),
                       "Hands this card to an agent in the workbench you pick")
    }

    /// Once the switch was on, a config file that is missing or cut keeps the
    /// raw text out of every text a card sends.
    func testABadConfigFileKeepsTheTextToo() throws {
        let mail = message(trigger: "email_received", snippet: "Raw subject — raw words", place: "Raw subject")
        let card = AutomationOutputCard(id: 5, automationID: 1, automationName: "Mail summary", runID: 42,
                                        title: "Two threads need you", body: "raw words", priority: "medium",
                                        createdAt: Date(), link: "")
        try LocalOnlyConfigFile.afterTheSwitchWasOn("email") { state in
            for text in [InboxCardTexts.attachmentMarkdown(mail), InboxCardTexts.handToAgentTask(mail),
                         InboxCardTexts.discussMessage(mail), InboxCardTexts.attachmentMarkdown(card),
                         InboxCardTexts.handToAgentTask(card), InboxCardTexts.agentActionTask(card, task: "Fix it")] {
                XCTAssertFalse(text.contains("raw words") || text.contains("Raw subject"), "\(state): \(text)")
            }
        }
    }

    /// The day and a track hold AI summaries only: they stay whole.
    func testSummariesStay() {
        let day = InboxCardSubject(selection: .day("2026-10-22"), title: "t", provenance: "p", body: "a summary")
        XCTAssertEqual(day.body(under: .everything), "a summary")
        let track = InboxCardSubject(selection: .track(1), title: "t", provenance: "p", body: "a summary")
        XCTAssertEqual(track.body(under: .everything), "a summary")
    }
}
