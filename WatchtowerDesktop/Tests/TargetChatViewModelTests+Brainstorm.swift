import GRDB
import WatchtowerChatText
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport
import XCTest

/// The brainstorm chat (quiet start, part 3; plan Task 16): while its mark is
/// open nothing applies by itself, the proposed text is in the reply, and only
/// the accepted text of this target or End Brainstorm ends it.
extension TargetChatViewModelTests {
    private typealias Rig = BrainstormFixture

    private static let newText = "Show the new report on the client's numbers.\n\nDone when it opens without us."
    private static let over = "The brainstorm is over. Wait for the owner's next message; change nothing until then."
    private static let wait = "Wait for the owner's next message; change nothing until then."

    private func rig(_ intent: String = Rig.intent) throws -> Rig {
        let rig = try Rig(intent: intent)
        addTeardownBlock { @MainActor in rig.cleanUp() }
        return rig
    }

    private func isFailed(_ state: TargetActionCard.State?) -> Bool {
        if case .failed = state { return true }
        return false
    }

    /// The next `execute` of `chat`, whose service answers it with a status change.
    private func assertNextExecuteIsAProposal(
        _ rig: Rig, _ chat: TargetChatViewModel, file: StaticString = #filePath, line: UInt = #line
    ) async throws {
        await rig.ask(chat, "go on")
        XCTAssertEqual(chat.actionCards.last?.action.type, .updateStatus, file: file, line: line)
        XCTAssertEqual(chat.actionCards.last?.state, .pending, file: file, line: line)
        XCTAssertEqual(try rig.stored().status, "todo", file: file, line: line)
    }

    private func assertNextExecuteApplies(
        _ rig: Rig, _ chat: TargetChatViewModel, file: StaticString = #filePath, line: UInt = #line
    ) async throws {
        await rig.ask(chat, "go on")
        XCTAssertEqual(chat.actionCards.last?.state, .applied("set status to in_progress"), file: file, line: line)
        XCTAssertEqual(try rig.stored().status, "in_progress", file: file, line: line)
    }

    private func startExecute() throws -> String {
        try "Started.\n" + Rig.block("update_status", ["status": "in_progress"], execute: true)
    }

    // MARK: - What the mark holds back

    func testExecuteBecomesAProposalWhileOpen() async throws {
        let rig = try rig()
        let chat = try await rig.answered(.open, [startExecute()])

        XCTAssertEqual(chat.actionCards.map(\.state), [.pending])
        XCTAssertEqual(try rig.stored().status, "todo")

        // The owner's Approve writes it.
        await chat.approve(try XCTUnwrap(chat.actionCards.first))
        XCTAssertEqual(try rig.stored().status, "in_progress")
        await rig.settle(chat)
    }

    /// One notice for every held change, whatever it was aimed at.
    func testHeldExecuteSaysNotApplied() async throws {
        let rig = try rig()
        let child = try rig.child("Collect the numbers", intent: "")
        let reply = try [
            "Done.", Rig.block("update_status", ["status": "in_progress"], execute: true),
            Rig.block("update_priority", ["priority": "high", "target_id": child], execute: true),
            Rig.block("add_label", ["text": "demo"])
        ].joined(separator: "\n")
        let chat = try await rig.answered(.open, [reply])

        XCTAssertEqual(chat.messages.filter { $0.role == .system }.map(\.text),
                       ["2 change(s) were NOT applied — decide on their cards."])
        XCTAssertEqual(chat.actionCards.map(\.state), [.pending, .pending, .pending])
    }

    func testMarkSurvivesARestart() async throws {
        let rig = try rig()
        let conversation = try rig.conversation()
        let before = rig.chat(conversation, Rig.service(["What must the client see?"]))
        await rig.ask(before, "Prepare the client demo")
        before.stop()

        let after = rig.chat(conversation, Rig.service([try startExecute()]))
        XCTAssertEqual(after.brainstorm, .open)
        try await assertNextExecuteIsAProposal(rig, after)
    }

    /// A mark that cannot be read counts as open, as in Go.
    func testUnreadableMarkAsks() async throws {
        let rig = try rig()
        let conversation = try rig.conversation(.none)
        try rig.execute("ALTER TABLE chat_conversations RENAME COLUMN brainstorm TO brainstorm_away")
        let chat = rig.chat(conversation, Rig.service([try startExecute()]))
        XCTAssertEqual(chat.brainstorm, .open)
        try await assertNextExecuteIsAProposal(rig, chat)

        // Readable again: an ordinary chat.
        try rig.execute("ALTER TABLE chat_conversations RENAME COLUMN brainstorm_away TO brainstorm")
        try await assertNextExecuteApplies(rig, chat)
        XCTAssertEqual(chat.brainstorm, .none)
    }

    /// End Brainstorm, and the accepted text, while a reply is being written:
    /// that reply is finished by the brainstorm's rules, the next is not.
    func testTurnStartedOpenStaysAProposal() async throws {
        for ends in [true, false] {
            let rig = try rig()
            let mock = MockClaudeService(eventSequence: [
                [.sessionID("s1"), .text(try startExecute()), .done], [.text("Waiting."), .done],
                [.text(try startExecute()), .done]
            ], thenAwaitsRelease: true)
            defer { mock.release() }
            let conversation = try rig.conversation()
            let chat = rig.chat(conversation, mock)
            let text = TargetActionCard(messageID: UUID(), action: ProposedAction(type: .updateIntent, reason: "r", text: "New"),
                                        state: .pending)
            chat.actionCards = [text]
            chat.inputText = "go"
            chat.send()
            await chat.engine.finished()
            XCTAssertTrue(chat.isStreaming)

            if ends { await chat.endBrainstorm() } else { await chat.approve(text) }
            XCTAssertEqual(try rig.mark(conversation), ends ? "" : "accepted")
            mock.release()
            await rig.settle(chat)

            XCTAssertEqual(chat.actionCards.last?.action.type, .updateStatus)
            XCTAssertEqual(chat.actionCards.last?.state, .pending)
            XCTAssertEqual(try rig.stored().status, "todo")
            // End Brainstorm started no follow-up turn: take the plain reply first.
            if ends { await rig.ask(chat, "thanks") }
            try await assertNextExecuteApplies(rig, chat)
        }
    }

    // MARK: - What ends it

    func testAfterTheAcceptedTextExecuteAppliesAsToday() async throws {
        let rig = try rig()
        let conversation = try rig.conversation()
        let chat = rig.chat(conversation, Rig.service([
            try Rig.block("update_intent", ["text": Self.newText]), "Waiting.", try startExecute()
        ]))
        await rig.ask(chat)

        await chat.approve(try XCTUnwrap(chat.actionCards.first))
        await rig.settle(chat)

        XCTAssertEqual(try rig.stored().intent, Self.newText)
        XCTAssertEqual(chat.brainstorm, .accepted)
        XCTAssertEqual(try rig.mark(conversation), "accepted")
        try await assertNextExecuteApplies(rig, chat)
    }

    func testEndBrainstormRestoresExecute() async throws {
        let rig = try rig()
        let conversation = try rig.conversation()
        let chat = rig.chat(conversation, Rig.service(["What must the client see?", try startExecute()]))
        await rig.ask(chat)

        await chat.endBrainstorm()

        XCTAssertEqual(chat.brainstorm, .none)
        XCTAssertNil(chat.brainstormError)
        XCTAssertEqual(try rig.mark(conversation), "")
        try await assertNextExecuteApplies(rig, chat)
    }

    func testFailedEndKeepsTheLine() async throws {
        let rig = try rig()
        let conversation = try rig.conversation()
        let chat = rig.chat(conversation, Rig.service([try startExecute()]))
        rig.tower.refuse(.chatSetBrainstorm, with: "The daemon is not running.")

        await chat.endBrainstorm()

        XCTAssertEqual(chat.brainstorm, .open)
        XCTAssertEqual(chat.brainstormError, "The daemon is not running.")
        XCTAssertEqual(try rig.mark(conversation), "open")
        try await assertNextExecuteIsAProposal(rig, chat)

        rig.tower.refuse(.chatSetBrainstorm, with: nil)
        await chat.endBrainstorm()
        XCTAssertEqual(chat.brainstorm, .none)
        XCTAssertNil(chat.brainstormError)
    }

    // MARK: - What does not end it

    /// Approves the one card of a reply; the brainstorm goes on.
    private func assertKeepsItOpen(
        _ block: String, in rig: Rig, file: StaticString = #filePath, line: UInt = #line
    ) async throws {
        let conversation = try rig.conversation()
        let chat = rig.chat(conversation, Rig.service([block, "Noted.", try startExecute()]))
        await rig.ask(chat)
        await chat.approve(try XCTUnwrap(chat.actionCards.first))
        await rig.settle(chat)

        if case .applied = chat.actionCards.first?.state {} else {
            XCTFail("not applied: \(String(describing: chat.actionCards.first?.state))", file: file, line: line)
        }
        XCTAssertEqual(try rig.mark(conversation), "open", file: file, line: line)
        XCTAssertTrue(try rig.messages(conversation, role: "system").contains { $0.hasSuffix("Continue with the task.") },
                      file: file, line: line)
        try await assertNextExecuteIsAProposal(rig, chat, file: file, line: line)
    }

    func testAcceptedDueDateKeepsItOpen() async throws {
        try await assertKeepsItOpen(Rig.block("update_due_date", ["due_date": "2026-08-14"]), in: try rig())
    }

    func testAcceptedSubTargetKeepsItOpen() async throws {
        try await assertKeepsItOpen(Rig.block("create_child_target", ["text": "Collect the numbers", "intent": "Last quarter"]),
                                    in: try rig())
    }

    func testAnotherTargetsTextKeepsItOpen() async throws {
        let rig = try rig()
        let child = try rig.child("Collect the numbers", intent: "Old")
        try await assertKeepsItOpen(Rig.block("update_intent", ["text": "Last quarter", "target_id": child]), in: rig)
        XCTAssertEqual(try rig.stored(child).intent, "Last quarter")
    }

    /// Plan decision 12: a write tool's card does not end it either.
    func testApprovingAToolCardKeepsItOpen() async throws {
        let rig = try rig()
        let conversation = try rig.conversation()
        let runner = FakeCLIRunner()
        let chat = rig.chat(conversation, Rig.service([try startExecute()]), cliRunner: runner)
        try TestDatabase.insertAgentActionSync(rig.manager.dbPool, conversationID: conversation, turnID: "t1")
        await untilObserved { !chat.actionFeed.rows.isEmpty }
        let row = try XCTUnwrap(chat.actionFeed.rows.first)

        await chat.actionFeed.approve(row.id, shownArgs: row.argsJSON)

        XCTAssertFalse(runner.invocations.isEmpty, "the card was approved")
        XCTAssertTrue(rig.tower.calls(.chatSetBrainstorm).isEmpty)
        XCTAssertEqual(try rig.mark(conversation), "open")
        try await assertNextExecuteIsAProposal(rig, chat)
    }

    func testDismissKeepsItOpen() async throws {
        let rig = try rig()
        let conversation = try rig.conversation()
        let chat = rig.chat(conversation, Rig.service([
            try Rig.block("update_intent", ["text": Self.newText]), "What is wrong with it?", try startExecute()
        ]))
        await rig.ask(chat)
        chat.reject(try XCTUnwrap(chat.actionCards.first))
        await rig.settle(chat)

        XCTAssertEqual(try rig.mark(conversation), "open")
        XCTAssertEqual(try rig.stored().intent, Rig.intent)
        try await assertNextExecuteIsAProposal(rig, chat)
    }

    /// A reply that broke off after its first words, and the chat's Retry.
    func testRetryAfterAPartialReplyKeepsTheMark() async throws {
        struct Broken: LocalizedError { var errorDescription: String? { "the provider went away" } }
        let rig = try rig()
        let conversation = try rig.conversation()
        let broken = rig.chat(conversation, MockClaudeService(events: [.sessionID("s1"), .text("What must")], thenError: Broken()))
        await rig.ask(broken, "Prepare the client demo")
        broken.stop()

        let chat = rig.chat(conversation, Rig.service([try startExecute()]))
        chat.engine.offerRetryOfStoredReply(hiddenPrompt: "")
        XCTAssertTrue(chat.engine.canRetry)
        chat.engine.retry()
        await rig.settle(chat)

        XCTAssertEqual(try rig.mark(conversation), "open")
        XCTAssertEqual(chat.actionCards.map(\.state), [.pending])
        XCTAssertEqual(try rig.stored().status, "todo")
    }

    // MARK: - Approve all

    func testApproveAllWithTheTextEndsIt() async throws {
        let rig = try rig()
        let conversation = try rig.conversation()
        let reply = try [Rig.block("update_due_date", ["due_date": "2026-08-14"]),
                         Rig.block("update_intent", ["text": Self.newText]),
                         Rig.block("add_label", ["text": "demo"])].joined(separator: "\n")
        let chat = rig.chat(conversation, Rig.service([reply, "Waiting.", try startExecute()]))
        await rig.ask(chat)

        await chat.approveAll()
        await rig.settle(chat)

        XCTAssertEqual(try rig.mark(conversation), "accepted")
        XCTAssertEqual(rig.tower.calls(.chatSetBrainstorm).count, 1)
        XCTAssertEqual(try rig.stored().dueDate, "2026-08-14")
        XCTAssertEqual(try rig.stored().intent, Self.newText)
        XCTAssertEqual(try rig.messages(conversation, role: "system").last,
                       "Actions applied (3): set due date to 2026-08-14; updated context; added label \"demo\". " + Self.over)
        try await assertNextExecuteApplies(rig, chat)
    }

    func testApproveAllWithoutTheTextKeepsItOpen() async throws {
        let rig = try rig()
        let conversation = try rig.conversation()
        let reply = try [Rig.block("update_due_date", ["due_date": "2026-08-14"]),
                         Rig.block("add_label", ["text": "demo"])].joined(separator: "\n")
        let chat = rig.chat(conversation, Rig.service([reply, "Noted.", try startExecute()]))
        await rig.ask(chat)
        await chat.approveAll()
        await rig.settle(chat)

        XCTAssertEqual(try rig.mark(conversation), "open")
        XCTAssertTrue(try XCTUnwrap(rig.messages(conversation, role: "system").last).hasSuffix("Continue with the task."))
        try await assertNextExecuteIsAProposal(rig, chat)
    }

    func testApproveAllWithOnlyFailuresKeepsItOpen() async throws {
        let rig = try rig()
        let conversation = try rig.conversation()
        let reply = try [Rig.block("update_intent", ["text": Self.newText]),
                         Rig.block("add_label", ["text": "demo"])].joined(separator: "\n")
        let chat = rig.chat(conversation, Rig.service([reply, "It failed.", try startExecute()]))
        await rig.ask(chat)
        try rig.execute("CREATE TRIGGER fail_targets BEFORE UPDATE ON targets BEGIN SELECT RAISE(ABORT, 'disk full'); END")
        await chat.approveAll()
        await rig.settle(chat)
        try rig.execute("DROP TRIGGER fail_targets")

        XCTAssertTrue(chat.actionCards.allSatisfy { isFailed($0.state) })
        XCTAssertEqual(try rig.mark(conversation), "open")
        XCTAssertTrue(try XCTUnwrap(rig.messages(conversation, role: "system").last).hasSuffix("Continue with the task."))
        try await assertNextExecuteIsAProposal(rig, chat)
    }

    // MARK: - The end that could not be saved, and the follow-up

    /// The change stays, the chat keeps asking, and the next End writes the mark.
    func testFailedAcceptedWriteKeepsAsking() async throws {
        let rig = try rig()
        let conversation = try rig.conversation()
        let chat = rig.chat(conversation, Rig.service([
            try Rig.block("update_intent", ["text": Self.newText]), "Waiting.", try startExecute()
        ]))
        await rig.ask(chat)
        rig.tower.refuse(.chatSetBrainstorm, with: "The daemon is not running.")

        await chat.approve(try XCTUnwrap(chat.actionCards.first))
        await rig.settle(chat)

        XCTAssertEqual(chat.actionCards.first?.state, .applied("updated context"))
        XCTAssertEqual(try rig.stored().intent, Self.newText)
        XCTAssertEqual(chat.brainstorm, .open)
        try await assertNextExecuteIsAProposal(rig, chat)

        rig.tower.refuse(.chatSetBrainstorm, with: nil)
        await chat.endBrainstorm()
        XCTAssertEqual(try rig.mark(conversation), "")
    }

    func testAcceptedTextFollowUpWaitsForTheOwner() async throws {
        for (saved, all) in [(true, false), (true, true), (false, false), (false, true)] {
            let rig = try rig()
            let mock = Rig.service([try Rig.block("update_intent", ["text": Self.newText]), "Waiting."])
            let chat = rig.chat(try rig.conversation(), mock)
            await rig.ask(chat)
            if !saved { rig.tower.refuse(.chatSetBrainstorm, with: "The daemon is not running.") }

            if all { await chat.approveAll() } else { await chat.approve(try XCTUnwrap(chat.actionCards.first)) }
            await rig.settle(chat)

            let applied = all ? "Actions applied (1): updated context. " : "Action applied: updated context. "
            XCTAssertEqual(mock.prompts.count, 2)
            XCTAssertTrue(try XCTUnwrap(mock.prompts.last).hasSuffix(applied + (saved ? Self.over : Self.wait)),
                          "\(saved) \(all): \(mock.prompts.last ?? "")")
            XCTAssertEqual(chat.messages.last { $0.role == .system }?.text, applied + (saved ? Self.over : Self.wait))
        }
    }

    // MARK: - The prompt

    func testBrainstormBlockIsBeforeTheQuestionsBlock() async throws {
        let rig = try rig()
        let mock = Rig.service(["What must the client see?"])
        await rig.ask(rig.chat(try rig.conversation(), mock))

        let prompt = try XCTUnwrap(mock.systemPrompts.compactMap { $0 }.first)
        XCTAssertTrue(prompt.hasSuffix("""


            BRAINSTORM: The owner wants to think this target through before it is worked on.
            Ask at most three questions, one at a time, each about what would change the
            target most. Offer ready answers where they fit. When the owner says "Enough,
            write it down", or after the third answer, stop asking. Then propose the text
            of the target with an update_intent action in propose mode. Never apply it
            yourself. Set a due date only if the owner named one.


            """ + ChatQuestionsContract.promptBlock), String(prompt.suffix(900)))
    }

    /// An ordinary chat, and one whose brainstorm is over, get the prompt
    /// without a byte of the brainstorm.
    func testOrdinaryChatPromptIsUnchanged() async throws {
        let rig = try rig()
        _ = try rig.child("Collect the numbers", intent: "Last quarter")
        let block = TargetBrainstorm.promptBlock + "\n\n"
        var ordinary: [String] = []
        for mark in [BrainstormState.none, .accepted] {
            let mock = Rig.service(["ok"])
            await rig.ask(rig.chat(try rig.conversation(mark), mock))
            ordinary.append(try XCTUnwrap(mock.systemPrompts.compactMap { $0 }.first))
        }
        let open = Rig.service(["ok"])
        await rig.ask(rig.chat(try rig.conversation(.open), open))
        let brainstorm = try XCTUnwrap(open.systemPrompts.compactMap { $0 }.first)

        XCTAssertEqual(ordinary[0], ordinary[1])
        XCTAssertFalse(ordinary[0].contains("BRAINSTORM"))
        XCTAssertTrue(ordinary[0].contains("- Use markdown for readability\n\n" + ChatQuestionsContract.promptBlock)
            || ordinary[0].contains("\n\n" + ChatQuestionsContract.promptBlock))
        XCTAssertEqual(brainstorm.components(separatedBy: block).joined(), ordinary[0])
        XCTAssertEqual(ordinary[0], TargetChatViewModel.buildSystemPrompt(target: try rig.stored(), dbPool: rig.manager.dbPool))
    }

    // MARK: - The proposed text in the reply (D15)

    func testProposedTextIsInTheStoredReply() async throws {
        let rig = try rig()
        let child = try rig.child("Collect the numbers", intent: "Old")
        let conversation = try rig.conversation()
        let reply = try ["Here is the target as I understood it.", Rig.block("update_intent", ["text": Self.newText]),
                         Rig.block("update_intent", ["text": "Last quarter", "target_id": child])].joined(separator: "\n")
        let expected = """
            Here is the target as I understood it.

            Proposed text:
            > Show the new report on the client's numbers.
            >\u{20}
            > Done when it opens without us.

            Proposed text for #\(child):
            > Last quarter
            """
        await rig.ask(rig.chat(conversation, Rig.service([reply])))
        XCTAssertEqual(try rig.messages(conversation, role: "assistant"), [expected])
        // After a restart the card is gone, the text is there.
        let after = rig.chat(conversation, MockClaudeService())
        XCTAssertEqual(after.messages.last { $0.role == .assistant }?.text, expected)
        XCTAssertTrue(after.actionCards.isEmpty)

        // With no prose the quote stands alone; an action without a text keeps the placeholder.
        let bare = try rig.conversation()
        await rig.ask(rig.chat(bare, Rig.service([try Rig.block("update_intent", ["text": "Short text"])])))
        XCTAssertEqual(try rig.messages(bare, role: "assistant"), ["Proposed text:\n> Short text"])
        let date = try rig.conversation()
        await rig.ask(rig.chat(date, Rig.service([try Rig.block("update_due_date", ["due_date": "2026-08-14"])])))
        XCTAssertEqual(try rig.messages(date, role: "assistant"), ["(proposed 1 action(s))"])
    }

    /// Left out only when the prose holds exactly the same words.
    func testProposedTextIsNotRepeated() async throws {
        let rig = try rig()
        for (prose, text, repeated) in [
            ("I propose:\n\nShow the new\nreport   on Friday.\n\nOk?", "Show the new report on Friday.", false),
            ("I propose: Show the new report on Friday, please.", "Show the new report on Friday.", true),
            ("A demonstration for the client", "A demo", true)
        ] {
            let conversation = try rig.conversation()
            let block = try Rig.block("update_intent", ["text": text])
            await rig.ask(rig.chat(conversation, Rig.service(["\(prose)\n\(block)"])))
            XCTAssertEqual(try rig.messages(conversation, role: "assistant"),
                           [repeated ? "\(prose)\n\nProposed text:\n> \(text)" : prose])
        }
    }

    func testProposedTextWithAFenceMakesNoCard() async throws {
        let rig = try rig()
        let conversation = try rig.conversation()
        let action = "```watchtower-action\n{\"type\": \"update_status\", \"status\": \"done\", \"reason\": \"r\"}\n```"
        let text = "Steps:\n\(Rig.question)\n\(action)"
        let chat = rig.chat(conversation, Rig.service([try Rig.block("update_intent", ["text": text])]))
        await rig.ask(chat)

        let stored = try XCTUnwrap(rig.messages(conversation, role: "assistant").first)
        XCTAssertTrue(stored.contains("> ```watchtower-question"), stored)
        XCTAssertTrue(stored.split(separator: "\n").dropFirst().allSatisfy { $0.hasPrefix("> ") }, stored)
        XCTAssertNil(ChatQuestionParser.parse(stored, final: true).card)
        XCTAssertEqual(chat.actionCards.map(\.action.type), [.updateIntent])
    }

    func testProposedTextStandsBeforeTheQuestionCard() async throws {
        let rig = try rig()
        for prose in ["Is this it?", ""] {
            let conversation = try rig.conversation()
            let block = try Rig.block("update_intent", ["text": "Short text"])
            let reply = [prose, block, Rig.question].filter { !$0.isEmpty }.joined(separator: "\n\n")
            await rig.ask(rig.chat(conversation, Rig.service([reply])))

            let stored = try XCTUnwrap(rig.messages(conversation, role: "assistant").first)
            XCTAssertEqual(stored, [prose, "Proposed text:\n> Short text", Rig.question].filter { !$0.isEmpty }.joined(separator: "\n\n"))
            XCTAssertNotNil(ChatQuestionParser.parse(stored, final: true).card)
        }
    }

    func testProposedSubTargetIntentIsShown() async throws {
        let rig = try rig()
        let conversation = try rig.conversation()
        let reply = try ["Two parts.",
                         Rig.block("create_child_target", ["text": "Collect\nthe numbers", "intent": "Last quarter."]),
                         Rig.block("create_child_target", ["text": "Book the room"])].joined(separator: "\n")
        await rig.ask(rig.chat(conversation, Rig.service([reply])))
        XCTAssertEqual(try rig.messages(conversation, role: "assistant"),
                       ["Two parts.\n\nProposed text of “Collect the numbers”:\n> Last quarter."])
    }

    func testOrdinaryChatReplyTextIsUnchanged() async throws {
        let rig = try rig()
        let text = try Rig.block("update_intent", ["text": Self.newText])
        for mark in [BrainstormState.none, .accepted] {
            let conversation = try rig.conversation(mark)
            let chat = rig.chat(conversation, Rig.service(["Here it is.\n\(text)", text]))
            await rig.ask(chat)
            await rig.ask(chat)
            XCTAssertEqual(try rig.messages(conversation, role: "assistant"), ["Here it is.", "(proposed 1 action(s))"])
        }
        // The notice about another task keeps its words.
        let child = try rig.child("Collect the numbers", intent: "")
        let held = try await rig.answered(.none, [
            "Done.\n" + Rig.block("update_priority", ["priority": "high", "target_id": child], execute: true)
        ])
        XCTAssertEqual(held.messages.last { $0.role == .system }?.text,
                       "1 change(s) aimed at another task were NOT applied automatically — decide on their cards.")
    }

    // MARK: - An Intent changed meanwhile (C14)

    func testEditedIntentIsNotOverwritten() async throws {
        for all in [false, true] {
            let rig = try rig()
            let conversation = try rig.conversation()
            let block = try Rig.block("update_intent", ["text": Self.newText])
            let chat = rig.chat(conversation, Rig.service([block, "I will read it again.", block, "Waiting."]))
            await rig.ask(chat)
            try rig.editIntent("Written by hand")

            if all { await chat.approveAll() } else { await chat.approve(try XCTUnwrap(chat.actionCards.first)) }
            await rig.settle(chat)

            XCTAssertEqual(try rig.stored().intent, "Written by hand")
            XCTAssertEqual(chat.actionCards.first?.state, .failed("The Intent changed after this text was proposed"))
            XCTAssertEqual(try rig.mark(conversation), "open")
            let followUp = try XCTUnwrap(rig.messages(conversation, role: "system").last)
            XCTAssertTrue(followUp.contains("FAILED"), followUp)
            XCTAssertTrue(followUp.contains("The Intent changed after this text was proposed"), followUp)

            // Proposed again from the new Intent, it is written.
            await rig.ask(chat, "again")
            await chat.approve(try XCTUnwrap(chat.actionCards.last))
            await rig.settle(chat)
            XCTAssertEqual(try rig.stored().intent, Self.newText)
            XCTAssertEqual(try rig.mark(conversation), "accepted")
        }
    }

    /// The Intent is the one the prompt was built on, for this target and for
    /// the tree the prompt shows; reloading the target in the middle of the
    /// turn changes nothing.
    func testIntentEditedWhileTheReplyIsWrittenIsNotOverwritten() async throws {
        let rig = try rig()
        let child = try rig.child("Collect the numbers", intent: "Old")
        let reply = try [Rig.block("update_intent", ["text": Self.newText]),
                         Rig.block("update_intent", ["text": "Last quarter", "target_id": child])].joined(separator: "\n")
        let mock = MockClaudeService(eventSequence: [
            [.sessionID("s1"), .text(reply), .done], [.text("ok"), .done]
        ], thenAwaitsRelease: true)
        defer { mock.release() }
        let conversation = try rig.conversation()
        let chat = rig.chat(conversation, mock)
        let label = TargetActionCard(messageID: UUID(), action: ProposedAction(type: .addLabel, reason: "r", text: "demo"),
                                     state: .pending)
        chat.actionCards = [label]
        chat.inputText = "write it down"
        chat.send()
        await chat.engine.finished()

        try rig.editIntent("Written by hand")
        try rig.editIntent("Child by hand", of: child)
        await chat.approve(label)
        mock.release()
        await rig.settle(chat)

        for card in chat.actionCards.dropFirst() { await chat.approve(card) }
        await rig.settle(chat)
        XCTAssertEqual(chat.actionCards.dropFirst().map(\.state),
                       Array(repeating: .failed("The Intent changed after this text was proposed"), count: 2))
        XCTAssertEqual(try rig.stored().intent, "Written by hand")
        XCTAssertEqual(try rig.stored(child).intent, "Child by hand")
        XCTAssertEqual(try rig.mark(conversation), "open")
    }

    /// A sub-target the prompt did not list (made while the reply was being
    /// written): the Intent it had when the card was made counts.
    func testTextForAnUnlistedTargetIsNotWrittenOverALaterIntent() async throws {
        let rig = try rig()
        let child = rig.target.id + 1
        let mock = MockClaudeService(eventSequence: [
            [.sessionID("s1"), .text(try Rig.block("update_intent", ["text": "Last quarter", "target_id": child])), .done],
            [.text("ok"), .done]
        ], thenAwaitsRelease: true)
        defer { mock.release() }
        let chat = rig.chat(try rig.conversation(), mock)
        chat.inputText = "write it down"
        chat.send()
        await chat.engine.finished()
        XCTAssertEqual(try rig.child("Collect the numbers", intent: "Old"), child)
        mock.release()
        await rig.settle(chat)

        let card = try XCTUnwrap(chat.actionCards.first)
        XCTAssertEqual(card.expectedIntent, "Old")
        try rig.editIntent("Child by hand", of: child)
        await chat.approve(card)
        await rig.settle(chat)
        XCTAssertEqual(try rig.stored(child).intent, "Child by hand")
    }

    func testOrdinaryChatIntentCardOverwritesAsToday() async throws {
        for mark in [BrainstormState.none, .accepted] {
            let rig = try rig()
            let conversation = try rig.conversation(mark)
            let mock = Rig.service([try Rig.block("update_intent", ["text": Self.newText]), "ok"])
            let chat = rig.chat(conversation, mock)
            await rig.ask(chat)
            try rig.editIntent("Written by hand")
            await chat.approve(try XCTUnwrap(chat.actionCards.first))
            await rig.settle(chat)

            XCTAssertEqual(try rig.stored().intent, Self.newText)
            XCTAssertEqual(try rig.mark(conversation), mark.rawValue)
            XCTAssertTrue(rig.tower.calls(.chatSetBrainstorm).isEmpty)
            XCTAssertEqual(chat.messages.last { $0.role == .system }?.text,
                           "Action applied: updated context. Continue with the task.")
        }
    }
}
