import Foundation

/// Who merges the finished work of a project (`auto_merge`).
package enum WatchmanMergeChoice: String, CaseIterable, Hashable, Sendable {
    /// The owner merges everything.
    case off
    /// Watchman merges tasks into the feature's branch, the owner into main.
    case umbrella
    /// Watchman merges everything.
    case all
}

/// Decoded `watchman settings get --json` (`cmd/watchman_settings.go`, keys
/// pinned by `TestWatchmanSettings_JSONKeysPinned`).
package struct WatchmanProjectSettings: Decodable, Equatable, Sendable {
    package struct PreFill: Decodable, Equatable, Sendable {
        package let autoMerge: String
        package let hint: String

        enum CodingKeys: String, CodingKey {
            case autoMerge = "auto_merge"
            case hint
        }
    }

    /// Where each value comes from: `project` or `default`.
    package struct Sources: Decodable, Equatable, Sendable {
        package let autoMerge: String

        enum CodingKeys: String, CodingKey {
            case autoMerge = "auto_merge"
        }
    }

    /// The value in force: the project's own, else the default.
    package let autoMerge: String
    package let sources: Sources
    /// What the setup card selects before the owner picks, and why.
    package let preFill: PreFill
    /// The Learning row's line; nil from a CLI that does not print it.
    package let learningLine: String?

    enum CodingKeys: String, CodingKey {
        case sources
        case autoMerge = "auto_merge"
        case preFill = "pre_fill"
        case learningLine = "learning_line"
    }
}

/// What the database holds for one project's setup. `autoMerge` is nil until
/// the project has its own value (the CLI's source `default`).
package struct WatchmanProjectRows: Equatable, Sendable {
    package let name: String
    package var autoMerge: String?
    package var goal: String
    package var limits: [WatchmanProjectLimit]

    package init(name: String, autoMerge: String?, goal: String, limits: [WatchmanProjectLimit]) {
        (self.name, self.autoMerge, self.goal, self.limits) = (name, autoMerge, goal, limits)
    }
}

/// One of the owner's limits (`watchman_extra_limits`); it holds on every project.
package struct WatchmanProjectLimit: Equatable, Identifiable, Sendable {
    package let id: Int64
    package let kind: String
    package let pattern: String
    /// RFC 3339, UTC.
    package let createdAt: String
    /// `chat`, `cli`, or nil for a row from before it was recorded.
    package let addedVia: String?

    package init(id: Int64, kind: String, pattern: String, createdAt: String, addedVia: String?) {
        (self.id, self.kind, self.pattern) = (id, kind, pattern)
        (self.createdAt, self.addedVia) = (createdAt, addedVia)
    }
}
