import Foundation

/// Which Getting ready cards and source rows Home shows, and when the zone
/// is shown, collapsed to "Everything's ready", or gone. Pure: the clock and
/// the persisted memory come in, the memory to persist goes out.
package enum GettingReadyPolicy {
    /// The zone folds this long after it was first shown, whatever is still
    /// scheduled or failing (a feature can stay unready for days).
    package static let foldAfter: TimeInterval = 3 * 24 * 60 * 60

    /// `readiness` is P1's map; empty = not evaluated yet. A ready card stays
    /// in the zone until every card is ready or error (owner, ask #304).
    /// `ownerPendingSource` names the connected source ("Jira", "Linear")
    /// still to report who the owner is, when the owner is unknown. `policy`
    /// is the organization's (#608): a Connect row whose every source it
    /// forbids is left out, since nothing behind it can be connected.
    package static func step(
        readiness: [ReadinessFeature: Readiness],
        ownerKnown: Bool,
        ownerPendingSource: String? = nil,
        policy: ManagedPolicy = .none,
        memory: GettingReadyMemory,
        sawUnready: Bool,
        now: Date,
        briefingHour: Int
    ) -> GettingReadyStep {
        let hidden = GettingReadyStep(zone: .hidden, memory: memory, sawUnready: sawUnready)
        // No flicker before the first evaluation.
        guard !readiness.isEmpty, !memory.hiddenByOwner else { return hidden }
        if memory.completedAt != nil {
            // Completed during this launch → "Everything's ready"; gone on the next.
            return sawUnready ? GettingReadyStep(zone: .allReady, memory: memory, sawUnready: sawUnready) : hidden
        }
        if let firstShownAt = memory.firstShownAt, now.timeIntervalSince(firstShownAt) > foldAfter { return hidden }

        let ownerGap: ReadinessSource = ownerPendingSource.map { .ownerIdentityPending($0) } ?? .ownerIdentity
        let (cards, sourceRows) = entries(
            readiness: readiness, ownerKnown: ownerKnown, ownerGap: ownerGap,
            policy: policy, briefingHour: briefingHour)
        // The zone opens on a card that reads a source, or on a Connect row a
        // feature the owner's goals switched on waits for (goals picked,
        // Connect skipped). Always-on features (Inbox) do not count, so a
        // Development-only install — the knowledge-index card, Connect rows
        // for the bare sources and Inbox — stays hidden.
        let sourcedCards = cards.contains { $0.feature.source != .none }
        let rowsUnlockFeatures = sourceRows.contains { $0.features.contains(where: isGoalSwitched) }
        // Slack Live only keeps the zone open (ask #1572): nothing syncs
        // until the workspace's app is connected.
        let liveOnly = sourceRows.contains { $0.source == .fullSlack }
        guard sourcedCards || rowsUnlockFeatures || liveOnly else { return hidden }

        var next = memory
        // A rows-only zone is never complete: it stays until a source connects.
        // Nor is one with AI features left out while background AI is paused
        // (#1886): they are not ready, and their cards come back once it is
        // allowed; meanwhile the zone keeps its other cards, rows and Hide.
        let paused = readiness.values.contains(where: \.isBackgroundAIPaused)
        if sourcedCards, !liveOnly, !paused, cards.allSatisfy(\.isTerminal) {
            // An install that was already ready at first look never was getting ready.
            next.completedAt = now
            return GettingReadyStep(zone: sawUnready ? .allReady : .hidden, memory: next, sawUnready: sawUnready)
        }
        next.firstShownAt = memory.firstShownAt ?? now
        return GettingReadyStep(zone: .shown(cards: cards, sourceRows: sourceRows), memory: next, sawUnready: true)
    }

    /// Whether the feature has a switch the onboarding goals turn on (not a
    /// bare source, not always on).
    private static func isGoalSwitched(_ feature: ReadinessFeature) -> Bool {
        guard let id = feature.featureID else { return false }
        return !OnboardingFeaturePlan.alwaysOnFeatureIDs.contains(id)
    }

    /// The cards (every feature on and not waiting on a source) and the
    /// Connect rows (features grouped by the source they wait on), in
    /// pipeline order.
    private static func entries(
        readiness: [ReadinessFeature: Readiness],
        ownerKnown: Bool,
        ownerGap: ReadinessSource,
        policy: ManagedPolicy,
        briefingHour: Int
    ) -> ([GettingReadyCard], [GettingReadySourceRow]) {
        var cards: [GettingReadyCard] = []
        var sourceRows: [GettingReadySourceRow] = []
        for feature in ReadinessFeature.allCases {
            let honored = FeatureReadiness.honoringOwner(readiness[feature], of: feature, ownerKnown: ownerKnown)
            // The owner gate dropped the promise: the card names what to
            // connect (or the source still to report the owner) instead of
            // showing no line. It stays a card, not a Connect row, so the
            // zone stays open until the owner is known.
            let state = honored == nil && readiness[feature] != nil ? .needsSource(ownerGap) : honored
            switch state {
            // Home's one background AI card speaks for them (#1886, spec §6.3).
            case .off, .backgroundAIPaused:
                continue
            // Linear is a peer of Jira, not a second tracker to ask for: the
            // Connect Jira row stays the one tracker prompt, and Linear shows
            // as a card only once it is connected.
            case .needsSource(.linear):
                continue
            // Jira connected with no board picked (#572) stays a waiting
            // card: a row never holds the zone open, and nothing syncs until
            // the owner picks boards. Slack Live only (`needsFullSlack`) is
            // one grouped row (owner, ask #1572).
            case .needsSource(let source) where !source.isOwnerIdentity && source != .jiraBoards:
                if let index = sourceRows.firstIndex(where: { $0.source == source }) {
                    sourceRows[index] = GettingReadySourceRow(
                        source: source, features: sourceRows[index].features + [feature])
                } else {
                    sourceRows.append(GettingReadySourceRow(source: source, features: [feature]))
                }
            default:
                cards.append(GettingReadyCard(
                    feature: feature,
                    copy: EmptyStateCopyTable.featureCard(feature, briefingHour: briefingHour),
                    readiness: state))
            }
        }
        // A forbidden source's row goes; the Live-only row stays without
        // its button: it is the only place that says why Slack features wait.
        let rows = sourceRows.compactMap { row -> GettingReadySourceRow? in
            if connectable(row.source, policy: policy) { return row }
            guard row.source == .fullSlack else { return nil }
            return GettingReadySourceRow(source: row.source, features: row.features, offersConnect: false)
        }
        return (cards, rows)
    }

    /// "Connect a calendar to see your schedule in Meetings" (the Meetings tab
    /// shows without one); other sources: "Connect Slack to get Digests"; the
    /// Live-only row:
    /// "Connect your workspace's app to get Digests and Tracks — Live
    /// answers in Chats only." `tabTitles` are the tabs the row's features
    /// fill, each once (the view names them).
    package static func connectLine(source: ReadinessSource, tabTitles: [String]) -> String {
        let names = joinedNames(tabTitles)
        if source == .fullSlack {
            return "Connect your workspace's app to get \(names) — Live answers in Chats only."
        }
        if source == .calendar {
            return "\(source.actionTitle) to see your schedule in \(names)"
        }
        return "\(source.actionTitle) to get \(names)"
    }

    /// "A", "A and B", "A, B and C".
    private static func joinedNames(_ items: [String]) -> String {
        guard let last = items.last, items.count > 1 else { return items.first ?? "" }
        return items.dropLast().joined(separator: ", ") + " and " + last
    }

    /// Whether the policy lets at least one source behind a Connect row be
    /// connected (`PolicySourceMap`'s names: a calendar is Google or CalDAV,
    /// mail is Google or IMAP).
    static func connectable(_ source: ReadinessSource, policy: ManagedPolicy) -> Bool {
        let sources: [String] = switch source {
        case .slack, .fullSlack: ["slack"]
        case .jira: ["jira"]
        case .calendar: ["google", "caldav"]
        case .jiraOrMail: ["jira", "google", "imap"]
        case .anySource: ManagedPolicy.knownSources
        default: []
        }
        return sources.isEmpty || sources.contains(where: policy.sourceAllowed)
    }
}
