import SwiftUI
import WatchtowerInterface
import WatchtowerKit

/// A part of the Inbox root, top to bottom (three tabs spec §2; ask #2053 for the list under Now's parts).
enum InboxRootSection: Hashable {
    /// The hub switcher, the freshness line, the "All ▾" filter and Tune.
    case header
    /// Now's Relay banner, outbox and background-AI line (`NowTopBlocks`).
    case nowTop
    /// Now's own Waiting for you: the sessions' asks, permission prompts and failed runs.
    case waiting
    case working
    case nextMeeting
    case ended
    /// The Inbox's list (Inbox redesign, final.html §5) with its own Waiting for you, Today and Earlier groups, or its
    /// state's message.
    case inbox
}

/// The Inbox root's parts, from what is on screen. The Inbox's own states (loading, empty, an older hub, the
/// organization's policy) touch only `.inbox` and the header's filter, never Now's parts.
enum InboxRootLayout {
    /// Every part in order; Now's Waiting for you, Working, the next meeting and Ended only while they hold something.
    /// Two Waiting for you sections, Now's and the Inbox list's (ask #2053): Now's goes when it has no card, so an
    /// empty one never says "nothing is waiting" over the Inbox's waiting cards. The next meeting sits right under
    /// Working (ask #1949).
    static func sections(hasWaiting: Bool, hasWorking: Bool, hasMeeting: Bool, hasEnded: Bool) -> [InboxRootSection] {
        var sections: [InboxRootSection] = [.header, .nowTop]
        if hasWaiting { sections.append(.waiting) }
        if hasWorking { sections.append(.working) }
        if hasMeeting { sections.append(.nextMeeting) }
        if hasEnded { sections.append(.ended) }
        sections.append(.inbox)
        return sections
    }
}

/// The Inbox root with Now merged in (three tabs spec §2, mockup Main) over the Inbox's list (ask #2053): nothing but
/// `InboxRootLayout.sections` in one scroll view. `now` is Now's clock (the tab's 30 s tick, ahead by the screenshot
/// tour's offset); Working keeps its own 1 s clock. The root hides the navigation bar (`tabRoot`), so the list's
/// "All ▾" filter and Tune sit in the header row.
struct InboxRootScreen: View {
    static let waitingTitle = "Waiting for you"

    @Environment(AppEnvironment.self) private var env
    @Environment(LinkingViewModel.self) private var linking
    let center: InboxCenter
    let inputs: InboxInputs
    let now: Date
    var nowShot: NowShot?
    /// The tour's rows drawn swiped open.
    var revealed: [String: HorizontalEdge] = [:]

    var body: some View {
        let state = InboxTabState.resolve(
            capability: inputs.capability, fetched: center.fetched, feed: center.feed, hubName: TowerText.label(inputs.hubName),
            macAway: inputs.macAway
        )
        let menu = center.feed.map { InboxFilterMenu(feed: $0, hidden: center.hidden, now: inputs.now) }
        let shown = menu?.shown(center.listFilter) ?? .all
        // One model per tick for every part but Working, which ticks its timers on its own clock.
        let model = NowModel.live(env, linking: linking, now: now)
        let meeting = NextMeetingCardModel(events: env.calendarReplica.snapshot.events, now: now, calendar: .current)
        let sections = InboxRootLayout.sections(
            hasWaiting: !model.waitingForYou.isEmpty, hasWorking: !model.working.isEmpty, hasMeeting: meeting != nil,
            hasEnded: !model.ended.isEmpty
        )
        ScrollViewReader { proxy in
            ScrollView {
                VStack(alignment: .leading, spacing: 0) {
                    ForEach(sections, id: \.self) { section in
                        switch section {
                        case .header:
                            VStack(alignment: .leading, spacing: 0) {
                                // The Relay banner below says when Relay does not answer.
                                TabHeaderRow(now: now, showsFreshness: true, showsOffline: false) {
                                    HStack(spacing: Spacing.regular) {
                                        InboxTuneInlineButton(folderID: InboxTune.buttonFolderID(feed: center.feed, filter: shown))
                                        if let menu, state.showsList {
                                            InboxFilterPicker(menu: menu, filter: Binding { shown } set: { center.listFilter = $0 })
                                        }
                                    }
                                }
                                firstLoadStrip
                            }
                            .padding(.horizontal, Spacing.large)
                            .padding(.top, RowInsets.flat.top)
                        case .nowTop:
                            NowTopBlocks(
                                model: model, banner: nowShot?.banner, termRows: nowShot?.termRows,
                                inboxNotDelivered: Self.showsNotDeliveredLine(state, center: center)
                            )
                                .padding(.horizontal, Spacing.large)
                        case .waiting:
                            VStack(alignment: .leading, spacing: 0) {
                                SectionHeader(Self.waitingTitle, count: model.waitingCount, tone: model.waitingHeaderTone, style: .title)
                                NowWaitingCards(model: model)
                            }
                            .padding(.horizontal, Spacing.large)
                        case .working:
                            NowWorkingList(clockOffset: nowShot?.clockOffset ?? 0)
                                .padding(.horizontal, Spacing.large)
                        case .nextMeeting:
                            if let meeting {
                                VStack(alignment: .leading, spacing: 0) {
                                    SectionHeader("Next meeting", style: .title)
                                    NextMeetingRow(card: meeting)
                                }
                                .padding(.horizontal, Spacing.large)
                            }
                        case .ended:
                            NowEndedList(model: model, now: now)
                                .padding(.horizontal, Spacing.large)
                        case .inbox:
                            inbox(state, filter: shown)
                        }
                    }
                }
                .padding(.bottom, Spacing.large)
            }
            // After a fold the list column is drawn anew at the top: bring the opened row back (iPhone Duo spec §5).
            .scrollToOpenedRow(env.navigation.inboxOpened, proxy: proxy)
        }
    }

    /// Whether the Inbox list draws its own Not delivered line (`InboxOutboxLines`, the list's cards shown): Now's
    /// link then leaves the route's scroll id to it, so one view carries it (review round 2).
    static func showsNotDeliveredLine(_ state: InboxTabState, center: InboxCenter) -> Bool {
        switch state {
        case .ready, .macAway: center.feed != nil && center.outbox.undeliveredTitle != nil
        default: false
        }
    }

    /// The first load behind the tabs (#3549). Not while linking or the first-load screen is up: it says it there.
    @ViewBuilder
    private var firstLoadStrip: some View {
        let session = env.activeSession
        if linking.phase == .idle, let progress = session.firstLoad {
            FirstLoadStrip(progress: progress) { linking.showFirstLoad(hubID: session.hubID, macName: inputs.hubName) }
        }
    }

    /// The Inbox's own part (mockup §6): the "as of" line while the Mac is away, then the list or the state's message.
    private func inbox(_ state: InboxTabState, filter: InboxListFilter) -> some View {
        VStack(alignment: .leading, spacing: 0) {
            // A press's partial success ("Allowed once — the rule was not saved", #2595).
            InboxNoticeLine(center: center).padding(.horizontal, Spacing.large)
            if let line = inputs.workspaceLine {
                Text(line)
                    .font(TypeScale.meta)
                    .foregroundStyle(.secondary)
                    .padding(.horizontal, Spacing.large)
            }
            if case let .macAway(_, asOf) = state {
                // The cards stay as of the hub's last publish (mockup §6 Mac away).
                Text(InboxPhoneText.asOf(LastSeen.phrase(asOf, now: inputs.now)))
                    .font(TypeScale.meta)
                    .foregroundStyle(.secondary)
                    .padding(.horizontal, Spacing.large)
            }
            let quietStart = InboxQuietStart(state: state, setup: center.feed?.setup, closedAt: center.freshStartClosedAt)
            // The clearing line on top of the Inbox, above the approvals (quiet start spec §1.5); in the empty state
            // the setup line too, which the list draws otherwise.
            if quietStart.clearing != nil || quietStart.showsSetupLine {
                VStack(alignment: .leading, spacing: 0) {
                    if let notice = quietStart.clearing {
                        InboxFreshStartCard(notice: notice) { center.closeFreshStart($0) }
                    }
                    if quietStart.showsSetupLine {
                        InboxSetupLine()
                    }
                }
                .padding(.horizontal, Spacing.small)
            }
            switch state {
            case .ready, .macAway:
                if let feed = center.feed {
                    InboxRootList(center: center, feed: feed, inputs: inputs, filter: filter, revealed: revealed)
                }
            case .loading:
                InboxStateMessage(state: state, spinner: true)
            default:
                InboxStateMessage(state: state, spinner: false)
            }
        }
    }
}
