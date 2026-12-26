import Foundation

/// The copy of **Stop and Clean Up…** (spec
/// 2026-12-22-stop-and-clean-up-design, "Whose process it is" and "Rows"):
/// the Not fully cleaned row's button and the confirmation sheet's title,
/// message and process rows.
package enum SessionStopPresentation {
    /// The row's button, its ⋯ and context menu entry.
    package static let rowButton = "Stop and Clean Up…"
    package static let rowButtonHelp = "Show what runs in its worktrees, stop it, then clean up"
    /// The sheet's destructive button.
    package static let confirm = "Stop and Clean Up"

    private static let unknownOwner = "Will not stop: could not tell whose it is"

    /// `count`: the processes that get a signal.
    package static func title(count: Int, session: String) -> String {
        guard count > 0 else { return "Nothing to stop for “\(session)”" }
        return "Stop \(count) process\(count == 1 ? "" : "es") and clean up “\(session)”?"
    }

    package static func message(count: Int) -> String {
        guard count > 0 else { return "Its worktrees stay while these processes run." }
        let subject = count == 1 ? "It runs" : "They run"
        return "\(subject) in its worktrees. Uncommitted and unpushed work stays."
    }

    /// Whose process a stoppable row is; a refused one says `refusal`
    /// instead. `finished N days ago` counts whole days up to `now`.
    package static func owner(_ holder: SessionHolder, now: Date) -> String {
        if holder.leftover { return "Could not tell whose it is: it has no running parent" }
        guard holder.sessionID != 0 else { return "Not a Watchtower session" }
        guard !holder.sessionTitle.isEmpty else { return "A deleted Watchtower session" }
        let name = "Session “\(holder.sessionTitle)”"
        guard let finishedAt = holder.finishedAt else { return name }
        let days = max(0, Int(now.timeIntervalSince(finishedAt) / 86_400))
        if days == 0 { return name + ", finished today" }
        return name + ", finished \(days) day\(days == 1 ? "" : "s") ago"
    }

    /// The programs the process started, those outside the worktree too.
    package static func programs(_ holder: SessionHolder) -> String? {
        let names = holder.programs.map(\.name)
        guard !names.isEmpty else { return nil }
        let noun = names.count == 1 ? "program" : "programs"
        return "and \(names.count) \(noun) it started: \(names.joined(separator: ", "))"
    }

    /// The catch that keeps the worktree even after the stop.
    package static func stays(_ holder: SessionHolder) -> String? {
        holder.worktreeStays.map { "Its worktree will stay: \(SessionCleanupPresentation.reasonText($0))" }
    }

    /// Why the process is left alone; nil for a stoppable one.
    package static func refusal(_ holder: SessionHolder) -> String? {
        guard !holder.stoppable else { return nil }
        switch holder.refusal {
        case .sessionUnfinished:
            // The named session may be a descendant's, not the process's own.
            let name = holder.sessionTitle.isEmpty
                ? "session \(holder.sessionID)" : "session “\(holder.sessionTitle)”"
            return "Will not stop: \(name) is not finished"
        case .otherWorkspace: return "Will not stop: it belongs to another Watchtower workspace"
        case .otherUser: return "Will not stop: it runs as another user"
        case .unknownFolder: return "Will not stop: could not see its folder"
        case .watchtower: return "Will not stop: it is part of Watchtower"
        case .worktreeKept: return "Will not stop: \(holder.keptBy) keeps this worktree"
        case .unknownOwner, .unknown, nil: return unknownOwner
        }
    }

    /// The process's folder from its worktree's name down, as the worktrees
    /// are listed: "session-7/web". A folder outside the worktree reads in
    /// full.
    package static func folder(_ holder: SessionHolder) -> String {
        guard !holder.folder.isEmpty else { return "unknown folder" }
        let tree = holder.worktree
        guard !tree.isEmpty, holder.folder == tree || holder.folder.hasPrefix(tree + "/") else {
            return holder.folder
        }
        return (tree as NSString).lastPathComponent + holder.folder.dropFirst(tree.count)
    }
}
