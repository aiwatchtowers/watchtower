import Foundation

/// What a workbench's automatic cleanup does to a finished session's
/// worktree (#2987). The raw value is the wire value of
/// `watchtower workbench worktree-cleanup --json`; `flag` is the spelling the
/// `--mode` flag takes.
package enum WorktreeCleanupMode: String, CaseIterable, Sendable {
    case removeMerged = "remove_merged"
    case cachesOnly = "caches_only"
    case leave

    package var flag: String {
        switch self {
        case .removeMerged: "remove-merged"
        case .cachesOnly: "caches-only"
        case .leave: "leave"
        }
    }

    package var title: String {
        switch self {
        case .removeMerged: "Remove merged, drop caches"
        case .cachesOnly: "Drop caches only"
        case .leave: "Leave everything"
        }
    }

    /// The captions of spec §8.2 (they differ from the approved mockup).
    package var caption: String {
        switch self {
        case .removeMerged:
            "Merged or pushed work: the worktree goes. Otherwise its caches go when the session ends, "
                + "or after 3 idle days for a locked worktree or one with no session."
        case .cachesOnly: "Worktrees stay; their caches go when the session ends."
        case .leave: "Nothing is removed automatically. Delete and Clean Up… still work."
        }
    }
}

/// One cache folder row of `watchtower workbench worktree-cleanup --json`:
/// a `detected` kind (switched off, never removed) or an `added` folder.
package struct WorktreeCacheFolder: Codable, Equatable, Identifiable, Sendable {
    /// The canonical name; what `--off` and `--on` take for a detected row.
    package let path: String
    package let source: String
    package let label: String
    package let marker: String
    package let byContent: Bool
    package let enabled: Bool
    package let addedBy: String
    package let session: String
    package let addedAt: String
    package let detected: Bool

    package var id: String { source + ":" + path }
    package var isDetected: Bool { source == "detected" }

    package init(
        path: String,
        source: String,
        label: String = "",
        marker: String = "",
        byContent: Bool = false,
        enabled: Bool = true,
        addedBy: String = "",
        session: String = "",
        addedAt: String = "",
        detected: Bool = false
    ) {
        self.path = path
        self.source = source
        self.label = label
        self.marker = marker
        self.byContent = byContent
        self.enabled = enabled
        self.addedBy = addedBy
        self.session = session
        self.addedAt = addedAt
        self.detected = detected
    }

    enum CodingKeys: String, CodingKey {
        case path, source, label, marker, enabled, session, detected
        case byContent = "by_content"
        case addedBy = "added_by"
        case addedAt = "added_at"
    }

    /// The line under the name: what detected it, "not detected now", or who
    /// added it and when ("Added by you · Dec 12", "Added by an agent ·
    /// session “X” · Dec 12").
    package func caption(timeZone: TimeZone = .current) -> String {
        if isDetected {
            var parts = [label]
            if byContent {
                parts.append("found by its contents, any name")
            } else if !marker.isEmpty {
                parts.append(marker)
            }
            if !detected { parts.append("not detected now") }
            return parts.filter { !$0.isEmpty }.joined(separator: " · ")
        }
        var parts = [addedBy == "agent" ? "Added by an agent" : "Added by you"]
        if addedBy == "agent", !session.isEmpty { parts.append("session “\(session)”") }
        if let day = Self.day(addedAt, timeZone: timeZone) { parts.append(day) }
        return parts.joined(separator: " · ")
    }

    private static func day(_ text: String, timeZone: TimeZone) -> String? {
        guard let date = ISO8601DateFormatter().date(from: text) else { return nil }
        let f = DateFormatter()
        f.locale = Locale(identifier: "en_US_POSIX")
        f.timeZone = timeZone
        f.dateFormat = "MMM d"
        return f.string(from: date)
    }
}

/// A folder whose detection failed; its rows are missing.
package struct WorktreeDetectError: Codable, Equatable, Sendable {
    package let folder: String
    package let error: String

    package init(folder: String, error: String) {
        self.folder = folder
        self.error = error
    }
}

/// Why an add was refused: Go's code and its text, shown verbatim.
package struct WorktreeRefusal: Codable, Equatable, Sendable {
    package let code: String
    package let message: String

    package init(code: String, message: String) {
        self.code = code
        self.message = message
    }
}

/// `watchtower workbench worktree-cleanup <id> --json` (spec §4.3). Writes
/// answer with the same object.
package struct WorktreeCleanupSettings: Codable, Equatable, Sendable {
    package let workbenchID: Int64
    /// The wire value; `WorktreeCleanupMode(rawValue:)`.
    package let mode: String
    package let modeIsDefault: Bool
    package let folders: [WorktreeCacheFolder]
    package let detectErrors: [WorktreeDetectError]
    package let refused: WorktreeRefusal?

    package init(
        workbenchID: Int64,
        mode: String = WorktreeCleanupMode.removeMerged.rawValue,
        modeIsDefault: Bool = true,
        folders: [WorktreeCacheFolder] = [],
        detectErrors: [WorktreeDetectError] = [],
        refused: WorktreeRefusal? = nil
    ) {
        self.workbenchID = workbenchID
        self.mode = mode
        self.modeIsDefault = modeIsDefault
        self.folders = folders
        self.detectErrors = detectErrors
        self.refused = refused
    }

    enum CodingKeys: String, CodingKey {
        case mode, folders, refused
        case workbenchID = "workbench_id"
        case modeIsDefault = "mode_is_default"
        case detectErrors = "detect_errors"
    }

    package var modeValue: WorktreeCleanupMode { WorktreeCleanupMode(rawValue: mode) ?? .removeMerged }
}

/// `--disk --json`: this workbench's worktrees. `partial` = the counts are a
/// lower bound ("≥").
package struct WorktreeDisk: Codable, Equatable, Sendable {
    package let worktrees: Int
    package let idle: Int
    package let cacheBytes: Int64
    package let totalBytes: Int64
    package let partial: Bool

    package init(worktrees: Int, idle: Int, cacheBytes: Int64, totalBytes: Int64, partial: Bool) {
        self.worktrees = worktrees
        self.idle = idle
        self.cacheBytes = cacheBytes
        self.totalBytes = totalBytes
        self.partial = partial
    }

    enum CodingKeys: String, CodingKey {
        case worktrees, idle, partial
        case cacheBytes = "cache_bytes"
        case totalBytes = "total_bytes"
    }

    /// "14 worktrees · 9 idle · caches 31 GB of 47 GB", every number with a
    /// "≥" when partial.
    package var line: String {
        let lower = partial ? "≥" : ""
        func size(_ bytes: Int64) -> String { lower + ByteCountFormatter.string(fromByteCount: bytes, countStyle: .file) }
        return "\(lower)\(worktrees) worktree\(worktrees == 1 ? "" : "s") · \(lower)\(idle) idle · "
            + "caches \(size(cacheBytes)) of \(size(totalBytes))"
    }
}
