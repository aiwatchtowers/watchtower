import Foundation

/// Where an item of a background cleanup's result lands (spec
/// 2026-11-10-auto-cleanup-on-session-delete §3).
package enum CleanupItemGroup: Equatable, Sendable {
    /// Removed by the apply.
    case removed
    /// Kept for the owner's work; the row is deleted and the notice names it.
    case keptOnPurpose
    /// Not the session's to remove; not shown.
    case notOurs
    /// Should have gone and did not; the row stays, Not fully cleaned.
    case couldNot
}

/// The warning line of a row that was not fully cleaned.
package struct NotFullyCleanedMark: Equatable, Sendable {
    package let text: String
    /// A process keeps something that should have gone, or did not stop when
    /// the owner stopped it: the row offers to stop it (spec
    /// 2026-12-22-stop-and-clean-up).
    package let heldByProcess: Bool

    package init(text: String, heldByProcess: Bool = false) {
        self.text = text
        self.heldByProcess = heldByProcess
    }
}

/// What the background cleanup after a session delete came to: clean (the
/// row goes, with a notice when anything was removed) or not fully cleaned
/// (the row stays with a warning line). Pure; the strings are spec §3's
/// and the Stop and Clean Up spec's.
package enum SessionAutoCleanupOutcome: Equatable, Sendable {
    /// Nil notice: nothing was removed, the row simply goes.
    case clean(SessionCleanupNotice?)
    /// The row's warning line.
    case notFullyCleaned(NotFullyCleanedMark)

    /// The run error of a cleanup stopped at the 10-minute limit.
    package static let timeoutRunError = "the cleanup took longer than 10 minutes"

    /// An item's group: an error is could not — a done one too (Go's
    /// `dropBranchConfig` sets one on a deleted branch whose config section
    /// stayed) —, then removed, a removal left pending is could not, a kept
    /// item goes by its reason.
    package static func group(_ item: SessionCleanupItem) -> CleanupItemGroup {
        guard item.error.isEmpty else { return .couldNot }
        if item.done { return .removed }
        guard item.action == .keep, let reason = item.reason else { return .couldNot }
        return group(reason: reason)
    }

    /// A kept item's group by its reason. An unknown code is could not
    /// (fail-safe); Go's codes are listed in
    /// `internal/sessioncleanup/testdata/reason_codes.json`.
    package static func group(reason: SessionCleanupReason) -> CleanupItemGroup {
        guard case let .known(code) = reason else { return .couldNot }
        switch code {
        case .uncommittedChanges, .ignoredFiles, .unpushedCommits, .operationInProgress, .locked, .containsWorktree,
             .cleanupSetting,
             // Merged into what cannot be told (ask #1240): kept, named in
             // the notice, and it does not keep the row.
             .defaultBranchUnknown:
            return .keptOnPurpose
        case .notThisSession, .existedBeforeSession, .createdUnknown, .mainFolder, .workbenchFolder,
             .claudeHome, .defaultBranch, .checkedOut,
             // Not in spec §3's table: sweep only (session_recent), gone or
             // not one (not_a_*), follows its worktree (worktree_kept), an
             // entry that is no longer stale (bundle_exists).
             .sessionRecent, .notAWorktree, .notABranch, .worktreeKept, .bundleExists,
             // Sweep only, like session_recent: a leftover (an entry git does
             // not list) never reaches an automatic apply.
             .leftover, .leftoverSymlink, .leftoverGitData, .leftoverRecent, .leftoverSpecial:
            return .notOurs
        case .gitRefused, .moved, .processRunning, .processUnknown, .sessionInIt, .checkFailed,
             .bundleUnreadable, .notAttempted,
             // Not in spec §3's table: the background apply names no items
             // and has no caller session, so these mean something is off.
             .youAreInIt, .notSelected, .notInPlan:
            return .couldNot
        }
    }

    /// The outcome of one session's background apply. `result` is the
    /// apply's JSON (nil when none was printed); `runError` says why the run
    /// failed as a whole (a non-zero exit, `timeoutRunError`), nil when it
    /// did not. A process the owner stopped and that still runs keeps the
    /// row, also when all that stays is kept on purpose.
    package static func evaluate(
        result: SessionCleanupPlan?,
        title: String,
        runError: String?
    ) -> Self {
        if let result {
            let couldNot = result.items.filter { group($0) == .couldNot }
            if !couldNot.isEmpty { return .notFullyCleaned(itemsMark(couldNot, stopped: result.stopped)) }
            if let running = stillRunningText(result.stopped) {
                return .notFullyCleaned(NotFullyCleanedMark(text: "Not fully cleaned: \(running)", heldByProcess: true))
            }
        }
        if let runError { return .notFullyCleaned(runMark(runError)) }
        guard let result else { return .notFullyCleaned(runMark("it printed no result")) }
        return .clean(SessionCleanupNotice.single(title: title, result: result))
    }

    /// "Not fully cleaned: 1 worktree — a process is running in it.", or,
    /// when a process holds an item and a stopped one is still running,
    /// "… — zsh (pid 5410) did not stop."
    private static func itemsMark(_ items: [SessionCleanupItem], stopped: [StoppedProcess]) -> NotFullyCleanedMark {
        let counts = SessionCleanupPresentation.countText(items)
            ?? (items.count == 1 ? "1 item" : "\(items.count) items")
        let held = items.contains { $0.reason == .known(.processRunning) || $0.reason == .known(.processUnknown) }
        if held, let running = stillRunningText(stopped) {
            return NotFullyCleanedMark(text: "Not fully cleaned: \(counts) — \(running)", heldByProcess: true)
        }
        var seen: Set<String> = []
        let reasons = items.compactMap { item -> String? in
            let phrase = item.reason.map(SessionCleanupPresentation.reasonText) ?? "could not be removed"
            return seen.insert(phrase).inserted ? phrase : nil
        }
        return NotFullyCleanedMark(
            text: "Not fully cleaned: \(counts) — \(reasons.joined(separator: ", ")).", heldByProcess: held
        )
    }

    /// "zsh (pid 5410) and 2 more did not stop."; nil when none still runs.
    private static func stillRunningText(_ stopped: [StoppedProcess]) -> String? {
        let running = stopped.filter(\.isStillRunning)
        guard let first = running.first else { return nil }
        let more = running.count > 1 ? " and \(running.count - 1) more" : ""
        return "\(first.name) (pid \(first.pid))\(more) did not stop."
    }

    /// The mark of a row whose cleanup ended clean but whose DELETE then
    /// failed: "Not fully cleaned: the session could not be deleted —
    /// database is locked."
    package static func deleteFailedMark(_ error: String) -> NotFullyCleanedMark {
        NotFullyCleanedMark(text: "Not fully cleaned: the session could not be deleted — \(sentence(error)).")
    }

    /// The mark of a row whose cleanup was not started since its delete mark
    /// could not be read.
    package static func unreadableMark(_ error: String) -> NotFullyCleanedMark {
        NotFullyCleanedMark(text: "Not fully cleaned: the session could not be read — \(sentence(error)).")
    }

    /// The mark of a row whose holding processes could not be listed.
    package static let listingFailedMark = NotFullyCleanedMark(text: "Not fully cleaned: could not list the processes")

    /// `text` trimmed, without trailing full stops.
    private static func sentence(_ text: String) -> String {
        var text = text.trimmingCharacters(in: .whitespacesAndNewlines)
        while text.hasSuffix(".") { text.removeLast() }
        return text
    }

    /// "Not fully cleaned: the cleanup could not run — watchtower exited
    /// with code 1."
    private static func runMark(_ runError: String) -> NotFullyCleanedMark {
        if runError == timeoutRunError { return NotFullyCleanedMark(text: "Not fully cleaned: \(timeoutRunError).") }
        return NotFullyCleanedMark(text: "Not fully cleaned: the cleanup could not run — \(sentence(runError)).")
    }
}

/// The notice on the Undo bar's place after a clean background cleanup:
/// "Cleaned up “T”: removed 3 worktrees and 12 branches (~2.1 GB)." Built
/// in two parts: `lead` ("Cleaned up", or "Cleaned up 4 sessions" when
/// joined) is the view's emphasis, `rest` the remainder. `note` is a second
/// line when Claude Code's subagent records could not be read (spec §2a):
/// "Could not read the subagent records of “T” — check the Clean Up
/// screen."
package struct SessionCleanupNotice: Equatable, Sendable {
    package let lead: String
    package let rest: String
    package let note: String?

    package var text: String { lead + rest + (note.map { "\n" + $0 } ?? "") }

    package init(lead: String, rest: String, note: String? = nil) {
        self.lead = lead
        self.rest = rest
        self.note = note
    }

    /// One session's notice; nil when nothing was removed or kept on
    /// purpose and the subagent records were read.
    package static func single(title: String, result: SessionCleanupPlan) -> Self? {
        make(lead: "Cleaned up", subject: " “\(title)”", notices: [(title, result)])
    }

    /// Several deletes in a row as one notice: "Cleaned up 4 sessions:
    /// removed …"; one entry reads as `single`. Nil when nothing was removed
    /// or kept on purpose and every session's subagent records were read.
    package static func joined(_ notices: [(title: String, result: SessionCleanupPlan)]) -> Self? {
        guard notices.count != 1 else { return single(title: notices[0].title, result: notices[0].result) }
        return make(lead: "Cleaned up \(notices.count) sessions", subject: "", notices: notices)
    }

    private static func make(
        lead: String,
        subject: String,
        notices: [(title: String, result: SessionCleanupPlan)]
    ) -> Self? {
        let results = notices.map(\.result)
        let unread = notices.filter(\.result.subagentRecordsUnreadable).map { "“\($0.title)”" }
        let note = unread.isEmpty
            ? nil : "Could not read the subagent records of \(listText(unread)) — check the Clean Up screen."
        let items = results.flatMap(\.items)
        let removed = items.filter { SessionAutoCleanupOutcome.group($0) == .removed }
        let parts = SessionCleanupPresentation.countParts(removed)
        let kept = items.filter { SessionAutoCleanupOutcome.group($0) == .keptOnPurpose }
        let keptText = SessionCleanupPresentation.keptText(kept)
        guard !parts.isEmpty else {
            // Nothing removed: the notice still names what was kept, and
            // still shows the note.
            if let keptText { return Self(lead: lead, rest: "\(subject): kept \(keptText).", note: note) }
            return note.map { Self(lead: lead, rest: "\(subject).", note: $0) }
        }
        let bytes = results.reduce(Int64(0)) { $0 + $1.removedBytes }
        var rest = "\(subject): removed \(listText(parts))"
        if bytes > 0 { rest += " (~\(SessionCleanupPresentation.byteText(bytes)))" }
        rest += "."
        if let keptText { rest += " Kept \(keptText)." }
        return Self(lead: lead, rest: rest, note: note)
    }

    /// "a", "a and b", "a, b and c".
    private static func listText(_ parts: [String]) -> String {
        guard parts.count > 1 else { return parts.first ?? "" }
        return parts.dropLast().joined(separator: ", ") + " and " + (parts.last ?? "")
    }
}
