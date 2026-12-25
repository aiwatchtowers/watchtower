import Foundation

// MARK: - Getting ready

/// How a Getting ready card reads its readiness.
package enum ReadinessTone: Equatable, Sendable {
    case ready, preparing, waiting, error
}

/// One tracked feature in the Getting ready zone.
package struct GettingReadyCard: Equatable, Sendable {
    package let feature: ReadinessFeature
    package let copy: FeatureCardCopy
    /// nil = no line (before evaluation, or the owner gate).
    package let readiness: Readiness?

    package init(feature: ReadinessFeature, copy: FeatureCardCopy, readiness: Readiness?) {
        self.feature = feature
        self.copy = copy
        self.readiness = readiness
    }

    package var tone: ReadinessTone {
        switch readiness {
        case .ready: .ready
        case .preparing: .preparing
        case .error: .error
        case .off, .needsSource, .needsDigests, .backgroundAIPaused, .daemonStopped, .waitingForSync, .scheduled, nil: .waiting
        }
    }

    /// Ready or error: nothing more will happen to this card on its own.
    package var isTerminal: Bool { tone == .ready || tone == .error }
}

/// A source the zone asks to connect, with the features waiting on it.
package struct GettingReadySourceRow: Equatable, Sendable {
    package let source: ReadinessSource
    /// Pipeline order.
    package let features: [ReadinessFeature]
    /// The row shows its Connect button. False only for the Slack Live only
    /// row while the organization's policy forbids Slack (#608): the line
    /// still says why the features wait.
    package let offersConnect: Bool

    package init(source: ReadinessSource, features: [ReadinessFeature], offersConnect: Bool = true) {
        self.source = source
        self.features = features
        self.offersConnect = offersConnect
    }
}

package enum GettingReadyZone: Equatable, Sendable {
    case hidden
    /// "Everything's ready", this launch only.
    case allReady
    case shown(cards: [GettingReadyCard], sourceRows: [GettingReadySourceRow])
}

/// Persisted per install: the owner's ×, when the zone was first shown,
/// when it completed.
package struct GettingReadyMemory: Equatable, Sendable {
    package var hiddenByOwner: Bool
    package var firstShownAt: Date?
    package var completedAt: Date?

    package init(hiddenByOwner: Bool = false, firstShownAt: Date? = nil, completedAt: Date? = nil) {
        self.hiddenByOwner = hiddenByOwner
        self.firstShownAt = firstShownAt
        self.completedAt = completedAt
    }
}

/// One `GettingReadyPolicy.step` result.
package struct GettingReadyStep: Equatable, Sendable {
    package let zone: GettingReadyZone
    /// What to persist.
    package let memory: GettingReadyMemory
    /// Launch-scoped; fed back into the next step.
    package let sawUnready: Bool

    package init(zone: GettingReadyZone, memory: GettingReadyMemory, sawUnready: Bool) {
        self.zone = zone
        self.memory = memory
        self.sawUnready = sawUnready
    }
}

// MARK: - Right column

/// The newest open coach proposal Home offers (`coach_proposals`) and the
/// workbench whose Analytics pane it opens in.
package struct HomeCoachProposal: Equatable, Sendable {
    package let proposal: CoachProposal
    package let targetWorkbench: Int64

    package init(proposal: CoachProposal, targetWorkbench: Int64) {
        self.proposal = proposal
        self.targetWorkbench = targetWorkbench
    }
}

/// Where a click goes. Core has no SidebarDestination; AppState.openHomeLink maps these.
package enum HomeLink: Equatable, Sendable {
    case inbox
    /// Slack / mail / Jira open the item's own permalink.
    case permalink(URL)
    case calendarEvent(id: String)
    case briefing(id: Int)
    case targets
    case target(id: Int)
    case workbench(WorkbenchRoute)
    case workbenches
    case catchUp
    /// An automation inbox output's run in the Automations tab, which is
    /// always visible (Inbox hides with no message or tracker source).
    case automationRun(automationID: Int64, runID: Int64)
    /// An automation inbox output's card in the Inbox, with its buttons;
    /// its run when the Inbox tab is hidden.
    case inboxOutput(id: Int64, automationID: Int64, runID: Int64)
    /// Getting ready's Open.
    case feature(ReadinessFeature)
    /// Getting ready's Connect row.
    case connect(ReadinessSource)
    /// A Getting ready card's Turn on (a feature waiting on Slack Digests).
    case turnOn(featureID: String)
    /// The numbers' AI spend: Usage → Watchtower.
    case usageWatchtower
    /// The Watchman tile: the journal in the Inbox.
    case watchmanJournal
    /// The Watchman tile's Turn On: Project setup at Watchman of the most recently
    /// used workbench, where its setup is.
    case watchmanTurnOn
    /// Day's "Meetings ›": the Meetings tab.
    case calendar
    /// A workbench's Waiting for You: the Workbench tab on that workbench,
    /// its sessions panel shown and its oldest ask opened.
    case workbenchWaiting(projectID: Int64)
}

/// The Workbench zone's read (`HomeQueries.workbench`): the open asks and the
/// coach proposal. The live sessions come from the app, not the DB.
package struct HomeWorkbenchData: Equatable, Sendable {
    package var asks: WorkbenchAskRows
    /// The newest open coach proposal a workbench with Analytics on can show.
    package var coach: HomeCoachProposal?
    /// A read threw (logged) or an open ask could not be read: the zone says
    /// so and never reads as empty.
    package var failed: Bool

    package init(
        asks: WorkbenchAskRows = WorkbenchAskRows(rows: [], unreadableIDs: []),
        coach: HomeCoachProposal? = nil,
        failed: Bool = false
    ) {
        self.asks = asks
        self.coach = coach
        self.failed = failed
    }
}

extension HomeNumbers {
    /// Every field's name, as `failed` names them: a pool that could not be
    /// read at all fails them all.
    package static let fieldNames: Set<String> = [
        "messagesToMe", "messagesSent", "meetings", "meetingHours",
        "workbenchCreated", "workbenchDone", "meetingsRecorded"
    ]
}

/// `OnboardingFinishPlan.firstSyncText`'s pair, named.
package struct FirstSyncLine: Equatable, Sendable {
    package let title: String
    package let detail: String

    package init(title: String, detail: String) {
        self.title = title
        self.detail = detail
    }
}

package struct HomeSnapshot: Equatable, Sendable {
    package let gettingReady: GettingReadyZone
    /// Shown on top of a `.shown` zone.
    package let firstSync: FirstSyncLine?
    /// Brief of the day's local half: today's meetings, the targets due, the
    /// next day (before today's brief exists, which comes from the Inbox).
    package let feed: HomeFeed
    /// Day: today's and tomorrow's timelines, the week, the next meeting.
    package let day: HomeDay
    /// The Workbench block's summary: the sessions ready to check, then one
    /// line per workbench with a live session to look at or an open ask.
    package let workbenchSummary: HomeWorkbenchSummary
    /// The zone's last row: the coach's proposal, Accept / Decline.
    package let coach: HomeCoachProposal?
    /// The asks or coach read failed, or an ask could not be read.
    package let workbenchFailed: Bool
    /// The links zone, only the links whose tab is visible.
    package let links: [HomeLinkRow]
    /// A links read failed: the rows still show, their status may be stale.
    package let linksFailed: Bool
    /// Numbers for today; nil until a today read lands (and after a switch
    /// to Today, until the new read lands).
    package let numbers: HomeNumbers?
    /// Numbers for the week; nil until a week read lands. Read only while
    /// Numbers shows Week.
    package let numbersWeek: HomeNumbers?
    /// Last night's (or tonight's) Watchman counts; nil when it did nothing.
    package let watchman: WatchmanNightCounts?
    /// Watchman is on for no workbench: the tile offers Turn On.
    package let watchmanOff: Bool
    /// Watchman's read threw: "Couldn't read last night." with Retry, never
    /// the quiet line and never off (C11).
    package let watchmanFailed: Bool

    package init(
        gettingReady: GettingReadyZone,
        firstSync: FirstSyncLine?,
        feed: HomeFeed,
        // An empty day at the call's clock, for snapshots built without a
        // calendar read (tests, design shots); HomeCenter always passes one.
        day: HomeDay = HomeDayBuilder.day(HomeFeedData(), now: Date(), calendar: .current),
        workbenchSummary: HomeWorkbenchSummary = HomeWorkbenchSummary(),
        coach: HomeCoachProposal? = nil,
        workbenchFailed: Bool = false,
        links: [HomeLinkRow] = [],
        linksFailed: Bool = false,
        numbers: HomeNumbers? = nil,
        numbersWeek: HomeNumbers? = nil,
        watchman: WatchmanNightCounts? = nil,
        watchmanOff: Bool = false,
        watchmanFailed: Bool = false
    ) {
        self.gettingReady = gettingReady
        self.firstSync = firstSync
        self.feed = feed
        self.day = day
        self.workbenchSummary = workbenchSummary
        self.coach = coach
        self.workbenchFailed = workbenchFailed
        self.links = links
        self.linksFailed = linksFailed
        self.numbers = numbers
        self.numbersWeek = numbersWeek
        self.watchman = watchman
        self.watchmanOff = watchmanOff
        self.watchmanFailed = watchmanFailed
    }

    /// The Workbench block shows: a session or an ask to summarise, the
    /// coach row or its read error.
    package var showsWorkbench: Bool {
        !workbenchSummary.isEmpty || coach != nil || workbenchFailed
    }
}
