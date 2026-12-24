import Foundation

/// What `watchtower workbench cleanup --json` prints (Go's
/// `sessioncleanup.Result`, spec 2026-10-12-session-cleanup-design §4.1):
/// a plan (`mode: "plan"`) or an apply's result (`mode: "apply"`). The same
/// JSON is stored in `terminal_sessions.cleanup_result`. Decoding is
/// tolerant: a missing field takes its zero value (a missing `*_known` is
/// false: an absent measurement is not a known size), and an unknown kind,
/// action or reason decodes to its `.unknown(raw)` case rather than failing
/// the whole plan — a newer CLI never blanks the Desktop's sheet.
/// The memberwise initialisers take the same zero values, so a value built
/// in code reads as the same JSON with those fields left out.
package struct SessionCleanupPlan: Decodable, Equatable, Sendable {
    package var sessionID: Int64
    package var workbenchID: Int64
    /// "plan" or "apply".
    package var mode: String
    package var sweep: Bool
    package var items: [SessionCleanupItem]
    package var defaultBranch: String
    package var removedBytes: Int64
    /// False when a removed worktree was not measured: `removedBytes` is
    /// then a lower bound.
    package var removedBytesKnown: Bool
    /// Go's English summary line (`sessioncleanup.Summarize`).
    package var summary: String
    package var resultSaved: Bool
    package var resultError: String
    /// What the plan could not read but did not fail on (Go's
    /// `Plan.Notes`, auto cleanup spec 2026-11-10 §2a); absent = none.
    package var notes: [String]
    /// What an apply with confirmed processes did to each (Go's
    /// `Result.Stopped`); absent = none.
    package var stopped: [StoppedProcess]

    /// Go's `sessioncleanup.NoteSubagentRecordsUnreadable`.
    package static let subagentRecordsUnreadableNote = "subagent_records_unreadable"

    /// Claude Code's subagent records no longer said what the session's
    /// subagents made: nothing was adopted from them.
    package var subagentRecordsUnreadable: Bool { notes.contains(Self.subagentRecordsUnreadableNote) }

    package init(
        sessionID: Int64 = 0,
        workbenchID: Int64 = 0,
        mode: String = "",
        sweep: Bool = false,
        items: [SessionCleanupItem] = [],
        defaultBranch: String = "",
        removedBytes: Int64 = 0,
        removedBytesKnown: Bool = false,
        summary: String = "",
        resultSaved: Bool = false,
        resultError: String = "",
        notes: [String] = [],
        stopped: [StoppedProcess] = []
    ) {
        self.sessionID = sessionID
        self.workbenchID = workbenchID
        self.mode = mode
        self.sweep = sweep
        self.items = items
        self.defaultBranch = defaultBranch
        self.removedBytes = removedBytes
        self.removedBytesKnown = removedBytesKnown
        self.summary = summary
        self.resultSaved = resultSaved
        self.resultError = resultError
        self.notes = notes
        self.stopped = stopped
    }

    package enum CodingKeys: String, CodingKey {
        case mode, sweep, items, summary, notes, stopped
        case sessionID = "session_id"
        case workbenchID = "workbench_id"
        case defaultBranch = "default_branch"
        case removedBytes = "removed_bytes"
        case removedBytesKnown = "removed_bytes_known"
        case resultSaved = "result_saved"
        case resultError = "result_error"
    }

    package init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        sessionID = try c.decodeIfPresent(Int64.self, forKey: .sessionID) ?? 0
        workbenchID = try c.decodeIfPresent(Int64.self, forKey: .workbenchID) ?? 0
        mode = try c.decodeIfPresent(String.self, forKey: .mode) ?? ""
        sweep = try c.decodeIfPresent(Bool.self, forKey: .sweep) ?? false
        items = try c.decodeIfPresent([SessionCleanupItem].self, forKey: .items) ?? []
        defaultBranch = try c.decodeIfPresent(String.self, forKey: .defaultBranch) ?? ""
        removedBytes = try c.decodeIfPresent(Int64.self, forKey: .removedBytes) ?? 0
        removedBytesKnown = try c.decodeIfPresent(Bool.self, forKey: .removedBytesKnown) ?? false
        summary = try c.decodeIfPresent(String.self, forKey: .summary) ?? ""
        resultSaved = try c.decodeIfPresent(Bool.self, forKey: .resultSaved) ?? false
        resultError = try c.decodeIfPresent(String.self, forKey: .resultError) ?? ""
        notes = try c.decodeIfPresent([String].self, forKey: .notes) ?? []
        stopped = try c.decodeIfPresent([StoppedProcess].self, forKey: .stopped) ?? []
    }

    /// The keys of the items the plan would remove — what an apply of this
    /// plan names with `--item`.
    package var removableKeys: [String] {
        items.filter(\.isPendingRemoval).map(\.key)
    }

    /// `removableKeys` of a kind this build knows: what the app offers to
    /// remove (an unknown kind is shown, never offered).
    package var knownRemovableKeys: [String] {
        items.filter { $0.isPendingRemoval && $0.kind.isKnown }.map(\.key)
    }

    /// The items among `ticked` an apply of this plan may name: pending
    /// removals of a known kind, in plan order. A kept item, an unknown
    /// kind or a stray key never goes, whatever the ticks say.
    package func removableItems(among ticked: Set<String>) -> [SessionCleanupItem] {
        let removable = Set(knownRemovableKeys)
        return items.filter { ticked.contains($0.key) && removable.contains($0.key) }
    }
}

/// One thing a plan would remove or keeps, with why (Go's
/// `sessioncleanup.Item`).
package struct SessionCleanupItem: Decodable, Equatable, Identifiable, Sendable {
    package enum Kind: Equatable, Hashable, Sendable {
        /// `leftover`: an entry under `.claude/worktrees/` git does not
        /// list (spec 2026-11-28-cleanup-orphans-and-followups §1).
        case worktree, branch, process, lsreg, leftover
        case unknown(String)

        package init(raw: String) {
            switch raw {
            case "worktree": self = .worktree
            case "branch": self = .branch
            case "process": self = .process
            case "lsreg": self = .lsreg
            case "leftover": self = .leftover
            default: self = .unknown(raw)
            }
        }
    }

    package enum Action: Equatable, Hashable, Sendable {
        case remove, keep
        case unknown(String)

        package init(raw: String) {
            switch raw {
            case "remove": self = .remove
            case "keep": self = .keep
            default: self = .unknown(raw)
            }
        }
    }

    /// The opaque key an apply names with `--item`.
    package var key: String
    package var kind: Kind
    /// A worktree's path, a branch's name, a process's name, a bundle path.
    package var name: String
    package var branch: String
    package var bytes: Int64
    package var bytesKnown: Bool
    package var action: Action
    /// Nil when the item has none (a removable item).
    package var reason: SessionCleanupReason?
    /// A catch's detail; a leftover's `dir`, `file`, `link`,
    /// `former_worktree` or `interrupted_removal`.
    package var detail: String
    /// Removed by an apply.
    package var done: Bool
    package var error: String
    /// Sweep only: whose the item probably is.
    package var owner: SessionCleanupOwner?
    /// Who made the worktree (a branch has none).
    package var origin: SessionCleanupOrigin
    /// The newest commit's time; nil when unknown.
    package var lastCommitAt: Date?
    /// Merged into the default branch.
    package var merged: Bool
    /// The root of the worktree a bundle's LaunchServices entry or an
    /// orphan process belongs to; "" when it has none (a stale entry).
    package var worktree: String
    /// A worktree's branch as its branch item's key (`branch_key`, #2003):
    /// `branch:<name>`, or `branch:<folder>:<name>` in a sweep of a bench
    /// of several folders. "" without one (a detached worktree, an older CLI).
    package var branchKey: String
    /// A leftover's newest change (`modified_at`); nil when unknown.
    package var modifiedAt: Date?
    /// The row is an apply's result laid over the plan row the owner saw
    /// (`settled(over:)`); never decoded. A leftover kept by the apply's
    /// re-check reads "changed since the check" only then — a plan-time
    /// `check_failed` stays "could not be checked".
    package var settledByApply = false
    /// A leftover the apply's re-check kept (`check_failed` on the result
    /// row): Go's words for why ("replaced since the check"), from the
    /// result's `detail` before `settled(over:)` puts the plan row's tag
    /// there; "" when the result carried none. Never decoded.
    package var recheckWords = ""

    package var id: String { key }

    /// A leftover's absolute path, from its key
    /// (`leftover:<device>:<inode>:<path>`); "" for any other kind or shape.
    package var leftoverPath: String {
        guard kind == .leftover, key.hasPrefix("leftover:") else { return "" }
        let parts = key.dropFirst("leftover:".count).split(separator: ":", maxSplits: 2, omittingEmptySubsequences: false)
        return parts.count == 3 ? String(parts[2]) : ""
    }

    /// The path components of the checkout (repository main checkout) a
    /// leftover lies in — everything before the fixed
    /// `/.claude/worktrees/<entry>` suffix, read from the end (the entry
    /// itself may be named `.claude` or `worktrees`); empty when the key
    /// has none.
    package var leftoverCheckout: [String] {
        let components = leftoverPath.split(separator: "/").map(String.init)
        let at = components.count - 3
        guard at > 0, components[at] == ".claude", components[at + 1] == "worktrees" else { return [] }
        return Array(components[..<at])
    }

    /// The checkout's folder name ("" when the key has none).
    package var leftoverFolder: String { leftoverCheckout.last ?? "" }

    /// The key of the branch item this worktree goes with: `branchKey`, or
    /// from a CLI without it the one-folder key `branch:<branch>`. Never
    /// a match by name: a same-named branch of another folder has another key.
    package var pairedBranchKey: String? {
        guard kind == .worktree else { return nil }
        if !branchKey.isEmpty { return branchKey }
        return branch.isEmpty ? nil : "branch:" + branch
    }

    /// A worktree item's root, from its key (`name` is only the folder's
    /// base name); "" for any other kind. What `worktree` names.
    package var worktreeRoot: String {
        guard kind == .worktree, key.hasPrefix(Self.worktreeKeyPrefix) else { return "" }
        return String(key.dropFirst(Self.worktreeKeyPrefix.count))
    }

    private static let worktreeKeyPrefix = "worktree:"

    /// An apply's result row over the row the owner saw (`plan`, same key).
    /// A row Go names by its key (`not_in_plan`: the apply's evaluation
    /// does not list it) keeps the plan row's name. A leftover's result
    /// also keeps the plan row's tag, change time and (when the result has
    /// none) size: on a result row Go's `detail` carries the re-check's
    /// words ("replaced since the check"), and a kept leftover is not
    /// measured again; it is marked `settledByApply`, and a re-check's
    /// `check_failed` words stay in `recheckWords`.
    package func settled(over plan: Self) -> Self {
        var item = self
        if name.isEmpty || name == key { item.name = plan.name }
        guard kind == .leftover, plan.kind == .leftover else { return item }
        item.settledByApply = true
        if reason == .known(.checkFailed), !Self.leftoverTags.contains(detail) {
            item.recheckWords = detail.trimmingCharacters(in: .whitespacesAndNewlines)
        }
        item.detail = plan.detail
        item.modifiedAt = modifiedAt ?? plan.modifiedAt
        if !bytesKnown, plan.bytesKnown {
            item.bytes = plan.bytes
            item.bytesKnown = true
        }
        return item
    }

    /// A leftover plan row's tags (`detail`): never a re-check's words.
    private static let leftoverTags: Set<String> = ["dir", "file", "link", "former_worktree", "interrupted_removal"]

    /// Parses `last_commit_at` and `modified_at`; shared formatters, not
    /// one per item. Go's RFC 3339 may carry fractional seconds.
    private static let stampFormatter = ISO8601DateFormatter()
    private static let fractionalStampFormatter: ISO8601DateFormatter = {
        let formatter = ISO8601DateFormatter()
        formatter.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        return formatter
    }()

    private static func stamp(_ text: String) -> Date? {
        guard !text.isEmpty else { return nil }
        return stampFormatter.date(from: text) ?? fractionalStampFormatter.date(from: text)
    }

    /// Still to remove: planned for removal, neither done nor failed, and
    /// with a key an apply can name (an item without one fails closed).
    package var isPendingRemoval: Bool { action == .remove && !done && error.isEmpty && !key.isEmpty }

    package init(
        key: String,
        kind: Kind,
        name: String = "",
        branch: String = "",
        bytes: Int64 = 0,
        bytesKnown: Bool = false,
        action: Action,
        reason: SessionCleanupReason? = nil,
        detail: String = "",
        done: Bool = false,
        error: String = "",
        owner: SessionCleanupOwner? = nil,
        origin: SessionCleanupOrigin = .none,
        lastCommitAt: Date? = nil,
        merged: Bool = false,
        worktree: String = "",
        branchKey: String = "",
        modifiedAt: Date? = nil
    ) {
        self.key = key
        self.kind = kind
        self.name = name
        self.branch = branch
        self.bytes = bytes
        self.bytesKnown = bytesKnown
        self.action = action
        self.reason = reason
        self.detail = detail
        self.done = done
        self.error = error
        self.owner = owner
        self.origin = origin
        self.lastCommitAt = lastCommitAt
        self.merged = merged
        self.worktree = worktree
        self.branchKey = branchKey
        self.modifiedAt = modifiedAt
    }

    package enum CodingKeys: String, CodingKey {
        case key, kind, name, branch, bytes, action, reason, detail, done, error, owner
        case origin, merged, worktree
        case branchKey = "branch_key"
        case lastCommitAt = "last_commit_at"
        case modifiedAt = "modified_at"
        case bytesKnown = "bytes_known"
    }

    package init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        key = try c.decodeIfPresent(String.self, forKey: .key) ?? ""
        kind = Kind(raw: try c.decodeIfPresent(String.self, forKey: .kind) ?? "")
        name = try c.decodeIfPresent(String.self, forKey: .name) ?? ""
        branch = try c.decodeIfPresent(String.self, forKey: .branch) ?? ""
        bytes = try c.decodeIfPresent(Int64.self, forKey: .bytes) ?? 0
        bytesKnown = try c.decodeIfPresent(Bool.self, forKey: .bytesKnown) ?? false
        action = Action(raw: try c.decodeIfPresent(String.self, forKey: .action) ?? "")
        let code = try c.decodeIfPresent(String.self, forKey: .reason) ?? ""
        reason = code.isEmpty ? nil : SessionCleanupReason(code: code)
        detail = try c.decodeIfPresent(String.self, forKey: .detail) ?? ""
        done = try c.decodeIfPresent(Bool.self, forKey: .done) ?? false
        error = try c.decodeIfPresent(String.self, forKey: .error) ?? ""
        owner = try c.decodeIfPresent(SessionCleanupOwner.self, forKey: .owner)
        origin = SessionCleanupOrigin(rawValue: try c.decodeIfPresent(String.self, forKey: .origin) ?? "") ?? .none
        let stamp = try c.decodeIfPresent(String.self, forKey: .lastCommitAt) ?? ""
        lastCommitAt = Self.stamp(stamp)
        merged = try c.decodeIfPresent(Bool.self, forKey: .merged) ?? false
        worktree = try c.decodeIfPresent(String.self, forKey: .worktree) ?? ""
        branchKey = try c.decodeIfPresent(String.self, forKey: .branchKey) ?? ""
        modifiedAt = Self.stamp(try c.decodeIfPresent(String.self, forKey: .modifiedAt) ?? "")
    }
}

/// Who made a worktree, as Go's origin classifier names it. An absent or
/// unknown value is `.none`.
package enum SessionCleanupOrigin: String, Equatable, Hashable, Sendable {
    case session, subagent, placed, manual, spare
    case none = ""
}

/// Why an item is kept (or what an apply did instead), as Go's
/// `sessioncleanup.Reason*` codes. A code this build does not know is
/// `.unknown(code)`, shown as the code in words.
package enum SessionCleanupReason: Equatable, Hashable, Sendable {
    case known(Code)
    case unknown(String)

    /// Every reason code Go's `internal/sessioncleanup` emits.
    package enum Code: String, CaseIterable, Sendable {
        // Catches (catches.go).
        case mainFolder = "main_folder"
        case workbenchFolder = "workbench_folder"
        case locked
        case uncommittedChanges = "uncommitted_changes"
        case ignoredFiles = "ignored_files"
        case processRunning = "process_running"
        case processUnknown = "process_unknown"
        case sessionInIt = "session_in_it"
        case youAreInIt = "you_are_in_it"
        case unpushedCommits = "unpushed_commits"
        case operationInProgress = "operation_in_progress"
        case defaultBranch = "default_branch"
        case defaultBranchUnknown = "default_branch_unknown"
        case checkedOut = "checked_out"
        case claudeHome = "claude_home"
        case notAWorktree = "not_a_worktree"
        case notABranch = "not_a_branch"
        case sessionRecent = "session_recent"
        case checkFailed = "check_failed"
        case containsWorktree = "contains_worktree"
        // The workbench's cleanup mode (plan.go, #2987).
        case cleanupSetting = "cleanup_setting"
        // Ownership (ownership.go).
        case notThisSession = "not_this_session"
        case existedBeforeSession = "existed_before_session"
        case createdUnknown = "created_unknown"
        // Apply (apply.go).
        case gitRefused = "git_refused"
        case moved
        case notSelected = "not_selected"
        case notInPlan = "not_in_plan"
        case notAttempted = "not_attempted"
        case worktreeKept = "worktree_kept"
        case bundleExists = "bundle_exists"
        case bundleUnreadable = "bundle_unreadable"
        // Leftovers (leftovers.go): the owner's sweep only.
        case leftover
        case leftoverSymlink = "leftover_symlink"
        case leftoverGitData = "leftover_git_data"
        case leftoverRecent = "leftover_recent"
        case leftoverSpecial = "leftover_special"
    }

    package init(code: String) {
        self = Code(rawValue: code).map(Self.known) ?? .unknown(code)
    }

    /// The wire code.
    package var code: String {
        switch self {
        case let .known(known): known.rawValue
        case let .unknown(raw): raw
        }
    }
}

/// The sweep's guess at whose an item is (Go's `sessioncleanup.OwnerHint`):
/// the session that recorded it, or unknown (a pre-feature or deleted
/// session).
package struct SessionCleanupOwner: Decodable, Equatable, Sendable {
    /// Nil when unknown.
    package var sessionID: Int64?
    package var title: String
    /// RFC 3339; "" when unknown.
    package var lastActive: String
    package var isUnknown: Bool

    package init(sessionID: Int64? = nil, title: String = "", lastActive: String = "", isUnknown: Bool = false) {
        self.sessionID = sessionID
        self.title = title
        self.lastActive = lastActive
        self.isUnknown = isUnknown
    }

    package enum CodingKeys: String, CodingKey {
        case title
        case sessionID = "session_id"
        case lastActive = "last_active"
        case isUnknown = "unknown"
    }

    package init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        let id = try c.decodeIfPresent(Int64.self, forKey: .sessionID) ?? 0
        sessionID = id > 0 ? id : nil
        title = try c.decodeIfPresent(String.self, forKey: .title) ?? ""
        lastActive = try c.decodeIfPresent(String.self, forKey: .lastActive) ?? ""
        isUnknown = try c.decodeIfPresent(Bool.self, forKey: .isUnknown) ?? false
    }
}

/// A session's stored cleanup outcome (migration 00111):
/// `terminal_sessions.cleanup_result` — the apply's JSON, decoded tolerantly
/// — and `cleanup_at`. Read by `TerminalSessionQueries.fetchCleanupRecord`,
/// kept out of `TerminalSession` as Go keeps the columns out of
/// `GetTerminalSession`.
package struct SessionCleanupRecord: Equatable, Sendable {
    /// Nil when the stored JSON does not decode as a result.
    package var result: SessionCleanupPlan?
    /// The stamp Go wrote with the result; "" when none.
    package var at: String

    package init(result: SessionCleanupPlan?, at: String) {
        self.result = result
        self.at = at
    }
}

extension SessionCleanupItem.Kind {
    /// A kind this build knows (not `.unknown`).
    package var isKnown: Bool {
        if case .unknown = self { return false }
        return true
    }

    /// A kind the plan measures (`sized` events): worktrees and leftovers.
    package var isSized: Bool { self == .worktree || self == .leftover }
}
