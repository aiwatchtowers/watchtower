import WatchtowerCore

/// What Home's "Not set up" card lists (module surfaces spec, "Which rows
/// Home shows"). Pure: `AppState.homeModuleRows` brings the values.
struct HomeModuleRows: Equatable {
    /// The Connect row's sentence; nil: no Connect row.
    let connect: String?
    /// In the table's order; a Watchman that waits for a workbench is last.
    let modules: [ModuleRow]
    /// There is no workbench, so Watchman takes no place and is only counted.
    let watchmanWaits: Bool

    /// How many rows, the Connect row included, stand in the folded card.
    static let places = 2

    func shown(isUnfolded: Bool) -> [ModuleRow] {
        guard !isUnfolded else { return modules }
        let offered = watchmanWaits ? modules.filter { $0.id != .watchman } : modules
        return Array(offered.prefix(Self.places - (connect == nil ? 0 : 1)))
    }

    /// The rows the folded card leaves out.
    var more: Int { modules.count - shown(isUnfolded: false).count }

    /// nil: no card. `asksForAI`: the background AI card with its Allow is
    /// on the page. `showsWatchman`: Watchman's own block is, so it has no
    /// row (C123).
    static func make(
        notSetUp: [ModuleRow],
        nextStep: (ModuleID) -> ModuleStep?,
        gettingReady: GettingReadyZone,
        asksForAI: Bool,
        hasWorkbench: Bool,
        showsWatchman: Bool,
        connected: ConnectedSources,
        policy: ManagedPolicy
    ) -> Self? {
        let named = namedModules(gettingReady)
        let asked = askedSources(gettingReady)
        var modules = notSetUp.filter { row in
            if named.contains(row.id) || (row.id == .watchman && showsWatchman) { return false }
            return switch nextStep(row.id) {
            case .connect(let sources): sources.isDisjoint(with: asked)
            case .connectFullSlack: !asked.contains(.slack)
            case .chooseJiraBoards: !asked.contains(.jira)
            case .allowBackgroundAI: !asksForAI
            case .turnOn, .explain, nil: true
            }
        }
        let watchmanWaits = !hasWorkbench && modules.contains { $0.id == .watchman }
        if watchmanWaits {
            modules = modules.filter { $0.id != .watchman } + modules.filter { $0.id == .watchman }
        }
        let offersConnect = asked.isEmpty && !ReadinessSource.anySource.isConnected(in: connected)
            && modules.contains(where: readsASource)
        let rows = Self(
            connect: offersConnect ? connectSentence(policy) : nil, modules: modules, watchmanWaits: watchmanWaits)
        return rows.connect == nil && rows.shown(isUnfolded: false).isEmpty ? nil : rows
    }

    /// Whether Watchman's own block is on Home (C123): it was used, or has
    /// something to show. While the module's state is unknown, Turn On is
    /// left out: it would go again for an owner who never used Watchman.
    static func showsWatchman(presence: ModuleStateStore.Presence, isRemoved: Bool, off: Bool, failed: Bool) -> Bool {
        if presence == .setUp { return true }
        if presence == .unknown, !isRemoved { return failed || !off }
        return !failed && !off
    }

    // MARK: - Getting ready

    /// The modules its cards and Connect rows are about.
    private static func namedModules(_ zone: GettingReadyZone) -> Set<ModuleID> {
        guard case let .shown(cards, sourceRows) = zone else { return [] }
        return Set((cards.map(\.feature) + sourceRows.flatMap(\.features)).flatMap(modules))
    }

    private static func modules(of feature: ReadinessFeature) -> [ModuleID] {
        switch feature {
        case .digests, .streamDigests: [.digests]
        case .tracks: [.tracks, .trackMyThreads]
        case .peopleCards: [.people]
        case .briefing, .dayPlan: [.morningBrief]
        case .ideas: [.ideaFinder]
        case .memory: [.memory]
        case .calendar: [.meetings]
        case .slackSync: [.statistics]
        case .inbox, .knowledgeIndex, .jira, .linear: []
        }
    }

    /// The sources it asks for: its Connect rows that have a button, and the
    /// cards that wait for one.
    private static func askedSources(_ zone: GettingReadyZone) -> Set<ModuleSource> {
        guard case let .shown(cards, sourceRows) = zone else { return [] }
        let waiting = cards.compactMap { card -> ReadinessSource? in
            if case .needsSource(let source) = card.readiness { return source }
            return nil
        }
        return Set((waiting + sourceRows.filter(\.offersConnect).map(\.source)).flatMap(sources))
    }

    private static func sources(of source: ReadinessSource) -> [ModuleSource] {
        switch source {
        case .slack, .fullSlack: [.slack]
        case .calendar: [.calendar]
        case .jira, .jiraBoards: [.jira]
        case .linear: [.linear]
        case .jiraOrMail: [.jira, .mail]
        case .anySource, .ownerIdentity: ModuleSource.allCases
        case .none, .ownerIdentityPending: []
        }
    }

    // MARK: - Connect

    private static func readsASource(_ row: ModuleRow) -> Bool {
        row.parts.contains { part in
            if case .sources = part.need { return true }
            return false
        }
    }

    /// "Slack, mail, a calendar or a tracker. Most modules read them.", with
    /// only what the organization allows; nil when that is nothing.
    private static func connectSentence(_ policy: ManagedPolicy) -> String? {
        let all = [
            ("Slack", ["slack"]), ("mail", ["google", "imap"]), ("a calendar", ["google", "caldav"]),
            ("a tracker", ["jira", "linear"])
        ]
        let names = all.filter { $0.1.contains(where: policy.sourceAllowed) }.map(\.0)
        guard let last = names.last else { return nil }
        let list = names.count == 1 ? last : names.dropLast().joined(separator: ", ") + " or " + last
        return list.prefix(1).uppercased() + list.dropFirst() + ". Most modules read \(names.count == 1 ? "it" : "them")."
    }
}
