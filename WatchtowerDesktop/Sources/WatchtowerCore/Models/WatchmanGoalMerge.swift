import Foundation

/// A goal's own merge rule (`watchman_goals.merge_cap`), in the order of Go's `watchmanMergeCaps`: it only narrows what
/// the project allows.
package enum WatchmanMergeCap: String, CaseIterable, Hashable, Sendable {
    /// As the project.
    case project = ""
    /// Watchman merges tasks, the owner into main.
    case umbrella
    /// The owner merges everything.
    case off

    /// What `watchman goal merge-cap --mode` calls it.
    package var name: String { self == .project ? "project" : rawValue }

    /// Who merges with this rule under `mode`: the narrower of the two (Go's `narrowerMerge`).
    package func narrowing(_ mode: WatchmanMergeChoice) -> WatchmanMergeChoice {
        guard let own = WatchmanMergeChoice(rawValue: rawValue) else { return mode }
        return own.isNarrower(than: mode) ? own : mode
    }
}

/// The panel's merging row and its menu (spec 2026-12-29-watchman-manager §5.8, mockup `watchman-manager` state 6): the
/// rule in force over the goal, and what the owner may set for this goal alone.
package struct WatchmanGoalMerge: Equatable, Sendable {
    package struct Entry: Identifiable, Equatable, Sendable {
        package let cap: WatchmanMergeCap
        package let text: String
        package let isCurrent: Bool

        package var id: WatchmanMergeCap { cap }
    }

    /// Who merges now: the narrowest of the project's rule and of every goal's at or above this one.
    package let mode: WatchmanMergeChoice
    package let text: String
    /// Only when this goal's own rule sets `mode`; nil draws no second line.
    package let note: String?
    package let entries: [Entry]

    /// `cap`: the goal's own rule; `treeCap`: the narrowest at or above it, its own included. Mirrors Go's
    /// `WatchmanMergeRuleFor` and `WatchmanMergeRule.Allowed`; Go checks the choice again when it writes it.
    package init(autoMerge: String?, cap: WatchmanMergeCap, treeCap: WatchmanMergeCap) {
        let project = WatchmanMergeChoice(autoMerge: autoMerge)
        let own = cap.narrowing(project)
        mode = treeCap.narrowing(own)
        text = WatchmanSessionCopy.merging(mode)
        note = own == mode && own != project ? WatchmanSessionCopy.mergingByGoal : nil
        let allowed = WatchmanMergeCap.allCases.filter {
            $0 == .project || $0.narrowing(project).rawValue == $0.rawValue
        }
        // A rule the project no longer allows changes nothing: the project's holds.
        let current = allowed.contains(cap) ? cap : .project
        entries = allowed.map {
            let text = $0 == .project
                ? WatchmanSessionCopy.mergingAsProject(project) : WatchmanSessionCopy.merging($0.narrowing(project))
            return Entry(cap: $0, text: text, isCurrent: $0 == current)
        }
    }

    /// The owner verb that writes `cap` on the goal of `target`.
    package static func arguments(target: Int64, cap: WatchmanMergeCap) -> [String] {
        ["watchman", "goal", "merge-cap", "--target", String(target), "--mode", cap.name, "--json"]
    }
}
