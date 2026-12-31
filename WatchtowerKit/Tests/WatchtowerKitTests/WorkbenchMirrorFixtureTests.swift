/// Frozen fixtures for the workbench slice kinds (mobile POC spec §4.2–§4.9)
/// and the workbench action params (§5.2). The fixture files under
/// `WatchtowerKit/Tests/Fixtures/workbench/` are the wire the hub's encoder
/// must produce; the owner-ask answer is pinned against the Go fixtures in
/// `internal/asks/testdata/answers`.
///
/// Plain imports (no @testable): every symbol here is the public surface the
/// phone app builds against.
import WatchtowerKit
import WatchtowerSync
import XCTest

final class WorkbenchMirrorFixtureTests: XCTestCase {
    private let t0 = Date(timeIntervalSince1970: 1_700_000_000)

    // MARK: - Fixture files

    private static let kitTests = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent() // WatchtowerKitTests
        .deletingLastPathComponent() // Tests

    private func fixture(_ name: String) throws -> Data {
        try Data(contentsOf: Self.kitTests.appendingPathComponent("Fixtures/workbench/\(name).json"))
    }

    private func object(_ name: String) throws -> [String: Any] {
        try XCTUnwrap(JSONSerialization.jsonObject(with: try fixture(name)) as? [String: Any])
    }

    private func data(_ object: [String: Any]) throws -> Data {
        try JSONSerialization.data(withJSONObject: object, options: [.sortedKeys])
    }

    // MARK: - Kinds

    func testWorkbenchSliceKindsAreFrozen() {
        XCTAssertEqual(SliceKind.workbench.rawValue, "workbench")
        XCTAssertEqual(SliceKind.workbenchTarget.rawValue, "workbench_target")
        XCTAssertEqual(SliceKind.workbenchComment.rawValue, "workbench_comment")
        XCTAssertEqual(SliceKind.terminalSession.rawValue, "terminal_session")
        XCTAssertEqual(SliceKind.ownerAsk.rawValue, "owner_ask")
        XCTAssertEqual(SliceKind.sessionReport.rawValue, "session_report")
        XCTAssertEqual(SliceKind.sessionTimeline.rawValue, "session_timeline")
        XCTAssertEqual(SliceKind.permissionRequest.rawValue, "permission_request")
        XCTAssertEqual(SliceKind.sessionChat.rawValue, "session_chat")
        XCTAssertEqual(PermissionRequest.sliceKind, .permissionRequest)

        XCTAssertEqual(Workbench.sliceKind, .workbench)
        XCTAssertEqual(WorkbenchTarget.sliceKind, .workbenchTarget)
        XCTAssertEqual(WorkbenchComment.sliceKind, .workbenchComment)
        XCTAssertEqual(TerminalSessionState.sliceKind, .terminalSession)
        XCTAssertEqual(OwnerAsk.sliceKind, .ownerAsk)
        XCTAssertEqual(SessionReport.sliceKind, .sessionReport)
        XCTAssertEqual(SessionTimeline.sliceKind, .sessionTimeline)
    }

    func testWorkbenchActionKindsAreFrozen() throws {
        // Anchored at ask_answer, so a kind appended after the chat kinds
        // (the Tune and Watchman ones) does not shift the slice.
        let start = try XCTUnwrap(ActionKind.allCases.firstIndex(of: .askAnswer))
        XCTAssertEqual(
            // 28 kinds plus session_close
            ActionKind.allCases[start...].prefix(29).map(\.rawValue),
            [
                "ask_answer", "board_target_status", "board_target_priority", "board_comment_add",
                "board_comment_reply", "board_target_create", "session_start", "session_input",
                "session_input_cancel", "session_finish_request", "session_stop", "session_report_request",
                "permission_answer", "session_interrupt", "session_chat_request", "automation_run", "session_close",
                "chat_new", "chat_turn", "chat_cancel", "chat_feed_request", "chat_page", "chat_search", "chat_read",
                "chat_branch_select", "chat_manage", "chat_action_answer", "chat_entity_search", "chat_skills_list"
            ]
        )
    }

    /// #534: Ready to check and its purple tone are known values, appended
    /// after the earlier ones, and decode from the wire.
    func testReadyToCheckAndPurpleAreKnown() throws {
        let decoder = JSONDecoder()
        let kind = try decoder.decode(TerminalSessionState.Kind.self, from: Data(#""ready_to_check""#.utf8))
        let tone = try decoder.decode(TerminalSessionState.Tone.self, from: Data(#""purple""#.utf8))
        XCTAssertEqual(kind, .readyToCheck)
        XCTAssertTrue(kind.isKnown)
        XCTAssertEqual(tone, .purple)
        XCTAssertTrue(tone.isKnown)
        XCTAssertEqual(TerminalSessionState.Kind.knownValues.last, .specReview)
        XCTAssertEqual(TerminalSessionState.Tone.knownValues.last, .purple)
    }

    func testOpenWireValuesAreFrozen() {
        XCTAssertEqual(
            WorkbenchTargetStatus.knownValues.map(\.rawValue),
            ["todo", "in_progress", "in_review", "blocked", "done", "dismissed", "snoozed"]
        )
        XCTAssertEqual(
            WorkbenchTargetStatus.editable.map(\.rawValue),
            ["todo", "in_progress", "in_review", "blocked", "done", "dismissed"]
        )
        XCTAssertEqual(WorkbenchTargetPriority.knownValues.map(\.rawValue), ["high", "medium", "low"])
        XCTAssertEqual(WorkbenchStatusActor.knownValues.map(\.rawValue), ["agent", "owner", "system"])
        XCTAssertEqual(WorkbenchComment.Author.knownValues.map(\.rawValue), ["owner", "agent"])
        XCTAssertEqual(WorkbenchComment.Status.knownValues.map(\.rawValue), ["open", "resolved", "outdated"])
        XCTAssertEqual(
            TerminalSessionState.Kind.knownValues.map(\.rawValue),
            [
                "working", "running", "waiting_on_ask", "needs_approval", "finished", "stopped", "failed", "not_started",
                "ready_to_check", "spec_review"
            ]
        )
        XCTAssertEqual(
            TerminalSessionState.Tone.knownValues.map(\.rawValue),
            ["green", "orange", "blue", "red", "secondary", "purple"]
        )
        XCTAssertEqual(TerminalSessionState.Agent.knownValues.map(\.rawValue), ["claude_code", "codex_cli", "opencode", "agy", "copilot"])
        XCTAssertEqual(OwnerAsk.Kind.knownValues.map(\.rawValue), ["review", "check", "question"])
        XCTAssertEqual(OwnerAsk.Status.knownValues.map(\.rawValue), ["open", "answered", "delivered", "withdrawn"])
        XCTAssertEqual(OwnerAsk.WithdrawnReason.knownValues.map(\.rawValue), ["agent", "superseded"])
        XCTAssertEqual(OwnerAskAnswer.Verdict.knownValues.map(\.rawValue), ["approved", "changes"])
        XCTAssertEqual(OwnerAskAnswer.CheckState.knownValues.map(\.rawValue), ["ok", "broken", "skipped"])
        XCTAssertEqual(
            SessionTimeline.Milestone.Kind.knownValues.map(\.rawValue),
            [
                "state", "ask_opened", "ask_answered", "ask_withdrawn", "target_linked",
                "target_status", "phase", "pr", "finished"
            ]
        )
        XCTAssertEqual(SessionStartParams.Mode.knownValues.map(\.rawValue), ["new", "open_existing"])
        XCTAssertEqual(WorkbenchAutomation.Kind.knownValues.map(\.rawValue), ["manual", "button", "scheduled"])
        XCTAssertEqual(
            WorkbenchAutomation.State.knownValues.map(\.rawValue),
            ["runnable", "running", "needs_confirmation", "disabled", "parse_error", "form_on_mac"]
        )
    }

    // MARK: - Each kind decodes its frozen fixture

    func testWorkbenchFixture() throws {
        let workbench = try Workbench.decode(payload: try fixture("workbench"))
        XCTAssertEqual(workbench.id, 7)
        XCTAssertEqual(workbench.name, "Acme")
        XCTAssertNil(workbench.nameClipped)
        XCTAssertEqual(workbench.descriptionClipped, true)
        XCTAssertEqual(workbench.folderDisplay, "~/Projects/acme")
        XCTAssertEqual(workbench.branch, "feature/acme-export")
        XCTAssertFalse(workbench.detached)
        XCTAssertEqual(workbench.changes, 3)
        XCTAssertEqual(workbench.defaultAgent, .codexCLI)
        XCTAssertEqual(
            workbench.automations,
            [
                WorkbenchAutomation(
                    id: 3, name: "Release notes", kind: .button, asksFirst: true, state: .runnable,
                    lastRunStatus: "succeeded", lastRunAt: t0,
                    inputs: [StartFormField(key: "project", label: "Project", type: .select, options: ["OPS", "WT"],
                                            defaultValue: .string("WT"), required: true)]
                ),
                WorkbenchAutomation(id: 4, name: "Nightly triage", kind: .scheduled, asksFirst: false, state: .needsConfirmation),
                WorkbenchAutomation(id: 5, name: "Quarterly review", kind: .manual, asksFirst: false, state: .formOnMac)
            ]
        )
        XCTAssertEqual(workbench.openAsks, 2)
        XCTAssertEqual(workbench.openTargets, 9)
        XCTAssertEqual(workbench.inProgressTargets, 2)
        XCTAssertEqual(workbench.blockedTargets, 1)
        XCTAssertEqual(workbench.doneTargets, 5)
        XCTAssertEqual(
            workbench.sessionCounts,
            Workbench.SessionCounts(
                working: 1, waiting: 1, needsApproval: 1, finished: 1, failed: 0, stopped: 2, notRunning: 3
            )
        )
        XCTAssertEqual(workbench.lastSessionActivity, t0)
        XCTAssertEqual(workbench.archiveAfterDays, 14)
        XCTAssertEqual(workbench.targetsMore, 1)
        XCTAssertEqual(workbench.boardColumns, ["Backlog", "Todo", "Coding"])
    }

    /// #1781: a hub older than the lane order (or a workbench without
    /// columns) sends no `board_columns`; the record still decodes.
    func testWorkbenchWithoutBoardColumnsDecodes() throws {
        var json = try object("workbench")
        json["board_columns"] = nil
        let workbench = try Workbench.decode(payload: try data(json))
        XCTAssertNil(workbench.boardColumns)
        XCTAssertEqual(workbench.id, 7)
    }

    /// #2683: an automation's start form arrives as `inputs` (`[]` without one).
    func testAutomationInputsDecoded() throws {
        let automations = try XCTUnwrap(try Workbench.decode(payload: try fixture("workbench")).automations)
        XCTAssertEqual(automations.map(\.id), [3, 4, 5])
        XCTAssertEqual(automations[0].inputs, [
            StartFormField(key: "project", label: "Project", type: .select, options: ["OPS", "WT"], defaultValue: .string("WT"), required: true)
        ])
        XCTAssertFalse(automations[0].inputsUnreadable)
        XCTAssertEqual(automations[1].inputs, [])
        // A form that did not fit the record: `inputs` null, run from the Mac.
        XCTAssertEqual(automations[2].state, .formOnMac)
        XCTAssertEqual(automations[2].inputs, [])
        XCTAssertFalse(automations[2].inputsUnreadable)
    }

    /// A hub older than the start form sends no `inputs`: no form. A field type this build does not know makes
    /// the form unreadable, never "no form", and the workbench still decodes.
    func testAutomationWithoutInputsDecodes() throws {
        var json = try object("workbench")
        var automations = try XCTUnwrap(json["automations"] as? [[String: Any]])
        automations[0]["inputs"] = nil
        automations[1]["inputs"] = [["key": "when", "label": "When", "type": "date"]]
        json["automations"] = automations
        let decoded = try XCTUnwrap(try Workbench.decode(payload: try data(json)).automations)
        XCTAssertEqual(decoded[0].inputs, [])
        XCTAssertFalse(decoded[0].inputsUnreadable)
        XCTAssertEqual(decoded[1].inputs, [])
        XCTAssertTrue(decoded[1].inputsUnreadable)
    }

    /// An unreadable form stays unreadable through encode → decode: its payload is written back as it came, and a
    /// record built as unreadable writes a marker that never reads as a form.
    func testUnreadableFormSurvivesARoundTrip() throws {
        var json = try object("workbench")
        var automations = try XCTUnwrap(json["automations"] as? [[String: Any]])
        automations[1]["inputs"] = [["key": "when", "label": "When", "type": "date"]]
        json["automations"] = automations
        let unreadable = try XCTUnwrap(try Workbench.decode(payload: try data(json)).automations?[1])
        let built = WorkbenchAutomation(id: 9, name: "B", kind: .manual, asksFirst: false, state: .runnable, inputsUnreadable: true)
        for automation in [unreadable, built] {
            let again = try RelayCoder.makeDecoder().decode(
                WorkbenchAutomation.self, from: try RelayCoder.makeEncoder().encode(automation))
            XCTAssertTrue(again.inputsUnreadable, automation.name)
            XCTAssertEqual(again.inputs, [])
        }
        let readable = try XCTUnwrap(try Workbench.decode(payload: try fixture("workbench")).automations?.first)
        let again = try RelayCoder.makeDecoder().decode(WorkbenchAutomation.self, from: try RelayCoder.makeEncoder().encode(readable))
        XCTAssertEqual(again, readable)
    }

    /// The hub contract's `automation_run` case with `input` reads back as the phone's params, its value keys
    /// verbatim (the coder's key strategy never rewrites dictionary keys).
    func testAutomationRunContractCaseDecodes() throws {
        let url = Self.kitTests.appendingPathComponent("Fixtures/link/hub_contract_cases.json")
        let root = try XCTUnwrap(JSONSerialization.jsonObject(with: Data(contentsOf: url)) as? [String: Any])
        let cases = try XCTUnwrap(root["action"] as? [[String: Any]])
        let run = try XCTUnwrap(cases.first { $0["name"] as? String == "automation_run_with_input" })
        let payload = try RelayCoder.makeDecoder().decode(
            ActionRequestPayload.self, from: JSONSerialization.data(withJSONObject: try XCTUnwrap(run["json"])))
        XCTAssertEqual(
            try AutomationRunParams(wireParams: payload.params),
            AutomationRunParams(workbenchID: 7, confirmed: true, input: [
                "project": .string("OPS"), "days_back": .integer(7), "ratio": .double(7.5), "dry": .bool(true),
                "note": .string("line one\nline two")
            ])
        )
    }

    /// A hub older than Codex support sends no `default_agent` (board #399):
    /// the record still decodes, and the phone reads Claude Code.
    func testWorkbenchWithoutDefaultAgentDecodes() throws {
        var json = try XCTUnwrap(JSONSerialization.jsonObject(with: try fixture("workbench")) as? [String: Any])
        json["default_agent"] = nil
        let workbench = try Workbench.decode(payload: try JSONSerialization.data(withJSONObject: json))
        XCTAssertNil(workbench.defaultAgent)
        XCTAssertEqual(workbench.id, 7)
    }

    func testWorkbenchTargetFixture() throws {
        let target = try WorkbenchTarget.decode(payload: try fixture("workbench_target"))
        XCTAssertEqual(target.id, 415)
        XCTAssertEqual(target.workbenchID, 7)
        XCTAssertEqual(target.parentID, 400)
        XCTAssertEqual(target.text, "Archive Closed Targets Now")
        XCTAssertEqual(target.status, .inProgress)
        XCTAssertEqual(target.priority, .high)
        XCTAssertEqual(target.progress, 0.5)
        XCTAssertEqual(target.branch, "feature/acme-export")
        XCTAssertEqual(target.pr, "175")
        XCTAssertFalse(target.archived)
        XCTAssertEqual(target.childrenCount, 0)
        XCTAssertEqual(target.openComments, 2)
        XCTAssertEqual(target.unreadForOwner, 1)
        XCTAssertEqual(target.openAsks, 1)
        XCTAssertEqual(target.sessionIDs, [31, 32])
        XCTAssertNil(target.sessionIDsMore)
        XCTAssertEqual(target.lastStatusAt, t0.addingTimeInterval(-1000))
        XCTAssertEqual(target.lastStatusActor, .agent)
        XCTAssertEqual(target.workOnPrompt, "Work on target #415: Archive Closed Targets Now.")
        XCTAssertEqual(target.createdAt, t0.addingTimeInterval(-10000))
        XCTAssertEqual(target.updatedAt, t0)
        XCTAssertNil(target.textClipped)
    }

    func testWorkbenchCommentFixture() throws {
        let comment = try WorkbenchComment.decode(payload: try fixture("workbench_comment"))
        XCTAssertEqual(comment.id, 88)
        XCTAssertEqual(comment.workbenchID, 7)
        XCTAssertEqual(comment.targetID, 415)
        XCTAssertEqual(comment.parentID, 80)
        XCTAssertEqual(comment.author, .agent)
        XCTAssertEqual(comment.agentLabel, "claude")
        XCTAssertEqual(comment.body, "The plan is on the board. One question on the menu wording.")
        XCTAssertEqual(comment.status, .open)
        XCTAssertEqual(comment.createdAt, t0)
        XCTAssertFalse(comment.read)
    }

    func testTerminalSessionFixture() throws {
        let session = try TerminalSessionState.decode(payload: try fixture("terminal_session"))
        XCTAssertEqual(session.id, 31)
        XCTAssertEqual(session.workbenchID, 7)
        XCTAssertEqual(session.title, "Archive closed targets")
        XCTAssertEqual(session.targetID, 415)
        XCTAssertEqual(session.agent, .claudeCode)
        XCTAssertEqual(session.createdAt, t0.addingTimeInterval(-10000))
        XCTAssertEqual(session.lastActiveAt, t0)
        XCTAssertEqual(session.stateAt, t0.addingTimeInterval(-10))
        XCTAssertTrue(session.live)
        XCTAssertFalse(session.starting)
        XCTAssertEqual(session.stateKind, .waitingOnAsk)
        XCTAssertEqual(session.stateCaption, "Waiting for you · ask #12")
        XCTAssertEqual(session.stateTone, .orange)
        XCTAssertEqual(session.stateGlyph, "questionmark")
        XCTAssertFalse(session.isRing)
        XCTAssertEqual(session.openAsks, 1)
        XCTAssertEqual(session.oldestAskID, 12)
        XCTAssertEqual(session.closedAsks, 2)
        XCTAssertEqual(session.finishSummary, "")
        XCTAssertEqual(session.agentError, "")
        XCTAssertEqual(session.reportTargetID, 415)
        XCTAssertEqual(session.reportDone, 1)
        XCTAssertEqual(session.reportTotal, 2)
        XCTAssertEqual(session.reportPRLine, "PR #175 open")
        XCTAssertEqual(session.reportMerged, 1)
        XCTAssertEqual(session.reportMergedStale, true)
        XCTAssertEqual(session.reportMergedText, "1 merged (unchecked)")
        XCTAssertEqual(session.watchIssue, "compressed")
        XCTAssertEqual(
            session.watchHelp,
            "This session's log is compressed, so Watchtower can't read it. Watching starts again with the next prompt."
        )
        XCTAssertEqual(
            session.phone,
            TerminalSessionState.PhoneCaps(input: true, inputWhileWorking: true, permissionAnswer: true, interrupt: true)
        )
    }

    /// Spec 2026-11-18 §6.14 (F6): the fixture carries the folder and the
    /// parent; a Mac older than the keys sends neither, and a state value
    /// this build does not know still decodes, so an old phone never fails
    /// a record over them.
    func testOldMacSendsNoFolder() throws {
        let session = try TerminalSessionState.decode(payload: try fixture("terminal_session"))
        XCTAssertEqual(session.folder, "hub")
        XCTAssertEqual(session.parentSessionID, 30)

        var json = try object("terminal_session")
        json.removeValue(forKey: "folder")
        json.removeValue(forKey: "parent_session_id")
        let old = try TerminalSessionState.decode(payload: try data(json))
        XCTAssertNil(old.folder)
        XCTAssertNil(old.parentSessionID)
        XCTAssertEqual(old.id, 31)

        json["state_kind"] = "waiting_in_a_folder"
        json["state_tone"] = "teal"
        let future = try TerminalSessionState.decode(payload: try data(json))
        XCTAssertEqual(future.stateKind.rawValue, "waiting_in_a_folder")
        XCTAssertFalse(future.stateKind.isKnown)
        XCTAssertEqual(future.stateTone.rawValue, "teal")
    }

    /// A record from a Mac older than the `phone` key still decodes, with
    /// no key: the phone then keeps that Mac's rule.
    func testTerminalSessionWithoutPhoneDecodes() throws {
        var json = try object("terminal_session")
        json.removeValue(forKey: "phone")
        let session = try TerminalSessionState.decode(payload: try data(json))
        XCTAssertNil(session.phone)
        XCTAssertEqual(session.id, 31)
    }

    /// #4097: the tower answers a start before its agent runs; a tower older than the key sends none, so no start is
    /// in flight.
    func testTerminalSessionStartingDefaultsToFalse() throws {
        var json = try object("terminal_session")
        json["starting"] = true
        let starting = try TerminalSessionState.decode(payload: try data(json))
        XCTAssertTrue(starting.starting)

        json.removeValue(forKey: "starting")
        let old = try TerminalSessionState.decode(payload: try data(json))
        XCTAssertFalse(old.starting)
        XCTAssertEqual(old.id, 31)
    }

    func testAStartInFlightIsFreshUntilTheLimit() throws {
        var json = try object("terminal_session")
        json["starting"] = true
        let session = try TerminalSessionState.decode(payload: try data(json))
        let created = session.createdAt
        XCTAssertTrue(session.startingIsFresh(now: created.addingTimeInterval(179), within: 180))
        XCTAssertFalse(session.startingIsFresh(now: created.addingTimeInterval(180), within: 180))
        XCTAssertTrue(session.startingIsFresh(now: created.addingTimeInterval(-60), within: 180), "the tower's clock runs ahead")

        json["starting"] = false
        let started = try TerminalSessionState.decode(payload: try data(json))
        XCTAssertFalse(started.startingIsFresh(now: created, within: 180))
    }

    /// The Kit's phone half of a capability row is the Mac's (U5): each
    /// bundled row gives the Kit fixture `phone_caps.json`'s, the table Go's
    /// `TestSessionAgent_PhoneCapsMatchKitFixture` and the Desktop hub's
    /// `testSessionPublishesItsPhoneCaps` are pinned to.
    func testPhoneCapsOfEachBundledRowMatchTheSharedFixture() throws {
        let rows = try XCTUnwrap(try object("phone_caps")["agents"] as? [String: Any])
        XCTAssertEqual(Set(rows.keys), Set(AgentSessionCapabilities.bundled.keys))
        for (kind, row) in rows {
            let want = try RelayCoder.makeDecoder().decode(
                TerminalSessionState.PhoneCaps.self, from: try data(XCTUnwrap(row as? [String: Any]))
            )
            let caps = try XCTUnwrap(AgentSessionCapabilities.of(kind), kind)
            XCTAssertEqual(TerminalSessionState.PhoneCaps(caps), want, kind)
        }
    }

    /// #1945: a session in the spec review author loop decodes as a known
    /// `.specReview`, its caption carrying the round and no ask named.
    func testTerminalSessionInSpecReviewDecodes() throws {
        var json = try object("terminal_session")
        json["state_kind"] = "spec_review"
        json["state_caption"] = "Spec review · round 2"
        json["state_glyph"] = "doc.text.magnifyingglass"
        json["state_tone"] = "green"
        json["open_asks"] = 0
        json.removeValue(forKey: "oldest_ask_id")
        let session = try TerminalSessionState.decode(payload: try data(json))
        XCTAssertEqual(session.stateKind, .specReview)
        XCTAssertTrue(session.stateKind.isKnown)
        XCTAssertEqual(session.stateCaption, "Spec review · round 2")
        XCTAssertEqual(session.stateTone, .green)
        XCTAssertEqual(session.openAsks, 0)
        XCTAssertNil(session.oldestAskID)
    }

    /// A `watch_issue` code this phone does not know (here `lost`, and a
    /// phone from before it): the text is the Mac's, so the row still reads.
    func testTerminalSessionWithANewWatchIssueCodeDecodes() throws {
        for code in ["lost", "future"] {
            var json = try object("terminal_session")
            json["watch_issue"] = code
            json["watch_help"] = "help from the Mac"
            let session = try TerminalSessionState.decode(payload: try data(json))
            XCTAssertEqual(session.watchIssue, code)
            XCTAssertEqual(session.watchHelp, "help from the Mac")
        }
    }

    /// A record from a Mac older than G5 has no `watch_issue`: it still
    /// decodes, as watched.
    func testTerminalSessionWithoutWatchIssueDecodes() throws {
        var json = try object("terminal_session")
        json.removeValue(forKey: "watch_issue")
        json.removeValue(forKey: "watch_help")
        let session = try TerminalSessionState.decode(payload: try data(json))
        XCTAssertNil(session.watchIssue)
        XCTAssertNil(session.watchHelp)
        XCTAssertEqual(session.id, 31)
    }

    /// Board #1008: a payload from a Mac before the merged share decodes,
    /// reads as nothing merged and checked, and adds no merged text.
    func testTerminalSessionWithoutTheMergedShareDecodes() throws {
        var json = try object("terminal_session")
        json["report_merged"] = nil
        json["report_merged_stale"] = nil
        let session = try TerminalSessionState.decode(payload: try data(json))
        XCTAssertNil(session.reportMerged)
        XCTAssertNil(session.reportMergedStale)
        XCTAssertNil(session.reportMergedText)
        XCTAssertEqual(session.reportDone, 1, "the rest of the report decodes as before")
    }

    /// The merged share is worded as the Mac's session row
    /// (`SessionReportPresentation.rowCaption`): only with tasks in scope.
    /// The cases are shared with the Desktop's own test of the row
    /// (`merged_share_cases.json`), so the two wordings cannot drift.
    func testTheMergedTextMatchesTheMacRow() throws {
        let file = try XCTUnwrap(JSONSerialization.jsonObject(with: try fixture("merged_share_cases")) as? [String: Any])
        let cases = try XCTUnwrap(file["cases"] as? [[String: Any]])
        XCTAssertFalse(cases.isEmpty)
        for item in cases {
            var json = try object("terminal_session")
            json["report_merged"] = item["merged"]
            json["report_merged_stale"] = item["stale"]
            json["report_total"] = item["total"]
            let session = try TerminalSessionState.decode(payload: try data(json))
            XCTAssertEqual(session.reportMergedText, item["text"] as? String, "\(item)")
        }
    }

    /// `codex_cli` decodes as the known Codex agent; an agent this build does
    /// not know (or an empty one) keeps its raw string as an open value
    /// instead of failing the record.
    func testUnknownAgentDecodesAsOpenValue() throws {
        for (raw, known) in [("codex_cli", true), ("gemini_cli", false), ("", false)] {
            var json = try object("terminal_session")
            json["agent"] = raw
            let session = try TerminalSessionState.decode(payload: try data(json))
            XCTAssertEqual(session.agent.rawValue, raw)
            XCTAssertEqual(session.agent.isKnown, known, raw)
        }
        XCTAssertEqual(TerminalSessionState.Agent(rawValue: "codex_cli"), .codexCLI)
    }

    func testPermissionRequestFixture() throws {
        let request = try PermissionRequest.decode(payload: try fixture("permission_request"))
        XCTAssertEqual(request.id, 9)
        XCTAssertEqual(request.sessionID, 31)
        XCTAssertEqual(request.workbenchID, 7)
        XCTAssertEqual(request.toolName, "Bash")
        XCTAssertEqual(request.summary, "git push origin main\n# Push the branch")
        XCTAssertNil(request.summaryClipped)
        XCTAssertEqual(request.createdAt, t0)
        XCTAssertEqual(
            ActionReason.allCases.suffix(9).map(\.rawValue),
            ["not_pending", "not_working", "answer_on_mac", "not_supported",
             "conversation_busy", "attachment_missing", "changed", "upload_pending", "attachment_unsupported"]
        )
    }

    func testPermissionParams() throws {
        try assertParams(
            PermissionAnswerParams(requestID: 9, behavior: .allow),
            entityID: "31",
            wire("permission_answer", entity: "31", params: #"{"behavior":"allow","request_id":9}"#)
        )
        try assertParams(
            PermissionAnswerParams(requestID: 9, behavior: .deny),
            entityID: "31",
            wire("permission_answer", entity: "31", params: #"{"behavior":"deny","request_id":9}"#)
        )
        try assertParams(
            SessionChatRequestParams(sessionID: 7),
            entityID: "7",
            wire("session_chat_request", entity: "7", params: #"{"session_id":7}"#)
        )
        try assertParams(
            SessionChatRequestParams(sessionID: 7, subagentID: "a1b2", toolUseID: "toolu_01a"),
            entityID: "7",
            wire("session_chat_request", entity: "7", params: #"{"session_id":7,"subagent_id":"a1b2","tool_use_id":"toolu_01a"}"#)
        )
        try assertParams(
            AutomationRunParams(workbenchID: 7, confirmed: false),
            entityID: "3",
            wire("automation_run", entity: "3", params: #"{"confirmed":false,"workbench_id":7}"#)
        )
        try assertParams(
            AutomationRunParams(workbenchID: 7, confirmed: true),
            entityID: "3",
            wire("automation_run", entity: "3", params: #"{"confirmed":true,"workbench_id":7}"#)
        )
        try assertParams(
            AutomationRunParams(workbenchID: 7, confirmed: true, input: ["project": .string("OPS")]),
            entityID: "3",
            wire("automation_run", entity: "3", params: #"{"confirmed":true,"input":{"project":"OPS"},"workbench_id":7}"#)
        )
        try assertParams(
            SessionInterruptParams(),
            entityID: "31",
            wire("session_interrupt", entity: "31", params: "{}")
        )
    }

    /// The wire `last_open` the Mac reads (the Go test decodes this same file).
    func testSessionChatRequestLastOpenFixture() throws {
        let timing = SessionChatOpenTiming(
            tapToRecordMs: 640, decodeMs: 14, firstFrameMs: 930, abandonedMs: 2100, source: .replica
        )
        let params = SessionChatRequestParams(sessionID: 7, subagentID: "a1b2", toolUseID: "toolu_01a", lastOpen: timing)
        let data = try fixture("session_chat_request_last_open")
        let wire = try XCTUnwrap(JSONSerialization.jsonObject(with: data) as? [String: Any])
        let encoded = try JSONSerialization.jsonObject(with: try JSONEncoder().encode(params.wireParams())) as? [String: Any]
        XCTAssertEqual(NSDictionary(dictionary: try XCTUnwrap(encoded)), NSDictionary(dictionary: wire))
        XCTAssertEqual(try RelayCoder.makeDecoder().decode(SessionChatRequestParams.self, from: data), params)

        // Without `lastOpen` the key is absent, and a request without it decodes.
        let withOpen = try params.wireParams()
        XCTAssertNotNil(withOpen["last_open"])
        let plain = try SessionChatRequestParams(sessionID: 7).wireParams()
        XCTAssertNil(plain["last_open"])
        XCTAssertEqual(try SessionChatRequestParams(wireParams: plain), SessionChatRequestParams(sessionID: 7))

        // A partial timing keeps only the numbers that happened.
        let partial = SessionChatRequestParams(sessionID: 7, lastOpen: SessionChatOpenTiming(abandonedMs: 50, source: .kept))
        XCTAssertEqual(
            try partial.wireParams()["last_open"],
            .object(["abandoned_ms": .integer(50), "source": .string("kept")])
        )
        XCTAssertEqual(try SessionChatRequestParams(wireParams: partial.wireParams()), partial)
    }

    /// The #3119 fields of `last_open` (the Go test decodes this same file); the older fixture above stays as an
    /// older phone's request.
    func testSessionChatRequestLastOpenRelaunchFixture() throws {
        let timing = SessionChatOpenTiming(
            tapToRecordMs: 32074, firstFrameMs: 32100, source: .kept, processAgeMs: 1800, launchAgeMs: 1700,
            carriedOver: true, requestsSkipped: 1, sinceActiveMs: 1500, wakeRead: .running, wakeSocket: .retired
        )
        let params = SessionChatRequestParams(sessionID: 7, lastOpen: timing)
        let data = try fixture("session_chat_request_last_open_relaunch")
        let wire = try XCTUnwrap(JSONSerialization.jsonObject(with: data) as? [String: Any])
        let encoded = try JSONSerialization.jsonObject(with: try JSONEncoder().encode(params.wireParams())) as? [String: Any]
        XCTAssertEqual(NSDictionary(dictionary: try XCTUnwrap(encoded)), NSDictionary(dictionary: wire))
        XCTAssertEqual(try RelayCoder.makeDecoder().decode(SessionChatRequestParams.self, from: data), params)
        XCTAssertEqual(timing.carriedOverByLaterProcess(), timing, "already carried over")

        let older = try RelayCoder.makeDecoder().decode(SessionChatRequestParams.self, from: try fixture("session_chat_request_last_open"))
        let carried = try XCTUnwrap(older.lastOpen?.carriedOverByLaterProcess())
        XCTAssertEqual(carried.carriedOver, true)
        XCTAssertEqual(carried.tapToRecordMs, 640)
        XCTAssertNil(older.lastOpen?.processAgeMs, "an older phone's request has none of the new keys")
        XCTAssertEqual(
            try SessionChatRequestParams(
                sessionID: 7, lastOpen: SessionChatOpenTiming(source: .replica, wakeRead: .skippedRecent, wakeSocket: .noSocket)
            ).wireParams()["last_open"],
            .object(["source": .string("replica"), "wake_read": .string("skipped_recent"), "wake_socket": .string("no_socket")])
        )
    }

    func testOpenQuestionAskFixture() throws {
        let ask = try OwnerAsk.decode(payload: try fixture("owner_ask"))
        XCTAssertEqual(ask.id, 12)
        XCTAssertEqual(ask.workbenchID, 7)
        XCTAssertEqual(ask.workbenchName, "Acme")
        XCTAssertEqual(ask.sessionID, 31)
        XCTAssertEqual(ask.targetID, 415)
        XCTAssertEqual(ask.kind, .question)
        XCTAssertEqual(ask.status, .open)
        XCTAssertNil(ask.withdrawnReason)
        XCTAssertNil(ask.previousAskID)
        XCTAssertEqual(ask.createdAt, t0)
        XCTAssertNil(ask.answeredAt)
        XCTAssertNil(ask.deliveredAt)
        XCTAssertEqual(ask.title, "Which release?")
        XCTAssertEqual(ask.summary, "The summary needs a release to cover.")
        XCTAssertNil(ask.answer)
        XCTAssertNil(ask.docSnapshot)

        let payload = try XCTUnwrap(ask.payload)
        XCTAssertEqual(payload.focus, [OwnerAskPayload.Focus(text: "Both are cheap to build.")])
        XCTAssertEqual(payload.checklist, [])
        let question = try XCTUnwrap(payload.questions.first)
        XCTAssertEqual(question.id, "scope")
        XCTAssertFalse(question.multi)
        XCTAssertEqual(
            question.options,
            [
                .init(label: "v0.11", description: "The release being cut now", recommended: true),
                .init(label: "v0.10", description: "The last shipped release")
            ]
        )

        XCTAssertEqual(
            ask.quick,
            OwnerAsk.Quick(
                questionID: "scope",
                options: [.init(label: "v0.11", recommended: true), .init(label: "v0.10", recommended: false)]
            )
        )
    }

    func testOpenReviewAskFixture() throws {
        let ask = try OwnerAsk.decode(payload: try fixture("owner_ask_review"))
        XCTAssertEqual(ask.kind, .review)
        XCTAssertEqual(ask.previousAskID, 13)
        XCTAssertNil(ask.targetID)
        XCTAssertEqual(ask.changes, "Step 2 now batches the rows.")
        XCTAssertEqual(ask.docPath, "docs/plans/acme-rollout.md")
        XCTAssertEqual(ask.docSnapshot, "# Rollout\n\nStep 1: back up.\n")
        XCTAssertEqual(ask.docClipped, true)
        XCTAssertEqual(ask.docBytes, 2_097_152)
        XCTAssertEqual(
            try XCTUnwrap(ask.payload).focus,
            [.init(text: "Is the rollout order right?", heading: "Rollout", quote: "migrate every row at once")]
        )
        XCTAssertNil(ask.quick)
    }

    func testAReviewWithQuestionsDecodesVerdictOptional() throws {
        let ask = try OwnerAsk.decode(payload: try fixture("owner_ask_review_questions"))
        XCTAssertEqual(ask.kind, .review)
        XCTAssertEqual(ask.verdictOptional, true)
        XCTAssertEqual(try XCTUnwrap(ask.payload).questions.map(\.id), ["1", "2"])
    }

    func testAnAskWithoutVerdictOptionalDecodesNil() throws {
        let ask = try OwnerAsk.decode(payload: try fixture("owner_ask_review"))
        XCTAssertNil(ask.verdictOptional)
    }

    /// P25: `line_unknown` rides on an answered ask; absent on every other.
    func testAnAskDecodesLineUnknown() throws {
        var answered = try object("owner_ask_review")
        answered["line_unknown"] = true
        XCTAssertEqual(try OwnerAsk.decode(payload: try data(answered)).lineUnknown, true)
        XCTAssertNil(try OwnerAsk.decode(payload: try fixture("owner_ask_review")).lineUnknown)
    }

    func testClosedCheckAskFixture() throws {
        let ask = try OwnerAsk.decode(payload: try fixture("owner_ask_closed"))
        XCTAssertEqual(ask.kind, .check)
        XCTAssertEqual(ask.status, .delivered)
        XCTAssertNil(ask.sessionID)
        XCTAssertEqual(ask.answeredAt, t0.addingTimeInterval(100))
        XCTAssertEqual(ask.deliveredAt, t0.addingTimeInterval(200))
        XCTAssertEqual(ask.titleClipped, true)
        XCTAssertEqual(
            try XCTUnwrap(ask.payload).checklist,
            [
                .init(id: "1", text: "Launch the app"),
                .init(id: "login", text: "Sign in with a second account", hint: "Settings, Accounts")
            ]
        )
        XCTAssertEqual(
            ask.answer,
            OwnerAskAnswer(checklist: [
                .init(id: "1", state: .ok),
                .init(id: "login", state: .broken, note: "The sheet closes on its own.")
            ])
        )
    }

    /// A clipped payload is dropped (spec §4.6): the phone then offers only
    /// "Open the ask on the Mac".
    func testClippedPayloadDecodesWithoutAPayload() throws {
        var json = try object("owner_ask")
        json["payload"] = nil
        json["quick"] = nil
        json["payload_clipped"] = true
        let ask = try OwnerAsk.decode(payload: try data(json))
        XCTAssertNil(ask.payload)
        XCTAssertEqual(ask.payloadClipped, true)
    }

    /// Go omits empty optional fields; ids default to the 1-based position,
    /// as in Core's `OwnerAskPayload` and Go's `asks`.
    func testPayloadOmittedFieldsDecodeAsDefaults() throws {
        let json = #"{"questions":[{"question":"Ship it?","options":[{"label":"Yes"},{"label":"No"}]}],"checklist":[{"text":"Launch"}]}"#
        let payload = try JSONDecoder().decode(OwnerAskPayload.self, from: Data(json.utf8))
        XCTAssertEqual(payload.focus, [])
        XCTAssertEqual(payload.questions.first?.id, "1")
        XCTAssertEqual(payload.questions.first?.multi, false)
        XCTAssertEqual(payload.questions.first?.options.first, .init(label: "Yes"))
        XCTAssertEqual(payload.checklist, [.init(id: "1", text: "Launch")])
    }

    func testSessionReportFixture() throws {
        let report = try SessionReport.decode(payload: try fixture("session_report"))
        XCTAssertEqual(report.session.id, 31)
        XCTAssertEqual(report.session.targetID, 415)
        XCTAssertEqual(report.session.agentState, "stop")
        XCTAssertEqual(report.progress, SessionReport.Progress(done: 1, total: 3, merged: 1))
        XCTAssertEqual(report.progress.mergedText, "1 merged")
        XCTAssertEqual(report.onYou.map(\.id), [12])
        XCTAssertEqual(report.onYou.first?.targetID, 415)
        XCTAssertEqual(report.now.first?.branch, "feature/acme-export")
        XCTAssertEqual(report.next.map(\.id), [417])
        XCTAssertEqual(report.nextMore, 3)
        XCTAssertNil(report.onYouMore)
        XCTAssertEqual(report.phases.first?.targetID, 415)
        XCTAssertEqual(report.phases.first?.items.map(\.id), [416, 418])
        XCTAssertEqual(report.phases.first?.merged, 1)
        XCTAssertEqual(report.phasesClipped, true)
        let pr = try XCTUnwrap(report.prs.first)
        XCTAssertEqual(pr.ref, "pr:175")
        XCTAssertEqual(pr.prNumber, 175)
        XCTAssertEqual(pr.state, "open")
        XCTAssertEqual(pr.additions, 120)
        XCTAssertEqual(pr.targets, [415])
        XCTAssertEqual(report.prNote, "")
    }

    /// Every key of the CLI's report may be absent (an older or newer CLI);
    /// it decodes with defaults, as Core's `SessionReport` does.
    func testEmptySessionReportDecodesWithDefaults() throws {
        let report = try SessionReport.decode(payload: Data("{}".utf8))
        XCTAssertEqual(report.session.id, 0)
        XCTAssertEqual(report.progress, SessionReport.Progress(done: 0, total: 0))
        XCTAssertEqual(report.phases, [])
        XCTAssertNil(report.phasesClipped)
    }

    /// Board #1017: a report from a Mac before the merged share decodes as
    /// nothing merged, in the progress and in every phase, with no text.
    func testSessionReportWithoutTheMergedShareDecodes() throws {
        var json = try object("session_report")
        var progress = try XCTUnwrap(json["progress"] as? [String: Any])
        progress["merged"] = nil
        json["progress"] = progress
        var phases = try XCTUnwrap(json["phases"] as? [[String: Any]])
        phases[0]["merged"] = nil
        json["phases"] = phases
        let report = try SessionReport.decode(payload: try data(json))
        XCTAssertEqual(report.progress, SessionReport.Progress(done: 1, total: 3, merged: 0))
        XCTAssertNil(report.progress.mergedText)
        XCTAssertEqual(report.phases.first?.merged, 0)
        XCTAssertEqual(report.phases.first?.done, 1, "the rest of the phase decodes as before")
    }

    /// The report's merged share is worded from the same case file as the
    /// session row and the Mac (`merged_share_cases.json`); the full report
    /// has no unchecked mark, so the stale cases read as checked ones.
    func testTheReportMergedTextMatchesTheSharedCases() throws {
        let file = try XCTUnwrap(JSONSerialization.jsonObject(with: try fixture("merged_share_cases")) as? [String: Any])
        let cases = try XCTUnwrap(file["cases"] as? [[String: Any]])
        XCTAssertFalse(cases.isEmpty)
        for item in cases where item["stale"] as? Bool != true {
            let progress = SessionReport.Progress(done: 0, total: item["total"] as? Int ?? 0, merged: item["merged"] as? Int ?? 0)
            XCTAssertEqual(progress.mergedText, item["text"] as? String, "\(item)")
        }
    }

    func testSessionChatFixtureDecodes() throws {
        let chat = try SessionChat.decode(payload: try fixture("session_chat"))
        XCTAssertEqual(chat.sessionID, 7)
        XCTAssertNil(chat.agentID)
        XCTAssertTrue(chat.live)
        XCTAssertEqual(chat.entriesMore, 12)
        XCTAssertTrue(chat.partial, "the fixture is a cold open's tail")
        XCTAssertEqual(Set(chat.entries.map(\.kind)), Set(SessionChat.Entry.Kind.knownValues))
        XCTAssertTrue(chat.entries.allSatisfy(\.kind.isKnown))
        XCTAssertEqual(chat.entries.filter(\.textClipped).map(\.id), ["e3"])
        XCTAssertEqual(chat.entries[3].askID, 12)
        XCTAssertEqual(chat.entries[3].title, "Which release?")
        XCTAssertEqual(chat.entries[4].via, "Watchtower")
        XCTAssertEqual(
            chat.entries[5].subagent,
            .init(agentID: "a1b2", toolUseID: "toolu_01a", type: "Explore", description: "Check the fixtures", status: "running")
        )
        XCTAssertNil(chat.entries[6].at)

        let sub = try SessionChat.decode(payload: try fixture("session_chat_subagent"))
        XCTAssertEqual(sub.agentID, "a1b2")
        XCTAssertFalse(sub.live)
        XCTAssertFalse(sub.partial, "absent: the full chat")
        XCTAssertEqual(sub.entries.count, 2)
    }

    /// The live line (#2936): unix-seconds times, as every other `wire.Time`.
    func testSessionChatDecodesActivity() throws {
        let activity = try XCTUnwrap(SessionChat.decode(payload: try fixture("session_chat")).activity)
        XCTAssertTrue(activity.turnActive)
        XCTAssertEqual(activity.turnAt, Date(timeIntervalSince1970: 1_700_000_045))
        XCTAssertEqual(
            activity.current,
            .init(tool: "Bash", summary: "go test ./internal/hub", startedAt: Date(timeIntervalSince1970: 1_700_000_060))
        )
        XCTAssertEqual(
            activity.latest,
            .init(
                tool: "Read", summary: "session_chat.go",
                startedAt: Date(timeIntervalSince1970: 1_700_000_055), completedAt: Date(timeIntervalSince1970: 1_700_000_058)
            )
        )
    }

    /// Absent in a subagent's payload and an older Mac's: nil, "unknown".
    func testSessionChatDecodesWithoutActivity() throws {
        XCTAssertNil(try SessionChat.decode(payload: try fixture("session_chat_subagent")).activity)
        var json = try object("session_chat")
        json["activity"] = nil
        XCTAssertNil(try SessionChat.decode(payload: try data(json)).activity)
        json["activity"] = ["turn_active": false]
        let idle = try XCTUnwrap(SessionChat.decode(payload: try data(json)).activity)
        XCTAssertEqual(idle, .init(turnActive: false))
    }

    func testSessionChatRecordName() {
        XCTAssertEqual(SessionChat.recordName(sessionID: 7, agentID: nil), "session_chat-7")
        XCTAssertEqual(SessionChat.recordName(sessionID: 7, agentID: "a1b2"), "session_chat-7-a1b2")
        XCTAssertEqual(SessionChat.recordName(sessionID: 7, agentID: "a1b2"), SliceKind.sessionChat.recordName(id: "7-a1b2"))
    }

    func testSessionChatFutureKindStillDecodes() throws {
        var json = try object("session_chat")
        json["entries"] = [["id": "x", "kind": "hologram", "text": "t"]]
        let chat = try SessionChat.decode(payload: try data(json))
        XCTAssertEqual(chat.entries.first?.kind.rawValue, "hologram")
        XCTAssertEqual(chat.entries.first?.kind.isKnown, false)
    }

    func testSessionTimelineFixture() throws {
        let timeline = try SessionTimeline.decode(payload: try fixture("session_timeline"))
        XCTAssertEqual(timeline.sessionID, 31)
        XCTAssertEqual(timeline.milestonesMore, 4)
        XCTAssertEqual(
            timeline.milestones,
            [
                .init(at: t0.addingTimeInterval(100), kind: .askOpened, text: "Asked: Which release?", ref: 12),
                .init(at: t0.addingTimeInterval(50), kind: .targetStatus, text: "todo → in_progress (agent)", ref: 415),
                .init(at: t0, kind: .state, text: "Started")
            ]
        )
    }

    // MARK: - Tolerance

    private static let allFixtures = [
        "workbench", "workbench_target", "workbench_comment", "terminal_session",
        "owner_ask", "owner_ask_review", "owner_ask_review_questions", "owner_ask_closed", "session_report",
        "session_timeline", "session_chat", "session_chat_subagent"
    ]

    private func decodeAny(_ name: String, _ payload: Data) throws -> AnyHashable {
        switch name {
        case "workbench": AnyHashable(try Workbench.decode(payload: payload))
        case "workbench_target": AnyHashable(try WorkbenchTarget.decode(payload: payload))
        case "workbench_comment": AnyHashable(try WorkbenchComment.decode(payload: payload))
        case "terminal_session": AnyHashable(try TerminalSessionState.decode(payload: payload))
        case "owner_ask", "owner_ask_review", "owner_ask_review_questions", "owner_ask_closed":
            AnyHashable(try OwnerAsk.decode(payload: payload))
        case "session_report": AnyHashable(try SessionReport.decode(payload: payload))
        case "session_timeline": AnyHashable(try SessionTimeline.decode(payload: payload))
        case "session_chat", "session_chat_subagent": AnyHashable(try SessionChat.decode(payload: payload))
        default: throw XCTSkip("unknown fixture \(name)")
        }
    }

    func testUnknownExtraKeysAreIgnored() throws {
        for name in Self.allFixtures {
            var json = try object(name)
            json["from_a_newer_mac"] = ["nested": [1, 2, 3]]
            json["another_new_flag"] = true
            XCTAssertEqual(try decodeAny(name, try data(json)), try decodeAny(name, try fixture(name)), name)
        }
    }

    /// A newer Mac may add a state, tone, status or milestone kind: the
    /// record still decodes and keeps the raw string.
    func testFutureEnumValuesStillDecode() throws {
        var session = try object("terminal_session")
        session["state_kind"] = "compacting"
        session["state_tone"] = "magenta"
        session["agent"] = "codex"
        let decodedSession = try TerminalSessionState.decode(payload: try data(session))
        XCTAssertEqual(decodedSession.stateKind.rawValue, "compacting")
        XCTAssertFalse(decodedSession.stateKind.isKnown)
        XCTAssertFalse(decodedSession.stateTone.isKnown)
        XCTAssertFalse(decodedSession.agent.isKnown)

        var target = try object("workbench_target")
        target["status"] = "parked"
        target["priority"] = "urgent"
        target["last_status_actor"] = "robot"
        let decodedTarget = try WorkbenchTarget.decode(payload: try data(target))
        XCTAssertEqual(decodedTarget.status.rawValue, "parked")
        XCTAssertFalse(decodedTarget.status.isKnown)
        XCTAssertFalse(decodedTarget.priority.isKnown)
        XCTAssertEqual(decodedTarget.lastStatusActor?.isKnown, false)

        var ask = try object("owner_ask_closed")
        ask["kind"] = "poll"
        ask["status"] = "archived"
        ask["withdrawn_reason"] = "expired"
        var answer = try XCTUnwrap(ask["answer"] as? [String: Any])
        answer["verdict"] = "rejected"
        answer["checklist"] = [["id": "1", "note": "", "state": "maybe"]]
        ask["answer"] = answer
        let decodedAsk = try OwnerAsk.decode(payload: try data(ask))
        XCTAssertFalse(decodedAsk.kind.isKnown)
        XCTAssertFalse(decodedAsk.status.isKnown)
        XCTAssertEqual(decodedAsk.withdrawnReason?.rawValue, "expired")
        XCTAssertEqual(decodedAsk.answer?.verdict?.rawValue, "rejected")
        XCTAssertEqual(decodedAsk.answer?.checklist.first?.state.isKnown, false)

        var timeline = try object("session_timeline")
        timeline["milestones"] = [["at": 1_700_000_000, "kind": "subagent", "text": "Ran a subagent"]]
        let decodedTimeline = try SessionTimeline.decode(payload: try data(timeline))
        XCTAssertEqual(decodedTimeline.milestones.first?.kind.rawValue, "subagent")
    }

    func testMissingOptionalsDecodeAsNil() throws {
        var session = try object("terminal_session")
        for key in ["target_id", "oldest_ask_id", "state_at", "report_target_id", "report_done", "report_total", "report_pr_line"] {
            session[key] = nil
        }
        let decodedSession = try TerminalSessionState.decode(payload: try data(session))
        XCTAssertNil(decodedSession.targetID)
        XCTAssertNil(decodedSession.oldestAskID)
        XCTAssertNil(decodedSession.stateAt)
        XCTAssertNil(decodedSession.reportTargetID)
        XCTAssertNil(decodedSession.reportDone)
        XCTAssertNil(decodedSession.reportTotal)
        XCTAssertNil(decodedSession.reportPRLine)

        var ask = try object("owner_ask")
        ask["target_id"] = nil
        ask["quick"] = nil
        ask["session_id"] = nil
        let decodedAsk = try OwnerAsk.decode(payload: try data(ask))
        XCTAssertNil(decodedAsk.targetID)
        XCTAssertNil(decodedAsk.quick)
        XCTAssertNil(decodedAsk.sessionID)

        var withdrawn = try object("owner_ask_closed")
        withdrawn["withdrawn_reason"] = ""
        XCTAssertNil(try OwnerAsk.decode(payload: try data(withdrawn)).withdrawnReason, "\"\" is no reason")

        var comment = try object("workbench_comment")
        comment["target_id"] = nil
        comment["parent_id"] = nil
        let decodedComment = try WorkbenchComment.decode(payload: try data(comment))
        XCTAssertNil(decodedComment.targetID)
        XCTAssertNil(decodedComment.parentID)

        var target = try object("workbench_target")
        for key in ["parent_id", "last_status_at", "last_status_actor"] {
            target[key] = nil
        }
        let decodedTarget = try WorkbenchTarget.decode(payload: try data(target))
        XCTAssertNil(decodedTarget.parentID)
        XCTAssertNil(decodedTarget.lastStatusAt)
        XCTAssertNil(decodedTarget.lastStatusActor)

        var workbench = try object("workbench")
        workbench["last_session_activity"] = nil
        workbench["targets_more"] = nil
        workbench["description_clipped"] = nil
        workbench["automations"] = nil
        let decodedWorkbench = try Workbench.decode(payload: try data(workbench))
        XCTAssertNil(decodedWorkbench.automations, "a hub older than phone runs sends no automations (ask #692)")
        XCTAssertNil(decodedWorkbench.lastSessionActivity)
        XCTAssertNil(decodedWorkbench.targetsMore)
        XCTAssertNil(decodedWorkbench.descriptionClipped)

        var milestone = try object("session_timeline")
        milestone["milestones_more"] = nil
        milestone["session_id"] = nil
        let decodedTimeline = try SessionTimeline.decode(payload: try data(milestone))
        XCTAssertNil(decodedTimeline.milestonesMore)
        XCTAssertNil(decodedTimeline.sessionID)
        XCTAssertNil(decodedTimeline.milestones.last?.ref)
    }

    // MARK: - OwnerAskAnswer against internal/asks/testdata/answers

    private static let goAnswers = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent() // WatchtowerKitTests
        .deletingLastPathComponent() // Tests
        .deletingLastPathComponent() // WatchtowerKit
        .deletingLastPathComponent() // repo root
        .appendingPathComponent("internal/asks/testdata/answers")

    /// Every answers fixture: a valid one re-encodes to its `canonical` byte
    /// for byte (what Go's `json.Marshal` of `asks.Answer` gives); an invalid
    /// one (no canonical) re-encodes to its own `answer` in canonical form —
    /// the phone keeps even an answer the Mac would refuse unchanged.
    func testAnswerEncodesByteEqualToEveryGoFixture() throws {
        let names = try FileManager.default.contentsOfDirectory(atPath: Self.goAnswers.path)
            .filter { $0.hasSuffix(".json") }
            .sorted()
        XCTAssertGreaterThanOrEqual(names.count, 9)
        for name in names {
            let raw = try Data(contentsOf: Self.goAnswers.appendingPathComponent(name))
            let file = try XCTUnwrap(JSONSerialization.jsonObject(with: raw) as? [String: Any], name)
            let answerObject = try XCTUnwrap(file["answer"], name)
            let answerJSON = try JSONSerialization.data(withJSONObject: answerObject)
            let answer = try JSONDecoder().decode(OwnerAskAnswer.self, from: answerJSON)
            let expected: String
            if let canonical = file["canonical"] as? String {
                expected = canonical
            } else {
                let sorted = try JSONSerialization.data(
                    withJSONObject: answerObject, options: [.sortedKeys, .withoutEscapingSlashes]
                )
                expected = try XCTUnwrap(String(data: sorted, encoding: .utf8))
            }
            XCTAssertEqual(Data(try answer.encoded().utf8), Data(expected.utf8), "\(name): byte for byte")
            XCTAssertEqual(try OwnerAskAnswer.decode(expected), answer, "\(name) round-trips")
        }
    }

    func testAnEmptyAnswerWritesEveryKey() throws {
        XCTAssertEqual(
            try OwnerAskAnswer().encoded(),
            #"{"answers":[],"checklist":[],"comments":[],"note":"","verdict":""}"#
        )
    }

    // MARK: - Action params round-trip

    private func encoded(_ payload: ActionRequestPayload) throws -> String {
        try XCTUnwrap(String(data: try RelayCoder.makeEncoder().encode(payload), encoding: .utf8))
    }

    /// The typed params become the request's `params` object, encode to the
    /// frozen literal, and come back equal from the decoded request.
    private func assertParams<P: ActionParams>(
        _ params: P,
        entityID: String?,
        _ fixture: String,
        file: StaticString = #filePath,
        line: UInt = #line
    ) throws {
        let request = ActionRequestPayload(
            id: "A1", kind: P.actionKind, entityID: entityID, params: try params.wireParams(), createdAt: t0, deviceID: "D1"
        )
        XCTAssertEqual(try encoded(request), fixture, file: file, line: line)
        let decoded = try RelayCoder.makeDecoder().decode(ActionRequestPayload.self, from: Data(fixture.utf8))
        XCTAssertEqual(decoded, request, file: file, line: line)
        XCTAssertEqual(try P(wireParams: decoded.params), params, file: file, line: line)
    }

    private func wire(_ kind: String, entity: String?, params: String) -> String {
        let entityPart = entity.map { #""entity_id":"\#($0)","# } ?? ""
        return #"{"created_at":1700000000,"device_id":"D1","#
            + entityPart
            + #""id":"A1","kind":"\#(kind)","params":\#(params),"status":"pending"}"#
    }

    func testAskAnswerParamsRoundTrip() throws {
        let answer = OwnerAskAnswer(
            verdict: .changes,
            answers: [.init(id: "1", labels: ["Yes"])],
            comments: [.init(quote: "migrate every row", prefix: "Step 2: ", suffix: ".", heading: "Rollout", body: "Batch it.")],
            note: "One more round."
        )
        try assertParams(
            AskAnswerParams(workbenchID: 7, answer: answer),
            entityID: "14",
            wire(
                "ask_answer",
                entity: "14",
                // swiftlint:disable:next line_length
                params: #"{"answer":{"answers":[{"id":"1","labels":["Yes"],"other":""}],"checklist":[],"comments":[{"body":"Batch it.","heading":"Rollout","prefix":"Step 2: ","quote":"migrate every row","suffix":"."}],"note":"One more round.","verdict":"changes"},"workbench_id":7}"#
            )
        )
    }

    func testBoardParamsRoundTrip() throws {
        try assertParams(
            BoardTargetStatusParams(workbenchID: 7, status: .done, fromStatus: .inProgress),
            entityID: "415",
            wire("board_target_status", entity: "415", params: #"{"from_status":"in_progress","status":"done","workbench_id":7}"#)
        )
        try assertParams(
            BoardTargetPriorityParams(workbenchID: 7, priority: .low, fromPriority: .high),
            entityID: "415",
            wire("board_target_priority", entity: "415", params: #"{"from_priority":"high","priority":"low","workbench_id":7}"#)
        )
        try assertParams(
            BoardCommentAddParams(workbenchID: 7, body: "Looks right."),
            entityID: "415",
            wire("board_comment_add", entity: "415", params: #"{"body":"Looks right.","workbench_id":7}"#)
        )
        try assertParams(
            BoardCommentReplyParams(workbenchID: 7, body: "Yes, the second."),
            entityID: "88",
            wire("board_comment_reply", entity: "88", params: #"{"body":"Yes, the second.","workbench_id":7}"#)
        )
        try assertParams(
            BoardTargetCreateParams(workbenchID: 7, parentID: 400, text: "Undo Archive Now", intent: "", priority: .medium),
            entityID: nil,
            wire(
                "board_target_create",
                entity: nil,
                params: #"{"intent":"","parent_id":400,"priority":"medium","text":"Undo Archive Now","workbench_id":7}"#
            )
        )
        // A top-level target: the absent parent is an absent key.
        try assertParams(
            BoardTargetCreateParams(workbenchID: 7, text: "Export", intent: "CSV first", priority: .high),
            entityID: nil,
            wire(
                "board_target_create",
                entity: nil,
                params: #"{"intent":"CSV first","priority":"high","text":"Export","workbench_id":7}"#
            )
        )
        try assertParams(
            BoardTargetCreateParams(workbenchID: 7, text: "Export", intent: "", priority: .high, uploadIDs: ["u1", "u2"]),
            entityID: nil,
            wire(
                "board_target_create",
                entity: nil,
                params: #"{"intent":"","priority":"high","text":"Export","upload_ids":["u1","u2"],"workbench_id":7}"#
            )
        )
    }

    /// #4097: a start asks for the early answer with `early`; nil leaves the key out.
    func testSessionStartEarlyRoundTrips() throws {
        try assertParams(
            SessionStartParams(workbenchID: 7, mode: .new, planFirst: true, bringForward: false, early: true),
            entityID: "415",
            wire(
                "session_start",
                entity: "415",
                params: #"{"bring_forward":false,"early":true,"mode":"new","plan_first":true,"workbench_id":7}"#
            )
        )
    }

    /// A line without images is the same bytes as before images existed (#2764).
    func testSessionInputParamsOmitUploadIdsWhenNone() throws {
        XCTAssertEqual(try SessionInputParams(text: "Go on").wireParams(), ["text": .string("Go on")])
        XCTAssertNil(try SessionInputParams(wireParams: ["text": .string("Go on")]).uploadIDs)
    }

    func testSessionParamsRoundTrip() throws {
        try assertParams(
            SessionStartParams(workbenchID: 7, mode: .openExisting, planFirst: true, bringForward: false),
            entityID: "415",
            wire(
                "session_start",
                entity: "415",
                params: #"{"bring_forward":false,"mode":"open_existing","plan_first":true,"workbench_id":7}"#
            )
        )
        try assertParams(
            SessionStartParams(workbenchID: 7, mode: .new, planFirst: false, bringForward: true, brief: "-Start with the tests"),
            entityID: "415",
            wire(
                "session_start",
                entity: "415",
                params: #"{"brief":"-Start with the tests","bring_forward":true,"mode":"new","plan_first":false,"workbench_id":7}"#
            )
        )
        try assertParams(
            SessionStartParams(workbenchID: 7, mode: .new, planFirst: false, bringForward: true, uploadIDs: ["u-1", "u-2"]),
            entityID: "415",
            wire(
                "session_start",
                entity: "415",
                params: #"{"bring_forward":true,"mode":"new","plan_first":false,"upload_ids":["u-1","u-2"],"workbench_id":7}"#
            )
        )
        try assertParams(
            SessionInputParams(text: "Use the second option"),
            entityID: "31",
            wire("session_input", entity: "31", params: #"{"text":"Use the second option"}"#)
        )
        try assertParams(
            SessionInputParams(text: "", uploadIDs: ["u1", "u2"]),
            entityID: "31",
            wire("session_input", entity: "31", params: #"{"text":"","upload_ids":["u1","u2"]}"#)
        )
        try assertParams(
            SessionInputCancelParams(),
            entityID: "B2",
            wire("session_input_cancel", entity: "B2", params: "{}")
        )
        try assertParams(
            SessionFinishRequestParams(),
            entityID: "31",
            wire("session_finish_request", entity: "31", params: "{}")
        )
        try assertParams(SessionStopParams(), entityID: "31", wire("session_stop", entity: "31", params: "{}"))
        try assertParams(
            SessionCloseParams(stop: true),
            entityID: "31",
            wire("session_close", entity: "31", params: #"{"stop":true}"#)
        )
        try assertParams(
            SessionCloseParams(stop: false),
            entityID: "31",
            wire("session_close", entity: "31", params: #"{"stop":false}"#)
        )
        try assertParams(
            SessionReportRequestParams(),
            entityID: "31",
            wire("session_report_request", entity: "31", params: "{}")
        )
    }

    /// Params a hub decodes as plain JSON: a bool stays a bool and an object
    /// stays an object (not a SQLite integer or text).
    func testParamsKeepBoolsAndObjects() throws {
        let params = try SessionStartParams(workbenchID: 7, mode: .new, planFirst: true, bringForward: false).wireParams()
        XCTAssertEqual(params["plan_first"], .bool(true))
        XCTAssertEqual(params["workbench_id"], .integer(7))
        let answer = try AskAnswerParams(workbenchID: 7, answer: OwnerAskAnswer(verdict: .approved)).wireParams()
        guard case .object(let object) = answer["answer"] else {
            return XCTFail("answer is an object, got \(String(describing: answer["answer"]))")
        }
        XCTAssertEqual(object["verdict"], .string("approved"))
        XCTAssertEqual(object["answers"], .array([]))
    }
}
