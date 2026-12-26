import Foundation

/// What `watchtower workbench cleanup --session N --processes --json` prints
/// (Go's `sessioncleanup.HolderList`, spec 2026-12-22-stop-and-clean-up).
/// Output without `processes` does not decode: it is not an empty list.
package struct SessionHolderList: Decodable, Equatable, Sendable {
    package let processes: [SessionHolder]

    package init(processes: [SessionHolder]) {
        self.processes = processes
    }
}

/// One process that holds a worktree of the session (Go's
/// `sessioncleanup.Holder`). `key` is required; any other absent field takes
/// its zero value, so a row that does not say it is stoppable is not. A
/// `Program` needs all three of its fields: a list with a partial one does
/// not decode.
package struct SessionHolder: Decodable, Equatable, Sendable, Identifiable {
    /// A process the holder started, listed on its row.
    package struct Program: Decodable, Equatable, Sendable {
        /// "" for a program outside the worktree: nothing to stop there.
        package let key: String
        package let pid: Int
        package let name: String

        package init(key: String, pid: Int, name: String) {
            self.key = key
            self.pid = pid
            self.name = name
        }
    }

    /// Why a holder may not be stopped.
    package enum Refusal: Equatable, Sendable {
        case sessionUnfinished, unknownOwner, otherWorkspace, otherUser, unknownFolder, watchtower, worktreeKept
        case unknown(String)

        package init(code: String) {
            switch code {
            case "session_unfinished": self = .sessionUnfinished
            case "unknown_owner": self = .unknownOwner
            case "other_workspace": self = .otherWorkspace
            case "other_user": self = .otherUser
            case "unknown_folder": self = .unknownFolder
            case "watchtower": self = .watchtower
            case "worktree_kept": self = .worktreeKept
            default: self = .unknown(code)
            }
        }
    }

    package let key: String
    package let pid: Int
    package let name: String
    package let worktree: String
    package let folder: String
    /// The catch that keeps the worktree even after the stop; nil = none.
    package let worktreeStays: SessionCleanupReason?
    /// 0 when the process is no Watchtower session's.
    package let sessionID: Int64
    /// "" for a deleted session.
    package let sessionTitle: String
    package let finishedAt: Date?
    package let stoppable: Bool
    /// Its owner is hidden by macOS.
    package let leftover: Bool
    package let refusal: Refusal?
    /// With `.worktreeKept`: the holder or session that keeps the worktree.
    package let keptBy: String
    package let programs: [Program]

    package var id: String { key }

    /// The keys a confirmation of this row stops: its own and its keyed
    /// programs'; none when the row is not stoppable.
    package var stopKeys: [String] {
        guard stoppable else { return [] }
        return ([key] + programs.map(\.key)).filter { !$0.isEmpty }
    }

    package init(
        key: String,
        pid: Int,
        name: String,
        worktree: String = "",
        folder: String = "",
        worktreeStays: SessionCleanupReason? = nil,
        sessionID: Int64 = 0,
        sessionTitle: String = "",
        finishedAt: Date? = nil,
        stoppable: Bool = false,
        leftover: Bool = false,
        refusal: Refusal? = nil,
        keptBy: String = "",
        programs: [Program] = []
    ) {
        self.key = key
        self.pid = pid
        self.name = name
        self.worktree = worktree
        self.folder = folder
        self.worktreeStays = worktreeStays
        self.sessionID = sessionID
        self.sessionTitle = sessionTitle
        self.finishedAt = finishedAt
        self.stoppable = stoppable
        self.leftover = leftover
        self.refusal = refusal
        self.keptBy = keptBy
        self.programs = programs
    }

    package enum CodingKeys: String, CodingKey {
        case key, pid, name, worktree, folder, stoppable, leftover, refusal, programs
        case worktreeStays = "worktree_stays"
        case sessionID = "session_id"
        case sessionTitle = "session_title"
        case finishedAt = "finished_at"
        case keptBy = "kept_by"
    }

    package init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        key = try c.decode(String.self, forKey: .key)
        pid = try c.decodeIfPresent(Int.self, forKey: .pid) ?? 0
        name = try c.decodeIfPresent(String.self, forKey: .name) ?? ""
        worktree = try c.decodeIfPresent(String.self, forKey: .worktree) ?? ""
        folder = try c.decodeIfPresent(String.self, forKey: .folder) ?? ""
        let stays = try c.decodeIfPresent(String.self, forKey: .worktreeStays) ?? ""
        worktreeStays = stays.isEmpty ? nil : SessionCleanupReason(code: stays)
        sessionID = try c.decodeIfPresent(Int64.self, forKey: .sessionID) ?? 0
        sessionTitle = try c.decodeIfPresent(String.self, forKey: .sessionTitle) ?? ""
        let finished = try c.decodeIfPresent(String.self, forKey: .finishedAt) ?? ""
        finishedAt = TimeFormatting.parseISO(finished)
        stoppable = try c.decodeIfPresent(Bool.self, forKey: .stoppable) ?? false
        leftover = try c.decodeIfPresent(Bool.self, forKey: .leftover) ?? false
        let code = try c.decodeIfPresent(String.self, forKey: .refusal) ?? ""
        refusal = code.isEmpty ? nil : Refusal(code: code)
        keptBy = try c.decodeIfPresent(String.self, forKey: .keptBy) ?? ""
        programs = try c.decodeIfPresent([Program].self, forKey: .programs) ?? []
    }
}

/// What an apply did to one confirmed process (Go's
/// `sessioncleanup.StoppedProcess`, the result's `stopped` list).
package struct StoppedProcess: Decodable, Equatable, Sendable {
    package let key: String
    package let pid: Int
    package let name: String
    /// `exited`, `survived`, `refused` or `failed`.
    package let outcome: String
    package let error: String

    package init(key: String, pid: Int, name: String, outcome: String, error: String = "") {
        self.key = key
        self.pid = pid
        self.name = name
        self.outcome = outcome
        self.error = error
    }

    /// It is still running: its signal failed or did not end it.
    package var isStillRunning: Bool { outcome == "survived" || outcome == "failed" }

    package enum CodingKeys: String, CodingKey {
        case key, pid, name, outcome, error
    }

    package init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        key = try c.decodeIfPresent(String.self, forKey: .key) ?? ""
        pid = try c.decodeIfPresent(Int.self, forKey: .pid) ?? 0
        name = try c.decodeIfPresent(String.self, forKey: .name) ?? ""
        outcome = try c.decodeIfPresent(String.self, forKey: .outcome) ?? ""
        error = try c.decodeIfPresent(String.self, forKey: .error) ?? ""
    }
}
