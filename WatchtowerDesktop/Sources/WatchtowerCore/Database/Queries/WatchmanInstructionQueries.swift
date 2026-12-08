import Foundation
import GRDB

/// The owner's stored instruction for Watchman per session or target
/// (`watchman_instructions`, tuning spec §2, D7), and a workbench's project
/// goal (scope `workbench`, #2707). Its writers: `watchman arm
/// --instructions-file` and `watchman instruct` (last writer wins), a
/// workbench merge (moves or appends the goal, #2727 §2), and the Settings
/// Goal Save here — a compare-and-set on the text the field loaded, so it
/// never overwrites a goal a merge or another save wrote since. The arm and
/// edit sheets and the Settings Goal field pre-fill it, so a text kept after
/// Take back or an app restart is never handed over or cleared unseen.
package enum WatchmanInstructionQueries {
    /// The stored text of `scope` ("" when none is stored; every running
    /// session has none of its own).
    package static func text(_ db: Database, scope: WatchmanArmScope) throws -> String {
        let key: (scope: String, id: Int64)
        switch scope {
        case let .session(id): key = ("session", id)
        case let .target(id): key = ("target", id)
        case .allRunning: return ""
        }
        return try String.fetchOne(db, sql: "SELECT text FROM watchman_instructions WHERE scope = ? AND ref_id = ?",
                                   arguments: [key.scope, key.id]) ?? ""
    }

    /// The project goal of `workbenchID` ("" when none is stored).
    package static func workbenchText(_ db: Database, workbenchID: Int64) throws -> String {
        try String.fetchOne(db, sql: "SELECT text FROM watchman_instructions WHERE scope = 'workbench' AND ref_id = ?",
                            arguments: [workbenchID]) ?? ""
    }

    /// The Settings Goal Save (#2727 §6): writes `text` (trimmed and clipped
    /// as Go's `ClipWatchmanInstruction` does; empty deletes the goal) only
    /// while the stored goal is still `loaded` — the text the field opened
    /// with, "" meaning no row — and only for a workbench that still exists.
    /// The text, not `updated_at`, is compared: two writes in one second
    /// share a stamp. Nothing is written otherwise: `.benchGone` when the
    /// workbench was merged or deleted, `.changed` when the goal is no longer
    /// `loaded`. Run it inside one write transaction.
    package static func saveWorkbenchText(
        _ db: Database, workbenchID: Int64, loaded: String, text: String, now: Date
    ) throws -> WatchmanGoalSaveOutcome {
        if let refusal = inputRefusal(text) { return refusal }
        let stored = storedText(text)
        let stamp = rfc3339(now)
        switch (loaded.isEmpty, stored.isEmpty) {
        case (true, true):
            // An empty field over no goal: nothing to write, yet a bench that
            // is gone or a goal written since still refuses it below.
            if try benchStillExists(db, workbenchID), try workbenchText(db, workbenchID: workbenchID).isEmpty {
                return .saved("")
            }
        case (true, false):
            try db.execute(sql: """
                INSERT INTO watchman_instructions (scope, ref_id, text, updated_at)
                SELECT 'workbench', ?, ?, ? WHERE EXISTS (SELECT 1 FROM projects WHERE id = ?)
                  AND NOT EXISTS (SELECT 1 FROM watchman_instructions WHERE scope = 'workbench' AND ref_id = ?)
                """, arguments: [workbenchID, stored, stamp, workbenchID, workbenchID])
            if db.changesCount > 0 { return .saved(stored) }
        case (false, true):
            try db.execute(sql: """
                DELETE FROM watchman_instructions
                WHERE scope = 'workbench' AND ref_id = ? AND text = ? AND EXISTS (SELECT 1 FROM projects WHERE id = ?)
                """, arguments: [workbenchID, loaded, workbenchID])
            if db.changesCount > 0 { return .saved("") }
        case (false, false):
            try db.execute(sql: """
                UPDATE watchman_instructions SET text = ?, updated_at = ?
                WHERE scope = 'workbench' AND ref_id = ? AND text = ? AND EXISTS (SELECT 1 FROM projects WHERE id = ?)
                """, arguments: [stored, stamp, workbenchID, loaded, workbenchID])
            if db.changesCount > 0 { return .saved(stored) }
        }
        return try benchStillExists(db, workbenchID) ? .changed : .benchGone
    }

    private static func benchStillExists(_ db: Database, _ workbenchID: Int64) throws -> Bool {
        try Bool.fetchOne(db, sql: "SELECT EXISTS (SELECT 1 FROM projects WHERE id = ?)", arguments: [workbenchID]) ?? false
    }

    /// The input Go's `watchman instruct` refuses, refused here the same way
    /// with nothing written (review-rules dual path): over its 64 KiB of
    /// UTF-8 before any trim — refused, not cut — or holding a NUL, which
    /// GRDB would store cut at the NUL while `.saved` showed the whole text.
    package static func inputRefusal(_ text: String) -> WatchmanGoalSaveOutcome? {
        if text.utf8.count > WatchmanArmingCopy.instructionMaxBytes { return .tooLarge }
        if text.utf8.contains(0) { return .containsNUL }
        return nil
    }

    /// The text a Save stores: Go's `ClipWatchmanInstruction` — trimmed (by
    /// Go's blanks), cut to the limit in runes, trimmed again.
    package static func storedText(_ text: String) -> String {
        WatchmanArmingCopy.goTrimmed(WatchmanArmingCopy.clipped(WatchmanArmingCopy.goTrimmed(text)))
    }

    private static func rfc3339(_ date: Date) -> String {
        let format = ISO8601DateFormatter()
        format.formatOptions = [.withInternetDateTime]
        format.timeZone = TimeZone(identifier: "UTC")
        return format.string(from: date)
    }
}

/// What a Settings Goal Save did (#2727 §6).
package enum WatchmanGoalSaveOutcome: Equatable, Sendable {
    /// Stored: the goal is now this text ("" when the Save cleared it).
    case saved(String)
    /// Nothing written: the goal changed since the field loaded it (a
    /// workbench merge or another save).
    case changed
    /// Nothing written: the workbench was merged or deleted.
    case benchGone
    /// Nothing written: the text is over Go's 64 KiB instruction limit.
    case tooLarge
    /// Nothing written: the text holds a NUL character.
    case containsNUL
}
