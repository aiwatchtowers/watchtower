import XCTest
@testable import ChatWire

/// The one agent-action model of both devices' approval card (ask #1409), built from the `approval` payload.
final class ChatAgentActionTests: XCTestCase {
    func testFromPayloadMapsEveryField() throws {
        let payload = ChatApprovalPayload(
            id: 9, tool: "create_jira_issue", title: "Create jira issue", argsDisplay: #"{"summary":"x"}"#,
            argsSHA256: "abc123", status: "applied", reason: "asked", external: true, error: "boom",
            result: ["url": "https://example.com/acme-1", "label": "ACME-1", "target_id": "7"], turnID: "t1",
            argsComplete: true
        )
        let action = ChatAgentAction(payload: payload)
        XCTAssertEqual(action.id, 9)
        XCTAssertEqual(action.tool, "create_jira_issue")
        XCTAssertEqual(action.argsJSON, #"{"summary":"x"}"#)
        XCTAssertEqual(action.argsSHA256, "abc123")
        XCTAssertEqual(action.status, "applied")
        XCTAssertEqual(action.reason, "asked")
        XCTAssertTrue(action.external)
        XCTAssertEqual(action.error, "boom")
        XCTAssertEqual(action.turnID, "t1")
        XCTAssertTrue(action.argsComplete)
        XCTAssertEqual(action.resultString("url"), "https://example.com/acme-1")
        XCTAssertEqual(action.resultString("label"), "ACME-1")
        XCTAssertEqual(action.resultWebURL("url"), URL(string: "https://example.com/acme-1"))
        XCTAssertEqual(action.argString("summary"), "x")

        // A payload from a daemon one version behind: the card fields at their defaults.
        let old = try ChatWireCoder.makeDecoder().decode(ChatApprovalPayload.self, from: Data(#"""
            {"id": 3, "tool": "send_slack_message", "title": "Send slack message", "args_display": "{}",
             "args_sha256": "def", "status": "pending"}
            """#.utf8))
        let fromOld = ChatAgentAction(payload: old)
        XCTAssertFalse(fromOld.external)
        XCTAssertEqual(fromOld.error, "")
        XCTAssertEqual(fromOld.resultJSON, "")
        XCTAssertEqual(fromOld.turnID, "")
        XCTAssertFalse(fromOld.argsComplete)
        XCTAssertEqual(fromOld.reason, "")
        XCTAssertTrue(fromOld.isPending)
    }

    /// The server's word on an artifact edit nobody finishes; a row the device read itself takes it from the payload,
    /// and a row that has since ended is not interrupted whatever an older page said.
    func testInterruptedComesFromThePayload() {
        func payload(_ status: String, _ interrupted: Bool) -> ChatApprovalPayload {
            ChatApprovalPayload(id: 9, tool: "artifact_edit", title: "", argsDisplay: "{}", argsSHA256: "a", status: status,
                                interrupted: interrupted)
        }
        XCTAssertTrue(ChatAgentAction(payload: payload("executing", true)).isInterrupted)
        XCTAssertFalse(ChatAgentAction(payload: payload("executing", false)).isInterrupted)
        func row(_ status: String) -> ChatAgentAction { ChatAgentAction(id: 9, tool: "artifact_edit", argsJSON: "{}", status: status) }
        XCTAssertTrue(row("executing").withServerFlags(of: payload("executing", true)).isInterrupted)
        XCTAssertTrue(row("approved").withServerFlags(of: payload("approved", true)).isInterrupted)
        XCTAssertFalse(row("executing").withServerFlags(of: payload("executing", false)).isInterrupted)
        XCTAssertFalse(row("applied").withServerFlags(of: payload("executing", true)).isInterrupted, "it landed after all")
        XCTAssertEqual(row("executing").withServerFlags(of: payload("executing", false)), row("executing"))
    }

    /// The state of a line to an agent comes from the payload and the feed action alike, onto a row the device read
    /// itself too; without the field (an older engine) there is none.
    func testLineStateComesFromThePayload() throws {
        func json(_ state: String) -> Data {
            Data(#"{"id": 4, "tool": "watchman_agent_line", "status": "applied"\#(state)}"#.utf8)
        }
        let decoder = ChatWireCoder.makeDecoder()
        let row = ChatAgentAction(id: 4, tool: "watchman_agent_line", argsJSON: "{}", status: "applied")
        let line = #", "state_text": "delivered 12:31", "state_kind": "done""#
        for (state, want) in [(line, "delivered 12:31"), ("", nil)] as [(String, String?)] {
            let kind: ChatAgentAction.LineKind? = want == nil ? nil : .done
            let payload = try decoder.decode(ChatApprovalPayload.self, from: json(state))
            let feed = ChatApprovalPayload(action: try decoder.decode(ChatFeed.Action.self, from: json(state)))
            for payload in [payload, feed] {
                XCTAssertEqual(ChatAgentAction(payload: payload).lineState, want)
                XCTAssertEqual(row.withServerFlags(of: payload).lineState, want)
                XCTAssertEqual(ChatAgentAction(payload: payload).lineKind, kind)
                XCTAssertEqual(row.withServerFlags(of: payload).lineKind, kind)
            }
        }
    }

    /// The state the device read itself is newer than the payload's (the Mac reads the line on its own; the payload only
    /// changes with a feed event), so it is kept, its kind with it.
    func testLineStateTheDeviceReadIsKept() throws {
        let row = ChatAgentAction(id: 4, tool: "watchman_agent_line", argsJSON: "{}", status: "applied")
            .withLine(text: "delivered 12:31", kind: .done)
        for state in ["", #", "state_text": "waits for the prompt", "state_kind": "waiting""#] {
            let json = #"{"id": 4, "tool": "watchman_agent_line", "status": "applied"\#(state)}"#
            let payload = try ChatWireCoder.makeDecoder().decode(ChatApprovalPayload.self, from: Data(json.utf8))
            XCTAssertEqual(row.withServerFlags(of: payload), row)
        }
    }

    /// The chat feed's `dismissed_at` (mobile Inbox spec §12.9): a dismissed session call stops awaiting dismissal; a
    /// payload or feed action without the field (an older engine) reads as not dismissed.
    func testDismissedAtDecodesWithAndWithoutTheField() throws {
        let unknown = ConnectorCallProposal.sessionEndedWhileRunning
        let json = #"{"id": 4, "tool": "claude_ai_connector_call", "status": "failed", "error": "\#(unknown)""#
        let decoder = ChatWireCoder.makeDecoder()
        let dismissed = try decoder.decode(ChatApprovalPayload.self, from: Data((json + #", "dismissed_at": "2026-11-18T09:00:00Z"}"#).utf8))
        XCTAssertEqual(dismissed.dismissedAt, "2026-11-18T09:00:00Z")
        XCTAssertFalse(ConnectorCallProposal.awaitsDismissal(ChatAgentAction(payload: dismissed)))
        let older = try decoder.decode(ChatApprovalPayload.self, from: Data((json + "}").utf8))
        XCTAssertEqual(older.dismissedAt, "")
        XCTAssertTrue(ConnectorCallProposal.awaitsDismissal(ChatAgentAction(payload: older)))
        let feedAction = try decoder.decode(ChatFeed.Action.self, from: Data((json + #", "dismissed_at": "x"}"#).utf8))
        XCTAssertEqual(ChatApprovalPayload(action: feedAction).dismissedAt, "x")
        XCTAssertEqual(try decoder.decode(ChatFeed.Action.self, from: Data((json + "}").utf8)).dismissedAt, "")
    }

    func testClippedArgsYieldNoEditableProposal() throws {
        let args = ##"{"text":"hi","target":{"account_id":1,"workspace":"Acme","channel_id":"CGEN","label":"#general"}}"##
        func action(complete: Bool) -> ChatAgentAction {
            ChatAgentAction(payload: ChatApprovalPayload(
                id: 7, tool: SlackSendProposal.tool, title: "", argsDisplay: args, argsSHA256: "abc",
                status: "pending", argsComplete: complete
            ))
        }
        let clipped = try XCTUnwrap(SlackSendProposal(action: action(complete: false)), "still read for display")
        XCTAssertEqual(clipped.recipientLine, "To: #general in Acme")
        XCTAssertEqual(clipped.text, "hi")
        XCTAssertFalse(clipped.editable)
        XCTAssertTrue(try XCTUnwrap(SlackSendProposal(action: action(complete: true))).editable)
    }

    // MARK: - The approve digest (AGENT-07)

    /// A payload-built action pins the digest the payload carries, never a hash of its display text.
    func testPayloadBuiltApproveDigestIsThePayloads() {
        let action = ChatAgentAction(payload: ChatApprovalPayload(
            id: 1, tool: "create_idea", title: "", argsDisplay: "{\n  \"essence\": \"x\"\n}", argsSHA256: "abc123",
            status: "pending"
        ))
        XCTAssertFalse(action.argsStored)
        XCTAssertEqual(action.approveDigest, "abc123")

        let noDigest = ChatAgentAction(payload: ChatApprovalPayload(
            id: 1, tool: "create_idea", title: "", argsDisplay: "{}", argsSHA256: "", status: "pending"
        ))
        XCTAssertNil(noDigest.approveDigest, "display text is never hashed")
    }

    /// A row-built action hashes its stored args (Go `tools.ArgsSHA256`).
    func testRowBuiltApproveDigestHashesTheStoredArgs() {
        let action = ChatAgentAction(id: 1, tool: "create_idea", argsJSON: "{}")
        XCTAssertTrue(action.argsStored)
        // sha256("{}")
        XCTAssertEqual(action.approveDigest, "44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a")
    }

    // MARK: - Clipped args: too long to show here, not unreadable

    private func clipped(_ tool: String, _ display: String) -> ChatAgentAction {
        ChatAgentAction(payload: ChatApprovalPayload(
            id: 4, tool: tool, title: "", argsDisplay: display, argsSHA256: "abc", status: "pending", argsComplete: false
        ))
    }

    func testClippedSlackSaysTooLong() {
        let action = clipped(SlackSendProposal.tool, #"{"text":"aaaa…"#)
        XCTAssertTrue(action.argsClipped)
        XCTAssertNil(SlackSendProposal(action: action))
        XCTAssertEqual(ActionSummaryLines.summaryLines(for: action), [SlackSendProposal.clippedNote])
        XCTAssertEqual(action.approveDigest, "abc", "Approve stays, pinned")
    }

    func testClippedConnectorCallIsNotUnreadable() {
        let action = clipped(ConnectorCallProposal.tool, #"{"input":{"body":"aaaa…"#)
        XCTAssertTrue(action.argsClipped)
        XCTAssertFalse(ConnectorCallProposal.isUnreadable(action))
        XCTAssertTrue(ConnectorCallProposal.canApprove(action, sessionHolds: true))
        XCTAssertEqual(ActionSummaryLines.summaryLines(for: action), [ConnectorCallProposal.clippedNote])

        // Whole args that cannot be read stay unreadable.
        let broken = ChatAgentAction(id: 4, tool: ConnectorCallProposal.tool, argsJSON: #"{"server":"s"}"#)
        XCTAssertTrue(ConnectorCallProposal.isUnreadable(broken))
    }

    func testClippedConfluenceEditKeepsApproveBehindItsFlag() {
        let action = clipped(ConfluenceEdit.tool, #"{"base_version":7,"new_storage":"<p>aaaa…"#)
        XCTAssertTrue(action.argsClipped)
        XCTAssertNil(ConfluenceEdit.proposal(for: action), "no diff")
        XCTAssertEqual(ConfluenceEdit.canApprove(action), ConfluenceEdit.allowsApproveWhenClipped)
        XCTAssertTrue(ConfluenceEdit.allowsApproveWhenClipped, "today's phone behaviour until the owner decides (F7)")
        XCTAssertEqual(ActionSummaryLines.summaryLines(for: action), [ConfluenceEdit.clippedNote])

        // Whole args without changes stay unreadable, and offer no Approve (F7).
        let unreadable = ChatAgentAction(id: 4, tool: ConfluenceEdit.tool, argsJSON: #"{"base_version":7}"#)
        XCTAssertFalse(unreadable.argsClipped)
        XCTAssertFalse(ConfluenceEdit.canApprove(unreadable))
        XCTAssertEqual(ActionSummaryLines.summaryLines(for: unreadable), ["Unreadable Confluence edit proposal"])
    }

    /// An older daemon's payload says nothing of completeness; whole args that parse are read as usual.
    func testIncompleteButParsableArgsAreNotClipped() {
        let action = clipped("create_idea", #"{"essence":"x"}"#)
        XCTAssertFalse(action.argsClipped)
        XCTAssertEqual(ActionSummaryLines.summaryLines(for: action), ["x"])
    }

    /// A chat's built-in call (`builtin_tool_call`, #2595) is session-applied like a connector call: an approved one
    /// waits for its chat session and offers no Retry, a failed one is never re-run.
    func testBuiltinToolCallIsSessionApplied() {
        for status in ["approved", "failed"] {
            let action = ChatAgentAction(id: 1, tool: ChatAgentAction.builtinToolCallTool, status: status)
            XCTAssertTrue(action.isSessionApplied, status)
            XCTAssertFalse(action.canRetry, status)
        }
        XCTAssertTrue(ChatAgentAction(id: 2, tool: "create_jira_issue", status: "approved").canRetry)
    }

    // MARK: - What a Watchman write replaced (#2986)

    /// A done `watchman_instruction_set` row shows the instruction it replaced, on the phone (the relay's text) and on
    /// the Mac (the stored result); a goal write renders its stored object as one line; nothing replaced, no line.
    func testDoneWatchmanWriteShowsWhatItReplaced() {
        let args = #"{"scope":"session","ref_id":4,"text":"run the billing tests"}"#
        let phone = ChatAgentAction(payload: ChatApprovalPayload(
            id: 1, tool: "watchman_instruction_set", title: "", argsDisplay: args, argsSHA256: "abc",
            status: "applied", result: ["previous": "keep the tests green"], argsComplete: true
        ))
        XCTAssertEqual(ActionSummaryLines.summaryLines(for: phone),
                       ["Instruction for session #4:", "run the billing tests", "Was: keep the tests green"])

        let mac = ChatAgentAction(id: 2, tool: "watchman_instruction_set", argsJSON: args, status: "applied",
                                  resultJSON: #"{"scope":"session","ref_id":4,"previous":"keep the tests green"}"#)
        XCTAssertEqual(ActionSummaryLines.summaryLines(for: mac).last, "Was: keep the tests green")

        let goal = ChatAgentAction(
            id: 3, tool: "watchman_goal_set", argsJSON: #"{"target_id":3,"goal":"Ship billing","criteria":["tests pass"]}"#,
            status: "applied",
            resultJSON: #"{"target_id":3,"previous":{"goal":"Ship v1","criteria":["tests pass","lint clean"]}}"#
        )
        XCTAssertEqual(ActionSummaryLines.summaryLines(for: goal).last, "Was: Ship v1 — done when: tests pass; lint clean")

        let first = ChatAgentAction(id: 4, tool: "watchman_instruction_set", argsJSON: args, status: "applied",
                                    resultJSON: #"{"scope":"session","ref_id":4,"previous":""}"#)
        XCTAssertEqual(ActionSummaryLines.summaryLines(for: first), ["Instruction for session #4:", "run the billing tests"])
    }

    /// A done `watchman_criterion_tasks` row shows the task list it replaced, as the phone's text and from the Mac's
    /// stored ids; an empty list before, no line.
    func testDoneCriterionTasksShowTheListTheyReplaced() {
        let args = #"{"criterion":1,"revision":2,"target_ids":[7],"reason":"it delivers it"}"#
        func action(_ previous: String) -> ChatAgentAction {
            ChatAgentAction(id: 5, tool: "watchman_criterion_tasks", argsJSON: args, status: "applied",
                            resultJSON: #"{"criterion":1,"target_ids":[7],"previous":\#(previous)}"#)
        }
        XCTAssertEqual(ActionSummaryLines.summaryLines(for: action("[4,5]")).last, "Was: #4, #5")
        XCTAssertFalse(ActionSummaryLines.summaryLines(for: action("[]")).contains { $0.hasPrefix("Was:") })

        let phone = ChatAgentAction(payload: ChatApprovalPayload(
            id: 5, tool: "watchman_criterion_tasks", title: "", argsDisplay: args, argsSHA256: "abc",
            status: "applied", result: ["previous": "#4, #5"], argsComplete: true
        ))
        XCTAssertEqual(ActionSummaryLines.summaryLines(for: phone).last, "Was: #4, #5")
    }

    /// Args over the args_display limit reach the phone clipped; the "Was:" line comes from the result, which is whole,
    /// so it still shows under the "too long" preview.
    func testClippedArgsKeepWhatAWatchmanWriteReplaced() {
        let longText = String(repeating: "x", count: 4100)
        let clipped = String(#"{"scope":"session","ref_id":4,"text":""# + longText).prefix(4000)
        let action = ChatAgentAction(payload: ChatApprovalPayload(
            id: 5, tool: "watchman_instruction_set", title: "", argsDisplay: String(clipped), argsSHA256: "abc",
            status: "applied", result: ["previous": "keep the tests green"], argsComplete: false
        ))
        XCTAssertTrue(action.argsClipped)
        let lines = ActionSummaryLines.summaryLines(for: action)
        XCTAssertEqual(lines.last, "Was: keep the tests green")
        XCTAssertEqual(lines.count, 2, "the clipped preview, then what it replaced")
    }

    /// The Watchman goal chat's close_session (Go `Tool.NoRetry`) is never run twice: a failed close offers no Retry
    /// and no Reject, only Dismiss.
    func testFailedCloseSessionIsNeverRetried() {
        let action = ChatAgentAction(id: 1, tool: "close_session", status: "failed")
        XCTAssertFalse(action.canRetry)
        XCTAssertFalse(action.canRejectFailure)
        XCTAssertTrue(action.awaitsNoRetryDismissal)
    }

    /// The note beside Dismiss follows the row's surface (Go `inboxfeed.noRetryReason`): the goal chat's rows ask
    /// Watchman, the console's keep the Tune note; the phone's payload has no surface, so only the three `watchman_*`
    /// tools name Watchman there.
    func testAskAgainNoteFollowsTheRowsSurface() {
        let goalChat = ChatAgentAction(id: 1, tool: "message_session", surface: "watchman", status: "failed")
        XCTAssertEqual(goalChat.askAgainNote, "Ask Watchman to do it again.")
        let console = ChatAgentAction(id: 2, tool: "message_session", surface: "orchestrator", status: "failed")
        XCTAssertEqual(console.askAgainNote, ChatAgentAction.askAgainNote)
        let phone = ChatAgentAction(id: 3, tool: "watchman_goal_set", status: "failed")
        XCTAssertEqual(phone.askAgainNote, "Ask Watchman to do it again.")
    }

    /// A failed artifact edit is asked of its own chat again (Go `inboxfeed.reasonNoRetryArtifact`), whatever the surface.
    func testAskAgainNoteOfAnArtifactEditNamesTheChat() {
        for surface in ["main", "", "watchman"] {
            let edit = ChatAgentAction(id: 4, tool: "artifact_edit", surface: surface, status: "failed")
            XCTAssertTrue(edit.awaitsNoRetryDismissal)
            XCTAssertEqual(edit.askAgainNote, "Ask the chat to edit the artifact again.")
        }
    }

    /// The phone's payload carries the row's surface (Go `FeedAction.surface`): each surface's failed
    /// `message_session` names its own chat; a payload from an older engine falls back to the tool's name.
    func testPayloadSurfaceDecidesTheAskAgainNote() throws {
        func note(_ surface: String?) throws -> String {
            let tail = surface.map { #", "surface": "\#($0)""# } ?? ""
            let json = #"{"id": 5, "tool": "message_session", "status": "failed", "argsDisplay": "{}", "argsSha256": "a""#
                + tail + "}"
            let payload = try ChatWireCoder.makeDecoder().decode(ChatApprovalPayload.self, from: Data(json.utf8))
            return ChatAgentAction(payload: payload).askAgainNote
        }
        XCTAssertEqual(try note("watchman"), ChatAgentAction.askWatchmanAgainNote)
        XCTAssertEqual(try note("orchestrator"), ChatAgentAction.askAgainNote)
        XCTAssertEqual(try note(nil), ChatAgentAction.askAgainNote)
    }

    /// An edit stranded mid-apply: the part says it on every page, an older daemon's payload reads as not interrupted.
    func testPayloadCarriesInterrupted() throws {
        func decoded(_ tail: String) throws -> ChatApprovalPayload {
            let json = #"{"id": 6, "tool": "artifact_edit", "status": "executing", "args_sha256": "a""# + tail + "}"
            return try ChatWireCoder.makeDecoder().decode(ChatApprovalPayload.self, from: Data(json.utf8))
        }
        XCTAssertTrue(try decoded(#", "interrupted": true"#).interrupted)
        XCTAssertFalse(try decoded("").interrupted)

        func action(_ interrupted: Bool) -> ChatFeed.Action {
            ChatFeed.Action(id: 6, tool: "artifact_edit", title: "", argsDisplay: "{}", argsSHA256: "a", status: "executing",
                            interrupted: interrupted)
        }
        XCTAssertTrue(ChatApprovalPayload(action: action(true)).interrupted)
        XCTAssertFalse(ChatApprovalPayload(action: action(false)).interrupted)
    }

    /// A done close on the goal chat shows its result line under the card (spec 2026-12-13 §7); a failed or
    /// line-less one adds nothing.
    func testDoneGoalChatRowShowsResultLine() {
        let done = ChatAgentAction(id: 1, tool: "close_session", argsJSON: #"{"session_id":12}"#, surface: "watchman",
                                   status: "applied", resultJSON: #"{"line":"Closed #12: worktree removed"}"#)
        XCTAssertEqual(ActionSummaryLines.summaryLines(for: done).last, "Closed #12: worktree removed")
        let phone = ChatAgentAction(payload: ChatApprovalPayload(
            id: 2, tool: "close_session", title: "", argsDisplay: #"{"session_id":12}"#, argsSHA256: "abc",
            status: "applied", result: ["line": "Closed #12: worktree removed"], argsComplete: true, surface: "watchman"
        ))
        XCTAssertEqual(ActionSummaryLines.summaryLines(for: phone).last, "Closed #12: worktree removed")
        for tool in ["stop_session", "restart_session", "start_project_session", "message_session", "answer_ask"] {
            let row = ChatAgentAction(id: 4, tool: tool, argsJSON: "{}", surface: "watchman", status: "applied",
                                      resultJSON: #"{"line":"Done #1"}"#)
            XCTAssertEqual(ActionSummaryLines.summaryLines(for: row).last, "Done #1", tool)
        }
        let console = ChatAgentAction(id: 5, tool: "close_session", argsJSON: "{}", surface: "orchestrator",
                                      status: "applied", resultJSON: #"{"line":"Closed #12"}"#)
        XCTAssertFalse(ActionSummaryLines.summaryLines(for: console).contains("Closed #12"))
        let bare = ChatAgentAction(id: 3, tool: "close_session", argsJSON: #"{"session_id":12}"#, status: "applied")
        XCTAssertEqual(ActionSummaryLines.summaryLines(for: bare), [#"{"session_id":12}"#])
    }
}
