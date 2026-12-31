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

    // MARK: - After the accepted text: until the owner's next message

    /// The text and a due date of one reply, approved one after the other: the
    /// assistant still waits, and what it does unasked waits for Approve.
    func testChangeApprovedAfterTheTextStillWaits() async throws {
        let rig = try rig()
        let reply = try Rig.block("update_intent", ["text": Self.newText]) + "\n"
            + Rig.block("update_due_date", ["due_date": "2026-08-14"])
        let mock = Rig.service([reply, "Waiting.", try startExecute(), try startExecute()])
        let chat = rig.chat(try rig.conversation(), mock)
        await rig.ask(chat)
        let cards = chat.actionCards
        await chat.approve(try XCTUnwrap(cards.first))
        await rig.settle(chat)
        await chat.approve(try XCTUnwrap(cards.last))
        await rig.settle(chat)

        XCTAssertTrue(try XCTUnwrap(mock.prompts.last).hasSuffix("Action applied: set due date to 2026-08-14. " + Self.wait))
        XCTAssertEqual(chat.actionCards.last?.action.type, .updateStatus)
        XCTAssertEqual(chat.actionCards.last?.state, .pending)
        XCTAssertEqual(try rig.stored().status, "todo")
        try await assertNextExecuteApplies(rig, chat)
    }

    /// A change that fails, alone or in a batch, does not send the assistant on either.
    func testChangeFailedAfterTheTextStillWaits() async throws {
        for all in [false, true] {
            let rig = try rig()
            let reply = try Rig.block("update_intent", ["text": Self.newText]) + "\n"
                + Rig.block("add_label", ["text": "demo"])
            let mock = Rig.service([reply, "Waiting."])
            let chat = rig.chat(try rig.conversation(), mock)
            await rig.ask(chat)
            await chat.approve(try XCTUnwrap(chat.actionCards.first))
            await rig.settle(chat)
            try rig.execute("CREATE TRIGGER fail_targets BEFORE UPDATE ON targets BEGIN SELECT RAISE(ABORT, 'disk full'); END")
            if all { await chat.approveAll() } else { await chat.approve(try XCTUnwrap(chat.actionCards.last)) }
            await rig.settle(chat)

            let prompt = try XCTUnwrap(mock.prompts.last)
            XCTAssertTrue(prompt.contains("FAILED"), prompt)
            XCTAssertTrue(prompt.hasSuffix(" " + Self.wait), prompt)
        }
    }

    /// Approved in either order while a turn runs, the two follow-ups go out
    /// as one prompt that does not contradict itself.
    func testTextAndDueDateApprovedWhileATurnRuns() async throws {
        for textFirst in [true, false] {
            let rig = try rig()
            let mock = MockClaudeService(eventSequence: [
                [.sessionID("s1"), .text("Looking."), .done], [.text(try startExecute()), .done],
                [.text(try startExecute()), .done]
            ], thenAwaitsRelease: true)
            defer { mock.release() }
            let chat = rig.chat(try rig.conversation(), mock)
            let text = TargetActionCard(messageID: UUID(), action: ProposedAction(type: .updateIntent, reason: "r", text: "New"),
                                        state: .pending)
            let date = TargetActionCard(messageID: UUID(), action: ProposedAction(type: .updateDueDate, reason: "r", dueDate: "2026-08-14"),
                                        state: .pending)
            chat.actionCards = [text, date]
            chat.inputText = "go"
            chat.send()
            await chat.engine.finished()
            for card in textFirst ? [text, date] : [date, text] { await chat.approve(card) }
            mock.release()
            await rig.settle(chat)

            XCTAssertEqual(mock.prompts.count, 2)
            let prompt = try XCTUnwrap(mock.prompts.last)
            XCTAssertTrue(prompt.contains("set due date to 2026-08-14."), prompt)
            XCTAssertTrue(prompt.contains("updated context. " + Self.over), prompt)
            XCTAssertTrue(prompt.hasSuffix(Self.wait), prompt)
            XCTAssertFalse(prompt.contains("Continue with the task."), prompt)
            XCTAssertEqual(chat.actionCards.last?.action.type, .updateStatus)
            XCTAssertEqual(chat.actionCards.last?.state, .pending, "text first: \(textFirst)")
            try await assertNextExecuteApplies(rig, chat)
        }
    }

    /// The reply to the follow-up is read as a brainstorm's, but its prompt no
    /// longer asks for a brainstorm; saved or not, the owner's message ends it.
    func testReplyToTheFollowUpOnlyProposes() async throws {
        for saved in [true, false] {
            let rig = try rig()
            let unasked = try startExecute() + "\n" + Rig.block("update_intent", ["text": "Another text"])
            let mock = Rig.service([try Rig.block("update_intent", ["text": Self.newText]), unasked, "Fine."])
            let conversation = try rig.conversation()
            let chat = rig.chat(conversation, mock)
            await rig.ask(chat)
            if !saved { rig.tower.refuse(.chatSetBrainstorm, with: "The daemon is not running.") }
            await chat.approve(try XCTUnwrap(chat.actionCards.first))
            await rig.settle(chat)

            XCTAssertEqual(chat.actionCards.dropFirst().map(\.state), [.pending, .pending])
            XCTAssertEqual(try rig.stored().status, "todo")
            XCTAssertEqual(chat.actionCards.last?.expectedIntent, Self.newText)
            XCTAssertEqual(try rig.messages(conversation, role: "assistant").last, "Started.\n\nProposed text:\n> Another text")
            XCTAssertEqual(try rig.messages(conversation, role: "system").last, "1 change(s) were NOT applied — decide on their cards.")
            XCTAssertFalse(try XCTUnwrap(mock.systemPrompts[1]).contains("BRAINSTORM:"))

            await rig.ask(chat, "go on")
            XCTAssertEqual(try XCTUnwrap(mock.systemPrompts[2]).contains("BRAINSTORM:"), !saved)
        }
    }

    /// The follow-up could not be sent and waits; the owner's message carries it and is ordinary.
    func testOwnersMessageCarryingTheFollowUpIsOrdinary() async throws {
        let rig = try rig()
        let mock = Rig.service([try Rig.block("update_intent", ["text": Self.newText]), try startExecute()])
        let chat = rig.chat(try rig.conversation(), mock)
        await rig.ask(chat)
        try rig.execute("CREATE TRIGGER fail_rows BEFORE INSERT ON chat_messages BEGIN SELECT RAISE(ABORT, 'disk full'); END")
        await chat.approve(try XCTUnwrap(chat.actionCards.first))
        await rig.settle(chat)
        XCTAssertEqual(try rig.stored().intent, Self.newText)
        // An owner message that did not go out ends nothing: a change approved now still waits.
        await rig.ask(chat, "go on")
        XCTAssertEqual(chat.inputText, "go on")
        let date = TargetActionCard(messageID: UUID(), action: ProposedAction(type: .updateDueDate, reason: "r", dueDate: "2026-08-14"),
                                    state: .pending)
        chat.actionCards.append(date)
        await chat.approve(date)
        await rig.settle(chat)
        try rig.execute("DROP TRIGGER fail_rows")

        try await assertNextExecuteApplies(rig, chat)
        let prompt = try XCTUnwrap(mock.prompts.last)
        XCTAssertTrue(prompt.contains(Self.over), prompt)
        XCTAssertTrue(prompt.hasSuffix("set due date to 2026-08-14. \(Self.wait)\n\ngo on"), prompt)
        XCTAssertFalse(prompt.contains("Continue with the task."), prompt)
    }

    /// An ordinary chat's follow-ups, sent as one turn, are joined as before and its replies apply.
    func testOrdinaryChatFollowUpsAreUnchanged() async throws {
        let rig = try rig()
        let mock = MockClaudeService(eventSequence: [
            [.sessionID("s1"), .text("Looking."), .done], [.text(try startExecute()), .done]
        ], thenAwaitsRelease: true)
        defer { mock.release() }
        let chat = rig.chat(try rig.conversation(.none), mock)
        let cards = [
            TargetActionCard(messageID: UUID(), action: ProposedAction(type: .updateIntent, reason: "r", text: "New"), state: .pending),
            TargetActionCard(messageID: UUID(), action: ProposedAction(type: .addLabel, reason: "r", text: "demo"), state: .pending)
        ]
        chat.actionCards = cards
        chat.inputText = "go"
        chat.send()
        await chat.engine.finished()
        for card in cards { await chat.approve(card) }
        mock.release()
        await rig.settle(chat)
        XCTAssertTrue(try XCTUnwrap(mock.prompts.last).hasSuffix(
            "Action applied: updated context. Continue with the task.\n"
                + "Action applied: added label \"demo\". Continue with the task."))
        XCTAssertEqual(try rig.stored().status, "in_progress")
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

    /// An ordinary chat, and one whose brainstorm is over, get the prompt they
    /// got before brainstorms were marked: the literals are that version's, plus
    /// the Set Up Inbox rule every target chat has had since (#1459).
    func testOrdinaryChatPromptIsUnchanged() async throws {
        let rig = try rig()
        let ids = try seedTree(rig)
        // 48 of the 49 steps: the cap is 50 rows.
        let steps = (2...49).map { "\n- #\(ids.child + $0) \"Step \($0)\" (todo, 0%)" }.joined()
        let tree = """

            === TASK TREE ===
            Tasks you may also act on with "target_id" (this task's parents and sub-tasks):
            Parents (nearest first):
            - #\(ids.parent) "Win the client" (in_progress, 0%)
            - #\(ids.root) "Grow" (todo, 0%)
            Sub-tasks (with their sub-items):
            - #\(ids.child) "Collect the numbers" (todo, 50%)
                - [x] #0 Ask finance
                - [ ] #1 Check them (due 2026-08-20)
              - #\(ids.child + 1) "Last quarter" (blocked, 0%)
            """
        let prompts = try await ordinaryPrompts(rig)
        for prompt in prompts {
            XCTAssertTrue(prompt.contains("\n" + tree + steps + "\n(… 1 more sub-tasks omitted)\n"), prompt)
            XCTAssertFalse(prompt.contains("BRAINSTORM"))
        }
        XCTAssertEqual(prompts[0], prompts[1])

        let bare = TargetChatViewModel.buildSystemPrompt(
            target: try rig.stored(), dbPool: rig.manager.dbPool, memoryChatEnabled: false, skillsDir: nil)
        XCTAssertTrue(bare.hasSuffix("""
            - NEVER link to a channel when the user asked for a specific message — resolve the actual ts first
            - \(ChatPromptRules.inboxSetupLinkRule)

            === RESPONSE STYLE ===
            - Be concise and direct
            - Match the user's language
            - Use markdown for readability


            """ + ChatQuestionsContract.promptBlock), String(bare.suffix(900)))
    }

    /// The first turn's prompt of a chat with no mark, and of one with an accepted text.
    private func ordinaryPrompts(_ rig: Rig) async throws -> [String] {
        var prompts: [String] = []
        for mark in [BrainstormState.none, .accepted] {
            let mock = Rig.service(["ok"])
            await rig.ask(rig.chat(try rig.conversation(mark), mock))
            prompts.append(try XCTUnwrap(mock.systemPrompts.compactMap { $0 }.first))
        }
        return prompts
    }

    /// Two ancestors, a sub-task with a checklist and its own sub-task, and 49
    /// more sub-tasks: 51 in all, one over the prompt's cap. Ids run in order.
    private func seedTree(_ rig: Rig) throws -> (root: Int, parent: Int, child: Int) {
        let own = rig.target.id
        return try rig.manager.dbPool.write { db in
            func add(_ text: String, under parent: Int?, status: String = "todo") throws -> Int {
                try TargetQueries.create(db, text: text, periodStart: "2026-08-01", periodEnd: "2026-08-31",
                                         parentId: parent, status: status)
            }
            let root = try add("Grow", under: nil)
            let parent = try add("Win the client", under: root, status: "in_progress")
            try db.execute(sql: "UPDATE targets SET parent_id = ? WHERE id = ?", arguments: [parent, own])
            let child = try add("Collect the numbers", under: own)
            _ = try add("Last quarter", under: child, status: "blocked")
            for step in 2...50 { _ = try add("Step \(step)", under: own) }
            try db.execute(sql: "UPDATE targets SET sub_items = ?, progress = 0.5 WHERE id = ?", arguments: [
                #"[{"text":"Ask finance","done":true},{"text":"Check them","done":false,"due_date":"2026-08-20"}]"#, child
            ])
            try db.execute(sql: "UPDATE targets SET progress = 0 WHERE id != ?", arguments: [child])
            return (root, parent, child)
        }
    }

    // MARK: - The proposed text in the reply (D21)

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
            ("A demonstration for the client", "A demo", true),
            // Said after the question block counts; the words of its JSON do not.
            ("Is this it?\n\n\(Rig.question)\n\nI would write: Show the report .", "Show the report .", false)
        ] {
            let conversation = try rig.conversation()
            let block = try Rig.block("update_intent", ["text": text])
            await rig.ask(rig.chat(conversation, Rig.service(["\(prose)\n\(block)"])))
            XCTAssertEqual(try rig.messages(conversation, role: "assistant"),
                           [repeated ? "\(prose)\n\nProposed text:\n> \(text)" : prose])
        }
    }

    func testWordsOfTheQuestionBlockAreNotTheProposedText() async throws {
        let rig = try rig()
        let conversation = try rig.conversation()
        let question = "```watchtower-question\n{\"questions\": [{\"id\": \"q\", \"question\": \"Is it Show the report now or later\", "
            + "\"options\": [{\"label\": \"Yes\"}, {\"label\": \"No\"}]}]}\n```"
        let reply = try "Ok?\n\n\(question)\n" + Rig.block("update_intent", ["text": "Show the report"])
        await rig.ask(rig.chat(conversation, Rig.service([reply])))
        XCTAssertEqual(try rig.messages(conversation, role: "assistant"), ["Ok?\n\nProposed text:\n> Show the report\n\n\(question)"])
    }

    /// A line break of the text is one in the quote (a Markdown hard break); a fenced block keeps its own lines.
    func testProposedTextKeepsItsLineBreaks() {
        let text = "One\nTwo\n\n- a\n- b\n```sh\nmake\nmake test\n```\nThree"
        let reply = TargetBrainstorm.reply(
            prose: "", actions: [ProposedAction(type: .updateIntent, reason: "r", text: text)], targetID: 1)
        let (hard, soft) = ("  \n", "\n")
        XCTAssertEqual(reply, "Proposed text:\n> One" + hard + "> Two" + soft + "> " + soft + "> - a" + hard + "> - b" + hard
            + "> ```sh" + soft + "> make" + soft + "> make test" + soft + "> ```" + soft + "> Three")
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

    // MARK: - An Intent changed meanwhile (C18)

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

    /// Two texts for this target in one reply: the second was not written over the first.
    func testSecondTextOfOneReplyIsNotWritten() async throws {
        for all in [false, true] {
            let rig = try rig()
            let reply = try Rig.block("update_intent", ["text": "First"]) + "\n" + Rig.block("update_intent", ["text": "Second"])
            let chat = try await rig.answered(.open, [reply, "Waiting."])
            if all {
                await chat.approveAll()
            } else {
                for card in chat.actionCards { await chat.approve(card) }
            }
            await rig.settle(chat)
            XCTAssertEqual(chat.actionCards.map(\.state), [
                .applied("updated context"), .failed("The Intent changed after this text was proposed")
            ])
            XCTAssertEqual(try rig.stored().intent, "First")
            XCTAssertEqual(chat.brainstorm, .accepted)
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
