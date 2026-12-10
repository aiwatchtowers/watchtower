import Foundation

/// Decoded `watchtower watchman profile --workbench N --json`
/// (`cmd/watchman_profile.go`, keys pinned by
/// `TestWatchmanProfile_JSONKeysPinned`): what Watchman learned on one
/// workbench, a text per decision category plus the sleep window.
package struct WatchmanProfile: Decodable, Equatable, Sendable {
    package let workbench: Int64
    package let entries: [WatchmanProfileEntry]

    enum CodingKeys: String, CodingKey {
        case workbench
        case entries = "profiles"
    }

    package init(workbench: Int64, entries: [WatchmanProfileEntry]) {
        self.workbench = workbench
        self.entries = entries
    }

    package init(from decoder: Decoder) throws {
        let container = try decoder.container(keyedBy: CodingKeys.self)
        workbench = try container.decode(Int64.self, forKey: .workbench)
        // A nil Go slice marshals to null: no entries, not a decode failure.
        entries = try container.decodeIfPresent([WatchmanProfileEntry].self, forKey: .entries) ?? []
    }

    /// The category entries, without the sleep window (no screen shows it).
    package var categories: [WatchmanProfileEntry] {
        entries.filter { $0.key != WatchmanProfileEntry.sleepWindowKey }
    }
}

package struct WatchmanProfileEntry: Decodable, Equatable, Sendable {
    /// The profile key of the sleep window (`watchman.SleepWindowKey`).
    package static let sleepWindowKey = "sleep_window"
    /// A category text holds at most this many lines (`watchman.ProfileMaxLines`).
    package static let maxLines = 20

    package let key: String
    package let text: String
    /// Set by the owner: the weekly rebuild leaves it until he unpins it.
    package let pinned: Bool
    /// RFC 3339, UTC.
    package let updatedAt: String

    enum CodingKeys: String, CodingKey {
        case key, text, pinned
        case updatedAt = "updated_at"
    }

    package init(key: String, text: String, pinned: Bool, updatedAt: String) {
        (self.key, self.text, self.pinned, self.updatedAt) = (key, text, pinned, updatedAt)
    }

    /// The text's rule lines, blanks dropped.
    package var lines: [String] {
        text.split(whereSeparator: \.isNewline)
            .map { $0.trimmingCharacters(in: .whitespaces) }
            .filter { !$0.isEmpty }
    }
}

/// Where an edit's error line shows: under a profile entry or under a
/// workbench's goal.
package enum WatchmanEditSlot: Hashable, Sendable {
    case profile(workbench: Int64, key: String)
    case goal(workbench: Int64)
}

/// Why a Goal Save wrote nothing (#2727 §6). Each keeps the typed text.
package enum WatchmanGoalRefusal: Equatable, Sendable {
    /// The goal changed since the field loaded it: Reload shows the saved one.
    case changed
    /// The workbench was merged or deleted: there is nothing to reload.
    case benchGone
    /// The text is over the 64 KiB Go's `watchman instruct` takes.
    case tooLarge
    /// The text holds a NUL character, which Go's `watchman instruct` refuses.
    case containsNUL

    package var message: String {
        switch self {
        case .changed: WatchmanSettingsCopy.goalChanged
        case .benchGone: WatchmanSettingsCopy.goalBenchGone
        case .tooLarge: WatchmanSettingsCopy.goalTooLarge
        case .containsNUL: WatchmanSettingsCopy.goalContainsNUL
        }
    }

    package var offersReload: Bool { self == .changed }
}

/// What the center's Goal Save did: the field resets on `.saved`, keeps its
/// text under the refusal's banner on `.refused` (the banner lives with that
/// field, #2727 §6), and keeps it under the goal's error line on `.failed`.
package enum WatchmanGoalSaveResult: Equatable, Sendable {
    case saved
    case refused(WatchmanGoalRefusal)
    case failed
}

/// A Goal Save: the workbench the field was opened for, the stored goal it
/// loaded (the compare-and-set base, "" for none) and the field's text.
package struct WatchmanGoalSave: Equatable, Sendable {
    package let workbench: Int64
    package let loaded: String
    package let text: String

    package init(workbench: Int64, loaded: String, text: String) {
        (self.workbench, self.loaded, self.text) = (workbench, loaded, text)
    }
}

/// What the Watchman section shows beside the status: each learned
/// workbench's profile, each goal, and the lines of failed reads and edits.
package struct WatchmanEditingData: Equatable, Sendable {
    package var profiles: [Int64: WatchmanProfile] = [:]
    package var profileReadErrors: [Int64: String] = [:]
    /// Each workbench's stored project goal ("" = none) once read; a
    /// workbench whose read failed has none here and its line instead.
    package var goals: [Int64: String] = [:]
    package var goalReadErrors: [Int64: String] = [:]
    /// When this app last saved each workbench's goal.
    package var goalSavedAt: [Int64: Date] = [:]
    package var errors: [WatchmanEditSlot: String] = [:]
    /// Edits (and goal Reloads) running now; their controls are disabled.
    package var saving: Set<WatchmanEditSlot> = []

    /// The workbench's first profile read is still in flight.
    package func isLoadingProfile(_ workbench: Int64) -> Bool {
        profiles[workbench] == nil && profileReadErrors[workbench] == nil
    }

    package init(
        profiles: [Int64: WatchmanProfile] = [:],
        errors: [WatchmanEditSlot: String] = [:],
        goals: [Int64: String] = [:],
        goalSavedAt: [Int64: Date] = [:]
    ) {
        (self.profiles, self.errors) = (profiles, errors)
        (self.goals, self.goalSavedAt) = (goals, goalSavedAt)
    }
}
