import Foundation
import GRDB

/// Why a launch with a first prompt the session host must type was refused.
package enum HeldPromptError: LocalizedError, Equatable {
    /// A run that is not the launch's began on the row (Go
    /// `ErrHeldPromptOtherRun`).
    case otherRun
    /// The host is older than the plugin watch (Go `CodeHostOutdated`).
    case hostOutdated
    /// No session host answers.
    case noHost(String)
    /// The prompt has no place to be stored in.
    case notStored

    package var errorDescription: String? {
        switch self {
        case .otherRun: "This session is already running."
        case .hostOutdated: "Restart Watchtower's terminal host, then start the session."
        case let .noHost(reason): reason
        case .notStored: "The first prompt could not be stored, so the session was not started."
        }
    }
}

/// `terminal_sessions.held_prompt` (migration 00266): the first prompt of a
/// session Watchman covers, which the session host types once the agent's
/// plugin has marked the run. The Desktop's twin of Go `db/held_prompt.go`,
/// whose header names every writer; `internal/db/testdata/held_prompt_cases.json`
/// pins the two. Every Desktop write of the column and of the owner's lines
/// inside it goes through here:
/// - a launch: `hold`, undone by `takeBack` when the host refuses it;
/// - Start fresh: `TerminalSessionQueries.conversationResetColumns` clears it
///   and `reopenLines` gives the lines back; its undo is `putBack`;
/// - a delete of the row: `reopenLines`, in the delete's transaction.
///
/// Every function runs in its caller's write transaction. On a database
/// before 00266 no prompt is ever held.
package enum HeldPromptQueries {
    /// What the row holds; nil when nothing.
    package static func held(_ db: Database, id: Int64) throws -> String? {
        guard try exists(db) else { return nil }
        return try String.fetchOne(
            db, sql: "SELECT NULLIF(held_prompt, '') FROM terminal_sessions WHERE id = ?", arguments: [id]
        )
    }

    /// Stores `text` as row `id`'s first prompt and returns what it held
    /// before, "" for nothing (Go `HoldPrompt`). `start` is the run mark the
    /// launch read before it asked anything: another one there now throws
    /// `otherRun` and stores nothing (a cleared one is no run). The owner's
    /// lines in a prompt this one replaces wait again.
    package static func hold(_ db: Database, id: Int64, start: String, text: String) throws -> String {
        guard !text.isEmpty, try exists(db) else { throw HeldPromptError.notStored }
        try requireHookPlugin(db, id: id)
        if let mark = try TerminalSessionQueries.runMark(db, id: id), !mark.isEmpty, mark != start {
            throw HeldPromptError.otherRun
        }
        let before = try held(db, id: id) ?? ""
        // As bytes, like Go and the column: `==` also takes another composition.
        if !before.utf8.elementsEqual(text.utf8) { try reopenLines(db, id: id, in: before) }
        try db.execute(sql: "UPDATE terminal_sessions SET held_prompt = ? WHERE id = ?", arguments: [text, id])
        return before
    }

    /// Undoes `hold` for a launch the host refused because the row already
    /// runs (Go `TakeBackHeldPrompt`): while the row still holds `text`, it
    /// holds `before` again, the live run's own prompt. False when it does
    /// not: `text` was sent or dropped, or another launch replaced it. The
    /// open "not sent" item the live run's host wrote with `text` gets the
    /// live run's prompt, or closes when there was none.
    @discardableResult
    package static func takeBack(_ db: Database, id: Int64, text: String, before: String, now: Date = Date()) throws -> Bool {
        guard try exists(db) else { return false }
        try requireHookPlugin(db, id: id)
        try db.execute(
            sql: "UPDATE terminal_sessions SET held_prompt = NULLIF(?, '') WHERE id = ? AND held_prompt = ?",
            arguments: [before, id, text]
        )
        guard db.changesCount > 0 else { return false }
        if before.isEmpty {
            try db.execute(
                sql: "UPDATE watchman_items SET owner_done_at = ? WHERE question = ? AND \(openItemSQL)",
                arguments: [AutomationDates.format(now), question(text), id]
            )
        } else {
            try db.execute(
                sql: "UPDATE watchman_items SET question = ? WHERE question = ? AND \(openItemSQL)",
                arguments: [question(before), question(text), id]
            )
            try takeLines(db, id: id, in: before, now: now)
        }
        return true
    }

    /// Start fresh's undo: the prompt it cleared is the row's again, unless
    /// another is there by now, and the owner's lines in it no longer wait on
    /// their own. An open "not sent" item needs nothing: Start fresh leaves it.
    package static func putBack(_ db: Database, id: Int64, prompt: String?, now: Date = Date()) throws {
        guard let prompt, !prompt.isEmpty, try exists(db) else { return }
        try db.execute(
            sql: "UPDATE terminal_sessions SET held_prompt = ? WHERE id = ? AND COALESCE(held_prompt, '') = ''",
            arguments: [prompt, id]
        )
        if db.changesCount > 0 { try takeLines(db, id: id, in: prompt, now: now) }
    }

    /// The owner's lines that row `id`'s first message took wait again when
    /// they are in `prompt`, one that will never be sent (Go `openedLinesOf`
    /// and `reopenHeldLines`). A delete calls it before the row goes, while
    /// the lines still name it, with the row's `target`: a line that knew only
    /// its session gets it, and the target's next session takes the line.
    package static func reopenLines(_ db: Database, id: Int64, in prompt: String?, target: Int64? = nil) throws {
        guard let prompt, !prompt.isEmpty else { return }
        try db.execute(
            sql: """
                UPDATE watchman_lines SET delivered_at = NULL, delivery = '', target_id = COALESCE(target_id, ?)
                WHERE session_id = ? AND delivery = 'opened' AND instr(?, line) > 0
                """,
            arguments: [target, id, prompt]
        )
    }

    /// The row's waiting lines that are in `prompt` go with it.
    private static func takeLines(_ db: Database, id: Int64, in prompt: String, now: Date) throws {
        try db.execute(
            sql: """
                UPDATE watchman_lines SET delivered_at = ?, delivery = 'opened'
                WHERE session_id = ? AND delivered_at IS NULL AND instr(?, line) > 0
                """,
            arguments: [AutomationDates.format(now), id, prompt]
        )
    }

    /// Go `heldItemOpenSQL`: session ?'s item of an unsent first prompt that
    /// still waits for the owner.
    private static let openItemSQL = """
        kind = 'guard' AND outcome = 'parked' AND park_reason = 'the first prompt was not sent'
        AND owner_done_at IS NULL AND feedback = '' AND session_id = ?
        """

    /// Go `heldQuestion` with no reason.
    private static func question(_ held: String) -> String { "The first prompt was not sent.\n\n\(held)" }

    /// `notFound` for a row that is gone, is being deleted or whose agent has
    /// no plugin of ours (Go `pluginRunOf`).
    private static func requireHookPlugin(_ db: Database, id: Int64) throws {
        let kind = try String.fetchOne(
            db, sql: "SELECT kind FROM terminal_sessions WHERE id = ? AND delete_requested_at IS NULL", arguments: [id]
        )
        guard kind.flatMap(AgentKind.init(rawValue:))?.row?.caps.hookPlugin == true else {
            throw TerminalSessionQueryError.notFound(id)
        }
    }

    private static func exists(_ db: Database) throws -> Bool {
        try TerminalSessionQueries.hasColumn(db, "held_prompt")
    }
}
