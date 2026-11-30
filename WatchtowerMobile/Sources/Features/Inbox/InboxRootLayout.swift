import SwiftUI
import WatchtowerInterface
import WatchtowerKit

/// A part of the Inbox root, top to bottom (three tabs spec §2).
enum InboxRootSection: Hashable {
    /// The hub switcher and the freshness line.
    case header
    /// Now's Relay banner, outbox and background-AI line (`NowTopBlocks`).
    case nowTop
    /// Waiting for you: Now's cards, then the Inbox's Needs approval.
    case waiting
    case working
    case nextMeeting
    case ended
    /// The rest of the Inbox: its outbox lines, folders and root entries, or its state's message.
    case inbox
}

/// The Inbox root's parts and Waiting for you's numbers, from what is on screen. The Inbox's own states (loading,
/// empty, an older hub, the organization's policy) touch only `.inbox` and the Needs approval row, never Now's parts.
enum InboxRootLayout {
    /// Every part in order; Working, the next meeting and Ended only while they hold something. The next meeting sits
    /// right under Working (ask #1949).
    static func sections(hasWorking: Bool, hasMeeting: Bool, hasEnded: Bool) -> [InboxRootSection] {
        var sections: [InboxRootSection] = [.header, .nowTop, .waiting]
        if hasWorking { sections.append(.working) }
        if hasMeeting { sections.append(.nextMeeting) }
        if hasEnded { sections.append(.ended) }
        sections.append(.inbox)
        return sections
    }

    /// Needs approval shows under Now's cards only while the Inbox draws its list (ready, or the Mac away with the
    /// cards as of its last publish); a state's message has no feed to take it from.
    static func showsApprovals(_ state: InboxTabState) -> Bool {
        switch state {
        case .ready, .macAway: true
        case .loading, .empty, .tooOld, .policyOff: false
        }
    }

    /// Waiting for you's count, the Inbox tab's badge (`RootTabView.Tab.badge`): Now's waiting things and what waits
    /// in the Inbox (`InboxCenter.badge(capability:)` — Needs approval and the folders' rows that wait on the owner).
    static func waitingCount(now: Int, inboxWaiting: Int) -> Int {
        RootTabView.Tab.inbox.badge(waitingCount: now, inboxWaiting: inboxWaiting)
    }

    /// One "Nothing is waiting for you" line, only while the section draws nothing (spec §2.3): none of Now's cards
    /// and no Needs approval row. The header's count is the tab badge and may count the Inbox's folder rows below,
    /// so it does not decide the line.
    static func showsEmptyWaiting(nowCards: Int, approvalsRow: Bool) -> Bool {
        nowCards == 0 && !approvalsRow
    }
}

/// The Inbox root with Now merged in (three tabs spec §2, mockup Main): nothing but `InboxRootLayout.sections` in one
/// scroll view. `now` is Now's clock (the tab's 30 s tick, ahead by the screenshot tour's offset); Working keeps its
/// own 1 s clock.
struct InboxRootScreen: View {
    static let waitingTitle = "Waiting for you"

    @Environment(AppEnvironment.self) private var env
    @Environment(LinkingViewModel.self) private var linking
    let center: InboxCenter
    let inputs: InboxInputs
    let now: Date
    var nowShot: NowShot?

    var body: some View {
        let state = InboxTabState.resolve(
            capability: inputs.capability, fetched: center.fetched, feed: center.feed, hubName: TowerText.label(inputs.hubName),
            macAway: inputs.macAway
        )
        // One model per tick for every part but Working, which ticks its timers on its own clock.
        let model = NowModel.live(env, linking: linking, now: now)
        let meeting = NextMeetingCardModel(events: env.calendarReplica.snapshot.events, now: now, calendar: .current)
        let approvals = InboxRootLayout.showsApprovals(state)
            ? center.feed.flatMap { Self.approvalsRow(in: $0, hidden: center.hidden) } : nil
        let sections = InboxRootLayout.sections(hasWorking: !model.working.isEmpty, hasMeeting: meeting != nil, hasEnded: !model.ended.isEmpty)
        ScrollView {
            VStack(alignment: .leading, spacing: 0) {
                ForEach(sections, id: \.self) { section in
                    switch section {
                    case .header:
                        // The Relay banner below says when Relay does not answer.
                        TabHeaderRow(now: now, showsFreshness: true, showsOffline: false)
                            .padding(.horizontal, Spacing.large)
                    case .nowTop:
                        NowTopBlocks(model: model, banner: nowShot?.banner, termRows: nowShot?.termRows)
                            .padding(.horizontal, Spacing.large)
                    case .waiting:
                        waiting(model, approvals: approvals)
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
                        inbox(state)
                    }
                }
            }
            .padding(.bottom, Spacing.large)
        }
    }

    /// The header with the tab badge's count, one empty line while the section draws nothing, Now's cards, then
    /// Needs approval with its own count.
    private func waiting(_ model: NowModel, approvals: ApprovalsRow?) -> some View {
        let nowCount = model.waitingCount ?? 0
        let inboxCount = center.badge(capability: inputs.capability)
        let total = InboxRootLayout.waitingCount(now: nowCount, inboxWaiting: inboxCount)
        return VStack(alignment: .leading, spacing: 0) {
            SectionHeader(Self.waitingTitle, count: total > 0 ? total : nil, tone: model.waitingHeaderTone, style: .title)
            if InboxRootLayout.showsEmptyWaiting(nowCards: nowCount, approvalsRow: approvals != nil) {
                Text(NowModel.emptyWaitingText)
                    .font(TypeScale.rowTitle)
                    .foregroundStyle(.secondary)
                    .padding(.horizontal, Spacing.small)
            }
            NowWaitingCards(model: model)
            if let approvals {
                NavigationLink(value: InboxRoute.folder(approvals.row.folder.id)) {
                    InboxApprovalsRow(row: approvals)
                }
                .buttonStyle(.plain)
                .padding(.top, nowCount > 0 ? Spacing.regular : 0)
            }
        }
    }

    /// The Inbox's own part (mockup §6): the "as of" line while the Mac is away, then the list or the state's message.
    private func inbox(_ state: InboxTabState) -> some View {
        VStack(alignment: .leading, spacing: 0) {
            if case let .macAway(_, asOf) = state {
                // The cards stay as of the hub's last publish (mockup §6 Mac away).
                Text(InboxPhoneText.asOf(LastSeen.phrase(asOf, now: inputs.now)))
                    .font(TypeScale.meta)
                    .foregroundStyle(.secondary)
                    .padding(.horizontal, Spacing.large)
            }
            switch state {
            case .ready, .macAway:
                if let feed = center.feed {
                    InboxRootList(center: center, feed: feed, inputs: inputs)
                }
            case .loading:
                InboxStateMessage(state: state, spinner: true)
            default:
                InboxStateMessage(state: state, spinner: false)
            }
        }
    }

    /// Needs approval while it holds something: its folder row and the first proposals' titles.
    struct ApprovalsRow {
        let row: InboxFolderRow
        let titles: [String]

        /// What the row shows in orange: its waiting approvals, else every card in it.
        var count: Int { row.waiting > 0 ? row.waiting : row.count }
    }

    /// Needs approval's row in `feed`, nil while the phone does not list the folder (it holds nothing, or is hidden).
    static func approvalsRow(in feed: Feed, hidden: InboxHiddenRows) -> ApprovalsRow? {
        let root = InboxRootModel(feed: feed, platform: .phone)
        guard let row = root.rows.first(where: { $0.folder.kind == .approvals }) else { return nil }
        let titles = feed.cards
            .filter { $0.folderID == row.folder.id && !hidden.isHidden($0.id) }
            .map { $0.approval?.title ?? $0.title }
        return ApprovalsRow(row: row, titles: titles)
    }
}
