/// What the owner wants Watchtower for — the checkboxes on onboarding's
/// Goals step. Each goal turns on a fixed set of features
/// (`OnboardingFeaturePlan.enabledFeatureIDs(for:)`).
package enum OnboardingGoal: String, CaseIterable, Sendable {
    case workCommunication
    case tasksAndJira
    case meetings
    case development
}

/// The onboarding goals → feature set mapping, pure so it can be pinned as a
/// table. Feature ids are the `internal/features/registry.go` ids verbatim.
package enum OnboardingFeaturePlan {
    /// Toggleable features onboarding switches on whatever the goals are:
    /// Attention detection is mechanical (no AI) and Knowledge search spends AI
    /// only on images; the chat leans on Knowledge search, Inbox and
    /// Catch-Up on Attention detection
    /// (owner decision 2026-10-03, #283). Settings → Features still toggles
    /// both. The registry's core entries (targets, chat) need no entry
    /// here — they have no switch at all.
    package static let alwaysOnFeatureIDs: Set<String> = ["knowledge-search", "secretary-inbox"]

    /// Development maps to nothing: Workbench, the chat, Knowledge search,
    /// Attention detection and Targets are always on. Meetings' calendar
    /// connection is the Connect step's business, not a feature switch.
    package static func featureIDs(for goal: OnboardingGoal) -> Set<String> {
        switch goal {
        case .workCommunication:
            // Slack Digests is load-bearing: Tracks and People Cards mine its
            // output and have no material without it. Memory's core pipeline
            // extracts its episodes from Slack messages; its other sources
            // (Gmail, calendar, Jira, …) are its own sub-switches, off until
            // turned on in Settings.
            return [
                "slack-digests", "tracks", "people-cards",
                "briefing", "day-plan", "ideas", "reaction-commands", "memory"
            ]
        case .tasksAndJira:
            return ["stream-digests", "next-step"]
        case .meetings:
            return ["briefing"] // meeting prep rides the daily briefing
        case .development:
            return []
        }
    }

    /// Toggleable features onboarding deliberately leaves at whatever state
    /// they have: Confluence in search does nothing until a space is picked
    /// in Settings; Claude plan limits and Needs approval's cards cost nothing
    /// and need no goal. Every non-core registry id is either managed or listed
    /// here — `OnboardingFeaturePlanTests` checks it against
    /// `internal/features/registry.go`, so a new feature must be classified.
    package static let unmanagedFeatureIDs: Set<String> = ["knowledge-connectors", "claude-plan-limits", "approval-cards"]

    /// Every feature whose state onboarding decides. Anything outside it
    /// (core entries, `unmanagedFeatureIDs`) keeps whatever state it has.
    package static let managedFeatureIDs: Set<String> = OnboardingGoal.allCases.reduce(
        alwaysOnFeatureIDs
    ) { $0.union(featureIDs(for: $1)) }

    /// The managed features the Customize screen shows a switch for — the
    /// always-on ones are listed in its "Always on" row instead.
    package static let customizableFeatureIDs: Set<String> = managedFeatureIDs.subtracting(alwaysOnFeatureIDs)

    /// The managed features `goals` turn on; every other managed feature is
    /// off.
    package static func enabledFeatureIDs(for goals: Set<OnboardingGoal>) -> Set<String> {
        goals.reduce(alwaysOnFeatureIDs) { $0.union(featureIDs(for: $1)) }
    }

    /// Features that ship off by default yet carry no "Experimental" tag on
    /// the Customize screen: Memory is off until a goal turns it on, but it
    /// is Work communication's headline feature, not a trial (owner decision
    /// 2026-10-04, #378).
    package static let establishedDefaultOffFeatureIDs: Set<String> = ["memory"]

    /// The Customize screen's "Experimental" rows: the features `disabled`
    /// in `features` (the registry's `id`/`state` pairs), minus
    /// `establishedDefaultOffFeatureIDs`.
    package static func experimentalFeatureIDs(_ features: [(id: String, state: String)]) -> Set<String> {
        Set(features.filter { $0.state == "disabled" }.map(\.id)).subtracting(establishedDefaultOffFeatureIDs)
    }
}

/// Onboarding's feature choice: derived from the goals until the owner flips
/// a switch on the Customize screen, frozen from then on — a goal checked or
/// unchecked afterwards no longer moves any feature, until `resetToGoals()`.
package struct OnboardingFeatureSelection: Equatable, Sendable {
    package var goals: Set<OnboardingGoal>
    /// The owner's hand-picked set; nil while the goals decide.
    private var customEnabledIDs: Set<String>?
    /// Always-on features the owner turned off in Settings: a re-run keeps
    /// them off whatever the goals or a Reset say ("Off (as in Settings)").
    private var keptOffIDs: Set<String> = []

    package init(goals: Set<OnboardingGoal> = []) {
        self.goals = goals
    }

    private static let keptGoals = "goals"
    private static let keptFeatures = "enabled"

    /// The property-list form the Goals step keeps between launches: the
    /// goals and, once the owner flipped a switch, the switches that are on.
    package var kept: [String: Any] {
        var value: [String: Any] = [Self.keptGoals: goals.map(\.rawValue).sorted()]
        if let customEnabledIDs {
            value[Self.keptFeatures] = customEnabledIDs.intersection(OnboardingFeaturePlan.customizableFeatureIDs).sorted()
        }
        return value
    }

    /// Reads `kept` back; nil when there is none or it cannot be read. A goal
    /// or feature this version does not know is left out.
    package init?(kept: Any?) {
        guard let value = kept as? [String: Any], let goals = value[Self.keptGoals] as? [String] else { return nil }
        self.init(goals: Set(goals.compactMap(OnboardingGoal.init(rawValue:))))
        guard let stored = value[Self.keptFeatures] else { return }
        guard let enabled = stored as? [String] else { return nil }
        customEnabledIDs = OnboardingFeaturePlan.customizableFeatureIDs.intersection(enabled)
            .union(OnboardingFeaturePlan.alwaysOnFeatureIDs)
    }

    /// "Run setup again": the selection that reproduces `enabledIDs` (the
    /// managed features on right now), so Continue changes nothing the owner
    /// did not change. Goals whose features are exactly what is on; among
    /// several such combinations (Development and Meetings add no feature of
    /// their own beyond Work communication's), the one closest to
    /// `savedGoals`. When no combination matches — features toggled by hand
    /// in Settings — the last goals with the current set as a manual pick
    /// ("Features customized"). An always-on feature turned off in Settings
    /// is matched as if on and kept off on top, so it alone never makes the
    /// re-run "customized".
    package static func current(
        enabledIDs: Set<String>,
        savedGoals: Set<OnboardingGoal>
    ) -> Self {
        let managed = enabledIDs.intersection(OnboardingFeaturePlan.managedFeatureIDs)
        let keptOff = OnboardingFeaturePlan.alwaysOnFeatureIDs.subtracting(managed)
        let enabled = managed.union(OnboardingFeaturePlan.alwaysOnFeatureIDs)
        let matching = allGoalCombinations.filter { OnboardingFeaturePlan.enabledFeatureIDs(for: $0) == enabled }
        let closest = matching.max { lhs, rhs in
            closeness(lhs, to: savedGoals) < closeness(rhs, to: savedGoals)
        }
        if let closest {
            var selection = Self(goals: closest)
            selection.keptOffIDs = keptOff
            return selection
        }
        // The goals whose features overlap the set most (fewest extras,
        // then closest to the saved goals), with the set as a manual pick.
        let nearest = allGoalCombinations.max { lhs, rhs in
            overlapScore(lhs, enabled: enabled, saved: savedGoals) < overlapScore(rhs, enabled: enabled, saved: savedGoals)
        } ?? savedGoals
        var selection = Self(goals: nearest)
        selection.customEnabledIDs = enabled
        selection.keptOffIDs = keptOff
        return selection
    }

    private static let allGoalCombinations: [Set<OnboardingGoal>] = {
        let goals = OnboardingGoal.allCases
        return (0..<(1 << goals.count)).map { mask in
            Set(goals.enumerated().filter { mask & (1 << $0.offset) != 0 }.map(\.element))
        }
    }()

    private static func overlapScore(
        _ goals: Set<OnboardingGoal>,
        enabled: Set<String>,
        saved: Set<OnboardingGoal>
    ) -> (overlap: Int, extras: Int, closeness: Int) {
        let ids = OnboardingFeaturePlan.enabledFeatureIDs(for: goals)
        return (ids.intersection(enabled).count, -ids.subtracting(enabled).count, closeness(goals, to: saved))
    }

    /// Goals in both minus goals in only one: ties keep `saved` itself on top.
    private static func closeness(_ goals: Set<OnboardingGoal>, to saved: Set<OnboardingGoal>) -> Int {
        goals.intersection(saved).count - goals.symmetricDifference(saved).count
    }

    package var isCustomized: Bool { customEnabledIDs != nil }

    /// The managed features to enable; every other id in
    /// `OnboardingFeaturePlan.managedFeatureIDs` is to be disabled.
    package var enabledFeatureIDs: Set<String> {
        (customEnabledIDs ?? OnboardingFeaturePlan.enabledFeatureIDs(for: goals)).subtracting(keptOffIDs)
    }

    package func isEnabled(_ id: String) -> Bool {
        enabledFeatureIDs.contains(id)
    }

    /// On here while Slack Digests is off: the daemon would skip it
    /// (`ReadinessFeature.runsOnlyWithDigests`), so the Customize row offers
    /// to turn Slack Digests on too (#575).
    package func waitsOnSlackDigests(_ id: String) -> Bool {
        guard let digests = ReadinessFeature.digests.featureID, isEnabled(id), !isEnabled(digests) else { return false }
        return ReadinessFeature.allCases.contains { $0.featureID == id && $0.runsOnlyWithDigests }
    }

    /// A manual switch flip. Ignores ids onboarding does not manage, so a
    /// stray id can never reach the apply step.
    package mutating func setFeature(_ id: String, enabled: Bool) {
        guard OnboardingFeaturePlan.customizableFeatureIDs.contains(id) else { return }
        var ids = enabledFeatureIDs
        if enabled {
            ids.insert(id)
        } else {
            ids.remove(id)
        }
        customEnabledIDs = ids
    }

    /// Drops the manual picks; the goals decide again. Always-on features
    /// kept off stay off.
    package mutating func resetToGoals() {
        customEnabledIDs = nil
    }
}
