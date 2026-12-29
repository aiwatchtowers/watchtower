import XCTest
import GRDB
import WatchtowerCore
import WatchtowerTestSupport

final class TerminalSessionQueriesTests: XCTestCase {
    private func claude(_ project: Int64?, _ title: String = "Session", target: Int64? = nil)
        -> TerminalSessionQueries.NewSession {
        .init(projectID: project, kind: .claude, title: title, targetID: target,
              folderPath: "/tmp/acme", agentSessionID: UUID().uuidString)
    }

    private func codex(_ project: Int64?, _ title: String = "Codex") -> TerminalSessionQueries.NewSession {
        .init(projectID: project, kind: .codex, title: title, folderPath: "/tmp/acme")
    }

    func testCodexRowWithNullIDDecodes() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let project = try TestDatabase.insertWorkbench(db)
            let row = try TerminalSessionQueries.create(db, codex(project))
            XCTAssertEqual(row.kind, .codex)
            XCTAssertEqual(row.kind.agent, .codex)
            XCTAssertTrue(row.kind.isAgent)
            XCTAssertNil(row.agentSessionID, "Codex mints its id: a new codex row has none")
            XCTAssertNil(row.transcriptPath)
            let path = "/Users/example/.codex/sessions/2026/10/12/rollout-x.jsonl"
            try db.execute(
                sql: "UPDATE terminal_sessions SET agent_session_id = ?, agent_transcript_path = ? WHERE id = ?",
                arguments: ["00000000-0000-7000-8000-000000000001", path, row.id]
            )
            let stored = try XCTUnwrap(TerminalSessionQueries.fetch(db, id: row.id))
            XCTAssertEqual(stored.agentSessionID, "00000000-0000-7000-8000-000000000001")
            XCTAssertEqual(stored.transcriptPath, path)
            XCTAssertEqual(try TerminalSessionQueries.fetchForWorkbench(db, projectID: project).map(\.id), [row.id])
        }
    }

    func testInsertClaudeWithoutIDIsRejected() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            for id in [nil, ""] as [String?] {
                let new = TerminalSessionQueries.NewSession(
                    projectID: nil, kind: .claude, title: "s", folderPath: "/tmp/acme", agentSessionID: id
                )
                XCTAssertThrowsError(try TerminalSessionQueries.create(db, new), "id \(String(describing: id))") {
                    XCTAssertEqual($0 as? TerminalSessionQueryError, .missingSessionID)
                }
            }
            XCTAssertEqual(try Int.fetchOne(db, sql: "SELECT COUNT(*) FROM terminal_sessions"), 0)
            // A shell and a codex row need no id.
            let shell = try TerminalSessionQueries.create(
                db, .init(projectID: nil, kind: .shell, title: "zsh", folderPath: "/tmp/acme")
            )
            XCTAssertNil(shell.agentSessionID)
            XCTAssertNil(try TerminalSessionQueries.create(db, codex(nil)).agentSessionID)
        }
    }

    /// 00262 dropped the schema's kind CHECK: the Desktop writer refuses a
    /// kind this build does not know itself, and writes nothing.
    func testInsertUnsupportedKindIsRejected() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            for raw in ["gemini", ""] {
                let new = TerminalSessionQueries.NewSession(
                    projectID: nil, kind: .unsupported(raw), title: "s", folderPath: "/tmp/acme", agentSessionID: "g-1"
                )
                XCTAssertThrowsError(try TerminalSessionQueries.create(db, new), "kind \(raw)") {
                    XCTAssertEqual($0 as? TerminalSessionQueryError, .unsupportedKind(raw))
                }
            }
            XCTAssertEqual(try Int.fetchOne(db, sql: "SELECT COUNT(*) FROM terminal_sessions"), 0)
        }
    }

    func testResetAgentSessionNullsIDAndPathForCodexOnly() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let project = try TestDatabase.insertWorkbench(db)
            let cx = try TerminalSessionQueries.create(db, codex(project))
            let cl = try TerminalSessionQueries.create(db, claude(project))
            try db.execute(
                sql: "UPDATE terminal_sessions SET agent_session_id = ?, agent_transcript_path = ? WHERE id IN (?, ?)",
                arguments: ["00000000-0000-7000-8000-000000000002", "/Users/example/t.jsonl", cx.id, cl.id]
            )
            try TerminalSessionQueries.resetAgentSession(db, id: cx.id)
            try TerminalSessionQueries.resetAgentSession(db, id: cl.id)

            let codexRow = try XCTUnwrap(TerminalSessionQueries.fetch(db, id: cx.id))
            XCTAssertNil(codexRow.agentSessionID)
            XCTAssertNil(codexRow.transcriptPath)
            XCTAssertEqual(codexRow.title, "Codex", "the row and its name stay")
            let claudeRow = try XCTUnwrap(TerminalSessionQueries.fetch(db, id: cl.id))
            XCTAssertEqual(claudeRow.agentSessionID, "00000000-0000-7000-8000-000000000002",
                           "a claude row keeps its id")
            XCTAssertEqual(claudeRow.transcriptPath, "/Users/example/t.jsonl")
            // Resetting an already reset codex row is a no-op, not an error.
            XCTAssertNoThrow(try TerminalSessionQueries.resetAgentSession(db, id: cx.id))
        }
    }

    /// The reset of a launch clears only the conversation that launch looked
    /// at: a later launch, or a later conversation of its own, keeps the row.
    func testForgetConversationLeavesALaterLaunchAlone() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let project = try TestDatabase.insertWorkbench(db)
            let id = try TerminalSessionQueries.create(db, codex(project)).id
            let (old, new) = ("00000000-0000-7000-8000-000000000002", "00000000-0000-7000-8000-000000000003")
            try db.execute(
                sql: "UPDATE terminal_sessions SET agent_session_id = ?, agent_transcript_path = '/Users/example/t.jsonl' WHERE id = ?",
                arguments: [new, id]
            )
            let gen = try XCTUnwrap(TerminalSessionQueries.touch(db, id: id))

            XCTAssertFalse(try TerminalSessionQueries.forgetConversation(db, id: id, checked: old, launchGen: gen))
            XCTAssertFalse(try TerminalSessionQueries.forgetConversation(db, id: id, checked: nil, launchGen: gen))
            XCTAssertFalse(try TerminalSessionQueries.forgetConversation(db, id: id, checked: new, launchGen: gen - 1))
            let kept = try XCTUnwrap(TerminalSessionQueries.fetch(db, id: id))
            XCTAssertEqual(kept.agentSessionID, new)
            XCTAssertEqual(kept.transcriptPath, "/Users/example/t.jsonl")

            XCTAssertTrue(try TerminalSessionQueries.forgetConversation(db, id: id, checked: new, launchGen: gen))
            let cleared = try XCTUnwrap(TerminalSessionQueries.fetch(db, id: id))
            XCTAssertNil(cleared.agentSessionID)
            XCTAssertNil(cleared.transcriptPath)

            XCTAssertThrowsError(try TerminalSessionQueries.forgetConversation(db, id: id + 1, checked: nil, launchGen: gen)) {
                XCTAssertEqual($0 as? TerminalSessionQueryError, .notFound(id + 1))
            }
        }
    }

    /// Seeds every per-conversation column (and the ones a conversation
    /// change keeps) with a non-empty value, as the previous conversation's
    /// hooks left them.
    private func seedConversation(_ db: Database, id: Int64) throws {
        try db.execute(
            sql: """
                UPDATE terminal_sessions SET agent_transcript_path = '/Users/example/old.jsonl',
                    agent_turn_end = 3, agent_tool_run = 2,
                    agent_background = 4, agent_background_at = '2026-10-14T10:00:00.000Z',
                    chat_question = 'Which branch?', chat_question_at = '2026-10-14T10:00:01.000Z',
                    agent_turns = '{"since":"2026-10-14T09:00:00.000Z","turns":{}}',
                    agent_state = 'waiting', agent_state_at = '2026-10-14T10:00:02.000Z',
                    agent_cwd = '/tmp/acme/wt', agent_cwd_at = '2026-10-14T10:00:03.000Z',
                    hook_plugin_at = '2026-10-14T09:00:01.000Z'
                WHERE id = ?
                """,
            arguments: [id]
        )
    }

    /// Board #552: "Start fresh" clears what Go's `SwitchTerminalAgentSessionID`
    /// (claude) and `SetTerminalAgentSessionID` (codex) clear on a
    /// conversation change, and keeps what they keep.
    private func assertConversationCleared(_ db: Database, id: Int64, _ label: String) throws {
        let row = try XCTUnwrap(Row.fetchOne(db, sql: "SELECT * FROM terminal_sessions WHERE id = ?",
                                             arguments: [id]))
        for column in ["agent_transcript_path", "agent_turn_end", "agent_background", "agent_background_at",
                       "chat_question", "chat_question_at", "agent_turns", "hook_plugin_at"] {
            XCTAssertTrue((row[column] as DatabaseValue).isNull, "\(label): \(column) is cleared")
        }
        XCTAssertEqual(row["agent_tool_run"] as Int?, 0, "\(label): agent_tool_run is reset to 0")
        XCTAssertEqual(row["agent_cwd"] as String?, "/tmp/acme/wt", "\(label): the working directory stays")
        XCTAssertEqual(row["agent_cwd_at"] as String?, "2026-10-14T10:00:03.000Z", label)
        XCTAssertEqual(row["agent_state"] as String?, "waiting", "\(label): the state is the next run mark's")
        XCTAssertEqual(row["agent_state_at"] as String?, "2026-10-14T10:00:02.000Z", label)
    }

    func testStartFreshClearsThePreviousConversationsColumns() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let project = try TestDatabase.insertWorkbench(db)
            let cl = try TerminalSessionQueries.create(db, claude(project))
            let cx = try TerminalSessionQueries.create(db, codex(project))
            try db.execute(sql: "UPDATE terminal_sessions SET agent_session_id = ? WHERE id = ?",
                           arguments: ["00000000-0000-7000-8000-000000000003", cx.id])
            try seedConversation(db, id: cl.id)
            try seedConversation(db, id: cx.id)

            try TerminalSessionQueries.replaceAgentSessionID(db, id: cl.id, uuid: "new-id")
            XCTAssertEqual(try TerminalSessionQueries.fetch(db, id: cl.id)?.agentSessionID, "new-id")
            try assertConversationCleared(db, id: cl.id, "claude")

            try TerminalSessionQueries.resetAgentSession(db, id: cx.id)
            XCTAssertNil(try TerminalSessionQueries.fetch(db, id: cx.id)?.agentSessionID)
            try assertConversationCleared(db, id: cx.id, "codex")
        }
    }

    /// Every agent that mints its own id is reset, and only those.
    func testResetAgentSessionFollowsWhoMintsTheID() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let project = try TestDatabase.insertWorkbench(db)
            for kind in AgentKind.allCases {
                let row = try TerminalSessionQueries.create(db, .init(
                    projectID: project, kind: .agent(kind), title: "s", folderPath: "/tmp/acme",
                    agentSessionID: kind.session.caps.appSessionID ? "old-id" : nil
                ))
                try db.execute(sql: "UPDATE terminal_sessions SET agent_session_id = 'old-id' WHERE id = ?", arguments: [row.id])
                try seedConversation(db, id: row.id)
                try TerminalSessionQueries.resetAgentSession(db, id: row.id)
                let after = try XCTUnwrap(TerminalSessionQueries.fetch(db, id: row.id))
                if kind.session.caps.appSessionID {
                    XCTAssertEqual(after.agentSessionID, "old-id", kind.rawValue)
                } else {
                    XCTAssertNil(after.agentSessionID, kind.rawValue)
                    try assertConversationCleared(db, id: row.id, kind.rawValue)
                }
            }
            XCTAssertFalse(AgentKind.agy.session.caps.appSessionID)
        }
    }

    func testResetAgentSessionLeavesAClaudeRowsConversationUntouched() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let project = try TestDatabase.insertWorkbench(db)
            let cl = try TerminalSessionQueries.create(db, claude(project))
            try seedConversation(db, id: cl.id)
            let before = try XCTUnwrap(Row.fetchOne(db, sql: "SELECT * FROM terminal_sessions WHERE id = ?",
                                                    arguments: [cl.id]))
            try TerminalSessionQueries.resetAgentSession(db, id: cl.id)
            let after = try XCTUnwrap(Row.fetchOne(db, sql: "SELECT * FROM terminal_sessions WHERE id = ?",
                                                   arguments: [cl.id]))
            XCTAssertEqual(after, before, "the codex reset never touches a claude row")
        }
    }

    func testFetchAgentStatesIncludesCodexRows() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let project = try TestDatabase.insertWorkbench(db, name: "acme")
            let cl = try TerminalSessionQueries.create(db, claude(project))
            let cx = try TerminalSessionQueries.create(db, codex(project))
            _ = try TerminalSessionQueries.create(
                db, .init(projectID: project, kind: .shell, title: "zsh", folderPath: "/tmp/acme")
            )
            let looseCodex = try TerminalSessionQueries.create(db, codex(nil, "Loose"))
            try db.execute(
                sql: "UPDATE terminal_sessions SET agent_state = 'working', agent_state_at = ? WHERE id = ?",
                arguments: ["2026-10-12T12:00:00.000Z", cx.id]
            )
            let rows = try TerminalSessionQueries.fetchAgentStates(db, liveIDs: [])
            XCTAssertEqual(rows.map(\.id), [cl.id, cx.id], "workbench agents of both kinds; no shell, no standalone")
            XCTAssertEqual(rows[1].agentState, "working")
            XCTAssertEqual(try TerminalSessionQueries.fetchAgentStates(db, liveIDs: [looseCodex.id]).map(\.id),
                           [cl.id, cx.id, looseCodex.id], "a live standalone codex terminal is read too")
        }
    }

    func testFetchAgentStatesReadsTheHighestSpecLoopRound() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let project = try TestDatabase.insertWorkbench(db, name: "acme")
            let s = try TerminalSessionQueries.create(db, claude(project))
            let none = try TerminalSessionQueries.create(db, claude(project))
            for round in [1, 3] {
                let ask = try TestDatabase.insertOwnerAsk(db, projectID: project, sessionID: s.id, kind: "review",
                                                          docPath: "docs/spec.md")
                try db.execute(sql: """
                    INSERT INTO spec_reviews (ask_id, status, queued_at, loop, round)
                    VALUES (?, 'running', '2026-10-26T10:00:00Z', 'author', ?)
                    """, arguments: [ask, round])
            }
            let rows = try TerminalSessionQueries.fetchAgentStates(db, liveIDs: [])
            XCTAssertEqual(rows.first { $0.id == s.id }?.openAsks, 0, "loop asks are hidden")
            XCTAssertEqual(rows.first { $0.id == s.id }?.specReviewRound, 3)
            XCTAssertEqual(rows.first { $0.id == none.id }?.specReviewRound, 0)
        }
    }

    /// The loop round's edges; Go TestSpecLoopRoundSQL plants the same rows.
    func testSpecLoopRoundEdges() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let project = try TestDatabase.insertWorkbench(db, name: "acme")
            let none = try TerminalSessionQueries.create(db, claude(project))
            let closed = try TerminalSessionQueries.create(db, claude(project))
            let owner = try TerminalSessionQueries.create(db, claude(project))
            let two = try TerminalSessionQueries.create(db, claude(project))
            func ask(_ session: Int64, _ status: String, _ loop: String, _ round: Int) throws {
                let id = try TestDatabase.insertOwnerAsk(
                    db, projectID: project, sessionID: session, kind: "review", docPath: "docs/spec.md",
                    status: status, answer: status == "answered" ? #"{"verdict":"approve"}"# : "")
                try db.execute(sql: """
                    INSERT INTO spec_reviews (ask_id, status, queued_at, loop, round)
                    VALUES (?, 'running', '2026-10-01T00:00:00Z', ?, ?)
                    """, arguments: [id, loop, round])
            }
            try ask(closed.id, "answered", "author", 5)
            try ask(closed.id, "withdrawn", "author", 6)
            try ask(owner.id, "open", "owner", 4)
            try ask(two.id, "open", "author", 1)
            try ask(two.id, "open", "author", 3)
            let rows = try TerminalSessionQueries.fetchAgentStates(db, liveIDs: [])
            func row(_ id: Int64) -> (round: Int?, asks: Int?) {
                let r = rows.first { $0.id == id }
                return (r?.specReviewRound, r?.openAsks)
            }
            XCTAssertEqual(row(none.id).round, 0, "no rows")
            XCTAssertEqual(row(closed.id).round, 0, "closed asks' loop rows are ignored")
            XCTAssertEqual(row(owner.id).round, 0, "an owner-loop row is ignored")
            XCTAssertEqual(row(owner.id).asks, 1, "the owner-loop ask is visible")
            XCTAssertEqual(row(two.id).round, 3, "the highest open round")
        }
    }

    func testMirrorHasTerminalSessionsTable() throws {
        let queue = try TestDatabase.create()
        try queue.read { db in XCTAssertTrue(try db.tableExists("terminal_sessions")) }
    }

    func testCreateAndOrderByLastActiveAfterTouch() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let project = try TestDatabase.insertWorkbench(db)
            let first = try TerminalSessionQueries.create(db, claude(project, "First"))
            let second = try TerminalSessionQueries.create(db, claude(project, "Second"))
            XCTAssertEqual(first.titleSource, .auto)
            try db.execute(sql: "UPDATE terminal_sessions SET last_active_at = '2026-01-01T00:00:00Z' WHERE id = ?",
                           arguments: [first.id])
            try db.execute(sql: "UPDATE terminal_sessions SET last_active_at = '2026-01-02T00:00:00Z' WHERE id = ?",
                           arguments: [second.id])
            XCTAssertEqual(try TerminalSessionQueries.fetchForWorkbench(db, projectID: project).map(\.id),
                           [second.id, first.id])
            try db.execute(sql: "UPDATE terminal_sessions SET last_active_at = '2020-01-01T00:00:00Z' WHERE id = ?",
                           arguments: [second.id])
            try TerminalSessionQueries.touch(db, id: first.id)
            let touched = try TerminalSessionQueries.fetchForWorkbench(db, projectID: project)
            XCTAssertEqual(touched.map(\.id), [first.id, second.id])
            XCTAssertNotEqual(touched[0].lastActiveAt, "2026-01-01T00:00:00Z")
        }
    }

    func testRenameSetsUserSourceAndRefusesEmpty() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let row = try TerminalSessionQueries.create(db, claude(nil))
            try TerminalSessionQueries.rename(db, id: row.id, title: "Release work")
            let renamed = try XCTUnwrap(TerminalSessionQueries.fetch(db, id: row.id))
            XCTAssertEqual(renamed.title, "Release work")
            XCTAssertEqual(renamed.titleSource, .user)
            XCTAssertThrowsError(try TerminalSessionQueries.rename(db, id: row.id, title: "")) {
                XCTAssertEqual($0 as? TerminalSessionQueryError, .emptyTitle)
            }
            XCTAssertThrowsError(try TerminalSessionQueries.rename(db, id: row.id, title: "  "))
            XCTAssertEqual(try TerminalSessionQueries.fetch(db, id: row.id)?.title, "Release work")
        }
    }

    /// A row closed by an older build (`closed_at` set) still loads and is
    /// listed like any other session.
    func testLegacyClosedRowIsListedLikeAnyOther() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let project = try TestDatabase.insertWorkbench(db)
            let row = try TerminalSessionQueries.create(db, claude(project))
            try db.execute(sql: "UPDATE terminal_sessions SET closed_at = '2026-09-30T12:00:00Z' WHERE id = ?",
                           arguments: [row.id])
            XCTAssertEqual(try TerminalSessionQueries.fetch(db, id: row.id)?.id, row.id)
            XCTAssertEqual(try TerminalSessionQueries.fetchForWorkbench(db, projectID: project).map(\.id), [row.id])
            let loose = try TerminalSessionQueries.create(db, claude(nil))
            try db.execute(sql: "UPDATE terminal_sessions SET closed_at = '2026-09-30T12:00:00Z' WHERE id = ?",
                           arguments: [loose.id])
            XCTAssertEqual(try TerminalSessionQueries.fetchStandalone(db).map(\.id), [loose.id])
        }
    }

    func testFetchStandaloneExcludesProjectRows() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let project = try TestDatabase.insertWorkbench(db)
            _ = try TerminalSessionQueries.create(db, claude(project))
            let loose = try TerminalSessionQueries.create(db, claude(nil))
            XCTAssertEqual(try TerminalSessionQueries.fetchStandalone(db).map(\.id), [loose.id])
        }
    }

    func testFetchAllWorkbenchSessionsSkipsStandaloneNewestFirst() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let acme = try TestDatabase.insertWorkbench(db)
            let other = try TestDatabase.insertWorkbench(db, name: "other", folder: "/tmp/other")
            let old = try TerminalSessionQueries.create(db, claude(acme, "Old"))
            let new = try TerminalSessionQueries.create(db, claude(other, "New"))
            let mid = try TerminalSessionQueries.create(db, claude(acme, "Mid"))
            let loose = try TerminalSessionQueries.create(db, claude(nil))
            for (row, stamp) in [(old, "2026-01-01T00:00:00Z"), (new, "2026-01-03T00:00:00Z"),
                                 (mid, "2026-01-02T00:00:00Z"), (loose, "2026-01-04T00:00:00Z")] {
                try db.execute(sql: "UPDATE terminal_sessions SET last_active_at = ? WHERE id = ?",
                               arguments: [stamp, row.id])
            }
            XCTAssertEqual(try TerminalSessionQueries.fetchAllWorkbenchSessions(db).map(\.id),
                           [new.id, mid.id, old.id])
        }
    }

    func testDeletingProjectCascadesButKeepsStandalone() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let project = try TestDatabase.insertWorkbench(db)
            _ = try TerminalSessionQueries.create(db, claude(project))
            let loose = try TerminalSessionQueries.create(db, claude(nil))
            try db.execute(sql: "DELETE FROM projects WHERE id = ?", arguments: [project])
            XCTAssertTrue(try TerminalSessionQueries.fetchForWorkbench(db, projectID: project).isEmpty)
            XCTAssertNotNil(try TerminalSessionQueries.fetch(db, id: loose.id))
        }
    }

    func testDeletingTargetNullsTargetID() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let project = try TestDatabase.insertWorkbench(db)
            let target = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            let row = try TerminalSessionQueries.create(db, claude(project, target: target))
            XCTAssertEqual(try TerminalSessionQueries.fetchForTarget(db, targetID: target).map(\.id), [row.id])
            try db.execute(sql: "DELETE FROM targets WHERE id = ?", arguments: [target])
            XCTAssertNil(try XCTUnwrap(TerminalSessionQueries.fetch(db, id: row.id)).targetID)
        }
    }

    func testReplaceAgentSessionIDAndDelete() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let row = try TerminalSessionQueries.create(db, claude(nil))
            try TerminalSessionQueries.replaceAgentSessionID(db, id: row.id, uuid: "new-id")
            XCTAssertEqual(try TerminalSessionQueries.fetch(db, id: row.id)?.agentSessionID, "new-id")
            try TerminalSessionQueries.delete(db, id: row.id)
            XCTAssertNil(try TerminalSessionQueries.fetch(db, id: row.id))
        }
    }

    /// Start fresh's undo (#2965) puts the replaced id, transcript and agent
    /// turns (the run mark) back only while the row holds the id Start fresh
    /// wrote: a hook's id stored meanwhile wins.
    func testRestoreConversationOnlyOverTheIdStartFreshWrote() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let row = try TerminalSessionQueries.create(db, claude(nil))
            let old = try XCTUnwrap(row.agentSessionID)
            let turns = #"{"since":"2026-12-01T10:00:00Z","turns":3}"#
            let mark = "2026-12-01T10:00:01.000Z"
            try db.execute(sql: "UPDATE terminal_sessions SET agent_turns = ?, hook_plugin_at = ? WHERE id = ?",
                           arguments: [turns, mark, row.id])
            XCTAssertEqual(try TerminalSessionQueries.hookPluginMark(db, id: row.id), mark)
            let before = try TerminalSessionQueries.agentTurns(db, id: row.id)
            XCTAssertEqual(before, turns)
            try TerminalSessionQueries.replaceAgentSessionID(db, id: row.id, uuid: "fresh-id")
            var launchGen = try XCTUnwrap(TerminalSessionQueries.touch(db, id: row.id))
            XCTAssertNil(try TerminalSessionQueries.agentTurns(db, id: row.id), "Start fresh drops the run mark")
            XCTAssertNil(try TerminalSessionQueries.hookPluginMark(db, id: row.id), "and the plugin's mark")
            XCTAssertTrue(try TerminalSessionQueries.restoreConversation(
                db, id: row.id, replaced: "fresh-id", launchGen: launchGen, sessionID: old, transcriptPath: "/tmp/acme/old.jsonl",
                agentTurns: before, pluginMark: mark
            ))
            let restored = try XCTUnwrap(TerminalSessionQueries.fetch(db, id: row.id))
            XCTAssertEqual(restored.agentSessionID, old)
            XCTAssertEqual(restored.transcriptPath, "/tmp/acme/old.jsonl")
            XCTAssertEqual(try TerminalSessionQueries.agentTurns(db, id: row.id), before, "the undo keeps the run mark")
            XCTAssertEqual(try TerminalSessionQueries.hookPluginMark(db, id: row.id), mark, "a run still alive is not silent")

            try TerminalSessionQueries.replaceAgentSessionID(db, id: row.id, uuid: "fresh-id")
            launchGen = try XCTUnwrap(TerminalSessionQueries.touch(db, id: row.id))
            try db.execute(sql: "UPDATE terminal_sessions SET agent_session_id = 'hook-id' WHERE id = ?", arguments: [row.id])
            XCTAssertFalse(try TerminalSessionQueries.restoreConversation(
                db, id: row.id, replaced: "fresh-id", launchGen: launchGen, sessionID: old, transcriptPath: nil,
                agentTurns: before, pluginMark: mark
            ))
            XCTAssertNil(try TerminalSessionQueries.hookPluginMark(db, id: row.id), "a refused undo writes no mark")
            XCTAssertEqual(try TerminalSessionQueries.fetch(db, id: row.id)?.agentSessionID, "hook-id")
            XCTAssertNil(try TerminalSessionQueries.agentTurns(db, id: row.id), "the hook's row is left as it is")
        }
    }

    /// A database without migration 00271: Start fresh, its retry and its
    /// undo work without the plugin's mark.
    func testStartFreshWorksWithoutThePluginMarkColumn() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            try db.execute(sql: "ALTER TABLE terminal_sessions DROP COLUMN hook_plugin_at")
            let row = try TerminalSessionQueries.create(db, claude(nil))
            let old = try XCTUnwrap(row.agentSessionID)
            XCTAssertNil(try TerminalSessionQueries.hookPluginMark(db, id: row.id))
            try TerminalSessionQueries.replaceAgentSessionID(db, id: row.id, uuid: "fresh-id")
            let started = try XCTUnwrap(TerminalSessionQueries.touch(db, id: row.id))
            let retried = try XCTUnwrap(
                TerminalSessionQueries.reclaimFreshConversation(db, id: row.id, fresh: "fresh-id", winner: old, launchGen: started)
            )
            XCTAssertTrue(try TerminalSessionQueries.restoreConversation(
                db, id: row.id, replaced: "fresh-id", launchGen: retried, sessionID: old, transcriptPath: nil, agentTurns: nil
            ))
            XCTAssertEqual(try TerminalSessionQueries.fetch(db, id: row.id)?.agentSessionID, old)
        }
    }

    /// Start fresh's undo (#2965) is refused once the row was launched
    /// since: a reopen's touch, in the same second as Start fresh's
    /// included, bumps the launch generation the undo holds.
    func testRestoreConversationRefusedAfterALaunchSinceStartFresh() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let row = try TerminalSessionQueries.create(db, codex(nil))
            try db.execute(sql: "UPDATE terminal_sessions SET agent_session_id = 'old-id' WHERE id = ?", arguments: [row.id])
            try TerminalSessionQueries.resetAgentSession(db, id: row.id)
            let launchGen = try XCTUnwrap(TerminalSessionQueries.touch(db, id: row.id))
            let reopened = try XCTUnwrap(TerminalSessionQueries.touch(db, id: row.id)) // the reopen, before its launch
            XCTAssertEqual(reopened, launchGen + 1)
            XCTAssertFalse(try TerminalSessionQueries.restoreConversation(
                db, id: row.id, replaced: nil, launchGen: launchGen, sessionID: "old-id", transcriptPath: nil, agentTurns: nil
            ))
            XCTAssertNil(try TerminalSessionQueries.fetch(db, id: row.id)?.agentSessionID, "the reopen's launch decides the id")
        }
    }

    /// Round 5 (#2965): a focus-only open's touch marks the row active but
    /// keeps its launch generation; a launch's touch bumps it.
    func testAFocusTouchKeepsTheLaunchGeneration() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let row = try TerminalSessionQueries.create(db, codex(nil))
            let launched = try XCTUnwrap(TerminalSessionQueries.touch(db, id: row.id))
            try db.execute(sql: "UPDATE terminal_sessions SET last_active_at = '2000-01-01T00:00:00Z' WHERE id = ?",
                           arguments: [row.id])
            XCTAssertEqual(try TerminalSessionQueries.touch(db, id: row.id, launch: false), launched)
            XCTAssertNotEqual(try String.fetchOne(db, sql: "SELECT last_active_at FROM terminal_sessions WHERE id = ?",
                                                  arguments: [row.id]), "2000-01-01T00:00:00Z")
            XCTAssertEqual(try TerminalSessionQueries.touch(db, id: row.id), launched + 1)
        }
    }

    /// codex r2-3 (#2965): two Start fresh attempts on one Codex row in the
    /// same second — the older one's undo is refused, the newer one's
    /// restores. `last_active_at` alone could not tell them apart.
    func testTwoStartFreshInOneSecondOnlyTheNewerUndoRestores() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let row = try TerminalSessionQueries.create(db, codex(nil))
            try db.execute(sql: "UPDATE terminal_sessions SET agent_session_id = 'old-id' WHERE id = ?", arguments: [row.id])
            try TerminalSessionQueries.resetAgentSession(db, id: row.id)
            let first = try XCTUnwrap(TerminalSessionQueries.touch(db, id: row.id))
            try TerminalSessionQueries.resetAgentSession(db, id: row.id)
            let second = try XCTUnwrap(TerminalSessionQueries.touch(db, id: row.id))
            XCTAssertFalse(try TerminalSessionQueries.restoreConversation(
                db, id: row.id, replaced: nil, launchGen: first, sessionID: "old-id", transcriptPath: nil, agentTurns: nil
            ), "the older attempt's undo")
            XCTAssertNil(try TerminalSessionQueries.fetch(db, id: row.id)?.agentSessionID)
            XCTAssertTrue(try TerminalSessionQueries.restoreConversation(
                db, id: row.id, replaced: nil, launchGen: second, sessionID: "old-id", transcriptPath: nil, agentTurns: nil
            ), "the newer attempt's undo")
            XCTAssertEqual(try TerminalSessionQueries.fetch(db, id: row.id)?.agentSessionID, "old-id")
        }
    }

    /// I-1 / codex r2-4 (#2965): Start fresh's touch writes the real
    /// `last_active_at` (now), so readers that pick the newest row
    /// (PROJ-24's `mayRunSQL`, `openMostRecentSession`) see it as newest.
    func testStartFreshTouchWritesTheCurrentSecond() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let row = try TerminalSessionQueries.create(db, codex(nil))
            try db.execute(sql: "UPDATE terminal_sessions SET last_active_at = '2000-01-01T00:00:00Z' WHERE id = ?",
                           arguments: [row.id])
            let before = try XCTUnwrap(String.fetchOne(db, sql: "SELECT strftime('%Y-%m-%dT%H:%M:%SZ','now')"))
            try TerminalSessionQueries.resetAgentSession(db, id: row.id)
            XCTAssertNotNil(try TerminalSessionQueries.touch(db, id: row.id))
            let after = try XCTUnwrap(String.fetchOne(db, sql: "SELECT strftime('%Y-%m-%dT%H:%M:%SZ','now')"))
            let stamped = try XCTUnwrap(String.fetchOne(
                db, sql: "SELECT last_active_at FROM terminal_sessions WHERE id = ?", arguments: [row.id]
            ))
            XCTAssertTrue(stamped >= before && stamped <= after, "\(stamped) not in [\(before), \(after)]")
        }
    }

    /// Start fresh's retry (#2965) takes the row back from the id the
    /// winning run's hook wrote, never from a third id, a row launched
    /// since the generation it holds, a row marked deleting or a deleted row.
    func testReclaimFreshConversationOnlyOverTheWinnersOrItsOwnID() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let row = try TerminalSessionQueries.create(db, claude(nil))
            let old = try XCTUnwrap(row.agentSessionID)
            try TerminalSessionQueries.replaceAgentSessionID(db, id: row.id, uuid: "fresh-id")
            let started = try XCTUnwrap(TerminalSessionQueries.touch(db, id: row.id))
            // The winner's hook writes the replaced id back, with its run's state.
            try db.execute(sql: """
                UPDATE terminal_sessions SET agent_session_id = ?, agent_transcript_path = '/tmp/acme/old.jsonl',
                agent_turns = json_object('since', 'x'), hook_plugin_at = '2026-12-01T10:00:01.000Z' WHERE id = ?
                """, arguments: [old, row.id])
            let reclaimedGen = try XCTUnwrap(
                TerminalSessionQueries.reclaimFreshConversation(db, id: row.id, fresh: "fresh-id", winner: old, launchGen: started)
            )
            XCTAssertEqual(reclaimedGen, started + 1, "the retry is a launch")
            let reclaimed = try XCTUnwrap(TerminalSessionQueries.fetch(db, id: row.id))
            XCTAssertEqual(reclaimed.agentSessionID, "fresh-id")
            XCTAssertNil(reclaimed.transcriptPath)
            XCTAssertNil(try String.fetchOne(db, sql: "SELECT agent_turns FROM terminal_sessions WHERE id = ?", arguments: [row.id]))
            XCTAssertNil(try TerminalSessionQueries.hookPluginMark(db, id: row.id), "the winner's plugin mark goes too")
            let again = try TerminalSessionQueries.reclaimFreshConversation(
                db, id: row.id, fresh: "fresh-id", winner: old, launchGen: reclaimedGen
            )
            XCTAssertEqual(again, reclaimedGen + 1, "already on its own id; each relaunch bumps the generation")
            let held = try XCTUnwrap(again)

            // A launch since the held generation (a reopen) owns the row.
            XCTAssertNotNil(try TerminalSessionQueries.touch(db, id: row.id))
            XCTAssertNil(try TerminalSessionQueries.reclaimFreshConversation(
                db, id: row.id, fresh: "fresh-id", winner: old, launchGen: held
            ))
            let current = try XCTUnwrap(Int64.fetchOne(db, sql: "SELECT launch_gen FROM terminal_sessions WHERE id = ?", arguments: [row.id]))
            XCTAssertEqual(current, held + 1, "a refused reclaim bumps nothing")

            try db.execute(sql: "UPDATE terminal_sessions SET agent_session_id = 'third-id' WHERE id = ?", arguments: [row.id])
            XCTAssertNil(try TerminalSessionQueries.reclaimFreshConversation(db, id: row.id, fresh: "fresh-id", winner: old, launchGen: current))
            XCTAssertEqual(try TerminalSessionQueries.fetch(db, id: row.id)?.agentSessionID, "third-id")

            try db.execute(sql: """
                UPDATE terminal_sessions SET agent_session_id = ?, delete_requested_at = '2026-12-13T10:00:00Z' WHERE id = ?
                """, arguments: [old, row.id])
            XCTAssertNil(try TerminalSessionQueries.reclaimFreshConversation(db, id: row.id, fresh: "fresh-id", winner: old, launchGen: current))
            XCTAssertEqual(try TerminalSessionQueries.fetch(db, id: row.id)?.agentSessionID, old)

            try TerminalSessionQueries.delete(db, id: row.id)
            XCTAssertNil(try TerminalSessionQueries.reclaimFreshConversation(db, id: row.id, fresh: "fresh-id", winner: old, launchGen: current))
        }
    }

    /// The move into a new worktree re-dates the row: PROJ-18 owns a
    /// worktree and branch by record only when born no later than the row.
    func testPlaceMovesTheRowAndReDatesIt() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let project = try TestDatabase.insertWorkbench(db, name: "acme")
            let row = try TerminalSessionQueries.create(db, claude(project))
            try db.execute(sql: "UPDATE terminal_sessions SET created_at = '2000-01-01T00:00:00Z' WHERE id = ?",
                           arguments: [row.id])

            let placed = try TerminalSessionQueries.place(
                db, id: row.id, folderPath: "/tmp/acme/.claude/worktrees/s-2", worktreeBranch: "wt/s-2", worktreeBase: "abc"
            )
            XCTAssertEqual(placed.folderPath, "/tmp/acme/.claude/worktrees/s-2")
            XCTAssertEqual(placed.worktreeBranch, "wt/s-2")
            XCTAssertEqual(placed.worktreeBase, "abc")
            let created = try String.fetchOne(db, sql: "SELECT created_at FROM terminal_sessions WHERE id = ?",
                                              arguments: [row.id])
            XCTAssertNotEqual(created, "2000-01-01T00:00:00Z")

            try TerminalSessionQueries.delete(db, id: row.id)
            XCTAssertThrowsError(try TerminalSessionQueries.place(
                db, id: row.id, folderPath: "/tmp/x", worktreeBranch: "wt/x", worktreeBase: nil
            ))
        }
    }

    func testFetchAgentStatesReadsEveryWorkbenchClaudeRowAndTheLiveOnes() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let project = try TestDatabase.insertWorkbench(db, name: "acme")
            let waiting = try TerminalSessionQueries.create(db, claude(project, "Waiting"))
            let fresh = try TerminalSessionQueries.create(db, claude(project, "Fresh"))
            let loose = try TerminalSessionQueries.create(db, claude(nil, "Loose"))
            let idleLoose = try TerminalSessionQueries.create(db, claude(nil, "Idle loose"))
            let shell = try TerminalSessionQueries.create(db, .init(
                projectID: project, kind: .shell, title: "Shell", folderPath: "/tmp/acme"
            ))
            try db.execute(
                sql: "UPDATE terminal_sessions SET agent_state = 'waiting', agent_state_at = ? WHERE id = ?",
                arguments: ["2026-10-03T12:34:56.789Z", waiting.id]
            )
            let rows = try TerminalSessionQueries.fetchAgentStates(db, liveIDs: [loose.id])
            XCTAssertEqual(rows.map(\.id), [waiting.id, fresh.id, loose.id],
                           "every workbench claude row, live or not, and the live standalone one")
            XCTAssertFalse(rows.map(\.id).contains(idleLoose.id), "a standalone terminal not live is not read")
            XCTAssertFalse(rows.map(\.id).contains(shell.id), "a shell has no agent")
            XCTAssertEqual(rows[0], SessionAgentStateRow(
                id: waiting.id, projectID: project, title: "Waiting", agentState: "waiting",
                agentStateAt: "2026-10-03T12:34:56.789Z", workbenchName: "acme", kind: "claude"
            ))
            XCTAssertEqual(rows[0].stored, .waiting)
            XCTAssertNil(rows[1].agentState, "a NULL state reads as nil")
            XCTAssertNil(rows[1].agentStateAt)
            XCTAssertNil(rows[1].stored)
            XCTAssertNil(rows[2].workbenchName, "a standalone terminal has no workbench")
            XCTAssertEqual(try TerminalSessionQueries.fetchAgentStates(db, liveIDs: []).map(\.id), [waiting.id, fresh.id])
        }
    }

    func testFetchAgentStatesReadsFinishedTheErrorAndOpenAsks() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let project = try TestDatabase.insertWorkbench(db, name: "acme")
            let done = try TerminalSessionQueries.create(db, claude(project, "Done"))
            let failed = try TerminalSessionQueries.create(db, claude(project, "Failed"))
            let other = try TerminalSessionQueries.create(db, claude(project, "Other"))
            try db.execute(
                sql: """
                    UPDATE terminal_sessions SET finished_at = '2026-10-03T12:00:00.000Z', finish_summary = 'Shipped'
                    WHERE id = ?
                    """,
                arguments: [done.id]
            )
            try db.execute(
                sql: """
                    UPDATE terminal_sessions SET agent_state = 'waiting', agent_state_at = '2026-10-03T12:01:00.000Z',
                        agent_failed_at = '2026-10-03T12:01:00.000Z', agent_error = 'rate_limit'
                    WHERE id = ?
                    """,
                arguments: [failed.id]
            )
            var askIDs: [String: [Int64]] = [:]
            for status in ["answered", "open", "open", "withdrawn"] {
                askIDs[status, default: []].append(try TestDatabase.insertOwnerAsk(
                    db, projectID: project, sessionID: done.id, status: status,
                    answer: status == "answered" ? "yes" : "", withdrawnReason: status == "withdrawn" ? "agent" : ""
                ))
            }
            try TestDatabase.insertOwnerAsk(db, projectID: project, sessionID: other.id)
            try TestDatabase.insertOwnerAsk(db, projectID: project)

            let rows = try TerminalSessionQueries.fetchAgentStates(db, liveIDs: [])
            XCTAssertEqual(rows.map(\.id), [done.id, failed.id, other.id])
            XCTAssertEqual(rows[0], SessionAgentStateRow(
                id: done.id, projectID: project, title: "Done", agentState: nil, agentStateAt: nil,
                workbenchName: "acme", finishedAt: "2026-10-03T12:00:00.000Z", finishSummary: "Shipped",
                openAsks: 2, oldestOpenAskID: askIDs["open"]?.first, kind: "claude"
            ), "only this session's open asks count; the oldest open one, not an older answered one")
            XCTAssertNil(rows[1].oldestOpenAskID, "no open ask, no oldest")
            XCTAssertEqual(rows[1].agentFailedAt, "2026-10-03T12:01:00.000Z")
            XCTAssertEqual(rows[1].agentError, "rate_limit")
            XCTAssertNil(rows[1].finishedAt)
            XCTAssertEqual(rows[1].finishSummary, "")
            XCTAssertEqual(rows[1].openAsks, 0)
        }
    }

    /// #534: the open asks are split by kind — questions and reviews
    /// counted, checks the rest — and an answered ask counts in none.
    func testAgentStatesCountQuestionAndReviewAsks() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let project = try TestDatabase.insertWorkbench(db, name: "acme")
            let session = try TerminalSessionQueries.create(db, claude(project, "Session A"))
            for kind in ["check", "review", "question"] {
                try TestDatabase.insertOwnerAsk(db, projectID: project, sessionID: session.id, kind: kind,
                                                docPath: kind == "review" ? "docs/review.md" : "")
            }
            try TestDatabase.insertOwnerAsk(db, projectID: project, sessionID: session.id, kind: "question",
                                            status: "answered", answer: "yes")

            let row = try XCTUnwrap(TerminalSessionQueries.fetchAgentStates(db, liveIDs: []).first)
            XCTAssertEqual(row.openAsks, 3)
            XCTAssertEqual(row.openQuestionAsks, 1)
            XCTAssertEqual(row.openReviewAsks, 1)
        }
    }

    func testFetchAgentStatesReadsTheBackgroundColumns() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let project = try TestDatabase.insertWorkbench(db, name: "acme")
            let busy = try TerminalSessionQueries.create(db, claude(project, "Busy"))
            let quiet = try TerminalSessionQueries.create(db, claude(project, "Quiet"))
            try db.execute(
                sql: """
                    UPDATE terminal_sessions SET agent_state = 'waiting', agent_state_at = '2026-10-03T12:01:00.000Z',
                        agent_background = 2, agent_background_at = '2026-10-03T12:01:30.250Z'
                    WHERE id = ?
                    """,
                arguments: [busy.id]
            )
            let rows = try TerminalSessionQueries.fetchAgentStates(db, liveIDs: [])
            XCTAssertEqual(rows.map(\.id), [busy.id, quiet.id])
            XCTAssertEqual(rows[0].agentBackground, 2)
            XCTAssertEqual(rows[0].agentBackgroundAt, "2026-10-03T12:01:30.250Z")
            XCTAssertNil(rows[1].agentBackground, "a NULL count reads as nil")
            XCTAssertNil(rows[1].agentBackgroundAt)
        }
    }

    func testFetchAgentStatesReadsTheChatQuestionRaw() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let project = try TestDatabase.insertWorkbench(db, name: "acme")
            let asking = try TerminalSessionQueries.create(db, claude(project, "Asking"))
            let quiet = try TerminalSessionQueries.create(db, claude(project, "Quiet"))
            let question = #"{"question":"Red or orange?","options":[{"label":"Red","recommended":true}]}"#
            try db.execute(
                sql: "UPDATE terminal_sessions SET chat_question = ?, chat_question_at = ? WHERE id = ?",
                arguments: [question, "2026-10-10T12:34:56.789Z", asking.id]
            )
            let rows = try TerminalSessionQueries.fetchAgentStates(db, liveIDs: [])
            XCTAssertEqual(rows.map(\.id), [asking.id, quiet.id])
            XCTAssertEqual(rows[0].chatQuestion, question)
            XCTAssertEqual(rows[0].chatQuestionAt, "2026-10-10T12:34:56.789Z", "the stamp is kept as stored")
            XCTAssertNil(rows[1].chatQuestion, "no question reads as nil")
            XCTAssertNil(rows[1].chatQuestionAt)
        }
    }

    // MARK: - Agent cwd (board #565)

    func testFetchAgentCwdsReadsTheWorkbenchRowsThatHaveOne() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let project = try TestDatabase.insertWorkbench(db)
            let other = try TestDatabase.insertWorkbench(db, name: "Other", folder: "/tmp/other")
            let moved = try TerminalSessionQueries.create(db, claude(project, "Moved"))
            let unknown = try TerminalSessionQueries.create(db, claude(project, "Unknown"))
            let elsewhere = try TerminalSessionQueries.create(db, claude(other, "Elsewhere"))
            for id in [moved.id, elsewhere.id] {
                try db.execute(sql: """
                    UPDATE terminal_sessions SET agent_cwd = '/tmp/acme/.claude/worktrees/mobile-a',
                        agent_cwd_at = '2026-10-12T10:00:00.000Z' WHERE id = ?
                    """, arguments: [id])
            }
            let cwds = try TerminalSessionQueries.fetchAgentCwds(db, projectID: project)
            XCTAssertEqual(cwds, [moved.id: SessionAgentCwd(sessionID: moved.id,
                                                            path: "/tmp/acme/.claude/worktrees/mobile-a",
                                                            at: "2026-10-12T10:00:00.000Z")])
            XCTAssertNil(cwds[unknown.id])
        }
    }

    /// A workbench shell has no hook: its cwd is the folder the app started
    /// it in (`folder_path`, board #1189), marked as a shell's, so a shell
    /// opened in an agent's worktree is placed there. A shell being deleted
    /// is left out, as an agent row is.
    func testFetchAgentCwdsReadsAShellRowsFolderAsItsCwd() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let project = try TestDatabase.insertWorkbench(db)
            let worktree = "/tmp/acme/.claude/worktrees/export"
            let shell = try TerminalSessionQueries.create(db, .init(
                projectID: project, kind: .shell, title: "zsh — export", folderPath: worktree, agentSessionID: nil
            ))
            let deleted = try TerminalSessionQueries.create(db, .init(
                projectID: project, kind: .shell, title: "zsh — acme", folderPath: "/tmp/acme", agentSessionID: nil
            ))
            try db.execute(sql: "UPDATE terminal_sessions SET delete_requested_at = '2026-12-01T10:00:00Z' WHERE id = ?",
                           arguments: [deleted.id])
            let agent = try TerminalSessionQueries.create(db, claude(project, "No cwd yet"))

            let cwds = try TerminalSessionQueries.fetchAgentCwds(db, projectID: project)
            XCTAssertEqual(cwds, [shell.id: SessionAgentCwd(sessionID: shell.id, path: worktree, at: nil, isShell: true)])
            XCTAssertNil(cwds[agent.id], "an agent row without a reported cwd stays out")
        }
    }

    /// A shell row that carries a stamped agent cwd (a stray hook write, an
    /// old row) is still read by its folder: the stamp, its time and a run
    /// mark are an agent's and never a shell's.
    func testFetchAgentCwdsIgnoresAStampOnAShellRow() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let project = try TestDatabase.insertWorkbench(db)
            let shell = try TerminalSessionQueries.create(db, .init(
                projectID: project, kind: .shell, title: "zsh — acme", folderPath: "/tmp/acme", agentSessionID: nil
            ))
            try db.execute(sql: """
                UPDATE terminal_sessions SET agent_cwd = '/tmp/acme/.claude/worktrees/elsewhere',
                    agent_cwd_at = '2026-10-12T10:00:00.000Z', agent_turns = '{"since":"2026-10-12T09:00:00.000Z"}'
                WHERE id = ?
                """, arguments: [shell.id])

            let cwds = try TerminalSessionQueries.fetchAgentCwds(db, projectID: project)
            let cwd = try XCTUnwrap(cwds[shell.id])
            XCTAssertEqual(cwd.path, "/tmp/acme")
            XCTAssertNil(cwd.at)
            XCTAssertNil(cwd.runStart)
            XCTAssertTrue(cwd.isShell)
        }
    }

    /// The run start is `agent_turns`' `since`, read as Go's
    /// `db.TerminalAgentCwd` reads it: NULL without a run mark and when the
    /// column is not JSON (json_extract would fail on it).
    func testFetchAgentCwdsReadsTheRunStartAsGoDoes() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let project = try TestDatabase.insertWorkbench(db)
            let marked = try TerminalSessionQueries.create(db, claude(project, "Marked"))
            let garbled = try TerminalSessionQueries.create(db, claude(project, "Garbled"))
            let unmarked = try TerminalSessionQueries.create(db, claude(project, "Unmarked"))
            let turns: [(Int64, String?)] = [
                (marked.id, #"{"since":"2026-10-12T09:00:00.000Z"}"#), (garbled.id, "not json"), (unmarked.id, nil)
            ]
            for (id, json) in turns {
                try db.execute(sql: """
                    UPDATE terminal_sessions SET agent_cwd = '/tmp/acme', agent_cwd_at = '2026-10-12T10:00:00.000Z',
                        agent_turns = ? WHERE id = ?
                    """, arguments: [json, id])
            }
            let cwds = try TerminalSessionQueries.fetchAgentCwds(db, projectID: project)
            XCTAssertEqual(cwds[marked.id]?.runStart, "2026-10-12T09:00:00.000Z")
            XCTAssertNil(cwds[garbled.id]?.runStart, "agent_turns that is not JSON reads as no run start")
            XCTAssertNotNil(cwds[garbled.id], "and still loads the row")
            XCTAssertNil(cwds[unmarked.id]?.runStart)
        }
    }

    /// A reload does not probe the columns again: the probe is cached per
    /// connection (GRDB's schema cache) until the schema changes.
    func testFetchAgentCwdsProbesTheColumnsOncePerConnection() throws {
        final class Box: @unchecked Sendable { var probes = 0 }
        let box = Box()
        let queue = try TestDatabase.create()
        let project = try queue.write { db in try TestDatabase.insertWorkbench(db) }
        _ = try queue.read { db in try TerminalSessionQueries.fetchAgentCwds(db, projectID: project) }
        try queue.read { db in
            db.trace { event in
                if event.description.contains("table_info") || event.description.contains("table_xinfo") {
                    box.probes += 1
                }
            }
            _ = try TerminalSessionQueries.fetchAgentCwds(db, projectID: project)
            db.trace(nil)
        }
        XCTAssertEqual(box.probes, 0)
    }

    /// A database without migration 00110: no cwds, and every other session
    /// read still works (the cwd stays out of `TerminalSession`).
    func testADatabaseWithoutTheCwdColumnsStillLoadsSessions() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            try db.execute(sql: "ALTER TABLE terminal_sessions DROP COLUMN agent_cwd_at")
            try db.execute(sql: "ALTER TABLE terminal_sessions DROP COLUMN agent_cwd")
            let project = try TestDatabase.insertWorkbench(db)
            let row = try TerminalSessionQueries.create(db, claude(project))
            XCTAssertEqual(try TerminalSessionQueries.fetchForWorkbench(db, projectID: project).map(\.id), [row.id])
            XCTAssertEqual(try TerminalSessionQueries.fetchAgentCwds(db, projectID: project), [:])
        }
    }

    /// A database without migration 00110: the session states still load,
    /// each with no cwd stamp (`agent_cwd_at` reads as NULL).
    func testFetchAgentStatesWorksWithoutTheCwdColumns() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            try db.execute(sql: "ALTER TABLE terminal_sessions DROP COLUMN agent_cwd_at")
            try db.execute(sql: "ALTER TABLE terminal_sessions DROP COLUMN agent_cwd")
            let project = try TestDatabase.insertWorkbench(db, name: "acme")
            let row = try TerminalSessionQueries.create(db, claude(project, "Waiting"))
            try db.execute(
                sql: "UPDATE terminal_sessions SET agent_state = 'waiting' WHERE id = ?", arguments: [row.id]
            )
            let rows = try TerminalSessionQueries.fetchAgentStates(db, liveIDs: [])
            XCTAssertEqual(rows.map(\.id), [row.id])
            XCTAssertEqual(rows.first?.agentState, "waiting")
            XCTAssertNil(rows.first?.agentCwdAt)
        }
    }

    // MARK: - Cleanup result (board #535)

    func testFetchCleanupRecordReadsTheStoredResultAndStamp() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let project = try TestDatabase.insertWorkbench(db)
            let row = try TerminalSessionQueries.create(db, claude(project))
            let json = #"{"session_id":\#(row.id),"mode":"apply","items":[],"summary":"1 worktree removed (~2 GB)"}"#
            try db.execute(
                sql: "UPDATE terminal_sessions SET cleanup_result = ?, cleanup_at = '2026-10-12T10:00:00Z' WHERE id = ?",
                arguments: [json, row.id]
            )
            let record = try XCTUnwrap(TerminalSessionQueries.fetchCleanupRecord(db, sessionID: row.id))
            XCTAssertEqual(record.at, "2026-10-12T10:00:00Z")
            XCTAssertEqual(record.result?.summary, "1 worktree removed (~2 GB)")
            XCTAssertEqual(record.result?.mode, "apply")
        }
    }

    func testFetchCleanupRecordIsNilWithoutAResultOrARow() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let project = try TestDatabase.insertWorkbench(db)
            let row = try TerminalSessionQueries.create(db, claude(project))
            XCTAssertNil(try TerminalSessionQueries.fetchCleanupRecord(db, sessionID: row.id))
            XCTAssertNil(try TerminalSessionQueries.fetchCleanupRecord(db, sessionID: row.id + 100))
        }
    }

    /// Garbage in `cleanup_result` is a record without a result, not an error
    /// that would fail the report.
    func testFetchCleanupRecordKeepsAnUndecodableResultAsNil() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let project = try TestDatabase.insertWorkbench(db)
            let row = try TerminalSessionQueries.create(db, claude(project))
            try db.execute(
                sql: "UPDATE terminal_sessions SET cleanup_result = 'not json' WHERE id = ?", arguments: [row.id]
            )
            let record = try XCTUnwrap(TerminalSessionQueries.fetchCleanupRecord(db, sessionID: row.id))
            XCTAssertNil(record.result)
            XCTAssertEqual(record.at, "")
        }
    }

    /// A database without migration 00111: no record, and every other
    /// session read still works (the columns stay out of `TerminalSession`).
    func testADatabaseWithoutTheCleanupColumnsStillLoadsSessions() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            try db.execute(sql: "ALTER TABLE terminal_sessions DROP COLUMN cleanup_at")
            try db.execute(sql: "ALTER TABLE terminal_sessions DROP COLUMN cleanup_result")
            let project = try TestDatabase.insertWorkbench(db)
            let row = try TerminalSessionQueries.create(db, claude(project))
            XCTAssertEqual(try TerminalSessionQueries.fetch(db, id: row.id)?.id, row.id)
            XCTAssertEqual(try TerminalSessionQueries.fetchForWorkbench(db, projectID: project).map(\.id), [row.id])
            XCTAssertNil(try TerminalSessionQueries.fetchCleanupRecord(db, sessionID: row.id))
        }
    }
    func testCreateStoresAutomationRunID() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let project = try TestDatabase.insertWorkbench(db)
            let automation = try TestDatabase.insertAutomation(db, workbenchID: project)
            let run = try TestDatabase.insertAutomationRun(db, automationID: automation, status: "waiting",
                                                           waitingReason: "app")
            var new = claude(project)
            new.automationRunID = run
            let row = try TerminalSessionQueries.create(db, new)
            XCTAssertEqual(row.automationRunID, run)
            XCTAssertEqual(try Int64.fetchOne(db, sql: "SELECT automation_run_id FROM terminal_sessions WHERE id = ?",
                                              arguments: [row.id]), run)
        }
    }

    func testCreateWithoutRunLeavesNull() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let row = try TerminalSessionQueries.create(db, claude(try TestDatabase.insertWorkbench(db)))
            XCTAssertNil(row.automationRunID)
            XCTAssertEqual(try Bool.fetchOne(db, sql: "SELECT automation_run_id IS NULL FROM terminal_sessions WHERE id = ?",
                                             arguments: [row.id]), true)
        }
    }

    func testAgentStatesIgnoreAuthorLoop() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let project = try TestDatabase.insertWorkbench(db, name: "acme")
            let s = try TerminalSessionQueries.create(db, claude(project, "A"))
            let ask = try TestDatabase.insertOwnerAsk(db, projectID: project, sessionID: s.id, kind: "review", docPath: "docs/spec.md")
            try db.execute(sql: """
                INSERT INTO spec_reviews (ask_id, status, queued_at, loop) VALUES (?, 'running', '2026-10-26T10:00:00Z', 'author')
                """, arguments: [ask])
            let row = try XCTUnwrap(try TerminalSessionQueries.fetchAgentStates(db, liveIDs: []).first)
            XCTAssertEqual(row.openAsks, 0)
            XCTAssertNil(row.oldestOpenAskID)
            XCTAssertEqual(row.openReviewAsks, 0)
            try db.execute(sql: "UPDATE spec_reviews SET loop = 'owner'")
            XCTAssertEqual(try TerminalSessionQueries.fetchAgentStates(db, liveIDs: []).first?.openReviewAsks, 1)
        }
    }

    // MARK: - Terminal dialogs (#3700)

    /// Only a pending request of a terminal-only call marks the row; a
    /// database without the column reads none. The status keeps it for a
    /// live session alone.
    func testFetchAgentStatesReadsATerminalDialog() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let project = try TestDatabase.insertWorkbench(db, name: "acme")
            let id = try TerminalSessionQueries.create(db, claude(project, "Asking")).id
            func dialog() throws -> Bool { try XCTUnwrap(TerminalSessionQueries.fetchAgentStates(db, liveIDs: []).first).terminalDialog }
            try db.execute(sql: """
                INSERT INTO permission_requests (terminal_session_id, workbench_id, tool_name, status, created_at)
                VALUES (?, ?, 'Bash', 'pending', '2026-12-26T10:00:00.000Z')
                """, arguments: [id, project])
            XCTAssertFalse(try dialog(), "an ordinary prompt")
            try db.execute(sql: "UPDATE permission_requests SET terminal_call_id = 'toolu_D'")
            XCTAssertTrue(try dialog())
            let rows = try TerminalSessionQueries.fetchAgentStates(db, liveIDs: [])
            XCTAssertEqual(SessionAgentStatus.resolve(rows, liveIDs: [id], startedAt: [:], now: Date())[id]?.promptUp, true)
            XCTAssertEqual(SessionAgentStatus.resolve(rows, liveIDs: [], startedAt: [:], now: Date())[id]?.promptUp, false)
            try db.execute(sql: "UPDATE permission_requests SET status = 'expired'")
            XCTAssertFalse(try dialog(), "closed")
            try db.execute(sql: "UPDATE permission_requests SET status = 'pending'")
            try db.execute(sql: "DROP INDEX idx_permission_requests_terminal_call")
            try db.execute(sql: "ALTER TABLE permission_requests DROP COLUMN terminal_call_id")
            XCTAssertFalse(try dialog(), "a database without the column")
        }
    }

    /// The request the card shows: a pending ordinary prompt first, then the
    /// newest dialog past the delay; one still inside it holds lines and is
    /// not shown. Deciding the ordinary one beside an open dialog moves the id.
    func testFetchAgentStatesReadsTheRequestToShow() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let project = try TestDatabase.insertWorkbench(db, name: "acme")
            let id = try TerminalSessionQueries.create(db, claude(project, "Asking")).id
            let now = Date(timeIntervalSince1970: 1_790_000_000)
            func insert(_ call: String, age: TimeInterval) throws -> Int64 {
                try db.execute(sql: """
                    INSERT INTO permission_requests (terminal_session_id, workbench_id, tool_name, status, created_at, terminal_call_id)
                    VALUES (?, ?, 'mcp__computer-use__request_access', 'pending', ?, ?)
                    """, arguments: [id, project, SessionAgentStatus.formatStamp(now.addingTimeInterval(-age)), call])
                return db.lastInsertedRowID
            }
            func row(after seconds: TimeInterval = 0) throws -> SessionAgentStateRow {
                // An id among the arguments too: the stamp is bound before it.
                try XCTUnwrap(TerminalSessionQueries.fetchAgentStates(
                    db, liveIDs: [id], now: now.addingTimeInterval(seconds)
                ).first)
            }
            let older = try insert("toolu_A", age: 10)
            let newer = try insert("toolu_B", age: 1)
            let ordinary = try insert("", age: 0)
            XCTAssertEqual(try row(after: 2).shownRequestID, ordinary, "an ordinary prompt comes first, with no delay")
            try db.execute(sql: "UPDATE permission_requests SET status = 'allowed' WHERE id = ?", arguments: [ordinary])
            XCTAssertEqual(try row().shownRequestID, older, "the newer one is inside the delay")
            XCTAssertEqual(try row(after: 2).shownRequestID, newer)
            let rows = [try row(after: 2)]
            XCTAssertEqual(SessionAgentStatus.resolve(rows, liveIDs: [id], startedAt: [:], now: now)[id]?.shownRequestID, newer)
            XCTAssertNil(SessionAgentStatus.resolve(rows, liveIDs: [], startedAt: [:], now: now)[id]?.shownRequestID)
            try db.execute(sql: "UPDATE permission_requests SET status = 'answered_on_mac' WHERE id = ?", arguments: [newer])
            XCTAssertEqual(try row(after: 2).shownRequestID, older)
            XCTAssertNil(try row(after: -20).shownRequestID)
            XCTAssertTrue(try row(after: -20).terminalDialog, "held without the delay")
            try db.execute(sql: "DROP INDEX idx_permission_requests_terminal_call")
            try db.execute(sql: "ALTER TABLE permission_requests DROP COLUMN terminal_call_id")
            XCTAssertEqual(try row(after: -20).shownRequestID, older, "a database without the column: every request is ordinary")
        }
    }

    /// `agent_open_tools` is read by Go's rules (`db.ToolCallOpen`): a call
    /// opened during this run is open, whichever conversation made it; NULL
    /// and an earlier run's are none; a value that cannot be read is open.
    func testOpenToolsRead() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let project = try TestDatabase.insertWorkbench(db, name: "acme", folder: "/tmp/acme")
            let session = try TerminalSessionQueries.create(db, claude(project, "Session"))
            let started = Date(timeIntervalSince1970: 1_790_000_000)
            func at(_ offset: TimeInterval) -> String { SessionAgentStatus.formatStamp(started.addingTimeInterval(offset)) }
            func open(_ stored: String?, live: Bool = true, started: Date? = started) throws -> Bool {
                try db.execute(sql: "UPDATE terminal_sessions SET agent_open_tools = ? WHERE id = ?", arguments: [stored, session.id])
                let row = try XCTUnwrap(TerminalSessionQueries.fetchAgentStates(db, liveIDs: []).first)
                XCTAssertEqual(row.agentOpenTools, stored)
                let statuses = SessionAgentStatus.resolve([row], liveIDs: live ? [row.id] : [],
                                                          startedAt: started.map { [row.id: $0] } ?? [:], now: Date())
                return try XCTUnwrap(statuses[row.id]).toolCallOpen
            }
            XCTAssertFalse(try open(nil))
            XCTAssertFalse(try open("{}"))
            XCTAssertTrue(try open(#"{"a":{"1":"\#(at(0))"}}"#), "opened as the run started")
            XCTAssertTrue(try open(#"{"a":{"1":"\#(at(-9))"},"b":{"7":"\#(at(9))"}}"#), "a subagent's call")
            XCTAssertFalse(try open(#"{"a":{"1":"\#(at(-9))"}}"#), "an earlier run left it")
            XCTAssertTrue(try open("not json"))
            XCTAssertTrue(try open(#"{"a":{"1":"yesterday"}}"#))
            XCTAssertTrue(try open(#"{"a":{"1":"\#(at(-9))"}}"#, started: nil), "the run's start is unknown")
            XCTAssertFalse(try open(#"{"a":{"1":"\#(at(9))"}}"#, live: false), "no process, no prompt")

            try db.execute(sql: "ALTER TABLE terminal_sessions DROP COLUMN agent_open_tools")
            XCTAssertNil(try XCTUnwrap(TerminalSessionQueries.fetchAgentStates(db, liveIDs: []).first).agentOpenTools,
                         "a database without the column")
        }
    }
}
